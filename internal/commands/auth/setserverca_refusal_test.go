package auth

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestSetServerCARefusesAKubectlLoginAndChangesNothing asserts that a name of a
// kubectl login (one of the exec plugin's own logins) is refused with
// VALIDATION, exit 2, before the server is probed or anything is written: the
// login keeps the CA it was created with, and its stored token stays.
func TestSetServerCARefusesAKubectlLoginAndChangesNothing(t *testing.T) {
	dir, store := cmdtest.FilePolicyDir(t)
	name := config.ExecLoginEntryName("https://r.ex")
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	cmdtest.SetEntry(cfg, name, config.Server{URL: "https://r.ex", Provenance: clierr.ProvenanceExecLogin})
	require.NoError(t, cfg.Write())
	require.NoError(t, store.SetToken(config.ServerRef{Name: name, URL: "https://r.ex"}, "plugin-tok"))
	before, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	probed := false
	c := &setServerCACmd{dir: dir, tlsPreflight: func(context.Context, string, string) (string, error) {
		probed = true
		return "", nil
	}}

	_, err = c.Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{name}}, nil)
	got, exit := cmdtest.RenderedError(t, err)
	assert.Equal(t, clierr.CodeValidation, got.Code)
	assert.Equal(t, 2, exit)
	assert.False(t, got.Retryable)
	assert.Contains(t, got.Message, "'exec-login-r.ex' is a kubectl login, which keeps the CA it was created with")
	assert.False(t, probed, "refused before the server is probed")

	after, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "nothing was written")
	tok, terr := store.GetToken(config.ServerRef{Name: name, URL: "https://r.ex"})
	require.NoError(t, terr)
	assert.Equal(t, "plugin-tok", tok, "the login is untouched")
}
