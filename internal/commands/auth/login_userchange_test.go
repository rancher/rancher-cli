package auth

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/token"
	"github.com/rancher/rancher-cli/internal/ui"
)

// userChangeFixture is a Rancher with two local users and a directory with
// the profile prod.
type userChangeFixture struct {
	t     *testing.T
	f     *testrancher.Facade
	dir   string
	store config.CredStore
	srv   *httptest.Server
	cmd   *loginCmd
}

func newUserChangeFixture(t *testing.T) *userChangeFixture {
	t.Helper()
	return newUserChangeFixtureOn(t, testrancher.New(testrancher.Options{Users: []testrancher.User{
		{Name: "alice", Password: "pw", UserID: "user-alice"},
		{Name: "bob", Password: "pw", UserID: "user-bob"},
	}}))
}

// newUserChangeFixtureOn is the fixture over the Rancher f.
func newUserChangeFixtureOn(t *testing.T, f *testrancher.Facade) *userChangeFixture {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "prod", srv.URL, "", true)
	return &userChangeFixture{t: t, f: f, dir: dir, store: store, srv: srv, cmd: newPlainLoginCmd(dir, store)}
}

// signInInput is a login to prod through the local auth config.
func signInInput() cmdtest.Input {
	return cmdtest.Input{Str: map[string]string{"auth-provider": "local"}, Pos: []string{"prod"}}
}

// signIn logs in to prod through the local auth config as user and returns
// the result's warnings.
func (x *userChangeFixture) signIn(user string) []string {
	x.t.Helper()
	res, err := x.cmd.Execute(x.t.Context(), signInInput(), ui.New(&bytes.Buffer{}, newLineReader(user, "pw"), false, true))
	require.NoError(x.t, err)
	return res.Warnings
}

// refusedSignIn logs in to prod as user and returns the refusal.
func (x *userChangeFixture) refusedSignIn(user string) *clierr.Error {
	x.t.Helper()
	_, err := x.cmd.Execute(x.t.Context(), signInInput(), ui.New(&bytes.Buffer{}, newLineReader(user, "pw"), false, true))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(x.t, ok, "got %v", err)
	return ce
}

// pasteInput is a login to prod with a token stored without asking the server
// who owns it.
func pasteInput() cmdtest.Input {
	return cmdtest.Input{Flag: map[string]bool{"token-stdin": true, "no-verify": true}, Pos: []string{"prod"}}
}

// pasteToken logs in to prod with a token that is stored without asking the
// server who owns it, so the profile records no user.
func (x *userChangeFixture) pasteToken() {
	x.t.Helper()
	_, err := x.cmd.Execute(x.t.Context(), pasteInput(), cmdtest.StdinPrompter("id:secret"))
	require.NoError(x.t, err)
}

// extDeletes counts the DELETE requests of ext tokens the server received.
func (x *userChangeFixture) extDeletes() int {
	n := 0
	for _, r := range x.f.DeleteRequests() {
		if r.Kind == "ext" {
			n++
		}
	}
	return n
}

// TestALoginAsAnotherUserIsRefusedAndRevokesItsToken asserts a login as
// another user onto a profile that records a user is refused after the
// sign-in with AUTH, names both users and the login under another name, stores
// nothing, keeps the profile's user and revokes the token it created.
func TestALoginAsAnotherUserIsRefusedAndRevokesItsToken(t *testing.T) {
	t.Parallel()
	x := newUserChangeFixture(t)
	x.signIn("alice")
	before := x.extDeletes()
	ce := x.refusedSignIn("bob")
	assert.Equal(t, clierr.CodeAuth, ce.Code)
	require.ErrorContains(t, ce, "this login is for Rancher user user-bob, but profile 'prod' records Rancher user user-alice and a login cannot change a profile's user; nothing was stored")
	require.ErrorContains(t, ce, clierr.NewCommand(config.LoginWords).Placeholder("<new-name>").FlagValue("--url", config.CanonicalServerIdentity(x.srv.URL)).String())
	assert.Equal(t, "user-alice", x.recordedUser())
	assert.Equal(t, before+1, x.extDeletes(), "the token the refused login created is revoked")
}

