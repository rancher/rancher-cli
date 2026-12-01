package token

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// itemOf is the planned item of the token cred holds, which a test then reads
// the entry and the trust of.
func itemOf(t *testing.T, d *Deletion, cred LoginCredential) *revocationItem {
	t.Helper()
	for _, it := range d.items {
		if it.ref != nil && it.ref.Name == cred.Ref.Name {
			return it
		}
	}
	require.Failf(t, "not planned", "no item for %s", cred.Ref.Name)
	return nil
}

// notPlanned asserts that the delete selected no record of the token.
func notPlanned(t *testing.T, d *Deletion, cred LoginCredential) {
	t.Helper()
	for _, it := range d.items {
		assert.False(t, it.ref != nil && it.ref.Name == cred.Ref.Name, "%s is selected", cred.Ref.Name)
	}
}

// sentWithOwnBearer reports the DELETEs of the token cred holds that carry its
// own bearer, among the facade's requests after mark.
func (x *revFixture) sentWithOwnBearer(cred LoginCredential, mark int) int {
	n := 0
	for _, del := range x.f.DeleteRequests()[mark:] {
		if del.Name == cred.Ref.Name && del.Bearer == cred.Token {
			n++
		}
	}
	return n
}

// ownerRecord caches cred under key as the record of a call with --user-id
// user, bound to the entries that record user now.
func (x *revFixture) ownerRecord(key string, cred LoginCredential, user string) {
	x.t.Helper()
	x.cache(key, cred, config.CacheBindingForOwner(config.CanonicalDir(x.dir), x.load(), x.url, user, ""), true)
}

// emptyServerRecord caches cred under key as the record of a call that named no
// entry, made while no plugin login was at the server: its list is empty.
func (x *revFixture) emptyServerRecord(key string, cred LoginCredential) {
	x.t.Helper()
	x.cache(key, cred, config.CacheBindingForTest(config.CanonicalDir(x.dir), "", ""), true)
}

// deleteToken is the request of auth delete-token for the one record key.
func (x *revFixture) deleteToken(key string) LocalDelete {
	req := x.req(DeleteForDeleteToken)
	req.Select = func(r config.CachedRecord) bool { return r.Key == key }
	return req
}

// TestARecordBoundToNoEntryIsSelectedOnlyByTheCommandsThatHaveNoEntry asserts
// that a cache record whose list is empty (the plugin's own sign-in, made with
// no plugin login at the server) is in no entry's scope, a profile's included:
// auth logout of a profile leaves it and its token alone, while auth logout
// --all and auth delete-token select it and revoke its token with its own
// bearer through the trust of its server, the item having no entry.
func TestARecordBoundToNoEntryIsSelectedOnlyByTheCommandsThatHaveNoEntry(t *testing.T) {
	cases := []struct {
		name     string
		req      func(x *revFixture) LocalDelete
		selected bool
	}{
		{"logout of a profile", func(x *revFixture) LocalDelete { return x.req(DeleteForLogout, "alice-prod") }, false},
		{"logout of another profile", func(x *revFixture) LocalDelete { return x.req(DeleteForLogout, "bob") }, false},
		{"delete-server of a profile", func(x *revFixture) LocalDelete { return x.req(DeleteForDeleteServer, "bob") }, false},
		{"logout --all", func(x *revFixture) LocalDelete { return x.req(DeleteForLogoutAll) }, true},
		{"delete-token", func(x *revFixture) LocalDelete { return x.deleteToken("srv") }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := newRevFixture(t, testrancher.Options{})
			x.login("alice-prod", "alice")
			x.login("bob", "bob")
			ct := x.token("alice")
			x.emptyServerRecord("srv", ct)
			mark := len(x.f.DeleteRequests())

			d, rep, err := x.run(tc.req(x))
			require.NoError(t, err)
			if !tc.selected {
				notPlanned(t, d, ct)
				assert.Contains(t, x.cacheKeys(), "srv", "the record stays")
				assert.True(t, x.alive(ct), "its token is alone")
				assert.Zero(t, x.sentWithOwnBearer(ct, mark))
				return
			}
			it := itemOf(t, d, ct)
			assert.Empty(t, it.entry, "the record has no entry")
			assert.NotEmpty(t, it.trust, "the trust of its server sends the delete")
			assert.Equal(t, 1, x.sentWithOwnBearer(ct, mark), "one DELETE with its own bearer")
			assert.Contains(t, revokedNames(rep), ct.Ref.Name)
			assert.False(t, x.alive(ct))
			assert.NotContains(t, x.cacheKeys(), "srv")
		})
	}

	t.Run("a delete that fails leaves a manual revoke and no entry", func(t *testing.T) {
		x := newRevFixture(t, testrancher.Options{})
		x.login("alice-prod", "alice")
		ct := x.token("alice")
		x.emptyServerRecord("srv", ct)
		_, rep := x.runSeeded(x.req(DeleteForLogoutAll), "alice-prod", false, answer{status: 200}, answer{status: 500}, nil)
		n := notRevoked(t, rep, ct.Ref.Name)
		assert.Equal(t, reasonFailed, n.Reason)
		assert.Equal(t, retryManual, n.Retry)
		assert.Empty(t, n.Entry)
	})
}

