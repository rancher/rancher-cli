package cmdtest

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/config"
)

// IdentityRecordPath is the path of entry's keychain identity record in dir.
func IdentityRecordPath(dir, entry string) string { return identityRecordPath(dir, entry) }

// RewriteIdentityRecordVersion replaces the version line of entry's identity
// record with version ("" drops the line), as a record another version of
// the CLI wrote, and returns the bytes written.
func RewriteIdentityRecordVersion(t *testing.T, dir, entry, version string) []byte {
	t.Helper()
	path := identityRecordPath(dir, entry)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	text := string(b)
	require.Equal(t, 1, strings.Count(text, "version: 1\n"), text)
	if version != "" {
		version += "\n"
	}
	out := []byte(strings.Replace(text, "version: 1\n", version, 1))
	require.NoError(t, os.WriteFile(path, out, 0o600))
	return out
}

// IdentityRecordAccount is the keychain account entry's identity record in
// dir names, whatever the record's version.
func IdentityRecordAccount(t *testing.T, dir, entry string) string {
	t.Helper()
	b, err := os.ReadFile(identityRecordPath(dir, entry))
	require.NoError(t, err)
	var rec struct {
		ID string `json:"id"`
	}
	require.NoError(t, yaml.Unmarshal(b, &rec))
	require.NotEmpty(t, rec.ID)
	prefix := "profile:"
	if config.IsExecLoginEntryName(entry) {
		prefix = "plugin-login:"
	}
	return prefix + rec.ID + ":" + entry
}
