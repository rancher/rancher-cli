package testrancher

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
)

// The Norman cluster update route, PUT /v3/clusters/<id>, as Rancher v2.16's
// Norman cluster store answers it: the body needs name, which becomes
// spec.displayName; a k3sConfig or rke2Config needs a kubernetesVersion and a
// cluster that has reported its version (validateNormanClusterUpdate); a
// <distro>Config object is merged into the stored one, nested maps included,
// and a k3sConfig is refused with 422 when the stored cluster has none, while
// an rke2Config is merged in; annotations, when the body has the key, follow
// Norman's protected merge. The facade reads and writes the management Cluster
// through the store it falls through to, with the caller's credentials and past
// the local cluster's proxy rule, as Norman's impersonated requests reach the
// API server. The store bumps the resourceVersion on every write. A dryRun or
// _replace query is recorded and ignored, as Norman ignores the first.
const (
	normanClusterItemPath  = "/v3/clusters/"
	managementClustersPath = "/k8s/clusters/local/apis/management.cattle.io/v3/clusters/"
)

// NormanClusterRecord is one Norman cluster update the facade responded to:
// its path, its raw query, the bearer that sent it and its decoded body (nil
// when it was not JSON).
type NormanClusterRecord struct {
	Path   string
	Query  string
	Bearer string
	Body   map[string]any
}

// NormanClusterRequests returns every Norman cluster update the facade
// responded to, in order, those it refused included.
func (f *Facade) NormanClusterRequests() []NormanClusterRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.normanClusterRequests)
}

func isNormanClusterRoute(path string) bool {
	return strings.HasPrefix(path, normanClusterItemPath)
}

// handleNormanClusters serves the update (PUT) of one management Cluster. The
// store it falls through to authenticates the caller. A bearer of any
// identity the store knows is served, as Rancher serves any user.
func (f *Facade) handleNormanClusters(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, normanClusterItemPath)
	if r.Method != http.MethodPut || id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "reading body", http.StatusBadRequest)
		return
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.normanClusterRequests = append(f.normanClusterRequests, NormanClusterRecord{
		Path: r.URL.Path, Query: r.URL.RawQuery, Bearer: bearerFromHeader(r), Body: body})
	f.mu.Unlock()

	name, _ := body["name"].(string)
	if name == "" {
		writeJSON(w, http.StatusUnprocessableEntity, normanError{http.StatusUnprocessableEntity, "MissingRequired", "name is required"}.body())
		return
	}
	status, stored := f.sendClusterRequest(r, http.MethodGet, managementClustersPath+id, nil)
	if status != http.StatusOK {
		writeNormanClusterStoreRefusal(w, status)
		return
	}
	var obj map[string]any
	if json.Unmarshal(stored, &obj) != nil || obj == nil {
		writeJSON(w, http.StatusInternalServerError, normanStoreRefusal().body())
		return
	}
	if refusal := validateNormanClusterUpdate(obj, body); refusal != nil {
		writeJSON(w, refusal.status, refusal.body())
		return
	}
	if refusal := mergeNormanCluster(obj, body); refusal != nil {
		writeJSON(w, refusal.status, refusal.body())
		return
	}
	change, err := json.Marshal(obj)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, normanStoreRefusal().body())
		return
	}
	if status, _ := f.sendClusterRequest(r, http.MethodPut, WithFieldManager(http.MethodPut, managementClustersPath+id), change); status != http.StatusOK {
		writeNormanClusterStoreRefusal(w, status)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "type": "cluster", "baseType": "cluster", "name": name})
}

// writeNormanClusterStoreRefusal responds to a read or a write the store refused:
// a 401 for a bearer the store does not know, Norman's 404 for a cluster that
// is gone, its 403 for a caller the API server refuses, its 409 for a
// conflict, and the store refusal for any other status.
func writeNormanClusterStoreRefusal(w http.ResponseWriter, status int) {
	switch status {
	case http.StatusUnauthorized:
		w.WriteHeader(status)
	case http.StatusNotFound:
		writeJSON(w, status, normanError{status, "NotFound", "clusters.management.cattle.io not found"}.body())
	case http.StatusForbidden:
		writeJSON(w, status, normanError{status, "PermissionDenied", "clusters.management.cattle.io is forbidden"}.body())
	case http.StatusConflict:
		writeJSON(w, status, normanError{status, "Conflict", "the object has been modified"}.body())
	default:
		writeJSON(w, http.StatusInternalServerError, normanStoreRefusal().body())
	}
}

