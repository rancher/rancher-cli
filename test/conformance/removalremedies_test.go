package conformance

import (
	"fmt"
	"go/ast"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// configEditPath is the file that writes the texts of config edit itself.
const configEditPath = "internal/commands/configcmd/config_edit.go"

// lineBreak is a line break with the indent after it and, in a source file,
// the comment marker: a document or a comment wraps at about 80 columns, and
// a command can break across a line.
var lineBreak = regexp.MustCompile(`\s*\n\s*(?://\s*)?`)

// editWordsName is the name of the constant config.EditWords, which no
// production code outside config edit's own file may use.
var editWordsName = regexp.MustCompile(`\bEditWords\b`)

// configEditMentions is the number of times text mentions the command config
// edit, with each line break and the indent after it read as one space.
func configEditMentions(text string) int {
	return strings.Count(lineBreak.ReplaceAllString(text, " "), "config edit")
}

// configEditSourceAllowed maps each production Go file outside config edit's
// own to the number of times it mentions config edit and why none of them is a
// remedy that removes a kubectl login. A remedy that removes one gives auth
// delete-profile.
var configEditSourceAllowed = map[string]requestAllowance{
	"internal/cli/capability_coverage.go": {1, "the row that says config edit has no resource kind"},
	"internal/config/config.go":           {1, "a comment about the byte-for-byte write config edit makes"},
	"internal/config/configversion.go":    {1, "a comment about the file config edit edits"},
	"internal/config/persistlogin.go":     {1, "a comment about a write that races a config edit"},
	"internal/config/validate.go":         {1, "a comment about the validation config edit runs before it writes"},
	"internal/config/write.go":            {2, "the comment of the write-back path of config edit"},
	"internal/runtime/registry.go":        {2, "the descriptions of the editor variables config edit reads"},
}

// configEditDocumentAllowed is configEditSourceAllowed for the documents and
// the skill topics.
var configEditDocumentAllowed = map[string]requestAllowance{
	"COMMANDS.md":                       {1, "the row of config edit, which gives auth delete-profile as the command that removes a kubectl login"},
	"REFERENCE.md":                      {5, "what config edit refuses to change in credentialStore, the editor variables it reads, its Notepad tab on Windows, and a sentence about how config edit writes the file (the edited text as it is), which is not a remedy"},
	"ARCHITECTURE.md":                   {3, "the restriction list of config edit: the binding stamp, defaultProfile and tokenReuse, which it would write without the stamp move, and a sentence about how config edit writes the file (the edited text as it is), which is not a remedy"},
	"skills/rancher/references/auth.md": {3, "what config edit refuses to change in credentialStore, its topic heading and its description, which gives auth delete-profile"},
}

// removalDocuments lists the documents the scan reads: REFERENCE.md,
// COMMANDS.md, README.md, MIGRATING.md, ARCHITECTURE.md, SURFACE.md,
// BEHAVIOR.md and every topic file of the skill.
func removalDocuments(t *testing.T) []string {
	t.Helper()
	files, err := repositoryFiles()
	require.NoError(t, err)
	var out []string
	for _, path := range files {
		switch {
		case path == "REFERENCE.md", path == "COMMANDS.md", path == "README.md",
			path == "MIGRATING.md", path == "ARCHITECTURE.md", path == "SURFACE.md", path == "BEHAVIOR.md", strings.HasPrefix(path, skillDirectory+"references/"):
			out = append(out, path)
		}
	}
	require.Contains(t, out, "REFERENCE.md")
	return out
}

// checkConfigEditMentions compares the mentions found in each file of the
// scan with its allowlist: a file with more or fewer mentions than its row,
// a file with mentions and no row, and a row for a file with none fail.
func checkConfigEditMentions(found map[string]int, allowed map[string]requestAllowance) []string {
	var problems []string
	for _, path := range slices.Sorted(maps.Keys(found)) {
		a, ok := allowed[path]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s mentions config edit %d time(s): a remedy that removes a kubectl login gives auth delete-profile; add a row with the reason when the mention is not one", path, found[path]))
		case a.count != found[path]:
			problems = append(problems, fmt.Sprintf("%s mentions config edit %d time(s), the row covers %d (%s)", path, found[path], a.count, a.why))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(allowed)) {
		if found[path] == 0 {
			problems = append(problems, "the row for "+path+" matches nothing: remove it")
		}
	}
	return problems
}

// TestNoRemedyUsesConfigEditToRemoveAKubectlLogin asserts the text config
// edit appears, outside config edit's own file, only where the allowlist
// says it is not a way to remove a kubectl login: in the production Go
// files, and in the documents and skill topics read with each line break and
// the indent after it joined to one space. The name config.EditWords is in
// none of the production files outside config edit's own.
func TestNoRemedyUsesConfigEditToRemoveAKubectlLogin(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	source := map[string]int{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || inTestdata(path) || path == configEditPath {
			continue
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		if n := configEditMentions(string(data)); n > 0 {
			source[path] = n
		}
		assert.False(t, editWordsName.Match(data), "%s uses EditWords: config edit is not the way to remove a kubectl login", path)
	}
	for _, p := range checkConfigEditMentions(source, configEditSourceAllowed) {
		t.Error(p)
	}
	documents := map[string]int{}
	for _, path := range removalDocuments(t) {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		if n := configEditMentions(string(data)); n > 0 {
			documents[path] = n
		}
	}
	for _, p := range checkConfigEditMentions(documents, configEditDocumentAllowed) {
		t.Error(p)
	}
}

// TestConfigEditMentionScanFixtures asserts the scan reports a mention on one
// line, a mention a document wraps across two lines with an indent, and a
// mention a comment wraps across two lines, and reports none for a text
// that does not mention the command; and that the name EditWords is found.
func TestConfigEditMentionScanFixtures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		want       int
	}{
		{"one line", "remove it with `rancher config edit`", 1},
		{"a wrapped document line", "remove it with `rancher config\n  edit`", 1},
		{"a wrapped comment", "// remove it with rancher config\n\t// edit", 1},
		{"two mentions", "config edit, then config\nedit", 2},
		{"a text that does not mention it", "config set-token-reuse off\nedit the file", 0},
	} {
		assert.Equal(t, tc.want, configEditMentions(tc.text), tc.name)
	}
	assert.True(t, editWordsName.MatchString("clierr.NewCommand(config.EditWords)"))
	assert.False(t, editWordsName.MatchString("MyEditWordsList"))
}

