package cli

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// completionWithServer sets up network completion against a fake TLS server on
// this host, and returns a function that completes current after words and
// returns the candidate lines written and the number of requests the server got.
func completionWithServer(t *testing.T) func(words []string, current string) (reply string, requests int64) {
	t.Helper()
	_, count := fuzzCompletionServer(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	return func(words []string, current string) (string, int64) {
		var reply bytes.Buffer
		root.Writer, root.ErrWriter, root.Reader = &reply, io.Discard, strings.NewReader("")
		args := candidateLine(words, current)
		CaptureArgv(args)
		before := count.Load()
		_ = root.Run(t.Context(), append([]string{"rancher"}, args...))
		return reply.String(), count.Load() - before
	}
}

// wordsBefore returns the lines of words a test completes after for the command
// cmd, named by path: the path alone, then the path with a flag of the command
// typed after it, with a positional argument, and with both, where the command
// has them.
func wordsBefore(cmd *Command, path []string) [][]string {
	lines := [][]string{path}
	var flag, arg string
	for _, f := range cmd.Flags {
		if !f.Local && !f.takesValue() {
			flag = "--" + f.Name
			break
		}
	}
	if d, ok := commandDescriptor(cmd); ok && len(d.Args) > 0 {
		arg = "x"
	}
	if flag != "" {
		lines = append(lines, append(slices.Clone(path), flag))
	}
	if arg != "" {
		lines = append(lines, append(slices.Clone(path), arg))
	}
	if flag != "" && arg != "" {
		lines = append(lines, append(slices.Clone(path), flag, arg))
	}
	return lines
}

// TestCompletionOffersNothingForAFlagWithNoName asserts that completing a word
// of the form "--=" or "--=a", a flag with an empty name, offers no candidate
// and sends no request, on the root, on every group and on every command, with
// network completion on. The command refuses such a word whatever follows the
// "=". A candidate would be one the command rejects. Each command is tried with
// no words before the word to complete and with a flag, a positional argument
// and both, where it has them. The list of commands comes from the tree: a new
// command is covered with no edit here.
func TestCompletionOffersNothingForAFlagWithNoName(t *testing.T) {
	complete := completionWithServer(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	paths := goldenCommands(t)
	require.Greater(t, len(paths), 1)

	withWords := 0
	for _, path := range paths {
		cmd := root
		for _, name := range path {
			cmd = cmd.Command(name)
		}
		lines := wordsBefore(cmd, path)
		withWords += len(lines) - 1
		for _, words := range lines {
			for _, current := range []string{"--=", "--=a"} {
				reply, requests := complete(words, current)
				assert.Empty(t, reply, "rancher %q completing %q offers candidates", words, current)
				assert.Zero(t, requests, "rancher %q completing %q sent a request", words, current)
			}
		}
	}
	require.Greater(t, withWords, len(paths))
}

// TestCompletionOffersNothingAfterABoolFlagWithANonBoolValue asserts that a
// line with a bool flag given "=2" before the word to complete gets no
// candidate and no request, on the root, on every group and on every command,
// for each bool flag, in each spelling, the command accepts (its own, the help
// and version flags and the ones it inherits), typed after the command path and
// typed before it. The command refuses the value. Whatever is completed next
// gives a line it rejects. The commands and flags come from the tree: a new
// command or flag is covered with no edit here.
func TestCompletionOffersNothingAfterABoolFlagWithANonBoolValue(t *testing.T) {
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
			if takesValue {
				continue
			}
			flag := dashed(name) + "=2"
			for _, words := range [][]string{append(slices.Clone(path), flag), append([]string{flag}, path...)} {
				for _, current := range []string{"", "a", "--"} {
					reply, requests := complete(words, current)
					assert.Empty(t, reply, "rancher %q completing %q offers candidates", words, current)
					assert.Zero(t, requests, "rancher %q completing %q sent a request", words, current)
					checked++
				}
			}
		}
	}
	require.Greater(t, checked, 100)
}

// TestEmptyFlagNameSite asserts which current words are the value of a flag
// with no name: the double-dash forms with nothing before the "=". A single
// dash before the "=" is a plain word for the command, and a word that names a
// flag, known or not, is not one of these.
func TestEmptyFlagNameSite(t *testing.T) {
	for word, want := range map[string]bool{
		"--=":        true,
		"--=a":       true,
		"--==":       true,
		"---=a":      true,
		"-=":         false,
		"-=a":        false,
		"--a=":       false,
		"--output=":  false,
		"-o=":        false,
		"--":         false,
		"--a":        false,
		"plain=word": false,
	} {
		site := ParseArgTail(nil, word, runtime.Descriptor{}, globalArgSpecs)
		assert.Equal(t, want, emptyFlagNameSite(site), word)
	}
}
