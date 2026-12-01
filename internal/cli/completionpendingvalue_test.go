package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCompletionOffersNoFlagAfterAValueFlagWithNoValue asserts that when the
// last word typed is a value flag with no value, a word to complete that starts
// with a dash is the flag's value and gets no candidate that starts with a
// dash. The one exception is the word itself, which a flag with no fixed list of
// values offers back. It covers the root, every group
// and every command, each value flag and spelling the command accepts, with the
// word to complete a partial flag name, "--", and a word in the equals form. The
// commands and flags come from the tree: a new command or flag is covered with
// no edit here.
func TestCompletionOffersNoFlagAfterAValueFlagWithNoValue(t *testing.T) {
	complete := completionWithServer(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)

	checked := 0
	for _, path := range goldenCommands(t) {
		cmd := root
		for _, name := range path {
			cmd = cmd.Command(name)
		}
		for name, takesValue := range levelFlags(cmd) {
			if !takesValue {
				continue
			}
			words := append(slices.Clone(path), dashed(name))
			for _, current := range []string{"-", "--", "--c", "-o", "--cluster=x", "--yes="} {
				reply, _ := complete(words, current)
				for line := range strings.SplitSeq(reply, "\n") {
					token := candidateToken(line)
					assert.False(t, strings.HasPrefix(token, "-") && token != current, "rancher %q completing %q offers %q", words, current, line)
				}
				checked++
			}
		}
	}
	require.Greater(t, checked, 500)
}
