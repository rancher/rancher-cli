package resources

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/remedytest"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

const (
	// textNotWaitedFor is the message of the item of a namespace that the
	// second read found and the run did not delete or wait for.
	textNotWaitedFor = "in the project, and this command did not delete or wait for it"
	// textNamedPreview ends the message of a stop whose hint is the
	// dry-run with the namespaces of the project.
	textNamedPreview = "; the command in the hint previews the delete with the project's namespaces now"
	textDiffers      = "the --delete-namespace names differ from the namespaces that this command deletes: "
	textStopped      = "delete project stopped: namespace "
	textNotMember    = "not a namespace of the project (a mistyped name, or a namespace that is gone or in another project)"
)

// listedPreview is the dry-run of the delete of project p-1 on cluster c-abc
// with each of names as a --delete-namespace value.
func listedPreview(names ...string) string {
	var b strings.Builder
	b.WriteString(clierr.Rancher + " delete project 'p-1' --cluster 'c-abc'")
	for _, n := range names {
		b.WriteString(" --delete-namespace '" + n + "'")
	}
	b.WriteString(" --dry-run")
	return b.String()
}

// plainPreview is the dry-run of the delete of project p-1 with no namespace.
var plainPreview = listedPreview()

func listOf(items ...unstructured.Unstructured) *unstructured.UnstructuredList {
	return &unstructured.UnstructuredList{Items: items}
}

func withUID(uid string) nsOption {
	return func(ns *unstructured.Unstructured) { ns.SetUID(types.UID(uid)) }
}

// steveMember is a namespace of project p-1 as Steve lists it for a caller
// who can get it.
func steveMember(name string) map[string]any {
	return map[string]any{"id": name, "metadata": map[string]any{
		"name": name, "uid": "uid-" + name,
		"labels":      map[string]any{"kubernetes.io/metadata.name": name},
		"annotations": map[string]any{"field.cattle.io/projectId": "c-abc:p-1"},
	}}
}

// steveLimited is a namespace of project p-1 as Steve lists it for a caller
// who cannot get it: no uid and no kubernetes.io/metadata.name label. A
// namespace with a deletionTimestamp keeps it.
func steveLimited(name string, beingDeleted bool) map[string]any {
	meta := map[string]any{"name": name, "labels": map[string]any{},
		"annotations": map[string]any{"field.cattle.io/projectId": "c-abc:p-1"}}
	if beingDeleted {
		meta["deletionTimestamp"] = "2026-01-02T03:04:05Z"
	}
	return map[string]any{"id": name, "metadata": meta}
}

// steveBeingDeleted is a namespace of project p-1 as Steve lists it for a
// caller who can get it, with a deletionTimestamp.
func steveBeingDeleted(name string) map[string]any {
	item := steveMember(name)
	if meta, ok := item["metadata"].(map[string]any); ok {
		meta["deletionTimestamp"] = "2026-01-02T03:04:05Z"
	}
	return item
}

// steveProject is a fixture whose namespace LIST is refused: the project's
// namespaces come from Steve's list.
func steveProject(t *testing.T, items ...map[string]any) *projectFixture {
	t.Helper()
	f := newProjectFixture(t)
	f.down.listErr = clierr.New(clierr.CodeRBAC, "namespaces is forbidden")
	f.roots.pages[stevePath("c-abc")] = stevePage(t, items...)
	return f
}

func notDeletedItems(objs []safety.Object) []string {
	var names []string
	for _, o := range objs {
		if o.Kind == namespaceKind && o.Outcome == safety.OutcomeNotDeleted {
			names = append(names, o.Name)
		}
	}
	return names
}

func writesOf(log []string) []string {
	var out []string
	for _, call := range log {
		if strings.HasPrefix(call, "delete ") || (strings.HasPrefix(call, "dry-run delete ") && !strings.HasPrefix(call, "dry-run delete c-abc/")) {
			out = append(out, call)
		}
	}
	return out
}

func conflictOf(t *testing.T, err error) *clierr.Error {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "a clierr error: %v", err)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.False(t, ce.Retryable)
	return ce
}

