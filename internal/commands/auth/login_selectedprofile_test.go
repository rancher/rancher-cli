package auth

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// selectedLoginFixture is the user change fixture over a Rancher the test can
// read the requests of, with the login command given --profile prod.
func selectedLoginFixture(t *testing.T) (*userChangeFixture, *testrancher.Facade) {
	t.Helper()
	f := testrancher.New(testrancher.Options{Users: []testrancher.User{
		{Name: "alice", Password: "pw", UserID: "user-alice"},
		{Name: "bob", Password: "pw", UserID: "user-bob"},
	}})
	x := newUserChangeFixtureOn(t, f)
	x.signIn("alice")
	x.cmd.selection = config.Selection{Name: "prod", Source: config.SelectedByFlag}
	return x, f
}

// signInSelected logs in as user with no name typed, the entry coming from the
// profile the run names.
func (x *userChangeFixture) signInSelected(user string) (runtime.Result, error) {
	x.t.Helper()
	in := cmdtest.Input{Str: map[string]string{"auth-provider": "local"}}
	return x.cmd.Execute(x.t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader(user, "pw"), false, true))
}

// storedToken is the login token of prod in the file store.
func (x *userChangeFixture) storedToken() string {
	x.t.Helper()
	tok, err := x.store.GetToken(config.ServerRef{Name: "prod", URL: x.srv.URL})
	require.NoError(x.t, err)
	return tok
}

// recordedUser is the user the profile prod records on disk.
func (x *userChangeFixture) recordedUser() string {
	x.t.Helper()
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(x.t, err)
	return cfg.Entry("prod").User.ID
}

// TestALoginUnderAProfileRenewsTheSameUserAndRefusesAnother asserts that a login
// whose entry came from --profile or RANCHER_CLI_PROFILE, with no name typed,
// renews the entry for the same user, and for another user is refused with
// AUTH: nothing is stored (the entry and its credential are as they were), the
// token the login created is revoked, as the details of the failure report,
// and the remedy it gives opens with the marker that adds no --profile.
func TestALoginUnderAProfileRenewsTheSameUserAndRefusesAnother(t *testing.T) {
	t.Parallel()
	x, f := selectedLoginFixture(t)
	was := x.storedToken()

	_, err := x.signInSelected("alice")
	require.NoError(t, err, "the same user renews the entry")
	renewed := x.storedToken()
	assert.NotEqual(t, was, renewed)

	deletes := len(f.DeleteRequests())
	_, err = x.signInSelected("bob")
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, clierr.CodeAuth, ce.Code, ce.Message)
	assert.Contains(t, ce.Message, "this login is for Rancher user user-bob, but profile 'prod' (given with --profile) records Rancher user user-alice and a login cannot change a profile's user; nothing was stored; <new-name> stands for a name of your choice")
	assert.Equal(t, renewed, x.storedToken(), "nothing was stored")
	assert.Equal(t, "user-alice", x.recordedUser())
	assert.Greater(t, len(f.DeleteRequests()), deletes, "the token the login created is revoked")
	details, isLoginFailure := ce.Details.(clierr.LoginFailureDetails)
	require.True(t, isLoginFailure, "the refusal is a login failure after the token was created")
	require.NotNil(t, details.DerivedToken, "the login created the token it would have stored")
	require.NotNil(t, details.DerivedToken.Cleanup)
	assert.Equal(t, clierr.ResultRevoked, details.DerivedToken.Cleanup.Result, "the token this login created is revoked, and the report says so")

	text := ce.Message
	if d, isLoginFailure := ce.Details.(clierr.LoginFailureDetails); isLoginFailure {
		text += " " + d.Primary.Message + " " + d.Recovery
	}
	expanded := runtime.IO{RemedyProfile: "prod"}.ExpandText(text)
	assert.NotContains(t, expanded, "--profile 'prod' auth login", "a remedy that has its own name does not add the run's --profile")
	assert.Contains(t, expanded, "rancher auth login <new-name> --url")
}

// TestALoginUnderAProfileRefusesAUserThatIsNotKnown asserts that a pasted token
// stored with --no-verify, with the entry from the profile the run names, onto an entry that records a
// user is refused, stores nothing and revokes nothing: the token was pasted.
func TestALoginUnderAProfileRefusesAUserThatIsNotKnown(t *testing.T) {
	t.Parallel()
	x, f := selectedLoginFixture(t)
	was := x.storedToken()
	deletes := len(f.DeleteRequests())
	in := cmdtest.Input{Flag: map[string]bool{"token-stdin": true, "no-verify": true}}
	_, err := x.cmd.Execute(t.Context(), in, cmdtest.StdinPrompter("id:secret"))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, clierr.CodeAuth, ce.Code)
	assert.Contains(t, ce.Message, "the user of this login is not known, but profile 'prod' (given with --profile) records Rancher user user-alice and a login whose user is not known cannot be stored on it; nothing was stored")
	assert.Contains(t, ce.Message, "log in without --no-verify: ")
	assert.Equal(t, was, x.storedToken())
	assert.Equal(t, "user-alice", x.recordedUser())
	assert.Len(t, f.DeleteRequests(), deletes, "a pasted token is never revoked")
}

// TestALoginUnderAProfileOntoAnEntryWithNoRecordedUserSucceeds asserts that the
// refusal needs a recorded user: a profile that has none takes the user of
// any login, and then keeps it: a login as another user with the name typed
// is refused too.
func TestALoginUnderAProfileOntoAnEntryWithNoRecordedUserSucceeds(t *testing.T) {
	t.Parallel()
	x, _ := selectedLoginFixture(t)
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	s := cfg.Entry("prod")
	s.User = config.UserByID("")
	cmdtest.SetEntry(cfg, "prod", s)
	require.NoError(t, cfg.Write())
	_, err = x.signInSelected("bob")
	require.NoError(t, err)
	assert.Equal(t, "user-bob", x.recordedUser())

	x.cmd.selection = config.Selection{}
	assert.Equal(t, clierr.CodeAuth, x.refusedSignIn("alice").Code, "a typed name is refused the same way")
	assert.Equal(t, "user-bob", x.recordedUser())
}

// TestALoginUnderAProfileFromTheVariableOrWithURLRefusesAnotherUser asserts that
// the refusal of another user's login holds when the profile comes from
// RANCHER_CLI_PROFILE, which the message names, and when --url is typed with
// the URL the entry has: the entry is not created again, and nothing is stored.
func TestALoginUnderAProfileFromTheVariableOrWithURLRefusesAnotherUser(t *testing.T) {
	t.Parallel()
	x, _ := selectedLoginFixture(t)
	was := x.storedToken()

	x.cmd.selection = config.Selection{Name: "prod", Source: config.SelectedByVariable}
	_, err := x.signInSelected("bob")
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, clierr.CodeAuth, ce.Code, ce.Message)
	assert.Contains(t, ce.Message, "profile 'prod' (given with RANCHER_CLI_PROFILE) records Rancher user user-alice")
	assert.Equal(t, was, x.storedToken(), "nothing was stored")

	x.cmd.selection = config.Selection{Name: "prod", Source: config.SelectedByFlag}
	in := cmdtest.Input{Str: map[string]string{"auth-provider": "local", "url": x.srv.URL}}
	_, err = x.cmd.Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("bob", "pw"), false, true))
	ce, ok = errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, clierr.CodeAuth, ce.Code, ce.Message)
	assert.Contains(t, ce.Message, "profile 'prod' (given with --profile) records Rancher user user-alice")
	assert.Equal(t, was, x.storedToken(), "nothing was stored")
	assert.Equal(t, "user-alice", x.recordedUser())
}
