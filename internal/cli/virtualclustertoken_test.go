package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clusterRegistrationToken is the token inside the manifest URL that the fake
// Rancher serves for the new virtual cluster: it appears only in the
// request that creates the import Secret.
const clusterRegistrationToken = "tok-3f9d1c7a52b84e60"

// virtualFacade is a Rancher Prime server for create virtual-cluster: a host
// cluster c-abc (display name prod) that serves k3k.io, and an in-memory
// store behind the Kubernetes API paths that a create writes. A provisioning
// cluster that is created gets status.clusterName c-vc1, whose management
// cluster is Active and has a default cluster registration token.
type virtualFacade struct {
	mu       sync.Mutex
	objects  map[string]map[string]any
	bodies   map[string][]string
	unserved []string
	// state is the Steve state of the management cluster c-vc1; "" is
	// active.
	state string
	// posts are the creates received, dry-runs included, in order.
	posts []string
}

func (f *virtualFacade) clusterState() string {
	if f.state == "" {
		return "active"
	}
	return f.state
}

func newVirtualFacade(t *testing.T) (*httptest.Server, *virtualFacade) {
	t.Helper()
	f := &virtualFacade{objects: map[string]map[string]any{}, bodies: map[string][]string{}}
	f.objects["/k8s/clusters/c-abc/api/v1/namespaces/team-a"] = map[string]any{
		"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{"name": "team-a", "uid": "ns-uid", "resourceVersion": "1"},
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return srv, f
}

func writeObject(w http.ResponseWriter, status int, obj any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(obj)
}

func notFoundStatus(w http.ResponseWriter, path string) {
	writeObject(w, http.StatusNotFound, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure",
		"reason": "NotFound", "code": 404, "message": path + " not found"})
}

func (f *virtualFacade) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	groups := func(withK3k bool) map[string]any {
		list := []any{map[string]any{"name": "ext.cattle.io", "versions": []any{map[string]any{"groupVersion": "ext.cattle.io/v1", "version": "v1"}},
			"preferredVersion": map[string]any{"groupVersion": "ext.cattle.io/v1", "version": "v1"}}}
		if withK3k {
			list = append(list, map[string]any{"name": "k3k.io", "versions": []any{map[string]any{"groupVersion": "k3k.io/v1beta1", "version": "v1beta1"}},
				"preferredVersion": map[string]any{"groupVersion": "k3k.io/v1beta1", "version": "v1beta1"}})
		}
		return map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": list}
	}
	switch {
	case r.Method == http.MethodGet && path == "/rancherversion":
		writeObject(w, http.StatusOK, map[string]any{"Version": "v2.16.0", "RancherPrime": "true"})
		return
	case r.Method == http.MethodGet && path == "/k8s/clusters/local/apis":
		writeObject(w, http.StatusOK, groups(true))
		return
	case r.Method == http.MethodGet && path == "/k8s/clusters/c-abc/apis":
		writeObject(w, http.StatusOK, groups(true))
		return
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/apis/k3k.io/v1beta1"):
		writeObject(w, http.StatusOK, map[string]any{"kind": "APIResourceList", "groupVersion": "k3k.io/v1beta1", "resources": []any{map[string]any{"name": "clusters"}}})
		return
	case r.Method == http.MethodGet && path == "/v1/management.cattle.io.clusters":
		writeObject(w, http.StatusOK, map[string]any{"type": "collection", "revision": "1", "count": 1, "data": []any{f.steveCluster("c-abc", "prod", "active")}})
		return
	case r.Method == http.MethodGet && path == "/v1/management.cattle.io.clusters/c-abc":
		writeObject(w, http.StatusOK, f.steveCluster("c-abc", "prod", "active"))
		return
	case r.Method == http.MethodGet && path == "/v1/management.cattle.io.clusters/c-vc1":
		writeObject(w, http.StatusOK, f.steveCluster("c-vc1", "vc1", f.clusterState()))
		return
	case r.Method == http.MethodGet && path == "/v1/management.cattle.io.clusterregistrationtokens/c-vc1/default-token":
		writeObject(w, http.StatusOK, map[string]any{"id": "c-vc1/default-token", "metadata": map[string]any{"namespace": "c-vc1", "name": "default-token"},
			"spec":   map[string]any{"clusterName": "c-vc1"},
			"status": map[string]any{"manifestUrl": "https://" + r.Host + "/v3/import/" + clusterRegistrationToken + "_c-vc1.yaml", "token": clusterRegistrationToken}})
		return
	case r.Method == http.MethodPost && path == "/k8s/clusters/local/apis/ext.cattle.io/v1/selfusers":
		writeObject(w, http.StatusCreated, map[string]any{"apiVersion": "ext.cattle.io/v1", "kind": "SelfUser", "status": map[string]any{"userID": "u-owner"}})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if obj, ok := f.objects[path]; ok {
			writeObject(w, http.StatusOK, obj)
			return
		}
		prefix := path + "/"
		items := []any{}
		for p, obj := range f.objects {
			if rest, ok := strings.CutPrefix(p, prefix); ok && !strings.Contains(rest, "/") {
				items = append(items, obj)
			}
		}
		if len(items) > 0 || strings.HasSuffix(path, "/clusters") && strings.Contains(path, "provisioning.cattle.io") {
			writeObject(w, http.StatusOK, map[string]any{"kind": "List", "apiVersion": "v1", "items": items})
			return
		}
	case http.MethodPost:
		var obj map[string]any
		if json.NewDecoder(r.Body).Decode(&obj) != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		meta, _ := obj["metadata"].(map[string]any)
		if meta == nil {
			meta = map[string]any{}
			obj["metadata"] = meta
		}
		meta["uid"] = "uid-" + path
		meta["resourceVersion"] = "1"
		dryRun := r.URL.Query().Get("dryRun") != ""
		post := "POST " + path
		if dryRun {
			post += " (dry-run)"
		}
		f.posts = append(f.posts, post)
		if !dryRun {
			raw, _ := json.Marshal(obj)
			kind := path[strings.LastIndex(path, "/")+1:]
			f.bodies[kind] = append(f.bodies[kind], string(raw))
			stored := obj
			if kind == "clusters" && strings.Contains(path, "provisioning.cattle.io") {
				stored["status"] = map[string]any{"clusterName": "c-vc1"}
			}
			if name, _ := meta["name"].(string); name != "" {
				f.objects[path+"/"+name] = stored
			}
		}
		writeObject(w, http.StatusCreated, obj)
		return
	}
	f.unserved = append(f.unserved, r.Method+" "+path)
	notFoundStatus(w, path)
}

