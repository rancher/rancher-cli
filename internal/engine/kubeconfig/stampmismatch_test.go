package kubeconfig

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/token"
)

// TestTheLookupGivesTheRefusalOfAStampFileThatDisagreesWithConfig asserts
// that the exec plugin's lookup the kubeconfig runs, which reads a credential
// helper's token once, gives the refusal whose remedy is a login - CONFLICT,
// not retryable, the login of prod as its hint - while the binding stamp file
// and config.yaml disagree with nothing moving.
func TestTheLookupGivesTheRefusalOfAStampFileThatDisagreesWithConfig(t *testing.T) {
	dir, _ := cmdtest.SeedExecLogout(t, "prod", "prod")
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(config.BindingStampPath(dir), []byte("not a stamp\n"), 0o600))
	store, err := config.OpenStoreFor(cfg, dir)
	require.NoError(t, err)

	lk := lookupCall{cfg: cfg, dir: dir, server: "https://prod.ex", name: "prod", clusterID: "c-1", store: store}.lookup()
	require.Equal(t, token.LookupReadFailed, lk.Outcome, "%v", lk.Err)
	ce, ok := errors.AsType[*clierr.Error](lk.Err)
	require.True(t, ok, "%v", lk.Err)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.False(t, ce.Retryable, "running the command again gives the same refusal")
	require.ErrorIs(t, lk.Err, config.ErrBindingStampMismatch)
	assert.Contains(t, ce.Hint, "auth login 'prod'")
}
