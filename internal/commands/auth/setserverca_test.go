package auth

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestSetServerCASetsTheCAOfEveryProfileAtTheServer asserts that auth
// set-server-ca writes the CA of every profile whose URL addresses the
// profile's server, however the URL is spelled, lists each of them as
// changed in name order, and leaves a profile at another server and a
// kubectl login at the same server with the CA each had.
func TestSetServerCASetsTheCAOfEveryProfileAtTheServer(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "beta", "https://one.example.com:443", "", false)
	seedServer(t, dir, "alpha", "https://one.example.com", cmdtest.CAPem2, false)
	seedServer(t, dir, "other", "https://two.example.com", cmdtest.CAPem2, false)
	seedServer(t, dir, config.ExecLoginPrefix+"one", "https://one.example.com", cmdtest.CAPem2, false)

	res, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"beta"}}, nil)
	require.NoError(t, err)
	data := res.Data.(map[string]any)
	assert.Equal(t, []string{"alpha", "beta"}, data["changed"])
	assert.Contains(t, res.Text, "profiles whose CA changed: alpha, beta")

	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, cmdtest.CAPem1, cfg.Entry("alpha").CA)
	assert.Equal(t, cmdtest.CAPem1, cfg.Entry("beta").CA)
	assert.Equal(t, cmdtest.CAPem2, cfg.Entry("other").CA, "a profile at another server keeps its CA")
	assert.Equal(t, cmdtest.CAPem2, cfg.Entry(config.ExecLoginPrefix+"one").CA, "a kubectl login keeps its own CA")
	require.NoError(t, cfg.CheckServerCA("alpha"), "one CA at the server")
}

// TestSetServerCATakesTheProfileFromItsArgumentAlone asserts that
// RANCHER_CLI_PROFILE naming another profile is ignored. The CLI checks a
// typed --profile against the argument before the command runs.
func TestSetServerCATakesTheProfileFromItsArgumentAlone(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "acme", "https://acme.example.com", "", true)
	seedServer(t, dir, "beta", "https://beta.example.com", "", false)
	t.Setenv(config.EnvProfile, "beta")
	_, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"acme"}}, nil)
	require.NoError(t, err, "the variable is ignored beside the argument")
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, cmdtest.CAPem1, cfg.Entry("acme").CA)
	assert.Empty(t, cfg.Entry("beta").CA, "the profile the variable names is left alone")
}

// TestSetServerCAWorksWhenTheSavedCACannotBeRead asserts that a profile
// whose saved CA names a file that is gone gets the new CA: the command
// never reads the saved one.
func TestSetServerCAWorksWhenTheSavedCACannotBeRead(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	gone := filepath.Join(t.TempDir(), "gone.pem")
	seedServer(t, dir, "prod", "https://prod.example.com", gone, false)

	_, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"prod"}}, nil)
	require.NoError(t, err)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, cmdtest.CAPem1, cfg.Entry("prod").CA)
}
