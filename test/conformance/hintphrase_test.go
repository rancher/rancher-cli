package conformance

import (
	"go/parser"
	"go/token"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A message that points at the hint names the command the hint carries: "the
// command in the hint previews the delete", never "the hint previews the
// delete". The scan reads every string literal, and every + chain of
// literals, of the non-test Go files under internal/ with the walk of
// TestNoCommaSoInMessages, and reports a literal that has "the hint" before
// previews, lists, reads or deletes without "command in " just before it.
//
// Limits: it reads literals only, so comments are free to say "the hint
// previews"; another verb after "the hint" (for example "the hint gives")
// is not found; and a phrase split across a runtime value, a call or a
// line of a raw string that is joined at run time is not found.
var bareHintPhraseRE = regexp.MustCompile(`(?i)(command in )?\bthe hint (previews|lists|reads|deletes)\b`)

// bareHintPhraseAllowlist maps a file to the reason it may write the bare
// phrase. Adding an entry is a decision for the maintainers: the test fails
// once the file holds no match.
var bareHintPhraseAllowlist = map[string]string{}

// bareHintPhraseHits lists "path:line: text" for every literal or + chain
// of literals in chains with a bare "the hint <verb>", with the line of the
// literal that holds the match.
func bareHintPhraseHits(fset *token.FileSet, path string, chains []foldedChain) []string {
	var hits []string
	for _, c := range chains {
		for _, m := range bareHintPhraseRE.FindAllStringSubmatchIndex(c.text, -1) {
			if m[2] >= 0 {
				continue
			}
			at := c.literalAt(m[0])
			hits = append(hits, path+":"+strconv.Itoa(fset.Position(at.Pos()).Line)+": "+commaSoContext(c.text, m[0], m[1]))
		}
	}
	return hits
}

// checkBareHintPhrase returns one message per hit of a file outside the
// allowlist, and one per allowlist entry with no hit.
func checkBareHintPhrase(hits map[string][]string, allow map[string]string) []string {
	var out []string
	for _, file := range slices.Sorted(maps.Keys(hits)) {
		if _, ok := allow[file]; ok {
			continue
		}
		for _, h := range hits[file] {
			out = append(out, h+": write \"the command in the hint\" where the message means the command the hint carries")
		}
	}
	for _, file := range slices.Sorted(maps.Keys(allow)) {
		if len(hits[file]) == 0 {
			out = append(out, "allowlist entry "+file+" matched nothing: remove it")
		}
	}
	return out
}

// TestMessagesSayTheCommandInTheHint asserts no non-test Go file under
// internal/ writes "the hint previews", "the hint lists", "the hint reads"
// or "the hint deletes" in a string without "command in " before it, except
// the allowlist's entries.
func TestMessagesSayTheCommandInTheHint(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	hits := map[string][]string{}
	scanned := 0
	for i, f := range tree.files {
		if !strings.HasPrefix(tree.paths[i], "internal/") {
			continue
		}
		scanned++
		if h := bareHintPhraseHits(tree.fset, tree.paths[i], foldedChains(f)); len(h) > 0 {
			hits[tree.paths[i]] = h
		}
	}
	require.Greater(t, scanned, 100, "the scan reads the production tree")
	assert.Empty(t, checkBareHintPhrase(hits, bareHintPhraseAllowlist))
}

// TestBareHintPhraseScan asserts what the scan finds and what it passes, the
// line it reports, and what the allowlist does.
func TestBareHintPhraseScan(t *testing.T) {
	t.Parallel()
	src := `package p
const a = "x; the hint previews the move"
const b = "x; the command in the hint previews the move"
// a comment says the hint previews it
const c = "x; The hint lists the clusters"
var d = "x; the hint " + "reads it"
var e = "x; the command in the hint " +
	"deletes it; the hint deletes it"
const f = "the hint gives the dry-run"
var g = "x; the hint " + v + " previews it"
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "internal/p/p.go", src, parser.ParseComments)
	require.NoError(t, err)
	hits := bareHintPhraseHits(fset, "internal/p/p.go", foldedChains(f))
	require.Len(t, hits, 4, "%v", hits)
	assert.Contains(t, hits[0], "p.go:2:")
	assert.Contains(t, hits[1], "p.go:5:")
	assert.Contains(t, hits[2], "p.go:6:")
	assert.Contains(t, hits[3], "p.go:8:", "the line of the literal that holds the match")

	byFile := map[string][]string{"internal/p/p.go": hits}
	assert.Len(t, checkBareHintPhrase(byFile, nil), 4)
	assert.Empty(t, checkBareHintPhrase(byFile, map[string]string{"internal/p/p.go": "a reason"}))
	assert.Equal(t, []string{"allowlist entry internal/q/q.go matched nothing: remove it"},
		checkBareHintPhrase(byFile, map[string]string{"internal/p/p.go": "a reason", "internal/q/q.go": "a reason"}))
}
