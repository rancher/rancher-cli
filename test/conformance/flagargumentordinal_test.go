package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// positionTextRE matches a text that names the position of an argument in a
// form other than the one clierr.FlagArgument writes ("the 2nd --from-file"):
// the word "argument" or "occurrence" (or a "#", or the word "position")
// followed by a number, a format verb (%d, %v, %s, %-3d, %[1]d) or an operand
// that is not a literal (shown as \x00 when the literals joined by + are read
// as one text, as in "argument #" + strconv.Itoa(n)). The text of a list item
// of a server response ("item %d", "index %d") and of an issue reference
// ("rancher/rancher#57111") is not about an argument and is out of its scope.
// The forms it does not cover: other words before a number ("word 2", "no. 2",
// "number 2" with no "argument" before it, "--from-file[2]", "the %dth
// --from-file"), a number and its word kept in separate statements, and a
// position written in words ("the second --from-file").
var positionTextRE = regexp.MustCompile(`(?i)\b(argument|occurrence)s? (#|number |at position |at index )?(%[^a-z]*[a-z]|\x00|[0-9]+)|--[a-z-]+ #[0-9]|#(%|\x00)|\bposition (%|\x00)`)

// positionTextAllowlist lists the functions whose literals match
// positionTextRE but name no argument of a repeated flag, each as
// "path#Function" or "path#Receiver.Method", with the reason. An entry that
// matches no literal fails the scan.
var positionTextAllowlist = map[string]string{
	"internal/cli/adapter.go#unknownFlagText":       "the position of an unknown flag among the words typed after rancher; it is not an argument of a repeated flag",
	"internal/cli/profileselect.go#nameArgumentRun": "the word argument means the name argument of a command (rancher <command> <name>), followed by the name; no number",
	"internal/config/selection.go#Selection.typed":  "the word argument means the name argument of a command, followed by the name; no number",
	"internal/runtime/pipeline.go#RepeatedArgError": "the position of a typed positional argument of a command that takes several names; no repeated flag",
	"internal/runtime/registry.go#validateArgs":     "the word argument means a positional argument of a command, shown by its name (%q), in the error for a command whose declaration puts a repeated argument before the last one; no number",
	"internal/runtime/pipeline.go#BoolValueError":   "the position of a typed word among the arguments of a command that takes a secret input; the text cannot quote the word; it is not an argument of a repeated flag",
}

// positionTextHit is one literal, or one + chain of literals, that matches
// positionTextRE.
type positionTextHit struct {
	key  string
	line int
}

// positionTextHits lists every string literal or + chain of literals in f that
// matches positionTextRE, with the function it is in.
func positionTextHits(fset *token.FileSet, filePath string, f *ast.File) []positionTextHit {
	var hits []positionTextHit
	for _, c := range foldedChains(f) {
		loc := positionTextRE.FindStringIndex(c.text)
		if loc == nil {
			continue
		}
		at := c.literalAt(loc[0])
		hits = append(hits, positionTextHit{key: filePath + "#" + enclosingFunction(f, at.Pos()), line: fset.Position(at.Pos()).Line})
	}
	return hits
}

// ordinalCallHits lists "path:line" for every call of clierr.Ordinal in f. The
// package clierr calls Ordinal itself, through FlagArgument; every other file
// writes the ordinal of an argument through FlagArgument.
func ordinalCallHits(fset *token.FileSet, filePath string, f *ast.File) []string {
	if strings.HasPrefix(filePath, "internal/clierr/") {
		return nil
	}
	var hits []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Ordinal" {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "clierr" {
			hits = append(hits, filePath+":"+strconv.Itoa(fset.Position(call.Pos()).Line))
		}
		return true
	})
	return hits
}

// positionTextProblems lists what is wrong with the files: a literal that
// names an argument by a number, outside the allowlist; a call of
// clierr.Ordinal outside the package clierr; and an allowlist entry that
// matches no literal.
func positionTextProblems(fset *token.FileSet, paths []string, files []*ast.File, allowlist map[string]string) []string {
	var problems []string
	used := map[string]bool{}
	for i, f := range files {
		for _, h := range positionTextHits(fset, paths[i], f) {
			if allowlist[h.key] != "" {
				used[h.key] = true
				continue
			}
			problems = append(problems, h.key+":"+strconv.Itoa(h.line)+": a text names an argument by a number; name an argument of a repeated flag with clierr.FlagArgument, as \"the 2nd --from-file\"; a text that names an argument but not its position goes in positionTextAllowlist with a reason")
		}
		for _, h := range ordinalCallHits(fset, paths[i], f) {
			problems = append(problems, h+": clierr.Ordinal is called outside the package clierr; name an argument of a repeated flag with clierr.FlagArgument")
		}
	}
	var stale []string
	for key := range allowlist {
		if !used[key] {
			stale = append(stale, key)
		}
	}
	slices.Sort(stale)
	for _, key := range stale {
		problems = append(problems, key+": the allowlist entry matches no literal; remove it")
	}
	return problems
}

