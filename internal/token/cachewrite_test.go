package token

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

// The tests in this file assert where an exec-credential cache record's
// binding comes from and what refuses a write under it.

// newMadeFrom starts a testrancher.MadeFrom for the test and closes it
// when the test ends.
func newMadeFrom(t *testing.T) *testrancher.MadeFrom {
	t.Helper()
	m := testrancher.NewMadeFrom()
	t.Cleanup(m.Close)
	return m
}

// writeEntries replaces dir's config with these entries, declared file.
func writeEntries(t *testing.T, dir string, reuse bool, servers map[string]config.Server) {
	t.Helper()
	cfg := withEntries(&config.Config{CredentialStore: "file", TokenReuse: reuse}, servers)
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
}

// diskRecord is what a cache record in token-cache.yaml is bound to.
type diskRecord struct {
	Kind          string       `json:"kind,omitempty"`
	Identified    string       `json:"identified,omitempty"`
	Entry         string       `json:"entry,omitempty"`
	BindingID     string       `json:"bindingId,omitempty"`
	Entries       *[]diskEntry `json:"entries,omitempty"`
	CurrentServer *string      `json:"currentServer,omitempty"`
	TokenReuse    *bool        `json:"tokenReuse,omitempty"`
}

// diskEntry is one entry of a record's list, with its cache binding id.
type diskEntry struct {
	Name      string `json:"name"`
	BindingID string `json:"bindingId,omitempty"`
}

// recordUnder writes a record under b in a scratch directory and returns
// what token-cache.yaml then holds for it, or the write's refusal.
func recordUnder(t *testing.T, b config.CacheBinding) (diskRecord, error) {
	t.Helper()
	scratch := t.TempDir()
	if err := config.NewFileStore(scratch).SetCachedCred("k", "tok", time.Now().Add(time.Hour), "n", "https://r.ex", "c", b); err != nil {
		return diskRecord{}, err
	}
	raw, err := os.ReadFile(filepath.Join(scratch, "token-cache.yaml"))
	require.NoError(t, err)
	var m map[string]diskRecord
	require.NoError(t, yaml.Unmarshal(raw, &m))
	return m["k"], nil
}

