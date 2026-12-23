package complete

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/projects"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/completion/completiontest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// projectNamespace is a namespace item that the Kubernetes list or Steve's
// list returns: the annotation that makes it a member of project, and for a
// namespace the caller can get, the kubernetes.io/metadata.name label.
func projectNamespace(name, annotation string, full bool, extra ...func(meta, item map[string]any)) map[string]any {
	meta := map[string]any{"name": name, "annotations": map[string]any{"field.cattle.io/projectId": annotation}}
	if full {
		meta["labels"] = map[string]any{"kubernetes.io/metadata.name": name}
	}
	item := map[string]any{"id": name, "metadata": meta}
	for _, f := range extra {
		f(meta, item)
	}
	return item
}

func beingDeletedByTimestamp(meta, _ map[string]any) {
	meta["deletionTimestamp"] = "2026-01-02T03:04:05Z"
}

func beingDeletedByPhase(_, item map[string]any) {
	item["status"] = map[string]any{"phase": "Terminating"}
}

func listJSON(t *testing.T, key string, items ...map[string]any) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{key: items, "revision": "1"})
	require.NoError(t, err)
	return string(body)
}

// deleteProjectSite serves the namespace list of cluster c-x as the
// Kubernetes API (kubernetes, with the status) and as Steve (steve), and
// completes the --delete-namespace value of delete project p-1 with tail
// typed after it.
func deleteProjectSite(t *testing.T, kubernetes string, status int, steve string, positional string, tail ...string) ([]string, []string) {
	t.Helper()
	ls := completiontest.NewByAccept(t, func(path, _ string) (string, int) {
		switch {
		case strings.HasSuffix(path, "/api/v1/namespaces"):
			return kubernetes, status
		case strings.HasSuffix(path, "/v1/namespaces"):
			return steve, http.StatusOK
		}
		return "", http.StatusNotFound
	})
	req := completion.Request{Command: "delete project", Flag: "delete-namespace", ClusterID: "c-x", Positionals: []string{positional}, Tail: tail}
	return DeleteProjectNamespaceSource().Complete(t.Context(), ls.Conn(2), req).Names, ls.Requested()
}

// TestDeleteProjectNamespaceSourceClaimsOnlyItsSite asserts the claim of the
// source: the --delete-namespace value of delete project with the project
// given, which needs a resolved cluster and two requests.
func TestDeleteProjectNamespaceSourceClaimsOnlyItsSite(t *testing.T) {
	t.Parallel()
	src := DeleteProjectNamespaceSource()
	for name, req := range map[string]completion.Request{
		"another command":       {Command: "delete cluster", Flag: "delete-namespace", Positionals: []string{"p-1"}},
		"another flag":          {Command: "delete project", Flag: "cluster", Positionals: []string{"p-1"}},
		"no project positional": {Command: "delete project", Flag: "delete-namespace"},
	} {
		_, claimed := src.Claim(req)
		assert.False(t, claimed, name)
	}
	needs, claimed := src.Claim(completion.Request{Command: "delete project", Flag: "delete-namespace", Positionals: []string{"p-1"}})
	require.True(t, claimed)
	assert.Equal(t, completion.ClusterResolved, needs.Cluster)
	assert.Equal(t, completion.AllowanceTwo, needs.Allowance)
}

