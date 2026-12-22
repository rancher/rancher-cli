package token

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// serverTextFixture is an ownerFixture whose Rancher has alice (user-alice) and
// bob, whose user id is bobID, each with the password "pw-" and the name.
// wrap, when set, wraps the fixture Rancher's handler.
func serverTextFixture(t *testing.T, reuse bool, bobID string, opts testrancher.Options, wrap func(http.Handler) http.Handler) *ownerFixture {
	t.Helper()
	keyring.MockInit()
	t.Setenv(execInfoEnv, "")
	t.Setenv(config.EnvCredentialStore, "")
	x := &ownerFixture{t: t}
	opts.Users = []testrancher.User{{Name: "alice", Password: "pw-alice", UserID: "user-alice"}, {Name: "bob", Password: "pw-bob", UserID: bobID}}
	opts.SelfSubjectReviews = true
	opts.RequestHook = func(r *http.Request) {
		x.mu.Lock()
		x.requests = append(x.requests, seenRequest{r.Method, r.URL.Path, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
		x.mu.Unlock()
	}
	x.f = newFacadeWithClusters(&opts)
	var h http.Handler = x.f
	if wrap != nil {
		h = wrap(h)
	}
	x.srv = httptest.NewServer(h)
	t.Cleanup(x.srv.Close)
	x.dir = t.TempDir()
	cfg := &config.Config{Profiles: map[string]config.Server{}, TokenReuse: reuse, CredentialStore: "file"}
	cfg.SetPath(config.FilePath(x.dir))
	require.NoError(t, cfg.Write())
	x.store = &readRecorder{CredStore: config.NewFileStore(x.dir)}
	return x
}

// deleted reports whether the fixture Rancher received a DELETE of the token
// name.
func (x *ownerFixture) deleted(name string) bool {
	for _, r := range x.seen() {
		if r.method == http.MethodDelete && strings.HasSuffix(r.path, "/"+name) {
			return true
		}
	}
	return false
}

// files is config.yaml and credentials.yaml as they are on disk, "" for a
// file that does not exist.
func (x *ownerFixture) files() [2]string {
	x.t.Helper()
	var out [2]string
	for i, path := range []string{config.FilePath(x.dir), config.CredentialsFilePath(x.dir)} {
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		require.NoError(x.t, err)
		out[i] = string(b)
	}
	return out
}

// rejectedPluginLogin writes the kubectl login entry name, recording owner
// and authConfig, with a stored login the fixture Rancher rejects.
func (x *ownerFixture) rejectedPluginLogin(name, owner, authConfig string) {
	x.t.Helper()
	x.entry(name, "", owner, true)
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(x.t, err)
	s := cfg.Entry(name)
	s.AuthConfig = authConfig
	setEntry(cfg, name, s)
	require.NoError(x.t, cfg.Write())
	require.NoError(x.t, x.store.SetToken(config.ServerRef{Name: name, URL: x.srv.URL}, "ext/token-gone:rejected"))
}

// unrecordableMessage is the message of the refusal of value, the field a
// login would record: at most its first 64 bytes, cut at a whole character
// and escaped, and its length.
func unrecordableMessage(field, value string) string {
	shown, cut := value, ""
	if len(shown) > 64 {
		shown = shown[:64]
		for !utf8.ValidString(shown) {
			shown = shown[:len(shown)-1]
		}
		cut = ", the first " + strconv.Itoa(len(shown)) + " bytes shown"
	}
	article := "a "
	if field == "auth config" {
		article = "an "
	}
	return "the server returned " + article + field + " that config.yaml cannot record: " + clierr.IDText(shown) + " (" + strconv.Itoa(len(value)) + " bytes" + cut + "); nothing was stored"
}

// unrecordableHint is the hint of the refusal of a value of field.
func unrecordableHint(field string) string {
	return "the " + field + " is longer than 256 bytes or has a character that cannot be shown; report it to the administrator of the Rancher server"
}

// tokenReuseOffClause is the way the exec plugin's refusal of a sign-in gives
// kubectl a token, as an invocation with the default directory prints it.
const tokenReuseOffClause = "; to use kubectl with this server until the administrator fixes it, turn token reuse off with: rancher config set-token-reuse off"

// kubectlSees is err as kubectl's exec plugin writes it to stderr: the text
// form, since kubectl passes no -o.
func kubectlSees(t *testing.T, err error) []string {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	var buf bytes.Buffer
	require.NoError(t, runtime.RenderError(&buf, "", ce))
	t.Logf("stderr:\n%s", buf.String())
	return strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
}

// assertUnrecordableLogin asserts err is the refusal of the exec plugin's
// sign-in of value, the field the login would record: VALIDATION, exit code 2,
// class "no fix in the kubeconfig" with a row of the allowlist, the message
// with the value cut and its length and the token reuse remedy, the hint, and
// the cluster token and the login credential revoked on the fixture Rancher,
// which leaves the recovery empty. A token name that is refused is not in the
// fate.
func assertUnrecordableLogin(t *testing.T, x *ownerFixture, err error, field, value string) {
	t.Helper()
	assertUnrecordableLoginAs(t, x, err, field, value, func(name string) string { return name })
}

// assertUnrecordableLoginAs is assertUnrecordableLogin for a fixture Rancher
// that returns a token name other than the one it has: realName maps the
// name a response gave to the name the fixture Rancher deleted.
func assertUnrecordableLoginAs(t *testing.T, x *ownerFixture, err error, field, value string, realName func(string) string) {
	t.Helper()
	ce, msg := refusal(t, err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, 2, ce.ExitCode())
	assert.Equal(t, clierr.ClassNoFixInKubeconfig, ce.Class())
	assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
	assert.Empty(t, pluginErrorVerdict(err))
	require.ErrorIs(t, err, config.ErrServerTextNotRecordable)
	assert.Equal(t, unrecordableMessage(field, value)+tokenReuseOffClause, msg)
	assert.Equal(t, unrecordableHint(field), ce.Hint)
	d, ok := ce.Details.(clierr.LoginFailureDetails)
	require.True(t, ok, "%T", ce.Details)
	assert.Equal(t, clierr.StageCommit, d.Stage)
	assert.Equal(t, clierr.ConfigNotWritten, d.ConfigState)
	assert.Equal(t, clierr.CredentialNotWritten, d.CredentialState)
	for name, f := range map[string]*clierr.TokenFate{"the cluster token": d.ClusterToken, "the login credential": d.DerivedToken} {
		require.NotNil(t, f, name)
		require.NotNil(t, f.Cleanup, name)
		assert.Equal(t, ResultRevoked, f.Cleanup.Result, name)
		if name == "the login credential" && field == "token name" {
			assert.Nil(t, f.Ref, "the refused name is not in the fate")
			assert.Nil(t, f.Cleanup.Ref, "the refused name is not in the cleanup")
			assert.True(t, x.deleted(realName(value)), "%s is deleted on the server", name)
			continue
		}
		require.NotNil(t, f.Ref, name)
		assert.True(t, x.deleted(realName(f.Ref.Name)), "%s is deleted on the server", name)
	}
	assert.Empty(t, d.Recovery, "both tokens were revoked and a new sign-in meets the same refusal")
	lines := kubectlSees(t, err)
	require.GreaterOrEqual(t, len(lines), 2)
	assert.Equal(t, "error (VALIDATION): "+unrecordableMessage(field, value)+tokenReuseOffClause, lines[0])
	assert.Equal(t, "  hint: "+unrecordableHint(field), lines[1])
}

// TestThePluginLoginRefusesAUserIDOrAuthConfigItCannotRecord asserts the
// exec plugin refuses, before anything is stored, a sign-in whose user id or
// auth config is longer than 256 bytes or has a character that cannot be
// shown: kubectl gets no credential, config.yaml and credentials.yaml are as
// they were, and the cluster token and the login credential are revoked. A
// user id of 256 bytes is recorded.
func TestThePluginLoginRefusesAUserIDOrAuthConfigItCannotRecord(t *testing.T) {
	long := "user-" + strings.Repeat("\u00e9", 126)
	exact := "user-" + strings.Repeat("a", config.MaxRecordedServerText-len("user-"))
	authConfig := strings.Repeat("c", 300)
	require.Len(t, long, config.MaxRecordedServerText+1)
	for _, tc := range []struct {
		name, bobID, principalAuthConfig string
		// userID is the call's --user-id, "" for none.
		userID string
		legacy bool
		// field and value are what the refusal names; "" for a login that
		// records bobID.
		field, value string
	}{
		{name: "a user id of 257 bytes", bobID: long, field: "user id", value: long},
		{name: "a user id of 256 bytes", bobID: exact},
		{name: "a user id with a newline", bobID: "user-a\nb", field: "user id", value: "user-a\nb"},
		{name: "a user id with U+200B", bobID: "user-\u200bbob", field: "user id", value: "user-\u200bbob"},
		{name: "a user id with U+2028", bobID: "user-bob\u2028", field: "user id", value: "user-bob\u2028"},
		{name: "an auth config of 300 bytes", bobID: "user-bob", principalAuthConfig: authConfig, field: "auth config", value: authConfig},
		{name: "an auth config of 300 bytes, with --user-id", bobID: "user-bob", principalAuthConfig: authConfig, userID: "user-bob", field: "auth config", value: authConfig},
		{name: "a user id of 257 bytes, the legacy token form", bobID: long, legacy: true, field: "user id", value: long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := serverTextFixture(t, true, tc.bobID, testrancher.Options{PrincipalAuthConfig: tc.principalAuthConfig}, nil)
			before := x.files()
			var res runtime.Result
			var err error
			if tc.legacy {
				cmd := NewLegacyTokenCommand(x.dir, x.store, anchorFor(x.dir)).(runtime.ReadCommand)
				res, err = cmd.Execute(t.Context(), tin{s: map[string]string{"server": x.srv.URL, "user": "bob", "cluster": "c-test"}},
					ui.New(&bytes.Buffer{}, newLineReader("bob", "pw-bob"), false, true))
			} else {
				res, err = x.executeWith(authCall{cluster: "c-test", userID: tc.userID, signIn: []string{"bob", "pw-bob"}})
			}
			if tc.field == "" {
				require.NoError(t, err)
				assert.Equal(t, tc.bobID, x.entryNamed(config.ExecLoginEntryNameFor(x.serverID(), "", "")).User.ID, "the login records the user id")
				return
			}
			require.Error(t, err)
			assert.Nil(t, res.Data, "kubectl gets no credential")
			assertUnrecordableLogin(t, x, err, tc.field, tc.value)
			assert.Equal(t, before, x.files(), "nothing was stored")
		})
	}
}

// withoutLoginOwner wraps h so the response to the create of an unscoped ext
// token, the kubectl login's own credential, names no owner: only the cluster
// token's response does.
func withoutLoginOwner(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ExtTokensPath {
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
			if spec, ok := answer["spec"].(map[string]any); ok {
				delete(spec, "userID")
				out, _ = json.Marshal(answer)
			}
		}
		maps.Copy(w.Header(), rec.Header())
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		_, _ = w.Write(out)
	})
}

