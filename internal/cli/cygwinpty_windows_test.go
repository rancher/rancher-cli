//go:build windows

package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// namedPipe creates a named pipe with the given name below \\.\pipe\ and
// returns its client end as a file.
func namedPipe(t *testing.T, name string) *os.File {
	t.Helper()
	path := `\\.\pipe\` + name
	pathUTF16, err := windows.UTF16PtrFromString(path)
	require.NoError(t, err)
	server, err := windows.CreateNamedPipe(pathUTF16, windows.PIPE_ACCESS_DUPLEX, windows.PIPE_TYPE_BYTE|windows.PIPE_WAIT, 1, 4096, 4096, 0, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = windows.CloseHandle(server) })
	client, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// TestIsCygwinPtyPipe asserts that a pipe named like the pipe of a Cygwin or
// MSYS terminal is one, with or without the -nat that ends the name of a pipe
// given to a program that is not a Cygwin or MSYS program, and that another
// named pipe, an anonymous pipe and a regular file are not.
func TestIsCygwinPtyPipe(t *testing.T) {
	t.Run("an msys pipe", func(t *testing.T) {
		assert.True(t, isCygwinPtyPipe(namedPipe(t, "msys-1888ae32e00d56aa-pty0-to-master")))
	})
	t.Run("a cygwin pipe", func(t *testing.T) {
		assert.True(t, isCygwinPtyPipe(namedPipe(t, "cygwin-1888ae32e00d56aa-pty1-from-master")))
	})
	t.Run("an msys pipe with nat", func(t *testing.T) {
		assert.True(t, isCygwinPtyPipe(namedPipe(t, "msys-1888ae32e00d56aa-pty0-to-master-nat")))
	})
	t.Run("a cygwin pipe with nat", func(t *testing.T) {
		assert.True(t, isCygwinPtyPipe(namedPipe(t, "cygwin-1888ae32e00d56aa-pty1-from-master-nat")))
	})
	t.Run("a pipe with another suffix", func(t *testing.T) {
		assert.False(t, isCygwinPtyPipe(namedPipe(t, "msys-1888ae32e00d56aa-pty0-to-master-x")))
	})
	t.Run("another named pipe", func(t *testing.T) {
		assert.False(t, isCygwinPtyPipe(namedPipe(t, "rancher-cli-test-plain-pipe")))
	})
	t.Run("an anonymous pipe", func(t *testing.T) {
		r, w, err := os.Pipe()
		require.NoError(t, err)
		t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
		assert.False(t, isCygwinPtyPipe(r))
		assert.False(t, isCygwinPtyPipe(w))
	})
	t.Run("a regular file", func(t *testing.T) {
		f, err := os.Create(filepath.Join(t.TempDir(), "file"))
		require.NoError(t, err)
		t.Cleanup(func() { _ = f.Close() })
		assert.False(t, isCygwinPtyPipe(f))
	})
}
