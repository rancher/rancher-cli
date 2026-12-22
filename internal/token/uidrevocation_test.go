package token

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pathDeletes returns the DELETE requests the facade recorded for name that
// were not logouts.
func pathDeletes(f *testrancher.Facade, name string) []testrancher.DeleteRecord {
	var out []testrancher.DeleteRecord
	for _, d := range deletesOf(f, name) {
		if d.Route != testrancher.RouteLogout {
			out = append(out, d)
		}
	}
	return out
}

// withoutUID is ref as an earlier version of the CLI recorded it.
func withoutUID(ref *TokenRef) *TokenRef {
	return &TokenRef{Kind: ref.Kind, Name: ref.Name}
}

// TestADeletionDeletesASupersededRecordWithItsUID asserts that, for every
// command that revokes the records of an entry, a record is deleted with the
// stored login's bearer and its recorded uid; when the name now belongs to
// another token, one read by name drops the record, and that token still
// authenticates.
func TestADeletionDeletesASupersededRecordWithItsUID(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  DeleteCommand
	}{
		{"auth logout", DeleteForLogout},
		{"auth logout --all", DeleteForLogoutAll},
		{"auth delete-profile", DeleteForDeleteProfile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gets := &getCounter{}
			x := newRevFixture(t, testrancher.Options{RequestHook: gets.hook})
			old := x.token("alice")
			login := x.login("prod", "alice")
			x.edit(func(cfg *config.Config) {
				s := cfg.Entry("prod")
				s.SupersededTokens = []config.SupersededToken{{Ref: *old.Ref, UserID: "user-alice", SupersededAt: "2026-10-01T00:00:00Z"}}
				setEntry(cfg, "prod", s)
			})
			require.NotEmpty(t, old.Ref.UID)
			reused := x.f.ReplaceToken(old.Ref.Name)

			_, rep, err := x.run(x.req(tc.cmd, "prod"))
			require.NoError(t, err)
			assert.Contains(t, revokedNames(rep), old.Ref.Name, "a record whose name another token took is dropped")
			assert.Contains(t, revokedNames(rep), login.Ref.Name)
			deletes := pathDeletes(x.f, old.Ref.Name)
			require.Len(t, deletes, 1)
			assert.Equal(t, old.Ref.UID, deletes[0].UID, "the delete carries the recorded uid")
			assert.Equal(t, login.Token, deletes[0].Bearer)
			assert.Equal(t, 1, gets.count(old.Ref.Name), "one read decides the refusal")
			owner, ok := x.f.BearerOwner(reused)
			assert.True(t, ok, "the token that took the name still authenticates")
			assert.Equal(t, "user-alice", owner)
			assert.Empty(t, x.load().Entry("prod").SupersededTokens)
		})
	}
}

// TestADeletionKeepsARecordWhenTheReadAfterARefusedDeleteFails asserts, for
// every command that revokes the records of an entry, that a record whose
// delete with a uid precondition that the server refused, and whose read by
// name then fails, is kept as uidUnconfirmed with its uid and LastAttempt, and
// the next login retries it.
func TestADeletionKeepsARecordWhenTheReadAfterARefusedDeleteFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  DeleteCommand
	}{
		{"auth logout", DeleteForLogout},
		{"auth logout --all", DeleteForLogoutAll},
		{"auth delete-profile", DeleteForDeleteProfile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := &failedReads{}
			x := newRevFixtureBehind(t, testrancher.Options{}, reads.front)
			old := x.token("alice")
			x.login("prod", "alice")
			x.edit(func(cfg *config.Config) {
				s := cfg.Entry("prod")
				s.SupersededTokens = []config.SupersededToken{{Ref: *old.Ref, UserID: "user-alice", SupersededAt: "2026-10-01T00:00:00Z"}}
				setEntry(cfg, "prod", s)
			})
			x.f.SetDeleteMode(old.Ref.Name, "fail")

			_, rep, err := x.run(x.req(tc.cmd, "prod"))
			require.NoError(t, err)
			n := notRevoked(t, rep, old.Ref.Name)
			assert.Equal(t, reasonUIDUnconfirmed, n.Reason)
			assert.NotEmpty(t, n.Error, "the error of the delete")
			assert.Len(t, pathDeletes(x.f, old.Ref.Name), 1)
			assert.Equal(t, 1, reads.count(), "one read after the refusal")
			recs := x.load().Entry("prod").SupersededTokens
			require.Len(t, recs, 1)
			assert.Equal(t, old.Ref.UID, recs[0].Ref.UID, "the record keeps its uid")
			require.NotNil(t, recs[0].LastAttempt)
		})
	}
}