// TestARecordWhoseListNamesOnlyRemovedEntriesIsRevokedThroughTheServer asserts
// that a server record whose list is not empty and names no entry that still
// exists is in the scope of a profile's logout, and its token is revoked with
// its own bearer through the trust of its server: no entry can read it.
func TestARecordWhoseListNamesOnlyRemovedEntriesIsRevokedThroughTheServer(t *testing.T) {
	x := newRevFixture(t, testrancher.Options{})
	x.login("alice-prod", "alice")
	x.entry("plugin", config.Server{Provenance: clierr.ProvenanceExecLogin})
	x.edit(func(cfg *config.Config) { cfg.TokenReuse = true })
	ct := x.token("alice")
	b := config.CacheBindingForServer(config.CanonicalDir(x.dir), x.load(), x.url, false)
	x.cache("srv", ct, b, true)
	x.edit(func(cfg *config.Config) { delete(cfg.Servers, "plugin") })
	mark := len(x.f.DeleteRequests())

	d, rep, err := x.run(x.req(DeleteForLogout, "alice-prod"))
	require.NoError(t, err)
	assert.Empty(t, itemOf(t, d, ct).entry)
	assert.Equal(t, 1, x.sentWithOwnBearer(ct, mark))
	assert.Contains(t, revokedNames(rep), ct.Ref.Name)
}

// TestARecordWithNoEntryAndAV3TokenIsNeverSent asserts that a cluster token of
// the v3 kind in a record with no entry stays a v3 item that no later login
// retires: nothing is sent and its revoke is manual.
func TestARecordWithNoEntryAndAV3TokenIsNeverSent(t *testing.T) {
	x := newRevFixture(t, testrancher.Options{})
	x.login("alice-prod", "alice")
	v3 := LoginCredential{Token: "token-v3abc:secret", Ref: &TokenRef{Kind: TokenKindV3, Name: "token-v3abc"}, UserID: "user-alice"}
	x.emptyServerRecord("srv", v3)
	mark := len(x.f.DeleteRequests())

	d, rep, err := x.run(x.req(DeleteForLogoutAll))
	require.NoError(t, err)
	assert.Equal(t, reasonV3, itemOf(t, d, v3).reason)
	n := notRevoked(t, rep, "token-v3abc")
	assert.Equal(t, retryManual, n.Retry)
	for _, del := range x.f.DeleteRequests()[mark:] {
		assert.NotEqual(t, "token-v3abc", del.Name, "nothing is sent for it")
	}
}

