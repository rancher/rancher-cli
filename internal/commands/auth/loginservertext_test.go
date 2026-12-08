package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/token"
)

// derivedTokenResponse wraps a fixture Rancher so the response to the create
// of the login's own token (an unscoped ext token) has its name set to name,
// when name is not empty, and has expiresAt in place of the expiry, when that
// is not nil (a pointer to "" removes the expiry). Later requests that name
// the token reach the one the fixture Rancher made.
type derivedTokenResponse struct {
	name      string
	expiresAt *string
	mu        sync.Mutex
	real      string
}

func (a *derivedTokenResponse) realName() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.real
}

func (a *derivedTokenResponse) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if real := a.realName(); real != "" && a.name != "" {
			r.URL.Path, r.URL.RawPath = strings.ReplaceAll(r.URL.Path, a.name, real), ""
			r.Header.Set("Authorization", strings.ReplaceAll(r.Header.Get("Authorization"), a.name, real))
		}
		if r.Method != http.MethodPost || r.URL.Path != token.ExtTokensPath {
			h.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var req struct {
			Spec struct {
				ClusterName string `json:"clusterName"`
			} `json:"spec"`
		}
		_ = json.Unmarshal(body, &req)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		out := rec.Body.Bytes()
		var answer map[string]any
		if req.Spec.ClusterName == "" && json.Unmarshal(out, &answer) == nil {
			meta, _ := answer["metadata"].(map[string]any)
			status, _ := answer["status"].(map[string]any)
			if meta != nil && status != nil {
				if real, _ := meta["name"].(string); real != "" && a.name != "" {
					a.mu.Lock()
					a.real = real
					a.mu.Unlock()
					meta["name"] = a.name
					bearer, _ := status["bearerToken"].(string)
					status["bearerToken"] = strings.Replace(bearer, "ext/"+real+":", "ext/"+a.name+":", 1)
				}
				switch {
				case a.expiresAt == nil:
				case *a.expiresAt == "":
					delete(status, "expiresAt")
				default:
					status["expiresAt"] = *a.expiresAt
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

// TestALoginWhoseTokenNameOrExpiryCannotBeRecordedIsRefused asserts auth login
// refuses, with VALIDATION and before anything is stored, a sign-in whose
// token has a name or an expiry longer than 256 bytes or with a character
// that cannot be shown: the message names the field and shows the value cut
// at a whole character, at most 64 bytes, with escapes, and its length; the
// token the login created is revoked and the profile is as before. A name of
// 256 bytes, an expiry of any format and a token with no expiry are recorded.
func TestALoginWhoseTokenNameOrExpiryCannotBeRecordedIsRefused(t *testing.T) {
	t.Parallel()
	longName := "tok-" + strings.Repeat("\u00e9", 130)
	exact := "tok-" + strings.Repeat("a", config.MaxRecordedServerText-len("tok-"))
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 240)
	for _, tc := range []struct {
		name   string
		answer *derivedTokenResponse
		// field and value are what the refusal names; "" for a login that is
		// recorded.
		field, value string
		// recordedName and recordedExpiry are what an accepted login records.
		recordedName, recordedExpiry string
	}{
		{name: "a token name of 264 bytes", answer: &derivedTokenResponse{name: longName}, field: "token name", value: longName},
		{name: "a token name with U+200B", answer: &derivedTokenResponse{name: "tok-\u200bx"}, field: "token name", value: "tok-\u200bx"},
		{name: "a token name of 256 bytes", answer: &derivedTokenResponse{name: exact}, recordedName: exact},
		{name: "a token expiry of 260 bytes", answer: &derivedTokenResponse{expiresAt: new(longExpiry)}, field: "token expiry", value: longExpiry},
		{name: "a token expiry with a newline", answer: &derivedTokenResponse{expiresAt: new("2030-01-01\n")}, field: "token expiry", value: "2030-01-01\n"},
		{name: "a token expiry that is not a time", answer: &derivedTokenResponse{expiresAt: new("tomorrow")}, recordedExpiry: "tomorrow"},
		{name: "a token with no expiry", answer: &derivedTokenResponse{expiresAt: new("")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testrancher.New(testrancher.Options{Users: []testrancher.User{{Name: "alice", Password: "pw", UserID: "user-alice"}}})
			srv := httptest.NewServer(tc.answer.wrap(f))
			t.Cleanup(srv.Close)
			dir, store := cmdtest.FilePolicyDir(t)
			seedServer(t, dir, "prod", srv.URL, "", true)
			x := &loginNameFixture{t: t, f: f, dir: dir, store: store, cmd: newPlainLoginCmd(dir, store)}
			before, err := os.ReadFile(config.FilePath(dir))
			require.NoError(t, err)
			deletes := x.extDeletes()
			err = x.signIn("alice")
			if tc.field == "" {
				require.NoError(t, err)
				cfg, lerr := config.Load(config.FilePath(dir))
				require.NoError(t, lerr)
				entry := cfg.Entry("prod")
				require.NotNil(t, entry.TokenRef)
				if tc.recordedName != "" {
					assert.Equal(t, tc.recordedName, entry.TokenRef.Name)
				}
				if tc.answer.expiresAt != nil {
					assert.Equal(t, tc.recordedExpiry, entry.CredentialExpiresAt)
				}
				return
			}
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			require.ErrorIs(t, err, config.ErrServerTextNotRecordable)
			assert.Equal(t, "the server returned a "+tc.field+" that config.yaml cannot record: "+shownValue(tc.value)+"; nothing was stored", ce.Message)
			assert.Equal(t, "the "+tc.field+" is longer than 256 bytes or has a character that cannot be shown; report it to the administrator of the Rancher server", ce.Hint)
			assert.Equal(t, deletes+1, x.extDeletes(), "the token the login created is revoked")
			after, err := os.ReadFile(config.FilePath(dir))
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), "nothing was stored")
		})
	}
}

// shownValue is how a refusal shows value: its first 64 bytes cut at a whole
// character and escaped, then its length in bytes, and how many bytes are
// shown when it is cut.
func shownValue(value string) string {
	shown, cut := value, ""
	if len(shown) > 64 {
		shown = shown[:64]
		for !utf8.ValidString(shown) {
			shown = shown[:len(shown)-1]
		}
		cut = ", the first " + strconv.Itoa(len(shown)) + " bytes shown"
	}
	return clierr.IDText(shown) + " (" + strconv.Itoa(len(value)) + " bytes" + cut + ")"
}

// TestAFailedLoginShowsNoTokenNameOrExpiryThatCannotBeRecorded asserts auth
// login, refusing a token whose name or expiry config.yaml cannot record and
// failing to revoke it (the delete got a 500 response, or no response, which
// puts the name into the client's error), shows neither in the error as text,
// JSON or YAML: the recovery finds the token by the marker in its description.
func TestAFailedLoginShowsNoTokenNameOrExpiryThatCannotBeRecorded(t *testing.T) {
	t.Parallel()
	longName := strings.Repeat("n", 5000)
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 5000)
	for _, tc := range []struct {
		name            string
		answer          *derivedTokenResponse
		longest         string
		closeConnection bool
	}{
		{name: "a token name, the delete got a response", answer: &derivedTokenResponse{name: longName}, longest: longName},
		{name: "a token name, the delete got no response", answer: &derivedTokenResponse{name: longName}, longest: longName, closeConnection: true},
		{name: "a token expiry", answer: &derivedTokenResponse{expiresAt: &longExpiry}, longest: longExpiry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testrancher.New(testrancher.Options{Users: []testrancher.User{{Name: "alice", Password: "pw", UserID: "user-alice"}}})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method != http.MethodDelete:
					tc.answer.wrap(f).ServeHTTP(w, r)
				case tc.closeConnection:
					if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
						_ = conn.Close()
					}
				default:
					http.Error(w, "unavailable", http.StatusInternalServerError)
				}
			}))
			t.Cleanup(srv.Close)
			dir, store := cmdtest.FilePolicyDir(t)
			seedServer(t, dir, "prod", srv.URL, "", true)
			x := &loginNameFixture{t: t, f: f, dir: dir, store: store, cmd: newPlainLoginCmd(dir, store)}
			err := x.signIn("alice")
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			for _, format := range []string{"", "json", "yaml"} {
				var buf bytes.Buffer
				require.NoError(t, runtime.RenderError(&buf, format, ce))
				assert.Less(t, buf.Len(), len(tc.longest), "the error as %q has the %d-byte value", format, len(tc.longest))
			}
			d, ok := ce.Details.(clierr.LoginFailureDetails)
			require.True(t, ok, "%T", ce.Details)
			if tc.answer.name != "" {
				require.NotNil(t, d.DerivedToken)
				assert.Nil(t, d.DerivedToken.Ref)
				assert.Contains(t, d.Recovery, "[op:"+d.OperationMarker+"]", "the marker finds the token")
			}
		})
	}
}