// TestARefusedUserChangeThatLeavesNothingNamesNoRecovery asserts that the
// refusal of a login as another user, which revokes the token it created and
// stores nothing, has an empty recovery and no recover line in its text: the
// login again under the same name would be refused again.
func TestARefusedUserChangeThatLeavesNothingNamesNoRecovery(t *testing.T) {
	t.Parallel()
	x := newUserChangeFixture(t)
	x.signIn("alice")
	ce := x.refusedSignIn("bob")
	require.ErrorContains(t, ce, "a login cannot change a profile's user")
	assertNoRecovery(t, ce)
}

// TestARefusedUserChangeThatLeavesATokenNamesOnlyItsDelete asserts that the
// refusal of a login as another user whose token could not be revoked names,
// in its recovery, only that token's delete, run by its owner or an
// administrator, and never the same login, which is refused again: not in
// the recovery and not as the hint. The docs say an empty recovery means the
// same login is refused again.
func TestARefusedUserChangeThatLeavesATokenNamesOnlyItsDelete(t *testing.T) {
	t.Parallel()
	f := testrancher.New(testrancher.Options{Users: []testrancher.User{
		{Name: "alice", Password: "pw", UserID: "user-alice"},
		{Name: "bob", Password: "pw", UserID: "user-bob"},
	}})
	var refuseDeletes atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuseDeletes.Load() && r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, token.ExtTokensPath+"/") {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		f.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "prod", srv.URL, "", true)
	x := &userChangeFixture{t: t, f: f, dir: dir, store: store, srv: srv, cmd: newPlainLoginCmd(dir, store)}
	x.signIn("alice")
	refuseDeletes.Store(true)
	ce := x.refusedSignIn("bob")
	require.ErrorContains(t, ce, "a login cannot change a profile's user")
	d, ok := ce.Details.(clierr.LoginFailureDetails)
	require.True(t, ok, "a login failure: %T", ce.Details)
	var left *clierr.TokenFate
	for _, f := range []*clierr.TokenFate{d.SessionToken, d.DerivedToken, d.ClusterToken} {
		if f != nil && f.Cleanup != nil && f.Cleanup.Result != clierr.ResultRevoked && f.Cleanup.Result != clierr.ResultAlreadyGone {
			require.Nil(t, left, "one token is left")
			left = f
		}
	}
	require.NotNil(t, left, "the ext token whose delete the server refused is left")
	require.NotNil(t, left.Ref)
	require.Equal(t, clierr.TokenKindExt, left.Ref.Kind)
	// prod, the default profile, records alice: a command run through it, or
	// through the invocation's profile, goes out as alice and cannot delete
	// bob's token. Every command names the profile of bob's new login.
	recovery := clierr.ExpandRemediesProfile(d.Recovery, "", " --profile 'prod'")
	assert.Equal(t, "no credential was stored; log in to a profile as the token's owner or an administrator (<new-name> stands for its name), then read ext/"+left.Ref.Name+
		" with: rancher --profile <new-name> get token '"+left.Ref.Name+"' -o yaml; then preview its delete with: rancher --profile <new-name> delete token '"+left.Ref.Name+"' --dry-run"+
		"; if the read's metadata.uid is '"+left.Ref.UID+"' and the preview's resourceVersion equals the read's metadata.resourceVersion, run the same delete without --dry-run, with the gate flags its preview lists and --profile <new-name>", recovery)
	message := clierr.ExpandRemedies(ce.Message, "")
	assert.Contains(t, message, "<new-name> stands for a name of your choice; to keep both, log in under another name with: rancher auth login <new-name> --url '"+srv.URL+"'",
		"the refusal names the login of the profile the recovery runs with")
	assert.NotContains(t, recovery, "auth login", "the same login is refused again")
	assert.NotContains(t, recovery, "log in again")
	assert.NotContains(t, ce.Hint, "auth login", "the same login is refused again")
	assert.Equal(t, "user-alice", x.recordedUser())

	for _, doc := range []string{filepath.Join("..", "..", "..", "skills", "rancher", "references", "auth.md"), filepath.Join("..", "..", "..", "REFERENCE.md")} {
		b, err := os.ReadFile(doc)
		require.NoError(t, err)
		text := strings.Join(strings.Fields(string(b)), " ")
		switch filepath.Base(doc) {
		case "auth.md":
			assert.Contains(t, text, "An empty `details.recovery` means nothing was left behind and the same login is refused again", doc)
		default:
			assert.Contains(t, text, "When nothing is left behind, `details.recovery` is empty, because the same login would be refused again. "+
				"When the token could not be revoked, `details.recovery` has only the command that deletes that token, to be run by its owner or an administrator.", doc)
		}
	}
}

