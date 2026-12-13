package token

import (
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
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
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

// TestTheWarningOfALoginTokenThatCannotBeRecordedShowsItCut asserts the
// warning of a sign-in that succeeded but could not delete its session token
// - the kubectl login (token reuse on) and the sign-in with token reuse off -
// shows a token name that fails config.RecordableServerText cut, with its
// length, and no expiry that fails it, whether or not the revoke got a
// response, and names the way to find the token by the marker in its
// description.
func TestTheWarningOfALoginTokenThatCannotBeRecordedShowsItCut(t *testing.T) {
	longName := strings.Repeat("n", 5000)
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 5000)
	for _, reuse := range []bool{true, false} {
		for _, tc := range []struct {
			name      string
			sessionID string
			expiresAt string
		}{
			{name: "a session token name", sessionID: longName},
			{name: "a session token expiry", expiresAt: longExpiry},
			{name: "a session token name and expiry", sessionID: longName, expiresAt: longExpiry},
		} {
			way := "token reuse off"
			if reuse {
				way = "token reuse on"
			}
			t.Run(tc.name+", "+way, func(t *testing.T) {
				answer := &sessionTokenResponse{name: tc.sessionID, expiresAt: tc.expiresAt}
				x := serverTextFixture(t, reuse, "user-bob", testrancher.Options{}, func(h http.Handler) http.Handler { return failRevokes(answer.wrap(h)) })
				res, err := x.executeWith(authCall{cluster: "c-test", signIn: []string{"bob", "pw-bob"}})
				require.NoError(t, err)
				require.Len(t, res.Warnings, 1)
				w := res.Warnings[0]
				assert.Less(t, len(w), 4000, "the warning has the whole name or expiry")
				assert.Contains(t, w, "the result of its revoke is unknown", "a delete with no response may have been applied")
				if tc.sessionID != "" {
					assert.Contains(t, w, "the transient session token v3/"+config.ShownServerText(tc.sessionID)+" created by this login")
					assert.Contains(t, w, "[op:", "the marker finds the token")
				}
				assert.NotContains(t, w, strings.Repeat("0", 100))
			})
		}
	}
}

// TestALoginTokenWarningKeepsAName asserts LoginTokenWarning names a session
// token whose name and expiry config.yaml can record whole, with the revoke
// error as it came, and gives no warning for a fate that names no token or
// whose delete did not fail.
func TestALoginTokenWarningKeepsAName(t *testing.T) {
	t.Parallel()
	exact := strings.Repeat("e", config.MaxRecordedServerText)
	ref := &clierr.TokenRef{Kind: clierr.TokenKindV3, Name: exact}
	failed := &clierr.RevokeOutcome{Ref: ref, Result: clierr.ResultFailed, Error: "delete: EOF"}
	var got clierr.TokenFate
	text, ok := LoginTokenWarning(&clierr.TokenFate{Kind: clierr.TokenKindV3, Ref: ref, Marked: true, ExpiresAt: "tomorrow", Cleanup: failed},
		func(f clierr.TokenFate) string { got = f; return "next" })
	require.True(t, ok)
	assert.Equal(t, "the transient session token v3/"+exact+" created by this login could not be revoked (delete: EOF); next", text)
	assert.Equal(t, ref, got.Ref)
	assert.Equal(t, "tomorrow", got.ExpiresAt)
	for _, f := range []*clierr.TokenFate{nil, {Kind: clierr.TokenKindV3, Marked: true, Cleanup: failed}, {Ref: ref}, {Ref: ref, Cleanup: &clierr.RevokeOutcome{Result: clierr.ResultRevoked}}} {
		_, ok := LoginTokenWarning(f, func(clierr.TokenFate) string { return "next" })
		assert.False(t, ok)
	}
}
