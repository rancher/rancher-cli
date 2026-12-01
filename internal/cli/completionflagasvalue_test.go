package cli

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCompletionOffersNothingAfterAFlagGivenAFlagAsItsValue asserts that a line
// where a value flag is followed by a flag the command knows, other than the help
// and version flags, gets no candidate and no request, on the root, on every
// group and on every command, for each value flag and each flag spelling the
// command accepts, typed after the command path and before it. The command
// refuses the line before it runs. The commands and flags come from the tree: a
// new command or flag is covered with no edit here.
func TestCompletionOffersNothingAfterAFlagGivenAFlagAsItsValue(t *testing.T) {
	complete := completionWithServer(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)

	checked := 0
	for _, path := range goldenCommands(t) {
		cmd := root
		for _, name := range path {
			cmd = cmd.Command(name)
		}
		flags := levelFlags(cmd)
		// The help and version flags are not among the flags the check knows: a
		// value of "--help" is accepted.
		for _, c := range cmd.Lineage() {
			for _, f := range c.Flags {
				if f.Local {
					for _, n := range f.Names() {
						delete(flags, n)
					}
				}
			}
		}
		for name, takesValue := range flags {
			if !takesValue {
				continue
			}
			for other := range flags {
				pair := []string{dashed(name), dashed(other)}
				for _, words := range [][]string{append(slices.Clone(path), pair...), append(slices.Clone(pair), path...)} {
					for _, current := range []string{"", "a"} {
						reply, requests := complete(words, current)
						assert.Empty(t, reply, "rancher %q completing %q offers candidates", words, current)
						assert.Zero(t, requests, "rancher %q completing %q sent a request", words, current)
						checked++
					}
				}
			}
		}
	}
	require.Greater(t, checked, 1000)
}

// dashed returns the spelling of the flag called name: two dashes, or one for a
// name of one letter.
func dashed(name string) string {
	if len(name) == 1 {
		return "-" + name
	}
	return "--" + name
}
