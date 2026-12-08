package cli

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestExecLoginDeleteProfileRemovesTheKubectlLogin asserts, through the real
// CLI, that auth delete-profile of a kubectl login the exec plugin saved
// removes its stored login and the entry.
func TestExecLoginDeleteProfileRemovesTheKubectlLogin(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	name := config.ExecLoginEntryName("https://r.ex")
	cfg := &config.Config{CredentialStore: "file", DefaultProfile: name,
		PluginLogins: map[string]config.Server{name: {URL: "https://r.ex", Provenance: clierr.ProvenanceExecLogin}}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	ref := config.ServerRef{Name: name, URL: "https://r.ex"}
	require.NoError(t, config.NewFileStore(dir).SetToken(ref, "plugin-tok"))
	t.Setenv(config.EnvConfigDir, dir)

	exit, stdout, stderr := runRootJSON(t, "auth", "delete-profile", name)
	require.Equal(t, 0, exit, "stdout: %s\nstderr: %s", stdout, stderr)
	var env struct {
		PluginLogin map[string]any `json:"pluginLogin"`
		Data        map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &env))
	assert.Equal(t, name, env.PluginLogin["name"])
	assert.Equal(t, name, env.Data["pluginLogin"])
	_, terr := config.NewFileStore(dir).GetToken(ref)
	require.ErrorIs(t, terr, config.ErrNoToken, "the login is gone")
	after, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.False(t, after.HasEntry(name), "the entry is gone")
}
