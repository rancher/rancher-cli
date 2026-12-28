package rbac

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const steveRoleTemplatesPath = "/v1/management.cattle.io.roletemplates"

// proxyRefusal is the error of Rancher's proxy to the local cluster for a
// caller who cannot get the local cluster: a 403 with no Kubernetes Status.
func proxyRefusal() error {
	status := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusForbidden}}
	return clierr.New(clierr.CodeRBAC, "the server refused the request").WithCause(status)
}

// refusedRoleTemplates is a fakeClient whose Get and List of role templates
// respond with the proxy's refusal, and that counts them.
type refusedRoleTemplates struct {
	*fakeClient
	mu    sync.Mutex
	gets  int
	lists int
}

func (c *refusedRoleTemplates) Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if gvr.Resource == "roletemplates" {
		c.mu.Lock()
		c.gets++
		c.mu.Unlock()
		return nil, proxyRefusal()
	}
	return c.fakeClient.Get(ctx, gvr, ns, name)
}

func (c *refusedRoleTemplates) List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	if gvr.Resource == "roletemplates" {
		c.mu.Lock()
		c.lists++
		c.mu.Unlock()
		return nil, proxyRefusal()
	}
	return c.fakeClient.List(ctx, gvr, ns, selector)
}

// steveRoleTemplates is a root client that serves role templates the way the
// Steve API does: the collection with the objects under data, and one object
// by name. A name it does not have, and any path when refuse is not zero,
// respond with that status, and so does the collection when failList is not
// zero. A request for cancelOn calls cancel and returns the error of the
// context.
type steveRoleTemplates struct {
	mu       sync.Mutex
	items    []map[string]any
	refuse   int
	failList int
	cancelOn string
	cancel   context.CancelFunc
	paths    []string
}

func (s *steveRoleTemplates) GetJSON(ctx context.Context, path string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = append(s.paths, path)
	if s.cancelOn != "" && path == s.cancelOn {
		s.cancel()
		return nil, ctx.Err()
	}
	if s.failList != 0 && path == steveRoleTemplatesPath {
		return nil, clierr.FromResponse("rancher root GET "+path, http.MethodGet, s.failList, nil, &clierr.Request{})
	}
	if s.refuse != 0 {
		return nil, clierr.FromResponse("rancher root GET "+path, http.MethodGet, s.refuse, nil, &clierr.Request{})
	}
	if path == steveRoleTemplatesPath {
		return json.Marshal(map[string]any{"type": "collection", "data": s.items, "count": len(s.items), "revision": "1"})
	}
	if name, ok := strings.CutPrefix(path, steveRoleTemplatesPath+"/"); ok {
		for _, item := range s.items {
			if item["id"] == name {
				return json.Marshal(item)
			}
		}
	}
	return nil, clierr.FromResponse("rancher root GET "+path, http.MethodGet, http.StatusNotFound, nil, &clierr.Request{})
}

func (s *steveRoleTemplates) Root() (engine.RootClient, error) { return s, nil }

func (s *steveRoleTemplates) requested() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

// steveRoleTemplate is a role template as Steve returns it.
func steveRoleTemplate(name, context string, extra map[string]any) map[string]any {
	obj := map[string]any{
		"id": name, "type": "management.cattle.io.roletemplate", "links": map[string]any{"self": "x"},
		"apiVersion": "management.cattle.io/v3", "kind": "RoleTemplate",
		"metadata":    map[string]any{"name": name, "fields": []any{name}, "relationships": nil},
		"displayName": name,
	}
	if context != "" {
		obj["context"] = context
	}
	maps.Copy(obj, extra)
	return obj
}

// steveLockedCandidateTemplates are the role templates of
// lockedCandidateTemplates, as Steve lists them.
func steveLockedCandidateTemplates() []map[string]any {
	var out []map[string]any
	for _, rt := range lockedCandidateTemplates().Items {
		ctx, _, _ := unstructured.NestedString(rt.Object, "context")
		extra := map[string]any{}
		for k, v := range rt.Object {
			if k != "metadata" && k != "context" && k != "displayName" {
				extra[k] = v
			}
		}
		out = append(out, steveRoleTemplate(rt.GetName(), ctx, extra))
	}
	return out
}