// TestNothingIsSentForARecordWithNoEntryAtItsServer asserts that a record at a
// server no entry names is listed with no entry and a manual revoke, and no
// request goes to any server.
func TestNothingIsSentForARecordWithNoEntryAtItsServer(t *testing.T) {
	x := newRevFixture(t, testrancher.Options{})
	x.login("alice-prod", "alice")
	ct := x.token("alice")
	b := config.CacheBindingForTest(config.CanonicalDir(x.dir), "", "").WithCreatedToken(ct.Ref, ct.UserID)
	require.NoError(t, x.store.SetCachedCred("elsewhere", ct.Token, time.Now().Add(time.Hour), "elsewhere", "https://other.example.com", "c-1", b))
	mark := len(x.f.DeleteRequests())

	d, rep, err := x.run(x.req(DeleteForLogoutAll))
	require.NoError(t, err)
	assert.Equal(t, reasonNoEntry, itemOf(t, d, ct).reason)
	n := notRevoked(t, rep, ct.Ref.Name)
	assert.Empty(t, n.Entry)
	assert.Equal(t, retryManual, n.Retry)
	assert.Zero(t, x.sentWithOwnBearer(ct, mark))
	assert.True(t, x.alive(ct))
}

// TestAnOwnerRecordIsPlacedOnTheEntryItsListKeepsFirst asserts the first case
// of an owner record's entry: when its list keeps an entry that exists, that
// entry is the record's, and its token is revoked through it, even when
// another entry that records the owner sorts before it and is not listed. With
// no listed entry left, an entry that records the owner places it, else the
// trust of its server revokes it.
func TestAnOwnerRecordIsPlacedOnTheEntryItsListKeepsFirst(t *testing.T) {
	setup := func(t *testing.T) (*revFixture, LoginCredential) {
		t.Helper()
		x := newRevFixture(t, testrancher.Options{})
		x.login("bob", "bob")
		x.entry("zeta", config.Server{TokenUserID: "user-alice"})
		ct := x.token("alice")
		x.ownerRecord("owner", ct, "user-alice")
		x.entry("alpha", config.Server{TokenUserID: "user-alice"})
		return x, ct
	}
	t.Run("the listed entry that exists", func(t *testing.T) {
		x, ct := setup(t)
		mark := len(x.f.DeleteRequests())
		d, rep, err := x.run(x.deleteToken("owner"))
		require.NoError(t, err)
		it := itemOf(t, d, ct)
		assert.Equal(t, "zeta", it.entry, "the list wins over an entry that sorts first")
		assert.Equal(t, "zeta", it.trust)
		assert.Equal(t, 1, x.sentWithOwnBearer(ct, mark))
		assert.Contains(t, revokedNames(rep), ct.Ref.Name)
	})
	t.Run("no listed entry left, an entry that records the owner", func(t *testing.T) {
		x, ct := setup(t)
		x.edit(func(cfg *config.Config) { delete(cfg.Servers, "zeta") })
		d, _, err := x.run(x.deleteToken("owner"))
		require.NoError(t, err)
		assert.Equal(t, "alpha", itemOf(t, d, ct).entry)
	})
	t.Run("no entry records the owner, the trust of the server", func(t *testing.T) {
		x, ct := setup(t)
		x.edit(func(cfg *config.Config) { delete(cfg.Servers, "zeta"); delete(cfg.Servers, "alpha") })
		mark := len(x.f.DeleteRequests())
		d, rep, err := x.run(x.deleteToken("owner"))
		require.NoError(t, err)
		it := itemOf(t, d, ct)
		assert.Empty(t, it.entry)
		assert.Equal(t, "bob", it.trust)
		assert.Equal(t, 1, x.sentWithOwnBearer(ct, mark))
		assert.Contains(t, revokedNames(rep), ct.Ref.Name)
	})
}

