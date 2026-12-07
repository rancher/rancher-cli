package conformance

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// entryPlaceholder is the placeholder the CLI no longer writes for a
// profile name. It is built from two parts so this file does not have it.
const entryPlaceholder = "<en" + "try>"

// entryPlaceholderAllowlist lists the files that keep the placeholder, each
// with the exact number of uses and the reason. It is empty: no file has
// the placeholder as history.
var entryPlaceholderAllowlist = []serverEntryAllowRow{}

// TestNoEntryPlaceholderAnywhere asserts that no text file of the repository
// has the old placeholder for a profile name. A profile after --profile and the
// argument of a command is <name>, and <new-name> when the message tells the
// reader to create the profile; the prefix of a context or exec block name is
// <profile>. The test reads every file git lists, docs/ aside, that is valid
// UTF-8 and has no NUL byte: Go strings and comments, documents with their code
// spans, goldens and scripts. It fails when the walk did not read the schema
// golden or REFERENCE.md.
func TestNoEntryPlaceholderAnywhere(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	found := map[string]int{}
	for _, path := range files {
		src, err := os.ReadFile(path)
		require.NoError(t, err)
		if !utf8.Valid(src) || strings.IndexByte(string(src), 0) >= 0 {
			continue
		}
		found[path] = strings.Count(string(src), entryPlaceholder)
	}
	require.Contains(t, found, "internal/cli/testdata/schema.golden.json", "the walk did not read the schema golden")
	require.Contains(t, found, "REFERENCE.md", "the walk did not read REFERENCE.md")
	for _, failure := range serverEntryFailures(found, nil, entryPlaceholderAllowlist, "has "+entryPlaceholder+"; say <name>, <new-name> or <profile>") {
		assert.Fail(t, failure)
	}
}
