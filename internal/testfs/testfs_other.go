//go:build !windows

package testfs

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

// requireOwnerOnlyACL stands in for the Windows access list check so the
// package builds on every OS. Reaching it means a test asked for the Windows
// check on another OS.
func requireOwnerOnlyACL(tb testing.TB, path string) {
	tb.Helper()
	tb.Fatalf("%s: an access list is read on Windows only", path)
}

// denyWriteBits takes the write bits from dir and returns the function that
// puts the previous mode back.
func denyWriteBits(tb testing.TB, dir string) (allow func()) {
	tb.Helper()
	info, err := os.Stat(dir)
	require.NoError(tb, err)
	previous := info.Mode().Perm()
	require.NoError(tb, os.Chmod(dir, previous&^0o222))
	return func() { _ = os.Chmod(dir, previous) }
}

// OwnConsole does nothing here: a console with a code page exists on Windows
// only.
func OwnConsole(*exec.Cmd) {}

// GrantEveryoneRead does nothing here: on Linux and macOS the 0700 mode of
// the directory is what keeps other users out, and a test that needs another
// user's access to a directory runs on Windows only.
func GrantEveryoneRead(testing.TB, string) {}
