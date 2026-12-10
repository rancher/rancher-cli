package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCreateSecretFromEnvFileRefusesAFileItCannotRead asserts that a missing
// file, a directory, a path below a plain file and a path typed with a drive
// letter or with backslashes are VALIDATION errors that give the argument by
// its position and the reason of the operating system, as the same read of the
// path gives it, and never repeat the path, with no write request to the
// server. The reason differs by platform: each expected text is built from
// the error of the same read. The paths are compared in the decoded error, not
// in the rendered text. Not parallel: it sets the process environment.
func TestCreateSecretFromEnvFileRefusesAFileItCannotRead(t *testing.T) {
	restoreRawArgv(t)
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.txt")
	require.NoError(t, os.WriteFile(plain, []byte("x"), 0o600))
	directory := filepath.Join(dir, "d")
	testfs.DirectoryInPlaceOfFile(t, directory)
	for name, path := range map[string]string{
		"a missing file":                              filepath.Join(dir, "absent.env"),
		"a directory in place of a file":              directory,
		"a path below a file that is not a directory": filepath.Join(plain, "below.env"),
		"a drive letter path":                         `C:\Users\me\app.env`,
		"a backslash path":                            `.\app.env`,
	} {
		t.Run(name, func(t *testing.T) {
			_, readErr := os.ReadFile(path)
			require.Error(t, readErr)
			seen := &docSeen{}
			secretServer(t, secretCreateStub(seen), secretBearer)
			stdout, stderr, code := runWithStdin(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
				"--from-env-file", path, "--dry-run"}, "")
			require.NotZero(t, code, stderr)
			ce := renderedError(t, "json", stderr)
			assert.Equal(t, "VALIDATION", string(ce.Code))
			assert.Equal(t, clierr.UnreadableFileText("the 1st --from-env-file", false, readErr), ce.Message)
			assertNoPathInRefusal(t, path, stdout, stderr)
			assert.Empty(t, seen.writes, "a refused file sends no write request")
		})
	}
}