// TestDeleteProjectDeletesOnlyTheNamespacesTheCallerListed asserts that the
// run deletes exactly the namespaces of the list and then the project, that a
// namespace that joined the project after the preview refuses the apply
// before any write, and that the read before the project delete keeps the
// project when it finds a namespace that is not being deleted and that the run
// did not delete or wait for, a listed name with another uid included, and
// does not stop for a namespace being deleted, whatever its name and uid, one
// that Kubernetes never deletes or one that the run deleted.
func TestDeleteProjectDeletesOnlyTheNamespacesTheCallerListed(t *testing.T) {
	t.Parallel()
	abc := func() []unstructured.Unstructured {
		return []unstructured.Unstructured{member("a", "1"), member("b", "2"), member("c", "3")}
	}
	t.Run("the list deletes exactly its namespaces, then the project", func(t *testing.T) {
		t.Parallel()
		f := newProjectFixture(t, abc()...)
		_, exec := f.mustPlan(t, "a", "b", "c")
		planned := len(f.log)
		res, err := exec(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []string{"delete a rv=1", "delete b rv=2", "delete c rv=3", "delete c-abc/p-1 rv=5"}, deletesOf(f.log[planned:]))
		assert.Equal(t, map[string]string{
			"namespace/a": "deleted", "namespace/b": "deleted", "namespace/c": "deleted", "project/p-1": "deleted",
		}, objectsByName(func() []safety.Object { _, o := resultData(t, res); return o }()))
	})
	t.Run("a namespace that joined the project after the preview refuses the apply before any write", func(t *testing.T) {
		t.Parallel()
		f := newProjectFixture(t, abc()...)
		f.down.lists = []*unstructured.UnstructuredList{listOf(abc()...), listOf(append(abc(), member("d", "4"))...)}
		f.mustPlan(t, "a", "b", "c")
		planned := len(f.log)
		_, exec, err := f.plan(t, "a", "b", "c")
		require.Error(t, err)
		assert.Nil(t, exec)
		ce := conflictOf(t, err)
		assert.Equal(t, listedPreview("a", "b", "c", "d"), ce.Hint)
		assert.Empty(t, writesOf(f.log[planned:]), "no write and no dry-run delete of a namespace")
	})
	stops := map[string]struct {
		second []unstructured.Unstructured
		found  []string
		hint   []string
	}{
		"a namespace that joined the project": {
			second: append(abc(), member("d", "4")), found: []string{"d"}, hint: []string{"a", "b", "c", "d"},
		},
		"a listed name that is active with another uid": {
			second: []unstructured.Unstructured{member("a", "1", withUID("other")), member("b", "2"), member("c", "3")}, found: []string{"a"}, hint: []string{"a", "b", "c"},
		},
	}
	for name, tc := range stops {
		t.Run("the read before the project delete finds "+name, func(t *testing.T) {
			t.Parallel()
			f := newProjectFixture(t, abc()...)
			f.down.lists = []*unstructured.UnstructuredList{listOf(abc()...), listOf(tc.second...)}
			_, exec := f.mustPlan(t, "a", "b", "c")
			planned := len(f.log)
			_, err := exec(t.Context())
			ce := conflictOf(t, err)
			assert.Equal(t, textStopped+tc.found[0]+" is in the project, and this command neither deleted nor waited for it; the project was kept"+textNamedPreview, ce.Message)
			assert.Equal(t, listedPreview(tc.hint...), ce.Hint)
			objs := detailsOf(t, err).Objects
			assert.Equal(t, tc.found, notDeletedItems(objs))
			assert.Equal(t, safety.Object{Kind: "project", Name: "p-1", Outcome: "not attempted"}, objs[len(objs)-1])
			for _, o := range objs {
				if o.Outcome == safety.OutcomeNotDeleted {
					assert.Equal(t, textNotWaitedFor, o.Message)
				}
			}
			for _, d := range deletesOf(f.log[planned:]) {
				assert.NotContains(t, d, "p-1", "the project is kept")
			}
		})
	}
	goes := map[string][]unstructured.Unstructured{
		"a namespace being deleted":                    append(abc(), member("e", "5", terminating)),
		"a listed name being deleted with another uid": {member("a", "1", withUID("other"), terminating), member("b", "2"), member("c", "3")},
		"a namespace that Kubernetes never deletes":    append(abc(), member("default", "6")),
		"a deleted namespace that is still served":     abc(),
	}
	for name, second := range goes {
		t.Run("the read before the project delete goes on for "+name, func(t *testing.T) {
			t.Parallel()
			f := newProjectFixture(t, abc()...)
			f.down.lists = []*unstructured.UnstructuredList{listOf(abc()...), listOf(second...)}
			_, exec := f.mustPlan(t, "a", "b", "c")
			planned := len(f.log)
			_, err := exec(t.Context())
			require.NoError(t, err)
			assert.Contains(t, deletesOf(f.log[planned:]), "delete c-abc/p-1 rv=5")
		})
	}
}