// TestThePluginLoginRefreshRefusesAUserIDOrAuthConfigItCannotRecord asserts
// the refresh of a kubectl login the server rejected. With no --name, a new
// sign-in whose user id cannot be recorded is refused with VALIDATION. With
// a --name that identifies the kubectl login, a sign-in as another user is
// refused first by the owner check (AUTH); a sign-in that returns the user
// id the entry already records is still refused when that id cannot be
// recorded, whether or not the create of the login credential names an
// owner; and an auth config that cannot be recorded is refused for an entry
// that records none. The entry is as it was.
func TestThePluginLoginRefreshRefusesAUserIDOrAuthConfigItCannotRecord(t *testing.T) {
	long := "user-" + strings.Repeat("\u00e9", 126)
	authConfig := strings.Repeat("c", 300)
	for _, tc := range []struct {
		name string
		// recorded is the user id the kubectl login records.
		recorded            string
		principalAuthConfig string
		// named says the call's --name identifies the kubectl login.
		named bool
		// signIn is the user the refresh signs in as: alice or bob, whose
		// user id is the 257-byte one.
		signIn string
		wrap   func(http.Handler) http.Handler
		// field and value are what a VALIDATION refusal names; "" for the
		// owner check's AUTH.
		field, value string
	}{
		{name: "no --name, a new user id of 257 bytes", recorded: "user-alice", signIn: "bob", field: "user id", value: long},
		{name: "a --name, another user id of 257 bytes", recorded: "user-alice", named: true, signIn: "bob"},
		{name: "a --name, the recorded user id of 257 bytes", recorded: long, named: true, signIn: "bob", field: "user id", value: long},
		{name: "a --name, the recorded user id of 257 bytes, the login credential names no owner", recorded: long, named: true, signIn: "bob",
			wrap: withoutLoginOwner, field: "user id", value: long},
		{name: "a --name, an auth config of 300 bytes", recorded: "user-alice", principalAuthConfig: authConfig, named: true, signIn: "alice",
			field: "auth config", value: authConfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := serverTextFixture(t, true, long, testrancher.Options{PrincipalAuthConfig: tc.principalAuthConfig}, tc.wrap)
			entry := config.ExecLoginEntryNameFor(x.serverID(), "", "")
			x.rejectedPluginLogin(entry, tc.recorded, "")
			before := x.files()
			c := authCall{cluster: "c-test", signIn: []string{tc.signIn, "pw-" + tc.signIn}}
			if tc.named {
				c.name = entry + "-c-test"
			}
			res, err := x.executeWith(c)
			require.Error(t, err)
			assert.Nil(t, res.Data, "kubectl gets no credential")
			if tc.field == "" {
				ce, msg := refusal(t, err)
				assert.Equal(t, clierr.CodeAuth, ce.Code, msg)
				assert.True(t, strings.HasPrefix(msg, "the sign-in was made as Rancher user "), msg)
				require.NotErrorIs(t, err, config.ErrServerTextNotRecordable)
			} else {
				assertUnrecordableLogin(t, x, err, tc.field, tc.value)
			}
			assert.Equal(t, before, x.files(), "the kubectl login is as it was")
		})
	}
}

