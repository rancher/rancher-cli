package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/ui"
)

// runDeleteProfileWithTheProductionDelete runs `auth delete-profile <name>`
// with the production delete. Errors are reported via assert.
func runDeleteProfileWithTheProductionDelete(t *testing.T, dir, name string) {
	t.Helper()
	cmd := &deleteProfileCmd{dir: dir, delete: config.DeleteLoginToken}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{name}}, ui.Discard())
	assert.NoError(t, err)
}

func TestDeleteProfileSerializedUnderConfigLock(t *testing.T) {
	dir := cmdtest.SeedTwoServerConfig(t)
	cmdtest.AssertSerializedWithLoadUnderLock(t, dir,
		func() { runDeleteProfileWithTheProductionDelete(t, dir, "acme") },
		func() { cmdtest.WriteSentinelServer(t, dir) },
		func() { runDeleteProfileWithTheProductionDelete(t, dir, "acme2") },
	)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	_, ok := cfg.LookupEntry("sentinel")
	assert.True(t, ok, "sentinel committed by mutateWhileHeld must survive both deletes")
	_, ok = cfg.LookupEntry("acme")
	assert.False(t, ok, "acme must be absent after delete-profile")
	_, ok = cfg.LookupEntry("acme2")
	assert.False(t, ok, "acme2 must be absent after delete-profile")
}
