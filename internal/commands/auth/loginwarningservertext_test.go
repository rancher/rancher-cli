package auth

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// sessionTokenResponse wraps a fixture Rancher so the response to a login has
// the session token's name set to name, when name is not empty, and has
// expiresAt in place of the expiry, when that is not empty. Later requests
// that name the token reach the one the fixture Rancher made.
type sessionTokenResponse struct {
	name      string
	expiresAt string
	mu        sync.Mutex
	real      string
}

func (a *sessionTokenResponse) realName() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.real
}

func (a *sessionTokenResponse) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if real := a.realName(); real != "" && a.name != "" {
			r.URL.Path, r.URL.RawPath = strings.ReplaceAll(r.URL.Path, a.name, real), ""
			r.Header.Set("Authorization", strings.ReplaceAll(r.Header.Get("Authorization"), a.name, real))
		}
		login := strings.HasSuffix(r.URL.Path, "/login") || r.URL.Query().Get("action") == "login"
		if r.Method != http.MethodPost || !login {
			h.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		out := rec.Body.Bytes()
		var answer map[string]any
		if rec.Code/100 == 2 && json.Unmarshal(out, &answer) == nil {
			if id, _ := answer["id"].(string); id != "" {
				if a.name != "" {
					a.mu.Lock()
					a.real = id
					a.mu.Unlock()
					answer["id"] = a.name
					bearer, _ := answer["token"].(string)
					answer["token"] = strings.Replace(bearer, id+":", a.name+":", 1)
				}
				if a.expiresAt != "" {
					answer["expiresAt"] = a.expiresAt
				}
				out, _ = json.Marshal(answer)
			}
		}
		maps.Copy(w.Header(), rec.Header())
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		_, _ = w.Write(out)
	})
}

// failRevokes wraps h so the requests that delete a token get no response: the
// delete of an ext or v3 token and the logout of a v3 token. The error of the
// client then has the request's URL, which names the token.
func failRevokes(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logout := r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/logout") || r.URL.Query().Get("action") == "logout")
		if r.Method != http.MethodDelete && !logout {
			h.ServeHTTP(w, r)
			return
		}
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	})
}

// TestTheWarningOfALoginThatCouldNotDeleteItsSessionTokenShowsItCut asserts
// the warning and residualTokens of an auth login that succeeded but could
// not delete its session token, the logout and the delete both getting no
// response, show a token name that fails config.RecordableServerText cut, with
// its length, and no expiry that fails it: the result is far smaller than the
// whole name, and the token is found by the marker in its description.
func TestTheWarningOfALoginThatCouldNotDeleteItsSessionTokenShowsItCut(t *testing.T) {
	t.Parallel()
	longName := strings.Repeat("n", 5000)
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 5000)
	for _, tc := range []struct {
		name      string
		sessionID string
		expiresAt string
	}{
		{name: "a session token name", sessionID: longName},
		{name: "a session token expiry", expiresAt: longExpiry},
		{name: "a session token name and expiry", sessionID: longName, expiresAt: longExpiry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answer := &sessionTokenResponse{name: tc.sessionID, expiresAt: tc.expiresAt}
			srv := httptest.NewServer(failRevokes(answer.wrap(testrancher.New(testrancher.Options{}))))
			t.Cleanup(srv.Close)
			dir, store := cmdtest.FilePolicyDir(t)
			seedServer(t, dir, "prod", srv.URL, "", false)
			in := cmdtest.Input{Str: map[string]string{"auth-provider": "localProvider"}, Pos: []string{"prod"}}
			p := ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true)
			res, err := newPlainLoginCmd(dir, store).Execute(t.Context(), in, p)
			require.NoError(t, err)
			require.Len(t, res.Warnings, 1)
			w := res.Warnings[0]
			assert.Less(t, len(w), 4000, "the warning has the whole name or expiry")
			assert.NotContains(t, w, strings.Repeat("0", 100))
			residual := res.Data.(map[string]any)["residualTokens"].([]clierr.TokenFate)
			require.Len(t, residual, 1)
			encoded, err := json.Marshal(residual)
			require.NoError(t, err)
			assert.Less(t, len(encoded), 2000, "residualTokens has the whole name")
			if tc.sessionID != "" {
				assert.Contains(t, w, "the transient session token v3/"+config.ShownServerText(tc.sessionID)+" created by this login")
				assert.Contains(t, w, "[op:", "the marker finds the token")
				assert.Nil(t, residual[0].Ref)
				require.NotNil(t, residual[0].Cleanup)
				assert.Nil(t, residual[0].Cleanup.Ref)
				assert.Equal(t, clierr.ResultUnknown, residual[0].Cleanup.Result, "a delete with no response may have been applied")
			}
		})
	}
}