// loginTokenResponse wraps a fixture Rancher so the response to the create of
// the kubectl login's own credential (an unscoped ext token) has its name set
// to name, when name is not empty, and has expiresAt in place of the expiry,
// when that is not nil (a pointer to "" removes the expiry). Later requests
// that name the token reach the one the fixture Rancher made. With scoped set
// it is the response to the create of a cluster token that is changed instead.
type loginTokenResponse struct {
	name      string
	expiresAt *string
	scoped    bool
	mu        sync.Mutex
	real      string
}

// realName is the name the fixture Rancher made the token under, for the name
// its response gave.
func (a *loginTokenResponse) realName(name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if name == a.name && a.real != "" {
		return a.real
	}
	return name
}

func (a *loginTokenResponse) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.name != "" {
			if real := a.realName(a.name); real != a.name {
				r.URL.Path, r.URL.RawPath = strings.ReplaceAll(r.URL.Path, a.name, real), ""
				r.Header.Set("Authorization", strings.ReplaceAll(r.Header.Get("Authorization"), a.name, real))
			}
		}
		if r.Method != http.MethodPost || r.URL.Path != ExtTokensPath {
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
		if (req.Spec.ClusterName == "") != a.scoped && json.Unmarshal(out, &answer) == nil {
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

// TestThePluginLoginRefusesATokenNameOrExpiryItCannotRecord asserts the exec
// plugin refuses, before anything is stored, a login credential whose name or
// expiry is longer than 256 bytes or has a character that cannot be shown:
// kubectl gets no credential, config.yaml and credentials.yaml are as they
// were, and the cluster token and the login credential are revoked. A name of
// 256 bytes, an expiry of any format and a token with no expiry are recorded.
func TestThePluginLoginRefusesATokenNameOrExpiryItCannotRecord(t *testing.T) {
	exact := "tok-" + strings.Repeat("a", config.MaxRecordedServerText-len("tok-"))
	longName := "tok-" + strings.Repeat("\u00e9", 130)
	require.Greater(t, len(longName), config.MaxRecordedServerText)
	longExpiry := "2030-01-01T00:00:00Z" + strings.Repeat("0", 240)
	require.Greater(t, len(longExpiry), config.MaxRecordedServerText)
	for _, tc := range []struct {
		name   string
		answer *loginTokenResponse
		// field and value are what the refusal names; "" for a login that is
		// recorded.
		field, value string
		// recordedName and recordedExpiry are what an accepted login records.
		recordedName, recordedExpiry string
	}{
		{name: "a token name of 264 bytes", answer: &loginTokenResponse{name: longName}, field: "token name", value: longName},
		{name: "a token name with U+200B", answer: &loginTokenResponse{name: "tok-\u200bx"}, field: "token name", value: "tok-\u200bx"},
		{name: "a token name of 256 bytes", answer: &loginTokenResponse{name: exact}, recordedName: exact},
		{name: "a token expiry of 260 bytes", answer: &loginTokenResponse{expiresAt: new(longExpiry)}, field: "token expiry", value: longExpiry},
		{name: "a token expiry with a newline", answer: &loginTokenResponse{expiresAt: new("2030-01-01\n")}, field: "token expiry", value: "2030-01-01\n"},
		{name: "a token expiry with U+2028", answer: &loginTokenResponse{expiresAt: new("2030-01-01\u2028")}, field: "token expiry", value: "2030-01-01\u2028"},
		{name: "a token expiry that is not a time", answer: &loginTokenResponse{expiresAt: new("tomorrow")}, recordedExpiry: "tomorrow"},
		{name: "a token with no expiry", answer: &loginTokenResponse{expiresAt: new("")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := tc.answer
			x := serverTextFixture(t, true, "user-bob", testrancher.Options{}, answer.wrap)
			before := x.files()
			res, err := x.executeWith(authCall{cluster: "c-test", signIn: []string{"bob", "pw-bob"}})
			if tc.field == "" {
				require.NoError(t, err)
				entry := x.entryNamed(config.ExecLoginEntryNameFor(x.serverID(), "", ""))
				require.NotNil(t, entry.TokenRef)
				if tc.recordedName != "" {
					assert.Equal(t, tc.recordedName, entry.TokenRef.Name)
				}
				if answer.expiresAt != nil {
					assert.Equal(t, tc.recordedExpiry, entry.CredentialExpiresAt)
				}
				return
			}
			require.Error(t, err)
			assert.Nil(t, res.Data, "kubectl gets no credential")
			assertUnrecordableLoginAs(t, x, err, tc.field, tc.value, answer.realName)
			assert.Equal(t, before, x.files(), "nothing was stored")
		})
	}
}

// TestTurningTokenReuseOffGivesKubectlATokenWhenTheServerResponseCannotBeRecorded
// asserts the remedy the exec plugin's refusal of a sign-in gives: with token
// reuse off, the same server response gives kubectl a token and config.yaml is
// as it was.
// The token cache record names the token it caches and its owner, except an
// owner that cannot be recorded: the record is written without it.
func TestTurningTokenReuseOffGivesKubectlATokenWhenTheServerResponseCannotBeRecorded(t *testing.T) {
	long := "user-" + strings.Repeat("\u00e9", 126)
	for _, tc := range []struct {
		name, bobID, principalAuthConfig, userID string
		// cachedOwner is the owner the token cache record names.
		cachedOwner string
		// wrap wraps the fixture Rancher, for a response with another token name
		// or expiry.
		wrap func(http.Handler) http.Handler
	}{
		{name: "a user id of 257 bytes", bobID: long},
		{name: "a user id with a newline", bobID: "user-a\nb"},
		{name: "a user id of 256 bytes", bobID: "user-" + strings.Repeat("a", config.MaxRecordedServerText-len("user-")),
			cachedOwner: "user-" + strings.Repeat("a", config.MaxRecordedServerText-len("user-"))},
		{name: "an auth config of 300 bytes, with --user-id", bobID: "user-bob", principalAuthConfig: strings.Repeat("c", 300), userID: "user-bob", cachedOwner: "user-bob"},
		{name: "a token name of 264 bytes", bobID: "user-bob", cachedOwner: "user-bob",
			wrap: (&loginTokenResponse{name: "tok-" + strings.Repeat("\u00e9", 130)}).wrap},
		{name: "a token expiry with a newline", bobID: "user-bob", cachedOwner: "user-bob",
			wrap: (&loginTokenResponse{expiresAt: new("2030-01-01\n")}).wrap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := serverTextFixture(t, false, tc.bobID, testrancher.Options{PrincipalAuthConfig: tc.principalAuthConfig}, tc.wrap)
			before, err := os.ReadFile(config.FilePath(x.dir))
			require.NoError(t, err)
			tok, owner, err := x.callWith(authCall{cluster: "c-test", name: "prod", userID: tc.userID, signIn: []string{"bob", "pw-bob"}})
			require.NoError(t, err)
			assert.NotEmpty(t, tok)
			assert.Equal(t, tc.bobID, owner)
			after, err := os.ReadFile(config.FilePath(x.dir))
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), "config.yaml is as it was")
			cached, err := config.NewFileStore(x.dir).ListCachedCreds()
			require.NoError(t, err)
			require.Len(t, cached, 1, "the token is cached")
			require.NotNil(t, cached[0].TokenRef, "the record names its token")
			assert.Equal(t, tc.cachedOwner, cached[0].TokenUserID)
		})
	}
}

