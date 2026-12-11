package conformance

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// handleKindListMinimum is how many distinct kinds that take a handle a
// Markdown unit must have, as code spans, to count as a list of them.
const handleKindListMinimum = 3

// handleKindLists is the number of lists of the kinds that take a handle that
// each Markdown file has. A list in a file with no row here, or a different
// count, fails the check: a new list needs a row here, and a list that was
// reworded or cut below handleKindListMinimum kinds is found missing.
//
// The REFERENCE.md paragraph about live completion is one of the lists. A kind
// with a Handle and no live completion source makes this check want it in
// that paragraph, and the check of that paragraph (internal/cli) wants it out.
// The two disagree about it; the fix is another wording that both accept,
// stated in both.
var handleKindLists = map[string]int{
	"COMMANDS.md":                         1,
	"REFERENCE.md":                        3,
	"skills/rancher/SKILL.md":             1,
	"skills/rancher/references/errors.md": 1,
}

// kindsBesideHandleKindLists are kinds a list may have next to the kinds that
// take a handle, with the reason each does not count as one of them.
var kindsBesideHandleKindLists = map[string]string{
	"cluster": "takes an id or a display name, which SKILL.md says in the sentence after the list",
}

var codeSpanPattern = regexp.MustCompile("`([^`]+)`")

// handleKindNames returns the names of the kinds whose row sets Handle,
// sorted.
func handleKindNames() []string {
	var names []string
	for _, k := range kinds.All() {
		if k.Handle != nil {
			names = append(names, k.Name)
		}
	}
	slices.Sort(names)
	return names
}