// TestDeleteProjectRefusesAListThatDiffersInEitherDirection asserts that a
// list that lacks a namespace the command deletes, or has a name that it
// neither deletes nor waits for, is refused with CONFLICT before any write,
// whether the run is a preview or an apply: the details have each direction
// cut to ten names with its total, and the hint is the dry-run with the
// namespaces of the project.
func TestDeleteProjectRefusesAListThatDiffersInEitherDirection(t *testing.T) {
	t.Parallel()
	const head = textDiffers
	tests := []struct {
		name    string
		members []unstructured.Unstructured
		list    []string
		message string
		hint    string
		notGiv  []string
		total   int
		given   []GivenNotDeleted
	}{
		{
			name: "a namespace is missing", members: []unstructured.Unstructured{member("a", "1"), member("b", "2")}, list: []string{"a"},
			message: head + "1 missing from the list, 0 in the list that it does not delete; a name may be mistyped, or the project's namespaces changed; nothing was deleted" + textNamedPreview,
			hint:    listedPreview("a", "b"), notGiv: []string{"b"}, total: 1,
		},
		{
			name: "a name is not a namespace of the project", members: []unstructured.Unstructured{member("a", "1")}, list: []string{"a", "x"},
			message: head + "0 missing from the list, 1 in the list that it does not delete; a name may be mistyped, or the project's namespaces changed; nothing was deleted" + textNamedPreview,
			hint:    listedPreview("a"), given: []GivenNotDeleted{{Name: "x", Reason: textNotMember}},
		},
		{
			name: "a name that Kubernetes never deletes", members: []unstructured.Unstructured{member("a", "1"), member("default", "2")}, list: []string{"a", "default"},
			message: head + "0 missing from the list, 1 in the list that it does not delete; a name may be mistyped, or the project's namespaces changed; nothing was deleted" + textNamedPreview,
			hint:    listedPreview("a"), given: []GivenNotDeleted{{Name: "default", Reason: "Kubernetes never deletes it"}},
		},
		{
			name: "a namespace being deleted is in the hint", members: []unstructured.Unstructured{member("a", "1"), member("b", "2"), member("old", "4", terminating)}, list: []string{"a"},
			message: head + "1 missing from the list, 0 in the list that it does not delete; a name may be mistyped, or the project's namespaces changed; nothing was deleted" + textNamedPreview,
			hint:    listedPreview("a", "b", "old"), notGiv: []string{"b"}, total: 1,
		},
		{
			name: "both directions", members: []unstructured.Unstructured{member("a", "1"), member("b", "2")}, list: []string{"a", "x"},
			message: head + "1 missing from the list, 1 in the list that it does not delete; a name may be mistyped, or the project's namespaces changed; nothing was deleted" + textNamedPreview,
			hint:    listedPreview("a", "b"), notGiv: []string{"b"}, total: 1, given: []GivenNotDeleted{{Name: "x", Reason: textNotMember}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newProjectFixture(t, tc.members...)
			_, exec, err := f.plan(t, tc.list...)
			require.Error(t, err)
			assert.Nil(t, exec)
			ce := conflictOf(t, err)
			assert.Equal(t, tc.message, ce.Message)
			assert.Equal(t, tc.hint, ce.Hint)
			details, ok := ce.Details.(DeleteNamespacesDifference)
			require.True(t, ok, "%#v", ce.Details)
			assert.Equal(t, DeleteNamespacesDifference{
				NotGiven: nonNil(tc.notGiv), NotGivenTotal: len(tc.notGiv), GivenNotDeleted: nonNilGiven(tc.given), GivenNotDeletedTotal: len(tc.given),
			}, details)
			assert.Empty(t, writesOf(f.log), "no write and no dry-run delete of a namespace")
		})
	}
	t.Run("a name that Rancher never deletes on the local cluster", func(t *testing.T) {
		t.Parallel()
		var log []string
		client := &projClient{log: &log,
			objs: map[string][]*unstructured.Unstructured{"local/p-1": {deleteTestProject("5", "1")}},
			list: listOf(localMember("local"), localMember("apps")),
		}
		cmd := NewDeleteProject(mustKind(t, "project"), projFactory{local: client, down: client}, &steveRoots{}).(runtime.MutatingCommand)
		_, _, err := cmd.Plan(t.Context(), input{args: []string{"p-1"}, s: map[string]string{"cluster": "local"},
			l: map[string][]string{FlagDeleteNamespace: {"apps", "local"}}})
		ce := conflictOf(t, err)
		details, ok := ce.Details.(DeleteNamespacesDifference)
		require.True(t, ok)
		assert.Equal(t, []GivenNotDeleted{{Name: "local", Reason: "Rancher never deletes it on the local cluster"}}, details.GivenNotDeleted)
		assert.Equal(t, clierr.Rancher+" delete project 'p-1' --cluster 'local' --delete-namespace 'apps' --dry-run", ce.Hint)
	})
	t.Run("eleven missing names are cut to ten with the total", func(t *testing.T) {
		t.Parallel()
		var members []unstructured.Unstructured
		var all []string
		for i := range 12 {
			name := fmt.Sprintf("ns-%02d", i)
			members = append(members, member(name, "1"))
			all = append(all, name)
		}
		f := newProjectFixture(t, members...)
		_, _, err := f.plan(t, "ns-00")
		ce := conflictOf(t, err)
		details, ok := ce.Details.(DeleteNamespacesDifference)
		require.True(t, ok)
		assert.Equal(t, all[1:11], details.NotGiven)
		assert.Equal(t, 11, details.NotGivenTotal)
		assert.Empty(t, details.GivenNotDeleted)
		assert.Equal(t, listedPreview(all...), ce.Hint, "the hint lists every namespace")
		assert.Equal(t, []string{"missing: ns-01, ns-02, ns-03, ns-04, ns-05 and 6 more"}, remedytest.DetailTexts(details.TextDetails()))
	})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilGiven(s []GivenNotDeleted) []GivenNotDeleted {
	if s == nil {
		return []GivenNotDeleted{}
	}
	return s
}

// TestDeleteProjectRefusesANamespaceGivenTwice asserts that a name given
// twice is a VALIDATION error before any request.
func TestDeleteProjectRefusesANamespaceGivenTwice(t *testing.T) {
	t.Parallel()
	f := newProjectFixture(t, member("a", "1"))
	_, exec, err := f.plan(t, "a", "a")
	require.Error(t, err)
	assert.Nil(t, exec)
	ce := clierr.From(err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, "delete project: --delete-namespace 'a' is given twice", ce.Message)
	assert.Equal(t, clierr.DirectoryFree("delete project --help"), ce.Hint)
	assert.Empty(t, f.log, "no request")
}

// TestDeleteProjectWaitsForAListedNamespaceThatIsBeingDeleted asserts that a
// listed namespace being deleted gets no dry-run delete and no delete and is
// waited for, that --wait=false sends nothing for it, and that a namespace
// being deleted that the list lacks is waited for too.
func TestDeleteProjectWaitsForAListedNamespaceThatIsBeingDeleted(t *testing.T) {
	t.Parallel()
	members := func() []unstructured.Unstructured {
		return []unstructured.Unstructured{member("a", "1"), member("old", "4", terminating)}
	}
	t.Run("listed", func(t *testing.T) {
		t.Parallel()
		f := newProjectFixture(t, members()...)
		_, exec := f.mustPlan(t, "a", "old")
		planned := len(f.log)
		_, err := exec(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []string{"delete a rv=1", "delete c-abc/p-1 rv=5"}, deletesOf(f.log))
		assert.NotContains(t, f.log, "dry-run delete old rv=4")
		assert.Contains(t, f.log[planned:], "get /old", "the namespace is waited for")
	})
	t.Run("not listed", func(t *testing.T) {
		t.Parallel()
		f := newProjectFixture(t, members()...)
		_, exec := f.mustPlan(t, "a")
		planned := len(f.log)
		_, err := exec(t.Context())
		require.NoError(t, err)
		assert.Contains(t, f.log[planned:], "get /old", "the namespace is waited for")
	})
	t.Run("listed with --wait=false", func(t *testing.T) {
		t.Parallel()
		f := newProjectFixture(t, members()...)
		_, exec := f.planInput(t, flagInput([]string{"a", "old"}, nil, map[string]bool{"wait": false}))
		planned := len(f.log)
		_, err := exec(t.Context())
		require.NoError(t, err)
		for _, call := range f.log[planned:] {
			assert.NotContains(t, call, "old", "nothing is sent for it")
		}
	})
}

// TestDeleteProjectWithNoNamespaceToListHintsThePlainDryRun asserts that a
// project with no namespace that the command deletes or waits for refuses
// every list, and that the message and the hint say to delete the project
// without the flag.
func TestDeleteProjectWithNoNamespaceToListHintsThePlainDryRun(t *testing.T) {
	t.Parallel()
	const clause = "; the project has no namespace that this command deletes or waits for; delete it without --delete-namespace, as the command in the hint previews"
	tests := map[string]struct {
		members []unstructured.Unstructured
		list    []string
		message string
	}{
		"no namespace": {nil, []string{"x"},
			textDiffers + "0 missing from the list, 1 in the list that it does not delete; a name may be mistyped, or the project's namespaces changed; nothing was deleted" + clause},
		"only default": {[]unstructured.Unstructured{member("default", "1")}, []string{"default"},
			textDiffers + "0 missing from the list, 1 in the list that it does not delete; a name may be mistyped, or the project's namespaces changed; nothing was deleted" + clause},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newProjectFixture(t, tc.members...)
			_, _, err := f.plan(t, tc.list...)
			ce := conflictOf(t, err)
			assert.Equal(t, tc.message, ce.Message)
			assert.Equal(t, plainPreview, ce.Hint)
		})
	}
}

