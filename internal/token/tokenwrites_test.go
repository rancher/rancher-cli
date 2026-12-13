package token

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// kubernetesStatus500 is the body of a 500 an API server sends itself: it
// says the server did not apply the request.
const kubernetesStatus500 = `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"m","reason":"InternalError","code":500}`

// writeResponse is how the server of a row responds to a write it read whole.
type writeResponse struct {
	name string
	// lost closes the connection with no response.
	lost bool
	// status and body are the response; cut sends a Content-Length the body
	// does not reach: the status arrives and the body cannot be read.
	status int
	body   string
	cut    bool
	// notSent fails the request before it is sent whole: a create's body
	// fails while it is written, a delete or logout dials a closed listener.
	notSent bool
}

// respondToWrite responds to r with the response a describes, after it
// reads the whole request.
func respondToWrite(w http.ResponseWriter, r *http.Request, a writeResponse) {
	_, _ = io.Copy(io.Discard, r.Body)
	switch {
	case a.lost:
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	case a.cut:
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(buf, "HTTP/1.1 %d %s\r\nContent-Type: text/plain\r\nContent-Length: 100\r\n\r\nshort", a.status, http.StatusText(a.status))
		_ = buf.Flush()
		_ = conn.Close()
	case a.status == 0:
		// A request that was not sent whole gets no response.
	default:
		if a.body != "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	}
}

// failingBody is a request body that fails when it is read.
type failingBody struct{}

func (failingBody) Read([]byte) (int, error) {
	return 0, errors.New("the request body could not be read")
}
func (failingBody) Close() error { return nil }

// failingBodyTransport sends every request with a body that fails while it is
// written: the headers go out, and the request is never sent whole.
type failingBodyTransport struct{ base http.RoundTripper }

func (f failingBodyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c := r.Clone(r.Context())
	c.Body, c.GetBody = failingBody{}, nil
	return f.base.RoundTrip(c)
}

// unsentDeleteTransport fails every DELETE before any of it is sent and
// sends every other request.
type unsentDeleteTransport struct{ base http.RoundTripper }

func (u unsentDeleteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodDelete {
		return nil, errors.New("the delete could not be sent")
	}
	return u.base.RoundTrip(r)
}

// closedAddress is the base URL of a listener that was closed: a dial to it
// fails, and no port is assumed free.
func closedAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	base := "http://" + ln.Addr().String()
	require.NoError(t, ln.Close())
	return base
}

// createRow is one sign-in or token create, called as auth login and auth
// get-token call it.
type createRow struct {
	name string
	call func(t *testing.T, client *http.Client, base string) CreateResult
}

func createRows() []createRow {
	prompter := func() runtime.Prompter { return ui.New(&bytes.Buffer{}, newLineReader("u", "p"), false, true) }
	input := func(base string) *loginInput {
		return &loginInput{server: base, authProvider: "localProvider", caFlag: "--cacert", responseType: "json", description: "d [op:000000000000]"}
	}
	return []createRow{
		{"password sign-in", func(t *testing.T, client *http.Client, base string) CreateResult {
			t.Helper()
			r, _ := basicAuth(t.Context(), client, input(base), prompter())
			return r
		}},
		{"OAuth sign-in", func(t *testing.T, client *http.Client, base string) CreateResult {
			t.Helper()
			r, _ := rancherLogin(t.Context(), client, input(base), (&oauth2.Token{}).WithExtra(map[string]any{"id_token": "id"}))
			return r
		}},
		{"derived token create", func(t *testing.T, client *http.Client, base string) CreateResult {
			t.Helper()
			r, _ := CreateDerivedToken(t.Context(), client, base, "ext/s:secret", "", 0, "d [op:000000000000]")
			return r
		}},
		{"v3 cluster token create", func(t *testing.T, client *http.Client, base string) CreateResult {
			t.Helper()
			r, _ := createV3ClusterToken(t.Context(), client, base, "s:secret", "c-1", "d [op:000000000000]")
			return r
		}},
	}
}