// TestEveryRecordIsBoundToWhatItsLookupRead asserts where each site that
// produces a cache record's binding takes it from, from one load: a call
// whose --name identifies an entry and reads its own credential binds the
// record to that entry alone; one that identifies an entry that holds
// nothing binds it to that entry and the token-reuse setting; one that
// identifies none binds it, whichever entry answered or none, exactly to
// every plugin login entry for the URL and to the setting, and to no current
// server. Each entry carries the id that load showed, and an entry paused
// there hands on a binding every write refuses, naming the entry.
func TestEveryRecordIsBoundToWhatItsLookupRead(t *testing.T) {
	m := newMadeFrom(t)
	for _, paused := range []string{"", config.PauseLocked} {
		t.Run("paused="+paused, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv(config.EnvCredentialStore, "")
			// exec-login-a-guess holds nothing; exec-login-prod holds the
			// credential once the test stores it. Both are plugin logins, with
			// token reuse on, and the default names exec-login-prod, which no
			// record is bound to.
			plugin := func(id string) config.Server {
				return config.Server{URL: m.URL, Provenance: clierr.ProvenanceExecLogin, CacheBindingID: id, CacheWritesPaused: paused}
			}
			writeEntries(t, dir, true, map[string]config.Server{"exec-login-a-guess": plugin("guess-id"), "exec-login-prod": plugin("exec-login-prod-id")})
			cfg, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			cfg.DefaultProfile = "exec-login-prod"
			require.NoError(t, cfg.Write())
			store := config.NewFileStore(dir)
			cmd := tokenCmd{dir: dir, store: store, anchor: anchorFor(dir)}
			unnamed := diskRecord{
				Kind:          "server",
				Entries:       &[]diskEntry{{Name: "exec-login-a-guess", BindingID: "guess-id"}, {Name: "exec-login-prod", BindingID: "exec-login-prod-id"}},
				CurrentServer: new(""), TokenReuse: new(true),
			}
			check := func(t *testing.T, b config.CacheBinding, want diskRecord, pausedEntry string) {
				t.Helper()
				got, werr := recordUnder(t, b)
				if paused != "" {
					var pe *config.CacheWritesPausedError
					require.ErrorAs(t, werr, &pe)
					assert.Equal(t, pausedEntry, pe.Entry, "the refusal names the paused entry")
					return
				}
				require.NoError(t, werr)
				assert.Equal(t, want, got)
			}

			// Nothing stored, nothing identified: every plugin login entry for
			// the URL.
			_, _, b, err := cmd.storedCredToken(t.Context(), clientsOver(m.Client()), m.URL, "", "", false, ui.Discard())
			require.ErrorIs(t, err, errNoStoredCredential)
			check(t, b, unnamed, "exec-login-a-guess")

			// Nothing stored, prod identified: prod and the setting.
			_, _, b, err = cmd.storedCredToken(t.Context(), clientsOver(m.Client()), m.URL, "", "exec-login-prod", false, ui.Discard())
			require.ErrorIs(t, err, errNoStoredCredential)
			check(t, b, diskRecord{
				Kind: "identifiedEntry", Identified: "exec-login-prod", Entry: "exec-login-prod", BindingID: "exec-login-prod-id",
				Entries: &[]diskEntry{{Name: "exec-login-a-guess", BindingID: "guess-id"}, {Name: "exec-login-prod", BindingID: "exec-login-prod-id"}}, TokenReuse: new(true),
			}, "exec-login-prod")

			require.NoError(t, store.SetToken(config.ServerRef{Name: "exec-login-prod", URL: m.URL}, "alice"))

			// Two plugin login entries: the unnamed call signs in, whichever
			// holds a credential.
			_, _, b, err = cmd.storedCredToken(t.Context(), clientsOver(m.Client()), m.URL, "", "", false, ui.Discard())
			require.ErrorIs(t, err, errNoStoredCredential)
			check(t, b, unnamed, "exec-login-a-guess")

			// With prod the only plugin login entry its credential answers
			// the unnamed call: that one entry.
			writeEntries(t, dir, true, map[string]config.Server{"exec-login-prod": plugin("exec-login-prod-id")})
			tok, _, b, err := cmd.storedCredToken(t.Context(), clientsOver(m.Client()), m.URL, "", "", false, ui.Discard())
			require.NoError(t, err)
			assert.Equal(t, b, tok.binding, "the token carries the binding it was made under")
			check(t, b, diskRecord{
				Kind:          "server",
				Entries:       &[]diskEntry{{Name: "exec-login-prod", BindingID: "exec-login-prod-id"}},
				CurrentServer: new(""), TokenReuse: new(true),
			}, "exec-login-prod")

			// prod's own credential answers the call that identifies it:
			// prod alone.
			tok, _, b, err = cmd.storedCredToken(t.Context(), clientsOver(m.Client()), m.URL, "", "exec-login-prod", false, ui.Discard())
			require.NoError(t, err)
			assert.Equal(t, b, tok.binding, "the token carries the binding it was made under")
			check(t, b, diskRecord{Kind: "ownCredential", Identified: "exec-login-prod", Entry: "exec-login-prod", BindingID: "exec-login-prod-id", TokenReuse: new(true)}, "exec-login-prod")
		})
	}
}

