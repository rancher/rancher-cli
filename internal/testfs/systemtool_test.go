package testfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// systemToolWindowsReason is the skip reason of the tests of the fixed list.
const systemToolWindowsReason = "the fixed system directories are POSIX paths"

// TestSystemToolIgnoresThePath asserts that a tool found on the PATH of the
// process is not the one returned: a fake rm first on PATH does not change the
// result, which is in one of the fixed system directories.
func TestSystemToolIgnoresThePath(t *testing.T) {
	SkipOnWindows(t, systemToolWindowsReason)
	fake := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(fake, "rm"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	t.Setenv("PATH", fake)

	got := SystemTool(t, "rm")
	assert.NotEqual(t, filepath.Join(fake, "rm"), got)
	assert.NotEqual(t, fake, filepath.Dir(got))
	assert.Contains(t, systemToolDirs, filepath.Dir(got), "the result is in the fixed list")
}

// TestLookSystemMissingTool asserts that LookSystem returns an error with the
// tool name, the directories searched and where to install it for a tool that
// no fixed directory has, even when a directory on PATH has it, and that
// LookSystem refuses a name with a directory in it.
func TestLookSystemMissingTool(t *testing.T) {
	SkipOnWindows(t, systemToolWindowsReason)
	fake := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(fake, "no-such-system-tool"), []byte("#!/bin/sh\n"), 0o755))
	t.Setenv("PATH", fake)

	_, err := LookSystem("no-such-system-tool")
	require.ErrorContains(t, err, "no-such-system-tool is not in any of the system directories searched")
	for _, dir := range systemToolDirs {
		require.ErrorContains(t, err, dir)
	}
	require.ErrorContains(t, err, "install no-such-system-tool in one of them")

	for _, name := range []string{"", "bin/rm", "/bin/rm"} {
		_, err := LookSystem(name)
		require.ErrorContains(t, err, "is not a program name", name)
	}
}
