package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEveryNamePositionOfAGetCompletes asserts that the second and the third
// name of get namespace complete as the first does, from the live list, that a
// name the line already gives, or names in the project form, is not offered
// again, and that an empty name on the line leaves nothing to offer.
// Not parallel: it sets the process environment and the stored config.
func TestEveryNamePositionOfAGetCompletes(t *testing.T) {
	var d runtime.Descriptor
	var lc completion.Completer
	for _, e := range buildEntries() {
		probe := e.make(runDeps{})
		if probe.Describe().Name == "get namespace" {
			d = probe.Describe()
			lc, _ = probe.(completion.Completer)
		}
	}
	require.Equal(t, "get namespace", d.Name)
	cluster := []string{"--cluster", "c-guard"}
	for _, tt := range []struct {
		name  string
		typed []string
		want  []string
	}{
		{name: "the first name", want: []string{"default", "kube-system"}},
		{name: "the second name", typed: []string{"other"}, want: []string{"default", "kube-system"}},
		{name: "the third name", typed: []string{"x", "y"}, want: []string{"default", "kube-system"}},
		{name: "a name already typed is not offered", typed: []string{"default"}, want: []string{"kube-system"}},
		{name: "every name already typed", typed: []string{"kube-system", "x", "default"}},
		{name: "a first name that is empty", typed: []string{""}},
		{name: "an empty name among the names typed", typed: []string{"x", "", "y"}},
		{name: "a namespace takes no <cluster id>:<project id> spelling", typed: []string{"c-guard:default"}, want: []string{"default", "kube-system"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := newNamespaceListServer(t, 200, 200)
			liveFixture(t, server.srv)
			tail := slices.Concat(cluster, tt.typed)
			site := CompletionSite{Kind: SitePositional, Index: len(tt.typed), Args: tt.typed}
			got := completeSite(t.Context(), site, d, nil, lc, tail)
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

// TestCandidateAlreadyTyped asserts which typed values are an id or another
// spelling of the object of a completion line: its id, the other whole values
// the source gave for the line, and for a project <cluster id>:<project id>.
// The description the line shows is never compared.
func TestCandidateAlreadyTyped(t *testing.T) {
	t.Parallel()
	project := nameForms{qualifiedID: true}
	long := strings.Repeat("a", 60)
	for _, tt := range []struct {
		name, typed, cand string
		forms             nameForms
		others            []string
		want              bool
	}{
		{"the id", "c-aaa11", "c-aaa11:prod", nameForms{}, nil, true},
		{"the id of a line with no description", "web-1", "web-1", nameForms{}, nil, true},
		{"the display name the source gave", "prod", "c-aaa11", nameForms{}, []string{"prod"}, true},
		{"a display name of 60 characters the source gave", long, "cc-1:" + long[:55] + "...", nameForms{}, []string{long}, true},
		{"the description of the line when the source gave no spelling", "prod", "c-aaa11:prod", nameForms{}, nil, false},
		{"the cut description of a long display name", long[:55] + "...", "cc-1:" + long[:55] + "...", nameForms{}, []string{long}, false},
		{"the id with the cattle-global-data: prefix", "cattle-global-data:cc-1", "cc-1", nameForms{}, []string{"cattle-global-data:cc-1"}, true},
		{"the display name of a kind that gives none", "alice", "u-1:alice", nameForms{}, nil, false},
		{"the project as <cluster id>:<project id>", "c-x:p-1", "p-1:web", project, nil, true},
		{"the display name of a project", "web", "p-1:web", project, nil, false},
		{"a namespace as <cluster id>:<project id>", "c-guard:default", "default", nameForms{}, nil, false},
		{"another id", "c-bbb22", "c-aaa11:prod", nameForms{}, []string{"prod"}, false},
		{"another display name", "dev", "c-aaa11", nameForms{}, []string{"prod"}, false},
		{"another project as <cluster id>:<project id>", "c-x:p-2", "p-1:web", project, nil, false},
		{"an empty value", "", "c-aaa11", nameForms{}, []string{"prod"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, candidateAlreadyTyped(tt.typed, tt.cand, tt.forms, tt.others))
		})
	}
}

// TestNameFormsOf asserts that the get of a project takes <cluster id>:<project
// id> by rule and no other get does: the other spellings come from the source.
func TestNameFormsOf(t *testing.T) {
	t.Parallel()
	assert.Equal(t, nameForms{qualifiedID: true}, nameFormsOf("get project"))
	for _, command := range []string{"get cluster", "get user", "get namespace", "get pod", "get cloud-credential", "get unknown-kind"} {
		assert.Equal(t, nameForms{}, nameFormsOf(command), command)
	}
}

// spellingsOf is a spellingLog with the given other values by token.
func spellingsOf(byToken map[string][]string) *spellingLog { return &spellingLog{byToken: byToken} }

// TestWithoutTypedNames asserts that get user alice <TAB> still offers the id
// u-1 of the user that alice is the username of, that a project typed as
// <cluster id>:<project id> is not offered again, and that a cluster or a cloud
// credential typed by one spelling is not offered by another.
func TestWithoutTypedNames(t *testing.T) {
	t.Parallel()
	none := spellingsOf(nil)
	users := []string{"u-1:alice", "u-2:bob"}
	assert.Equal(t, users, withoutTypedNames(slices.Clone(users), []string{"alice"}, nameFormsOf("get user"), none))
	assert.Equal(t, []string{"u-2:bob"}, withoutTypedNames(slices.Clone(users), []string{"u-1"}, nameFormsOf("get user"), none))
	projects := []string{"p-1:web", "p-2:api"}
	assert.Equal(t, []string{"p-2:api"}, withoutTypedNames(slices.Clone(projects), []string{"c-x:p-1"}, nameFormsOf("get project"), none))
	clusters := []string{"c-aaa11", "c-bbb22"}
	clusterNames := spellingsOf(map[string][]string{"c-aaa11": {"prod"}, "c-bbb22": {"dev"}})
	assert.Equal(t, []string{"c-bbb22"}, withoutTypedNames(slices.Clone(clusters), []string{"prod"}, nameFormsOf("get cluster"), clusterNames))
	credentials := []string{"cc-1:prod", "prod:cc-1", "cc-2:dev", "dev:cc-2"}
	credentialNames := spellingsOf(map[string][]string{
		"cc-1": {"cattle-global-data:cc-1", "prod", "cattle-global-data:prod"}, "prod": {"cc-1", "cattle-global-data:cc-1", "cattle-global-data:prod"},
		"cc-2": {"cattle-global-data:cc-2", "dev", "cattle-global-data:dev"}, "dev": {"cc-2", "cattle-global-data:cc-2", "cattle-global-data:dev"},
	})
	for _, typed := range []string{"cc-1", "prod", "cattle-global-data:cc-1", "cattle-global-data:prod"} {
		assert.Equal(t, []string{"cc-2:dev", "dev:cc-2"},
			withoutTypedNames(slices.Clone(credentials), []string{typed}, nameFormsOf("get cloud-credential"), credentialNames),
			"get cloud-credential %s <TAB> leaves out the other spellings of that credential", typed)
	}
}

// TestEmittedSpellingsLeaveOutTheCandidate asserts, from a source's Result
// through emitResult, that the values a source gives for an object are compared
// whole: a cloud credential with a display name of 60 characters, which the
// description of its id cuts, is left out by that name, by its id and by its
// id with the cattle-global-data: prefix; a cluster is left out by its display
// name.
func TestEmittedSpellingsLeaveOutTheCandidate(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 60)
	site := CompletionSite{Kind: SitePositional}
	credentials := completion.Result{
		Names:        []string{"cc-1", long, "cc-2"},
		Descriptions: map[string]string{"cc-1": long, long: "cc-1"},
		Spellings: map[string][]string{
			"cc-1": {"cattle-global-data:cc-1", long, "cattle-global-data:" + long},
			long:   {"cc-1", "cattle-global-data:cc-1", "cattle-global-data:" + long},
			"cc-2": {"cattle-global-data:cc-2"},
		},
	}
	for _, typed := range []string{"cc-1", long, "cattle-global-data:cc-1", "cattle-global-data:" + long} {
		ctx, log := withSpellingLog(t.Context())
		lines := emitResult(ctx, site, credentials)
		require.Len(t, lines, 3)
		left := withoutTypedNames(lines, []string{typed}, nameForms{}, log)
		require.Len(t, left, 1, "typed %q", typed)
		assert.Equal(t, "cc-2", candidateToken(left[0]), "typed %q", typed)
	}
	ctx, log := withSpellingLog(t.Context())
	lines := emitResult(ctx, site, completion.Result{Names: []string{"c-aaa11", "c-bbb22"}, Spellings: map[string][]string{"c-aaa11": {"prod"}}})
	assert.Equal(t, []string{"c-bbb22"}, withoutTypedNames(lines, []string{"prod"}, nameForms{}, log))
}