// TestTheCacheRecordNamesNoOwnerThatCannotBeRecorded asserts a cache record
// names the owner of the token it caches only when the owner passes
// config.RecordableServerText, and names the token.
func TestTheCacheRecordNamesNoOwnerThatCannotBeRecorded(t *testing.T) {
	t.Parallel()
	exact := "user-" + strings.Repeat("a", config.MaxRecordedServerText-len("user-"))
	for _, tc := range []struct{ name, owner, want string }{
		{"an owner of 256 bytes", exact, exact},
		{"an owner of 257 bytes", exact + "a", ""},
		{"an owner with a newline", "user-a\nb", ""},
		{"an owner with U+2028", "user-a\u2028", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ref := &TokenRef{Kind: TokenKindExt, Name: "token-1", UID: "uid-token-1"}
			dir := t.TempDir()
			tok := Token{binding: config.CacheBindingForTest(config.CanonicalDir(dir), "prod", "b1"),
				fresh: &freshToken{create: CreateResult{Outcome: CreateKnown, Ref: ref, UserID: tc.owner}}}
			require.NoError(t, config.NewFileStore(dir).SetCachedCred("k", "ext/token-1:s", time.Now().Add(time.Hour), "k", "https://r.ex", "c-1", tok.recordBinding()))
			rec := cachedInfo(t, dir, "k")
			assert.Equal(t, ref, rec.TokenRef)
			assert.Equal(t, tc.want, rec.TokenUserID)
		})
	}
}