func (f *virtualFacade) steveCluster(id, display, state string) map[string]any {
	return map[string]any{"id": id, "type": "management.cattle.io.cluster", "metadata": map[string]any{"name": id, "state": map[string]any{"name": state}},
		"spec": map[string]any{"displayName": display}}
}

// TestTheClusterRegistrationTokenIsNotInTheOutputOfARun asserts that a run of create
// virtual-cluster --apply --yes --wait=false on a Rancher Prime server, with the
// JSON output and with the text output, each with and without --debug, prints
// no copy of the cluster registration token on stdout, on stderr or on the
// process's own standard error, and that the one request that carries the
// token is the create of the import Secret.
func TestTheClusterRegistrationTokenIsNotInTheOutputOfARun(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{"json", []string{"-o", "json"}},
		{"json with --debug", []string{"-o", "json", "--debug"}},
		{"text", nil},
		{"text with --debug", []string{"--debug"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, facade := newVirtualFacade(t)
			dir := grConfigDir(t, srv)
			processErr, err := os.CreateTemp(t.TempDir(), "stderr")
			require.NoError(t, err)
			saved := os.Stderr
			os.Stderr = processErr
			t.Cleanup(func() { os.Stderr = saved })

			args := append([]string{"create", "virtual-cluster", "vc1", "--cluster", "c-abc", "--namespace", "team-a", "--apply", "--yes", "--wait=false"}, tc.extra...)
			stdout, stderr, runErr := grRun(t, grRoot(t), dir, args...)
			os.Stderr = saved
			require.NoError(t, processErr.Close())
			processBytes, err := os.ReadFile(processErr.Name())
			require.NoError(t, err)

			facade.mu.Lock()
			defer facade.mu.Unlock()
			require.NoError(t, runErr, "stdout %s stderr %s unserved %v", stdout, stderr, facade.unserved)
			require.Len(t, facade.bodies["secrets"], 1, "the run creates the import Secret: unserved %v", facade.unserved)
			assert.Contains(t, facade.bodies["secrets"][0], clusterRegistrationToken)
			for kind, bodies := range facade.bodies {
				if kind == "secrets" {
					continue
				}
				for _, body := range bodies {
					assert.NotContains(t, body, clusterRegistrationToken, "no other create carries the token: %s", kind)
				}
			}
			for name, text := range map[string]string{"stdout": string(stdout), "stderr": string(stderr), "process stderr": string(processBytes)} {
				assert.NotContains(t, text, clusterRegistrationToken, name)
				assert.NotContains(t, text, "/v3/import/", name)
			}
		})
	}
}