// longMembers is n namespaces with long names: a command that lists them
// passes the limit of a hint.
func longMembers(n int) (items []unstructured.Unstructured, names []string) {
	for i := range n {
		name := fmt.Sprintf("%s-%04d", strings.Repeat("n", 58), i)
		items = append(items, member(name, "1"))
		names = append(names, name)
	}
	return items, names
}

// TestDeleteProjectLeavesOutAHintLongerThanTheLimit asserts that a hint that
// would pass 30000 characters is left out, and that the message then gives
// the number of namespaces and the command that lists them.
func TestDeleteProjectLeavesOutAHintLongerThanTheLimit(t *testing.T) {
	t.Parallel()
	items, _ := longMembers(400)
	f := newProjectFixture(t, items...)
	_, _, err := f.plan(t, "x")
	ce := conflictOf(t, err)
	assert.Empty(t, ce.Hint)
	assert.Equal(t, textDiffers+"400 missing from the list, 1 in the list that it does not delete; a name may be mistyped, or the project's namespaces changed; nothing was deleted; "+
		"this message has no hint because the command for the 400 namespaces would be too long; delete the project without --delete-namespace, or delete the namespaces one by one first; list them with: "+
		clierr.Rancher+" delete project 'p-1' --cluster 'c-abc' --dry-run -o json", ce.Message)
	details, ok := ce.Details.(DeleteNamespacesDifference)
	require.True(t, ok)
	assert.Equal(t, 400, details.NotGivenTotal)
	assert.Len(t, details.NotGiven, clierr.CandidateLimit)
}

