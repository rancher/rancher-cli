package clierr

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestUnreadableFileText asserts the text names the argument and the reason
// the operating system gives for a file, names no path, gives no reason for
// stdin or for an error that is not a path error, and finds the path error
// inside a wrapped error.
func TestUnreadableFileText(t *testing.T) {
	t.Parallel()
	const argument = "the 2nd --from-file"
	const pasted = "s3cretcanary9"
	reason := errors.New("the reason of the operating system")
	pathError := &fs.PathError{Op: "open", Path: pasted, Err: reason}
	for _, tc := range []struct {
		name      string
		err       error
		fromStdin bool
		want      string
	}{
		{"a path error", pathError, false, argument + " cannot be read: the reason of the operating system"},
		{"a wrapped path error", fmt.Errorf("read: %w", pathError), false, argument + " cannot be read: the reason of the operating system"},
		{"an error that is not a path error", errors.New("the text of " + pasted), false, argument + " cannot be read"},
		{"stdin", pathError, true, "cannot read stdin for " + argument},
		{"stdin with another error", errors.New("the text of " + pasted), true, "cannot read stdin for " + argument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := UnreadableFileText(argument, tc.fromStdin, tc.err)
			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, pasted)
		})
	}
}

// TestOrdinal asserts the English suffix of an argument number, including the
// numbers 11 to 13 and 111 to 113, which take "th".
func TestOrdinal(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{
		1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 10: "10th",
		11: "11th", 12: "12th", 13: "13th", 21: "21st", 22: "22nd",
		23: "23rd", 101: "101st", 111: "111th", 112: "112th", 113: "113th",
	} {
		assert.Equal(t, want, Ordinal(n), "n=%d", n)
	}
}

// TestFlagArgument asserts the text that names the nth argument of a repeated
// flag: the ordinal, then the flag with its dashes.
func TestFlagArgument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		flag string
		n    int
		want string
	}{
		{"from-file", 1, "the 1st --from-file"},
		{"set", 2, "the 2nd --set"},
		{"values", 3, "the 3rd --values"},
		{"from-file", 11, "the 11th --from-file"},
		{"from-file", 22, "the 22nd --from-file"},
	} {
		assert.Equal(t, tc.want, FlagArgument(tc.flag, tc.n))
	}
}