// handleKindListProblems checks the Markdown files in texts (path to
// content) against the kind table. A unit (paragraph, list item or table row)
// with at least handleKindListMinimum of the kinds in want written as code
// spans is a list of them; its kinds, the code spans that are kind names
// except those in kindsBesideHandleKindLists, must equal want. Each file must have the number
// of lists that expected states for it.
//
// The check has limits. It sees a list only when the unit has at least
// handleKindListMinimum of the kinds as code spans of their Name: a list that
// spells a kind by its Key (managementnode) or by an alias or plural (users)
// counts that kind as absent, a list in prose is not seen, and a list of fewer
// than three kinds is not seen. A unit that has three of the kinds for another
// reason fails with the kinds it lacks; the fix is another wording.
func handleKindListProblems(texts map[string]string, want []string, expected map[string]int) []string {
	allKinds := map[string]bool{}
	for _, k := range kinds.All() {
		allKinds[k.Name] = true
	}
	var problems []string
	found := map[string]int{}
	for _, path := range slices.Sorted(maps.Keys(texts)) {
		for _, unit := range markdownUnits(texts[path]) {
			var named []string
			handles := 0
			for _, m := range codeSpanPattern.FindAllStringSubmatch(unit, -1) {
				name := m[1]
				if !allKinds[name] || kindsBesideHandleKindLists[name] != "" || slices.Contains(named, name) {
					continue
				}
				named = append(named, name)
				if slices.Contains(want, name) {
					handles++
				}
			}
			if handles < handleKindListMinimum {
				continue
			}
			found[path]++
			slices.Sort(named)
			if slices.Equal(named, want) {
				continue
			}
			var missing, extra []string
			for _, name := range want {
				if !slices.Contains(named, name) {
					missing = append(missing, name)
				}
			}
			for _, name := range named {
				if !slices.Contains(want, name) {
					extra = append(extra, name)
				}
			}
			var parts []string
			if len(missing) > 0 {
				parts = append(parts, fmt.Sprintf("lacks %v", missing))
			}
			if len(extra) > 0 {
				parts = append(parts, fmt.Sprintf("has %v, which take no id", extra))
			}
			problems = append(problems, fmt.Sprintf("%s: a list of the kinds that take an id %s (the kinds whose table row sets Handle): %s", path, strings.Join(parts, " and "), unit))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(texts)) {
		if found[path] != expected[path] {
			problems = append(problems, fmt.Sprintf("%s: found %d lists of the kinds that take an id, want %d", path, found[path], expected[path]))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(expected)) {
		if _, ok := texts[path]; !ok {
			problems = append(problems, path+" has a row in handleKindLists but is not a Markdown file of the repository")
		}
	}
	return problems
}

// TestDocListsOfHandleKindsMatchTheKindTable asserts that every list of the
// kinds that take a handle (the kinds whose row sets Handle) in a Markdown
// file of the repository (the files repositoryFiles returns) has exactly those
// kinds, and that each file in handleKindLists has the number of lists its row
// states.
func TestDocListsOfHandleKindsMatchTheKindTable(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	texts := map[string]string{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".md") {
			continue
		}
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		texts[path] = string(raw)
	}
	want := handleKindNames()
	require.GreaterOrEqual(t, len(want), handleKindListMinimum)
	assert.Empty(t, handleKindListProblems(texts, want, handleKindLists))
}

// TestHandleKindListCheckFailsOnADifferentList asserts the check on fixed
// input: a list with every kind passes, a list with a kind cut fails, a list
// with a kind that takes no handle fails, a list in a file with no row in
// handleKindLists fails, a list that a row expects and the file lacks fails, a
// list cut below handleKindListMinimum kinds fails, and a kind in
// kindsBesideHandleKindLists beside a list passes; two kinds are no list.
func TestHandleKindListCheckFailsOnADifferentList(t *testing.T) {
	t.Parallel()
	want := []string{"authconfig", "globalrole", "management-node", "nodedriver", "project", "roletemplate", "user"}
	full := "- Ids: `user`, `project`, `roletemplate`, `globalrole`, `nodedriver`, `authconfig` and\n  `management-node` take an id.\n"
	expected := map[string]int{"a.md": 1}
	assert.Empty(t, handleKindListProblems(map[string]string{"a.md": full}, want, expected))
	assert.Empty(t, handleKindListProblems(map[string]string{"a.md": full + "`cluster` takes an id.\n"}, want, expected))
	assert.Empty(t, handleKindListProblems(map[string]string{"a.md": strings.Replace(full, "take an id.", "take an id; `cluster` takes a name.", 1)}, want, expected))

	cut := strings.Replace(full, "`authconfig` and\n  ", "", 1)
	cutProblems := handleKindListProblems(map[string]string{"a.md": cut}, want, expected)
	require.Len(t, cutProblems, 1, "one kind cut from a list")
	assert.Contains(t, cutProblems[0], "lacks [authconfig]")
	assert.NotContains(t, cutProblems[0], "has [")

	extra := strings.Replace(full, "`user`,", "`user`, `secret`,", 1)
	extraProblems := handleKindListProblems(map[string]string{"a.md": extra}, want, expected)
	require.Len(t, extraProblems, 1, "a kind that takes no handle in a list")
	assert.Contains(t, extraProblems[0], "has [secret], which take no id")
	assert.NotContains(t, extraProblems[0], "lacks")

	assert.Len(t, handleKindListProblems(map[string]string{"a.md": full, "b.md": full}, want, expected), 1, "a list in a file that is not expected")
	assert.Len(t, handleKindListProblems(map[string]string{"a.md": "no list here\n"}, want, expected), 1, "an expected list is gone")
	assert.Len(t, handleKindListProblems(map[string]string{}, want, expected), 1, "an expected file is gone")

	below := "- Ids: `user` and `project` take an id.\n"
	assert.Len(t, handleKindListProblems(map[string]string{"a.md": below}, want, expected), 1, "a list cut below the minimum is found missing")

	assert.Empty(t, handleKindListProblems(map[string]string{"a.md": "`user`, `project`: two kinds only.\n"}, want, map[string]int{}), "two kinds are no list")
}