// TestTheCacheRecordNamesNoTokenWhoseNameCannotBeRecorded asserts a cache
// record names the token it caches only when the token name passes
// config.RecordableServerText, and still names the owner.
func TestTheCacheRecordNamesNoTokenWhoseNameCannotBeRecorded(t *testing.T) {
	t.Parallel()
	exact := "token-" + strings.Repeat("a", config.MaxRecordedServerText-len("token-"))
	for _, tc := range []struct {
		name, token string
		named       bool
	}{
		{"a name of 256 bytes", exact, true},
		{"a name of 257 bytes", exact + "a", false},
		{"a name with a newline", "token-a\nb", false},
		{"a name with U+2028", "token-a\u2028", false},
		{"a name with U+200B", "token-\u200ba", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ref := &TokenRef{Kind: TokenKindExt, Name: tc.token, UID: "uid-" + tc.token}
			dir := t.TempDir()
			tok := Token{binding: config.CacheBindingForTest(config.CanonicalDir(dir), "prod", "b1"),
				fresh: &freshToken{create: CreateResult{Outcome: CreateKnown, Ref: ref, UserID: "user-bob"}}}
			require.NoError(t, config.NewFileStore(dir).SetCachedCred("k", "ext/token-1:s", time.Now().Add(time.Hour), "k", "https://r.ex", "c-1", tok.recordBinding()))
			rec := cachedInfo(t, dir, "k")
			if tc.named {
				assert.Equal(t, ref, rec.TokenRef)
			} else {
				assert.Nil(t, rec.TokenRef)
			}
			assert.Equal(t, "user-bob", rec.TokenUserID)
		})
	}
}

