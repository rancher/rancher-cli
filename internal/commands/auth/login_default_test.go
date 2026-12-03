package auth

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

func loginWithDefault(t *testing.T, cmd *loginCmd, url string, pos ...string) (map[string]any, []string, error) {
	t.Helper()
	in := cmdtest.Input{Str: map[string]string{"url": url}, Flag: map[string]bool{"token-stdin": true, "default": true}, Pos: pos}
	res, err := cmd.Execute(t.Context(), in, cmdtest.StdinPrompter("id:secret\n"))
	data, _ := res.Data.(map[string]any)
	return data, res.Warnings, err
}

// TestLoginDefaultOnAStoreThatCannotHoldTheLoginLeavesTheDefaultAlone asserts
// a login with --default on a store that cannot hold the credential: the
// login is refused with HELPER_CANNOT_STORE, no profile is created, and an
// existing default stays.
func TestLoginDefaultOnAStoreThatCannotHoldTheLoginLeavesTheDefaultAlone(t *testing.T) {
	t.Parallel()
	for _, hadDefault := range []bool{false, true} {
		dir, store := cmdtest.FilePolicyDir(t)
		if hadDefault {
			seedServer(t, dir, "existing", "https://existing.ex", "", true)
		}
		cmd := &loginCmd{dir: dir, newStore: func(string, string) (config.CredStore, string, error) {
			return cmdtest.SetErrStore{CredStore: store, SetErr: fmt.Errorf("helper: %w", config.ErrTokenStoreUnsupported)}, "", nil
		}}
		_, _, err := loginWithDefault(t, cmd, "https://r.ex", "prod")
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "got %v", err)
		assert.Equal(t, clierr.CodeHelperCannotStore, ce.Code)
		cfg, lerr := config.Load(config.FilePath(dir))
		require.NoError(t, lerr)
		assert.False(t, cfg.HasProfile("prod"), "a refused login creates no profile")
		if hadDefault {
			assert.Equal(t, "existing", cfg.DefaultProfile)
		} else {
			assert.Empty(t, cfg.DefaultProfile)
		}
	}
}

// TestLoginDefaultSetByAFailedLastWriteIsReportedAndNotApplied asserts that a
// login whose last write fails still succeeds (the credential is stored),
// reports "madeDefault": false with a warning that names auth set-default-profile,
// and leaves the default on disk as it was.
func TestLoginDefaultSetByAFailedLastWriteIsReportedAndNotApplied(t *testing.T) {
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "existing", "https://existing.ex", "", true)
	restore := config.SetPersistWriteHookForTest(func(step string) error {
		if step == "resume" {
			return errors.New("disk full")
		}
		return nil
	})
	defer restore()
	data, warnings, err := loginWithDefault(t, newPlainLoginCmd(dir, store), "https://r.ex", "prod")
	require.NoError(t, err)
	assert.Equal(t, false, data["madeDefault"])
	assert.Equal(t, "existing", data["defaultProfile"])
	assert.Contains(t, strings.Join(warnings, "\n"), "--default was not applied because the config file could not be written")
	assert.Contains(t, strings.Join(warnings, "\n"), "auth set-default-profile 'prod'")
	cfg, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Equal(t, "existing", cfg.DefaultProfile)
}

// TestLoginDefaultOnALoginThatFailsAfterTheEntryWriteLeavesTheDefaultAlone
// asserts that a failure after the entry's first write (the store refuses the
// credential) never leaves the new entry as the default: the default is set in
// the last write only, and a rollback does not restore it.
func TestLoginDefaultOnALoginThatFailsAfterTheEntryWriteLeavesTheDefaultAlone(t *testing.T) {
	t.Parallel()
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "existing", "https://existing.ex", "", true)
	seedServer(t, dir, "prod", "https://r.ex", "", false)
	cmd := &loginCmd{dir: dir, newStore: func(string, string) (config.CredStore, string, error) {
		return cmdtest.SetErrStore{CredStore: store, SetErr: errors.New("keychain refused")}, "", nil
	}}
	in := cmdtest.Input{Flag: map[string]bool{"token-stdin": true, "default": true}, Pos: []string{"prod"}}
	_, err := cmd.Execute(t.Context(), in, cmdtest.StdinPrompter("id:secret\n"))
	require.Error(t, err)
	cfg, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Equal(t, "existing", cfg.DefaultProfile)
}
