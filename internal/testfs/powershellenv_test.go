package testfs

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cacheEntries returns the values of the XDG_CACHE_HOME entries of env.
func cacheEntries(env []string) []string {
	var values []string
	for _, entry := range env {
		if value, ok := cutEntry(entry, cacheVariable); ok {
			values = append(values, value)
		}
	}
	return values
}

func cutEntry(entry, name string) (string, bool) {
	if len(entry) > len(name) && entry[:len(name)] == name && entry[len(name)] == '=' {
		return entry[len(name)+1:], true
	}
	return "", false
}

// TestPowerShellEnvSetsOneCacheDirectory asserts the helper adds the entry
// when it is absent, leaves one entry when it was present (with an empty value
// too), keeps every other entry in order, and leaves its argument unchanged.
func TestPowerShellEnvSetsOneCacheDirectory(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		keep []string
	}{
		{name: "absent", in: []string{"HOME=/h", "PATH=/bin"}, keep: []string{"HOME=/h", "PATH=/bin"}},
		{name: "present", in: []string{"HOME=/h", "XDG_CACHE_HOME=/old", "PATH=/bin"}, keep: []string{"HOME=/h", "PATH=/bin"}},
		{name: "present twice", in: []string{"XDG_CACHE_HOME=/a", "PATH=/bin", "XDG_CACHE_HOME=/b"}, keep: []string{"PATH=/bin"}},
		{name: "empty value", in: []string{"XDG_CACHE_HOME=", "HOME=/h"}, keep: []string{"HOME=/h"}},
		{name: "empty environment", in: nil, keep: nil},
		{name: "similar names stay", in: []string{"XDG_CACHE_HOME2=a", "MY_XDG_CACHE_HOME=b", "xdg_cache_home=c"}, keep: []string{"XDG_CACHE_HOME2=a", "MY_XDG_CACHE_HOME=b", "xdg_cache_home=c"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setGOOS(t, "linux")
			before := append([]string(nil), c.in...)
			got := PowerShellEnv(t, c.in)
			assert.Equal(t, before, c.in, "the argument is unchanged")
			values := cacheEntries(got)
			require.Len(t, values, 1)
			assert.NotEmpty(t, values[0])
			assert.DirExists(t, values[0])
			assert.Equal(t, append(c.keep, "XDG_CACHE_HOME="+values[0]), got)
		})
	}
}

// TestPowerShellEnvGivesEachCallItsOwnDirectory asserts two calls return two
// different empty directories, and that a directory is removed when the test
// that asked for it ends.
func TestPowerShellEnvGivesEachCallItsOwnDirectory(t *testing.T) {
	first := cacheEntries(PowerShellEnv(t, nil))
	second := cacheEntries(PowerShellEnv(t, nil))
	require.Len(t, first, 1)
	require.Len(t, second, 1)
	assert.NotEqual(t, first[0], second[0])
	for _, dir := range []string{first[0], second[0]} {
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries)
	}

	var inner string
	t.Run("subtest", func(t *testing.T) {
		inner = cacheEntries(PowerShellEnv(t, nil))[0]
		assert.DirExists(t, inner)
		assert.NotEqual(t, first[0], inner)
	})
	assert.NoDirExists(t, inner, "the directory goes with the subtest that asked for it")
	assert.DirExists(t, first[0])
}

// TestPowerShellEnvComparesNamesByOS asserts that on Windows an entry in
// another case is replaced and that elsewhere it is kept, and that an entry
// that starts with an equals sign is never taken for the variable.
func TestPowerShellEnvComparesNamesByOS(t *testing.T) {
	in := []string{"Xdg_Cache_Home=/old", "=C:=C:\\x", "Path=/bin"}

	setGOOS(t, "windows")
	got := PowerShellEnv(t, in)
	assert.Equal(t, []string{"=C:=C:\\x", "Path=/bin"}, got[:2])
	require.Len(t, got, 3)

	setGOOS(t, "linux")
	got = PowerShellEnv(t, in)
	require.Len(t, got, 4)
	assert.Equal(t, in, got[:3])
}
