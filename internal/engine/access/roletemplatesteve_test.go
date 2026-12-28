package access

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
)

const steveRoleTemplatesPath = "/v1/management.cattle.io.roletemplates"

// proxyRefusal is the error of Rancher's proxy to the local cluster for a
// caller who cannot get the local cluster: a 403 with no Kubernetes Status.
func proxyRefusal() error {
	status := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusForbidden}}
	return clierr.New(clierr.CodeRBAC, "the server refused the request").WithCause(status)
}

// steveRoleTemplates is a root client that serves one role template by name
// the way the Steve API does, and records the paths. refuse, when not zero, is
// the status of every response.
type steveRoleTemplates struct {
	mu     sync.Mutex
	items  map[string]map[string]any
	refuse int
	paths  []string
}

func (s *steveRoleTemplates) GetJSON(_ context.Context, path string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = append(s.paths, path)
	if s.refuse == 0 {
		if name, ok := strings.CutPrefix(path, steveRoleTemplatesPath+"/"); ok {
			if item, ok := s.items[name]; ok {
				return json.Marshal(item)
			}
		}
	}
	status := http.StatusNotFound
	if s.refuse != 0 {
		status = s.refuse
	}
	return nil, clierr.FromResponse("rancher root GET "+path, http.MethodGet, status, nil, &clierr.Request{})
}

func (s *steveRoleTemplates) Root() (engine.RootClient, error) { return s, nil }

func (s *steveRoleTemplates) requested() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

// steveRoleTemplate is a role template as Steve returns it.
func steveRoleTemplate(name string, extra map[string]any) map[string]any {
	obj := map[string]any{
		"id": name, "type": "management.cattle.io.roletemplate", "links": map[string]any{"self": "x"},
		"apiVersion": "management.cattle.io/v3", "kind": "RoleTemplate",
		"metadata": map[string]any{"name": name, "fields": []any{name}, "relationships": nil},
	}
	maps.Copy(obj, extra)
	return obj
}

// refusedChain is the management client and the downstream client of the
// GlobalRole chain of user-a, and the walker over them: the GlobalRole admin
// inherits the role template cluster-owner, which inherits the external role
// template edit. The management client responds to the Get of each role
// template with the proxy's refusal.
func refusedChain(t *testing.T, roots engine.RootClientFactory, refused ...string) *chainWalker {
	t.Helper()
	mgmt := &fakeClient{
		Objects: map[string]*unstructured.Unstructured{
			"grb-1": chainObj("management.cattle.io/v3", "GlobalRoleBinding", "", "grb-1", nil, nil, map[string]any{"userName": "user-a", "globalRoleName": "admin"}),
			"admin": chainObj("management.cattle.io/v3", "GlobalRole", "", "admin", nil, nil, map[string]any{"inheritedClusterRoles": []any{"cluster-owner"}}),
		},
		GetErrFor: map[string]error{},
	}
	for _, name := range refused {
		mgmt.GetErrFor[name] = proxyRefusal()
	}
	down := &fakeClient{Objects: map[string]*unstructured.Unstructured{
		"globaladmin-user-a": chainObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "globaladmin-user-a", nil,
			map[string]string{crbGlobalRoleAnnotation: "admin", crbGlobalRoleBindingAnnotation: "grb-1"},
			map[string]any{"roleRef": rbacRoleRef("ClusterRole", "cluster-admin"), "subjects": []any{rbacSubject("User", "user-a", "")}}),
		"cluster-admin": chainObj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "cluster-admin", nil, nil, map[string]any{"rules": []any{map[string]any{"apiGroups": []any{"*"}, "resources": []any{"*"}, "verbs": []any{"*"}}}}),
	}}
	return newChainWalker(t.Context(), down, mgmt, "c-1", chainSubject{Kind: KindUser, Name: "user-a", ID: "user-a"}, explainQuestion(), roots)
}

const globalAdminReason = `RBAC: allowed by ClusterRoleBinding "globaladmin-user-a" of ClusterRole "cluster-admin" to User "user-a"`

