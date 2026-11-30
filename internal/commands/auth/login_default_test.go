package auth

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
// the case where the login succeeds with a warning: nothing is stored, a new entry never becomes the
// default, the result says "default": false with a warning
// that --default was not applied, and an existing default stays.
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
		data, warnings, err := loginWithDefault(t, cmd, "https://r.ex", "prod")
		require.NoError(t, err)
		assert.Equal(t, false, data["default"])
		assert.Contains(t, strings.Join(warnings, "\n"), "--default was not applied because nothing was stored")
		cfg, lerr := config.Load(config.FilePath(dir))
		require.NoError(t, lerr)
		if hadDefault {
			assert.Equal(t, "existing", cfg.CurrentServer)
			assert.Equal(t, "existing", data["currentServer"], "the result names the default as it stands")
		} else {
			assert.Empty(t, cfg.CurrentServer, "a new entry never becomes the default")
		}
	}
}

// TestLoginDefaultSetByAFailedLastWriteIsReportedAndNotApplied asserts that a
// login whose last write fails still succeeds (the credential is stored),
// reports "default": false with a warning that names auth set-default-profile,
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
	assert.Equal(t, false, data["default"])
	assert.Equal(t, "existing", data["currentServer"])
	assert.Contains(t, strings.Join(warnings, "\n"), "--default was not applied because the config file could not be written")
	assert.Contains(t, strings.Join(warnings, "\n"), "auth set-default-profile 'prod'")
	cfg, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Equal(t, "existing", cfg.CurrentServer)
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
	assert.Equal(t, "existing", cfg.CurrentServer)
}
