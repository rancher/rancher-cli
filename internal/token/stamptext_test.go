package token

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// manyNamesCertificate is a certificate that lists 99 DNS names of 40 bytes:
// a revoke that fails its hostname check has an error text of about 4000
// bytes, chosen by the server.
func manyNamesCertificate() *x509.Certificate {
	cert := &x509.Certificate{}
	for i := range 99 {
		cert.DNSNames = append(cert.DNSNames, fmt.Sprintf("%038d.test", i))
	}
	return cert
}

// TestTheLastAttemptOfARetiredTokenShowsAnErrorTextThatCannotBeRecordedCut
// asserts the last attempt a superseded token's failed retirement leaves on
// its entry has an error text that fails config.RecordableServerText - the DNS
// names of a certificate that does not match the server - as
// config.ShownServerText shows it, and has a text that passes it as it was,
// and that the warning of the retirement shows the same text.
func TestTheLastAttemptOfARetiredTokenShowsAnErrorTextThatCannotBeRecordedCut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fail func(*http.Request) (*http.Response, error)
		// whole is true when the last attempt is the error text as it was.
		whole bool
		// words say what became of the token: the request of a certificate
		// failure was not sent, and a 500 with no Kubernetes Status may
		// follow a delete the server applied.
		words string
	}{
		{name: "a certificate with 99 names", fail: func(*http.Request) (*http.Response, error) {
			return nil, hostnameFailure(manyNamesCertificate(), "prod.example.test")
		}, words: "it could not be revoked"},
		{name: "a short error", fail: func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusInternalServerError, Body: http.NoBody}, nil
		}, whole: true, words: "the result of its revoke is unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const url = "https://prod.example.test"
			dir := t.TempDir()
			cfg := &config.Config{PluginLogins: map[string]config.Server{"exec-login-e": {URL: url, Provenance: clierr.ProvenanceExecLogin}}}
			cfg.SetPath(config.FilePath(dir))
			require.NoError(t, cfg.Write())
			old := config.SupersededToken{Ref: TokenRef{Kind: TokenKindExt, Name: "token-old", UID: "uid-token-old"}, UserID: "user-a", SupersededAt: "2026-09-02T00:00:00Z"}
			require.NoError(t, config.UpdateServerEntry(t.Context(), config.ReadStrict, dir, "exec-login-e", func(s *config.Server) bool {
				s.SupersededTokens = []config.SupersededToken{old}
				return true
			}))
			client := &http.Client{Transport: roundTripFunc(tc.fail)}
			fresh := LoginCredential{Token: "ext/token-new:secret", Provenance: ProvenanceDerived, UserID: "user-a", client: client, base: url}
			reloaded, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			uncut := revokeToken(t.Context(), client, url, old.Ref, fresh.Token).Error
			require.Equal(t, tc.whole, config.RecordableServerText(uncut), "the error text of the revoke is %d bytes", len(uncut))
			rep := RetireSuperseded(t.Context(), config.ReadStrict, dir, "exec-login-e", url, fresh, reloaded.Entry("exec-login-e").SupersededTokens)
			require.Len(t, rep.Failed, 1)
			after, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			recs := after.Entry("exec-login-e").SupersededTokens
			require.Len(t, recs, 1)
			require.NotNil(t, recs[0].LastAttempt)
			want := uncut
			if !tc.whole {
				want = config.ShownServerText(uncut)
			}
			assert.Equal(t, want, recs[0].LastAttempt.Error)
			assert.True(t, config.RecordableServerText(recs[0].LastAttempt.Error))
			warnings := strings.Join(rep.Warnings, "\n")
			assert.Contains(t, warnings, tc.words+" ("+want+")", "the warning shows the error text as the last attempt does")
			if !tc.whole {
				assert.NotContains(t, warnings, uncut)
				assert.Less(t, len(warnings), 2000, "the warning has the whole error text")
			}
		})
	}
}

// TestTheLastAttemptOfADeletionShowsAnErrorTextThatCannotBeRecordedCut asserts
// the last attempt that settling the revokes of auth logout or auth
// delete-profile leaves on a superseded token has the error text of a failed
// certificate check, which lists the DNS names of the certificate, as
// config.ShownServerText shows it.
func TestTheLastAttemptOfADeletionShowsAnErrorTextThatCannotBeRecordedCut(t *testing.T) {
	x := stubV3Fixture(t, newV3Stub(t, 0, 0))
	failure := tlsFailure(hostnameFailure(manyNamesCertificate(), "prod.example.test"))
	x.runSeeded(x.req(DeleteForLogout, "prod"), "prod", false, failure, failure, nil)
	recs := x.load().Entry("prod").SupersededTokens
	require.Len(t, recs, 1)
	require.NotNil(t, recs[0].LastAttempt)
	stamp := recs[0].LastAttempt.Error
	assert.Less(t, len(stamp), 500, "the last attempt is %d bytes", len(stamp))
	assert.True(t, strings.HasPrefix(stamp, "logout Post "), stamp)
	assert.Equal(t, 2, strings.Count(stamp, "bytes, the first 64 bytes shown)"), "each response is cut: %s", stamp)
}

