package auth

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestADeleteProfilePausesInItsFirstWriteAndResumesTheOthersInItsLast asserts
// delete-profile's writes: its first advances the profile's id and pauses it
// with the credential still there, a failure of the write that removes the
// profile leaves it paused, and that write resumes every other profile a
// resumer may.
func TestADeleteProfilePausesInItsFirstWriteAndResumesTheOthersInItsLast(t *testing.T) {
	seed := func(t *testing.T) string {
		t.Helper()
		dir, _ := seedDeleteProfile(t, "acme", []string{"acme", "other"})
		cfg, err := config.Load(config.FilePath(dir))
		require.NoError(t, err)
		o := cfg.Entry("other")
		o.CacheWritesPaused = config.PauseLocked
		cmdtest.SetEntry(cfg, "other", o)
		require.NoError(t, cfg.Write())
		return dir
	}
	t.Run("the first write fails", func(t *testing.T) {
		dir := seed(t)
		t.Cleanup(config.SetPersistWriteHookForTest(func(step string) error {
			if step == "cachebinding" {
				return errors.New("config directory is full")
			}
			return nil
		}))
		_, err := runDeleteProfile(t, dir, "acme")
		require.ErrorContains(t, err, "config directory is full")
		tok, gerr := config.NewFileStore(dir).GetToken(config.ServerRef{Name: "acme"})
		require.NoError(t, gerr)
		assert.Equal(t, "id:sec", tok, "nothing was deleted")
		cfg, lerr := config.Load(config.FilePath(dir))
		require.NoError(t, lerr)
		assert.False(t, cfg.Entry("acme").Paused())
	})
	t.Run("the write that removes the profile fails", func(t *testing.T) {
		dir := seed(t)
		var atFirst string
		t.Cleanup(config.SetPersistWriteHookForTest(func(step string) error {
			if step == "cachebinding" {
				tok, _ := config.NewFileStore(dir).GetToken(config.ServerRef{Name: "acme"})
				atFirst = tok
			}
			if step == "remove" {
				return errors.New("config directory is full")
			}
			return nil
		}))
		_, err := runDeleteProfile(t, dir, "acme")
		require.ErrorContains(t, err, "config directory is full")
		assert.Equal(t, "id:sec", atFirst, "the first write lands while the credential is still there")
		cfg, lerr := config.Load(config.FilePath(dir))
		require.NoError(t, lerr)
		assert.Equal(t, config.PauseLocked, cfg.Entry("acme").CacheWritesPaused, "the profile left behind stays paused")
	})
	t.Run("success", func(t *testing.T) {
		dir := seed(t)
		_, err := runDeleteProfile(t, dir, "acme")
		require.NoError(t, err)
		cfg, lerr := config.Load(config.FilePath(dir))
		require.NoError(t, lerr)
		_, present := cfg.LookupEntry("acme")
		assert.False(t, present)
		assert.False(t, cfg.Entry("other").Paused(), "the last write resumes the other profiles")
	})
}