// TestDeleteProjectDeletesTheListInNameOrder asserts that the order of the
// values does not change the order of the deletes.
func TestDeleteProjectDeletesTheListInNameOrder(t *testing.T) {
	t.Parallel()
	f := newProjectFixture(t, member("a", "1"), member("b", "2"), member("c", "3"))
	_, exec := f.mustPlan(t, "c", "a", "b")
	planned := len(f.log)
	_, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"delete a rv=1", "delete b rv=2", "delete c rv=3", "delete c-abc/p-1 rv=5"}, deletesOf(f.log[planned:]))
}

// TestDeleteProjectSecondReadFailureKeepsTheProject asserts that a failed
// read before the project delete keeps the code and the retryable value of
// the read, says the project was kept, hints the dry-run of the project, and
// sends no project delete.
func TestDeleteProjectSecondReadFailureKeepsTheProject(t *testing.T) {
	t.Parallel()
	const message = "could not read the project's namespaces again: %s; the project was kept; the command in the hint previews the delete of the project"
	t.Run("the namespace list fails", func(t *testing.T) {
		t.Parallel()
		f := newProjectFixture(t, member("a", "1"))
		_, exec := f.mustPlan(t, "a")
		f.down.listErr = clierr.Retryable(clierr.CodeGeneric, "the proxy failed (500)")
		planned := len(f.log)
		_, err := exec(t.Context())
		ce := clierr.From(err)
		assert.Equal(t, clierr.CodeGeneric, ce.Code)
		assert.True(t, ce.Retryable)
		assert.Equal(t, fmt.Sprintf(message, "the proxy failed (500)"), ce.Message)
		assert.Equal(t, plainPreview, ce.Hint)
		objs := detailsOf(t, err).Objects
		assert.Equal(t, safety.Object{Kind: "project", Name: "p-1", Outcome: "not attempted"}, objs[len(objs)-1])
		for _, d := range deletesOf(f.log[planned:]) {
			assert.NotContains(t, d, "p-1")
		}
	})
	t.Run("the list is refused and Steve fails", func(t *testing.T) {
		t.Parallel()
		f := steveProject(t, steveMember("a"))
		_, exec := f.mustPlan(t, "a")
		f.roots.err = clierr.New(clierr.CodeAuth, "the token expired")
		planned := len(f.log)
		_, err := exec(t.Context())
		ce := clierr.From(err)
		assert.Equal(t, clierr.CodeAuth, ce.Code)
		assert.Contains(t, ce.Message, "could not read the project's namespaces again: ")
		assert.Contains(t, ce.Message, "; the project was kept; the command in the hint previews the delete of the project")
		assert.Equal(t, plainPreview, ce.Hint)
		for _, d := range deletesOf(f.log[planned:]) {
			assert.NotContains(t, d, "p-1")
		}
	})
}

