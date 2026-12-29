package testfs

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDenyWritesKeepsTheAccessList asserts, for a directory whose access list
// lets everyone create files and directories whatever its mode bits, and for
// one whose list also has the entry DenyWrites adds, that the directory takes
// no new entry under DenyWrites and that its list is the same afterwards.
func TestDenyWritesKeepsTheAccessList(t *testing.T) {
	SkipAsRoot(t)
	const grant = "everyone allow add_file,add_subdirectory"
	for _, tc := range []struct {
		name  string
		list  []string
		takes bool
	}{
		{name: "a list that grants", list: []string{grant}, takes: true},
		{name: "a list that grants and denies", list: []string{grant, denyNewEntries}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, entry := range tc.list {
				cmd := exec.Command("/bin/chmod", "+a", entry, dir)
				cmd.Env = EnvWithoutGit()
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", out)
			}
			before, err := accessEntries(dir)
			require.NoError(t, err)
			require.Len(t, before, len(tc.list))
			// takes makes a new directory with the write bits gone, where the
			// access list alone decides.
			takes := func(name string) error {
				t.Helper()
				putBitsBack := denyWriteBits(t, dir)
				defer putBitsBack()
				return os.Mkdir(filepath.Join(dir, name), 0o700)
			}
			check := func(name string) {
				t.Helper()
				if tc.takes {
					require.NoError(t, takes(name), "the list grants what the mode bits deny")
				} else {
					require.ErrorIs(t, takes(name), os.ErrPermission, "the list denies")
				}
			}
			check("before")

			allow := DenyWrites(t, dir)
			require.ErrorIs(t, os.WriteFile(filepath.Join(dir, "f"), nil, 0o600), os.ErrPermission)
			require.ErrorIs(t, os.Mkdir(filepath.Join(dir, "d"), 0o700), os.ErrPermission)
			allow()
			after, err := accessEntries(dir)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			check("after")
		})
	}
}