// TestDeleteProjectNamespaceSourceOffersTheNamespacesThatTheCommandDeletesOrWaitsFor
// asserts the names the source offers: the namespaces of the project that the
// command deletes or waits for, read with the project's label selector, and
// none that another project has, that Kubernetes or Rancher never deletes, or
// that the line already has.
func TestDeleteProjectNamespaceSourceOffersTheNamespacesThatTheCommandDeletesOrWaitsFor(t *testing.T) {
	t.Parallel()
	members := []map[string]any{
		projectNamespace("apps", "c-x:p-1", true),
		projectNamespace("ending", "c-x:p-1", true, beingDeletedByTimestamp),
		projectNamespace("stopping", "c-x:p-1", true, beingDeletedByPhase),
		projectNamespace("other-project", "c-x:p-2", true),
		projectNamespace("other-cluster", "c-y:p-1", true),
		projectNamespace("default", "c-x:p-1", true),
		projectNamespace("kube-system", "c-x:p-1", true),
		projectNamespace("local", "c-x:p-1", true),
		projectNamespace("fleet-local", "c-x:p-1", true),
		projectNamespace("tools", "c-x:p-1", true),
	}
	t.Run("the namespaces the command deletes or waits for", func(t *testing.T) {
		t.Parallel()
		names, requested := deleteProjectSite(t, listJSON(t, "items", members...), 200, "", "p-1")
		assert.ElementsMatch(t, []string{"apps", "ending", "stopping", "local", "fleet-local", "tools"}, names, "local and fleet-local are kept only on the local cluster")
		require.Len(t, requested, 1)
		u, err := url.Parse(requested[0])
		require.NoError(t, err)
		assert.Equal(t, "field.cattle.io/projectId=p-1", u.Query().Get("labelSelector"))
	})
	t.Run("the local cluster keeps local and fleet-local", func(t *testing.T) {
		t.Parallel()
		ls := completiontest.NewFixed(t, listJSON(t, "items",
			projectNamespace("apps", "local:p-1", true), projectNamespace("local", "local:p-1", true), projectNamespace("fleet-local", "local:p-1", true)))
		req := completion.Request{Command: "delete project", Flag: "delete-namespace", ClusterID: "local", Positionals: []string{"p-1"}}
		assert.Equal(t, []string{"apps"}, DeleteProjectNamespaceSource().Complete(t.Context(), ls.Conn(2), req).Names)
	})
	t.Run("a name already on the line is left out in each spelling", func(t *testing.T) {
		t.Parallel()
		body := listJSON(t, "items", projectNamespace("a", "c-x:p-1", true), projectNamespace("b", "c-x:p-1", true),
			projectNamespace("c", "c-x:p-1", true), projectNamespace("d", "c-x:p-1", true), projectNamespace("e", "c-x:p-1", true))
		names, _ := deleteProjectSite(t, body, 200, "", "p-1", "--delete-namespace", "a", "--delete-namespace=b", "-delete-namespace", "c", "-delete-namespace=d")
		assert.Equal(t, []string{"e"}, names)
	})
	t.Run("the Steve list after a 403", func(t *testing.T) {
		t.Parallel()
		steve := listJSON(t, "data", projectNamespace("apps", "c-x:p-1", true), projectNamespace("hidden-other", "c-x:p-2", false))
		names, requested := deleteProjectSite(t, "", http.StatusForbidden, steve, "p-1")
		assert.Equal(t, []string{"apps"}, names)
		assert.Len(t, requested, 2)
	})
	t.Run("a Steve namespace that is not listed in full stops the offer", func(t *testing.T) {
		t.Parallel()
		steve := listJSON(t, "data", projectNamespace("apps", "c-x:p-1", true), projectNamespace("hidden", "c-x:p-1", false))
		names, _ := deleteProjectSite(t, "", http.StatusForbidden, steve, "p-1")
		assert.Empty(t, names)
	})
	t.Run("a Steve namespace that is being deleted or that Kubernetes never deletes does not stop the offer", func(t *testing.T) {
		t.Parallel()
		steve := listJSON(t, "data", projectNamespace("apps", "c-x:p-1", true),
			projectNamespace("ending", "c-x:p-1", false, beingDeletedByTimestamp), projectNamespace("default", "c-x:p-1", false))
		names, _ := deleteProjectSite(t, "", http.StatusForbidden, steve, "p-1")
		assert.ElementsMatch(t, []string{"apps", "ending"}, names)
	})
	t.Run("a project of another cluster or an id that is not a label value sends no request", func(t *testing.T) {
		t.Parallel()
		for _, positional := range []string{"c-y:p-1", "p 1", "-bad-", ""} {
			names, requested := deleteProjectSite(t, listJSON(t, "items", members...), 200, "", positional)
			assert.Empty(t, names, positional)
			assert.Empty(t, requested, positional)
		}
	})
	t.Run("the project of this cluster as cluster and project", func(t *testing.T) {
		t.Parallel()
		names, _ := deleteProjectSite(t, listJSON(t, "items", projectNamespace("apps", "c-x:p-1", true)), 200, "", "c-x:p-1")
		assert.Equal(t, []string{"apps"}, names)
	})
	t.Run("a server error offers nothing", func(t *testing.T) {
		t.Parallel()
		names, requested := deleteProjectSite(t, "", http.StatusInternalServerError, "", "p-1")
		assert.Empty(t, names)
		assert.Len(t, requested, 1)
	})
}

// TestDeleteProjectNamespaceSourceReadsMembersAsTheProjectsPackageDoes asserts
// the member check and the label selector of the source agree with
// projects.IsMember and projects.MemberSelector, and that an id the selector
// refuses is refused by the source.
func TestDeleteProjectNamespaceSourceReadsMembersAsTheProjectsPackageDoes(t *testing.T) {
	t.Parallel()
	for name, annotations := range map[string]map[string]any{
		"this project":        {"field.cattle.io/projectId": "c-x:p-1"},
		"another project":     {"field.cattle.io/projectId": "c-x:p-2"},
		"another cluster":     {"field.cattle.io/projectId": "c-y:p-1"},
		"no colon":            {"field.cattle.io/projectId": "p-1"},
		"two colons":          {"field.cattle.io/projectId": "c-x:p-1:x"},
		"no annotation":       {},
		"an empty annotation": {"field.cattle.io/projectId": ""},
	} {
		item := map[string]any{"metadata": map[string]any{"name": "ns", "annotations": annotations}}
		want := projects.IsMember(&unstructured.Unstructured{Object: item}, "c-x", "p-1")
		assert.Equal(t, want, projectMember(item, "c-x", "p-1"), name)
	}
	for _, id := range []string{"p-1", "p-abc12", "x", "a.b_c-d"} {
		selector, err := projects.MemberSelector(id)
		require.NoError(t, err, id)
		assert.Equal(t, projectIDKey+"="+id, selector, id)
		got, ok := lineProject(id, "c-x")
		assert.True(t, ok, id)
		assert.Equal(t, id, got)
	}
	for _, typed := range []string{"c-x:p-1", "c-y:p-1", ":p-1", "c-x:", "c-x:p-1:x", "c-x:p 1", "p-1"} {
		cluster, project, parsed := projects.ParseQualifiedID(typed)
		want := parsed && cluster == "c-x"
		if !strings.Contains(typed, ":") {
			project, want = typed, true
		}
		if _, err := projects.MemberSelector(project); err != nil {
			want = false
		}
		got, ok := lineProject(typed, "c-x")
		assert.Equal(t, want, ok, typed)
		if ok {
			assert.Equal(t, project, got, typed)
		}
	}
	for _, id := range []string{"", "p 1", "-p", "p-", "a/b", strings.Repeat("a", 64)} {
		if _, err := projects.MemberSelector(id); err != nil {
			_, ok := lineProject(id, "c-x")
			assert.False(t, ok, "%q is refused by the selector and by the source", id)
		}
	}
}
