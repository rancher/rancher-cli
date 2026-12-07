package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serverEntryPhrase finds "server entry", "server's entry", "server config
// entry" and their plural forms, with any run of whitespace between the
// words. A profile is a profile and a kubectl login is a kubectl login in
// every document and comment; the CLI has no "server entry".
var serverEntryPhrase = regexp.MustCompile(`(?i)server('s)?\s+(config\s+)?entr(y|ies)`)

// serverEntryUses counts the whole-word uses of the phrase in text: the
// characters on each side of a use are not a letter, a digit, a hyphen or
// an underscore, as in TestRejectedWordingStaysOut.
func serverEntryUses(text string) int {
	uses := 0
	for _, loc := range serverEntryPhrase.FindAllStringIndex(text, -1) {
		if loc[0] > 0 {
			if r, _ := utf8.DecodeLastRuneInString(text[:loc[0]]); wordingEdge(r) {
				continue
			}
		}
		if loc[1] < len(text) {
			if r, _ := utf8.DecodeRuneInString(text[loc[1]:]); wordingEdge(r) {
				continue
			}
		}
		uses++
	}
	return uses
}

// serverEntryFinding is the failure text for a file that says "server entry"
// and has no allowlist row.
const serverEntryFinding = "says server entry; say profile, kubectl login, or profile or kubectl login"

// serverEntryAllowRow permits the exact number of uses of the phrase in one
// file, with the reason.
type serverEntryAllowRow struct {
	file   string
	uses   int
	reason string
}

// serverEntryDocumentAllowlist lists the documents that keep the phrase.
var serverEntryDocumentAllowlist = []serverEntryAllowRow{
	{"MIGRATING.md", 3, "history of the removed config commands"},
}

// serverEntryCommentAllowlist lists the Go files whose comments keep the
// phrase, and the files that do not parse (with 0 uses).
var serverEntryCommentAllowlist = []serverEntryAllowRow{}

// serverEntryFailures compares the uses found per file with the allowlist.
// found has one key for every file that was read; unparsed names the files that
// could not be parsed. A use with no row, a row with a different count,
// a row that matches nothing, a row for a file the walk did not read, a
// duplicate row and a row with no reason each give a failure. finding is the
// text of the failure for a file with a use and no row.
func serverEntryFailures(found map[string]int, unparsed map[string]bool, allow []serverEntryAllowRow, finding string) []string {
	var failures []string
	rows := map[string]serverEntryAllowRow{}
	for _, row := range allow {
		if strings.TrimSpace(row.reason) == "" {
			failures = append(failures, row.file+": the allowlist row has no reason")
		}
		if _, dup := rows[row.file]; dup {
			failures = append(failures, row.file+": two allowlist rows name the file")
		}
		rows[row.file] = row
	}
	for file, uses := range found {
		row, listed := rows[file]
		switch {
		case !listed && uses > 0:
			failures = append(failures, file+": "+finding+" ("+strconv.Itoa(uses)+" uses)")
		case !listed && unparsed[file]:
			failures = append(failures, file+": does not parse and has no allowlist row")
		case listed && uses != row.uses:
			failures = append(failures, file+": the allowlist row says "+strconv.Itoa(row.uses)+" uses and the file has "+strconv.Itoa(uses))
		case listed && uses == 0 && !unparsed[file]:
			failures = append(failures, file+": the allowlist row matches nothing")
		}
	}
	for file := range rows {
		if _, read := found[file]; !read {
			failures = append(failures, file+": the allowlist row names a file the walk did not read")
		}
	}
	slices.Sort(failures)
	return failures
}

// TestNoServerEntryInMarkdown asserts that no Markdown file of the
// repository says "server entry" (or "server's entry", "server config
// entry" or a plural form) except the rows of serverEntryDocumentAllowlist.
// It reads every .md file git lists, docs/ aside (the ignore rule leaves
// it out), whole, with each run of whitespace collapsed to one space so a
// phrase wrapped over two lines is found; code spans and code blocks are
// read too.
func TestNoServerEntryInMarkdown(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	found := map[string]int{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".md") {
			continue
		}
		src, err := os.ReadFile(path)
		require.NoError(t, err)
		found[path] = serverEntryUses(strings.Join(strings.Fields(string(src)), " "))
	}
	require.Contains(t, found, "ARCHITECTURE.md", "the walk did not read the Markdown files")
	for _, failure := range serverEntryFailures(found, nil, serverEntryDocumentAllowlist, serverEntryFinding) {
		assert.Fail(t, failure)
	}
}

// commentGroupTexts returns the text of each comment group of file with the
// comment markers (//, /* and */) removed and the comments joined with single
// spaces. A phrase wrapped over two lines is then one run of text.
func commentGroupTexts(file *ast.File) []string {
	var texts []string
	for _, group := range file.Comments {
		parts := make([]string, 0, len(group.List))
		for _, c := range group.List {
			text := c.Text
			if rest, ok := strings.CutPrefix(text, "//"); ok {
				text = rest
			} else {
				text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
			}
			parts = append(parts, text)
		}
		texts = append(texts, strings.Join(strings.Fields(strings.Join(parts, " ")), " "))
	}
	return texts
}

