package testfs

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// ReadReason is the reason the operating system gives for reading path, which
// differs between operating systems: the text after the path in the error of
// os.ReadFile. A test that asserts the reason a text gives for a file that
// cannot be read builds its expectation with it, never with a literal.
func ReadReason(tb testing.TB, path string) string {
	tb.Helper()
	_, err := os.ReadFile(path)
	pe, ok := errors.AsType[*fs.PathError](err)
	require.True(tb, ok, "reading %q gave %v", path, err)
	return pe.Err.Error()
}
