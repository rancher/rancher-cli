package auth

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// authConfigChangeFixture is a Rancher with two LDAP auth configs, each with
// alice and bob under passwords of their own, and a directory with the profile
// prod.
type authConfigChangeFixture struct {
	t     *testing.T
	dir   string
	store config.CredStore
	srv   *httptest.Server
	cmd   *loginCmd
}

func newAuthConfigChangeFixture(t *testing.T) *authConfigChangeFixture {
	t.Helper()
	users := func(config string) []testrancher.User {
		return []testrancher.User{
			{Name: "alice", Password: "pw-" + config, UserID: "user-alice"},
			{Name: "bob", Password: "pw-" + config, UserID: "user-bob"},
		}
	}
	f := testrancher.New(testrancher.Options{AuthConfigs: []testrancher.AuthConfig{
		{Name: "corp-ldap", Type: "openLdapProvider", Users: users("corp-ldap")},
		{Name: "openldap", Type: "openLdapProvider", Users: users("openldap")},
	}})
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "prod", srv.URL, "", true)
	return &authConfigChangeFixture{t: t, dir: dir, store: store, srv: srv, cmd: newPlainLoginCmd(dir, store)}
}

// signIn logs in to prod through authConfig as user and returns the result's
// warnings.
func (x *authConfigChangeFixture) signIn(authConfig, user string) []string {
	x.t.Helper()
	in := cmdtest.Input{Str: map[string]string{"auth-provider": authConfig}, Pos: []string{"prod"}}
	res, err := x.cmd.Execute(x.t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader(user, "pw-"+authConfig), false, true))
	require.NoError(x.t, err)
	return res.Warnings
}

// refusedSignIn logs in to prod through authConfig as user and returns the
// refusal.
func (x *authConfigChangeFixture) refusedSignIn(authConfig, user string) *clierr.Error {
	x.t.Helper()
	in := cmdtest.Input{Str: map[string]string{"auth-provider": authConfig}, Pos: []string{"prod"}}
	_, err := x.cmd.Execute(x.t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader(user, "pw-"+authConfig), false, true))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(x.t, ok, "got %v", err)
	return ce
}

// pasteToken logs in to prod with a token that is stored without asking the
// server about it, and returns the error.
func (x *authConfigChangeFixture) pasteToken() error {
	x.t.Helper()
	in := cmdtest.Input{Flag: map[string]bool{"token-stdin": true, "no-verify": true}, Pos: []string{"prod"}}
	_, err := x.cmd.Execute(x.t.Context(), in, cmdtest.StdinPrompter("id:secret"))
	return err
}

func (x *authConfigChangeFixture) recorded() (user, authConfig string) {
	x.t.Helper()
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(x.t, err)
	return cfg.Entry("prod").User.ID, cfg.Entry("prod").AuthConfig
}

// TestALoginRecordsTheAuthConfigItsTokenWasMadeThrough asserts a sign-in
// records the auth config the token create named on the profile, along with
// its owner.
func TestALoginRecordsTheAuthConfigItsTokenWasMadeThrough(t *testing.T) {
	t.Parallel()
	x := newAuthConfigChangeFixture(t)
	x.signIn("corp-ldap", "alice")
	user, authConfig := x.recorded()
	assert.Equal(t, "user-alice", user)
	assert.Equal(t, "corp-ldap", authConfig)
}

// TestAPastedTokenOfAnUnknownUserKeepsTheRecordedAuthConfig asserts a pasted
// token stored without checking it, onto a profile that records a user and
// an auth config, is refused, and the profile keeps both.
func TestAPastedTokenOfAnUnknownUserKeepsTheRecordedAuthConfig(t *testing.T) {
	t.Parallel()
	x := newAuthConfigChangeFixture(t)
	x.signIn("corp-ldap", "alice")
	ce, ok := errors.AsType[*clierr.Error](x.pasteToken())
	require.True(t, ok)
	assert.Equal(t, clierr.CodeAuth, ce.Code)
	user, authConfig := x.recorded()
	assert.Equal(t, "user-alice", user)
	assert.Equal(t, "corp-ldap", authConfig)
}