// createResponses are the responses to the creates and the outcome each gives.
func createResponses() []struct {
	response writeResponse
	outcome  CreateOutcome
	sent     bool
} {
	return []struct {
		response writeResponse
		outcome  CreateOutcome
		sent     bool
	}{
		{writeResponse{name: "lost", lost: true}, CreateUnknown, true},
		{writeResponse{name: "not sent", notSent: true}, CreateNotAttempted, false},
		{writeResponse{name: "502", status: http.StatusBadGateway}, CreateUnknown, true},
		{writeResponse{name: "504", status: http.StatusGatewayTimeout}, CreateUnknown, true},
		{writeResponse{name: "500 not a Status", status: http.StatusInternalServerError, body: `{"type":"error","message":"m"}`}, CreateUnknown, true},
		{writeResponse{name: "503 not a Status", status: http.StatusServiceUnavailable, body: "no endpoints"}, CreateUnknown, true},
		{writeResponse{name: "500 Status", status: http.StatusInternalServerError, body: kubernetesStatus500}, CreateNotCreated, true},
		{writeResponse{name: "429", status: http.StatusTooManyRequests}, CreateNotCreated, true},
		{writeResponse{name: "408", status: http.StatusRequestTimeout}, CreateNotCreated, true},
		{writeResponse{name: "501", status: http.StatusNotImplemented}, CreateNotCreated, true},
		{writeResponse{name: "502 with a body that cannot be read", status: http.StatusBadGateway, cut: true}, CreateUnknown, true},
		{writeResponse{name: "429 with a body that cannot be read", status: http.StatusTooManyRequests, cut: true}, CreateNotCreated, true},
	}
}

// deleteRow is one revoke request sequence: a DELETE with another bearer, or
// a v3 token's logout and DELETE with its own bearer.
type deleteRow struct {
	name   string
	ref    TokenRef
	bearer string
}

func deleteRows() []deleteRow {
	return []deleteRow{
		{"token delete", TokenRef{Kind: TokenKindExt, Name: "token-1"}, "ext/token-2:secret"},
		{"v3 logout, then the delete", TokenRef{Kind: TokenKindV3, Name: "token-1"}, "token-1:secret"},
	}
}