// removalRemedyRenderers maps each production file that calls
// config.PluginLoginRemoval to the test that renders what it writes for a
// kubectl login and asserts the command it gives. The tests that render the
// remedies of the exec plugin also run each command that removes a concrete
// kubectl login, through the real command tree.
var removalRemedyRenderers = map[string]string{
	"internal/token/owner.go":                        "internal/token TestEveryRemovalRemedyOfAKubectlLoginUsesAuthDeleteProfileAndRuns",
	"internal/token/replace.go":                      "internal/token TestEveryRemovalRemedyOfAKubectlLoginUsesAuthDeleteProfileAndRuns",
	"internal/token/callclients.go":                  "internal/token TestEveryRemovalRemedyOfAKubectlLoginUsesAuthDeleteProfileAndRuns",
	"internal/token/revocationplan.go":               "internal/token TestTheNextLoginWarningOfAnExecLoginEntryNamesItsRemoval",
	"internal/config/serverurl.go":                   "internal/config TestServerURLOriginTexts",
	"internal/commands/configcmd/config_edit.go":     "internal/commands/configcmd TestConfigEditRefusesAChangedKubectlLoginAndGivesTheCommandThatRemovesIt",
	"internal/commands/configcmd/set_token_reuse.go": "internal/commands/configcmd TestSetTokenReuseOffListsDormantPluginLogins",
}

// filesUsing lists the files of the tree that use the function name, other
// than the file that declares it, once each.
func filesUsing(tree parsedSourceTree, name string) []string {
	var out []string
	for i, f := range tree.files {
		declared := map[*ast.Ident]bool{}
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Name.Name == name {
				declared[fd.Name] = true
			}
		}
		used := false
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == name && !declared[id] {
				used = true
			}
			return !used
		})
		if used {
			out = append(out, tree.paths[i])
		}
	}
	return out
}

// TestEveryUseOfPluginLoginRemovalIsRenderedByATest asserts every production
// file that calls config.PluginLoginRemoval, the one source of the command
// that removes a kubectl login, is in removalRemedyRenderers with a test that
// exists and renders it; a new remedy for the removal cannot be added
// without a test that reads it. It reports the files it found.
func TestEveryUseOfPluginLoginRemovalIsRenderedByATest(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	found := filesUsing(tree, "PluginLoginRemoval")
	require.NotEmpty(t, found)
	t.Logf("production files that call PluginLoginRemoval: %s", strings.Join(found, ", "))
	tests := map[string][]string{}
	for _, path := range found {
		renderer, ok := removalRemedyRenderers[path]
		if !assert.True(t, ok, "%s calls PluginLoginRemoval and no test that renders it is listed in removalRemedyRenderers", path) {
			continue
		}
		dir, name, _ := strings.Cut(renderer, " ")
		if _, read := tests[dir]; !read {
			tests[dir] = testFunctionNames(t, dir)
		}
		assert.Contains(t, tests[dir], name, "%s: the test that renders %s does not exist", renderer, path)
	}
	for _, path := range slices.Sorted(maps.Keys(removalRemedyRenderers)) {
		assert.Contains(t, found, path, "removalRemedyRenderers lists %s, which calls PluginLoginRemoval no longer", path)
	}
}

// TestPluginLoginRemovalScanFixtures asserts the scan finds a call of the
// function and a function value, and not its declaration.
func TestPluginLoginRemovalScanFixtures(t *testing.T) {
	t.Parallel()
	parse := func(src string) parsedSourceTree {
		fset, f := parseSnippet(t, "x/p/p.go", "package p\n"+src)
		return parsedSourceTree{fset: fset, files: []*ast.File{f}, paths: []string{"x/p/p.go"}}
	}
	assert.Equal(t, []string{"x/p/p.go"}, filesUsing(parse("func f() { _ = config.PluginLoginRemoval(\"a\") }"), "PluginLoginRemoval"))
	assert.Equal(t, []string{"x/p/p.go"}, filesUsing(parse("var g = config.PluginLoginRemoval"), "PluginLoginRemoval"))
	assert.Empty(t, filesUsing(parse("func PluginLoginRemoval(name string) string { return name }"), "PluginLoginRemoval"))
}