// TestAClusterTokenWhoseNameCannotBeRecordedStillGoesToKubectl asserts a
// cluster token whose name config.yaml cannot record is handed to kubectl,
// with token reuse off and on, and cached: the call is not refused, and its
// cache record names no token. A name of 256 bytes is recorded in the cache
// record.
func TestAClusterTokenWhoseNameCannotBeRecordedStillGoesToKubectl(t *testing.T) {
	exact := "tok-" + strings.Repeat("a", config.MaxRecordedServerText-len("tok-"))
	longName := "tok-" + strings.Repeat("\u00e9", 130)
	require.Greater(t, len(longName), config.MaxRecordedServerText)
	for _, tc := range []struct {
		name, token string
		named       bool
	}{
		{"a name of 264 bytes", longName, false},
		{"a name with a newline", "tok-a\nb", false},
		{"a name of 256 bytes", exact, true},
	} {
		for _, reuse := range []bool{false, true} {
			way := "token reuse off"
			if reuse {
				way = "token reuse on"
			}
			t.Run(tc.name+", "+way, func(t *testing.T) {
				answer := &loginTokenResponse{name: tc.token, scoped: true}
				x := serverTextFixture(t, reuse, "user-bob", testrancher.Options{}, answer.wrap)
				res, err := x.executeWith(authCall{cluster: "c-test", name: "prod", signIn: []string{"bob", "pw-bob"}})
				require.NoError(t, err)
				cred, ok := res.Data.(*execCredential)
				require.True(t, ok)
				assert.NotEmpty(t, cred.Status.Token, "kubectl gets a token")
				cached, err := config.NewFileStore(x.dir).ListCachedCreds()
				require.NoError(t, err)
				require.Len(t, cached, 1, "the token is cached")
				if tc.named {
					require.NotNil(t, cached[0].TokenRef)
					assert.Equal(t, tc.token, cached[0].TokenRef.Name)
				} else {
					assert.Nil(t, cached[0].TokenRef, "the record names no token")
				}
				assert.Equal(t, "user-bob", cached[0].TokenUserID)
			})
		}
	}
}

