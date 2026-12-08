package projects

import (
	"errors"
	"net/http"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// moveRoleBindingsWarning is the first preview warning of a move of team-a
// from p-2 to p-1.
const moveRoleBindingsWarning = "team-a moves from project p-2 to project p-1: Rancher creates the role bindings of p-1's members in team-a, deletes those of p-2's members, and replaces the copies of p-2's project-scoped secrets with p-1's"

// moveResourceQuotaWarning is the preview warning of a move of team-a to
// p-1 when a resource quota or default limits apply.
const moveResourceQuotaWarning = "Rancher can create, change or delete team-a's ResourceQuota and can create or change its LimitRange: each is built from p-1's defaults, and a value in team-a's field.cattle.io/resourceQuota or field.cattle.io/containerDefaultResourceLimit annotation, which can still contain the defaults of a project team-a was in, takes precedence; Rancher deletes the ResourceQuota unless p-1 sets a resource quota and a default resource quota for namespaces"

// moveInput is the input of a move of ns to the project web on c-x.
func moveInput(ns string) in {
	return in{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{ns}}
}

// planMove plans a move of the namespace ns, in client, to target.
func planMove(t *testing.T, client *membershipClient, target runtime.Project, ns string) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	target.Cluster = "c-x"
	return planMembership(t, runtime.WithProject(t.Context(), target), NewMoveNamespace(stubFactory{c: client}, completion.Source{}), moveInput(ns))
}

// TestMoveNamespaceWritesMembershipInOneUpdate asserts a namespace in
// another project is moved by one update that carries the project fields
// SetMembership writes for the target, bound to the resourceVersion read.
func TestMoveNamespaceWritesMembershipInOneUpdate(t *testing.T) {
	t.Parallel()
	client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{"team-a": namespaceObj("team-a", "p-2")}}

	eff, exec, err := planMove(t, client, runtime.Project{ID: "p-1"}, "team-a")
	require.NoError(t, err)
	require.NotNil(t, exec)
	assert.Equal(t, safety.ActionUpdate, eff.Action)
	assert.Equal(t, "namespaces/team-a", eff.Target)
	assert.False(t, eff.Destructive)
	assert.True(t, eff.Reversible)
	assert.Equal(t, safety.PreviewServerDryRun, eff.PreviewSource)

	want := namespaceObj("team-a", "p-2")
	SetMembership(want, "c-x", "p-1")
	assert.Equal(t, want.Object, client.updated.Object, "the preview sends what SetMembership writes")

	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []bool{true, false}, client.updateDryRuns, "one dry-run, then one update")
	assert.Equal(t, want.Object, client.updated.Object, "the update sends what SetMembership writes")
	assert.Equal(t, "namespace/team-a patched\n  moved from project p-2 to project p-1\n", res.Text)
}

// TestMoveNamespaceEffectNamesBothProjects asserts the preview diff shows
// the project fields going from the old project to the target, and the
// warning names both projects.
func TestMoveNamespaceEffectNamesBothProjects(t *testing.T) {
	t.Parallel()
	client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{"team-a": namespaceObj("team-a", "p-2")}}

	eff, _, err := planMove(t, client, runtime.Project{ID: "p-1"}, "team-a")
	require.NoError(t, err)
	assert.Equal(t, []safety.DiffEntry{
		{Path: "/metadata/annotations/field.cattle.io~1projectId", From: "c-x:p-2", To: "c-x:p-1"},
		{Path: "/metadata/labels/field.cattle.io~1projectId", From: "p-2", To: "p-1"},
	}, eff.Diff)
	assert.Equal(t, []string{moveRoleBindingsWarning}, eff.Warnings)
}

// TestMoveNamespaceAlreadyInTargetIsEmptyDiff asserts a namespace already
// in the target project previews no change, carries no warning, and its
// result says it is already in the project.
func TestMoveNamespaceAlreadyInTargetIsEmptyDiff(t *testing.T) {
	t.Parallel()
	client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{"team-a": namespaceObj("team-a", "p-1")}}

	eff, exec, err := planMove(t, client, runtime.Project{ID: "p-1", ResourceQuota: true}, "team-a")
	require.NoError(t, err)
	assert.Empty(t, eff.Diff)
	assert.Empty(t, eff.Warnings)

	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "namespace/team-a patched\n  already in project p-1\n", res.Text)
}