func refusedGrantClient(globals *unstructured.UnstructuredList) *refusedRoleTemplates {
	c := &fakeClient{
		users:       []map[string]any{userObj("u-abc", "Alice", "alice", "local://u-abc")},
		gets:        map[string]*unstructured.Unstructured{"c-x/p-x": projectGetObj("p-x")},
		allowCreate: true,
	}
	if globals != nil {
		c.listsByGVR = map[string]*unstructured.UnstructuredList{"globalroles": globals}
	}
	return &refusedRoleTemplates{fakeClient: c}
}

func grantInput(role string, scope map[string]string, global bool) stubInput {
	in := stubInput{strings: map[string]string{"role": role}, args: []string{"u-abc"}}
	maps.Copy(in.strings, scope)
	if global {
		in.bools = map[string]bool{"global": true}
	}
	return in
}

func planGrantAs(t *testing.T, client engine.ClusterClient, roots engine.RootClientFactory, role string, scope map[string]string, global bool) (safety.Effect, error) {
	t.Helper()
	eff, _, err := planGrant(t, NewGrant(fakeFactory{c: client}, roots), grantInput(role, scope, global))
	return eff, err
}

// TestGrantReadsRoleTemplatesThroughSteveAfterTheProxyRefuses asserts that
// grant at project and cluster scope, for a caller that Rancher's proxy to the
// local cluster refuses, reads the role template through the Steve API: a
// role template of another context or with none ends with NOT_FOUND and
// candidates before any create is sent, a hidden one is planned with the
// warning, and one with the scope's context is planned with none.
// Mutation: grant reads role templates through the client only.
func TestGrantReadsRoleTemplatesThroughSteveAfterTheProxyRefuses(t *testing.T) {
	t.Parallel()
	templates := steveLockedCandidateTemplates()
	project := map[string]string{"project": "p-x", "cluster": "c-x"}
	cluster := map[string]string{"cluster": "c-x"}
	projectPool := []string{"project-false", "project-hidden-false", "project-hidden-string", "project-open"}
	clusterPool := []string{"cluster-false", "cluster-open", "cluster-parent-of-locked"}

	t.Run("wrong context", func(t *testing.T) {
		t.Parallel()
		client := refusedGrantClient(nil)
		steve := &steveRoleTemplates{items: templates}
		_, err := planGrantAs(t, client, steve, "cluster-open", project, false)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "want a *clierr.Error, got %v", err)
		assert.Equal(t, clierr.CodeNotFound, ce.Code)
		assert.Contains(t, ce.Message, "is a cluster role, not usable at project scope")
		assert.Equal(t, projectPool, candidateIDs(ce))
		assert.Zero(t, client.createCalls, "no create is sent")
		assert.Equal(t, []string{steveRoleTemplatesPath + "/cluster-open", steveRoleTemplatesPath}, steve.requested())
	})
	t.Run("no context", func(t *testing.T) {
		t.Parallel()
		client := refusedGrantClient(nil)
		_, err := planGrantAs(t, client, &steveRoleTemplates{items: templates}, "orphan-locked", cluster, false)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "want a *clierr.Error, got %v", err)
		assert.Contains(t, ce.Message, "has no context")
		assert.Equal(t, clusterPool, candidateIDs(ce))
		assert.Zero(t, client.createCalls)
	})
	t.Run("hidden", func(t *testing.T) {
		t.Parallel()
		client := refusedGrantClient(nil)
		eff, err := planGrantAs(t, client, &steveRoleTemplates{items: templates}, "project-hidden", project, false)
		require.NoError(t, err)
		assert.Equal(t, []string{hiddenRoleWarning("project-hidden")}, eff.Warnings)
		assert.Equal(t, 1, client.createCalls, "the binding is planned with the server's dry-run")
	})
	t.Run("right context", func(t *testing.T) {
		t.Parallel()
		client := refusedGrantClient(nil)
		steve := &steveRoleTemplates{items: templates}
		eff, err := planGrantAs(t, client, steve, "cluster-open", cluster, false)
		require.NoError(t, err)
		assert.Empty(t, eff.Warnings)
		assert.Equal(t, 1, client.createCalls)
		assert.Equal(t, []string{steveRoleTemplatesPath + "/cluster-open"}, steve.requested())
	})
}

