package runtime

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/output/style"
)

// TestAMessageWithLinesPrintsItsFirstLineThenOneRemedyToALine asserts the text
// format writes the first line after the code, each later line indented like
// the hint, then the hint, and expands the commands of each line.
func TestAMessageWithLinesPrintsItsFirstLineThenOneRemedyToALine(t *testing.T) {
	t.Parallel()
	text := clierr.HeadAndSteps("head", "run kubectl", "or log in with: "+clierr.RancherOwnProfile+" auth login 'p' --token-stdin", "note")
	ce := clierr.New(clierr.CodeAuth, text).WithHint(clierr.RancherOwnProfile + " auth login 'p' --token-stdin")
	var b bytes.Buffer
	require.NoError(t, RenderErrorFor(&b, "", ce, style.Style{}, IO{RemedyDir: "/d"}))
	assert.Equal(t, "error (AUTH): head\n"+
		"  run kubectl\n"+
		"  or log in with: rancher --config '/d' auth login 'p' --token-stdin\n"+
		"  note\n"+
		"  hint: rancher --config '/d' auth login 'p' --token-stdin\n", b.String())
}

// TestAHostileValueInAMessageWithLinesAddsNoLine asserts a server value with a
// newline or a forged line in the first line or a step stays in its line.
func TestAHostileValueInAMessageWithLinesAddsNoLine(t *testing.T) {
	t.Parallel()
	const hostile = "x\nforged line\u2028forged line; forged line"
	ce := clierr.New(clierr.CodeAuth, clierr.HeadAndSteps("head "+hostile, "step "+hostile))
	var b bytes.Buffer
	require.NoError(t, RenderErrorFor(&b, "", ce, style.Style{}, IO{}))
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	require.Len(t, lines, 2, b.String())
	assert.True(t, strings.HasPrefix(lines[0], "error (AUTH): "), lines[0])
	assert.True(t, strings.HasPrefix(lines[1], "  "), lines[1])
}

// TestTheFallbackLineWritesTheBreakAsAClauseBoundary asserts the one line the
// renderer writes when a render fails has the lines of a message joined by
// "; ".
func TestTheFallbackLineWritesTheBreakAsAClauseBoundary(t *testing.T) {
	t.Parallel()
	ce := clierr.New(clierr.CodeAuth, clierr.HeadAndSteps("head", "a "+clierr.Rancher+" x", "b"))
	streams := IO{RemedyDir: "/d"}
	assert.Equal(t, "head; a rancher --config '/d' x; b", errorLineText(ce, ce.Message, streams.ExpandText))
}

// TestAMessageWithLinesIsOneLineInTheEnvelopeWhateverIsLeftOut asserts
// ExpandError writes the lines of a message as clauses joined by "; " after the
// cut that a directory or a profile that cannot be printed makes.
func TestAMessageWithLinesIsOneLineInTheEnvelopeWhateverIsLeftOut(t *testing.T) {
	t.Parallel()
	needs := clierr.Rancher + " kubeconfig --cluster 'c'"
	own := clierr.RancherOwnProfile + " auth login 'p' --token-stdin"
	message := clierr.HeadAndSteps("head", "log in: "+own, "write with: "+needs, "tail")
	for _, tc := range []struct {
		name    string
		streams IO
		want    string
	}{
		{"commands that can be printed", IO{RemedyDir: "/d"},
			"head; log in: rancher --config '/d' auth login 'p' --token-stdin; write with: rancher --config '/d' kubeconfig --cluster 'c'; tail"},
		{"a directory that cannot be printed", IO{RemedyDir: "/d\nx"}, "head; " + UnprintableConfigDirNote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.streams.ExpandError(clierr.New(clierr.CodeAuth, message))
			assert.Equal(t, tc.want, got.Message)
		})
	}
}

