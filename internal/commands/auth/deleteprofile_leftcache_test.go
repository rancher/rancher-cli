package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/remedytest"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

const leftCacheServer = "https://acme.ex"

// leftCacheEntries is a directory whose entry (a profile or a kubectl login,
// recording user-a) and profile beta are at leftCacheServer, with an
// empty-list server record under each key of emptyAt and one record bound to
// beta's own credential.
func leftCacheEntries(t *testing.T, entry string, emptyAt ...string) (string, config.CredStore) {
	t.Helper()
	target := config.Server{URL: leftCacheServer, User: config.UserByID("user-a")}
	profiles := map[string]config.Server{"beta": {URL: leftCacheServer}}
	logins := map[string]config.Server{}
	if config.IsExecLoginEntryName(entry) {
		target.Provenance = clierr.ProvenanceExecLogin
		logins[entry] = target
	} else {
		profiles[entry] = target
	}
	dir := entriesDir(t, false, profiles, logins)
	store := config.NewFileStore(dir)
	canon := config.CanonicalDir(dir)
	for i, key := range emptyAt {
		cluster := "c-" + string(rune('1'+i))
		require.NoError(t, store.SetCachedCred(key, "tok-"+key, time.Time{}, "kubeuser", "acme.ex", cluster, config.CacheBindingForTest(canon, "", "")))
	}
	require.NoError(t, store.SetCachedCred("beta-own", "tok-beta", time.Time{}, "kubeuser", "acme.ex", "c-9", config.CacheBindingForTest(canon, "beta", "")))
	return dir, store
}

// ownerRecord stores a record of a call that had a user id and no entry,
// made while no entry at the server recorded one: an owner record no entry
// lists.
func ownerRecord(t *testing.T, store config.CredStore, dir, key, user string) {
	t.Helper()
	binding := config.CacheBindingForSeedOf(config.CanonicalDir(dir), &config.Config{}, "", leftCacheServer, "c-5", user, "")
	require.NoError(t, store.SetCachedCred(key, "tok-"+key, time.Time{}, "kubeuser", "acme.ex", "c-5", binding))
}

func leftCacheKeys(t *testing.T, res runtime.Result) []string {
	t.Helper()
	data, ok := res.Data.(map[string]any)
	require.True(t, ok)
	keys, ok := data["leftCache"].([]string)
	require.True(t, ok, "the result carries leftCache, never null")
	return keys
}

// TestDeleteProfileListsTheCacheRecordsItLeft asserts, for each kind of
// entry, the result and text of a removal: leftCache lists the key of every
// unexpired record at the entry's server that no entry owns and the command
// does not delete, and the text line gives the whole command for one record,
// and the count, auth list-tokens and auth delete-token <name> for more. A
// record bound to another profile is not listed. A record the command
// deletes (one bound to the entry, or an owner record of the entry's user) is
// in deletedCache and never in leftCache; an owner record of another user is
// listed. With none left the list is empty and the line is absent.
func TestDeleteProfileListsTheCacheRecordsItLeft(t *testing.T) {
	for _, kind := range removalKinds {
		t.Run(kind.name+", two records", func(t *testing.T) {
			dir, _ := leftCacheEntries(t, kind.entry, "one", "two")
			res, err := removeLocally(t, dir, kind.entry)
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{"one", "two"}, leftCacheKeys(t, res))
			text := clierr.ExpandRemedies(res.Text, "")
			assert.Contains(t, text, "left 2 exec-credential cache records")
			assert.Contains(t, text, "rancher auth list-tokens")
			assert.Contains(t, text, "rancher auth delete-token <name>")
			assert.NotContains(t, text, "--all")
			assert.True(t, strings.HasSuffix(text, "\n"), "the line ends the text once")
			assert.NotContains(t, text, "\n\n")
		})
		t.Run(kind.name+", one record", func(t *testing.T) {
			dir, _ := leftCacheEntries(t, kind.entry, "one")
			res, err := removeLocally(t, dir, kind.entry)
			require.NoError(t, err)
			assert.Equal(t, []string{"one"}, leftCacheKeys(t, res))
			text := clierr.ExpandRemedies(res.Text, "")
			assert.Contains(t, text, "left 1 exec-credential cache record ")
			assert.Contains(t, text, "rancher auth delete-token 'one'")
		})
		t.Run(kind.name+", none", func(t *testing.T) {
			dir, _ := leftCacheEntries(t, kind.entry)
			res, err := removeLocally(t, dir, kind.entry)
			require.NoError(t, err)
			assert.Equal(t, []string{}, leftCacheKeys(t, res))
			assert.NotContains(t, res.Text, "exec-credential cache record")
		})
		t.Run(kind.name+", a record the command deletes", func(t *testing.T) {
			dir, store := leftCacheEntries(t, kind.entry, "one")
			require.NoError(t, store.SetCachedCred("own", "tok-own", time.Time{}, "kubeuser", "acme.ex", "c-4", config.CacheBindingForTest(config.CanonicalDir(dir), kind.entry, "")))
			ownerRecord(t, store, dir, "owned", "user-a")
			ownerRecord(t, store, dir, "foreign", "user-z")
			res, err := removeLocally(t, dir, kind.entry)
			require.NoError(t, err)
			deleted := res.Data.(map[string]any)["deletedCache"].([]string)
			assert.Contains(t, deleted, "own")
			assert.Contains(t, deleted, "owned", "an owner record of the entry's user is deleted")
			assert.ElementsMatch(t, []string{"one", "foreign"}, leftCacheKeys(t, res), "a record the command deletes is never listed")
		})
	}
}