// TestALoginOnARancherWithoutExtTokensShowsNoExpiryThatCannotBeRecorded
// asserts the notice that the login token itself is stored shows its expiry
// when config.RecordableServerText passes it, and leaves it out when it fails
// it, before the login is refused for that expiry.
func TestALoginOnARancherWithoutExtTokensShowsNoExpiryThatCannotBeRecorded(t *testing.T) {
	t.Parallel()
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 5000)
	for _, tc := range []struct {
		name      string
		expiresAt string
		refused   bool
	}{
		{name: "an expiry that is a time", expiresAt: "2030-01-01T00:00:00Z"},
		{name: "an expiry of 5020 bytes", expiresAt: longExpiry, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answer := &sessionTokenResponse{expiresAt: tc.expiresAt}
			srv := httptest.NewServer(answer.wrap(testrancher.New(testrancher.Options{Legacy: true})))
			t.Cleanup(srv.Close)
			dir, store := cmdtest.FilePolicyDir(t)
			seedServer(t, dir, "prod", srv.URL, "", false)
			in := cmdtest.Input{Str: map[string]string{"auth-provider": "localProvider"}, Pos: []string{"prod"}}
			var out bytes.Buffer
			p := ui.New(&out, newLineReader("e2e-user", "e2e-pass"), false, true)
			_, err := newPlainLoginCmd(dir, store).Execute(t.Context(), in, p)
			assert.Equal(t, tc.refused, err != nil, "%v", err)
			assert.Contains(t, out.String(), "storing the session token directly")
			if tc.refused {
				assert.Less(t, out.Len(), 1000, "the notice has the whole expiry")
				assert.NotContains(t, out.String(), "(expires ")
			} else {
				assert.Contains(t, out.String(), "(expires "+tc.expiresAt+")")
			}
		})
	}
}

// TestTheWarningOfALoginWhoseTokenNameCanBeRecordedCutsEachRevokeResponseOnItsOwn
// asserts the warning and residualTokens of an auth login that could not
// delete its session token, whose name of 200 bytes passes
// config.RecordableServerText, show the error text of the revoke cut on each
// response: the delete response names the token in its URL and is over 256
// bytes.
func TestTheWarningOfALoginWhoseTokenNameCanBeRecordedCutsEachRevokeResponseOnItsOwn(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("n", 200)
	answer := &sessionTokenResponse{name: name}
	srv := httptest.NewServer(failRevokes(answer.wrap(testrancher.New(testrancher.Options{}))))
	t.Cleanup(srv.Close)
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "prod", srv.URL, "", false)
	in := cmdtest.Input{Str: map[string]string{"auth-provider": "localProvider"}, Pos: []string{"prod"}}
	p := ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true)
	res, err := newPlainLoginCmd(dir, store).Execute(t.Context(), in, p)
	require.NoError(t, err)
	require.Len(t, res.Warnings, 1)
	residual := res.Data.(map[string]any)["residualTokens"].([]clierr.TokenFate)
	require.Len(t, residual, 1)
	require.NotNil(t, residual[0].Ref)
	assert.Equal(t, name, residual[0].Ref.Name, "the token is named whole")
	require.NotNil(t, residual[0].Cleanup)
	const cut = "bytes, the first 64 bytes shown)"
	assert.Contains(t, residual[0].Cleanup.Error, "; delete ", "the logout and the delete responses")
	assert.Equal(t, 1, strings.Count(residual[0].Cleanup.Error, cut), residual[0].Cleanup.Error)
	assert.Less(t, len(residual[0].Cleanup.Error), 250)
	assert.Contains(t, res.Warnings[0], residual[0].Cleanup.Error)
}
