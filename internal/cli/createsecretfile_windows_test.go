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

// TestCreateSecretFromFileOpenedWithoutSharing asserts that a file another
// handle has open with no read sharing is refused by its position, as a file
// that does not exist is, without repeating its path in any decoded part of the
// error (the path has backslashes, which the rendered JSON doubles), and that no
// request is sent. Not parallel: it sets the process environment.
func TestCreateSecretFromFileOpenedWithoutSharing(t *testing.T) {
	restoreRawArgv(t)
	path := filepath.Join(t.TempDir(), "locked.txt")
	require.NoError(t, os.WriteFile(path, []byte("locked-value-0001\n"), 0o600))
	name, err := windows.UTF16PtrFromString(path)
	require.NoError(t, err)
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	require.NoError(t, err)
	defer func() { _ = windows.CloseHandle(handle) }()
	seen := &docSeen{}
	secretServer(t, secretCreateStub(seen), secretBearer)

	stdout, stderr, code := runWithStdin(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
		"--from-file", "k=" + path, "--dry-run"}, "")

	require.NotZero(t, code, stderr)
	ce := renderedError(t, "json", stderr)
	assert.Equal(t, "VALIDATION", string(ce.Code))
	assert.Contains(t, ce.Message, "--from-file argument #1 cannot be read")
	assertNoPathInRefusal(t, path, stdout, stderr)
	assert.Empty(t, seen.writes)
}