// TestMoveNamespaceInNoProjectAddsIt asserts a namespace in no project gets
// the write and the result of project add-namespace.
func TestMoveNamespaceInNoProjectAddsIt(t *testing.T) {
	t.Parallel()
	client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{"team-a": namespaceObj("team-a", "")}}

	eff, exec, err := planMove(t, client, runtime.Project{ID: "p-1"}, "team-a")
	require.NoError(t, err)
	assert.Empty(t, eff.Warnings)
	want := namespaceObj("team-a", "")
	SetMembership(want, "c-x", "p-1")
	assert.Equal(t, want.Object, client.updated.Object)

	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "namespace/team-a patched\n  added to project p-1\n", res.Text)
}

// TestMoveNamespaceOfAnotherClusterIsInNoProject asserts a namespace whose
// project value names another cluster is in no project here: it is added,
// with no warning.
func TestMoveNamespaceOfAnotherClusterIsInNoProject(t *testing.T) {
	t.Parallel()
	ns := namespaceObj("team-a", "")
	SetMembership(ns, "c-def", "p-2")
	client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{"team-a": ns}}

	eff, exec, err := planMove(t, client, runtime.Project{ID: "p-1"}, "team-a")
	require.NoError(t, err)
	assert.Empty(t, eff.Warnings)
	assert.True(t, IsMember(client.updated, "c-x", "p-1"))

	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "namespace/team-a patched\n  added to project p-1\n", res.Text)
}

// TestMoveNamespaceResourceQuotaWarning asserts the resource quota warning
// comes after the role binding warning when the target project sets
// resourceQuota or containerDefaultResourceLimit, or the namespace carries
// its own resource quota or default limit annotation, and is absent
// otherwise. A namespace in no project gets the same warning under the same
// conditions and no other.
func TestMoveNamespaceResourceQuotaWarning(t *testing.T) {
	t.Parallel()
	withAnnotationIn := func(project, key string) *unstructured.Unstructured {
		ns := namespaceObj("team-a", project)
		_ = unstructured.SetNestedField(ns.Object, `{"limit":{"limitsCpu":"1"}}`, "metadata", "annotations", key)
		return ns
	}
	withAnnotation := func(key string) *unstructured.Unstructured { return withAnnotationIn("p-2", key) }
	tests := []struct {
		name   string
		target runtime.Project
		ns     *unstructured.Unstructured
		want   []string
	}{
		{"target with a resource quota", runtime.Project{ID: "p-1", ResourceQuota: true}, namespaceObj("team-a", "p-2"),
			[]string{moveRoleBindingsWarning, moveResourceQuotaWarning}},
		{"target with default limits", runtime.Project{ID: "p-1", ContainerDefaultResourceLimit: true}, namespaceObj("team-a", "p-2"),
			[]string{moveRoleBindingsWarning, moveResourceQuotaWarning}},
		{"namespace with its own resource quota", runtime.Project{ID: "p-1"}, withAnnotation("field.cattle.io/resourceQuota"),
			[]string{moveRoleBindingsWarning, moveResourceQuotaWarning}},
		{"namespace with its own default limit", runtime.Project{ID: "p-1"}, withAnnotation("field.cattle.io/containerDefaultResourceLimit"),
			[]string{moveRoleBindingsWarning, moveResourceQuotaWarning}},
		{"no resource quota anywhere", runtime.Project{ID: "p-1"}, namespaceObj("team-a", "p-2"),
			[]string{moveRoleBindingsWarning}},
		{"no project, target with a resource quota", runtime.Project{ID: "p-1", ResourceQuota: true}, namespaceObj("team-a", ""),
			[]string{moveResourceQuotaWarning}},
		{"no project, target with default limits", runtime.Project{ID: "p-1", ContainerDefaultResourceLimit: true}, namespaceObj("team-a", ""),
			[]string{moveResourceQuotaWarning}},
		{"no project, namespace with its own resource quota", runtime.Project{ID: "p-1"}, withAnnotationIn("", "field.cattle.io/resourceQuota"),
			[]string{moveResourceQuotaWarning}},
		{"no project, namespace with its own default limit", runtime.Project{ID: "p-1"}, withAnnotationIn("", "field.cattle.io/containerDefaultResourceLimit"),
			[]string{moveResourceQuotaWarning}},
		{"no project, no resource quota anywhere", runtime.Project{ID: "p-1"}, namespaceObj("team-a", ""), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{"team-a": tt.ns}}
			eff, _, err := planMove(t, client, tt.target, "team-a")
			require.NoError(t, err)
			if tt.want == nil {
				assert.Empty(t, eff.Warnings)
				return
			}
			assert.Equal(t, tt.want, eff.Warnings)
		})
	}
}