// TestAnArgumentOfARepeatedFlagIsNamedByItsOrdinal asserts that no string in
// the production source names an argument by a number: the word "argument" or
// "occurrence", a "#" or the word "position" followed by a number, a format
// verb or an operand built at run time ("argument #2", "argument %d",
// "argument #" + strconv.Itoa(n), "position %d"). It asserts too that no file
// outside the package clierr calls clierr.Ordinal. A refusal that names an
// argument of a repeated flag, such as --from-file, --set or --values, must
// write it through clierr.FlagArgument: "the 2nd --from-file". The allowlist
// lists each function whose literals number something else, with its reason;
// an entry that matches no literal fails. The allowlist is per function: a new
// numbered text inside a listed function passes. The scan reads literals
// joined across + chains; positionTextRE lists the forms it does not cover. A
// call of Ordinal made through a renamed import, a dot import or a function
// value (f := clierr.Ordinal) is not seen, and every file of internal/clierr
// is exempt from the call check.
func TestAnArgumentOfARepeatedFlagIsNamedByItsOrdinal(t *testing.T) {
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	require.NotEmpty(t, tree.files, "the walk saw no source files")
	for key, reason := range positionTextAllowlist {
		assert.NotEmpty(t, reason, "%s: an allowlist entry carries its reason", key)
	}
	for _, p := range positionTextProblems(tree.fset, tree.paths, tree.files, positionTextAllowlist) {
		assert.Fail(t, p)
	}
}

// docPositionRE matches "argument #2" and "arguments #1 and #2" in the text of
// a document, a script or a golden file.
var docPositionRE = regexp.MustCompile(`(?i)\bargument(s)? #[0-9]`)

// docPositionExtensions are the file types, other than Go, whose text the scan
// of documents reads.
var docPositionExtensions = []string{".md", ".txtar", ".txt", ".json", ".golden", ".yaml", ".yml"}

// TestNoDocumentNamesAnArgumentOfARepeatedFlagByANumber asserts that no
// tracked document, script or golden file writes an argument of a repeated
// flag as "argument #2". Other numbered forms ("argument 2 of --from-file")
// are not scanned in documents.
func TestNoDocumentNamesAnArgumentOfARepeatedFlagByANumber(t *testing.T) {
	files, err := repositoryFiles()
	require.NoError(t, err)
	const self = "test/conformance/flagargumentordinal_test.go"
	scanned := 0
	for _, p := range files {
		if p == self || !slices.Contains(docPositionExtensions, path.Ext(p)) {
			continue
		}
		raw, err := os.ReadFile(p)
		require.NoError(t, err)
		scanned++
		for i, line := range strings.Split(string(raw), "\n") {
			if docPositionRE.MatchString(line) {
				assert.Fail(t, p+":"+strconv.Itoa(i+1)+": an argument of a repeated flag is named by a number; write it as \"the 2nd --from-file\"")
			}
		}
	}
	require.NotZero(t, scanned, "the walk saw no documents")
}