// TestEveryTokenWriteSaysWhatALostResponseLeaves asserts, for every write
// request internal/token sends, what the CLI reports when the request was
// sent whole and its result is unknown, when it was not sent, and for each
// status class. A sign-in or token create is unknown for a lost response, a
// 502, a 504, and a 500 or 503 whose body is not a Kubernetes Status, also
// when the body of that status cannot be read; it is notCreated for any other
// status and notAttempted when not sent. A delete is unknown for the same
// responses and failed when not sent or for any other status; after a logout
// whose result is unknown, a 401 to the delete and a delete that was not sent
// are unknown. The rows of the callers assert what each command reports from
// those results. Each row decodes fields; none matches rendered text.
func TestEveryTokenWriteSaysWhatALostResponseLeaves(t *testing.T) {
	// Not parallel: the logout rows' fixture sets an environment variable.
	for _, w := range createRows() {
		for _, a := range createResponses() {
			t.Run(w.name+", "+a.response.name, func(t *testing.T) {
				t.Parallel()
				srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { respondToWrite(rw, r, a.response) }))
				t.Cleanup(srv.Close)
				client := srv.Client()
				if a.response.notSent {
					client = &http.Client{Transport: failingBodyTransport{base: srv.Client().Transport}}
				}
				r := w.call(t, client, srv.URL)
				assert.Equal(t, a.outcome, r.Outcome)
				assert.Equal(t, a.sent, r.Sent)
			})
		}
	}
	deleteResponses := []struct {
		response writeResponse
		result   RevokeResult
	}{
		{writeResponse{name: "lost", lost: true}, ResultUnknown},
		{writeResponse{name: "not sent", notSent: true}, ResultFailed},
		{writeResponse{name: "502", status: http.StatusBadGateway}, ResultUnknown},
		{writeResponse{name: "504", status: http.StatusGatewayTimeout}, ResultUnknown},
		{writeResponse{name: "500 not a Status", status: http.StatusInternalServerError}, ResultUnknown},
		{writeResponse{name: "503 not a Status", status: http.StatusServiceUnavailable, body: "no endpoints"}, ResultUnknown},
		{writeResponse{name: "500 Status", status: http.StatusInternalServerError, body: kubernetesStatus500}, ResultFailed},
		{writeResponse{name: "429", status: http.StatusTooManyRequests}, ResultFailed},
		{writeResponse{name: "404", status: http.StatusNotFound}, ResultAlreadyGone},
		{writeResponse{name: "502 with a body that cannot be read", status: http.StatusBadGateway, cut: true}, ResultUnknown},
		{writeResponse{name: "200 with a body that cannot be read", status: http.StatusOK, cut: true}, ResultRevoked},
	}
	for _, d := range deleteRows() {
		for _, a := range deleteResponses {
			t.Run(d.name+", "+a.response.name, func(t *testing.T) {
				t.Parallel()
				srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					if r.URL.Path == LogoutPath {
						// The logout gets a response that is not 200 or 204
						// and says the server deleted nothing.
						rw.WriteHeader(http.StatusNotFound)
						return
					}
					respondToWrite(rw, r, a.response)
				}))
				t.Cleanup(srv.Close)
				base := srv.URL
				if a.response.notSent {
					base = closedAddress(t)
				}
				out := revokeToken(t.Context(), srv.Client(), base, d.ref, d.bearer)
				assert.Equal(t, a.result, out.Result)
				assert.Equal(t, !a.response.notSent, out.Sent)
				assert.False(t, out.LogoutUnknown)
			})
		}
	}
	for _, tc := range []struct {
		name          string
		logout        writeResponse
		del           int
		result        RevokeResult
		logoutUnknown bool
	}{
		{"v3 logout lost, then the delete responds with 401", writeResponse{lost: true}, http.StatusUnauthorized, ResultUnknown, true},
		{"v3 logout responds with 502, then the delete responds with 401", writeResponse{status: http.StatusBadGateway}, http.StatusUnauthorized, ResultUnknown, true},
		{"v3 logout responds with 500 not a Status, then the delete responds with 401", writeResponse{status: http.StatusInternalServerError}, http.StatusUnauthorized, ResultUnknown, true},
		{"v3 logout responds with 404, then the delete responds with 401", writeResponse{status: http.StatusNotFound}, http.StatusUnauthorized, ResultFailed, false},
		// An API server's own Status says it did not apply the request: the
		// logout result is known.
		{"v3 logout responds with 500 Status, then the delete responds with 401", writeResponse{status: http.StatusInternalServerError, body: kubernetesStatus500}, http.StatusUnauthorized, ResultFailed, false},
		// Rancher authenticated the token's own bearer: the token exists.
		{"v3 logout lost, then the delete responds with 403", writeResponse{lost: true}, http.StatusForbidden, ResultFailed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.URL.Path == LogoutPath {
					respondToWrite(rw, r, tc.logout)
					return
				}
				rw.WriteHeader(tc.del)
			}))
			t.Cleanup(srv.Close)
			out := revokeToken(t.Context(), srv.Client(), srv.URL, TokenRef{Kind: TokenKindV3, Name: "token-1"}, "token-1:secret")
			assert.Equal(t, tc.result, out.Result)
			assert.Equal(t, tc.logoutUnknown, out.LogoutUnknown)
			assert.Equal(t, tc.del, out.Status)
			assert.True(t, strings.HasSuffix(out.Error, fmt.Sprintf("; delete %d %s", tc.del, http.StatusText(tc.del))), out.Error)
		})
	}
	t.Run("the v3 logout is not sent", func(t *testing.T) {
		t.Parallel()
		out := revokeToken(t.Context(), &http.Client{Transport: &http.Transport{}}, closedAddress(t), TokenRef{Kind: TokenKindV3, Name: "token-1"}, "token-1:secret")
		assert.Equal(t, ResultFailed, out.Result)
		assert.False(t, out.LogoutUnknown)
		assert.False(t, out.Sent)
	})
	t.Run("v3 logout lost, then the delete is not sent", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			respondToWrite(rw, r, writeResponse{lost: true})
		}))
		t.Cleanup(srv.Close)
		client := &http.Client{Transport: unsentDeleteTransport{base: srv.Client().Transport}}
		out := revokeToken(t.Context(), client, srv.URL, TokenRef{Kind: TokenKindV3, Name: "token-1"}, "token-1:secret")
		assert.Equal(t, ResultUnknown, out.Result, "the logout may have deleted the token")
		assert.True(t, out.LogoutUnknown)
		assert.False(t, out.Sent)
	})
	t.Run("session token cleanup, an ext token whose delete is lost", func(t *testing.T) {
		t.Parallel()
		_, _, cred, err := acquireAgainst(t, testrancher.Options{ExtSessionLogin: true, SessionDeleteMode: "lost"})
		require.NoError(t, err)
		assert.Equal(t, ResultUnknown, cred.SessionTokenCleanup.Result)
		warning, ok := LoginTokenWarning(SessionTokenFate(cred), func(clierr.TokenFate) string { return "next" })
		require.True(t, ok, "a login whose session token delete is unknown warns")
		assert.Contains(t, warning, "created by this login: the result of its revoke is unknown (")
	})
	t.Run("session token cleanup, a v3 token whose logout is lost and whose delete responds with 401", func(t *testing.T) {
		t.Parallel()
		_, _, cred, err := acquireAgainst(t, testrancher.Options{SessionDeleteMode: "lost"})
		require.NoError(t, err)
		assert.Equal(t, ResultUnknown, cred.SessionTokenCleanup.Result)
		assert.True(t, cred.SessionTokenCleanup.LogoutUnknown)
		assert.Equal(t, http.StatusUnauthorized, cred.SessionTokenCleanup.Status)
	})
	t.Run("superseded token retirement, a delete that is lost", func(t *testing.T) {
		t.Parallel()
		x := newRetireFixture(t, testrancher.Options{})
		old, fresh := x.credAs(t, "a"), x.credAs(t, "a")
		x.seedRecords(t, []config.SupersededToken{record(old, "2026-09-01T00:00:00Z")})
		x.f.SetDeleteMode(old.Ref.Name, "lost")
		rep := RetireSuperseded(t.Context(), config.ReadStrict, x.dir, retireEntry, x.url, fresh, x.records(t))
		assert.Equal(t, []TokenRef{*old.Ref}, rep.Failed)
		recs := x.records(t)
		require.Len(t, recs, 1, "the record is kept")
		require.NotNil(t, recs[0].LastAttempt)
		assert.Equal(t, ResultUnknown, recs[0].LastAttempt.Result)
		assert.Contains(t, strings.Join(rep.Warnings, "\n"), "was not retired: the result of its revoke is unknown (")
	})
	t.Run("logout of an ext login token whose delete is lost", func(t *testing.T) {
		x := newRevFixture(t, testrancher.Options{})
		login := x.login("prod", "alice")
		x.f.SetDeleteMode(login.Ref.Name, "lost")
		d, rep, err := x.run(x.req(DeleteForLogout, "prod"))
		require.NoError(t, err)
		n := notRevoked(t, rep, login.Ref.Name)
		assert.Equal(t, reasonUnknown, n.Reason)
		assert.True(t, strings.HasPrefix(n.TextLine().String(), "revoke result unknown: "), n.TextLine().String())
		assert.NotContains(t, n.TextLine().String(), "(unknown", "the lead says the result is unknown")
		assert.Contains(t, n.TextLine().String(), " (retry ")
		lines := d.TextLines()
		assert.True(t, slices.ContainsFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, "  revoke result unknown "+login.Ref.String()+" (") && !strings.Contains(l, "(unknown")
		}), "the text output says the revoke result is unknown, without the reason in the parenthesis: %q", lines)
	})
	t.Run("logout of a cached cluster token whose delete is lost", func(t *testing.T) {
		x := newRevFixture(t, testrancher.Options{})
		x.login("prod", "alice")
		ct := x.token("alice")
		x.cache("ct", ct, x.own("prod"), true)
		x.f.SetDeleteMode(ct.Ref.Name, "lost")
		_, rep, err := x.run(x.req(DeleteForLogout, "prod"))
		require.NoError(t, err)
		assert.Equal(t, reasonUnknown, notRevoked(t, rep, ct.Ref.Name).Reason)
	})
	t.Run("logout of a v3 token whose logout is lost and whose delete responds with 401", func(t *testing.T) {
		x := stubV3Fixture(t, newV3Stub(t, 0, http.StatusUnauthorized))
		_, rep, err := x.run(x.req(DeleteForLogout, "prod"))
		require.NoError(t, err)
		assert.Equal(t, reasonUnconfirmed, notRevoked(t, rep, stubV3Name).Reason)
		recs := x.load().Entry("prod").SupersededTokens
		require.Len(t, recs, 1)
		require.NotNil(t, recs[0].LastAttempt)
		assert.Equal(t, ResultUnknown, recs[0].LastAttempt.Result)
	})
}