// TestAnEmptyOwnerRecordIsInTheScopeOfTheEntriesThatRecordItsOwner asserts
// that an owner record with an empty list is left alone by the logout of an
// entry that records another user, and, once an entry records its owner, is
// selected by that entry's logout: the item's entry is that entry, the delete
// goes through it with the token's own bearer, whichever profile of another
// user sorts first, and a delete that fails is retried by that entry's next
// login. An entry that records the owner with another auth config, and one
// whose URL cannot be used, never put the record in their scope.
func TestAnEmptyOwnerRecordIsInTheScopeOfTheEntriesThatRecordItsOwner(t *testing.T) {
	setup := func(t *testing.T) (*revFixture, LoginCredential) {
		t.Helper()
		x := newRevFixture(t, testrancher.Options{})
		x.login("aaa-bob", "bob")
		ct := x.token("alice")
		x.ownerRecord("owner", ct, "user-alice")
		return x, ct
	}
	t.Run("another user's logout leaves it", func(t *testing.T) {
		x, ct := setup(t)
		mark := len(x.f.DeleteRequests())
		d, _, err := x.run(x.req(DeleteForLogout, "aaa-bob"))
		require.NoError(t, err)
		notPlanned(t, d, ct)
		assert.Contains(t, x.cacheKeys(), "owner")
		assert.Zero(t, x.sentWithOwnBearer(ct, mark))
		assert.True(t, x.alive(ct))
	})
	t.Run("the owner's profile revokes it through itself", func(t *testing.T) {
		x, ct := setup(t)
		x.login("alice-prod", "alice")
		mark := len(x.f.DeleteRequests())
		d, rep, err := x.run(x.req(DeleteForLogout, "alice-prod"))
		require.NoError(t, err)
		it := itemOf(t, d, ct)
		assert.Equal(t, "alice-prod", it.entry)
		assert.Equal(t, "alice-prod", it.trust, "the profile of another user that sorts first sends nothing")
		assert.Equal(t, 1, x.sentWithOwnBearer(ct, mark))
		assert.Contains(t, revokedNames(rep), ct.Ref.Name)
		assert.NotContains(t, x.cacheKeys(), "owner")
	})
	t.Run("a failed delete is retried by the next login of that profile", func(t *testing.T) {
		x, ct := setup(t)
		x.login("alice-prod", "alice")
		_, rep := x.runSeeded(x.req(DeleteForLogout, "alice-prod"), "alice-prod", false, answer{status: 200}, answer{status: 500}, nil)
		n := notRevoked(t, rep, ct.Ref.Name)
		assert.Equal(t, "alice-prod", n.Entry)
		assert.Equal(t, retryNextLogin, n.Retry)
	})
	t.Run("delete-server puts the target last", func(t *testing.T) {
		x, ct := setup(t)
		x.login("alice-prod", "alice")
		x.entry("alice-work", config.Server{TokenUserID: "user-alice"})
		d, _, err := x.run(x.req(DeleteForDeleteServer, "alice-prod"))
		require.NoError(t, err)
		assert.Equal(t, "alice-work", itemOf(t, d, ct).entry, "the target is going away")
	})
	t.Run("logout puts the targets first", func(t *testing.T) {
		x, ct := setup(t)
		x.login("alice-prod", "alice")
		x.entry("alice-work", config.Server{TokenUserID: "user-alice"})
		d, _, err := x.run(x.req(DeleteForLogout, "alice-work"))
		require.NoError(t, err)
		assert.Equal(t, "alice-work", itemOf(t, d, ct).entry)
	})
	t.Run("an entry that records another auth config is not in scope", func(t *testing.T) {
		x := newRevFixture(t, testrancher.Options{})
		x.login("aaa-bob", "bob")
		ct := x.token("alice")
		x.cache("owner", ct, config.CacheBindingForOwner(config.CanonicalDir(x.dir), x.load(), x.url, "user-alice", "X"), true)
		x.entry("alice-prod", config.Server{TokenUserID: "user-alice", TokenAuthConfig: "Y"})
		d, _, err := x.run(x.req(DeleteForLogout, "alice-prod"))
		require.NoError(t, err)
		notPlanned(t, d, ct)
		assert.Contains(t, x.cacheKeys(), "owner")
	})
	t.Run("an entry whose URL cannot be used is not in scope", func(t *testing.T) {
		x, ct := setup(t)
		x.entry("broken", config.Server{URL: x.url + "/pq@x", TokenUserID: "user-alice"})
		d, _, err := x.run(x.req(DeleteForLogout, "broken"))
		require.NoError(t, err)
		notPlanned(t, d, ct)
		assert.Contains(t, x.cacheKeys(), "owner")
	})
}

