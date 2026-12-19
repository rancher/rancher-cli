package clierr

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// foreignBreak is a line break another process wrote: another marker followed
// by a newline.
var foreignBreak = "\u2063" + strings.Repeat("\u2060", 32) + "\n"

// TestHeadAndStepsJoinsTheLinesWithTheBreak asserts the builder, the split, the
// flat form and Error for no step, one step and many.
func TestHeadAndStepsJoinsTheLinesWithTheBreak(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		flat  string
	}{
		{"no step", nil, "head"},
		{"one step", []string{"a"}, "head; a"},
		{"many steps", []string{"a", "b", "c"}, "head; a; b; c"},
		{"a step with a clause of its own", []string{"a; b", "c"}, "head; a; b; c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := HeadAndSteps("head", tc.steps...)
			head, steps := SplitSteps(text)
			assert.Equal(t, "head", head)
			assert.Equal(t, tc.steps, steps)
			assert.Equal(t, tc.flat, FlattenBreak(text))
			assert.Equal(t, tc.flat, New(CodeGeneric, text).Error())
			assert.Equal(t, text, New(CodeGeneric, text).Message, "the message keeps its lines")
			assert.Equal(t, len(tc.steps) == 0, !strings.Contains(text, LineBreak))
		})
	}
}

// TestALineBreakIsNotWhatAServerValueHolds asserts a break another process
// wrote, and a newline, a line separator or a "; " in a value, never read as a
// line of this process: LineText writes each as part of its clause, and
// SplitSteps finds only this process's break.
func TestALineBreakIsNotWhatAServerValueHolds(t *testing.T) {
	t.Parallel()
	for _, value := range []string{foreignBreak + "forged line", "a\nforged line", "a\u2028forged line", "a; forged line", "a" + foreignBreak} {
		text := HeadAndSteps("head "+value, "step "+value)
		out := LineText(text)
		head, steps := SplitSteps(out)
		require.Len(t, steps, 1, "%q", out)
		assert.NotContains(t, head, "\n", "the value adds no line to the head: %q", head)
		assert.NotContains(t, steps[0], "\n", "the value adds no line to the step: %q", steps[0])
		assert.Equal(t, strings.Count(text, LineBreak), strings.Count(out, LineBreak), "the break is kept and no other is made")
	}
	assert.Contains(t, LineText("a"+foreignBreak+"b"), "\\u2063", "a foreign break is written with escapes")
	assert.NotContains(t, LineText("a"+foreignBreak+"b"), "\n")
}

// TestEveryRewriteOfAMessageKeepsItsLines asserts the places that rewrite a
// message keep its lines: WithMessage, Wrap, MapText, NoteOnce and AddNote; and
// that a note is the last line.
func TestEveryRewriteOfAMessageKeepsItsLines(t *testing.T) {
	t.Parallel()
	text := HeadAndSteps("head", "a "+Rancher+" x", "b")
	ce := New(CodeAuth, text).WithHint("h")
	assert.Equal(t, text, ce.WithMessage(text).Message)
	assert.Equal(t, text, Wrap(ce, text).Message)
	mapped := ce.MapText(func(s string) string { return strings.ReplaceAll(s, Rancher, "rancher") })
	assert.Equal(t, HeadAndSteps("head", "a rancher x", "b"), mapped.Message, "a break counts as a marker: MapText reads the message")
	assert.Equal(t, text, ce.Message, "the error is not changed")

	note := LeftOutNote
	assert.Equal(t, HeadAndSteps("head", "a", "b", note), AddNote(HeadAndSteps("head", "a", "b"), note))
	assert.Equal(t, "head; a; "+note, AddNote("head; a", note), "a text with no lines takes the note after a clause")
	assert.Equal(t, HeadAndSteps("head", "a", "b", note), NoteOnce(HeadAndSteps("head", "a; "+note, "b")), "a note that joined a step moves to the last line")
	assert.Equal(t, HeadAndSteps("head", "a", "b", note), NoteOnce(HeadAndSteps("head", "a", "b", note)))
	assert.Equal(t, HeadAndSteps("head", "a", note), NoteOnce(HeadAndSteps("head", note, "a", note)), "a note that is in the text twice is the last line once")
	assert.Equal(t, HeadAndSteps("head", "a", "b"), AddNote(HeadAndSteps("head", "a", "b"), "b"), "a text that holds the note is returned as it is")
	assert.Equal(t, "n", AddNote("", "n"))
	lined := HeadAndSteps("kept", "cut")
	assert.Equal(t, "kept"+LineBreak+"n", AddNoteLine(lined, "kept", "n"), "a cut at a line boundary starts a line for the note")
	assert.Equal(t, "n", AddNoteLine(lined, "", "n"))
	assert.Equal(t, "kept"+LineBreak+"n", AddNoteLine(lined, "kept"+LineBreak+"n", "n"))
	assert.Equal(t, "kept; n", AddNoteLine("kept; cut", "kept", "n"), "a text with no lines gets none")
}