// TestADeletionNeverDeletesARecordWithNoUIDWithAnotherBearer asserts, for
// every command that revokes the records of an entry, that an ext record with
// no uid gets one read by name and no DELETE: a token that exists keeps the
// record as noUid with retry manual and no LastAttempt, and a name the server
// does not have drops it.
func TestADeletionNeverDeletesARecordWithNoUIDWithAnotherBearer(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  DeleteCommand
	}{
		{"auth logout", DeleteForLogout},
		{"auth logout --all", DeleteForLogoutAll},
		{"auth delete-profile", DeleteForDeleteProfile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gets := &getCounter{}
			x := newRevFixture(t, testrancher.Options{RequestHook: gets.hook})
			old := x.token("alice")
			login := x.login("prod", "alice")
			gone := TokenRef{Kind: TokenKindExt, Name: "token-gone"}
			x.edit(func(cfg *config.Config) {
				s := cfg.Entry("prod")
				s.SupersededTokens = []config.SupersededToken{
					{Ref: *withoutUID(old.Ref), UserID: "user-alice", SupersededAt: "2026-10-01T00:00:00Z"},
					{Ref: gone, UserID: "user-alice", SupersededAt: "2026-10-01T00:00:00Z"},
				}
				setEntry(cfg, "prod", s)
			})

			_, rep, err := x.run(x.req(tc.cmd, "prod"))
			require.NoError(t, err)
			n := notRevoked(t, rep, old.Ref.Name)
			assert.Equal(t, reasonNoUID, n.Reason)
			assert.Equal(t, retryManual, n.Retry)
			assert.Equal(t, "prod", n.Entry)
			assert.Empty(t, pathDeletes(x.f, old.Ref.Name), "no DELETE of a token with no recorded uid")
			assert.Equal(t, 1, gets.count(old.Ref.Name))
			assert.Contains(t, revokedNames(rep), gone.Name, "a name the server does not have is dropped")
			assert.Equal(t, 1, gets.count(gone.Name))
			assert.Empty(t, pathDeletes(x.f, gone.Name))
			assert.Contains(t, revokedNames(rep), login.Ref.Name)
			recs := x.load().Entry("prod").SupersededTokens
			require.Len(t, recs, 1)
			assert.Equal(t, old.Ref.Name, recs[0].Ref.Name)
			assert.Nil(t, recs[0].LastAttempt, "nothing was attempted")
			assert.True(t, x.alive(old))
		})
	}
}

