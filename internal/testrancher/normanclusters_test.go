package testrancher

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clusterStore is a fallthrough that holds management Clusters by id. It
// responds to a bearer other than the seed token with 401 and to a GET with
// the stored object or its status, and it stores a PUT with the resourceVersion
// bumped. It records the Authorization of each request.
type clusterStore struct {
	mu      sync.Mutex
	objects map[string]map[string]any
	status  int
	auth    []string
}

func (s *clusterStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutPrefix(r.URL.Path, managementClustersPath)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	obj, found := s.objects[id]
	switch {
	case r.Header.Get("Authorization") != "Bearer "+cloudCredentialToken:
		w.WriteHeader(http.StatusUnauthorized)
	case !ok:
		w.WriteHeader(http.StatusNotFound)
	case s.status != 0:
		w.WriteHeader(s.status)
	case !found:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, obj)
	case r.Method == http.MethodPut:
		raw, _ := io.ReadAll(r.Body)
		var next map[string]any
		_ = json.Unmarshal(raw, &next)
		metadata, _ := next["metadata"].(map[string]any)
		version, _ := strconv.Atoi(metadata["resourceVersion"].(string))
		metadata["resourceVersion"] = strconv.Itoa(version + 1)
		s.objects[id] = next
		writeJSON(w, http.StatusOK, next)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *clusterStore) object(id string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.objects[id]
}

// newClusterStore holds the k3s management Cluster c-m-1 with a display name,
// an upgrade strategy, four annotations (one of its own, a protected one, the
// creator and another field.cattle.io/ key) and the version it reported.
func newClusterStore() *clusterStore {
	return &clusterStore{objects: map[string]map[string]any{"c-m-1": {
		"apiVersion": "management.cattle.io/v3", "kind": "Cluster",
		"metadata": map[string]any{"name": "c-m-1", "resourceVersion": "9", "annotations": map[string]any{
			"example.io/team": "edge", "management.cattle.io/protected": "p",
			"field.cattle.io/creatorId": "u-1", "field.cattle.io/description": "old",
		}},
		"spec": map[string]any{"displayName": "Edge", "k3sConfig": map[string]any{
			"kubernetesVersion":  "v1.31.4+k3s1",
			"k3supgradeStrategy": map[string]any{"serverConcurrency": float64(1), "workerConcurrency": float64(1)},
		}},
		"status": map[string]any{"version": map[string]any{"gitVersion": "v1.31.4+k3s1"}},
	}}}
}

