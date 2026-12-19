package config

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestUnfinishedChangeApplyAddsTheNoteOnALineOfItsOwn asserts Apply keeps the
// lines of a message and adds the note as a line of its own, then, when the
// record refuses, the line that carries the error's hint; a message with no
// lines takes both after "; ".
func TestUnfinishedChangeApplyAddsTheNoteOnALineOfItsOwn(t *testing.T) {
	t.Parallel()
	const note = "a store change is unfinished"
	login := clierr.RancherOwnProfile + " auth login 'p'"
	for _, tc := range []struct {
		name    string
		refuses bool
		message string
		want    string
	}{
		{"lines", false, clierr.HeadAndSteps("head", "a", "b"), clierr.HeadAndSteps("head", "a", "b", note)},
		{"lines, the record refuses", true, clierr.HeadAndSteps("head", "a", "b"), clierr.HeadAndSteps("head", "a", "b", note, "after that: "+login)},
		{"one line", false, "head", "head; " + note},
		{"one line, the record refuses", true, "head", "head; " + note + "; after that: " + login},
		{"the hint is in the message", true, clierr.HeadAndSteps("head", "run: "+login), clierr.HeadAndSteps("head", "run: "+login, note)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := UnfinishedChange{Note: note, Refuses: tc.refuses}.Apply(clierr.New(clierr.CodeAuth, tc.message).WithHint(login))
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			assert.Equal(t, tc.want, ce.Message)
			if tc.refuses {
				assert.Equal(t, clierr.NewCommand(StatusWords).Field(), ce.Hint, "the status report is the hint")
			} else {
				assert.Equal(t, login, ce.Hint)
			}
		})
	}
}

// TestUnfinishedChangeApplyReadsAWrappedErrorAsOneLine asserts a wrapped error
// and a plain error get the note after "; ", from the text Error gives, and an
// error that holds the note is returned as it is.
func TestUnfinishedChangeApplyReadsAWrappedErrorAsOneLine(t *testing.T) {
	t.Parallel()
	const note = "a store change is unfinished"
	u := UnfinishedChange{Note: note}
	inner := clierr.New(clierr.CodeAuth, clierr.HeadAndSteps("head", "a"))
	wrapped, ok := errors.AsType[*clierr.Error](u.Apply(fmt.Errorf("context: %w", inner)))
	require.True(t, ok)
	assert.Equal(t, "context: head; a; "+note, wrapped.Message)
	assert.Equal(t, clierr.CodeAuth, wrapped.Code, "the classification of the wrapped error stays")

	plain, ok := errors.AsType[*clierr.Error](u.Apply(errors.New("boom")))
	require.True(t, ok)
	assert.Equal(t, "boom; "+note, plain.Message)

	done := u.Apply(clierr.New(clierr.CodeAuth, clierr.HeadAndSteps("head", note)))
	assert.Equal(t, clierr.HeadAndSteps("head", note), mustMessage(t, done), "the note is not given twice")
	assert.NoError(t, u.Apply(nil))
}

func mustMessage(t *testing.T, err error) string {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	return ce.Message
}
