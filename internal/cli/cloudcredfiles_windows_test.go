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

// TestCloudCredentialFromFileOpenedWithoutSharing asserts that a file another
// handle has open with no read sharing is refused as a file that does not exist
// is: the message names the argument by its position and never the path. It
// also asserts that no request is sent.
func TestCloudCredentialFromFileOpenedWithoutSharing(t *testing.T) {
	restoreRawArgv(t)
	path := filepath.Join(t.TempDir(), "locked.txt")
	require.NoError(t, os.WriteFile(path, []byte("fake-locked-secret-0001\n"), 0o600))
	name, err := windows.UTF16PtrFromString(path)
	require.NoError(t, err)
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	require.NoError(t, err)
	defer func() { _ = windows.CloseHandle(handle) }()
	_, stderr, _, posts := ccFileRun(t, path)
	assert.Empty(t, posts)
	ce := renderedErrorAny(t, stderr)
	assert.Contains(t, ce.Message, "the 1st --from-file cannot be read")
	assert.NotContains(t, ce.Message, path)
	assert.NotContains(t, stderr, filepath.Base(path))
}