// TestPositionTextScanFindsEveryFormOfTheLiteral asserts what the scan reports
// for a fixture. It reports each text that names an argument by a number, a
// format verb or an operand that is not a literal (strconv.Itoa, fmt.Sprint,
// %s, %v, %[1]d), a literal split across a + chain, a raw string, a literal
// inside a method and a call of clierr.Ordinal. It passes the text that
// clierr.FlagArgument writes, a comment, a list item, a text with "argument"
// and no number, and the allowlisted literals. An allowlist entry that matches
// no literal is a problem. It asserts too that the allowlist is per function:
// a numbered text inside a listed function passes.
func TestPositionTextScanFindsEveryFormOfTheLiteral(t *testing.T) {
	src := "package p\n" +
		"type T struct{}\n" +
		"func hash() string { return \"--from-file argument #%d is bad\" }\n" +
		"func bare() string { return \"--set #2 is bad\" }\n" +
		"func word() string { return \"argument 3 is bad\" }\n" +
		"func at() string { return \"argument at position %d\" }\n" +
		"func occurrence() string { return \"occurrence %d is bad\" }\n" +
		"func split() string { return \"argument \" + \"#%d\" }\n" +
		"func raw() string { return `arguments #1 and #2` }\n" +
		"func (t *T) nested() func() string { return func() string { return \"x \" + \"position %d\" } }\n" +
		"func ordinal() string { return clierr.Ordinal(2) }\n" +
		"func fine() string { return \"the 2nd --from-file\" }\n" +
		"func item() string { return \"item %d has no id\" }\n" +
		"func index() string { return \"the list item at index %d in the response\" }\n" +
		"func issue() string { return \"rancher/rancher#57111\" }\n" +
		"// argument #3 in a comment is not text\n" +
		"func allowed() string { return \"unknown flag at argument %d\" }\n" +
		"func itoa(n int) string { return \"--from-file argument #\" + strconv.Itoa(n) }\n" +
		"func itoaNoHash(n int) string { return \"--from-file argument \" + strconv.Itoa(n) }\n" +
		"func sprint(n int) string { return \"argument #\" + fmt.Sprint(n) + \" is bad\" }\n" +
		"func verbS(s string) string { return fmt.Sprintf(\"--from-file argument #%s\", s) }\n" +
		"func verbV(n int) string { return fmt.Sprintf(\"argument %v\", n) }\n" +
		"func verbIndexed(n int) string { return fmt.Sprintf(\"argument #%[1]d\", n) }\n" +
		"func hashOperand(flag string, n int) string { return flag + \" #\" + strconv.Itoa(n) }\n" +
		"func positionOperand(n int) string { return \"at position \" + strconv.Itoa(n) }\n" +
		"func nameArgument(name string) string { return \"the name argument \" + name }\n" +
		"func plain() string { return \"the first argument is required; arguments <a> and <b>\" }\n" +
		"func listed(first bool) string {\n" +
		"\tif first { return \"unknown flag at argument %d\" }\n" +
		"\treturn \"--values argument #%d\"\n" +
		"}\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	require.NoError(t, err)
	var got []string
	for _, h := range positionTextHits(fset, "p.go", f) {
		got = append(got, h.key+":"+strconv.Itoa(h.line))
	}
	assert.Equal(t, []string{
		"p.go#hash:3", "p.go#bare:4", "p.go#word:5", "p.go#at:6", "p.go#occurrence:7",
		"p.go#split:8", "p.go#raw:9", "p.go#T.nested:10", "p.go#allowed:17",
		"p.go#itoa:18", "p.go#itoaNoHash:19", "p.go#sprint:20", "p.go#verbS:21", "p.go#verbV:22",
		"p.go#verbIndexed:23", "p.go#hashOperand:24", "p.go#positionOperand:25", "p.go#nameArgument:26",
		"p.go#listed:29", "p.go#listed:30",
	}, got)
	assert.Equal(t, []string{"p.go:11"}, ordinalCallHits(fset, "p.go", f))
	assert.Empty(t, ordinalCallHits(fset, "internal/clierr/p.go", f), "the package clierr calls Ordinal itself")

	problems := positionTextProblems(fset, []string{"p.go"}, []*ast.File{f}, nil)
	assert.Len(t, problems, 21, "every hit and the call of Ordinal is a problem: %v", problems)

	allowed := map[string]string{"p.go#allowed": "the position of a word on the command line", "p.go#nameArgument": "the name argument of a command", "p.go#listed": "the position of a word", "p.go#gone": "r"}
	problems = positionTextProblems(fset, []string{"p.go"}, []*ast.File{f}, allowed)
	assert.Len(t, problems, 18, "the allowlisted literals drop out and the entry that matches no literal joins: %v", problems)
	assert.NotContains(t, strings.Join(problems, "\n"), "p.go#allowed")
	assert.NotContains(t, strings.Join(problems, "\n"), "p.go#nameArgument")
	// The allowlist is per function: both numbered literals of listed pass
	// with the one row for that function.
	assert.NotContains(t, strings.Join(problems, "\n"), "p.go#listed")
	assert.Contains(t, problems[len(problems)-1], "p.go#gone: the allowlist entry matches no literal")
}

// TestDocumentPositionScanFindsTheForm asserts what the scan of documents
// matches: both numbered forms, in any case, and what it passes.
func TestDocumentPositionScanFindsTheForm(t *testing.T) {
	for _, line := range []string{"--from-file argument #1 cannot be read", "--from-file arguments #1 and #2 give the same key", "Argument #4 is bad"} {
		assert.True(t, docPositionRE.MatchString(line), line)
	}
	for _, line := range []string{"the 2nd --from-file cannot be read", "an argument and a # comment", "unknown flag at argument 4 after rancher"} {
		assert.False(t, docPositionRE.MatchString(line), line)
	}
}
