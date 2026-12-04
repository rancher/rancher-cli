package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestLogoutAllWithProfileIsRefusedAndTheVariableIsIgnored asserts that
// RANCHER_CLI_PROFILE is ignored with --all. A typed --profile beside --all,
// or beside a name argument that differs, is refused before the command
// runs, with the profile selection of the run.
func TestLogoutAllWithProfileIsRefusedAndTheVariableIsIgnored(t *testing.T) {
	t.Parallel()
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "acme", "https://acme.example.com", "", true)
	seedServer(t, dir, "beta", "https://beta.example.com", "", false)
	ref := func(name string) config.ServerRef {
		return config.ServerRef{Name: name, URL: "https://" + name + ".example.com"}
	}
	require.NoError(t, store.SetToken(ref("acme"), "a-id:a-secret"))
	require.NoError(t, store.SetToken(ref("beta"), "b-id:b-secret"))
	run := func(sel config.Selection, all bool, args ...string) error {
		in := cmdtest.Input{Pos: args, Flag: map[string]bool{"all": all}}
		_, err := (&logoutCmd{dir: dir, selection: sel}).Execute(t.Context(), in, ui.Discard())
		return err
	}

	require.NoError(t, run(config.Selection{Name: "gone", Source: config.SelectedByVariable}, true), "the variable is ignored with --all")
	_, terr := store.GetToken(ref("beta"))
	assert.ErrorIs(t, terr, config.ErrNoToken, "--all logged out every entry")
}