// TestMoveNamespaceRefusesAFleetNamespace asserts a namespace Rancher's
// IsFleetNamespace test matches is refused with a VALIDATION error before
// any write or dry run: for each name the test lists and for the
// fleet.cattle.io/managed label with the value "true". The only request is
// the read of the namespace. The refusal holds whether the namespace is in
// another project, in no project or already in the target project. A
// namespace with that label set to another value, or with a similar name, is
// planned as any other.
func TestMoveNamespaceRefusesAFleetNamespace(t *testing.T) {
	t.Parallel()
	labeled := func(name, value string) *unstructured.Unstructured {
		ns := namespaceObj(name, "p-2")
		_ = unstructured.SetNestedField(ns.Object, value, "metadata", "labels", "fleet.cattle.io/managed")
		return ns
	}
	tests := []struct {
		name  string
		ns    *unstructured.Unstructured
		fleet bool
	}{
		{"fleet-local", namespaceObj("fleet-local", "p-2"), true},
		{"fleet-default", namespaceObj("fleet-default", "p-2"), true},
		{"cattle-fleet-clusters-system", namespaceObj("cattle-fleet-clusters-system", "p-2"), true},
		{"label true", labeled("team-b", "true"), true},
		{"in no project", namespaceObj("fleet-default", ""), true},
		{"already in the target project", namespaceObj("fleet-default", "p-1"), true},
		{"label false", labeled("team-c", "false"), false},
		{"similar name", namespaceObj("cattle-fleet-system", "p-2"), false},
	}
	for _, tt := range tests {
		name := tt.ns.GetName()
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client, srv := newNamespaceClient(t, served(tt.ns))
			_, exec, err := planMembership(t, projectCtx(t, "p-1"), NewMoveNamespace(stubFactory{c: client}, completion.Source{}), moveInput(name))
			if !tt.fleet {
				require.NoError(t, err)
				require.NotNil(t, exec)
				return
			}
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, name+" is a Fleet namespace; project move-namespace does not move it", ce.Message)
			assert.Nil(t, exec)
			assert.Equal(t, []string{http.MethodGet + " " + namespacesPath + "/" + name}, srv.requests(), "only the read of the namespace")
		})
	}
}

// TestMoveNamespaceIsBoundToTheReadResourceVersion asserts the preview and
// the update carry the resourceVersion of the namespace read.
func TestMoveNamespaceIsBoundToTheReadResourceVersion(t *testing.T) {
	t.Parallel()
	ns := namespaceObj("team-a", "p-2")
	ns.SetResourceVersion("42")
	client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{"team-a": ns}}

	eff, exec, err := planMove(t, client, runtime.Project{ID: "p-1"}, "team-a")
	require.NoError(t, err)
	assert.Equal(t, "42", eff.ResourceVersion)
	assert.True(t, eff.ConflictDetection)
	_, err = exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "42", client.updated.GetResourceVersion())
}

// TestMoveNamespaceWithoutProjectOnTheContextIsAnInternalError asserts the
// move, whose --project is required, refuses to run when no project
// reached it, before any write.
func TestMoveNamespaceWithoutProjectOnTheContextIsAnInternalError(t *testing.T) {
	t.Parallel()
	client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{"team-a": namespaceObj("team-a", "p-2")}}

	_, _, err := planMembership(t, t.Context(), NewMoveNamespace(stubFactory{c: client}, completion.Source{}), in{s: map[string]string{"cluster": "c-x"}, a: []string{"team-a"}})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, clierr.CodeGeneric, ce.Code)
	assert.Equal(t, "internal error: project move-namespace ran without --project", ce.Message)
	assert.Nil(t, client.updated, "nothing is previewed")
}

// TestMoveNamespaceOfAMissingNamespaceIsNotFound asserts a namespace that
// does not exist is refused after its GET, with nothing previewed.
func TestMoveNamespaceOfAMissingNamespaceIsNotFound(t *testing.T) {
	t.Parallel()
	client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{}}

	_, _, err := planMove(t, client, runtime.Project{ID: "p-1"}, "team-a")
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	assert.Nil(t, client.updated)
}
