package auth

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestLogoutAllWithProfileIsRefusedAndTheVariableIsIgnored asserts that
// --profile with --all is a VALIDATION error ("--profile conflicts with --all;
// remove one of them") and logs nothing out, that
// --profile beside a name argument that differs is refused too, and that
// RANCHER_CLI_PROFILE is ignored with --all.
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
	flag := func(name string) config.Selection { return config.Selection{Name: name, Source: config.SelectedByFlag} }
	run := func(sel config.Selection, all bool, args ...string) error {
		in := cmdtest.Input{Pos: args, Flag: map[string]bool{"all": all}}
		_, err := (&logoutCmd{dir: dir, selection: sel}).Execute(t.Context(), in, ui.Discard())
		return err
	}

	err := run(flag("beta"), true)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, "--profile conflicts with --all; remove one of them", ce.Message)
	tok, terr := store.GetToken(ref("beta"))
	require.NoError(t, terr)
	assert.Equal(t, "b-id:b-secret", tok, "nothing was logged out")

	err = run(flag("beta"), false, "acme")
	ce, ok = errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeValidation, ce.Code)

	require.NoError(t, run(config.Selection{Name: "gone", Source: config.SelectedByVariable}, true), "the variable is ignored with --all")
	_, terr = store.GetToken(ref("beta"))
	assert.ErrorIs(t, terr, config.ErrNoToken, "--all logged out every entry")
}
