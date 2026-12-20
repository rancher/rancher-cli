package install_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInstallModesFollowTheUmaskWithoutGroupOrOtherWrite asserts that the
// installer creates each directory with mode 0777 and the receipt with mode
// 0666, less the bits of the umask and less the group and other write bits: a
// stricter umask is kept and a looser one is tightened.
func TestInstallModesFollowTheUmaskWithoutGroupOrOtherWrite(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, "install.sh needs a POSIX shell and mode bits")
	for _, mask := range []string{"000", "002", "007", "020", "022", "027", "070", "077"} {
		t.Run("umask "+mask, func(t *testing.T) {
			t.Parallel()
			umask, err := strconv.ParseUint(mask, 8, 32)
			require.NoError(t, err)
			wantDir := os.FileMode(0o777) &^ os.FileMode(umask|0o022)
			wantFile := os.FileMode(0o666) &^ os.FileMode(umask|0o022)

			s := newStub(t)
			writeRelease(s, "v1.2.3", false)
			s.setLatest("v1.2.3")
			home := t.TempDir()
			_, errOut, code := runInstallUnderUmask(t, s, mask, envHome(home))
			require.Equalf(t, 0, code, "stderr: %s", errOut)

			data := filepath.Join(home, ".local", "share", "rancher-cli")
			for _, dir := range []string{
				filepath.Join(home, ".local", "bin"),
				data,
				filepath.Join(data, "versions"),
				filepath.Join(data, "versions", "v1.2.3"),
				filepath.Join(home, ".config", "rancher-cli"),
			} {
				fi, err := os.Stat(dir)
				require.NoError(t, err)
				assert.Equalf(t, wantDir, fi.Mode().Perm(), "mode of %s under umask %s", dir, mask)
			}

			fi, err := os.Stat(filepath.Join(home, ".config", "rancher-cli", "install-receipt.json"))
			require.NoError(t, err)
			assert.Equalf(t, wantFile, fi.Mode().Perm(), "mode of the receipt under umask %s", mask)

			for _, name := range []string{"rancher", "rancher-credential-vault"} {
				fi, err := os.Stat(filepath.Join(data, "versions", "v1.2.3", name))
				require.NoError(t, err)
				assert.Equalf(t, os.FileMode(0o755), fi.Mode().Perm(), "mode of the %s binary under umask %s", name, mask)
			}
		})
	}
}

// TestInstallCreatesNothingGroupOrOtherWritableUnderTheLoosestUmask asserts
// that, under umask 000, no run of the installer leaves a directory or a
// regular file that the group or others can write: a first install with the
// default directories, one with a bin directory below two new directories, an
// upgrade to a second tag and a repair of the same tag.
func TestInstallCreatesNothingGroupOrOtherWritableUnderTheLoosestUmask(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, "install.sh needs a POSIX shell and mode bits")
	s := newStub(t)
	writeRelease(s, "v1.2.3", false)
	writeRelease(s, "v1.2.4", false)
	s.setLatest("v1.2.3")

	home := t.TempDir()
	nestedBin := filepath.Join(home, "new-one", "new-two", "bin")
	steps := []struct {
		name string
		args []string
	}{
		{"first install", nil},
		{"bin directory below new directories", []string{"--bin-dir", nestedBin}},
		{"upgrade to a second tag", []string{"--version", "v1.2.4"}},
		{"repair of the same tag", []string{"--version", "v1.2.4"}},
	}
	for _, step := range steps {
		_, errOut, code := runInstallUnderUmask(t, s, "000", envHome(home), step.args...)
		require.Equalf(t, 0, code, "%s: stderr: %s", step.name, errOut)

		err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path == home {
				return nil
			}
			fi, err := os.Lstat(path)
			if err != nil {
				return err
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				return nil
			}
			assert.Zerof(t, fi.Mode().Perm()&0o022, "%s: %s has mode %v; the installer must clear the group and other write bits", step.name, path, fi.Mode().Perm())
			return nil
		})
		require.NoError(t, err)
	}
}