// errorFields decodes the JSON envelope of err and returns data.error.
func errorFields(t *testing.T, err error) map[string]any {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	var buf bytes.Buffer
	require.NoError(t, runtime.RenderError(&buf, "json", ce))
	var env struct {
		Data struct {
			Error map[string]any `json:"error"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	require.NotNil(t, env.Data.Error, buf.String())
	return env.Data.Error
}

// field reads a nested field of a decoded object by its keys.
func field(t *testing.T, m map[string]any, keys ...string) any {
	t.Helper()
	var v any = m
	for _, k := range keys {
		obj, ok := v.(map[string]any)
		require.True(t, ok, "%v has no %q", v, k)
		v = obj[k]
	}
	return v
}

// acquireError is the AcquireError of a failed AcquireLoginCredential.
func acquireError(t *testing.T, err error) *AcquireError {
	t.Helper()
	ae, ok := errors.AsType[*AcquireError](err)
	require.True(t, ok, "%v", err)
	return ae
}

// TestALoginWhoseCreateIsUnknownSaysSo asserts which login errors set
// outcomeUnknown: auth login (FailAcquireAgain) when its sign-in or derived
// token create has an unknown result, with retryable false on the error and
// on its copy of the primary error, and also when the command was stopped
// after the sign-in was sent; not when only a cleanup is unknown, not for a
// create the server refused, not for a failure after the credential was ready
// (FailLogin), and not for the exec plugin's login (FailAcquire) or the
// sign-in of auth get-token (failSignIn), which keep the unknown outcome in
// their details and today's retryable flag.
func TestALoginWhoseCreateIsUnknownSaysSo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opts testrancher.Options
		// token is the details key of the token whose create is unknown.
		token string
	}{
		{"a lost sign-in response", testrancher.Options{DropLoginResponse: true}, "sessionToken"},
		{"a lost derived token create response", testrancher.Options{DropDerivedCreateResponse: true}, "derivedToken"},
		{"a derived token create with a 502 response", testrancher.Options{DerivedCreateStatus: http.StatusBadGateway}, "derivedToken"},
	} {
		t.Run("auth login, "+tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, err := acquireAgainst(t, tc.opts)
			e := errorFields(t, FailAcquireAgain(acquireError(t, err), "prod", clierr.Command{}))
			assert.Equal(t, true, e["outcomeUnknown"])
			assert.Equal(t, false, e["retryable"])
			assert.Equal(t, false, field(t, e, "details", "primary", "retryable"))
			assert.NotContains(t, e["message"], "retrying may succeed")
			assert.NotContains(t, field(t, e, "details", "primary", "message"), "retrying may succeed")
			assert.Equal(t, "unknown", field(t, e, "details", tc.token, "outcome"))
		})
		t.Run("exec plugin login, "+tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, err := acquireAgainst(t, tc.opts)
			ae := acquireError(t, err)
			_, primary := primaryOf(ae.Err)
			e := errorFields(t, FailAcquire(ae, config.ExecLoginPrefix+"r.example.com"))
			assert.NotContains(t, e, "outcomeUnknown")
			assert.Equal(t, primary.Retryable, e["retryable"], "the retryable flag of the primary error")
			assert.Equal(t, "unknown", field(t, e, "details", tc.token, "outcome"))
		})
	}
	t.Run("auth login, the derived token create with a 502 response is retryable without the field", func(t *testing.T) {
		t.Parallel()
		_, _, _, err := acquireAgainst(t, testrancher.Options{DerivedCreateStatus: http.StatusBadGateway})
		_, primary := primaryOf(acquireError(t, err).Err)
		assert.True(t, primary.Retryable, "the primary error of a 502 is retryable; the login error is not")
	})
	t.Run("auth login, stopped after the sign-in was sent", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := testrancher.New(testrancher.Options{RequestHook: func(r *http.Request) {
			if r.URL.Path == "/v1-public/login" {
				// The server reads the whole sign-in first: net/http sees the
				// client leave only once the body is read.
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				blockUntilGone(cancel)(r)
			}
		}})
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		_, err := AcquireLoginCredential(ctx, srv.Client(), LoginRequest{CAFlag: "--cacert", Server: srv.URL, AuthProvider: "localProvider", ResponseType: "json"}, 0, localPrompter())
		out := FailAcquireAgain(acquireError(t, err), "prod", clierr.Command{})
		require.ErrorIs(t, out, context.Canceled)
		ce, ok := errors.AsType[*clierr.Error](out)
		require.True(t, ok)
		assert.True(t, ce.OutcomeUnknown, "the login error of a login stopped after its sign-in was sent sets the field")
	})
	t.Run("auth login, a derived token create refused and a session token cleanup that is unknown", func(t *testing.T) {
		t.Parallel()
		_, _, _, err := acquireAgainst(t, testrancher.Options{DerivedCreateStatus: http.StatusConflict, SessionDeleteMode: "lost"})
		e := errorFields(t, FailAcquireAgain(acquireError(t, err), "prod", clierr.Command{}))
		assert.NotContains(t, e, "outcomeUnknown", "an unknown cleanup alone sets no field")
		assert.Equal(t, "notCreated", field(t, e, "details", "derivedToken", "outcome"))
		assert.Equal(t, "unknown", field(t, e, "details", "sessionToken", "cleanup", "result"))
	})
	t.Run("auth login, a derived token create with a 429 response", func(t *testing.T) {
		t.Parallel()
		_, _, _, err := acquireAgainst(t, testrancher.Options{DerivedCreateStatus: http.StatusTooManyRequests})
		e := errorFields(t, FailAcquireAgain(acquireError(t, err), "prod", clierr.Command{}))
		assert.NotContains(t, e, "outcomeUnknown")
		assert.Equal(t, true, e["retryable"], "a 429 stays retryable")
		assert.Equal(t, "notCreated", field(t, e, "details", "derivedToken", "outcome"))
	})
	t.Run("auth login after the credential was ready, a cleanup that is unknown", func(t *testing.T) {
		t.Parallel()
		_, _, cred, err := acquireAgainst(t, testrancher.Options{DerivedDeleteMode: "lost"})
		require.NoError(t, err)
		e := errorFields(t, FailLogin(errors.New("the config file could not be written"), clierr.StageCommit, LoginStates{Config: clierr.ConfigNotWritten}, cred, "prod"))
		assert.NotContains(t, e, "outcomeUnknown", "the failure is local; the details say the cleanup is unknown")
		assert.Equal(t, "unknown", field(t, e, "details", "derivedToken", "cleanup", "result"))
	})
	for _, tc := range []struct {
		name  string
		opts  testrancher.Options
		token string
	}{
		{"a lost sign-in response", testrancher.Options{DropLoginResponse: true}, "sessionToken"},
		{"a lost cluster token create response", testrancher.Options{DropDerivedCreateResponse: true}, "clusterToken"},
	} {
		t.Run("auth get-token sign-in, "+tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, err := signInAgainst(t, tc.opts, "c-test")
			e := errorFields(t, err)
			assert.NotContains(t, e, "outcomeUnknown")
			assert.Equal(t, false, e["retryable"], "a transport error is not retryable")
			assert.Equal(t, "unknown", field(t, e, "details", tc.token, "outcome"))
		})
	}
}

// TestTheLoginErrorOfAnUnknownCreateIsNotRetryable asserts, on the
// *clierr.Error itself and not on its output, that the auth login error after
// a 502 to the derived token create has OutcomeUnknown set and Retryable
// false, though its primary error is retryable.
func TestTheLoginErrorOfAnUnknownCreateIsNotRetryable(t *testing.T) {
	t.Parallel()
	_, _, _, err := acquireAgainst(t, testrancher.Options{DerivedCreateStatus: http.StatusBadGateway})
	ae := acquireError(t, err)
	primary, _ := primaryOf(ae.Err)
	require.True(t, primary.Retryable)
	require.True(t, strings.HasSuffix(primary.Message, " - retrying may succeed"), primary.Message)
	ce, ok := errors.AsType[*clierr.Error](FailAcquireAgain(ae, "prod", clierr.Command{}))
	require.True(t, ok)
	assert.True(t, ce.OutcomeUnknown)
	assert.False(t, ce.Retryable)
	want := strings.TrimSuffix(primary.Message, " - retrying may succeed")
	assert.Equal(t, want, ce.Message, "the message drops the words that say a retry may succeed")
	d, ok := ce.Details.(clierr.LoginFailureDetails)
	require.True(t, ok, "%T", ce.Details)
	assert.Equal(t, want, d.Primary.Message)
}

// TestComposeDropsTheRetryEndingOfAnUnknownOutcome asserts that compose drops
// each ending clierr gives a message that a retry may succeed, from the
// message and from its copy in details.primary, when the outcome is unknown,
// and keeps the message as it is otherwise. The rows built through
// clierr.FromResponse assert that each ending is the one clierr writes today
// for a request with no server, which is what the token writes send.
func TestComposeDropsTheRetryEndingOfAnUnknownOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		body   string
		req    *clierr.Request
		ending string
	}{
		{"a 502", http.StatusBadGateway, "", nil, " - retrying may succeed"},
		{"a 500 that is not a Status", http.StatusInternalServerError, "upstream connect error", nil, " - retrying may succeed"},
		{"a 500 whose body says the cluster agent disconnected", http.StatusInternalServerError, "cluster agent disconnected", nil, " - retry once the cluster reconnects"},
		{"a 502 through a downstream cluster", http.StatusBadGateway, "", &clierr.Request{Cluster: "c-1"}, " - its agent may not be registered yet; retry once the cluster is active"},
		{"a 500 through a downstream cluster", http.StatusInternalServerError, "upstream connect error", &clierr.Request{Cluster: "c-1"}, "; retrying may succeed"},
		{"a 429", http.StatusTooManyRequests, "", nil, " - retry later"},
	} {
		t.Run("clierr's ending of "+tc.name, func(t *testing.T) {
			t.Parallel()
			primary := clierr.FromResponse("creating derived token", http.MethodPost, tc.status, []byte(tc.body), tc.req)
			require.True(t, strings.HasSuffix(primary.Message, tc.ending), "clierr writes another ending: %q", primary.Message)
			_, p := primaryOf(primary)
			out := compose(primary, clierr.LoginFailureDetails{Primary: p}, true)
			want := strings.TrimSuffix(primary.Message, tc.ending)
			assert.Equal(t, want, out.Message)
			assert.Equal(t, want, out.Details.(clierr.LoginFailureDetails).Primary.Message)
			assert.NotContains(t, out.Message, "retry")
		})
	}
	for _, tc := range []struct{ name, message, want string }{
		{"the dash ending", "m - retrying may succeed", "m"},
		{"the ending after a proxy-path clause", "m - often a proxy-path failure such as an unreachable downstream cluster; retrying may succeed", "m - often a proxy-path failure such as an unreachable downstream cluster"},
		{"retry later", "m - retry later", "m"},
		{"the cluster reconnects", "m - retry once the cluster reconnects", "m"},
		{"the cluster is active", "m - its agent may not be registered yet; retry once the cluster is active", "m"},
		{"no ending", "m", "m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			primary := clierr.Retryable(clierr.CodeGeneric, tc.message)
			_, p := primaryOf(primary)
			out := compose(primary, clierr.LoginFailureDetails{Primary: p}, true)
			assert.Equal(t, tc.want, out.Message)
			assert.Equal(t, tc.want, out.Details.(clierr.LoginFailureDetails).Primary.Message)
			kept := compose(primary, clierr.LoginFailureDetails{Primary: p}, false)
			assert.Equal(t, tc.message, kept.Message, "a known outcome keeps the message")
			assert.Equal(t, tc.message, kept.Details.(clierr.LoginFailureDetails).Primary.Message)
		})
	}
}

// TestADirectWaitCancelledAfterAnUnknownDeleteSaysSo asserts that the error of
// a direct wait cancelled after the delete of the token it created had an
// unknown result says the result of the revoke is unknown, and how the error
// ends.
func TestADirectWaitCancelledAfterAnUnknownDeleteSaysSo(t *testing.T) {
	t.Parallel()
	fresh := &freshToken{create: CreateResult{Outcome: CreateKnown, Kind: TokenKindExt, Ref: &TokenRef{Kind: TokenKindExt, Name: "token-a"}, Marked: true}}
	err := directWaitCancelled(context.Canceled, fresh, RevokeOutcome{Ref: fresh.create.Ref, Result: ResultUnknown, Error: "502 Bad Gateway"})
	require.ErrorIs(t, err, context.Canceled)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Contains(t, ce.Message, "; the result of the revoke of the token it created is unknown; ")
}
