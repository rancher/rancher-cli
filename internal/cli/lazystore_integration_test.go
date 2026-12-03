package cli

import (
	"os"
	"testing"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// seedDeleteConfig writes a minimal config with one server/context and a
// file-store token, returning the config dir. Auto policy (env scrubbed
// by TestMain, empty config policy), NO pin - the fresh-profile shape.
func seedDeleteConfig(t *testing.T) string {
	t.Helper()
	keyring.MockInit()
	dir := t.TempDir()
	writeConfig(t, dir,
		"currentContext: acme\nprofiles:\n  acme:\n    url: https://acme.ex\ncontexts:\n  acme:\n    server: acme\n")
	require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "acme"}, "id:sec"))
	t.Setenv(config.EnvConfigDir, dir)
	return dir
}

// TestAuthDeleteProfileThroughRootWritesNoPin asserts at the
// resolveDeps level that running the real CLI's delete-profile on a fresh
// auto profile deletes the token WITHOUT probing or writing a credstore
// pin. An eager OpenStore would pin on every command.
func TestAuthDeleteProfileThroughRootWritesNoPin(t *testing.T) {
	dir := seedDeleteConfig(t)

	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	require.NoError(t, root.Run(t.Context(), []string{"rancher", "auth", "delete-profile", "acme"}))

	_, statErr := os.Stat(config.PinPath(dir))
	assert.True(t, os.IsNotExist(statErr), "delete-profile must not write a credstore pin")
	_, terr := config.NewFileStore(dir).GetToken(config.ServerRef{Name: "acme"})
	assert.ErrorIs(t, terr, config.ErrNoToken, "token must be deleted")
}

// TestAuthLogoutThroughRootWritesNoPin: same contract for auth logout.
func TestAuthLogoutThroughRootWritesNoPin(t *testing.T) {
	dir := seedDeleteConfig(t)

	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	require.NoError(t, root.Run(t.Context(), []string{"rancher", "auth", "logout", "acme"}))

	_, statErr := os.Stat(config.PinPath(dir))
	assert.True(t, os.IsNotExist(statErr), "logout must not write a credstore pin")
	_, terr := config.NewFileStore(dir).GetToken(config.ServerRef{Name: "acme"})
	assert.ErrorIs(t, terr, config.ErrNoToken, "token must be deleted")
}