// TestAReLoginThroughAnotherAuthConfigIsRefused asserts a login that keeps
// the user and signs in through another auth config is refused with AUTH,
// names both auth configs, names no recovery when it leaves nothing behind,
// and the profile keeps the one it recorded; a login through the recorded one
// renews the profile.
func TestAReLoginThroughAnotherAuthConfigIsRefused(t *testing.T) {
	t.Parallel()
	x := newAuthConfigChangeFixture(t)
	x.signIn("corp-ldap", "alice")
	ce := x.refusedSignIn("openldap", "alice")
	assert.Equal(t, clierr.CodeAuth, ce.Code)
	require.ErrorContains(t, ce, "this login signed in through auth config 'openldap', but profile 'prod' records auth config 'corp-ldap' and a login cannot change a profile's auth config; nothing was stored")
	assertNoRecovery(t, ce)
	_, authConfig := x.recorded()
	assert.Equal(t, "corp-ldap", authConfig)
	assert.Empty(t, x.signIn("corp-ldap", "alice"), "the recorded auth config renews the profile with no warning")
}

// TestAReLoginThatChangesTheUserAndTheAuthConfigNamesTheUser asserts a login
// as another user through another auth config is refused for the user.
func TestAReLoginThatChangesTheUserAndTheAuthConfigNamesTheUser(t *testing.T) {
	t.Parallel()
	x := newAuthConfigChangeFixture(t)
	x.signIn("corp-ldap", "alice")
	ce := x.refusedSignIn("openldap", "bob")
	assert.Equal(t, clierr.CodeAuth, ce.Code)
	require.ErrorContains(t, ce, "a login cannot change a profile's user")
	user, authConfig := x.recorded()
	assert.Equal(t, "user-alice", user)
	assert.Equal(t, "corp-ldap", authConfig)
}

// TestAnUnrecordedAuthConfigIsGainedOnceAndKeptAfterALogout asserts a
// profile that records no auth config gains the one of the next sign-in, and
// that a logout keeps the recorded auth config: a login through another one
// after it is refused.
func TestAnUnrecordedAuthConfigIsGainedOnceAndKeptAfterALogout(t *testing.T) {
	t.Parallel()
	t.Run("the old login recorded none", func(t *testing.T) {
		t.Parallel()
		x := newAuthConfigChangeFixture(t)
		require.NoError(t, x.pasteToken())
		x.signIn("openldap", "alice")
		user, authConfig := x.recorded()
		assert.Equal(t, "user-alice", user)
		assert.Equal(t, "openldap", authConfig)
	})
	t.Run("after a logout", func(t *testing.T) {
		t.Parallel()
		x := newAuthConfigChangeFixture(t)
		x.signIn("corp-ldap", "alice")
		_, err := (&logoutCmd{dir: x.dir}).Execute(t.Context(), cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
		require.NoError(t, err)
		_, authConfig := x.recorded()
		assert.Equal(t, "corp-ldap", authConfig, "a logout keeps the recorded auth config as it keeps the owner")
		assert.Equal(t, clierr.CodeAuth, x.refusedSignIn("openldap", "alice").Code)
	})
}

// TestAFailedRenewalKeepsTheRecordedAuthConfig asserts a renewal whose
// credential cannot be saved fails, and the profile keeps the auth config it
// recorded.
func TestAFailedRenewalKeepsTheRecordedAuthConfig(t *testing.T) {
	t.Parallel()
	x := newAuthConfigChangeFixture(t)
	x.signIn("corp-ldap", "alice")
	failing := &loginCmd{dir: x.dir, newStore: func(string, string) (config.CredStore, string, error) {
		return cmdtest.SetErrStore{CredStore: x.store, SetErr: errors.New("keychain refused")}, "", nil
	}}
	in := cmdtest.Input{Str: map[string]string{"auth-provider": "corp-ldap"}, Pos: []string{"prod"}}
	_, err := failing.Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("alice", "pw-corp-ldap"), false, true))
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	_, authConfig := x.recorded()
	assert.Equal(t, "corp-ldap", authConfig, "the failed login wrote the previous auth config back")
}