// sendClusterRequest sends one request to the store the facade falls through
// to, with the caller's credentials, and returns the status and the body.
func (f *Facade) sendClusterRequest(r *http.Request, method, target string, body []byte) (int, []byte) {
	req, err := http.NewRequestWithContext(r.Context(), method, target, bytes.NewReader(body))
	if err != nil {
		return http.StatusInternalServerError, nil
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth := r.Header.Get("Authorization"); auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	f.fallthroughTo(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// validateNormanClusterUpdate is Rancher's check of the k3sConfig and
// rke2Config of an update body, which reads the request and not the stored
// object merged with it: a config with no kubernetesVersion, or an empty one,
// is 409; a k3sConfig on a cluster that has none is 422, a check that Rancher
// makes for k3s only; a config on a cluster with no status.version is 409. A
// body with neither config is not checked.
func validateNormanClusterUpdate(obj, body map[string]any) *normanError {
	notReady := &normanError{http.StatusConflict, "Conflict", "k3s version upgrade is not ready, try again later"}
	sent := false
	for _, key := range []string{"k3sConfig", "rke2Config"} {
		value, has := body[key]
		if !has || value == nil {
			continue
		}
		config, _ := value.(map[string]any)
		if version, _ := config["kubernetesVersion"].(string); version == "" {
			return notReady
		}
		sent = true
	}
	if !sent {
		return nil
	}
	spec, _ := obj["spec"].(map[string]any)
	if k3s, has := body["k3sConfig"]; has && k3s != nil {
		if _, stored := spec["k3sConfig"].(map[string]any); !stored {
			return &normanError{http.StatusUnprocessableEntity, "InvalidBodyContent", "k3sConfig cannot be changed from nil"}
		}
	}
	status, _ := obj["status"].(map[string]any)
	if version, _ := status["version"].(map[string]any); version == nil {
		return notReady
	}
	return nil
}

// mergeNormanCluster merges a Norman update body into the stored management
// Cluster obj, as Norman's store does, or returns its refusal.
func mergeNormanCluster(obj, body map[string]any) *normanError {
	spec, _ := obj["spec"].(map[string]any)
	if spec == nil {
		spec = map[string]any{}
		obj["spec"] = spec
	}
	for key, value := range body {
		switch {
		case key == "name":
			spec["displayName"] = value
		case key == "annotations":
			given, _ := value.(map[string]any)
			metadata, _ := obj["metadata"].(map[string]any)
			stored, _ := metadata["annotations"].(map[string]any)
			metadata["annotations"] = mergeProtectedAnnotations(stored, given)
		case strings.HasSuffix(key, "Config"):
			given, ok := value.(map[string]any)
			stored, has := spec[key].(map[string]any)
			if !ok || (!has && key == "k3sConfig") {
				return &normanError{http.StatusUnprocessableEntity, "InvalidBodyContent", key + " cannot be set on a cluster that has none"}
			}
			if !has {
				stored = map[string]any{}
				spec[key] = stored
			}
			mergeNested(stored, given)
		}
	}
	return nil
}

// mergeNested merges given into stored: a map merges into a map, any other
// value replaces the stored one.
func mergeNested(stored, given map[string]any) {
	for key, value := range given {
		if child, ok := value.(map[string]any); ok {
			if existing, ok := stored[key].(map[string]any); ok {
				mergeNested(existing, child)
				continue
			}
		}
		stored[key] = value
	}
}

// protectedAnnotation reports whether Norman never sets an annotation key from
// a body and never removes it: a key that contains cattle.io/ and is not a
// field.cattle.io/ key, and field.cattle.io/creatorId.
func protectedAnnotation(key string) bool {
	return (strings.Contains(key, "cattle.io/") && !strings.HasPrefix(key, "field.cattle.io/")) || key == "field.cattle.io/creatorId"
}

// mergeProtectedAnnotations is Norman's merge of a body's annotations into the
// stored ones: a protected key keeps its stored value; any other
// field.cattle.io/ key takes the body's value and is never removed; every
// other key is the body's, and one missing from the body is removed.
func mergeProtectedAnnotations(stored, given map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range stored {
		if protectedAnnotation(key) || strings.HasPrefix(key, "field.cattle.io/") {
			out[key] = value
		}
	}
	for key, value := range given {
		if !protectedAnnotation(key) {
			out[key] = value
		}
	}
	return out
}
