package config

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestAVersion2FileWithWhatNoVersion2BuildWritesIsRefused asserts that a
// config.yaml of version 2 whose body has a name in the map of the other kind
// (a kubectl login's name under profiles, another name under pluginLogins, a
// name in both maps) or a key only an earlier version writes (servers,
// currentServer) is refused by both readings with VALIDATION in the form of
// a parse error that names the key; the file is not changed.
func TestAVersion2FileWithWhatNoVersion2BuildWritesIsRefused(t *testing.T) {
	rows := []struct {
		name, body, key string
	}{
		{"a kubectl login's name under profiles", "profiles:\n  exec-login-r.ex:\n    url: https://r.ex\n", `profiles: "exec-login-r.ex"`},
		{"a profile's name under pluginLogins", "pluginLogins:\n  prod:\n    url: https://r.ex\n", `pluginLogins: "prod"`},
		{"a profile's name in both maps", "profiles:\n  prod:\n    url: https://r.ex\npluginLogins:\n  prod:\n    url: https://r.ex\n", `pluginLogins: "prod"`},
		{"a kubectl login's name in both maps", "profiles:\n  exec-login-r.ex:\n    url: https://r.ex\npluginLogins:\n  exec-login-r.ex:\n    url: https://r.ex\n", `profiles: "exec-login-r.ex"`},
		{"servers", "servers:\n  prod:\n    url: https://r.ex\n", "servers: only an earlier release"},
		{"currentServer", "currentServer: prod\nprofiles:\n  prod:\n    url: https://r.ex\n", "currentServer: only an earlier release"},
	}
	readings := map[string]func(dir string) (*Config, error){
		"strict":      func(dir string) (*Config, error) { return Load(FilePath(dir)) },
		"exec plugin": func(dir string) (*Config, error) { return LoadForPlugin(dir, "") },
	}
	for _, tc := range rows {
		for reading, load := range readings {
			t.Run(tc.name+", "+reading, func(t *testing.T) {
				dir := t.TempDir()
				body := "version: 2\n" + tc.body
				writeRawConfig(t, dir, body)
				_, err := load(dir)
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				require.ErrorContains(t, err, "parsing "+FilePath(dir)+": "+tc.key)
				assert.True(t, IsConfigValidationRefusal(err))
				after, rerr := os.ReadFile(FilePath(dir))
				require.NoError(t, rerr)
				assert.Equal(t, body, string(after), "the file is unchanged")
			})
		}
	}
	t.Run("servers names the upgrade steps", func(t *testing.T) {
		dir := t.TempDir()
		writeRawConfig(t, dir, "version: 2\nservers: {}\n")
		_, err := Load(FilePath(dir))
		require.ErrorContains(t, err, "follow the upgrade steps in the release notes of this release")
	})
}

// TestACredentialsFileWithANameInTheOtherSectionIsRefused asserts that the
// file store refuses a credentials.yaml whose profiles hold a kubectl login's
// name, or whose pluginLogins hold another name, with VALIDATION in the form
// of a parse error that names the section, for a read and a write of any
// entry, and leaves the file as it was: a token there would be served to no
// reader and removed by no logout.
func TestACredentialsFileWithANameInTheOtherSectionIsRefused(t *testing.T) {
	rows := []struct {
		name, body, key string
	}{
		{"a kubectl login's name under profiles", "version: 2\nprofiles:\n  exec-login-r.ex: t-1\n", `profiles: "exec-login-r.ex"`},
		{"a profile's name under pluginLogins", "version: 2\npluginLogins:\n  prod: t-1\n", `pluginLogins: "prod"`},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(CredentialsFilePath(dir), []byte(tc.body), 0o600))
			store := NewFileStore(dir)
			ref := ServerRef{Name: "qa", URL: "https://r.ex"}
			_, err := store.GetToken(ref)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			require.ErrorContains(t, err, "parsing "+CredentialsFilePath(dir)+": "+tc.key)
			require.ErrorContains(t, store.SetToken(ref, "t-2"), "parsing "+CredentialsFilePath(dir)+": "+tc.key)
			require.ErrorContains(t, store.DeleteToken(ref), "parsing "+CredentialsFilePath(dir)+": "+tc.key)
			after, rerr := os.ReadFile(CredentialsFilePath(dir))
			require.NoError(t, rerr)
			assert.Equal(t, tc.body, string(after), "the file is unchanged")
		})
	}
}