// TestChainReadsRoleTemplatesThroughSteveAfterTheProxyRefuses asserts that
// the chain of a caller that Rancher's proxy to the local cluster refuses the
// role templates is complete: each role template is read through the Steve API
// after the Kubernetes 403, the inherited one included, and each Steve request
// is counted with the Kubernetes requests.
// Mutation: the walker does not count the Steve request; the walker reads
// role templates with the Kubernetes client only.
func TestChainReadsRoleTemplatesThroughSteveAfterTheProxyRefuses(t *testing.T) {
	t.Parallel()
	steve := &steveRoleTemplates{items: map[string]map[string]any{
		"cluster-owner": steveRoleTemplate("cluster-owner", map[string]any{"roleTemplateNames": []any{"edit"}}),
		"edit":          steveRoleTemplate("edit", map[string]any{"external": true}),
	}}
	w := refusedChain(t, steve, "cluster-owner", "edit")
	root, state := w.explainAllowed(globalAdminReason)
	require.NotNil(t, root)
	assert.Equal(t, chainComplete, state, "%v", w.issues)
	assert.Empty(t, w.issues)
	require.Len(t, root.Children, 2)
	role := root.Children[1].Children[0].Children[0]
	assert.Equal(t, nodeRoleTemplate, role.Kind)
	assert.Equal(t, "cluster-owner", role.Name)
	assert.Equal(t, "inherits RoleTemplate edit", role.Note)
	require.Len(t, role.Children, 1)
	assert.Equal(t, "external: binds the cluster's own ClusterRole edit", role.Children[0].Note)
	assert.Equal(t, []string{steveRoleTemplatesPath + "/cluster-owner", steveRoleTemplatesPath + "/edit"}, steve.requested())
	assert.Equal(t, 8, w.requests, "binding, role, GRB, GlobalRole and two RoleTemplates through the Kubernetes API, then the two RoleTemplates through Steve")
}

// TestChainReportsTheSteveErrorWhenSteveFails asserts that when the Steve API
// responds with 500 for a role template after the Kubernetes 403, the chain
// is partial, its issue has the code and message of the Steve error and not
// those of the Kubernetes error, and the Steve request is counted.
// Mutation: the issue has the Kubernetes error for every Steve error.
func TestChainReportsTheSteveErrorWhenSteveFails(t *testing.T) {
	t.Parallel()
	steve := &steveRoleTemplates{refuse: http.StatusInternalServerError}
	w := refusedChain(t, steve, "cluster-owner")
	root, state := w.explainAllowed(globalAdminReason)
	require.NotNil(t, root)
	assert.Equal(t, chainPartial, state)
	require.Len(t, w.issues, 1)
	issue := w.issues[0]
	assert.Equal(t, stageManagementRead, issue.Stage)
	assert.Equal(t, "RoleTemplate cluster-owner", issue.Object)
	assert.NotEqual(t, clierr.CodeRBAC, issue.Code)
	assert.NotEqual(t, "the server refused the request", issue.Message)
	assert.Equal(t, []string{steveRoleTemplatesPath + "/cluster-owner"}, steve.requested())
	assert.Equal(t, 6, w.requests, "the Steve request is counted")
}

// TestChainKeepsTheKubernetesErrorWhenSteveRefusesToo asserts that when the
// Steve API responds with 403 or 404 for a role template, the chain is partial
// and its issue has the code and message of the Kubernetes error, and that a
// Kubernetes error other than 403, and a walker with no root client, send no
// Steve request.
// Mutation: read Steve after any Kubernetes error; remove the nil check of
// roots.
func TestChainKeepsTheKubernetesErrorWhenSteveRefusesToo(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		steve := &steveRoleTemplates{refuse: status}
		w := refusedChain(t, steve, "cluster-owner")
		root, state := w.explainAllowed(globalAdminReason)
		require.NotNil(t, root)
		assert.Equal(t, chainPartial, state, "Steve %d", status)
		require.Len(t, w.issues, 1, "Steve %d", status)
		issue := w.issues[0]
		assert.Equal(t, stageManagementRead, issue.Stage)
		assert.Equal(t, "RoleTemplate cluster-owner", issue.Object)
		assert.Equal(t, clierr.CodeRBAC, issue.Code)
		assert.Equal(t, "the server refused the request", issue.Message)
		assert.Equal(t, []string{steveRoleTemplatesPath + "/cluster-owner"}, steve.requested())
		assert.Equal(t, 6, w.requests, "the Steve request is counted")
	}

	steve := &steveRoleTemplates{items: map[string]map[string]any{"cluster-owner": steveRoleTemplate("cluster-owner", nil)}}
	w := refusedChain(t, steve)
	_, state := w.explainAllowed(globalAdminReason)
	assert.Equal(t, chainPartial, state, "the Kubernetes API has no such role template: it responds with NOT_FOUND")
	assert.Empty(t, steve.requested(), "a Kubernetes error that is not a 403 sends no Steve request")
	assert.Equal(t, 5, w.requests)

	w = refusedChain(t, nil, "cluster-owner")
	_, state = w.explainAllowed(globalAdminReason)
	assert.Equal(t, chainPartial, state)
	assert.Equal(t, 5, w.requests, "with no root client the walker sends no Steve request and counts none")
}
