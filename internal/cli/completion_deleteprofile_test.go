package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/cli"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestDeleteProfileCompletionOffersEveryProfileAndKubectlLoginAndAcceptsEach
// asserts, through the real root, that completing the name argument of
// auth delete-profile over a directory with a profile and a kubectl login
// offers both, and that the command removes each name as offered.
// NOT parallel: mutates the argv globals and env.
func TestDeleteProfileCompletionOffersEveryProfileAndKubectlLoginAndAcceptsEach(t *testing.T) {
	keyring.MockInit()
	t.Cleanup(func() { cli.CaptureArgvForTest(nil) })
	t.Setenv(config.EnvCredentialStore, "file")
	const login = config.ExecLoginPrefix + "r.invalid"
	writeConfig := func() (string, *config.Config) {
		dir := t.TempDir()
		cfg := &config.Config{
			DefaultProfile: "prod",
			Profiles:       map[string]config.Server{"prod": {URL: "https://prod.invalid"}},
		}
		cmdtest.SetEntry(cfg, login, config.Server{URL: "https://r.invalid", Provenance: clierr.ProvenanceExecLogin})
		cfg.SetPath(config.FilePath(dir))
		require.NoError(t, cfg.Write())
		t.Setenv(config.EnvConfigDir, dir)
		cli.SetStoredConfigForTest(t, cfg, dir)
		return dir, cfg
	}

	writeConfig()
	root := buildRoot(t)
	out, err := runCompletionLine(t, root, completionLine{typed: []string{"auth", "delete-profile"}})
	require.NoError(t, err)
	offered := extractTokens(out)
	assert.Equal(t, []string{login, "prod"}, offered, "every profile and kubectl login, sorted")

	for _, name := range offered {
		t.Run(name, func(t *testing.T) {
			dir, _ := writeConfig()
			root := buildRoot(t)
			var stdout, stderr bytes.Buffer
			root.Writer, root.ErrWriter = &stdout, &stderr
			root.Reader = strings.NewReader("")
			require.NoError(t, root.Run(t.Context(), []string{"rancher", "auth", "delete-profile", name, "-o", "json"}), stderr.String())
			after, lerr := config.Load(config.FilePath(dir))
			require.NoError(t, lerr)
			assert.False(t, after.HasEntry(name), "the name the completion offered is removed")
		})
	}
}