// TestDeleteProjectSecondReadStopsOnANamespaceThatItCannotReadInFull asserts
// that a Steve caller whose read before the project delete has a namespace
// that is neither being deleted nor one that Kubernetes never deletes, and
// that it cannot read in full, is stopped with the plain dry-run as the hint,
// and that the first read does not refuse a namespace being deleted or one
// that Kubernetes never deletes when it cannot read it in full.
func TestDeleteProjectSecondReadStopsOnANamespaceThatItCannotReadInFull(t *testing.T) {
	t.Parallel()
	t.Run("the second read", func(t *testing.T) {
		t.Parallel()
		f := steveProject(t, steveMember("tools"))
		_, exec := f.mustPlan(t, "tools")
		f.roots.pages[stevePath("c-abc")] = stevePage(t, steveMember("tools"), steveLimited("hidden", false))
		_, err := exec(t.Context())
		ce := conflictOf(t, err)
		assert.Equal(t, textStopped+"hidden is in the project, and this command neither deleted nor waited for it; the project was kept; "+
			"you cannot read namespace hidden in full, and --delete-namespace needs to read each namespace in full; the command in the hint previews the delete of the project", ce.Message)
		assert.Equal(t, plainPreview, ce.Hint)
	})
	t.Run("the second read names the namespace that it cannot read, not the first one found", func(t *testing.T) {
		t.Parallel()
		f := steveProject(t, steveMember("tools"))
		_, exec := f.mustPlan(t, "tools")
		f.roots.pages[stevePath("c-abc")] = stevePage(t, steveMember("alpha"), steveMember("tools"), steveLimited("hidden", false))
		_, err := exec(t.Context())
		ce := conflictOf(t, err)
		assert.Equal(t, textStopped+"alpha (and 1 more) is in the project, and this command neither deleted nor waited for it; the project was kept; "+
			"you cannot read namespace hidden in full, and --delete-namespace needs to read each namespace in full; the command in the hint previews the delete of the project", ce.Message)
		assert.Equal(t, plainPreview, ce.Hint)
	})
	t.Run("the first read", func(t *testing.T) {
		t.Parallel()
		f := steveProject(t, steveMember("tools"), steveLimited("old", true), steveLimited("default", false))
		eff, _ := f.mustPlan(t, "tools")
		assert.Equal(t, map[string]string{
			"namespace/tools": "will be deleted", "namespace/old": "being deleted", "namespace/default": "not deleted", "project/p-1": "will be deleted",
		}, objectsByName(eff.Objects))
	})
}

