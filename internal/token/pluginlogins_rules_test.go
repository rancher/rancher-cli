package token

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// shim runs the legacy token command for --user user against the fixture, with
// a terminal where signIn signs in when asked and with none when it is empty.
// It returns the owner of the token served.
func (x *ownerFixture) shim(user, signIn string) (string, error) {
	x.t.Helper()
	p := ui.New(&bytes.Buffer{}, strings.NewReader(""), false, false)
	if signIn != "" {
		p = ui.New(&bytes.Buffer{}, newLineReader(signIn, "pw-"+signIn), false, true)
	}
	cmd := NewLegacyTokenCommand(x.dir, x.store, anchorFor(x.dir)).(runtime.ReadCommand)
	res, err := cmd.Execute(x.t.Context(), tin{s: map[string]string{"server": x.srv.URL, "user": user, "cluster": "c-test", "auth-provider": "localProvider"}}, p)
	if err != nil {
		return "", err
	}
	cred, ok := res.Data.(*execCredential)
	require.True(x.t, ok)
	owner, found := x.f.BearerOwner(cred.Status.Token)
	require.True(x.t, found, "the served token is one the server issued")
	return owner, nil
}

// entryNames is the names of the entries in the directory's config, sorted.
func (x *ownerFixture) entryNames() []string {
	x.t.Helper()
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(x.t, err)
	names := make([]string, 0, len(cfg.Servers))
	for n := range cfg.Servers {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// setDefault makes name the default profile.
func (x *ownerFixture) setDefault(name string) {
	x.t.Helper()
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(x.t, err)
	cfg.CurrentServer = name
	require.NoError(x.t, cfg.Write())
}

// assertEveryCreatedTokenIsRevoked asserts that each token the fixture Rancher
// created was deleted.
func (x *ownerFixture) assertEveryCreatedTokenIsRevoked() {
	x.t.Helper()
	deleted := map[string]bool{}
	for _, d := range x.f.DeleteRequests() {
		deleted[d.Name] = true
	}
	created := x.f.CreateRequests()
	require.NotEmpty(x.t, created)
	for _, c := range created {
		assert.True(x.t, deleted[c.Name], "the created %s token %s is revoked", c.Role, c.Name)
	}
}

// removeEntry removes the entry and its stored login, as a logout then a
// delete does.
func (x *ownerFixture) removeEntry(name string) {
	x.t.Helper()
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(x.t, err)
	require.NoError(x.t, x.store.DeleteToken(config.ServerRef{Name: name, URL: x.srv.URL}))
	delete(cfg.Servers, name)
	require.NoError(x.t, cfg.Write())
}

// TestNoStoredLoginAnswersACallThatNamesNoUserOrAnEntry asserts, by the
// bearers the fixture Rancher sees, that a call with no --user-id whose --name
// is absent or identifies no entry, and the legacy token command, never use a
// login stored with auth login: not with token reuse off or on, not with one
// stored login or two at the server, not with a default profile or none. With
// no terminal the call fails with the no-terminal refusal.
func TestNoStoredLoginAnswersACallThatNamesNoUserOrAnEntry(t *testing.T) {
	calls := []struct {
		name string
		run  func(x *ownerFixture) error
	}{
		{"no --name", func(x *ownerFixture) error { _, err := x.callIn("c-test", "", "", "", nil); return err }},
		{"a --name that identifies no entry", func(x *ownerFixture) error { _, err := x.callIn("c-test", "kube", "", "", nil); return err }},
		{"the legacy token command", func(x *ownerFixture) error { _, err := x.shim("kube", ""); return err }},
	}
	for _, call := range calls {
		for _, reuse := range []bool{false, true} {
			for _, two := range []bool{false, true} {
				for _, withDefault := range []bool{false, true} {
					name := call.name + ", reuse " + map[bool]string{true: "on", false: "off"}[reuse] + ", " +
						map[bool]string{true: "two logins", false: "one login"}[two] + ", " + map[bool]string{true: "a default", false: "no default"}[withDefault]
					t.Run(name, func(t *testing.T) {
						x := newOwnerFixture(t, reuse, testrancher.Options{})
						x.entry("prod", "alice", "user-alice", false)
						logins := []string{}
						first, _ := x.stored("prod")
						logins = append(logins, first)
						if two {
							x.entry("dev", "bob", "user-bob", false)
							second, _ := x.stored("dev")
							logins = append(logins, second)
						}
						if withDefault {
							x.setDefault("prod")
						}
						x.forgetReads()
						err := call.run(x)
						ce, msg := refusal(t, err)
						assert.Equal(t, clierr.CodeAuth, ce.Code)
						assert.Contains(t, msg, "this call has no terminal to answer it")
						for _, login := range logins {
							assert.False(t, x.usedBearer(login), "no request carries a login stored with auth login")
						}
						assert.NotContains(t, x.store.reads(), "prod", "the stored login is not even read")
						assert.NotContains(t, x.store.reads(), "dev")
					})
				}
			}
		}
	}
}

// TestACallThatReachesSeveralPluginLoginsStoresNoPluginLogin asserts, with
// token reuse on and two plugin logins at the server, that a call that names
// no user signs in and keeps only the cluster token: no plugin login is created
// or refreshed. With no --name the call writes no cache record; a --name that
// identifies no entry, and the legacy token command, write one bound to the
// list of the two plugin logins, which is a miss once one of them is gone, and
// the call is then answered by the one that is left.
func TestACallThatReachesSeveralPluginLoginsStoresNoPluginLogin(t *testing.T) {
	setup := func(t *testing.T) *ownerFixture {
		t.Helper()
		x := newOwnerFixture(t, true, testrancher.Options{})
		x.entry("exec-login-alice", "alice", "user-alice", true)
		x.entry("exec-login-bob", "bob", "user-bob", true)
		return x
	}
	t.Run("no --name", func(t *testing.T) {
		x := setup(t)
		before := x.entryNames()
		owner, err := x.callIn("c-test", "", "", "carol", nil)
		require.NoError(t, err)
		assert.Equal(t, "user-carol", owner)
		assert.Equal(t, before, x.entryNames(), "no plugin login is created")
		assert.False(t, x.cachedIn("c-test", "", ""), "an unnamed call is never cached")
	})
	for _, call := range []struct {
		name string
		run  func(x *ownerFixture, signIn string) (string, error)
		slot string
	}{
		{"a --name that identifies no entry", func(x *ownerFixture, signIn string) (string, error) {
			return x.callIn("c-test", "kube", "", signIn, nil)
		}, "kube"},
		{"the legacy token command", func(x *ownerFixture, signIn string) (string, error) { return x.shim("kube", signIn) }, "legacy:kube"},
	} {
		t.Run(call.name, func(t *testing.T) {
			x := setup(t)
			before := x.entryNames()
			aliceBefore, _ := x.stored("exec-login-alice")
			owner, err := call.run(x, "carol")
			require.NoError(t, err)
			assert.Equal(t, "user-carol", owner)
			assert.Equal(t, before, x.entryNames(), "no plugin login is created")
			aliceAfter, _ := x.stored("exec-login-alice")
			assert.Equal(t, aliceBefore, aliceAfter, "no plugin login is refreshed")
			assert.True(t, x.cachedIn("c-test", call.slot, ""), "the token is cached")

			served, err := call.run(x, "")
			require.NoError(t, err, "served from the cache with no terminal")
			assert.Equal(t, "user-carol", served)

			x.removeEntry("exec-login-bob")
			after, err := call.run(x, "")
			require.NoError(t, err, "the plugin login that is left answers")
			assert.Equal(t, "user-alice", after, "the record bound to both plugin logins is a miss")
		})
	}
}

// TestASignInUnderAUserEntryWithNoRecordedUserStoresNoPluginLogin asserts, with
// token reuse on and a cluster, that a call whose --name identifies a user entry
// with no recorded user, no stored login and no --user-id signs in and keeps
// only the cluster token, the directory's entries unchanged; a --name that
// identifies a plugin login entry still signs in through pluginLogin, and an
// entry with no recorded user and a --user-id saves the plugin login under that
// user's name.
func TestASignInUnderAUserEntryWithNoRecordedUserStoresNoPluginLogin(t *testing.T) {
	t.Run("a user entry with no recorded user", func(t *testing.T) {
		x := newOwnerFixture(t, true, testrancher.Options{})
		x.entry("prod", "", "", false)
		owner, err := x.call("prod-c-test", "", "carol", nil)
		require.NoError(t, err)
		assert.Equal(t, "user-carol", owner)
		assert.Equal(t, []string{"prod"}, x.entryNames(), "no plugin login is saved")
		assert.True(t, x.cached("prod-c-test", ""), "the cluster token is cached")
	})
	t.Run("a plugin login entry the --name identifies", func(t *testing.T) {
		x := newOwnerFixture(t, true, testrancher.Options{})
		named := x.pluginEntry() + "-2"
		x.entry(named, "", "", true)
		owner, err := x.call(named+"-c-test", "", "carol", nil)
		require.NoError(t, err)
		assert.Equal(t, "user-carol", owner)
		login, s := x.stored(named)
		assert.NotEmpty(t, login, "the plugin login entry is logged in")
		assert.Equal(t, "user-carol", s.TokenUserID)
	})
	t.Run("a user entry with no recorded user and a --user-id", func(t *testing.T) {
		x := newOwnerFixture(t, true, testrancher.Options{})
		x.entry("prod", "", "", false)
		owner, err := x.call("prod-c-test", "user-carol", "carol", nil)
		require.NoError(t, err)
		assert.Equal(t, "user-carol", owner)
		login, s := x.stored(x.pluginEntryOf("user-carol"))
		assert.NotEmpty(t, login, "the plugin login is saved under the user's name")
		assert.Equal(t, "user-carol", s.TokenUserID)
	})
}

// TestAnIdentifiedEntryWithNoLoginFallsBackOnlyToItsRecordedUsersPluginLogin
// asserts, with token reuse on, plugin logins of alice and of bob at the server
// and a user entry with no stored login, that the entry falls back to a plugin
// login that records the user it records and to no other, whatever order the
// plugin logins sort in; an entry with no recorded user falls back to none
// without --user-id and, with it, only to that user's plugin login.
func TestAnIdentifiedEntryWithNoLoginFallsBackOnlyToItsRecordedUsersPluginLogin(t *testing.T) {
	setup := func(t *testing.T, recorded string) (*ownerFixture, string, string) {
		t.Helper()
		x := newOwnerFixture(t, true, testrancher.Options{})
		x.entry("exec-login-aaa", "bob", "user-bob", true)
		x.entry("exec-login-zzz", "alice", "user-alice", true)
		x.entry("profile", "", recorded, false)
		bob, _ := x.stored("exec-login-aaa")
		alice, _ := x.stored("exec-login-zzz")
		return x, alice, bob
	}
	t.Run("an entry that records alice", func(t *testing.T) {
		x, alice, bob := setup(t, "user-alice")
		owner, err := x.call("profile-c-test", "", "", nil)
		require.NoError(t, err)
		assert.Equal(t, "user-alice", owner)
		assert.True(t, x.usedBearer(alice))
		assert.False(t, x.usedBearer(bob), "bob's plugin login is never used for alice's entry")
	})
	t.Run("an entry that records no user, no --user-id", func(t *testing.T) {
		x, alice, bob := setup(t, "")
		_, err := x.call("profile-c-test", "", "", nil)
		ce, msg := refusal(t, err)
		assert.Equal(t, clierr.CodeAuth, ce.Code)
		assert.Contains(t, msg, "this call has no terminal to answer it")
		assert.False(t, x.usedBearer(alice))
		assert.False(t, x.usedBearer(bob))
	})
	t.Run("an entry that records no user, a --user-id", func(t *testing.T) {
		x, alice, bob := setup(t, "")
		owner, err := x.call("profile-c-test", "user-alice", "", nil)
		require.NoError(t, err)
		assert.Equal(t, "user-alice", owner)
		assert.True(t, x.usedBearer(alice))
		assert.False(t, x.usedBearer(bob))
	})
}

// TestARecordedUsersSignInIsCheckedInBothLanes asserts, for a call whose --name
// identifies a user entry that records alice, holds no login and has no
// --user-id, in the per-cluster sign-in (token reuse off) and the plugin login
// (on): as alice it succeeds and, with reuse on, saves exec-login-<host>
// recording alice and with reuse off no plugin login; as another user it is
// refused AUTH with nothing cached, no plugin login saved, the created tokens
// revoked and the text naming the recorded user with the way inside the
// kubeconfig first; creates that name no owner are refused in the plugin login
// lane and checked by the owner request in the other.
func TestARecordedUsersSignInIsCheckedInBothLanes(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		lane := map[bool]string{false: "per-cluster sign-in", true: "plugin login"}[reuse]
		t.Run(lane+", the recorded user", func(t *testing.T) {
			x := newOwnerFixture(t, reuse, testrancher.Options{})
			x.entry("prod", "", "user-alice", false)
			owner, err := x.call("prod-c-test", "", "alice", nil)
			require.NoError(t, err)
			assert.Equal(t, "user-alice", owner)
			assert.True(t, x.cached("prod-c-test", ""))
			if reuse {
				login, s := x.stored(x.pluginEntry())
				assert.NotEmpty(t, login, "the plugin login keeps the name without the user")
				assert.Equal(t, "user-alice", s.TokenUserID, "and records the user")
				return
			}
			assert.Equal(t, []string{"prod"}, x.entryNames(), "no plugin login is saved")
		})
		t.Run(lane+", another user", func(t *testing.T) {
			x := newOwnerFixture(t, reuse, testrancher.Options{})
			x.entry("prod", "", "user-alice", false)
			_, err := x.call("prod-c-test", "", "carol", nil)
			ce, msg := refusal(t, err)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			assert.Contains(t, msg, "server entry 'prod', which this exec block names with --name, records user 'user-alice'")
			assert.True(t, strings.HasSuffix(msg, "set --name in the exec block to an entry of the user who signed in, or sign in as 'user-alice'"), msg)
			assert.False(t, x.cached("prod-c-test", ""), "nothing is cached")
			assert.Equal(t, []string{"prod"}, x.entryNames(), "no plugin login is saved")
			x.assertEveryCreatedTokenIsRevoked()
		})
		t.Run(lane+", a --user-id that differs from the recorded user", func(t *testing.T) {
			x := newOwnerFixture(t, reuse, testrancher.Options{})
			x.entry("prod", "", "user-alice", false)
			_, err := x.call("prod-c-test", "user-bob", "bob", nil)
			ce, msg := refusal(t, err)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			assert.Contains(t, msg, "server entry 'prod' records Rancher user 'user-alice'")
			assert.Empty(t, x.seen(), "refused before any request")
		})
	}
	t.Run("plugin login, the cluster token of another owner", func(t *testing.T) {
		x := newOwnerFixture(t, true, testrancher.Options{ScopedCreateOwner: new("user-mallory")})
		x.entry("prod", "", "user-alice", false)
		_, err := x.call("prod-c-test", "", "alice", nil)
		ce, msg := refusal(t, err)
		assert.Equal(t, clierr.CodeAuth, ce.Code)
		assert.Contains(t, msg, "records user 'user-alice'")
		assert.False(t, x.cached("prod-c-test", ""))
		assert.Equal(t, []string{"prod"}, x.entryNames(), "no plugin login is saved")
		x.assertEveryCreatedTokenIsRevoked()
	})
	t.Run("plugin login, creates that name no owner", func(t *testing.T) {
		x := newOwnerFixture(t, true, testrancher.Options{DerivedCreateOwner: new(""), ScopedCreateOwner: new("")})
		x.entry("prod", "", "user-alice", false)
		_, err := x.call("prod-c-test", "", "alice", nil)
		ce, msg := refusal(t, err)
		assert.Equal(t, clierr.CodeAuth, ce.Code)
		assert.Contains(t, msg, "named no owner")
		assert.False(t, x.cached("prod-c-test", ""))
		assert.Equal(t, []string{"prod"}, x.entryNames(), "no plugin login is saved")
		assert.GreaterOrEqual(t, x.revoked(), 1)
	})
	t.Run("per-cluster sign-in, creates that name no owner", func(t *testing.T) {
		x := newOwnerFixture(t, false, testrancher.Options{DerivedCreateOwner: new(""), ScopedCreateOwner: new("")})
		x.entry("prod", "", "user-alice", false)
		_, err := x.call("prod-c-test", "", "carol", nil)
		ce, _ := refusal(t, err)
		assert.Equal(t, clierr.CodeAuth, ce.Code, "the owner request names carol")
		assert.NotEmpty(t, x.ownerReviews(), "the sign-in lane asks the owner request")
		assert.False(t, x.cached("prod-c-test", ""))
	})
}

// TestATypedAuthProviderIsComparedWithTheEntrysRecordedOneOnlyWithAUserID
// asserts that --auth-provider that differs from the auth config the identified
// entry records is refused before any request when --user-id is set, and that
// without --user-id the typed value is a provider name, which the call does not
// compare with the recorded auth config.
func TestATypedAuthProviderIsComparedWithTheEntrysRecordedOneOnlyWithAUserID(t *testing.T) {
	t.Run("with --user-id", func(t *testing.T) {
		x := newOwnerFixture(t, false, testrancher.Options{})
		x.entry("prod", "", "user-alice", false)
		cfg, err := config.Load(config.FilePath(x.dir))
		require.NoError(t, err)
		s := cfg.Servers["prod"]
		s.TokenAuthConfig = "corp-ldap"
		cfg.Servers["prod"] = s
		require.NoError(t, cfg.Write())
		_, _, err = x.callWith(authCall{cluster: "c-test", name: "prod-c-test", userID: "user-alice", authConfig: "openldap"})
		ce, msg := refusal(t, err)
		assert.Equal(t, clierr.CodeAuth, ce.Code)
		assert.Contains(t, msg, "records auth config 'corp-ldap'")
		assert.Empty(t, x.seen(), "no request is made")
	})
	t.Run("without --user-id", func(t *testing.T) {
		recorded := func(authConfig string) *ownerFixture {
			x := newOwnerFixture(t, false, testrancher.Options{})
			x.entry("prod", "", "user-alice", false)
			cfg, err := config.Load(config.FilePath(x.dir))
			require.NoError(t, err)
			s := cfg.Servers["prod"]
			s.TokenAuthConfig = authConfig
			cfg.Servers["prod"] = s
			require.NoError(t, cfg.Write())
			return x
		}
		x := recorded("local")
		owner, err := x.call("prod-c-test", "", "alice", nil)
		require.NoError(t, err, "the typed provider name is not compared with the recorded auth config")
		assert.Equal(t, "user-alice", owner)

		x = recorded("corp-ldap")
		_, err = x.call("prod-c-test", "", "alice", nil)
		ce, msg := refusal(t, err)
		assert.Equal(t, clierr.CodeAuth, ce.Code)
		assert.Contains(t, msg, "the sign-in was made through auth config 'local', not 'corp-ldap'", "the sign-in is checked against the recorded auth config")
		assert.NotEmpty(t, x.seen(), "the call is not refused before the sign-in")
	})
}

// TestAPluginLoginOfOneUserIsNotWrittenOverByAnotherUsersProfile asserts that
// exec-login-<host>, which records alice, is not written over by a call under a
// profile that records bob and has no login: the call signs in per cluster as
// bob, alice's plugin login is as it was, and the next miss, after the cached
// token expires, signs in again. The no-terminal text of such a call names the
// recorded user.
func TestAPluginLoginOfOneUserIsNotWrittenOverByAnotherUsersProfile(t *testing.T) {
	x := newOwnerFixture(t, true, testrancher.Options{})
	x.entry(x.pluginEntry(), "alice", "user-alice", true)
	x.entry("bob-profile", "", "user-bob", false)
	aliceBefore, entryBefore := x.stored(x.pluginEntry())
	names := x.entryNames()

	_, err := x.call("bob-profile-c-test", "", "", nil)
	_, msg := refusal(t, err)
	assert.Contains(t, msg, "user-bob", "the no-terminal text names the recorded user")

	owner, err := x.call("bob-profile-c-test", "", "bob", nil)
	require.NoError(t, err)
	assert.Equal(t, "user-bob", owner)
	aliceAfter, entryAfter := x.stored(x.pluginEntry())
	assert.Equal(t, aliceBefore, aliceAfter, "alice's plugin login is as it was")
	assert.Equal(t, entryBefore, entryAfter)
	assert.Equal(t, names, x.entryNames(), "no plugin login is saved")

	logins := len(x.f.LoginRecords())
	require.NoError(t, os.Remove(filepath.Join(x.dir, "token-cache.yaml")), "the cached token expired")
	_, err = x.call("bob-profile-c-test", "", "bob", nil)
	require.NoError(t, err)
	assert.Greater(t, len(x.f.LoginRecords()), logins, "the next miss signs in again")
}
