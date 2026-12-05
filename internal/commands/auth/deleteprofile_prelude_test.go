package auth

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// deleteProfileRun runs auth delete-profile on prod.
func deleteProfileRun(t *testing.T, dir string) ([]string, error) {
	t.Helper()
	res, err := runDeleteProfile(t, dir, "prod")
	return res.Warnings, err
}

// TestDeleteProfileFinishesTheStoreChangeFirst asserts auth delete-profile
// runs the prelude after its own validation and before its first write, with
// the rows every credential command shares.
func TestDeleteProfileFinishesTheStoreChangeFirst(t *testing.T) {
	cmdtest.RunPreludeRows(t, deleteProfileRun)
}

// TestDeleteProfileValidatesBeforeThePrelude asserts a delete-profile that
// fails its own validation - an unknown profile, the name of a kubectl login,
// a store variable that disagrees with the declaration - replays nothing and
// is not stopped by a record that cannot be read.
func TestDeleteProfileValidatesBeforeThePrelude(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  string
		arg  string
	}{
		{"a store variable against the declaration", "keychain", "prod"},
		{"an unknown profile", "", "typo"},
		{"the name of a kubectl login", "", "exec-login-prod.ex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := cmdtest.PreludeDir(t)
			cmdtest.WriteChangeRecord(t, dir, true, cmdtest.ChangeStep{Kind: "pin", Target: "file"})
			t.Setenv(config.EnvCredentialStore, tc.env)
			_, err := runDeleteProfile(t, dir, tc.arg)
			require.Error(t, err)
			assert.FileExists(t, config.TransitionPath(dir), "the change is still there")
			assert.Empty(t, config.ReadPin(dir), "and none of it ran")
		})
	}
}

// TestDeleteProfileWithNoChangeRecordTakesNoTransitionLock asserts what the
// prelude costs on a directory with no change: one stat of the record's path
// and no lock beyond the ones delete-profile already took. It loads the
// config a second time in its last span, which removes the profile after the
// revokes, and stats the identity directory once more and reads
// credentials.yaml once more, for the identity record and the file version it
// checks before any revoke or delete. Each config load and each
// credentials.yaml read parses the file once for its version.
// The cache hold reads each of the two cache files once.
func TestDeleteProfileWithNoChangeRecordTakesNoTransitionLock(t *testing.T) {
	dir := cmdtest.PreludeDir(t)
	c := cmdtest.CountOperations(t, func() {
		_, err := deleteProfileRun(t, dir)
		require.NoError(t, err)
	})
	assert.Zero(t, c.TransitionLocks)
	assert.Equal(t, map[string]int{"configload": 2, "credentialsread": 3, "dirstat": 2, "manifeststat": 2, "versionread": 5, "tokencacheread": 1, "notinuseread": 1}, c.Ops)
	assert.Zero(t, c.Keychain)
}

// TestADeleteProfileWhoseLastWriteFailsCarriesThePreludesNotices asserts the
// notices of the work the prelude did ride on the error of delete-profile's
// last write, the one that removes the profile, beside the delete's own.
func TestADeleteProfileWhoseLastWriteFailsCarriesThePreludesNotices(t *testing.T) {
	dir := cmdtest.PreludeDir(t)
	gone := config.ServerRef{Name: "gone", URL: "https://gone.ex"}
	require.NoError(t, config.NewFileStore(dir).SetToken(gone, "gone-new"))
	cmdtest.WriteChangeRecord(t, dir, true, cmdtest.ChangeStep{Kind: "delete", Entry: "gone", Source: "file", Token: "gone-old"})
	t.Cleanup(config.SetPersistWriteHookForTest(func(step string) error {
		if step == "remove" {
			return errors.New("the config directory is full")
		}
		return nil
	}))
	_, err := deleteProfileRun(t, dir)
	require.ErrorContains(t, err, "the config directory is full")
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Contains(t, strings.Join(ce.Warnings(), "\n"), "was replaced since the change started; it was left alone")
}
