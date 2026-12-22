package token

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// failDeletes wraps h so that every DELETE fails: with a 500 response that is
// a Kubernetes Status (the server deleted nothing), or, with closeConnection
// set, with no response, which puts the request's URL into the error of the
// client and leaves the result of the delete unknown.
func failDeletes(closeConnection bool) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete {
				h.ServeHTTP(w, r)
				return
			}
			if closeConnection {
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"the delete failed","reason":"InternalError","code":500}`))
		})
	}
}

// revokeResultOf is the result failDeletes leaves: unknown when the delete got
// no response, failed when it got the Status.
func revokeResultOf(closeConnection bool) RevokeResult {
	if closeConnection {
		return ResultUnknown
	}
	return ResultFailed
}

// notRevokedText is the words that follow the name of the token failDeletes
// leaves in a message.
func notRevokedText(closeConnection bool) string {
	if closeConnection {
		return ": the result of its revoke is unknown"
	}
	return " could not be revoked"
}

// assertErrorSmallerThan asserts err, rendered as kubectl gets it (text), as
// JSON and as YAML, is smaller than value: no field of it has the whole
// value.
func assertErrorSmallerThan(t *testing.T, err error, value string) {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	for _, format := range []string{"", "json", "yaml"} {
		var buf bytes.Buffer
		require.NoError(t, runtime.RenderError(&buf, format, ce))
		assert.Less(t, buf.Len(), len(value), "the error as %q has the %d-byte value", format, len(value))
	}
}

// TestAFailedLoginShowsNoTokenNameOrExpiryThatCannotBeRecorded asserts a login
// that fails after it created a token whose name or expiry config.yaml cannot
// record, and could not revoke it, shows neither in the error: not in the
// message, the details or the recovery, in any output format, whether the
// revoke got a response or failed with the name in the request's URL. The
// token stays out of the fate, and the recovery finds it by the marker in its
// description.
func TestAFailedLoginShowsNoTokenNameOrExpiryThatCannotBeRecorded(t *testing.T) {
	longName := strings.Repeat("n", 5000)
	clusterName := strings.Repeat("c", 5000)
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 5000)
	for _, tc := range []struct {
		name    string
		answers []*loginTokenResponse
		// longest is the longest value the responses have.
		longest         string
		closeConnection bool
	}{
		{name: "a login token name, the delete got a response", answers: []*loginTokenResponse{{name: longName}}, longest: longName},
		{name: "a login token name, the delete got no response", answers: []*loginTokenResponse{{name: longName}}, longest: longName, closeConnection: true},
		{name: "a login token expiry", answers: []*loginTokenResponse{{expiresAt: &longExpiry}}, longest: longExpiry},
		{name: "a login token name beside a cluster token name and expiry", answers: []*loginTokenResponse{{name: longName}, {name: clusterName, expiresAt: &longExpiry, scoped: true}}, longest: longName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrap := func(h http.Handler) http.Handler {
				for _, a := range tc.answers {
					h = a.wrap(h)
				}
				return failDeletes(tc.closeConnection)(h)
			}
			x := serverTextFixture(t, true, "user-bob", testrancher.Options{}, wrap)
			_, err := x.executeWith(authCall{cluster: "c-test", signIn: []string{"bob", "pw-bob"}})
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assertErrorSmallerThan(t, err, tc.longest)
			d, ok := ce.Details.(clierr.LoginFailureDetails)
			require.True(t, ok, "%T", ce.Details)
			require.NotNil(t, d.DerivedToken)
			if tc.answers[0].name != "" {
				assert.Nil(t, d.DerivedToken.Ref, "the login credential's name fails config.RecordableServerText")
				require.NotNil(t, d.DerivedToken.Cleanup)
				assert.Nil(t, d.DerivedToken.Cleanup.Ref)
				assert.Equal(t, revokeResultOf(tc.closeConnection), d.DerivedToken.Cleanup.Result)
				assert.True(t, d.DerivedToken.Marked)
				assert.Contains(t, d.Recovery, "[op:"+d.OperationMarker+"]", "the marker finds the token")
			}
			if len(tc.answers) > 1 {
				require.NotNil(t, d.ClusterToken)
				assert.Nil(t, d.ClusterToken.Ref, "the cluster token's name fails config.RecordableServerText")
				assert.Empty(t, d.ClusterToken.ExpiresAt, "the cluster token's expiry fails config.RecordableServerText")
			}
		})
	}
}

// TestAFailedLoginShowsNoTokenNameOrExpiryInItsTokenDetailsThatCannotBeRecorded
// asserts FailLogin, for a derived credential and for a legacy session token,
// whether or not a new login would meet the same refusal, names no token
// whose name fails config.RecordableServerText, and no expiry that fails it,
// in the fates, the cleanup outcomes, the error text of the revoke or the
// recovery. A token whose name and expiry pass is named as before.
func TestAFailedLoginShowsNoTokenNameOrExpiryInItsTokenDetailsThatCannotBeRecorded(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("t", 5000)
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 5000)
	srv := httptest.NewServer(failDeletes(false)(http.NotFoundHandler()))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		name string
		cred func(ref *TokenRef) LoginCredential
		// longest is the value that must be in no field, and longName is set
		// when the credential's own token has a name that fails
		// config.RecordableServerText.
		longest  string
		longName bool
		kind     TokenKind
	}{
		{name: "a derived credential with a long name", longest: long, longName: true, kind: TokenKindExt,
			cred: func(ref *TokenRef) LoginCredential {
				return LoginCredential{Token: "ext/" + ref.Name + ":s", Provenance: ProvenanceDerived, Marker: "abcdef012345", Ref: ref,
					SessionTokenCleanup: RevokeOutcome{Ref: &TokenRef{Kind: TokenKindV3, Name: "s1"}, Result: ResultRevoked}, client: srv.Client(), base: srv.URL}
			}},
		{name: "a legacy session token with a long name and expiry", longest: long, longName: true, kind: TokenKindV3,
			cred: func(ref *TokenRef) LoginCredential {
				return LoginCredential{Token: ref.Name + ":s", Provenance: ProvenanceLegacySession, Marker: "abcdef012345", Ref: ref, ExpiresAt: longExpiry, client: srv.Client(), base: srv.URL}
			}},
		{name: "a legacy session token with a long expiry", longest: longExpiry, kind: TokenKindV3,
			cred: func(ref *TokenRef) LoginCredential {
				return LoginCredential{Token: "token-abcde:s", Provenance: ProvenanceLegacySession, Marker: "abcdef012345", Ref: &TokenRef{Kind: TokenKindV3, Name: "token-abcde"}, ExpiresAt: longExpiry, client: srv.Client(), base: srv.URL}
			}},
	} {
		for _, refused := range []bool{false, true} {
			way := "a login that is not refused again"
			if refused {
				way = "a login refused again"
			}
			t.Run(tc.name+", "+way, func(t *testing.T) {
				t.Parallel()
				cred := tc.cred(&TokenRef{Kind: tc.kind, Name: long})
				clusterRef := &TokenRef{Kind: TokenKindExt, Name: long, UID: "uid-" + long}
				st := LoginStates{Config: clierr.ConfigNotWritten, NoLoginAgain: refused,
					ClusterToken: &clierr.TokenFate{Outcome: clierr.CreateKnown, Kind: TokenKindExt, Ref: clusterRef, Marked: true, ExpiresAt: longExpiry,
						Cleanup: &clierr.RevokeOutcome{Ref: clusterRef, Result: clierr.ResultFailed, Error: "Delete \"" + srv.URL + ExtTokensPath + "/" + long + "\": EOF"}}}
				err := FailLogin(clierr.New(clierr.CodeValidation, "refused"), clierr.StageCommit, st, cred, "prod")
				assertErrorSmallerThan(t, err, tc.longest)
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok)
				d, ok := ce.Details.(clierr.LoginFailureDetails)
				require.True(t, ok)
				for _, f := range fatesOf(d) {
					if f == nil {
						continue
					}
					assert.Empty(t, f.ExpiresAt)
					if f.Ref != nil {
						assert.True(t, config.RecordableServerText(f.Ref.Name), "the fate names a token whose name fails config.RecordableServerText")
					}
					if f.Cleanup != nil && f.Cleanup.Ref != nil {
						assert.True(t, config.RecordableServerText(f.Cleanup.Ref.Name), "the cleanup names a token whose name fails config.RecordableServerText")
					}
				}
				if tc.longName {
					longFate := d.DerivedToken
					if tc.kind == TokenKindV3 {
						longFate = d.SessionToken
					}
					require.NotNil(t, longFate)
					assert.Nil(t, longFate.Ref)
					require.NotNil(t, longFate.Cleanup)
					assert.Nil(t, longFate.Cleanup.Ref)
				}
				require.NotNil(t, d.ClusterToken)
				require.NotNil(t, d.ClusterToken.Cleanup)
				assert.Equal(t, "Delete \""+srv.URL+ExtTokensPath+"/"+config.ShownServerText(long)+"\": EOF", d.ClusterToken.Cleanup.Error, "the name in the error text is cut")
				assert.Contains(t, d.Recovery, "[op:abcdef012345]", "the marker finds a token whose name is not shown")
			})
		}
	}
}

// TestTheTokenDetailsOfAnErrorKeepATokenNameAndExpiryThatCanBeRecorded asserts
// a fate reports a token whose name and expiry config.yaml can record whole,
// and a cleanup outcome with its error text, as it was.
func TestTheTokenDetailsOfAnErrorKeepATokenNameAndExpiryThatCanBeRecorded(t *testing.T) {
	t.Parallel()
	exact := strings.Repeat("e", config.MaxRecordedServerText)
	ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: exact, UID: "uid-" + exact}
	in := &clierr.TokenFate{Outcome: clierr.CreateKnown, Ref: ref, ExpiresAt: "tomorrow",
		Cleanup: &clierr.RevokeOutcome{Ref: ref, Result: clierr.ResultFailed, Error: "503 Service Unavailable"}}
	assert.Equal(t, in, shownFate(in))
	assert.Nil(t, shownFate(nil))
}

// TestARefusedSignInShowsNoUserIDTokenNameOrExpiryThatCannotBeRecorded asserts
// the refusal of a sign-in made as another user, with the delete of its token
// failing, shows the user id the server named cut, shows the name of the token
// cut and the way to find it, and does not show an expiry that fails
// config.RecordableServerText, in the message, the recovery and the details.
// An expiry that passes is shown.
func TestARefusedSignInShowsNoUserIDTokenNameOrExpiryThatCannotBeRecorded(t *testing.T) {
	longID := "user-" + strings.Repeat("u", 5000)
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 5000)
	longName := strings.Repeat("n", 5000)
	for _, tc := range []struct {
		name            string
		answer          *loginTokenResponse
		closeConnection bool
		// longest is the value no field has; shownExpiry is the expiry the
		// message shows.
		longest, shownExpiry string
	}{
		{name: "an expiry of 5020 bytes", answer: &loginTokenResponse{expiresAt: &longExpiry, scoped: true}, longest: longExpiry},
		{name: "an expiry that is a time", answer: &loginTokenResponse{expiresAt: new("2030-01-01T00:00:00Z"), scoped: true}, longest: longID, shownExpiry: "2030-01-01T00:00:00Z"},
		{name: "a token name, the delete got no response", answer: &loginTokenResponse{name: longName, scoped: true}, closeConnection: true, longest: longName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrap := func(h http.Handler) http.Handler { return failDeletes(tc.closeConnection)(tc.answer.wrap(h)) }
			x := serverTextFixture(t, false, longID, testrancher.Options{}, wrap)
			_, err := x.executeWith(authCall{cluster: "c-test", userID: "user-alice", signIn: []string{"bob", "pw-bob"}})
			ce, msg := refusal(t, err)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			assert.True(t, strings.HasPrefix(msg, "the sign-in was made as Rancher user "+config.ShownServerText(longID)+", and "), msg)
			assert.Contains(t, msg, notRevokedText(tc.closeConnection))
			if tc.answer.name == "" {
				assert.Contains(t, msg, "can read it from a directory signed in as user "+config.ShownServerText(longID))
				assert.Equal(t, tc.shownExpiry != "", strings.Contains(msg, "; or it expires at "+tc.shownExpiry), msg)
			} else {
				assert.Contains(t, msg, "then delete the one named "+config.ShownServerText(longName))
			}
			assertErrorSmallerThan(t, err, tc.longest)
		})
	}
}

// TestARefusedStoredLoginShowsNoTokenNameThatCannotBeRecorded asserts the
// refusal of a token created from a stored login, with the delete of that
// token failing, shows the token's name cut when config.RecordableServerText
// refuses it, and says how to find the token, and that the details have no
// name.
func TestARefusedStoredLoginShowsNoTokenNameThatCannotBeRecorded(t *testing.T) {
	long := strings.Repeat("n", 5000)
	for _, closeConnection := range []bool{false, true} {
		name := "the delete got a response"
		if closeConnection {
			name = "the delete got no response"
		}
		t.Run(name, func(t *testing.T) {
			answer := &loginTokenResponse{name: long, scoped: true}
			wrap := func(h http.Handler) http.Handler { return failDeletes(closeConnection)(answer.wrap(h)) }
			x := serverTextFixture(t, false, "user-bob", testrancher.Options{}, wrap)
			x.entry("prod", "bob", "", false)
			_, err := x.executeWith(authCall{cluster: "c-test", name: "prod", userID: "user-alice"})
			ce, msg := refusal(t, err)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			assert.Contains(t, msg, "the token created from it"+notRevokedText(closeConnection))
			assert.Contains(t, msg, "; its name is "+config.ShownServerText(long)+"; find it with: rancher get tokens")
			assertErrorSmallerThan(t, err, long)
			d, ok := ce.Details.(directWaitDetails)
			require.True(t, ok, "%T", ce.Details)
			require.NotNil(t, d.Fate)
			assert.Nil(t, d.Fate.Ref)
			require.NotNil(t, d.Fate.Cleanup)
			assert.Nil(t, d.Fate.Cleanup.Ref)
			assert.Equal(t, revokeResultOf(closeConnection), d.Fate.Cleanup.Result)
		})
	}
}

// TestAFailedAcquisitionShowsNoTokenNameOrExpiryThatCannotBeRecorded asserts
// the error of a login that failed while it acquired its credential, with the
// delete of the session token and of the derived token failed, names neither
// token whose name fails config.RecordableServerText, shows no expiry that
// fails it, and finds each by its marker.
func TestAFailedAcquisitionShowsNoTokenNameOrExpiryThatCannotBeRecorded(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("t", 5000)
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 5000)
	session := &TokenRef{Kind: TokenKindV3, Name: long}
	derived := &TokenRef{Kind: TokenKindExt, Name: long, UID: "uid-" + long}
	err := FailAcquire(&AcquireError{
		Err: errors.New("the derived token create failed"), Marker: "abcdef012345",
		SessionTokenOutcome: CreateKnown, SessionTokenKind: TokenKindV3, SessionTokenRef: session, SessionExpiresAt: longExpiry,
		SessionTokenCleanup:  RevokeOutcome{Ref: session, Result: ResultFailed, Error: "Delete \"" + long + "\": EOF"},
		DerivedCreateOutcome: CreateKnown, DerivedTokenRef: derived,
		DerivedTokenCleanup: RevokeOutcome{Ref: derived, Result: ResultFailed, Error: "Delete \"" + long + "\": EOF"},
	}, "prod")
	assertErrorSmallerThan(t, err, long)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	d, ok := ce.Details.(clierr.LoginFailureDetails)
	require.True(t, ok)
	for _, f := range []*clierr.TokenFate{d.SessionToken, d.DerivedToken} {
		require.NotNil(t, f)
		assert.Nil(t, f.Ref)
		assert.Empty(t, f.ExpiresAt)
		require.NotNil(t, f.Cleanup)
		assert.Nil(t, f.Cleanup.Ref)
	}
	assert.Contains(t, d.Recovery, "[op:abcdef012345]", "the marker finds the tokens")
}

// TestAnOutcomeShowsItsErrorTextCutWhenItsTokenNameCannotBeRecorded asserts
// the outcome of a revoke of a token whose name fails
// config.RecordableServerText names no token, shows the name in its error
// text as config.ShownServerText cuts it, and cuts an error text that is still
// too long or cannot be shown; the outcome of a token whose name passes names
// the token, and has its error text cut the same way.
func TestAnOutcomeShowsItsErrorTextCutWhenItsTokenNameCannotBeRecorded(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("n", 300)
	ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: long, UID: "uid-" + long}
	got := shownOutcome(clierr.RevokeOutcome{Ref: ref, Result: clierr.ResultFailed, Error: "delete " + long + ": EOF"})
	assert.Nil(t, got.Ref)
	assert.Equal(t, "delete "+config.ShownServerText(long)+": EOF", got.Error)
	got = shownOutcome(clierr.RevokeOutcome{Ref: ref, Result: clierr.ResultFailed, Error: strings.Repeat("e", 600)})
	assert.Nil(t, got.Ref)
	assert.Equal(t, config.ShownServerText(strings.Repeat("e", 600)), got.Error)
	short := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-abcde", UID: "uid-token-abcde"}
	got = shownOutcome(clierr.RevokeOutcome{Ref: short, Result: clierr.ResultFailed, Error: strings.Repeat("e", 600)})
	assert.Equal(t, short, got.Ref)
	assert.Equal(t, config.ShownServerText(strings.Repeat("e", 600)), got.Error)
	kept := clierr.RevokeOutcome{Ref: short, Result: clierr.ResultFailed, Error: "503 Service Unavailable"}
	assert.Equal(t, kept, shownOutcome(kept))
}

// TestAMessageSendsAV3TokenWhoseNameCannotBeRecordedToAnAdministrator asserts
// the text for a token whose name fails config.RecordableServerText shows the
// start of the name and the list that contains it: tokens for an ext token,
// management tokens, which an administrator lists, for a v3 token.
func TestAMessageSendsAV3TokenWhoseNameCannotBeRecordedToAnAdministrator(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("n", 300)
	assert.Equal(t, "its name is "+config.ShownServerText(long)+"; find it with: rancher get tokens",
		clierr.ExpandRemedies(nameNotRecordable(TokenRef{Kind: TokenKindExt, Name: long, UID: "uid-" + long}), ""))
	assert.Equal(t, "its name is "+config.ShownServerText(long)+"; an administrator can find it with: rancher get management-tokens",
		clierr.ExpandRemedies(nameNotRecordable(TokenRef{Kind: TokenKindV3, Name: long}), ""))
}

// TestAFailedSignInShowsNoTokenNameOrExpiryThatCannotBeRecorded asserts the
// error of a sign-in for a cluster token that failed with the delete of its
// login token and of the cluster token failed names neither token whose name
// fails config.RecordableServerText, shows no expiry that fails it and the
// user id cut, and finds each token by its marker.
func TestAFailedSignInShowsNoTokenNameOrExpiryThatCannotBeRecorded(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("t", 5000)
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 5000)
	login := &clierr.TokenRef{Kind: clierr.TokenKindV3, Name: long}
	cluster := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: long, UID: "uid-" + long}
	err := failSignIn(errors.New("the cluster token was refused"), clierr.StageClusterToken, "abcdef012345",
		&clierr.TokenFate{Outcome: clierr.CreateKnown, Kind: clierr.TokenKindV3, Ref: login, Marked: true, ExpiresAt: longExpiry,
			Cleanup: &clierr.RevokeOutcome{Ref: login, Result: clierr.ResultFailed, Error: "Delete \"" + long + "\": EOF"}},
		&clierr.TokenFate{Outcome: clierr.CreateKnown, Kind: clierr.TokenKindExt, Ref: cluster, Marked: true, ExpiresAt: longExpiry,
			Cleanup: &clierr.RevokeOutcome{Ref: cluster, Result: clierr.ResultFailed, Error: "Delete \"" + long + "\": EOF"}},
		"user-"+long, "", "c-test")
	assertErrorSmallerThan(t, err, long)
	d, ok := err.Details.(clierr.LoginFailureDetails)
	require.True(t, ok)
	for _, f := range []*clierr.TokenFate{d.SessionToken, d.ClusterToken} {
		require.NotNil(t, f)
		assert.Nil(t, f.Ref)
		assert.Empty(t, f.ExpiresAt)
		require.NotNil(t, f.Cleanup)
		assert.Nil(t, f.Cleanup.Ref)
	}
	assert.Contains(t, d.Recovery, "[op:abcdef012345]", "the marker finds the tokens")
}