// TestAnEmptyOwnerRecordOfACommandWithNoTargetIsPlacedOnTheProfileThatRecordsItsOwner
// asserts that auth delete-token and auth logout --all, which have no target,
// place an empty-list owner record on the first entry by name among the usable
// entries that record its owner, never on a profile of another user that sorts
// first, and that a failed delete is retried by that entry's next login; with
// no such entry the trust of the server revokes it. Two entries that record the
// owner, one usable and one whose URL cannot be used, give the usable one, and
// two usable ones give the first by name.
func TestAnEmptyOwnerRecordOfACommandWithNoTargetIsPlacedOnTheProfileThatRecordsItsOwner(t *testing.T) {
	commands := []struct {
		name string
		req  func(x *revFixture) LocalDelete
	}{
		{"delete-token", func(x *revFixture) LocalDelete { return x.deleteToken("owner") }},
		{"logout --all", func(x *revFixture) LocalDelete { return x.req(DeleteForLogoutAll) }},
	}
	for _, c := range commands {
		t.Run(c.name+", a profile records the owner", func(t *testing.T) {
			x := newRevFixture(t, testrancher.Options{})
			x.login("aaa-bob", "bob")
			ct := x.token("alice")
			x.ownerRecord("owner", ct, "user-alice")
			x.login("alice-prod", "alice")
			mark := len(x.f.DeleteRequests())
			d, rep, err := x.run(c.req(x))
			require.NoError(t, err)
			it := itemOf(t, d, ct)
			assert.Equal(t, "alice-prod", it.entry)
			assert.Equal(t, "alice-prod", it.trust, "aaa-bob sends nothing")
			assert.Equal(t, 1, x.sentWithOwnBearer(ct, mark))
			assert.Contains(t, revokedNames(rep), ct.Ref.Name)
		})
		t.Run(c.name+", a failed delete is retried by that profile", func(t *testing.T) {
			x := newRevFixture(t, testrancher.Options{})
			x.login("aaa-bob", "bob")
			ct := x.token("alice")
			x.ownerRecord("owner", ct, "user-alice")
			x.login("alice-prod", "alice")
			_, rep := x.runSeeded(c.req(x), "alice-prod", false, answer{status: 200}, answer{status: 500}, nil)
			n := notRevoked(t, rep, ct.Ref.Name)
			assert.Equal(t, "alice-prod", n.Entry)
			assert.Equal(t, retryNextLogin, n.Retry)
		})
		t.Run(c.name+", no profile records the owner", func(t *testing.T) {
			x := newRevFixture(t, testrancher.Options{})
			x.login("aaa-bob", "bob")
			ct := x.token("alice")
			x.ownerRecord("owner", ct, "user-alice")
			mark := len(x.f.DeleteRequests())
			d, rep, err := x.run(c.req(x))
			require.NoError(t, err)
			it := itemOf(t, d, ct)
			assert.Empty(t, it.entry)
			assert.Equal(t, "aaa-bob", it.trust, "the trust of the server")
			assert.Equal(t, 1, x.sentWithOwnBearer(ct, mark))
			assert.Contains(t, revokedNames(rep), ct.Ref.Name)
		})
		t.Run(c.name+", an entry whose URL cannot be used records the owner too", func(t *testing.T) {
			x := newRevFixture(t, testrancher.Options{})
			x.login("aaa-bob", "bob")
			ct := x.token("alice")
			x.ownerRecord("owner", ct, "user-alice")
			x.entry("a-broken", config.Server{URL: x.url + "/pq@x", TokenUserID: "user-alice"})
			x.login("alice-prod", "alice")
			d, _, err := x.run(c.req(x))
			require.NoError(t, err)
			assert.Equal(t, "alice-prod", itemOf(t, d, ct).entry, "the usable entry, not the one that sorts first")
		})
	}

	t.Run("two usable entries record the owner", func(t *testing.T) {
		cases := []struct {
			name string
			req  func(x *revFixture) LocalDelete
			want string
		}{
			{"delete-token", func(x *revFixture) LocalDelete { return x.deleteToken("owner") }, "alice-prod"},
			{"logout --all", func(x *revFixture) LocalDelete { return x.req(DeleteForLogoutAll) }, "alice-prod"},
			{"delete-server of the first", func(x *revFixture) LocalDelete { return x.req(DeleteForDeleteServer, "alice-prod") }, "alice-work"},
		}
		for _, c := range cases {
			x := newRevFixture(t, testrancher.Options{})
			x.login("aaa-bob", "bob")
			ct := x.token("alice")
			x.ownerRecord("owner", ct, "user-alice")
			x.login("alice-prod", "alice")
			x.login("alice-work", "alice")
			d, _, err := x.run(c.req(x))
			require.NoError(t, err, c.name)
			assert.Equal(t, c.want, itemOf(t, d, ct).entry, c.name)
		}
	})
}

