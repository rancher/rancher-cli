package testfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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

// NotEmptyReason is the reason the operating system gives for not removing a
// directory that holds an entry, which differs between operating systems: the
// text after the path in the error of os.Remove. The test fails when the
// removal is refused for another reason, such as an entry another process has
// open on Windows.
func NotEmptyReason(tb testing.TB) string {
	tb.Helper()
	dir := tb.TempDir()
	require.NoError(tb, os.Mkdir(filepath.Join(dir, "entry"), 0o700))
	err := os.Remove(dir)
	require.ErrorIs(tb, err, directoryNotEmpty())
	pe, ok := errors.AsType[*fs.PathError](err)
	require.True(tb, ok, "removing a directory with an entry gave %v", err)
	return pe.Err.Error()
}
