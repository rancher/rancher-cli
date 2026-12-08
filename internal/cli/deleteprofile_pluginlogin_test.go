package cli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// kubectlLoginName is the kubectl login of the object row fixture.
const kubectlLoginName = "exec-login-a"

// kubectlLoginRows is every command of localProfileForms that takes a name
// argument, with the arguments that give it the kubectl login and what the
// run does: a command that accepts the name carries it under pluginLogin; a
// command that refuses it fails with the code of its refusal and carries the
// name under profile.
var kubectlLoginRows = map[string]struct {
	argv   []string
	accept bool
	code   string
}{
	"auth status":              {[]string{"auth", "status", kubectlLoginName, "-o", "json"}, false, clierr.CodeNotFound},
	"auth login":               {[]string{"auth", "login", kubectlLoginName, "--url", "https://x.example", "-o", "json"}, false, clierr.CodeValidation},
	"auth logout":              {[]string{"auth", "logout", kubectlLoginName, "-o", "json"}, true, ""},
	"auth delete-profile":      {[]string{"auth", "delete-profile", kubectlLoginName, "-o", "json"}, true, ""},
	"auth set-default-profile": {[]string{"auth", "set-default-profile", kubectlLoginName, "-o", "json"}, false, clierr.CodeNotFound},
	"auth set-server-ca":       {[]string{"auth", "set-server-ca", kubectlLoginName, "--cacert", "/x.pem", "-o", "json"}, false, clierr.CodeValidation},
}

// noNameArgument is every other command of localProfileForms, with why it has
// no row in kubectlLoginRows.
var noNameArgument = map[string]string{
	"kubeconfig": "takes no name argument: it acts with the selected profile",
}

func newKubectlLoginFixture(t *testing.T) *objectFixture {
	t.Helper()
	return newObjectFixture(t, objectFileStore, func(url string) *config.Config {
		s := objectServers{main: url}
		return objectRowConfig(s)
	})
}

// TestEveryLocalCommandThatTakesAKubectlLoginNameCarriesItUnderPluginLogin
// asserts, for every command of localProfileForms, the envelope of a run that
// gives it the name of a kubectl login: a command that accepts the name
// carries it under pluginLogin and never under profile; a command that
// refuses it fails with its code and carries the name under profile. A
// typed --profile equal to the argument runs as without it, a different one
// is VALIDATION. Every command has one row, in one of the two tables.
func TestEveryLocalCommandThatTakesAKubectlLoginNameCarriesItUnderPluginLogin(t *testing.T) {
	for name := range localProfileForms {
		_, row := kubectlLoginRows[name]
		_, none := noNameArgument[name]
		assert.True(t, row != none, "%s needs one row, in kubectlLoginRows or in noNameArgument", name)
	}
	for name := range kubectlLoginRows {
		assert.Contains(t, localProfileForms, name, "the row for %s is not a command of localProfileForms", name)
	}
	for name := range noNameArgument {
		assert.Contains(t, localProfileForms, name, "the row for %s is not a command of localProfileForms", name)
	}
	for name, row := range kubectlLoginRows {
		t.Run(name, func(t *testing.T) {
			newKubectlLoginFixture(t)
			run := runObjectLine(t, row.argv)
			if !row.accept {
				require.NotZero(t, run.code, "the command refuses a kubectl login: %s%s", run.stdout, run.stderr)
				errObj, _ := run.env["data"].(map[string]any)["error"].(map[string]any)
				require.NotNil(t, errObj, "%s%s", run.stdout, run.stderr)
				assert.Equal(t, row.code, errObj["code"])
				assert.NotContains(t, run.env, "pluginLogin")
				return
			}
			require.Zero(t, run.code, "%s%s", run.stdout, run.stderr)
			assert.Equal(t, nameObj(kubectlLoginName, "argument"), run.env["pluginLogin"])
			assert.NotContains(t, run.env, "profile")

			typed := append([]string{"--profile", kubectlLoginName}, row.argv...)
			newKubectlLoginFixture(t)
			same := runObjectLine(t, typed)
			require.Zero(t, same.code, "a typed --profile equal to the argument runs as without it: %s%s", same.stdout, same.stderr)
			assert.Equal(t, run.env["pluginLogin"], same.env["pluginLogin"])

			newKubectlLoginFixture(t)
			different := runObjectLine(t, append([]string{"--profile", "bob"}, row.argv...))
			assert.Equal(t, 2, different.code, "a different typed --profile is refused: %s%s", different.stdout, different.stderr)
			errObj, _ := different.env["data"].(map[string]any)["error"].(map[string]any)
			require.NotNil(t, errObj)
			assert.Equal(t, clierr.CodeValidation, errObj["code"])
		})
	}
}

// TestDeleteProfileRemovesAKubectlLoginThroughTheCommandLine asserts that
// auth delete-profile of a kubectl login exits 0 with its result under
// pluginLogin, the default profile left alone, and the entry gone from
// config.yaml, and that its reason for taking the selection from the
// argument mentions a kubectl login.
func TestDeleteProfileRemovesAKubectlLoginThroughTheCommandLine(t *testing.T) {
	f := newKubectlLoginFixture(t)
	run := runObjectLine(t, []string{"auth", "delete-profile", kubectlLoginName, "-o", "json"})
	require.Zero(t, run.code, "%s%s", run.stdout, run.stderr)
	data, ok := run.env["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, kubectlLoginName, data["pluginLogin"])
	assert.NotContains(t, data, "profile")
	assert.Equal(t, false, data["defaultProfileCleared"])
	assert.Contains(t, data, "deletedFrom")
	cfg, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	assert.False(t, cfg.HasEntry(kubectlLoginName), "the kubectl login is gone from config.yaml")
	assert.True(t, cfg.HasEntry("alice"), "the profiles stay")
	assert.Equal(t, "alice", cfg.DefaultProfile)
	assert.Contains(t, profileSelfCheckedCommands["auth delete-profile"], "kubectl login")
}