// TestGrantGoesOnToTheDryRunWhenSteveFailsOrRefuses asserts that,
// after the proxy refuses the read, a Steve 404 for the role template (Steve
// responds with 404 for a missing one and can for one that the caller may not
// get), a Steve 403 and a Steve 500 give no NOT_FOUND, no candidates and no
// warning: grant goes on to the server's dry-run, which decides, as it does
// when the Kubernetes API responds with 403 and Steve is not read.
// Mutation: GetRoleTemplate returns NOT_FOUND for a Steve 404.
func TestGrantGoesOnToTheDryRunWhenSteveFailsOrRefuses(t *testing.T) {
	t.Parallel()
	project := map[string]string{"project": "p-x", "cluster": "c-x"}
	tests := []struct {
		name  string
		steve *steveRoleTemplates
		role  string
	}{
		{name: "a role that Steve does not have", steve: &steveRoleTemplates{items: steveLockedCandidateTemplates()}, role: "no-such-role"},
		{name: "Steve refuses too", steve: &steveRoleTemplates{refuse: http.StatusForbidden}, role: "project-open"},
		{name: "Steve fails", steve: &steveRoleTemplates{refuse: http.StatusInternalServerError}, role: "project-open"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := refusedGrantClient(nil)
			eff, err := planGrantAs(t, client, tt.steve, tt.role, project, false)
			require.NoError(t, err)
			assert.Empty(t, eff.Warnings)
			assert.Equal(t, 1, client.createCalls, "the dry-run is sent")
			assert.Equal(t, 1, client.gets)
			assert.Equal(t, []string{steveRoleTemplatesPath + "/" + tt.role}, tt.steve.requested())
		})
	}
}

// TestGrantWithNoRootClientDegradesAsBefore asserts that grant built with no
// root client plans the binding after the proxy's refusal, with no check of the
// role and no warning.
// Mutation: remove the nil check of roots.
func TestGrantWithNoRootClientDegradesAsBefore(t *testing.T) {
	t.Parallel()
	client := refusedGrantClient(nil)
	eff, err := planGrantAs(t, client, nil, "project-open", map[string]string{"project": "p-x", "cluster": "c-x"}, false)
	require.NoError(t, err)
	assert.Empty(t, eff.Warnings)
	assert.Equal(t, 1, client.createCalls)
}

// TestGrantGlobalCandidatesReadRoleTemplatesThroughSteve asserts that the
// candidates of NOT_FOUND at global scope, for a caller that the proxy
// refuses, list the global roles through the client and the role templates
// through the Steve API. A global role that inherits an unlocked role template
// is a candidate and one that inherits a locked or missing one is not.
// Mutation: rolePoolAtScope lists role templates with the client.
func TestGrantGlobalCandidatesReadRoleTemplatesThroughSteve(t *testing.T) {
	t.Parallel()
	client := refusedGrantClient(lockedCandidateGlobalRoles())
	steve := &steveRoleTemplates{items: steveLockedCandidateTemplates()}
	_, err := planGrantAs(t, client, steve, "zzz-none", nil, true)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "want a *clierr.Error, got %v", err)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	assert.Equal(t, []string{"global-open", "global-empty-list", "global-inherits-open", "global-inherits-hidden", "global-inherits-false", "global-inherits-parent-of-locked"}, candidateIDs(ce))
	assert.Equal(t, []string{steveRoleTemplatesPath}, steve.requested())
	assert.Equal(t, 1, client.lists, "the client lists the role templates once and is refused; the global roles come from the embedded client")
	assert.Zero(t, client.createCalls)
}

// TestGrantStaysQuietWhenSteveRefusesTheListToo asserts that when the Steve
// list is refused or fails, the candidates at global scope are the global roles
// that inherit no role template, as when the list fails for any other reason.
func TestGrantStaysQuietWhenSteveRefusesTheListToo(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		client := refusedGrantClient(lockedCandidateGlobalRoles())
		steve := &steveRoleTemplates{refuse: status}
		_, err := planGrantAs(t, client, steve, "zzz-none", nil, true)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "want a *clierr.Error, got %v", err)
		assert.Equal(t, clierr.CodeNotFound, ce.Code, "Steve %d", status)
		assert.Equal(t, []string{"global-open", "global-empty-list"}, candidateIDs(ce), "Steve %d: only the global roles that inherit no role template", status)
	}
}