// TestAnOwnBearerDeleteIsSentWithNoReadAndNoBody asserts the login token and
// a cache token are deleted with their own bearers: one request to the
// token's path, no body with a uid, and no read before it.
func TestAnOwnBearerDeleteIsSentWithNoReadAndNoBody(t *testing.T) {
	gets := &getCounter{}
	x := newRevFixture(t, testrancher.Options{RequestHook: gets.hook})
	login := x.login("prod", "alice")
	ct := x.token("alice")
	x.cache("k", ct, x.own("prod"), true)

	_, rep, err := x.run(x.req(DeleteForLogout, "prod"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{ct.Ref.Name, login.Ref.Name}, revokedNames(rep))
	for _, c := range []LoginCredential{ct, login} {
		deletes := pathDeletes(x.f, c.Ref.Name)
		require.Len(t, deletes, 1, c.Ref.Name)
		assert.Equal(t, c.Token, deletes[0].Bearer)
		assert.Empty(t, deletes[0].UID, "an own-bearer delete sends no body")
		assert.Zero(t, gets.count(c.Ref.Name), "no read before an own-bearer delete")
	}
}

// TestACacheTokenWhoseBearerIsRefusedIsRetriedWithTheLoginAndItsUID asserts
// the retry of a cache token whose own bearer no longer authenticates: the
// stored login deletes it with the recorded uid, a token that took the name
// is refused and kept, and a record with no uid is read and never deleted
// with the login.
func TestACacheTokenWhoseBearerIsRefusedIsRetriedWithTheLoginAndItsUID(t *testing.T) {
	t.Run("a recorded uid", func(t *testing.T) {
		gets := &getCounter{}
		x := newRevFixture(t, testrancher.Options{RequestHook: gets.hook})
		login := x.login("prod", "alice")
		ct := x.token("alice")
		x.cache("k", ct, x.own("prod"), true)
		reused := x.f.ReplaceToken(ct.Ref.Name)

		_, rep, err := x.run(x.req(DeleteForLogout, "prod"))
		require.NoError(t, err)
		assert.Contains(t, revokedNames(rep), ct.Ref.Name)
		deletes := pathDeletes(x.f, ct.Ref.Name)
		require.Len(t, deletes, 2, "the stale own bearer, then the login")
		assert.Equal(t, ct.Token, deletes[0].Bearer)
		assert.Empty(t, deletes[0].UID)
		assert.Equal(t, login.Token, deletes[1].Bearer)
		assert.Equal(t, ct.Ref.UID, deletes[1].UID)
		assert.Equal(t, 1, gets.count(ct.Ref.Name), "one read after the refusal, none before the own-bearer delete")
		_, ok := x.f.BearerOwner(reused)
		assert.True(t, ok, "the token that took the name still authenticates")
	})
	t.Run("no recorded uid", func(t *testing.T) {
		gets := &getCounter{}
		x := newRevFixture(t, testrancher.Options{RequestHook: gets.hook})
		login := x.login("prod", "alice")
		ct := x.token("alice")
		noUID := ct
		noUID.Ref = withoutUID(ct.Ref)
		x.cache("k", noUID, x.own("prod"), true)
		reused := x.f.ReplaceToken(ct.Ref.Name)

		_, rep, err := x.run(x.req(DeleteForLogout, "prod"))
		require.NoError(t, err)
		n := notRevoked(t, rep, ct.Ref.Name)
		assert.Equal(t, reasonNoUID, n.Reason, "the result of the read, not the refusal of the own bearer")
		assert.Equal(t, retryManual, n.Retry)
		for _, d := range pathDeletes(x.f, ct.Ref.Name) {
			assert.NotEqual(t, login.Token, d.Bearer, "the login deletes nothing for a record with no uid")
		}
		assert.Equal(t, 1, gets.count(ct.Ref.Name), "the login reads the name once")
		_, ok := x.f.BearerOwner(reused)
		assert.True(t, ok)
		recs := x.load().Entry("prod").SupersededTokens
		require.Len(t, recs, 1)
		require.NotNil(t, recs[0].LastAttempt, "the own-bearer delete that was sent is recorded")
	})
	t.Run("a recorded uid and a delete the server refuses", func(t *testing.T) {
		gets := &getCounter{}
		x := newRevFixture(t, testrancher.Options{RequestHook: gets.hook})
		login := x.login("prod", "alice")
		ct := x.token("alice")
		stale := ct
		stale.Token = "ext/" + ct.Ref.Name + ":stale"
		x.cache("k", stale, x.own("prod"), true)
		x.f.SetDeleteMode(ct.Ref.Name, "fail")

		_, rep, err := x.run(x.req(DeleteForLogout, "prod"))
		require.NoError(t, err)
		n := notRevoked(t, rep, ct.Ref.Name)
		assert.Equal(t, reasonFailed, n.Reason, "the read shows the recorded token: the delete failed")
		deletes := pathDeletes(x.f, ct.Ref.Name)
		require.Len(t, deletes, 2, "the stale own bearer, then the login")
		assert.Equal(t, login.Token, deletes[1].Bearer)
		assert.Equal(t, ct.Ref.UID, deletes[1].UID)
		assert.Equal(t, 1, gets.count(ct.Ref.Name))
		recs := x.load().Entry("prod").SupersededTokens
		require.Len(t, recs, 1)
		assert.Equal(t, ct.Ref.UID, recs[0].Ref.UID, "the record keeps its uid")
		assert.NotNil(t, recs[0].LastAttempt)
	})
	t.Run("a recorded uid, a refused delete and a read that fails", func(t *testing.T) {
		reads := &failedReads{}
		x := newRevFixtureBehind(t, testrancher.Options{}, reads.front)
		login := x.login("prod", "alice")
		ct := x.token("alice")
		stale := ct
		stale.Token = "ext/" + ct.Ref.Name + ":stale"
		x.cache("k", stale, x.own("prod"), true)
		x.f.SetDeleteMode(ct.Ref.Name, "fail")

		_, rep, err := x.run(x.req(DeleteForLogout, "prod"))
		require.NoError(t, err)
		n := notRevoked(t, rep, ct.Ref.Name)
		assert.Equal(t, reasonUIDUnconfirmed, n.Reason, "the read decided nothing")
		assert.Equal(t, retryNextLogin, n.Retry)
		deletes := pathDeletes(x.f, ct.Ref.Name)
		require.Len(t, deletes, 2, "the stale own bearer, then the login")
		assert.Equal(t, login.Token, deletes[1].Bearer)
		assert.Equal(t, ct.Ref.UID, deletes[1].UID)
		assert.Equal(t, 1, reads.count())
		recs := x.load().Entry("prod").SupersededTokens
		require.Len(t, recs, 1)
		assert.Equal(t, ct.Ref.UID, recs[0].Ref.UID, "the record keeps its uid")
		assert.NotNil(t, recs[0].LastAttempt)
	})
	t.Run("auth delete-token has no login to retry with", func(t *testing.T) {
		gets := &getCounter{}
		x := newRevFixture(t, testrancher.Options{RequestHook: gets.hook})
		x.login("prod", "alice")
		ct := x.token("alice")
		x.cache("k", ct, x.own("prod"), true)
		x.f.ReplaceToken(ct.Ref.Name)

		_, rep, err := x.run(x.deleteToken("k"))
		require.NoError(t, err)
		assert.Equal(t, "unconfirmed", notRevoked(t, rep, ct.Ref.Name).Reason)
		deletes := pathDeletes(x.f, ct.Ref.Name)
		require.Len(t, deletes, 1, "only the own bearer is sent")
		assert.Equal(t, ct.Token, deletes[0].Bearer)
		assert.Empty(t, deletes[0].UID)
		assert.Zero(t, gets.count(ct.Ref.Name))
	})
}

// TestADeleteTokenWithItsOwnBearerSendsNoRead asserts auth delete-token deletes
// a cache token with its own bearer: one request, no uid and no read.
func TestADeleteTokenWithItsOwnBearerSendsNoRead(t *testing.T) {
	gets := &getCounter{}
	x := newRevFixture(t, testrancher.Options{RequestHook: gets.hook})
	x.login("prod", "alice")
	ct := x.token("alice")
	x.cache("k", ct, x.own("prod"), true)

	_, rep, err := x.run(x.deleteToken("k"))
	require.NoError(t, err)
	assert.Equal(t, []string{ct.Ref.Name}, revokedNames(rep))
	deletes := pathDeletes(x.f, ct.Ref.Name)
	require.Len(t, deletes, 1)
	assert.Equal(t, ct.Token, deletes[0].Bearer)
	assert.Empty(t, deletes[0].UID)
	assert.Zero(t, gets.count(ct.Ref.Name))
}

// TestDeletionRetryOfARecordByItsUID asserts what revokes a kept token later:
// an ext record with no uid is manual, a record kept as uidUnconfirmed or as
// failed after a refused delete with a uid precondition is retried by the next
// login under the checks of every other record, and a v3 record keeps its own
// values.
func TestDeletionRetryOfARecordByItsUID(t *testing.T) {
	const server = "https://rancher.example"
	cfg := &config.Config{Profiles: map[string]config.Server{}}
	cfg.SetEntry("prod", config.Server{URL: server, User: config.UserByID("user-alice"), Provenance: clierr.ProvenanceDerived})
	d := &Deletion{view: cfg, removed: map[string]bool{}}
	item := func(ref TokenRef, reason string) *revocationItem {
		return &revocationItem{ref: &ref, reason: reason, entry: "prod", owner: "user-alice", server: config.CanonicalServerIdentity(server)}
	}
	ext := TokenRef{Kind: TokenKindExt, Name: "token-a", UID: "uid-a"}
	for _, tc := range []struct {
		name string
		it   *revocationItem
		want string
	}{
		{"failed with a uid", item(ext, reasonFailed), retryNextLogin},
		{"unknown with a uid", item(ext, reasonUnknown), retryNextLogin},
		{"uidUnconfirmed with a uid", item(ext, reasonUIDUnconfirmed), retryNextLogin},
		{"noUid", item(ext, reasonNoUID), retryManual},
		{"failed with no uid", item(TokenRef{Kind: TokenKindExt, Name: "token-a"}, reasonFailed), retryManual},
		{"uidUnconfirmed with no uid", item(TokenRef{Kind: TokenKindExt, Name: "token-a"}, reasonUIDUnconfirmed), retryManual},
		{"a v3 record is manual", item(TokenRef{Kind: TokenKindV3, Name: "kubeconfig-a"}, reasonFailed), retryManual},
		{"a v3 record is never noUid", item(TokenRef{Kind: TokenKindV3, Name: "kubeconfig-a"}, reasonV3), retryManual},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, d.retry(tc.it), "what revokes a kept token later follows its reason and whether its uid is recorded")
		})
	}
	other := item(ext, reasonUIDUnconfirmed)
	other.owner = "user-bob"
	assert.Equal(t, retryManual, d.retry(other), "the existing owner check holds for a record with a uid")
}

// TestAFailedRevokeLeavesASupersededRecordThatKeepsTheUID asserts that the
// record a revoke writes for a cache token it cannot delete has the uid of
// the token. The next login deletes that token and no other of its name.
func TestAFailedRevokeLeavesASupersededRecordThatKeepsTheUID(t *testing.T) {
	x := newRevFixture(t, testrancher.Options{})
	x.login("prod", "alice")
	ct := x.token("alice")
	x.cache("k", ct, x.own("prod"), true)
	x.f.SetDeleteMode(ct.Ref.Name, "fail")

	_, rep, err := x.run(x.req(DeleteForLogout, "prod"))
	require.NoError(t, err)
	assert.Equal(t, "failed", notRevoked(t, rep, ct.Ref.Name).Reason)
	var kept []config.SupersededToken
	for _, r := range x.load().Entry("prod").SupersededTokens {
		if r.Ref.Name == ct.Ref.Name {
			kept = append(kept, r)
		}
	}
	require.Len(t, kept, 1, "a token that could not be deleted keeps its record")
	assert.Equal(t, ct.Ref.UID, kept[0].Ref.UID, "the record keeps the uid of the token")
}