// TestAStoredLoginWhoseTokenNamesAnAuthConfigThatCannotBeRecordedIsRefused
// asserts a call with --user-id and --auth-provider on a stored login whose
// entry records the user and no auth config, when the token it creates names
// an auth config of 300 bytes: VALIDATION, class "fix in the kubeconfig"
// with leaving --auth-provider out as the first remedy, the token revoked
// and nothing recorded. The same call without --auth-provider gets the
// token. An entry that records an auth config keeps the refusal of another
// auth config (AUTH), and nothing is recorded.
func TestAStoredLoginWhoseTokenNamesAnAuthConfigThatCannotBeRecordedIsRefused(t *testing.T) {
	authConfig := strings.Repeat("c", 300)
	stored := func(t *testing.T, recorded string) *ownerFixture {
		t.Helper()
		x := serverTextFixture(t, false, "user-bob", testrancher.Options{PrincipalAuthConfig: authConfig}, nil)
		x.entry("prod", "alice", "user-alice", false)
		if recorded != "" {
			cfg, err := config.Load(config.FilePath(x.dir))
			require.NoError(t, err)
			s := cfg.Entry("prod")
			s.AuthConfig = recorded
			setEntry(cfg, "prod", s)
			require.NoError(t, cfg.Write())
		}
		return x
	}
	t.Run("the entry records no auth config", func(t *testing.T) {
		x := stored(t, "")
		before := x.files()
		res, err := x.executeWith(authCall{cluster: "c-test", userID: "user-alice", authConfig: "corp-ldap"})
		require.Error(t, err)
		assert.Nil(t, res.Data, "kubectl gets no credential")
		ce, msg := refusal(t, err)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.Equal(t, 2, ce.ExitCode())
		assert.Equal(t, clierr.ClassFixInKubeconfig, ce.Class())
		assert.Empty(t, pluginErrorVerdict(err))
		require.ErrorIs(t, err, config.ErrServerTextNotRecordable)
		want := unrecordableMessage("auth config", authConfig) + "; the token was revoked; to use kubectl with this login, leave --auth-provider out of the exec block"
		assert.Equal(t, want, msg)
		assertFirstRemedy(t, msg, "leave --auth-provider out of the exec block")
		assert.Equal(t, unrecordableHint("auth config"), ce.Hint)
		assert.Equal(t, 1, x.revoked(), "the created token is deleted")
		assert.Empty(t, x.entryNamed("prod").AuthConfig, "no auth config is recorded")
		assert.Equal(t, before, x.files(), "nothing was stored")
		lines := kubectlSees(t, err)
		require.GreaterOrEqual(t, len(lines), 2)
		assert.Equal(t, "error (VALIDATION): "+want, lines[0])
		assert.Equal(t, "  hint: "+unrecordableHint("auth config"), lines[1])
	})
	t.Run("the same entry without --auth-provider in the exec block", func(t *testing.T) {
		x := stored(t, "")
		before := x.files()
		tok, owner, err := x.callWith(authCall{cluster: "c-test", userID: "user-alice"})
		require.NoError(t, err)
		assert.NotEmpty(t, tok)
		assert.Equal(t, "user-alice", owner)
		assert.Equal(t, before[0], x.files()[0], "config.yaml is as it was")
	})
	t.Run("the entry records an auth config", func(t *testing.T) {
		x := stored(t, "local")
		before := x.files()
		res, err := x.executeWith(authCall{cluster: "c-test", userID: "user-alice", authConfig: "local"})
		require.Error(t, err)
		assert.Nil(t, res.Data, "kubectl gets no credential")
		ce, msg := refusal(t, err)
		assert.Equal(t, clierr.CodeAuth, ce.Code, msg)
		assert.Equal(t, clierr.ClassFixInKubeconfig, ce.Class())
		assert.Empty(t, pluginErrorVerdict(err))
		require.NotErrorIs(t, err, config.ErrServerTextNotRecordable)
		assert.Contains(t, msg, " was made through auth config "+config.ShownServerText(authConfig)+", not 'local', which this exec block names with --auth-provider; the token was revoked; ")
		assertFirstRemedy(t, msg, "leave --auth-provider out of the exec block")
		assert.NotContains(t, msg, authConfig, "the whole value is not shown")
		assert.Empty(t, ce.Hint)
		assert.Equal(t, 1, x.revoked(), "the created token is deleted")
		assert.Equal(t, "local", x.entryNamed("prod").AuthConfig)
		assert.Equal(t, before, x.files(), "nothing was stored")
	})
	t.Run("the entry records an auth config, the exec block without --auth-provider", func(t *testing.T) {
		x := stored(t, "local")
		before := x.files()
		tok, owner, err := x.callWith(authCall{cluster: "c-test", userID: "user-alice"})
		require.NoError(t, err)
		assert.NotEmpty(t, tok)
		assert.Equal(t, "user-alice", owner)
		assert.Equal(t, before[0], x.files()[0], "config.yaml is as it was")
	})
	t.Run("the entry records an auth config, the token names one that can be recorded", func(t *testing.T) {
		x := serverTextFixture(t, false, "user-bob", testrancher.Options{PrincipalAuthConfig: "openldap"}, nil)
		x.entry("prod", "alice", "user-alice", false)
		cfg, err := config.Load(config.FilePath(x.dir))
		require.NoError(t, err)
		s := cfg.Entry("prod")
		s.AuthConfig = "local"
		setEntry(cfg, "prod", s)
		require.NoError(t, cfg.Write())
		_, err = x.executeWith(authCall{cluster: "c-test", userID: "user-alice", authConfig: "local"})
		ce, msg := refusal(t, err)
		assert.Equal(t, clierr.CodeAuth, ce.Code, msg)
		assert.Contains(t, msg, " was made through auth config 'openldap', not 'local'")
		assert.Equal(t, clierr.ClassAfterLogin, ce.Class(), "its remedies are commands to run after a login")
	})
}

