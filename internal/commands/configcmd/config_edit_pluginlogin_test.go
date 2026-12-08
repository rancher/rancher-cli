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

// TestConfigEditNeverRemovesAKubectlLogin asserts that config edit refuses
// the removal of every kubectl login under pluginLogins, logged out or not,
// with a VALIDATION error that gives auth delete-profile and the name of the
// entry, and leaves the file as it was: the removal would leave the login's
// stored credential, its cache records and the tokens recorded on it with no
// entry to list them.
func TestConfigEditNeverRemovesAKubectlLogin(t *testing.T) {
	for name, state := range map[string]string{
		"logged in":  "",
		"logged out": "    loggedOutAt: \"2026-12-01T00:00:00Z\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("EDITOR", "fake-editor")
			dir := t.TempDir()
			seeded := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://acme.ex\n" +
				"pluginLogins:\n  exec-login-acme.ex:\n    url: https://acme.ex\n    provenance: execLogin\n" + state)
			seedConfigFile(t, dir, seeded)

			cmd := &configEditCmd{dir: dir, launchEditor: writesContent(validConfigYAML)}
			_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, clierr.ExpandRemedies(ce.Message, ""), "config edit cannot change: pluginLogins.exec-login-acme.ex removed; use: rancher auth delete-profile 'exec-login-acme.ex'")

			got, readErr := os.ReadFile(config.FilePath(dir))
			require.NoError(t, readErr)
			assert.YAMLEq(t, seeded, string(got))
		})
	}
}

// TestConfigEditRefusesAChangedKubectlLoginAndGivesTheCommandThatRemovesIt
// asserts that config edit refuses a changed kubectl login with the command
// that removes it.
func TestConfigEditRefusesAChangedKubectlLoginAndGivesTheCommandThatRemovesIt(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seeded := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://acme.ex\n" +
		"pluginLogins:\n  exec-login-acme.ex:\n    url: https://acme.ex\n    provenance: execLogin\n")
	seedConfigFile(t, dir, seeded)
	edited := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://acme.ex\n" +
		"pluginLogins:\n  exec-login-acme.ex:\n    url: https://other.ex\n    provenance: execLogin\n")

	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(edited)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, clierr.ExpandRemedies(ce.Message, ""), "config edit cannot change: pluginLogins.exec-login-acme.ex changed; only the exec plugin writes a kubectl login; remove it with: rancher auth delete-profile 'exec-login-acme.ex'")
}