// TestDeleteProjectSecondReadSkipsANamespaceWithNoUidToCompare asserts that
// the read before the project delete does not stop for a namespace that the
// run deleted or waited for and that the caller cannot read in full, which
// leaves it with no uid: one that was being deleted when the first read could
// not read it either, and one that the run deleted with --wait=false.
func TestDeleteProjectSecondReadSkipsANamespaceWithNoUidToCompare(t *testing.T) {
	t.Parallel()
	t.Run("a listed namespace being deleted that the caller cannot read in full", func(t *testing.T) {
		t.Parallel()
		f := steveProject(t, steveMember("tools"), steveLimited("old", true))
		_, exec := f.mustPlan(t, "tools", "old")
		planned := len(f.log)
		_, err := exec(t.Context())
		require.NoError(t, err)
		assert.Contains(t, deletesOf(f.log[planned:]), "delete c-abc/p-1 rv=5")
	})
	t.Run("the same namespace with a uid in the second read", func(t *testing.T) {
		t.Parallel()
		f := steveProject(t, steveMember("tools"), steveLimited("old", true))
		_, exec := f.mustPlan(t, "tools", "old")
		f.roots.pages[stevePath("c-abc")] = stevePage(t, steveMember("tools"), steveBeingDeleted("old"))
		planned := len(f.log)
		_, err := exec(t.Context())
		require.NoError(t, err)
		assert.Contains(t, deletesOf(f.log[planned:]), "delete c-abc/p-1 rv=5")
	})
	t.Run("a namespace that the run deleted with --wait=false and that comes back with no uid", func(t *testing.T) {
		t.Parallel()
		f := steveProject(t, steveMember("tools"))
		_, exec := f.planInput(t, flagInput([]string{"tools"}, nil, map[string]bool{"wait": false}))
		f.roots.pages[stevePath("c-abc")] = stevePage(t, steveLimited("tools", true))
		planned := len(f.log)
		_, err := exec(t.Context())
		require.NoError(t, err)
		assert.Contains(t, deletesOf(f.log[planned:]), "delete c-abc/p-1 rv=5")
	})
}