// TestAnUpdateServerKeepsTheMovedEntryAsTheFallbackAndSendsNothing asserts
// that under config update-server an owner record no other entry holds is
// placed on the moved entry: nothing is sent, the token is written to the
// entry's superseded tokens, and the item says the token stays on the old
// server and is revoked by hand. An own-credential record with no entry keeps
// the reason of a record no entry holds. When the moved entry cannot be used as
// loaded, an owner record goes to a usable entry that records its owner, with
// its auth config, never to one of another user that sorts first; with none
// the moved entry keeps it.
func TestAnUpdateServerKeepsTheMovedEntryAsTheFallbackAndSendsNothing(t *testing.T) {
	t.Run("an owner record the moved entry records", func(t *testing.T) {
		x := newRevFixture(t, testrancher.Options{})
		x.login("prod", "alice")
		ct := x.token("alice")
		x.ownerRecord("owner", ct, "user-alice")
		mark := len(x.f.DeleteRequests())

		d, err := x.localDelete(x.req(DeleteForUpdateServer, "prod"))
		require.NoError(t, err)
		assert.Len(t, x.f.DeleteRequests(), mark, "update-server sends nothing")
		n := notRevoked(t, d.Report(), ct.Ref.Name)
		assert.Equal(t, "prod", n.Entry)
		assert.Equal(t, reasonOtherServer, n.Reason)
		var recorded []string
		for _, r := range x.load().Servers["prod"].SupersededTokens {
			recorded = append(recorded, r.Ref.Name)
		}
		assert.Contains(t, recorded, ct.Ref.Name, "the token is written to the moved entry's superseded tokens")
	})
	t.Run("an own-credential record with no entry keeps its reason", func(t *testing.T) {
		x := newRevFixture(t, testrancher.Options{})
		x.login("prod", "alice")
		x.login("gone", "alice")
		ct := x.token("alice")
		x.cache("own", ct, x.own("gone"), true)
		x.edit(func(cfg *config.Config) { delete(cfg.Servers, "gone") })
		d, err := x.localDelete(x.req(DeleteForUpdateServer, "prod"))
		require.NoError(t, err)
		n := notRevoked(t, d.Report(), ct.Ref.Name)
		assert.Equal(t, reasonNoEntry, n.Reason, "not otherServer")
		assert.Empty(t, n.Entry)
	})

	// An owner record of alice whose list names the moved entry, made while it
	// was usable and recorded alice; then the entry's URL cannot be used.
	movedUnusable := func(t *testing.T, authConfig string, others func(x *revFixture)) (*revFixture, LoginCredential) {
		t.Helper()
		x := newRevFixture(t, testrancher.Options{})
		x.entry("moved", config.Server{TokenUserID: "user-alice"})
		ct := x.token("alice")
		x.cache("owner", ct, config.CacheBindingForOwner(config.CanonicalDir(x.dir), x.load(), x.url, "user-alice", authConfig), true)
		x.edit(func(cfg *config.Config) {
			s := cfg.Servers["moved"]
			s.URL = x.url + "/pq@x"
			cfg.Servers["moved"] = s
		})
		others(x)
		return x, ct
	}
	t.Run("the moved entry cannot be used, a usable entry records the owner", func(t *testing.T) {
		x, ct := movedUnusable(t, "", func(x *revFixture) {
			x.login("aaa-bob", "bob")
			x.entry("zzz-alice", config.Server{TokenUserID: "user-alice"})
		})
		d, err := x.localDelete(x.req(DeleteForUpdateServer, "moved"))
		require.NoError(t, err)
		n := notRevoked(t, d.Report(), ct.Ref.Name)
		assert.Equal(t, "zzz-alice", n.Entry, "not the profile of another user that sorts first")
		assert.Equal(t, reasonNotAttempted, n.Reason)
		assert.Equal(t, retryNextLogin, n.Retry)
	})
	t.Run("the moved entry cannot be used, the entry that records the owner has another auth config", func(t *testing.T) {
		x, ct := movedUnusable(t, "X", func(x *revFixture) {
			x.login("aaa-bob", "bob")
			x.entry("zzz-alice", config.Server{TokenUserID: "user-alice", TokenAuthConfig: "Y"})
		})
		d, err := x.localDelete(x.req(DeleteForUpdateServer, "moved"))
		require.NoError(t, err)
		n := notRevoked(t, d.Report(), ct.Ref.Name)
		assert.Equal(t, "moved", n.Entry, "no usable entry passes the owner test: the parent stays as chosen")
	})
}