// assertNoRecovery asserts ce is a login failure that left nothing behind -
// every token it created revoked, no credential and no config entry to clear -
// whose recovery is empty and whose text has no recover line.
func assertNoRecovery(t *testing.T, ce *clierr.Error) {
	t.Helper()
	d, ok := ce.Details.(clierr.LoginFailureDetails)
	require.True(t, ok, "a login failure: %T", ce.Details)
	for _, f := range []*clierr.TokenFate{d.SessionToken, d.DerivedToken, d.ClusterToken} {
		if f != nil && f.Cleanup != nil {
			assert.Equal(t, clierr.ResultRevoked, f.Cleanup.Result)
		}
	}
	assert.Nil(t, d.CredentialRecovery)
	assert.Nil(t, d.ConfigRecovery)
	assert.Empty(t, d.Recovery, "the same login is refused again")
	for _, line := range d.TextDetails() {
		assert.NotContains(t, line.String(), "recover:")
	}
}

// TestALoginAsTheSameUserRenewsWithNoWarning asserts a re-login as the user
// the profile records renews it with no warning.
func TestALoginAsTheSameUserRenewsWithNoWarning(t *testing.T) {
	t.Parallel()
	x := newUserChangeFixture(t)
	x.signIn("alice")
	assert.Empty(t, x.signIn("alice"))
	assert.Equal(t, "user-alice", x.recordedUser())
}

// TestALoginAfterALogoutKeepsTheProfileUser asserts a logout leaves the
// profile's user recorded: a login as another user is still refused, and a
// login as that user renews the profile.
func TestALoginAfterALogoutKeepsTheProfileUser(t *testing.T) {
	t.Parallel()
	x := newUserChangeFixture(t)
	x.signIn("alice")
	_, err := (&logoutCmd{dir: x.dir}).Execute(t.Context(), cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
	require.NoError(t, err)
	assert.Equal(t, clierr.CodeAuth, x.refusedSignIn("bob").Code)
	x.signIn("alice")
	assert.Equal(t, "user-alice", x.recordedUser())
}

// TestAProfileWithNoKnownUserGainsOneOnce asserts a profile that records no
// user (a token stored without checking it) gains the user of the next login
// that knows one, and then keeps it; a login whose user is not known onto a
// profile that records one is refused without the --no-verify re-run hint,
// and its remedy is the login without --no-verify, which lets the server name
// the user. Mutation: give that refusal the remedy of another user's login.
func TestAProfileWithNoKnownUserGainsOneOnce(t *testing.T) {
	t.Parallel()
	x := newUserChangeFixture(t)
	x.pasteToken()
	assert.Empty(t, x.recordedUser())
	x.signIn("alice")
	assert.Equal(t, "user-alice", x.recordedUser(), "the profile gains the user")
	assert.Equal(t, clierr.CodeAuth, x.refusedSignIn("bob").Code, "and keeps it")

	_, err := x.cmd.Execute(t.Context(), pasteInput(), cmdtest.StdinPrompter("id:secret"))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, clierr.CodeAuth, ce.Code)
	require.ErrorContains(t, ce, "the user of this login is not known, but profile 'prod' records Rancher user user-alice")
	assert.NotContains(t, ce.Message, "re-run with --no-verify")
	require.ErrorContains(t, ce, "to let the server name the user, log in without --no-verify: "+
		clierr.NewCommand(config.LoginWords).Arg("prod").Flag("--token-stdin").String())
	assert.NotContains(t, ce.Message, "<new-name>", "the user may be the profile's own: no other name is offered")
	assert.Equal(t, "user-alice", x.recordedUser())
}

