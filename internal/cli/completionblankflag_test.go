package cli

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCompletionOffersNothingAfterABlankConfigOrProfile asserts that a line with
// a blank --config or --profile before the word to complete gets no candidate
// and no request, on the root, on every group and on every command, in each
// spelling of the flag the command accepts, with the value as its own word or
// joined with "=", empty or of only spaces, typed after the command path and
// before it. The command refuses a blank value before it reads anything. The
// commands and spellings come from the tree: a new command is covered with no
// edit here.
func TestCompletionOffersNothingAfterABlankConfigOrProfile(t *testing.T) {
	complete := completionWithServer(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)

	checked := 0
	for _, path := range goldenCommands(t) {
		cmd := root
		for _, name := range path {
			cmd = cmd.Command(name)
		}
		takesValue := levelFlags(cmd)
		for _, flag := range []string{"config", "profile"} {
			require.True(t, takesValue[flag], "rancher %q accepts --%s with a value", path, flag)
			for _, f := range root.Flags {
				if f.Name != flag {
					continue
				}
				for _, name := range f.Names() {
					for _, blank := range []string{"", "  "} {
						for _, typed := range [][]string{{dashed(name), blank}, {dashed(name) + "=" + blank}, {" " + dashed(name), blank}} {
							for _, words := range [][]string{append(slices.Clone(path), typed...), append(slices.Clone(typed), path...)} {
								for _, current := range []string{"", "c", "--"} {
									reply, requests := complete(words, current)
									assert.Empty(t, reply, "rancher %q completing %q offers candidates", words, current)
									assert.Zero(t, requests, "rancher %q completing %q sent a request", words, current)
									checked++
								}
							}
						}
					}
				}
			}
		}
	}
	require.Greater(t, checked, 1000)
}

// TestFuzzHasConfigWord asserts which command lines the fuzz target leaves out
// because --config would name a directory: a --config, in any spelling the
// parser reads, with a value that is not blank, or with none. A blank value is
// refused before the command reads anything, and a word that is not a spelling
// of --config is not one.
func TestFuzzHasConfigWord(t *testing.T) {
	for _, tc := range []struct {
		words []string
		want  bool
	}{
		{[]string{"--config"}, true},
		{[]string{"--config", "x"}, true},
		{[]string{"--config=x"}, true},
		{[]string{"-c", "x"}, true},
		{[]string{"--c", "x"}, true},
		{[]string{" -c", "x"}, true},
		{[]string{"-config=x"}, true},
		{[]string{"--config", "--config=x"}, true},
		{[]string{"--config", ""}, false},
		{[]string{"--config", "  "}, false},
		{[]string{"--config="}, false},
		{[]string{" -c", ""}, false},
		{[]string{"--profile", ""}, false},
		{[]string{"-=x"}, false},
		{[]string{"get", "pod"}, false},
		{nil, false},
	} {
		assert.Equal(t, tc.want, fuzzHasConfigWord(tc.words), "%q", tc.words)
	}
}
