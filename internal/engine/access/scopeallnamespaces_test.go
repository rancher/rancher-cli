package access

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// pathRoot is a root client that responds to each GET with the body set for its
// path, and a 404 for any other, and records the paths.
type pathRoot struct {
	mu      sync.Mutex
	bodies  map[string]string
	paths   []string
	factory fakeRootFactory
}

func newPathRoot(bodies map[string]string) *pathRoot {
	r := &pathRoot{bodies: bodies}
	r.factory = fakeRootFactory{rc: r}
	return r
}

func (r *pathRoot) GetJSON(_ context.Context, path string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, path)
	if body, ok := r.bodies[path]; ok {
		return []byte(body), nil
	}
	return nil, clierr.FromResponse("rancher root GET "+path, http.MethodGet, http.StatusNotFound, nil, &clierr.Request{})
}

const steveTwoNamespaces = `{"data":[{"id":"team-b","metadata":{"name":"team-b"}},{"id":"team-a","metadata":{"name":"team-a"}}],"count":2,"revision":"1"}`

func kubeStatusError(code int, reason string) error {
	body, _ := json.Marshal(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": reason, "code": code})
	return clierr.FromResponse("", http.MethodGet, code, body, nil)
}

// TestResolveScopeAllNamespacesReadsSteveAfterAKubernetes403 asserts that the
// namespaces of -A are the Kubernetes API's list when it returns one, the Steve
// API's namespaces for the caller after a 403 with a Kubernetes Status, and
// the Kubernetes API's error, with no Steve request, after any other response;
// and that no request is sent as another user.
func TestResolveScopeAllNamespacesReadsSteveAfterAKubernetes403(t *testing.T) {
	t.Parallel()
	flags := scopeFlags{allNamespaces: true, allowAll: true}
	const steveNamespaces = "/k8s/clusters/c-phmj7/v1/namespaces"

	t.Run("the Kubernetes API returns the list", func(t *testing.T) {
		t.Parallel()
		root := newPathRoot(map[string]string{steveNamespaces: steveTwoNamespaces})
		factory := &fakeFactory{caller: scopeClient("team-b", "team-a", "team-c")}
		sc, err := resolveScope(t.Context(), factory, root.factory, "c-phmj7", flags, runtime.Project{})
		require.NoError(t, err)
		assert.Equal(t, []string{"team-a", "team-b", "team-c"}, sc.targets)
		assert.Empty(t, root.paths)
	})

	t.Run("a 403 with a Kubernetes Status", func(t *testing.T) {
		t.Parallel()
		root := newPathRoot(map[string]string{steveNamespaces: steveTwoNamespaces})
		client := scopeClient()
		client.ListErrFor = map[string]error{"namespaces||": kubeStatusError(403, "Forbidden")}
		factory := &fakeFactory{caller: client}
		sc, err := resolveScope(t.Context(), factory, root.factory, "c-phmj7", flags, runtime.Project{})
		require.NoError(t, err)
		assert.Equal(t, []string{"team-a", "team-b"}, sc.targets)
		assert.True(t, scopeJSON(t, sc)["allNamespaces"].(bool))
		assert.Equal(t, []string{steveNamespaces}, root.paths)
		assert.Empty(t, factory.Impersonated, "no request is sent as another user")
	})

	for name, refusal := range map[string]error{
		"401":              kubeStatusError(401, "Unauthorized"),
		"404":              kubeStatusError(404, "NotFound"),
		"500":              kubeStatusError(500, "InternalError"),
		"403 with no body": clierr.FromResponse("", http.MethodGet, http.StatusForbidden, []byte("denied"), nil),
		"no status":        clierr.New(clierr.CodeRBAC, "namespaces is forbidden"),
	} {
		t.Run("another response: "+name, func(t *testing.T) {
			t.Parallel()
			root := newPathRoot(map[string]string{steveNamespaces: steveTwoNamespaces})
			client := scopeClient()
			client.ListErrFor = map[string]error{"namespaces||": refusal}
			_, err := resolveScope(t.Context(), &fakeFactory{caller: client}, root.factory, "c-phmj7", flags, runtime.Project{})
			assert.Same(t, refusal, err)
			assert.Empty(t, root.paths)
		})
	}

	t.Run("the Steve API refuses too", func(t *testing.T) {
		t.Parallel()
		root := newPathRoot(nil)
		refusal := kubeStatusError(403, "Forbidden")
		client := scopeClient()
		client.ListErrFor = map[string]error{"namespaces||": refusal}
		_, err := resolveScope(t.Context(), &fakeFactory{caller: client}, root.factory, "c-phmj7", flags, runtime.Project{})
		assert.Same(t, refusal, err, "a Steve 404 gives the Kubernetes API's error")
	})
}

// listRoot is the root client factory of the access list tests: the Steve
// namespaces of a cluster from steve, every other path (the UserAttribute reads)
// from attrs.
type listRoot struct {
	steve *pathRoot
	attrs engine.RootClient
}

func (r listRoot) Root() (engine.RootClient, error) { return r, nil }

func (r listRoot) GetJSON(ctx context.Context, path string) ([]byte, error) {
	if strings.HasPrefix(path, "/k8s/clusters/") {
		return r.steve.GetJSON(ctx, path)
	}
	return r.attrs.GetJSON(ctx, path)
}

// TestListAllNamespacesReadsTheSteveNamespacesAfterA403 asserts that access
// list --all-namespaces, whose list of every namespace the Kubernetes API
// refuses, lists the namespaces the Steve API returns, read with the command's
// root client, and evaluates each of them; with --as the Steve read is still the
// caller's, and the only client sent as the other user is the one that sends
// the reviews.
func TestListAllNamespacesReadsTheSteveNamespacesAfterA403(t *testing.T) {
	t.Parallel()
	const steveNamespaces = "/k8s/clusters/c-phmj7/v1/namespaces"
	same := rules(false, rule([]any{"get"}, []any{""}, []any{"pods"}))

	t.Run("as the caller", func(t *testing.T) {
		t.Parallel()
		f := listFactory("user-vwq4j", scripted{resp: same}, scripted{resp: same})
		f.caller.ListErrFor = map[string]error{"namespaces||": kubeStatusError(403, "Forbidden")}
		steveRoot := newPathRoot(map[string]string{steveNamespaces: steveTwoNamespaces})
		res, err := NewList(f, listRoot{steve: steveRoot, attrs: attrRoot{f.caller}}, f.caller).(runtime.ReadCommand).Execute(t.Context(),
			fakeInput{strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true}}, nil)
		require.NoError(t, err)
		out := decodeList(t, res)
		require.Len(t, out.Namespaces, 2)
		assert.Equal(t, []string{"team-a", "team-b"}, []string{out.Namespaces[0].Namespace, out.Namespaces[1].Namespace})
		assert.Equal(t, []string{steveNamespaces}, steveRoot.paths)
		assert.Empty(t, f.Impersonated)
	})

	t.Run("with --as", func(t *testing.T) {
		t.Parallel()
		f := listFactory("user-vwq4j")
		f.caller.ListErrFor = map[string]error{"namespaces||": kubeStatusError(403, "Forbidden")}
		f.impersonated = map[string]*fakeClient{"u-abc12": {script: []scripted{{resp: http403("")}}}}
		local := localWith("u-abc12")
		local.Lists["clusterroletemplatebindings|c-phmj7|"] = &unstructured.UnstructuredList{}
		local.Lists["projectroletemplatebindings||"] = &unstructured.UnstructuredList{}
		steveRoot := newPathRoot(map[string]string{steveNamespaces: steveTwoNamespaces})
		res, err := NewList(f, listRoot{steve: steveRoot, attrs: attrRoot{local}}, local).(runtime.ReadCommand).Execute(t.Context(),
			fakeInput{strs: map[string]string{"cluster": "prod", "as": "u-abc12"}, bools: map[string]bool{"all-namespaces": true}}, nil)
		require.NoError(t, err)
		out := decodeList(t, res)
		assert.True(t, scopeJSON(t, out.Scope)["allNamespaces"].(bool))
		assert.Equal(t, []string{steveNamespaces}, steveRoot.paths, "the namespaces are the caller's, whichever user --as sets")
	})
}

// TestListNamespaceFlagReadsTheNamespaceAsTheCaller asserts that with --as the
// GET of the typed --namespace is sent with the caller's client: the client of
// the other user fails every GET.
func TestListNamespaceFlagReadsTheNamespaceAsTheCaller(t *testing.T) {
	t.Parallel()
	f := listFactory("user-vwq4j")
	f.impersonated = map[string]*fakeClient{"u-abc12": {script: []scripted{{resp: http403("")}}, GetErr: errors.New("the namespace was read as the other user")}}
	local := localWith("u-abc12")
	local.Lists["clusterroletemplatebindings|c-phmj7|"] = &unstructured.UnstructuredList{}
	local.Lists["projectroletemplatebindings||"] = &unstructured.UnstructuredList{}
	res, err := NewList(f, attrRootsFor(local), local).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a", "as": "u-abc12"}), nil)
	require.NoError(t, err)
	assert.Equal(t, "team-a", decodeList(t, res).Scope.Namespace)
}