// TestAMessageWithLinesIsOneLineWhenAProfileIsAFlag asserts the envelope has
// the lines of a message as clauses joined by "; " when the profile of the run
// is also a flag: the line with a command that needs --profile is left out,
// the lines after it stay, and the note is the last clause. The test is not
// parallel: it sets the check of flags for the process.
func TestAMessageWithLinesIsOneLineWhenAProfileIsAFlag(t *testing.T) {
	withFlagCheck(t)
	needs := clierr.Rancher + " kubeconfig --cluster 'c'"
	own := clierr.RancherOwnProfile + " auth login 'p' --token-stdin"
	ce := clierr.New(clierr.CodeAuth, clierr.HeadAndSteps("head", "log in: "+own, "write with: "+needs, "tail"))
	got := IO{RemedyDir: "/d", RemedyProfile: "--zzflag"}.ExpandError(ce)
	assert.Equal(t, "head; log in: rancher --config '/d' auth login 'p' --token-stdin; tail; "+UnprintableFlagProfileNote, got.Message)
}

// TestAMessageWithLinesAndNoCommandIsNotGivenTheNoteOfALeftOutCommand asserts a
// refusal with lines and no command says nothing about commands left out when
// the directory cannot be printed or the profile is a flag. The test is not
// parallel: it sets the check of flags for the process.
func TestAMessageWithLinesAndNoCommandIsNotGivenTheNoteOfALeftOutCommand(t *testing.T) {
	withFlagCheck(t)
	ce := clierr.New(clierr.CodeAuth, clierr.HeadAndSteps("head", "a file refused", "run the newer release"))
	for _, streams := range []IO{{RemedyDir: "/d\nx"}, {RemedyDir: "/d", RemedyProfile: "--zzflag"}} {
		got := streams.ExpandError(ce)
		assert.Equal(t, "head; a file refused; run the newer release", got.Message)
		text := streams.ExpandText(ce.Message)
		assert.Equal(t, ce.Message, text, "a text with no command is written as it is")
	}
}

// TestTheCutBeforeACommandKeepsWholeLines asserts the text kept when the
// commands are left out: the lines before the line that holds the first
// command, with the note as a line of its own, and the words before its clause
// when the command is in the first line.
func TestTheCutBeforeACommandKeepsWholeLines(t *testing.T) {
	t.Parallel()
	cmd := clierr.Rancher + " x"
	for _, tc := range []struct {
		name, in, want string
	}{
		{"a command on the third line", clierr.HeadAndSteps("head", "a", "b "+cmd, "c"), clierr.HeadAndSteps("head", "a", "NOTE")},
		{"a command on the second line", clierr.HeadAndSteps("head", "b "+cmd), clierr.HeadAndSteps("head", "NOTE")},
		{"a command in the first line", clierr.HeadAndSteps("head; b "+cmd, "c"), "head; NOTE"},
		{"a command that is the first clause", clierr.HeadAndSteps(cmd, "c"), "NOTE"},
		{"no command", clierr.HeadAndSteps("head", "a"), clierr.HeadAndSteps("head", "a")},
		{"no line break", "head; b " + cmd, "head; NOTE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, withoutCommandsNote(tc.in, "NOTE"))
		})
	}
}

// refuseFirstWrite is a writer that refuses its first write and keeps the
// bytes of every later one.
type refuseFirstWrite struct {
	refused bool
	out     bytes.Buffer
}

func (w *refuseFirstWrite) Write(p []byte) (int, error) {
	if !w.refused {
		w.refused = true
		return 0, errors.New("refused")
	}
	return w.out.Write(p)
}

// TestTheFallbackBranchWritesAMessageWithLinesAsOneLine asserts WriteErrorFor,
// when the render writes no byte, writes one line for a message with lines,
// with the lines joined by "; " and the commands expanded.
func TestTheFallbackBranchWritesAMessageWithLinesAsOneLine(t *testing.T) {
	t.Parallel()
	ce := clierr.New(clierr.CodeAuth, clierr.HeadAndSteps("head", "a "+clierr.Rancher+" x", "b")).WithHint("h")
	w := &refuseFirstWrite{}
	WriteErrorFor(w, "", ce, style.Style{}, IO{RemedyDir: "/d"})
	assert.True(t, w.refused)
	assert.Equal(t, "error (AUTH): head; a rancher --config '/d' x; b\n", w.out.String())
}