// TestGrantListsNoCandidatesWhenTheSteveListFails asserts that a role template
// of another context, read through the Steve API, ends with NOT_FOUND and no
// candidates when the Steve list of the candidates is refused or fails, and
// that no create is sent.
func TestGrantListsNoCandidatesWhenTheSteveListFails(t *testing.T) {
	t.Parallel()
	project := map[string]string{"project": "p-x", "cluster": "c-x"}
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		client := refusedGrantClient(nil)
		steve := &steveRoleTemplates{items: steveLockedCandidateTemplates(), failList: status}
		_, err := planGrantAs(t, client, steve, "cluster-open", project, false)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "want a *clierr.Error, got %v", err)
		assert.Equal(t, clierr.CodeNotFound, ce.Code, "Steve %d", status)
		assert.Contains(t, ce.Message, "is a cluster role, not usable at project scope")
		assert.Empty(t, ce.Candidates, "Steve %d", status)
		assert.Zero(t, client.createCalls)
		assert.Equal(t, []string{steveRoleTemplatesPath + "/cluster-open", steveRoleTemplatesPath}, steve.requested())
	}
}

// TestGrantReturnsACancelledContextFromTheSteveReads asserts that grant ends
// with the error of the context when the context is cancelled during the Steve
// read of the role template, of the candidates at project scope or of the
// role templates at global scope, and sends no create.
// Mutation: checkRole or rolePoolAtScope degrades on a cancelled context.
func TestGrantReturnsACancelledContextFromTheSteveReads(t *testing.T) {
	t.Parallel()
	project := map[string]string{"project": "p-x", "cluster": "c-x"}
	tests := []struct {
		name     string
		role     string
		scope    map[string]string
		global   bool
		cancelOn string
	}{
		{name: "the role template", role: "project-open", scope: project, cancelOn: steveRoleTemplatesPath + "/project-open"},
		{name: "the candidates at project scope", role: "cluster-open", scope: project, cancelOn: steveRoleTemplatesPath},
		{name: "the role templates at global scope", role: "zzz-none", global: true, cancelOn: steveRoleTemplatesPath},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := refusedGrantClient(lockedCandidateGlobalRoles())
			in := grantInput(tt.role, tt.scope, tt.global)
			ctx, cancel := context.WithCancel(typedProjectContext(t, in))
			defer cancel()
			steve := &steveRoleTemplates{items: steveLockedCandidateTemplates(), cancelOn: tt.cancelOn, cancel: cancel}
			mc, ok := NewGrant(fakeFactory{c: client}, steve).(runtime.MutatingCommand)
			require.True(t, ok)
			_, _, err := mc.Plan(ctx, in)
			require.ErrorIs(t, err, context.Canceled)
			assert.Zero(t, client.createCalls)
			assert.Equal(t, tt.cancelOn, steve.requested()[len(steve.requested())-1])
		})
	}
}

// cancelOnList is a client whose List of resource cancels the context and
// returns its error.
type cancelOnList struct {
	*refusedRoleTemplates
	resource string
	cancel   context.CancelFunc
}

func (c *cancelOnList) List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	if gvr.Resource != c.resource {
		return c.refusedRoleTemplates.List(ctx, gvr, ns, selector)
	}
	c.cancel()
	return nil, ctx.Err()
}

// TestGrantReturnsACancelledContextFromTheGlobalRoleList asserts that grant
// at global scope ends with the error of the context when the context is
// cancelled during the list of the global roles, and sends no create.
// Mutation: rolePoolAtScope degrades on a cancelled context.
func TestGrantReturnsACancelledContextFromTheGlobalRoleList(t *testing.T) {
	t.Parallel()
	in := grantInput("zzz-none", nil, true)
	ctx, cancel := context.WithCancel(typedProjectContext(t, in))
	defer cancel()
	client := &cancelOnList{refusedRoleTemplates: refusedGrantClient(lockedCandidateGlobalRoles()), resource: "globalroles", cancel: cancel}
	steve := &steveRoleTemplates{items: steveLockedCandidateTemplates()}
	mc, ok := NewGrant(fakeFactory{c: client}, steve).(runtime.MutatingCommand)
	require.True(t, ok)
	_, _, err := mc.Plan(ctx, in)
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, client.createCalls)
	assert.Empty(t, steve.requested())
}
