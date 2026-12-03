package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestExecLoginDeleteProfileRemedyRunsAsWritten asserts, through the real
// CLI, that the command a refused auth delete-profile of one of the exec
// plugin's own login entries names runs as written and removes its login.
func TestExecLoginDeleteProfileRemedyRunsAsWritten(t *testing.T) {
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
	require.Equal(t, 2, exit, "stdout: %s\nstderr: %s", stdout, stderr)
	got := cmdtest.DecodeErrorEnvelope(t, []byte(strings.TrimSpace(stderr)))
	assert.Equal(t, clierr.CodeValidation, got.Code)
	logout := "rancher --config " + clierr.ShellQuote(dir) + " auth logout " + clierr.ShellQuote(name)
	require.Contains(t, got.Message, logout)

	exit, stdout, stderr = runRootJSON(t, "auth", "logout", name)
	require.Equal(t, 0, exit, "stdout: %s\nstderr: %s", stdout, stderr)
	_, terr := config.NewFileStore(dir).GetToken(ref)
	assert.ErrorIs(t, terr, config.ErrNoToken, "the login is gone")
}