// TestThePluginLoginsRecordsAreBoundToWhatItsLookupRead asserts the plugin
// lane's two sites for a call that identifies no entry: the plugin-created
// login binds its record to the entries its lookup read under the
// plugin-login lock, with the entry it created added under the id its last
// write wrote; a waiter that finds another process's login already stored
// takes the binding from its own read, which shows that entry's pause.
func TestThePluginLoginsRecordsAreBoundToWhatItsLookupRead(t *testing.T) {
	t.Run("the plugin-created login", func(t *testing.T) {
		x := newPluginFixture(t, true, testrancher.Options{})
		tok, _, err := x.command(x.store).pluginLogin(t.Context(), x.command(x.store).pluginInput(x.url, x.url, "", "c-test", clientsOver(x.client()),
			runParams{Name: "n", AuthProvider: "localProvider"}), localPrompter())
		require.NoError(t, err)
		entry, ok := x.entry(t)
		require.True(t, ok)
		got, err := recordUnder(t, tok.binding)
		require.NoError(t, err)
		assert.Equal(t, diskRecord{
			Kind:          "server",
			Entries:       &[]diskEntry{{Name: x.entryName(), BindingID: entry.CacheBindingID}},
			CurrentServer: new(""), TokenReuse: new(true),
		}, got)
	})

	t.Run("a waiter that finds the login stored", func(t *testing.T) {
		x := newPluginFixture(t, true, testrancher.Options{})
		_, err := x.getToken(t, "c-test", "n", localPrompter())
		require.NoError(t, err)
		// Another process's cache writes for the entry are paused now.
		cfg, lerr := config.Load(config.FilePath(x.dir))
		require.NoError(t, lerr)
		e := cfg.Entry(x.entryName())
		e.CacheWritesPaused = config.PauseLocked
		setEntry(cfg, x.entryName(), e)
		require.NoError(t, cfg.Write())

		tok, _, err := x.command(x.store).pluginLogin(t.Context(), x.command(x.store).pluginInput(x.url, x.url, "", "c-test", clientsOver(x.client()),
			runParams{Name: "n", AuthProvider: "localProvider"}), ui.Discard())
		require.NoError(t, err)
		assert.Equal(t, x.entryName(), tok.binding.PausedEntry(), "from the waiter's own read, which shows the pause")
		_, werr := recordUnder(t, tok.binding)
		require.ErrorIs(t, werr, config.ErrCacheWritesPaused)
	})
}

// pausedPlugin is a file-store directory whose entry prod, at url, holds
// alice's credential with its cache writes paused as a change that did
// not clear them leaves them.
func pausedPlugin(t *testing.T, url string) string {
	t.Helper()
	t.Setenv(config.EnvCredentialStore, "")
	t.Setenv(config.EnvConfigNoLock, "")
	dir := t.TempDir()
	writeEntries(t, dir, false, map[string]config.Server{
		"prod": {URL: url, CacheBindingID: "prod-id", CacheWritesPaused: config.PauseLocked},
	})
	require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "prod", URL: url}, "alice"))
	return dir
}

// pausedOnDisk reports whether prod's cache writes are paused in
// config.yaml.
func pausedOnDisk(t *testing.T, dir string) bool {
	t.Helper()
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	return cfg.Entry("prod").Paused()
}

