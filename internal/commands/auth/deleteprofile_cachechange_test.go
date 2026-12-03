package auth

import (
	"os"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// raceDir is a directory declared decl whose profile prod, at url, holds
// alice's credential, stored by a login.
func raceDir(t *testing.T, url, decl, pin string, login func(*config.PersistLoginInput)) string {
	t.Helper()
	t.Setenv(config.EnvCredentialStore, "")
	keyring.MockInit()
	config.ResetKeyringUsableCacheForTest(t)
	dir := t.TempDir()
	cfg := &config.Config{CredentialStore: decl, DefaultProfile: "prod", Profiles: map[string]config.Server{"prod": {URL: url}}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	if pin != "" {
		require.NoError(t, config.WritePin(dir, pin))
	}
	_, err := loginProd(t, dir, url, "alice", login)
	require.NoError(t, err)
	return dir
}

// loginProd is `rancher auth login prod` as user through the login
// primitive.
func loginProd(t *testing.T, dir, url, user string, change func(*config.PersistLoginInput)) (config.PersistLoginOutcome, error) {
	t.Helper()
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	in := config.PersistLoginInput{
		Name: "prod", CanonicalURL: url, Bearer: user, Provenance: clierr.ProvenanceDerived,
		ObservedDeclaration: cfg.CredentialStore,
		OpenStore:           config.OpenResolvedStore,
	}
	if change != nil {
		change(&in)
	}
	return config.PersistLoginCredential(t.Context(), dir, in)
}

// swapFile replaces path with a directory, which no read parses and no
// atomic rename can replace, and returns the undo that puts the file back
// as it was when it was swapped.
func swapFile(t *testing.T, path string) (restore func()) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Mkdir(path, 0o700))
	return func() {
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.WriteFile(path, data, 0o600))
	}
}

// TestADeleteProfileRacingACacheWriterLeavesNoRecordValid asserts the window
// `auth delete-profile` leaves across its purge: a kubectl call that read the
// credential before the delete writes its record after the purge, and the
// write that would remove the profile fails, as it does for a process killed
// before it. The profile stays behind with no credential; once another config
// write puts the binding stamp back in step, the record must still not be
// valid for it.
func TestADeleteProfileRacingACacheWriterLeavesNoRecordValid(t *testing.T) {
	m := testrancher.NewMadeFrom()
	t.Cleanup(m.Close)
	dir := raceDir(t, m.URL, "file", "", nil)
	// A record of prod's own credential, in another slot (the name
	// prod-local identifies prod for the cluster local). The purge then has a
	// record in prod's delete scope to remove: it writes the cache file and
	// the moment after it can be seen.
	_, err := cmdtest.Kubectl(t, dir, m.URL, "prod-local")
	require.NoError(t, err)

	race := cmdtest.NewRace(t)
	m.During(race.Hold)
	race.Start(t, dir, m.URL, "prod")
	race.WaitHeld(t)

	var deleted, purged atomic.Bool
	var restoreConfig func()
	restore := config.SetAfterWriteHookForTest(func(what string) {
		switch {
		case what == "credentials.yaml":
			deleted.Store(true)
		case what == "token-cache.yaml" && deleted.Load() && !purged.Swap(true):
			// The purge holds the cache lock here: the writer is let go,
			// and writes its record once the purge is done.
			race.Release()
			restoreConfig = swapFile(t, config.FilePath(dir))
		}
	})
	_, err = runDeleteProfile(t, dir, "prod")
	race.Wait(t)
	restore()
	require.Error(t, err, "the write that removes the profile failed")
	require.True(t, purged.Load())
	restoreConfig()
	_, gerr := config.NewFileStore(dir).GetToken(config.ServerRef{Name: "prod", URL: m.URL})
	require.ErrorIs(t, gerr, config.ErrNoToken, "prod's credential is gone")
	// The next config write that stamps puts the directory's two halves
	// back in step, as any login of another profile would.
	seedServer(t, dir, "staging", "https://staging.example.com", "", false)

	tok, _ := cmdtest.Kubectl(t, dir, m.URL, "prod")
	assert.NotEqual(t, testrancher.MadeFromToken("alice"), tok,
		"with the profile left behind, a kubectl call for prod is never served alice's token")
}