// TestASignInRefusedForAnotherAuthConfigShowsAnAuthConfigThatCannotBeRecordedCut
// asserts the two refusals of a sign-in made through an auth config other
// than the call's, the kubectl login (token reuse on) and the interactive
// sign-in of a call that stores nothing (token reuse off), quote an auth
// config config.yaml can record whole and show one it cannot as
// config.ShownServerText does: at most 64 bytes, escaped, with the length.
func TestASignInRefusedForAnotherAuthConfigShowsAnAuthConfigThatCannotBeRecordedCut(t *testing.T) {
	for _, tc := range []struct {
		name, returned, shown string
	}{
		{name: "an auth config of 300 bytes", returned: strings.Repeat("c", 300), shown: config.ShownServerText(strings.Repeat("c", 300))},
		{name: "an auth config with a newline", returned: "open\nldap", shown: clierr.IDText("open\nldap") + " (9 bytes)"},
		{name: "an auth config of 256 bytes", returned: strings.Repeat("c", 256), shown: "'" + strings.Repeat("c", 256) + "'"},
		{name: "an auth config of 8 bytes", returned: "openldap", shown: "'openldap'"},
	} {
		for _, reuse := range []bool{true, false} {
			way := "the interactive sign-in"
			if reuse {
				way = "the kubectl login"
			}
			t.Run(tc.name+", "+way, func(t *testing.T) {
				x := newAuthConfigFixture(t, reuse, testrancher.Options{PrincipalAuthConfig: tc.returned})
				_, _, err := x.callWith(authCall{cluster: "c-test", userID: "user-alice", authConfig: "corp-ldap", signIn: signInLines("corp-ldap", "alice")})
				ce, msg := refusal(t, err)
				assert.Equal(t, clierr.CodeAuth, ce.Code)
				assert.True(t, strings.HasPrefix(msg, "the sign-in was made through auth config "+tc.shown+", not 'corp-ldap', which this exec block names with --auth-provider; "), msg)
				if !config.RecordableServerText(tc.returned) && len(tc.returned) > 64 {
					assert.NotContains(t, msg, tc.returned, "the whole value is not shown")
				}
				assert.GreaterOrEqual(t, x.revoked(), 1)
			})
		}
	}
}
