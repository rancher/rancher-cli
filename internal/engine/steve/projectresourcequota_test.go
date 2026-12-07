package steve

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// steveProjectWithSpec is steveProject with further spec fields.
func steveProjectWithSpec(project string, spec map[string]any) map[string]any {
	p := steveProject("c-abc", project, project)
	maps.Copy(p["spec"].(map[string]any), spec)
	return p
}

// TestProjectsReadWhetherTheSpecSetsAResourceQuotaOrDefaultLimits asserts
// ResourceQuota and ContainerDefaultResourceLimit are true for a project
// whose spec sets the field of that name, and false when the field is
// absent or null.
func TestProjectsReadWhetherTheSpecSetsAResourceQuotaOrDefaultLimits(t *testing.T) {
	t.Parallel()
	srv := projectsServer(t, abcProjectsPath, onePage(
		steveProject("c-abc", "p-none", "p-none"),
		steveProjectWithSpec("p-quota", map[string]any{"resourceQuota": map[string]any{"limit": map[string]any{"limitsCpu": "2"}}}),
		steveProjectWithSpec("p-limit", map[string]any{"containerDefaultResourceLimit": map[string]any{"limitsCpu": "100m"}}),
		steveProjectWithSpec("p-null", map[string]any{"resourceQuota": nil, "containerDefaultResourceLimit": nil}),
	))
	rows, err := Projects(t.Context(), srv.getter(), "c-abc")
	require.NoError(t, err)
	assert.Equal(t, []Project{
		{Cluster: "c-abc", ID: "p-none", DisplayName: "p-none"},
		{Cluster: "c-abc", ID: "p-quota", DisplayName: "p-quota", ResourceQuota: true},
		{Cluster: "c-abc", ID: "p-limit", DisplayName: "p-limit", ContainerDefaultResourceLimit: true},
		{Cluster: "c-abc", ID: "p-null", DisplayName: "p-null"},
	}, rows)
}

// TestResolveProjectCarriesTheResourceQuotaFields asserts the project a
// lookup resolves carries ResourceQuota and ContainerDefaultResourceLimit,
// from the list and from the GET by id the lookup falls back to.
func TestResolveProjectCarriesTheResourceQuotaFields(t *testing.T) {
	t.Parallel()
	_, get := projectFixture(t,
		steveProjectWithSpec("p-quota", map[string]any{"resourceQuota": map[string]any{}, "containerDefaultResourceLimit": map[string]any{}}))
	p, _, err := ResolveProject(t.Context(), get, &fakeCluster{}, "c-abc", "p-quota")
	require.NoError(t, err)
	assert.True(t, p.ResourceQuota)
	assert.True(t, p.ContainerDefaultResourceLimit)

	_, get = projectFixture(t)
	local := &fakeCluster{getObj: &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "p-new"},
		"spec":     map[string]any{"displayName": "New", "resourceQuota": map[string]any{"limit": map[string]any{}}},
	}}}
	p, _, err = ResolveProject(t.Context(), get, local, "c-abc", "p-new")
	require.NoError(t, err)
	assert.Equal(t, Project{Cluster: "c-abc", ID: "p-new", DisplayName: "New", ResourceQuota: true}, p)
	require.Len(t, local.gets, 1, "the project came from the GET by id")
}
