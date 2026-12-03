package configcmd

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestConfigEditRemovesAKubectlLogin asserts that config edit writes a file
// from which a logged-out kubectl login under pluginLogins was removed, the
// way the remedies of the exec plugin name, and keeps the profiles and the
// default profile as they were. The logout deleted the login's stored
// credential and cache records; the removal deletes only the entry.
func TestConfigEditRemovesAKubectlLogin(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://acme.ex\n"+
		"pluginLogins:\n  exec-login-acme.ex:\n    url: https://acme.ex\n    provenance: execLogin\n    loggedOutAt: \"2026-12-01T00:00:00Z\"\n"))

	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(validConfigYAML)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
	require.NoError(t, err)

	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Empty(t, cfg.PluginLogins, "the kubectl login is gone")
	assert.Equal(t, "https://acme.ex", cfg.Profiles["prod"].URL)
	assert.Equal(t, "prod", cfg.DefaultProfile)
}

// TestConfigEditRefusesRemovingAKubectlLoginThatIsNotLoggedOut asserts that
// config edit refuses to remove a kubectl login that was not logged out,
// whose stored credential and cache records the removal would leave with no
// entry to list them, names the logout that deletes them, and leaves the file
// as it was.
func TestConfigEditRefusesRemovingAKubectlLoginThatIsNotLoggedOut(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seeded := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://acme.ex\n" +
		"pluginLogins:\n  exec-login-acme.ex:\n    url: https://acme.ex\n    provenance: execLogin\n")
	seedConfigFile(t, dir, seeded)

	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(validConfigYAML)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	require.ErrorContains(t, err, "pluginLogins.exec-login-acme.ex removed before its logout; log out of it first with: ")
	assert.Contains(t, clierr.ExpandRemedies(ce.Message, ""), "log out of it first with: rancher auth logout 'exec-login-acme.ex'")

	got, readErr := os.ReadFile(config.FilePath(dir))
	require.NoError(t, readErr)
	assert.YAMLEq(t, seeded, string(got))
}