// afterPassword is a prompter that runs fn when the password is asked for:
// another process's login landing while this one waits for its sign-in.
type afterPassword struct {
	runtime.Prompter
	fn func()
}

func (p afterPassword) PromptSecret(ctx context.Context, label string) (string, error) {
	p.fn()
	return p.Prompter.PromptSecret(ctx, label)
}

// TestTheUserCheckReadsTheProfileUnderTheConfigLock asserts the user a login
// is checked against is the one the profile records when the login commits,
// not the one it recorded before the sign-in: a write of another process
// that lands in between is the one the refusal names.
func TestTheUserCheckReadsTheProfileUnderTheConfigLock(t *testing.T) {
	t.Parallel()
	x := newUserChangeFixture(t)
	x.signIn("bob")
	p := afterPassword{Prompter: ui.New(&bytes.Buffer{}, newLineReader("bob", "pw"), false, true), fn: func() {
		cfg, err := config.Load(config.FilePath(x.dir))
		require.NoError(t, err)
		s := cfg.Entry("prod")
		s.User = config.UserByID("user-carol")
		cmdtest.SetEntry(cfg, "prod", s)
		require.NoError(t, cfg.Write())
	}}
	_, err := x.cmd.Execute(t.Context(), signInInput(), p)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, clierr.CodeAuth, ce.Code)
	require.ErrorContains(t, ce, "records Rancher user user-carol")
	assert.Equal(t, "user-carol", x.recordedUser())
}

// TestAFailedRenewalKeepsTheProfileUser asserts a renewal whose credential
// cannot be saved fails and leaves the profile's user as it was.
func TestAFailedRenewalKeepsTheProfileUser(t *testing.T) {
	t.Parallel()
	x := newUserChangeFixture(t)
	x.signIn("alice")
	failing := &loginCmd{dir: x.dir, newStore: func(string, string) (config.CredStore, string, error) {
		return cmdtest.SetErrStore{CredStore: x.store, SetErr: errors.New("keychain refused")}, "", nil
	}}
	_, err := failing.Execute(t.Context(), signInInput(), ui.New(&bytes.Buffer{}, newLineReader("alice", "pw"), false, true))
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, "user-alice", x.recordedUser())
}

// withOwnerCheck makes the fixture's owner check answer user for a pasted
// token.
func (x *userChangeFixture) withOwnerCheck(user string) {
	x.cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) {
		return provider.TokenOwner{UserID: user}, nil
	}
}