// TestFacadeNormanClusterUpdate asserts the facade's Norman cluster update:
// name becomes spec.displayName, a config with no kubernetesVersion or on a
// cluster with no status.version is refused with Rancher's 409 and a k3sConfig
// on a cluster with none with its 422, each storing nothing, the config is
// merged nested map by nested map, an rke2Config on a cluster with none is
// merged in,
// a body without annotations keeps them all, a body with annotations removes
// each key it leaves out except the protected keys and the field.cattle.io/
// keys and never sets a protected key, the store bumps the resourceVersion,
// the store is reached with the caller's credentials, and a dryRun or _replace
// query is recorded and the update made.
func TestFacadeNormanClusterUpdate(t *testing.T) {
	t.Parallel()
	t.Run("a strategy change keeps every annotation", func(t *testing.T) {
		t.Parallel()
		store := newClusterStore()
		f := New(Options{SeedToken: cloudCredentialToken, Fallthrough: store})
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		status, answer := normanRequest(t, srv, http.MethodPut, "/v3/clusters/c-m-1?dryRun=All&_replace=true", cloudCredentialToken, map[string]any{
			"name": "Edge Sites", "k3sConfig": map[string]any{"kubernetesVersion": "v1.31.4+k3s1", "k3supgradeStrategy": map[string]any{"workerConcurrency": 2}},
		})
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, "c-m-1", answer["id"])
		obj := store.object("c-m-1")
		spec := obj["spec"].(map[string]any)
		assert.Equal(t, "Edge Sites", spec["displayName"])
		assert.Equal(t, map[string]any{
			"kubernetesVersion":  "v1.31.4+k3s1",
			"k3supgradeStrategy": map[string]any{"serverConcurrency": float64(1), "workerConcurrency": float64(2)},
		}, spec["k3sConfig"])
		metadata := obj["metadata"].(map[string]any)
		assert.Equal(t, "10", metadata["resourceVersion"])
		assert.Len(t, metadata["annotations"], 4)
		records := f.NormanClusterRequests()
		require.Len(t, records, 1)
		assert.Equal(t, "dryRun=All&_replace=true", records[0].Query)
		assert.Equal(t, cloudCredentialToken, records[0].Bearer)
		for _, auth := range store.auth {
			assert.Equal(t, "Bearer "+cloudCredentialToken, auth)
		}
	})
	t.Run("an rke2Config on a cluster that has none", func(t *testing.T) {
		t.Parallel()
		store := newClusterStore()
		srv := httptest.NewServer(New(Options{SeedToken: cloudCredentialToken, Fallthrough: store}))
		t.Cleanup(srv.Close)
		status, _ := normanRequest(t, srv, http.MethodPut, "/v3/clusters/c-m-1", cloudCredentialToken, map[string]any{
			"name": "Edge", "rke2Config": map[string]any{"kubernetesVersion": "v1.31.4+rke2r1"},
		})
		require.Equal(t, http.StatusOK, status)
		spec := store.object("c-m-1")["spec"].(map[string]any)
		assert.Equal(t, map[string]any{"kubernetesVersion": "v1.31.4+rke2r1"}, spec["rke2Config"])
		assert.Contains(t, spec, "k3sConfig")
	})
	t.Run("a body with annotations", func(t *testing.T) {
		t.Parallel()
		store := newClusterStore()
		srv := httptest.NewServer(New(Options{SeedToken: cloudCredentialToken, Fallthrough: store}))
		t.Cleanup(srv.Close)
		status, _ := normanRequest(t, srv, http.MethodPut, "/v3/clusters/c-m-1", cloudCredentialToken, map[string]any{
			"name": "Edge",
			"annotations": map[string]any{
				"rancher.io/imported-cluster-version-management": "system-default",
				"management.cattle.io/protected":                 "set", "management.cattle.io/new": "set",
				"field.cattle.io/creatorId": "u-2",
			},
		})
		require.Equal(t, http.StatusOK, status)
		metadata := store.object("c-m-1")["metadata"].(map[string]any)
		assert.Equal(t, map[string]any{
			"rancher.io/imported-cluster-version-management": "system-default",
			"management.cattle.io/protected":                 "p",
			"field.cattle.io/creatorId":                      "u-1",
			"field.cattle.io/description":                    "old",
		}, metadata["annotations"])
	})
	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		notReady := "k3s version upgrade is not ready, try again later"
		strategy := map[string]any{"k3supgradeStrategy": map[string]any{"workerConcurrency": 2}}
		withVersion := func(version any) map[string]any {
			return map[string]any{"kubernetesVersion": version, "k3supgradeStrategy": map[string]any{"workerConcurrency": 2}}
		}
		noStatusVersion := func(obj map[string]any) { delete(obj["status"].(map[string]any), "version") }
		noK3sConfig := func(obj map[string]any) {
			spec := obj["spec"].(map[string]any)
			spec["rke2Config"] = spec["k3sConfig"]
			delete(spec, "k3sConfig")
		}
		for _, tc := range []struct {
			name    string
			body    map[string]any
			store   int
			bearer  string
			change  func(obj map[string]any)
			want    int
			code    string
			message string
		}{
			{"no name", map[string]any{"k3sConfig": map[string]any{}}, 0, cloudCredentialToken, nil, http.StatusUnprocessableEntity, "", ""},
			{"a k3sConfig with no kubernetesVersion", map[string]any{"name": "Edge", "k3sConfig": strategy}, 0, cloudCredentialToken, nil, http.StatusConflict, "Conflict", notReady},
			{"a k3sConfig with an empty kubernetesVersion", map[string]any{"name": "Edge", "k3sConfig": withVersion("")}, 0, cloudCredentialToken, nil, http.StatusConflict, "Conflict", notReady},
			{"an rke2Config with no kubernetesVersion", map[string]any{"name": "Edge", "rke2Config": strategy}, 0, cloudCredentialToken, noK3sConfig, http.StatusConflict, "Conflict", notReady},
			{"a config on a cluster with no status.version", map[string]any{"name": "Edge", "k3sConfig": withVersion("v1.31.4+k3s1")}, 0, cloudCredentialToken, noStatusVersion, http.StatusConflict, "Conflict", notReady},
			{"a k3sConfig on a cluster that has none", map[string]any{"name": "Edge", "k3sConfig": withVersion("v1.31.4+k3s1")}, 0, cloudCredentialToken, noK3sConfig, http.StatusUnprocessableEntity, "InvalidBodyContent", "k3sConfig cannot be changed from nil"},
			{"a cluster that is gone", map[string]any{"name": "Edge"}, http.StatusNotFound, cloudCredentialToken, nil, http.StatusNotFound, "", ""},
			{"a caller the store refuses", map[string]any{"name": "Edge"}, http.StatusForbidden, cloudCredentialToken, nil, http.StatusForbidden, "", ""},
			{"a bearer the store does not know", map[string]any{"name": "Edge"}, 0, "nope", nil, http.StatusUnauthorized, "", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store := newClusterStore()
				store.status = tc.store
				if tc.change != nil {
					tc.change(store.object("c-m-1"))
				}
				srv := httptest.NewServer(New(Options{SeedToken: cloudCredentialToken, Fallthrough: store}))
				t.Cleanup(srv.Close)
				status, answer := normanRequest(t, srv, http.MethodPut, "/v3/clusters/c-m-1", tc.bearer, tc.body)
				assert.Equal(t, tc.want, status)
				if tc.code != "" {
					assert.Equal(t, "error", answer["type"])
					assert.Equal(t, tc.code, answer["code"])
					assert.Equal(t, tc.message, answer["message"])
				}
				store.status = 0
				metadata := store.object("c-m-1")["metadata"].(map[string]any)
				assert.Equal(t, "9", metadata["resourceVersion"], "nothing stored")
			})
		}
	})
}