// TestAMissOnAPausedEntryResumesWhatNobodyCleared asserts the exec
// plugin's side of a pause: its own record is never written, since its
// credential was read before any lock; with the config lock free and
// nothing left that could move readers it clears the pause, so the next
// call caches; with the lock held, without the flock, or with a pin step
// left that would move readers, it leaves the pause and says the change
// has not finished. The credential is returned every time.
func TestAMissOnAPausedEntryResumesWhatNobodyCleared(t *testing.T) {
	m := newMadeFrom(t)
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, dir string)
		resumed bool
		// status says the notice points at config status, which names
		// what holds the pause.
		status bool
	}{
		{name: "the lock is free", resumed: true},
		{name: "a delete step for the entry is left", resumed: true, setup: func(t *testing.T, dir string) {
			t.Helper()
			seedUnfinishedDelete(t, dir, "prod")
		}},
		{name: "another process holds the lock", setup: func(t *testing.T, dir string) {
			t.Helper()
			other := flock.New(config.LockPath(dir))
			ok, err := other.TryLock()
			require.NoError(t, err)
			require.True(t, ok)
			t.Cleanup(func() { _ = other.Unlock() })
		}},
		{name: "the lock is skipped", setup: func(t *testing.T, _ string) {
			t.Helper()
			t.Setenv(config.EnvConfigNoLock, "1")
		}},
		{name: "a pin step would move readers", status: true, setup: func(t *testing.T, dir string) {
			t.Helper()
			seedChange(t, dir, `[{kind: pin, target: keychain}]`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := pausedPlugin(t, m.URL)
			if tc.setup != nil {
				tc.setup(t, dir)
			}
			var notices bytes.Buffer
			p := ui.New(&notices, strings.NewReader(""), true, false)
			tok, err := kubectl(t, dir, m.URL, p, nil)
			require.NoError(t, err)
			assert.Equal(t, testrancher.MadeFromToken("alice"), tok, "the credential is returned")
			assert.Empty(t, served(t, dir, m.URL), "and no record was written for it")
			assert.Equal(t, !tc.resumed, pausedOnDisk(t, dir))
			if tc.resumed {
				assert.NotContains(t, notices.String(), "not caching")
				_, err = kubectl(t, dir, m.URL, ui.Discard(), nil)
				require.NoError(t, err)
				assert.Equal(t, testrancher.MadeFromToken("alice"), served(t, dir, m.URL), "the next call caches")
				return
			}
			assert.Contains(t, notices.String(), "not caching: a credential change for prod has not finished")
			assert.Equal(t, tc.status, strings.Contains(notices.String(), "(see `"+clierr.Rancher+" config status`)"))
		})
	}
}

// TestAPausedMissNeverWaitsOnTheCacheLock asserts the lock order on a
// paused miss: the refusal comes before the token-cache lock, so the
// config lock the resume tries is never taken while that one is held,
// and a cache lock another process holds does not delay the call.
func TestAPausedMissNeverWaitsOnTheCacheLock(t *testing.T) {
	m := newMadeFrom(t)
	dir := pausedPlugin(t, m.URL)
	other := flock.New(filepath.Join(dir, "token-cache.lock"))
	ok, err := other.TryLock()
	require.NoError(t, err)
	require.True(t, ok)
	t.Cleanup(func() { _ = other.Unlock() })

	start := time.Now()
	_, err = kubectl(t, dir, m.URL, ui.Discard(), nil)
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 5*time.Second, "the call never waited for the cache lock")
	assert.False(t, pausedOnDisk(t, dir), "and it resumed the entry")
}

// TestThePluginLoginsOwnRecordWaitsForItsLastWrite asserts that the record
// the kubectl login writes for the token it made is bound to its
// entry as the login's last write left it: when that write failed, the
// entry is still paused, the record is refused like any other, and the
// same call's resume clears the pause for the next one.
func TestThePluginLoginsOwnRecordWaitsForItsLastWrite(t *testing.T) {
	x := newPluginFixture(t, true, testrancher.Options{})
	failed := false
	restore := config.SetPersistWriteHookForTest(func(step string) error {
		if step == "resume" && !failed {
			failed = true
			return errors.New("config directory is full")
		}
		return nil
	})
	var notices bytes.Buffer
	res, err := x.getToken(t, "c-test", "n", ui.New(&notices, newLineReader("e2e-user", "e2e-pass"), false, true))
	restore()
	require.NoError(t, err)
	assert.Contains(t, strings.Join(res.Warnings, "\n"), "stay paused", "the login says its last write failed")
	cmd := tokenCmd{dir: x.dir, store: x.store, anchor: anchorFor(x.dir)}
	_, _, _, hit, _, _ := cmd.probeFlagCache("n", x.url, "c-test", "", "", ui.Discard())
	assert.False(t, hit, "the login's own record was not written while its entry was paused")
	entry, ok := x.entry(t)
	require.True(t, ok)
	assert.False(t, entry.Paused(), "the same call's resume cleared it")
}
