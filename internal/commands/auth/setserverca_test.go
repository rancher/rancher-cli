package auth

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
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

// TestSetServerCATakesTheProfileFromItsArgumentAlone asserts that a typed
// --profile naming another profile than the argument is VALIDATION before
// any change, that RANCHER_CLI_PROFILE naming another profile is ignored,
// and that a typed --profile equal to the argument is accepted.
func TestSetServerCATakesTheProfileFromItsArgumentAlone(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "acme", "https://acme.example.com", "", true)
	seedServer(t, dir, "beta", "https://beta.example.com", "", false)
	run := func(sel config.Selection, name string) error {
		c := newSetServerCA(dir)
		c.selection = sel
		_, err := c.Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{name}}, nil)
		return err
	}
	before := mustReadFile(t, config.FilePath(dir))

	err := run(config.Selection{Name: "beta", Source: config.SelectedByFlag}, "acme")
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, "--profile 'beta' conflicts with the profile argument 'acme'; remove one of them", ce.Message)
	assert.Equal(t, before, mustReadFile(t, config.FilePath(dir)), "config.yaml is unchanged")

	require.NoError(t, run(config.Selection{Name: "beta", Source: config.SelectedByVariable}, "acme"), "the variable is ignored beside the argument")
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, cmdtest.CAPem1, cfg.Entry("acme").CA)
	assert.Empty(t, cfg.Entry("beta").CA, "the profile the variable names is left alone")

	require.NoError(t, run(config.Selection{Name: "beta", Source: config.SelectedByFlag}, "beta"), "a --profile equal to the argument is accepted")
	cfg, err = config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, cmdtest.CAPem1, cfg.Entry("beta").CA)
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