// TestDeleteProjectSecondReadStopsOnAnActiveNamespaceWithAListedName asserts
// that a namespace under a name that the run deleted or waited for, which the
// second read serves as active, stops the run and keeps the project, whether
// it has no uid or a uid that the run did not delete or wait for: a namespace
// that is being deleted never becomes active again, so it is a new namespace.
func TestDeleteProjectSecondReadStopsOnAnActiveNamespaceWithAListedName(t *testing.T) {
	t.Parallel()
	t.Run("a namespace that the run deleted comes back active with no uid", func(t *testing.T) {
		t.Parallel()
		f := steveProject(t, steveMember("tools"))
		_, exec := f.mustPlan(t, "tools")
		f.roots.pages[stevePath("c-abc")] = stevePage(t, steveLimited("tools", false))
		planned := len(f.log)
		_, err := exec(t.Context())
		ce := conflictOf(t, err)
		assert.Equal(t, textStopped+"tools is in the project, and this command neither deleted nor waited for it; the project was kept; "+
			"you cannot read namespace tools in full, and --delete-namespace needs to read each namespace in full; the command in the hint previews the delete of the project", ce.Message)
		assert.Equal(t, plainPreview, ce.Hint)
		assert.Contains(t, deletesOf(f.log[planned:]), "delete tools rv=")
		assert.NotContains(t, deletesOf(f.log[planned:]), "delete c-abc/p-1 rv=5", "the project is not deleted")
	})
	t.Run("a namespace that was being deleted and unreadable comes back active with a uid", func(t *testing.T) {
		t.Parallel()
		f := steveProject(t, steveMember("tools"), steveLimited("old", true))
		_, exec := f.mustPlan(t, "tools", "old")
		f.roots.pages[stevePath("c-abc")] = stevePage(t, steveMember("tools"), steveMember("old"))
		planned := len(f.log)
		_, err := exec(t.Context())
		ce := conflictOf(t, err)
		assert.Equal(t, textStopped+"old is in the project, and this command neither deleted nor waited for it; the project was kept; "+
			"the command in the hint previews the delete with the project's namespaces now", ce.Message)
		assert.Equal(t, listedPreview("old", "tools"), ce.Hint)
		assert.NotContains(t, deletesOf(f.log[planned:]), "delete c-abc/p-1 rv=5", "the project is not deleted")
	})
}

// TestDeleteProjectChangedProjectHintsWhatTheNamespacesNeed asserts the text
// of a project that changed after the run read it: with the wait on, the hint
// is the plain dry-run; with --wait=false, the dry-run with the namespaces
// whose deletion started or that were being deleted, or the plain dry-run
// when there are none or the command with them passes the limit.
func TestDeleteProjectChangedProjectHintsWhatTheNamespacesNeed(t *testing.T) {
	t.Parallel()
	const withNames = "project p-1 changed after it was read; the deletion of its namespaces started; the project was kept; the command in the hint previews the delete with the namespaces that are being deleted"
	changed := func(f *projectFixture) {
		moved := deleteTestProject("7", "1")
		_ = unstructured.SetNestedField(moved.Object, "11", "spec", "resourceQuota", "limit", "pods")
		f.withProjectAnswers(deleteTestProject("5", "1"), moved)
		f.local.deleteErr = conflictOnProject("5")
	}
	waitOff := map[string]bool{"wait": false}
	t.Run("--wait=false with namespaces whose deletion started", func(t *testing.T) {
		t.Parallel()
		f := newProjectFixture(t, member("a", "1"), member("old", "4", terminating))
		changed(f)
		_, exec := f.planInput(t, flagInput([]string{"a", "old"}, nil, waitOff))
		_, err := exec(t.Context())
		ce := conflictOf(t, err)
		assert.Equal(t, withNames, ce.Message)
		assert.Equal(t, listedPreview("a", "old"), ce.Hint)
	})
	t.Run("--wait=false with no namespace whose deletion started", func(t *testing.T) {
		t.Parallel()
		f := newProjectFixture(t, member("a", "1"))
		changed(f)
		f.down.deleteErr = func(_, name, _ string, dryRun bool) error {
			if !dryRun && name == "a" {
				return clierr.New(clierr.CodeNotFound, "not found")
			}
			return nil
		}
		_, exec := f.planInput(t, flagInput([]string{"a"}, nil, waitOff))
		_, err := exec(t.Context())
		ce := conflictOf(t, err)
		assert.Equal(t, textProjectChanged, ce.Message)
		assert.Equal(t, plainPreview, ce.Hint)
	})
	t.Run("--wait=false with a command longer than the limit", func(t *testing.T) {
		t.Parallel()
		items, names := longMembers(400)
		f := newProjectFixture(t, items...)
		changed(f)
		_, exec := f.planInput(t, flagInput(names, nil, waitOff))
		_, err := exec(t.Context())
		ce := conflictOf(t, err)
		assert.Equal(t, textProjectChanged, ce.Message)
		assert.Equal(t, plainPreview, ce.Hint)
	})
}
