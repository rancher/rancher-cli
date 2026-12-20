//go:build !windows

package completions

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// envEntry returns the value of the last entry of env with the given name.
func envEntry(env []string, name string) string {
	var value string
	for _, entry := range env {
		if v, ok := strings.CutPrefix(entry, name+"="); ok {
			value = v
		}
	}
	return value
}

// TestPwshStartupCacheStaysInTheTestDirectory asserts a PowerShell that starts
// in a tab session writes nothing under <home>/.cache/powershell, the
// directory it uses when XDG_CACHE_HOME is not set, and no startup profile
// cache file anywhere under the home directory of the session. A short run
// may write no startup cache at all; when it does, the file is under the
// cache directory the session made. Like the tab session, the test is not
// built on Windows, where PowerShell keeps its cache under LOCALAPPDATA and
// ignores XDG_CACHE_HOME.
func TestPwshStartupCacheStaysInTheTestDirectory(t *testing.T) {
	shell := requireShell(t, "pwsh", "powershell")
	s := newTabSession(t)
	home := envEntry(s.env, "HOME")
	cacheHome := envEntry(s.env, "XDG_CACHE_HOME")
	require.NotEmpty(t, home)
	require.NotEmpty(t, cacheHome, "the session sets a cache directory for PowerShell")
	require.NotContains(t, cacheHome, home, "the cache directory is outside the home directory")

	s.run(t, shell, "-NoProfile", "-NonInteractive", "-Command", "$null")

	assert.NoDirExists(t, filepath.Join(home, ".cache", "powershell"))
	require.NoError(t, filepath.WalkDir(home, func(path string, _ fs.DirEntry, err error) error {
		if err == nil {
			assert.NotContains(t, filepath.Base(path), "StartupProfileData", "a startup cache file in the home directory")
		}
		return err
	}))
	matches, err := filepath.Glob(filepath.Join(cacheHome, "powershell", "StartupProfileData-*"))
	require.NoError(t, err)
	t.Logf("startup cache files under the session's cache directory: %v", matches)
}
