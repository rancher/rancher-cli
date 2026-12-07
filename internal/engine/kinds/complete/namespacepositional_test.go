package complete

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/completion/completiontest"
	"github.com/stretchr/testify/assert"
)

// TestNamespacePositionalSourceClaimsOnlyTheFirstArgument asserts the
// source claims the first positional with the namespace kind's
// requirements, and no flag and no later positional.
func TestNamespacePositionalSourceClaimsOnlyTheFirstArgument(t *testing.T) {
	t.Parallel()
	src := NamespacePositionalSource()
	want, ok := requirements(mustKind(t, "namespace"))
	assert.True(t, ok)

	got, ok := src.Claim(completion.Request{Command: "project move-namespace", Project: "web"})
	assert.True(t, ok)
	assert.Equal(t, want, got)
	for name, req := range map[string]completion.Request{
		"a flag":           {Command: "project move-namespace", Flag: "project"},
		"a later argument": {Command: "project move-namespace", Index: 1},
	} {
		_, ok := src.Claim(req)
		assert.False(t, ok, name)
	}
}

// TestNamespacePositionalSourceListsUnderATypedProject asserts the source
// lists the typed cluster's namespaces with or without a typed --project,
// where the namespace kind's own source lists nothing under a typed
// --project.
func TestNamespacePositionalSourceListsUnderATypedProject(t *testing.T) {
	t.Parallel()
	const namespaces = "/k8s/clusters/c-x/api/v1/namespaces"
	for _, project := range []string{"", "web"} {
		ls := completiontest.NewByAccept(t, func(path, _ string) (string, int) {
			if path == namespaces {
				return listBody, 200
			}
			return "", 404
		})
		req := completion.Request{Command: "project move-namespace", ClusterID: "c-x", Project: project}
		got := NamespacePositionalSource().Complete(t.Context(), ls.Conn(2), req)
		assert.Equal(t, []string{"b", "a"}, got.Names, "--project %q", project)
		assert.Equal(t, []string{namespaces}, ls.Requested(), "--project %q", project)
	}

	ls := completiontest.NewByAccept(t, func(string, string) (string, int) { return listBody, 200 })
	got := KindSource("namespace").Complete(t.Context(), ls.Conn(2), completion.Request{Command: "get namespace", ClusterID: "c-x", Project: "web"})
	assert.Empty(t, got.Names, "the namespace kind's own source lists nothing under a typed --project")
}
