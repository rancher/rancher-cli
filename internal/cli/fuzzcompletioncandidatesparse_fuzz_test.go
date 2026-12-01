package cli

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/require"
)

// fuzzCandidatesBody answers every request of the fake server: two names in the shape of a Steve
// list (data) and of a Kubernetes list (items). The second name holds characters that
// sanitizeCandidates drops.
const fuzzCandidatesBody = `{"count":2,"revision":"1",` +
	`"data":[{"id":"alpha","metadata":{"name":"alpha"},"spec":{"displayName":"alpha"}},` +
	`{"id":"-bad name;x","metadata":{"name":"-bad name;x"},"spec":{"displayName":"-bad name;x"}}],` +
	`"items":[{"metadata":{"name":"alpha"}},{"metadata":{"name":"-bad name;x"}}]}`

// FuzzCompletionCandidatesParse fuzzes the arguments typed before a completion request. A
// candidate that completion offers, put after the arguments, must give a command line the command
// accepts: the command line runs
// through the CLI's own checks and ends with no error, or with an error other than a flag or
// value error. Live sources answer from a fake server on the machine. Never call t.Parallel()
// here: it panics inside f.Fuzz. The seeds are the first two rows of each candidates file: every
// seed replays in each run of the package's tests, and a fuzz run reaches the other rows.
func FuzzCompletionCandidatesParse(f *testing.F) {
	for _, line := range fuzzGoldenLines(f, false, 2, "candidates") {
		words, current := splitCompletionLine(line)
		blob, has := fuzzJoin(words)
		f.Add(blob, has, current)
	}
	// A flag with no name: the command refuses "--=" with any value. Completion offers nothing.
	blob, has := fuzzJoin([]string{"get", "oidcclient"})
	f.Add(blob, has, "--=")
	// A bool flag given a value that is not a bool, before the word to complete: the command
	// refuses the line. Completion offers nothing.
	blob, has = fuzzJoin([]string{"-h=2"})
	f.Add(blob, has, "a")
	// A value flag given a blank value, before the word to complete: the command refuses the
	// line. Completion offers nothing.
	blob, has = fuzzJoin([]string{" -c", ""})
	f.Add(blob, has, "c")
	blob, has = fuzzJoin([]string{"--profile", ""})
	f.Add(blob, has, "c")
	// A value flag with no value, before the word to complete: the command reads that word as the
	// flag's value, and it names no flag. Completion offers no flag name.
	blob, has = fuzzJoin([]string{"patch", "project", "-o"})
	f.Add(blob, has, "-")
	// A value flag followed by a flag the command knows, before the word to complete: the command
	// refuses the line. Completion offers nothing.
	blob, has = fuzzJoin([]string{"-o", "-o", "get"})
	f.Add(blob, has, "a")
	srv, _ := fuzzCompletionServer(f)

	completionRoot, err := BuildRoot("v-fuzz")
	require.NoError(f, err)
	checked := newWrappedTree()
	require.NoError(f, checked.err)
	real, err := BuildRoot("v-fuzz")
	require.NoError(f, err)
	checked.root.Before = real.Before

	f.Fuzz(func(t *testing.T, argsBlob string, hasArgs bool, currentWord string) {
		if len(argsBlob)+len(currentWord) > 64<<10 {
			t.Skip("input over 64 KiB")
		}
		words := fuzzSplit(argsBlob, hasArgs)
		if fuzzHasConfigWord(words) {
			t.Skip("--config")
		}
		httpx.ClearRecords()

		var reply bytes.Buffer
		completionRoot.Writer, completionRoot.ErrWriter, completionRoot.Reader = &reply, io.Discard, strings.NewReader("")
		args := candidateLine(words, currentWord)
		CaptureArgv(args)
		_ = completionRoot.Run(t.Context(), append([]string{"rancher"}, args...))

		for line := range strings.SplitSeq(reply.String(), "\n") {
			if line == "" {
				continue
			}
			token := candidateToken(line)
			if strings.HasSuffix(token, "/") || strings.HasSuffix(token, "=") {
				continue
			}
			line := append(slices.Clone(words), token)
			*checked.obs = observed{}
			checked.root.Writer, checked.root.ErrWriter, checked.root.Reader = io.Discard, io.Discard, strings.NewReader("")
			CaptureArgv(line)
			_, oc := runArgv(t.Context(), checked.root, append([]string{"rancher"}, line...), false)
			if oc.err == nil {
				continue
			}
			if oc.kind == outcomeUsageError && oc.class == missingFlagValue {
				p := parseLine(checked.root, line)
				if p.levels[p.end.level].usageErr.word == token {
					continue
				}
			}
			ce, ok := clierrOf(oc.err)
			if !ok || ce.Code == clierr.CodeValidation {
				t.Fatalf("rancher %q (completing %q) offers %q, which the command rejects: %v", words, currentWord, token, oc.err)
			}
		}
		for _, h := range httpx.AnsweredHosts() {
			require.Equal(t, srv.URL, h.Origin, "a request went to a host other than the fake server")
		}
	})
}