// TestTheLastAttemptOfADeletionCutsEachResponseOnItsOwn asserts the last
// attempt of a v3 token whose logout and delete both failed keeps a response
// that passes config.RecordableServerText whole, though the two responses
// together are over 256 bytes, and cuts only the response that fails it.
func TestTheLastAttemptOfADeletionCutsEachResponseOnItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		delete      func(authority *x509.Certificate) error
		cutHalves   int
		wantInStamp string
	}{
		{name: "two responses of a usual size", delete: func(authority *x509.Certificate) error { return unknownAuthorityFailure(authority) },
			wantInStamp: "unknown authority; delete Delete "},
		{name: "a delete response that lists 99 names", delete: func(*x509.Certificate) error { return hostnameFailure(manyNamesCertificate(), "prod.example.test") },
			cutHalves: 1, wantInStamp: "unknown authority; delete Delete "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := stubV3Fixture(t, newV3Stub(t, 0, 0))
			authority := tlsCert(t, "private-ca")
			x.runSeeded(x.req(DeleteForLogout, "prod"), "prod", false, tlsFailure(unknownAuthorityFailure(authority)), tlsFailure(tc.delete(authority)), nil)
			recs := x.load().Entry("prod").SupersededTokens
			require.Len(t, recs, 1)
			require.NotNil(t, recs[0].LastAttempt)
			stamp := recs[0].LastAttempt.Error
			assert.True(t, strings.HasPrefix(stamp, "logout Post "), stamp)
			assert.Contains(t, stamp, tc.wantInStamp)
			assert.Equal(t, tc.cutHalves, strings.Count(stamp, "bytes, the first 64 bytes shown)"), stamp)
			if tc.cutHalves == 0 {
				assert.Greater(t, len(stamp), config.MaxRecordedServerText, "the whole text is over 256 bytes")
				assert.Contains(t, stamp, "tls: failed to verify certificate")
			}
		})
	}
}

// TestShownRevokeErrorCutsEachResponseOnItsOwn asserts the error text of a
// revoke is cut on each response on its own: a text with no logout as a whole,
// and a text with a logout as the logout response and the delete response.
func TestShownRevokeErrorCutsEachResponseOnItsOwn(t *testing.T) {
	t.Parallel()
	short := strings.Repeat("s", 200)
	long := strings.Repeat("l", 300)
	for _, tc := range []struct{ name, in, want string }{
		{"a short delete response", "500 Internal Server Error", "500 Internal Server Error"},
		{"a long delete response", long, config.ShownServerText(long)},
		{"two short responses over 256 bytes together", "logout " + short + "; delete " + short, "logout " + short + "; delete " + short},
		{"a long logout response", "logout " + long + "; delete " + short, "logout " + config.ShownServerText(long) + "; delete " + short},
		{"a long delete response after a logout", "logout " + short + "; delete " + long, "logout " + short + "; delete " + config.ShownServerText(long)},
		{"a logout text that is not two responses", "logout " + long, config.ShownServerText("logout " + long)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, shownRevokeError(tc.in))
		})
	}
}

// TestAnOutcomeOfATokenWhoseNameCanBeRecordedCutsEachRevokeResponseOnItsOwn
// asserts the error text of a failed revoke whose token has a name that passes
// config.RecordableServerText - a logout and a delete that each fail the
// hostname check of a certificate that lists 99 names - is shown cut on each
// response in the login token's warning, in its fate and in the error of a
// failed sign-in and of a failed login, as in the last attempt.
func TestAnOutcomeOfATokenWhoseNameCanBeRecordedCutsEachRevokeResponseOnItsOwn(t *testing.T) {
	t.Parallel()
	const url = "https://prod.example.test"
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, hostnameFailure(manyNamesCertificate(), "prod.example.test")
	})}
	ref := TokenRef{Kind: TokenKindV3, Name: "token-abcde"}
	out := revokeToken(t.Context(), client, url, ref, "token-abcde:secret")
	require.Equal(t, ResultFailed, out.Result)
	require.True(t, strings.HasPrefix(out.Error, "logout Post "), out.Error)
	require.Greater(t, len(out.Error), 4000, "the whole error text is about 9000 bytes")
	const cut = "bytes, the first 64 bytes shown)"
	fate := &clierr.TokenFate{Outcome: clierr.CreateKnown, Kind: TokenKindV3, Ref: &ref, Marked: true, Cleanup: &out}

	shown := shownOutcome(out)
	assert.Equal(t, &ref, shown.Ref, "the token is named")
	assert.Equal(t, shownRevokeError(out.Error), shown.Error)
	assert.Equal(t, 2, strings.Count(shown.Error, cut), shown.Error)

	warning, ok := LoginTokenWarning(fate, func(f clierr.TokenFate) string {
		require.Equal(t, 2, strings.Count(f.Cleanup.Error, cut))
		return "next"
	})
	require.True(t, ok)
	assert.Less(t, len(warning), 1000, "the warning has the whole error text")
	assert.Equal(t, 2, strings.Count(warning, cut), warning)
	assert.Equal(t, shown.Error, ShownFate(fate).Cleanup.Error)

	signIn := failSignIn(errors.New("the cluster token was refused"), clierr.StageClusterToken, "abcdef012345", nil, fate, "user-a", "", "c-test")
	assertErrorSmallerThan(t, signIn, out.Error)

	cred := LoginCredential{Token: "ext/token-abcde:s", Provenance: ProvenanceDerived, Marker: "abcdef012345", Ref: &ref, client: client, base: url}
	st := LoginStates{Config: clierr.ConfigNotWritten, ClusterToken: fate}
	assertErrorSmallerThan(t, FailLogin(clierr.New(clierr.CodeValidation, "refused"), clierr.StageCommit, st, cred, "prod"), out.Error)
}