// TestDeleteProfileDoesNotListARecordOfAnotherKubectlLogin asserts that a
// server-wide record that lists another kubectl login, made while only that
// login was at the server, is neither deleted nor listed by the removal of a
// kubectl login.
func TestDeleteProfileDoesNotListARecordOfAnotherKubectlLogin(t *testing.T) {
	const target, other = config.ExecLoginPrefix + "acme.ex", config.ExecLoginPrefix + "acme.ex-other"
	dir := entriesDir(t, true, nil, map[string]config.Server{target: kubectlLogin(leftCacheServer, "user-a"), other: kubectlLogin(leftCacheServer, "user-b")})
	onlyOther := &config.Config{TokenReuse: true, PluginLogins: map[string]config.Server{other: kubectlLogin(leftCacheServer, "user-b")}}
	binding := config.CacheBindingForServer(config.CanonicalDir(dir), onlyOther, leftCacheServer, false)
	store := config.NewFileStore(dir)
	require.NoError(t, store.SetCachedCred("others", "tok-others", time.Time{}, "kubeuser", "acme.ex", "c-3", binding))
	require.NoError(t, store.SetCachedCred("unowned", "tok-unowned", time.Time{}, "kubeuser", "acme.ex", "c-4", config.CacheBindingForTest(config.CanonicalDir(dir), "", "")))

	res, err := removeLocally(t, dir, target)
	require.NoError(t, err)
	assert.Equal(t, []string{"unowned"}, leftCacheKeys(t, res), "the record of the other kubectl login is not the command's to list")
	assert.Empty(t, res.Data.(map[string]any)["deletedCache"], "and not its to delete")
}

// TestAStoppedRemovalCarriesLeftCacheInItsDetails asserts that the details of
// the errors that stop a removal (the failure of the local delete, a stop
// after it and a stop during the revokes) list the cache records the command
// left, and that their text lines name them, for each kind of entry.
func TestAStoppedRemovalCarriesLeftCacheInItsDetails(t *testing.T) {
	detailsOf := func(t *testing.T, err error) DeleteProfileFailure {
		t.Helper()
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		details, ok := ce.Details.(DeleteProfileFailure)
		require.True(t, ok, "%T", ce.Details)
		return details
	}
	for _, kind := range removalKinds {
		for name, delete := range map[string]func(context.Context, string, config.ServerRef, string) ([]string, []string, error){
			"the delete fails": func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
				return nil, nil, errors.New("boom")
			},
			"a stop after the local delete": func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
				return nil, nil, fmt.Errorf("records lock: %w", context.Canceled)
			},
		} {
			t.Run(kind.name+": "+name, func(t *testing.T) {
				dir, _ := leftCacheEntries(t, kind.entry, "one")
				cmd := NewDeleteProfile(dir).(*deleteProfileCmd)
				cmd.delete = delete
				_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{kind.entry}}, ui.Discard())
				details := detailsOf(t, err)
				assert.Equal(t, []string{"one"}, details.LeftCache)
				assert.Contains(t, remedytest.DetailTexts(details.TextDetails()), "cached kubectl credentials left: one")
			})
		}
		t.Run(kind.name+": a stop during the revokes", func(t *testing.T) {
			r := newDeleteProfileDirFor(t, kind.entry)
			left := "left@" + config.CanonicalServerIdentity(r.url) + "/c-2"
			require.NoError(t, config.NewFileStore(r.dir).SetCachedCred(left, "tok", time.Time{}, "left", config.CanonicalServerIdentity(r.url), "c-2",
				config.CacheBindingForTest(config.CanonicalDir(r.dir), "", "")))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.during(cancel)
			_, err := r.command().Execute(ctx, cmdtest.Input{Pos: []string{kind.entry}}, ui.Discard())
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeInterrupted, ce.Code)
			details := detailsOf(t, err)
			assert.Equal(t, []string{left}, details.LeftCache)
			assert.Contains(t, strings.Join(remedytest.DetailTexts(details.TextDetails()), "\n"), left)
		})
	}
}
