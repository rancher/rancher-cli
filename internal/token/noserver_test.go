package token

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestACallWithNoServerIsNeverGivenOneByAnEntry asserts that with a default
// profile that has a login and neither --server nor RANCHER_CLI_URL, the call
// fails VALIDATION with the exec block's fix first, sends no request and reads
// no stored credential.
func TestACallWithNoServerIsNeverGivenOneByAnEntry(t *testing.T) {
	t.Setenv(config.EnvURL, "")
	x := newOwnerFixture(t, true, testrancher.Options{})
	x.entry("prod", "alice", "user-alice", false)
	x.setDefault("prod")
	x.forgetReads()

	cmd := NewTokenCommand(x.dir, x.store, anchorFor(x.dir)).(runtime.ReadCommand)
	for _, name := range []string{"", "prod-c-test"} {
		_, err := cmd.Execute(t.Context(), tin{s: map[string]string{"cluster": "c-test", "name": name}}, ui.Discard())
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "name %q: %v", name, err)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.Equal(t, "--server is required: add --server <url> to the exec block's args in the kubeconfig, or set RANCHER_CLI_URL", ce.Message)
		assert.Empty(t, x.seen(), "no request is made")
		assert.Empty(t, x.store.reads(), "no stored credential is read")
	}
}

// TestRancherCLIURLAsTheServerGivesTheCAOfTheProfilesThere asserts that a
// server taken from RANCHER_CLI_URL takes RANCHER_CLI_CACERT first, and else
// the CA the profiles at that URL hold; profiles there that hold two CAs are
// refused unless the variable gives the CA.
func TestRancherCLIURLAsTheServerGivesTheCAOfTheProfilesThere(t *testing.T) {
	dir := t.TempDir()
	ca := selfSignedCAPEM(t)
	cfg := &config.Config{DefaultProfile: "zeta", Profiles: map[string]config.Server{
		"alpha": {URL: "https://shared.example", CA: ca},
		"zeta":  {URL: "https://shared.example", CA: ca},
	}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	cmd := tokenCmd{dir: dir, store: config.NewFileStore(dir)}

	t.Setenv(config.EnvURL, "https://shared.example")
	t.Setenv(config.EnvCACert, "")
	server, got, _, err := cmd.resolveConn("", "c-1", "", false)
	require.NoError(t, err)
	assert.Equal(t, "https://shared.example", server)
	assert.Equal(t, ca, got, "the CA of the profiles at the server")

	variable := selfSignedCAPEM(t)
	t.Setenv(config.EnvCACert, variable)
	_, got, _, err = cmd.resolveConn("", "c-1", "", false)
	require.NoError(t, err)
	assert.Equal(t, variable, got, "RANCHER_CLI_CACERT comes first")

	a := cfg.Entry("alpha")
	a.CA = ""
	cfg.SetEntry("alpha", a)
	require.NoError(t, cfg.Write())
	_, got, _, err = cmd.resolveConn("", "c-1", "", false)
	require.NoError(t, err)
	assert.Equal(t, variable, got, "the variable replaces two CAs")
	t.Setenv(config.EnvCACert, "")
	_, _, _, err = cmd.resolveConn("", "c-1", "", false)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
}