// TestACredentialOfAnotherKindNeedsTheProfileNameTyped asserts a login with
// no name typed onto the default profile prod, which holds a credential of
// another kind: a pasted token onto a derived token is refused with
// VALIDATION, stores nothing and revokes nothing (the pasted token is not the
// CLI's to revoke); a sign-in onto a pasted token is refused the same way
// and revokes the token it created. With the name typed the pasted token
// replaces the sign-in's, and a logged-out profile takes either kind with no
// name typed. Mutation: drop the credential-kind refusal (the first row then
// stores the pasted token).
func TestACredentialOfAnotherKindNeedsTheProfileNameTyped(t *testing.T) {
	t.Parallel()
	pasteNoName := cmdtest.Input{Flag: map[string]bool{"token-stdin": true}}
	t.Run("a pasted token onto a derived token", func(t *testing.T) {
		t.Parallel()
		x := newUserChangeFixture(t)
		x.withOwnerCheck("user-alice")
		x.signIn("alice")
		before, deletes := x.storedToken(), len(x.f.DeleteRequests())
		_, err := x.cmd.Execute(t.Context(), pasteNoName, cmdtest.StdinPrompter("id:pasted"))
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "got %v", err)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		require.ErrorContains(t, ce, "this login has a pasted API token, but profile 'prod' (the default profile) has a derived token; "+
			"a different kind of credential replaces it only when the profile name is the argument of the command; nothing was stored")
		require.ErrorContains(t, ce, clierr.NewCommand(config.LoginWords).Arg("prod").String())
		assert.Equal(t, before, x.storedToken(), "nothing was stored")
		assert.Len(t, x.f.DeleteRequests(), deletes, "a pasted token is never revoked")
	})
	t.Run("a sign-in onto a pasted token", func(t *testing.T) {
		t.Parallel()
		x := newUserChangeFixture(t)
		x.withOwnerCheck("user-alice")
		_, err := x.cmd.Execute(t.Context(), cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{"prod"}}, cmdtest.StdinPrompter("id:pasted"))
		require.NoError(t, err)
		deletes := x.extDeletes()
		_, err = x.cmd.Execute(t.Context(), cmdtest.Input{Str: map[string]string{"auth-provider": "local"}},
			ui.New(&bytes.Buffer{}, newLineReader("alice", "pw"), false, true))
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "got %v", err)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		require.ErrorContains(t, ce, "this login has a derived token, but profile 'prod' (the default profile) has a pasted API token")
		assert.Equal(t, "id:pasted", x.storedToken(), "nothing was stored")
		assert.Equal(t, deletes+1, x.extDeletes(), "the token the refused login created is revoked")
	})
	t.Run("the name typed", func(t *testing.T) {
		t.Parallel()
		x := newUserChangeFixture(t)
		x.withOwnerCheck("user-alice")
		x.signIn("alice")
		_, err := x.cmd.Execute(t.Context(), cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{"prod"}}, cmdtest.StdinPrompter("id:pasted"))
		require.NoError(t, err)
		assert.Equal(t, "id:pasted", x.storedToken(), "the pasted token replaces the sign-in's")
	})
	t.Run("a logged-out profile", func(t *testing.T) {
		t.Parallel()
		x := newUserChangeFixture(t)
		x.withOwnerCheck("user-alice")
		x.signIn("alice")
		_, err := (&logoutCmd{dir: x.dir}).Execute(t.Context(), cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
		require.NoError(t, err)
		_, err = x.cmd.Execute(t.Context(), pasteNoName, cmdtest.StdinPrompter("id:pasted"))
		require.NoError(t, err)
		assert.Equal(t, "id:pasted", x.storedToken())
	})
}

// TestALoginWithNoNameTypedSaysWhichProfileItRenews asserts a login with no
// name typed prints, before its first prompt, the profile it renews and that
// profile's user, and the login under another name; a login with the name
// typed, and one with --token-stdin, print none. Mutation: drop the notice.
func TestALoginWithNoNameTypedSaysWhichProfileItRenews(t *testing.T) {
	t.Parallel()
	notice := "logging in again to profile 'prod' (Rancher user user-alice); a login as another user is refused"
	for _, tc := range []struct {
		name   string
		in     cmdtest.Input
		lines  []string
		notice bool
	}{
		{"no name typed", cmdtest.Input{Str: map[string]string{"auth-provider": "local"}}, []string{"alice", "pw"}, true},
		{"the name typed", signInInput(), []string{"alice", "pw"}, false},
		{"--token-stdin", cmdtest.Input{Flag: map[string]bool{"token-stdin": true}}, []string{"id:pasted"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := newUserChangeFixture(t)
			x.withOwnerCheck("user-alice")
			x.signIn("alice")
			var out bytes.Buffer
			_, _ = x.cmd.Execute(t.Context(), tc.in, ui.New(&out, newLineReader(tc.lines...), false, true))
			got := out.String()
			if !tc.notice {
				assert.NotContains(t, got, "logging in again to profile")
				return
			}
			at := strings.Index(got, notice)
			require.GreaterOrEqual(t, at, 0, "the notice is printed: %q", got)
			assert.Contains(t, got, clierr.NewCommand(config.LoginWords).Placeholder("<new-name>").String())
			prompt := strings.Index(got, "Enter username")
			require.GreaterOrEqual(t, prompt, 0, "the sign-in prompts: %q", got)
			assert.Less(t, at, prompt, "before the first prompt")
		})
	}
}
