package auth

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/ui"
)

// seedDeclaredProfile writes a directory that declares one credential store
// and holds one profile with a token in the file store.
func seedDeclaredProfile(t *testing.T, declared string) string {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		CredentialStore: declared,
		DefaultProfile:  "acme",
		Profiles:        map[string]config.Server{"acme": {URL: "https://acme.example"}},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "acme", URL: "https://acme.example"}, "tok"))
	return dir
}

// TestDeleteProfileRefusesAStoreConflict asserts a command that deletes a
// credential stops on a declaration the variable disagrees with, before it
// touches any backend: deleting from the store the environment names would
// leave the credential the directory declares untouched and live.
func TestDeleteProfileRefusesAStoreConflict(t *testing.T) {
	dir := seedDeclaredProfile(t, "file")
	t.Setenv(config.EnvCredentialStore, "keychain")

	cmd := &deleteProfileCmd{dir: dir, delete: config.DeleteLoginToken}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{"acme"}}, ui.Discard())
	require.Error(t, err)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "a typed error")
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	require.ErrorContains(t, err, config.EnvCredentialStore)

	tok, gerr := config.NewFileStore(dir).GetToken(config.ServerRef{Name: "acme", URL: "https://acme.example"})
	require.NoError(t, gerr)
	assert.Equal(t, "tok", tok, "nothing was deleted")
	after, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Contains(t, after.EntryNames(), "acme", "the profile stays: the delete never ran")
}

// TestDeleteProfileAdvancesTheBindingStamp asserts the command that removes a
// profile advances the directory's binding stamp. A cache record naming a
// removed profile is already a miss by the profile rule, but a reader that
// loaded the config before the removal would still be holding the profile and
// would serve the record; the stamp is what tells it its load was overtaken.
func TestDeleteProfileAdvancesTheBindingStamp(t *testing.T) {
	dir := seedDeclaredProfile(t, "file")
	t.Setenv(config.EnvCredentialStore, "")
	before, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	require.NotEmpty(t, before.BindingStamp)

	cmd := &deleteProfileCmd{dir: dir, delete: config.DeleteLoginToken}
	_, derr := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{"acme"}}, ui.Discard())
	require.NoError(t, derr)

	after, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.NotEqual(t, before.BindingStamp, after.BindingStamp)
	onDisk, _ := config.ReadBindingStamp(dir)
	assert.Equal(t, after.BindingStamp, onDisk, "the file and the config agree")
}
