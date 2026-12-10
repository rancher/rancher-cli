package conformance

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The entries of uidConflictWords in internal/clierr/admission.go are the 409
// texts Kubernetes sends when a uid precondition fails.
// scripts/admission-text-check reads their fixed words from the conflict words
// file below. The tests in this file fail when that file and the list do not
// have the same words, and when a sample of a row is not read as a uid
// conflict.

const (
	uidConflictWordsFile = "test/conformance/testdata/uid-conflict-words.json"
	uidConflictListName  = "uidConflictWords"
)

func readUIDConflictWords(t *testing.T) admissionWords {
	t.Helper()
	return readWordsFile(t, uidConflictWordsFile)
}

// uidConflictListWords returns the words of every entry of the uidConflictWords
// literal of internal/clierr/admission.go, in order. It fails when the literal
// is missing or an entry is not a composite literal of string literals.
func uidConflictListWords(t *testing.T) [][]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.FromSlash(admissionListFile), nil, parser.SkipObjectResolution)
	require.NoError(t, err)
	var entries [][]string
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if name.Name != uidConflictListName || i >= len(spec.Values) {
				continue
			}
			list, ok := spec.Values[i].(*ast.CompositeLit)
			require.True(t, ok, "%s is not a composite literal", uidConflictListName)
			found = true
			for _, element := range list.Elts {
				entry, ok := element.(*ast.CompositeLit)
				require.True(t, ok, "an element of %s is not a composite literal", uidConflictListName)
				var words []string
				for _, elt := range entry.Elts {
					lit, ok := elt.(*ast.BasicLit)
					require.True(t, ok && lit.Kind == token.STRING, "a word of an element of %s is not a string literal", uidConflictListName)
					word, err := strconv.Unquote(lit.Value)
					require.NoError(t, err)
					words = append(words, word)
				}
				entries = append(entries, words)
			}
		}
		return true
	})
	require.True(t, found, "%s has no %s literal", admissionListFile, uidConflictListName)
	require.NotEmpty(t, entries, "the %s literal of %s has no element", uidConflictListName, admissionListFile)
	return entries
}

// uidConflictFrom returns the 409 that apierrors.NewConflict builds for a pod
// "p", with text after the colon: Operation cannot be fulfilled on pods "p":
// <text>.
func uidConflictFrom(text string) error {
	return apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, "p", errors.New(text))
}

// TestUIDConflictWordsMatchTheList asserts the conflict words file has one row
// for each entry of uidConflictWords and no other, with the same words in the
// same order, that each row has one variant, a module of the file and a
// relative directory with no ".." element, and that no id of a row is also
// an id of the admissionTexts list. An entry that changes, is added or is
// removed fails here and not in the weekly check.
func TestUIDConflictWordsMatchTheList(t *testing.T) {
	t.Parallel()
	words := readUIDConflictWords(t)
	entries := uidConflictListWords(t)
	listIDs := admissionListIDs(t)

	ids := map[string]bool{}
	used := make([]bool, len(words.Texts))
	for _, text := range words.Texts {
		assert.False(t, ids[text.ID], "the id %s has two rows in the conflict words file", text.ID)
		ids[text.ID] = true
		assert.NotContains(t, listIDs, text.ID, "the id %s is also an id of the admissionTexts list", text.ID)
		assert.Equal(t, "k8s.io/apiserver", text.Module, "the module of the row %s", text.ID)
		assert.Contains(t, words.Modules, text.Module, "the module of the row %s is not in the modules of the file", text.ID)
		assert.True(t, validAdmissionDir(text.Dir), "the directory %q of the row %s must be a relative path with no \"..\" element", text.Dir, text.ID)
		assert.Empty(t, text.Reason, "the row %s has a reason in place of words", text.ID)
		require.Len(t, text.Variants, 1, "the row %s must have one variant, the words of one entry", text.ID)
		assert.Empty(t, text.Variants[0].Dir, "the variant of the row %s uses the directory of the row", text.ID)
	}
	for _, entry := range entries {
		found := false
		for i, text := range words.Texts {
			if !used[i] && slices.Equal(text.Variants[0].Words, entry) {
				used[i] = true
				found = true
				break
			}
		}
		assert.True(t, found, "the entry %q of %s has no row of its own in the conflict words file", entry, uidConflictListName)
	}
	for i, text := range words.Texts {
		assert.True(t, used[i], "the words %q of the row %s are not an entry of %s", text.Variants[0].Words, text.ID, uidConflictListName)
	}
}

// uidConflictVariants calls fn with the variant of every row of the conflict
// words file.
func uidConflictVariants(t *testing.T, fn func(t *testing.T, text admissionWordsText, v admissionWordsSample)) {
	t.Helper()
	for _, text := range readUIDConflictWords(t).Texts {
		for i, v := range text.Variants {
			t.Run(text.ID+"/"+strconv.Itoa(i), func(t *testing.T) {
				fn(t, text, v)
			})
		}
	}
}

// TestUIDConflictSamplesAreUIDConflicts asserts the words of each row occur in
// order in its sample, that clierr.UIDConflict is true for a 409 built from
// the sample, that changing the first byte of any listed word makes
// clierr.UIDConflict false, and that changing the first byte of any other part
// of the sample leaves it true: the words of the file are the words the CLI
// reads, no more and no fewer.
func TestUIDConflictSamplesAreUIDConflicts(t *testing.T) {
	t.Parallel()
	uidConflictVariants(t, func(t *testing.T, text admissionWordsText, v admissionWordsSample) {
		t.Helper()
		positions, ok := wordPositions(v.Sample, v.Words)
		require.True(t, ok, "the words %q of %s do not occur in order in the sample %q", v.Words, text.ID, v.Sample)
		require.True(t, clierr.UIDConflict(uidConflictFrom(v.Sample)), "%s: the sample is not read as a uid conflict", text.ID)

		covered := make([]bool, len(v.Sample))
		for i, word := range v.Words {
			require.NotEqual(t, byte('Z'), v.Sample[positions[i]], "the word %q of %s begins with Z, the byte the test puts in its place", word, text.ID)
			altered := []byte(v.Sample)
			altered[positions[i]] = 'Z'
			assert.False(t, clierr.UIDConflict(uidConflictFrom(string(altered))), "the word %q of %s is not needed: %q is still a uid conflict", word, text.ID, string(altered))
			for j := positions[i]; j < positions[i]+len(word); j++ {
				covered[j] = true
			}
		}
		for start := range len(v.Sample) {
			if covered[start] || v.Sample[start] == ' ' || (start > 0 && !covered[start-1] && v.Sample[start-1] != ' ') {
				continue
			}
			altered := []byte(v.Sample)
			altered[start] = 'Z'
			if v.Sample[start] == 'Z' {
				altered[start] = 'Y'
			}
			assert.True(t, clierr.UIDConflict(uidConflictFrom(string(altered))), "%s: the CLI reads a word of the sample outside the listed words: changing the byte at %d gives %q", text.ID, start, string(altered))
		}
	})
}