// TestNoServerEntryInGoComments asserts that no comment of a non-test Go
// file, testdata packages included, says "server entry" (or "server's entry",
// "server config entry" or a plural form) except the rows of
// serverEntryCommentAllowlist. A comment group is read with its lines joined,
// so a phrase wrapped over two lines is found. It fails when the walk read no
// comment, and on a file that does not parse unless a row names it.
func TestNoServerEntryInGoComments(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	found := map[string]int{}
	unparsed := map[string]bool{}
	groups := 0
	fset := token.NewFileSet()
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			found[path] = 0
			unparsed[path] = true
			continue
		}
		uses := 0
		for _, text := range commentGroupTexts(file) {
			groups++
			uses += serverEntryUses(text)
		}
		found[path] = uses
	}
	require.NotZero(t, groups, "the walk read no comments")
	for _, failure := range serverEntryFailures(found, unparsed, serverEntryCommentAllowlist, serverEntryFinding) {
		assert.Fail(t, failure)
	}
}

// TestServerEntryChecks asserts the checks of both tests above: the phrase
// forms, the edges of a use, a wrapped phrase in a comment, and each failure
// the allowlist comparison gives.
func TestServerEntryChecks(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 1, serverEntryUses("a Server  entry here"))
	assert.Equal(t, 1, serverEntryUses("the server's entries"))
	assert.Equal(t, 1, serverEntryUses("the server config entry"))
	assert.Zero(t, serverEntryUses("a web-server entry"))
	assert.Zero(t, serverEntryUses("the observer entry"))
	assert.Zero(t, serverEntryUses("the server entryway"))

	src := "package p\n\n// the server\n// entry wraps\nvar a int\n\n/* a server\nentries block */\nvar b int // server entry\n"
	file, err := parser.ParseFile(token.NewFileSet(), "p.go", src, parser.ParseComments)
	require.NoError(t, err)
	uses := 0
	for _, text := range commentGroupTexts(file) {
		uses += serverEntryUses(text)
	}
	assert.Equal(t, 3, uses)

	row := func(file string, uses int, reason string) []serverEntryAllowRow {
		return []serverEntryAllowRow{{file, uses, reason}}
	}
	assert.Empty(t, serverEntryFailures(map[string]int{"a.md": 0}, nil, nil, serverEntryFinding))
	assert.NotEmpty(t, serverEntryFailures(map[string]int{"a.md": 1}, nil, nil, serverEntryFinding))
	assert.Empty(t, serverEntryFailures(map[string]int{"a.md": 3}, nil, row("a.md", 3, "history"), serverEntryFinding))
	assert.NotEmpty(t, serverEntryFailures(map[string]int{"a.md": 3}, nil, row("a.md", 2, "history"), serverEntryFinding))
	assert.NotEmpty(t, serverEntryFailures(map[string]int{"a.md": 4}, nil, row("a.md", 3, "history"), serverEntryFinding))
	assert.NotEmpty(t, serverEntryFailures(map[string]int{"a.md": 0}, nil, row("a.md", 1, "history"), serverEntryFinding))
	assert.NotEmpty(t, serverEntryFailures(map[string]int{"a.md": 0}, nil, row("b.md", 1, "history"), serverEntryFinding))
	assert.NotEmpty(t, serverEntryFailures(map[string]int{"a.md": 1}, nil, row("a.md", 1, " "), serverEntryFinding))
	assert.NotEmpty(t, serverEntryFailures(map[string]int{"a.md": 1}, nil, append(row("a.md", 1, "x"), row("a.md", 1, "x")...), serverEntryFinding))
	assert.NotEmpty(t, serverEntryFailures(map[string]int{"a.go": 0}, map[string]bool{"a.go": true}, nil, serverEntryFinding))
	assert.Empty(t, serverEntryFailures(map[string]int{"a.go": 0}, map[string]bool{"a.go": true}, row("a.go", 0, "generated"), serverEntryFinding))
}

// TestRejectedWordingRowNamesEveryFormOfTheServerEntryPhrase asserts the row
// of rejectedWording that refuses the phrase in Go string literals lists the
// same forms serverEntryPhrase finds in documents and comments: with and
// without 's, with and without "config", singular and plural.
func TestRejectedWordingRowNamesEveryFormOfTheServerEntryPhrase(t *testing.T) {
	t.Parallel()
	var forms []string
	for _, possessive := range []string{"", "'s"} {
		for _, config := range []string{"", " config"} {
			for _, noun := range []string{"entry", "entries"} {
				form := "server" + possessive + config + " " + noun
				require.Equal(t, 1, serverEntryUses(form), form)
				forms = append(forms, form)
			}
		}
	}
	var row []string
	for _, r := range rejectedWording {
		if slices.Contains(r.forms, "server entry") {
			row = r.forms
		}
	}
	require.NotEmpty(t, row, "no row of rejectedWording refuses \"server entry\"")
	slices.Sort(forms)
	sorted := slices.Sorted(slices.Values(row))
	assert.Equal(t, forms, sorted)
}
