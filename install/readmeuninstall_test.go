package install_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// uninstallSteps runs the README's removal commands for Linux and macOS, the
// code block that holds the rmdir line, in a shell whose HOME is home. The
// shell does not stop at the first error: rmdir is expected to fail for a
// directory that has files.
func uninstallSteps(t *testing.T, home string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", docSnippet(t, "README.md", "rmdir ")+"\n")
	cmd.Env = append(testfs.EnvWithoutGit(), "HOME="+home)
	// The exit status is not asserted: rmdir exits non-zero on a directory
	// that is missing or not empty, which the README says to expect.
	_ = cmd.Run()
}

// entryNames returns the names of the entries of dir.
func entryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestReadmeUninstallLeavesNoEmptyInstallDirectories asserts that the
// README's removal commands for Linux and macOS leave nothing that the
// installer created behind, and remove each of its three directories only when
// it is empty: a file of another program in any one of them keeps that
// directory.
func TestReadmeUninstallLeavesNoEmptyInstallDirectories(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, "the README steps for Linux and macOS need a POSIX shell")

	install := func(t *testing.T) string {
		t.Helper()
		s := newStub(t)
		writeRelease(s, "v1.2.3", false)
		s.setLatest("v1.2.3")
		home := t.TempDir()
		_, errOut, code := runInstall(t, s, envHome(home))
		require.Equalf(t, 0, code, "stderr: %s", errOut)
		return home
	}

	t.Run("empty directories are removed", func(t *testing.T) {
		t.Parallel()
		home := install(t)
		uninstallSteps(t, home)

		assert.NoDirExists(t, filepath.Join(home, ".config", "rancher-cli"))
		assert.NoDirExists(t, filepath.Join(home, ".local", "bin"))
		assert.NoDirExists(t, filepath.Join(home, ".local", "share"))
		assert.Empty(t, entryNames(t, filepath.Join(home, ".config")), "the steps must leave ~/.config with nothing of the installer in it")
		assert.Empty(t, entryNames(t, filepath.Join(home, ".local")), "the steps must leave ~/.local with nothing of the installer in it")
	})

	dirs := []string{
		filepath.Join(".local", "bin"),
		filepath.Join(".local", "share"),
		filepath.Join(".config", "rancher-cli"),
	}
	for _, kept := range dirs {
		t.Run("a file of another program keeps "+filepath.ToSlash(kept), func(t *testing.T) {
			t.Parallel()
			home := install(t)
			other := filepath.Join(home, kept, "other-file")
			require.NoError(t, os.WriteFile(other, []byte("data\n"), 0o600))
			uninstallSteps(t, home)

			assert.FileExists(t, other, "the steps must not remove a file the installer did not create")
			assert.Equal(t, []string{"other-file"}, entryNames(t, filepath.Join(home, kept)))
			for _, gone := range dirs {
				if gone != kept {
					assert.NoDirExists(t, filepath.Join(home, gone), "an empty directory of the installer is removed")
				}
			}
		})
	}
}