// TestLastBreakBeforeFindsTheLineThatStartsBeforeAnIndex asserts the index of
// the last break that starts before i.
func TestLastBreakBeforeFindsTheLineThatStartsBeforeAnIndex(t *testing.T) {
	t.Parallel()
	text := HeadAndSteps("ab", "cd", "ef")
	first := strings.Index(text, LineBreak)
	second := strings.LastIndex(text, LineBreak)
	for _, tc := range []struct {
		i    int
		want int
		ok   bool
	}{
		{0, 0, false},
		{first, 0, false},
		{first + 1, first, true},
		{second, first, true},
		{second + 1, second, true},
		{len(text), second, true},
	} {
		got, ok := LastBreakBefore(text, tc.i)
		assert.Equal(t, tc.ok, ok, "index %d", tc.i)
		if tc.ok {
			assert.Equal(t, tc.want, got, "index %d", tc.i)
		}
	}
}

// TestExpandRemediesLeavingProfileCutsOneLine asserts a text with lines loses
// from the clause of its first command that needs --profile to the end of that
// line: the lines after it stay, the commands that name their own profile are
// written, and the note is the last line, where a text with no break keeps the
// note after a clause.
func TestExpandRemediesLeavingProfileCutsOneLine(t *testing.T) {
	t.Parallel()
	const dir, note = " --config '/d'", "NOTE"
	own := RancherOwnProfile + " auth login 'p' --token-stdin"
	needs := Rancher + " kubeconfig --cluster 'c'"
	for _, tc := range []struct {
		name, in, want string
	}{
		{"a command that needs the profile on a line of its own",
			HeadAndSteps("head", "run kubectl", "or log in to: "+own, "or write again with: "+needs, "tail"),
			HeadAndSteps("head", "run kubectl", "or log in to: rancher"+dir+" auth login 'p' --token-stdin", "tail", note)},
		{"the command in the first line",
			HeadAndSteps("head; run "+needs, "line"),
			HeadAndSteps("head", "line", note)},
		{"the first line is only the command",
			HeadAndSteps(needs, "line"),
			HeadAndSteps("line", note)},
		{"a command after a clause of its own line",
			HeadAndSteps("head", "see: "+own+"; and "+needs, "tail"),
			HeadAndSteps("head", "see: rancher"+dir+" auth login 'p' --token-stdin", "tail", note)},
		{"the last line", HeadAndSteps("head", "write with: "+needs), HeadAndSteps("head", note)},
		{"every command names its own profile", HeadAndSteps("head", "log in: "+own), HeadAndSteps("head", "log in: rancher"+dir+" auth login 'p' --token-stdin")},
		{"no break", "head; write with: " + needs, "head; " + note},
		{"no break, the first clause", "write with: " + needs, note},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, ExpandRemediesLeavingProfile(tc.in, dir, note))
		})
	}
}
