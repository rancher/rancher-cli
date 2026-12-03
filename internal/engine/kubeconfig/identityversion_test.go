package kubeconfig

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestKubeconfigReadsACandidateWhoseRecordIsOfAnotherVersionAsNoLogin
// asserts that the exec plugin's lookup kubeconfig runs treats a candidate
// profile whose identity record another version wrote as holding no login,
// and that the selected profile's own credential read refuses with
// CONFIG_VERSION when its record is the one of another version.
func TestKubeconfigReadsACandidateWhoseRecordIsOfAnotherVersionAsNoLogin(t *testing.T) {
	run := func(t *testing.T, newer string) (string, []string, error) {
		t.Helper()
		keyring.MockInit()
		t.Setenv(config.EnvURL, "")
		t.Setenv(config.EnvCACert, "")
		t.Setenv(config.EnvToken, "")
		t.Setenv(config.EnvCredentialStore, "")
		dir := t.TempDir()
		cfg := cmdtest.WithEntries(&config.Config{DefaultProfile: "prod", CredentialStore: "keychain"}, map[string]config.Server{
			"prod":     {URL: recordsURL, User: config.UserByID("u-prod")},
			"prod-c-1": {URL: recordsURL, User: config.UserByID("u-prod")},
		})
		cfg.SetPath(config.FilePath(dir))
		require.NoError(t, cfg.Write())
		ks, _, err := config.OpenResolvedStore("keychain", dir)
		require.NoError(t, err)
		for _, e := range []string{"prod", "prod-c-1"} {
			require.NoError(t, ks.SetToken(config.ServerRef{Name: e, URL: recordsURL}, "tok-"+e))
		}
		cmdtest.RewriteIdentityRecordVersion(t, dir, newer, "version: 2")

		var notices bytes.Buffer
		io := runtime.IO{RemedyDir: config.CanonicalDir(dir)}
		p := ui.New(&notices, nil, true, false).WithNoticeRewrite(io.ExpandText)
		_, err = newTestCommand(dir, ks, stubFactory{}).(runtime.ReadCommand).Execute(t.Context(), execInput{s: map[string]string{"cluster": "c-1"}}, p)
		return config.CanonicalDir(dir), strings.Split(strings.TrimSuffix(notices.String(), "\n"), "\n"), err
	}

	t.Run("a candidate profile", func(t *testing.T) {
		dir, lines, err := run(t, "prod-c-1")
		require.NoError(t, err)
		require.NotEmpty(t, lines)
		assert.True(t, strings.HasPrefix(lines[0], "no stored login in "+dir+" answers for this kubeconfig"), lines[0])
	})

	t.Run("the selected profile", func(t *testing.T) {
		_, _, err := run(t, "prod")
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
		assert.Contains(t, ce.Message, "the identity record of profile 'prod'")
	})
}