// TestALogoutListsTheRecordsItLeft asserts what a profile's logout leaves in
// LeftCache: the unexpired records at the profile's server that no entry's
// logout selects, the empty-list server records and the empty-list owner
// records whose owner no usable entry records, whether or not they are served.
// An owner record an entry records is selected by that entry's logout, a record
// bound to another profile and an expired one are not listed, an entry whose
// URL cannot be used does not count as recording an owner, and logout --all
// lists none. Each listed key, given to auth delete-token, deletes that record.
func TestALogoutListsTheRecordsItLeft(t *testing.T) {
	setup := func(t *testing.T) *revFixture {
		t.Helper()
		x := newRevFixture(t, testrancher.Options{})
		x.login("alice-prod", "alice")
		x.login("bob", "bob")
		x.entry("broken", config.Server{URL: x.url + "/pq@x", TokenUserID: "user-carol"})
		x.emptyServerRecord("srv1", x.token("alice"))
		x.emptyServerRecord("srv2", x.token("bob"))
		x.cache("bobs-own", x.token("bob"), x.own("bob"), true)
		x.cache("owner-zed", x.token("bob"), config.CacheBindingForOwner(config.CanonicalDir(x.dir), x.load(), x.url, "user-zed", ""), true)
		x.cache("owner-carol", x.token("bob"), config.CacheBindingForOwner(config.CanonicalDir(x.dir), x.load(), x.url, "user-carol", ""), true)
		x.ownerRecord("owner-alice", x.token("alice"), "user-alice")
		x.ownerRecord("owner-bob", x.token("bob"), "user-bob")
		gone := x.token("alice")
		b := config.CacheBindingForTest(config.CanonicalDir(x.dir), "", "").WithCreatedToken(gone.Ref, gone.UserID)
		require.NoError(t, x.store.SetCachedCred("expired", gone.Token, time.Now().Add(-time.Hour), "expired", config.CanonicalServerIdentity(x.url), "c-1", b))
		return x
	}
	t.Run("a profile's logout", func(t *testing.T) {
		x := setup(t)
		// The owner records of alice and bob list the profiles that record them,
		// so they are in those profiles' scope and not left.
		d, err := x.localDelete(x.req(DeleteForLogout, "alice-prod"))
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"srv1", "srv2", "owner-zed", "owner-carol"}, d.LeftCache)
	})
	t.Run("logout --all", func(t *testing.T) {
		x := setup(t)
		d, err := x.localDelete(x.req(DeleteForLogoutAll, "alice-prod", "bob", "broken"))
		require.NoError(t, err)
		assert.Empty(t, d.LeftCache)
	})
	t.Run("each listed key deletes its record", func(t *testing.T) {
		x := setup(t)
		d, err := x.localDelete(x.req(DeleteForLogout, "alice-prod"))
		require.NoError(t, err)
		for _, key := range d.LeftCache {
			_, err := NewDeleteTokenCommand(x.dir, x.store).(runtime.ReadCommand).Execute(t.Context(), tin{a: []string{key}}, ui.Discard())
			require.NoError(t, err, key)
			assert.NotContains(t, x.cacheKeys(), key)
		}
	})
}
