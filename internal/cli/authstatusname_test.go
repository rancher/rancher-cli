package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// statusServer answers the requests auth status sends: the Kubernetes
// version, the Rancher version and the SelfUser create, whose user id is the
// one users maps the bearer to. Every request is recorded with its bearer.
type statusServer struct {
	mu       sync.Mutex
	users    map[string]string
	requests []profileRequest
	srv      *httptest.Server
}

func newStatusServer(t *testing.T, users map[string]string) *statusServer {
	t.Helper()
	s := &statusServer{users: users}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		s.requests = append(s.requests, profileRequest{r.Method, r.URL.Path, bearer})
		user := s.users[bearer]
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/k8s/clusters/local/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"31","gitVersion":"v1.31.0"}`))
		case r.URL.Path == "/rancherversion":
			_, _ = w.Write([]byte(`{"Version":"v2.15.2","GitCommit":"abc","RancherPrime":"false"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/apis/ext.cattle.io/v1/selfusers") && user != "":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"ext.cattle.io/v1","kind":"SelfUser","status":{"userID":"` + user + `"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// answer makes the server answer user for bearer.
func (s *statusServer) answer(bearer, user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[bearer] = user
}

// bearers is the bearer of every request since the last call.
func (s *statusServer) bearers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.requests {
		out = append(out, r.bearer)
	}
	s.requests = nil
	return out
}

// statusFixture is a config directory with the profiles a1 and a2 at server
// a, b1 and b2 at server b (b2 the default), c1 at server a with no recorded
// user, and the plugin login exec-login-a at server a; each profile's token
// is <name>-id:secret, and each server answers the profile's recorded user
// for it. The keychain records every call.
type statusFixture struct {
	dir     string
	a, b    *statusServer
	keyring *keyringTripwire
	ops     []string
	mu      sync.Mutex
}

func statusToken(name string) string { return name + "-id:secret" }

// The credential store of a status fixture: the file store declared in
// config.yaml and the variable, the keychain declared in config.yaml, or the
// auto policy with no pin and the tokens in credentials.yaml.
const (
	statusFileStore     = "file"
	statusKeychainStore = "keychain"
	statusAutoStore     = "auto"
)

func newStatusFixture(t *testing.T) *statusFixture {
	t.Helper()
	return newStatusFixtureIn(t, statusFileStore)
}

func newStatusFixtureIn(t *testing.T, store string) *statusFixture {
	t.Helper()
	keyring.MockInit()
	f := &statusFixture{
		keyring: &keyringTripwire{},
		a:       newStatusServer(t, map[string]string{statusToken("a1"): "u-a1", statusToken("a2"): "u-a2", statusToken("c1"): "u-c1"}),
		b:       newStatusServer(t, map[string]string{statusToken("b1"): "u-b1", statusToken("b2"): "u-b2"}),
	}
	home := t.TempDir()
	for _, v := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "APPDATA", "LOCALAPPDATA"} {
		t.Setenv(v, home)
	}
	f.dir = t.TempDir()
	t.Setenv(config.EnvConfigDir, f.dir)
	declared := ""
	switch store {
	case statusFileStore:
		declared = "file"
		t.Setenv(config.EnvCredentialStore, "file")
	case statusKeychainStore:
		declared = "keychain"
		t.Setenv(config.EnvCredentialStore, "")
	case statusAutoStore:
		t.Setenv(config.EnvCredentialStore, "")
	}
	t.Setenv(config.EnvCACert, string(pemFromServer(t, f.a.srv)))
	for _, name := range []string{config.EnvURL, config.EnvToken, config.EnvProfile} {
		t.Setenv(name, "")
	}
	t.Chdir(t.TempDir())
	user := func(id string) config.User {
		return config.User{Kind: config.UserKindUser, ID: id, Name: strings.TrimPrefix(id, "u-")}
	}
	cfg := &config.Config{
		DefaultProfile:  "b2",
		CredentialStore: declared,
		Profiles: map[string]config.Server{
			"a1": {URL: f.a.srv.URL, User: user("u-a1"), Provenance: clierr.ProvenanceUserSupplied},
			"a2": {URL: f.a.srv.URL, User: user("u-a2"), Provenance: clierr.ProvenanceUserSupplied},
			"b1": {URL: f.b.srv.URL, User: user("u-b1"), Provenance: clierr.ProvenanceUserSupplied},
			"b2": {URL: f.b.srv.URL, User: user("u-b2"), Provenance: clierr.ProvenanceUserSupplied},
			"c1": {URL: f.a.srv.URL, Provenance: clierr.ProvenanceUserSupplied},
		},
		PluginLogins: map[string]config.Server{
			"exec-login-a": {URL: f.a.srv.URL, Provenance: clierr.ProvenanceExecLogin, User: user("u-a1")},
		},
	}
	cfg.SetPath(config.FilePath(f.dir))
	require.NoError(t, cfg.Write())
	t.Cleanup(config.SetKeyringBackendForTest(f.keyring))
	var tokens config.CredStore
	if store == statusKeychainStore {
		var err error
		tokens, _, err = config.OpenResolvedStore("keychain", f.dir)
		require.NoError(t, err)
	} else {
		tokens = config.NewFileStore(f.dir)
	}
	for name, s := range cfg.Profiles {
		require.NoError(t, tokens.SetToken(config.ServerRef{Name: name, URL: s.URL}, statusToken(name)))
	}
	if store == statusAutoStore {
		require.Empty(t, config.ReadPin(f.dir), "the auto policy has no pin")
	}
	f.keyring.forget()
	t.Cleanup(config.SetIdentityObserverForTest(func(op string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ops = append(f.ops, op)
	}))
	return f
}

// credentialReads is the credential reads since the last call.
func (f *statusFixture) credentialReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, op := range f.ops {
		if op == "credentialsread" {
			n++
		}
	}
	f.ops = nil
	return n
}

// keychainReads is the account of every keychain read since the last call,
// and whether the keychain was written or deleted from.
func (f *statusFixture) keychainReads() (accounts []string, changed bool) {
	f.keyring.mu.Lock()
	defer f.keyring.mu.Unlock()
	for _, c := range f.keyring.calls {
		op, account, _ := strings.Cut(c, " ")
		if op == "get" {
			accounts = append(accounts, account)
		} else {
			changed = true
		}
	}
	f.keyring.calls = nil
	return accounts, changed
}

// statusRun is an auth status run: its exit code, its stdout and the JSON
// it wrote, the envelope of a report or the error of a failure.
type statusRun struct {
	code     int
	stdout   string
	Kind     string         `json:"kind"`
	Warnings []string       `json:"warnings"`
	Data     map[string]any `json:"data"`
	err      struct {
		Code       string             `json:"code"`
		Message    string             `json:"message"`
		Hint       string             `json:"hint"`
		Candidates []clierr.Candidate `json:"candidates"`
		Details    map[string]any     `json:"details"`
	}
}

func runStatus(t *testing.T, argv ...string) statusRun {
	t.Helper()
	stdout, stderr, code := runCaptured(t, mustBuildRoot(t), append([]string{"-o", "json"}, argv...))
	r := statusRun{code: code, stdout: stdout}
	if code == 0 {
		require.NoError(t, json.Unmarshal([]byte(stdout), &r), "stdout: %s", stdout)
		return r
	}
	var env struct {
		Data struct {
			Error json.RawMessage `json:"error"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(stderr), &env), "stderr: %s", stderr)
	require.NoError(t, json.Unmarshal(env.Data.Error, &r.err), "stderr: %s", stderr)
	return r
}

// TestAuthStatusWithANameChecksOnlyThatProfile asserts auth status <name>
// reads only the named profile's credential and sends it only to that
// profile's server: alone, beside RANCHER_CLI_PROFILE naming another profile
// (no warning) and beside a --profile equal to it; it reports the user the
// profile records and the server's identity. The refusals send no request
// and read no credential: a --profile that differs (VALIDATION), an empty
// name, an unknown name and a plugin login's name (NOT_FOUND with the
// profiles as candidates), RANCHER_CLI_TOKEN and RANCHER_CLI_URL for another
// server (VALIDATION); RANCHER_CLI_URL for the profile's own server runs.
// With no name under RANCHER_CLI_TOKEN the report is of the variable's
// token, with no user and nothing compared.
func TestAuthStatusWithANameChecksOnlyThatProfile(t *testing.T) {
	restoreRawArgv(t)
	profiles := []string{"a1", "a2", "b1", "b2", "c1"}
	checksA1 := func(t *testing.T, f *statusFixture, r statusRun) {
		t.Helper()
		require.Zero(t, r.code, r.stdout)
		assert.Equal(t, "a1", r.Data["server"])
		assert.Equal(t, map[string]any{"kind": "user", "id": "u-a1", "name": "a1"}, r.Data["user"])
		assert.Equal(t, map[string]any{"userID": "u-a1"}, r.Data["identity"])
		assert.Equal(t, "stored", r.Data["credential"].(map[string]any)["source"])
		for _, b := range f.a.bearers() {
			if b != "" {
				assert.Equal(t, statusToken("a1"), b, "only a1's token reaches server a")
			}
		}
		assert.Empty(t, f.b.bearers(), "server b receives nothing")
		for _, w := range r.Warnings {
			assert.NotContains(t, w, "no profile named", "no warning about the selection")
			assert.NotContains(t, w, "b1", "no warning names the variable's profile")
		}
	}
	refused := func(t *testing.T, f *statusFixture, r statusRun, code string) {
		t.Helper()
		assert.Equal(t, code, r.err.Code)
		assert.Empty(t, f.a.bearers(), "no request")
		assert.Empty(t, f.b.bearers(), "no request")
		assert.Zero(t, f.credentialReads(), "no credential read")
	}

	t.Run("a name", func(t *testing.T) {
		f := newStatusFixture(t)
		checksA1(t, f, runStatus(t, "auth", "status", "a1"))
	})
	t.Run("a name and the variable naming another profile", func(t *testing.T) {
		f := newStatusFixture(t)
		t.Setenv(config.EnvProfile, "b1")
		checksA1(t, f, runStatus(t, "auth", "status", "a1"))
	})
	t.Run("a name and --profile equal to it", func(t *testing.T) {
		f := newStatusFixture(t)
		checksA1(t, f, runStatus(t, "--profile", "a1", "auth", "status", "a1"))
	})
	t.Run("a name and --profile naming another profile", func(t *testing.T) {
		f := newStatusFixture(t)
		r := runStatus(t, "--profile", "a2", "auth", "status", "a1")
		refused(t, f, r, clierr.CodeValidation)
		assert.Equal(t, "--profile 'a2' conflicts with the name argument 'a1'; remove one of them", r.err.Message)
	})
	t.Run("a name of only blanks", func(t *testing.T) {
		f := newStatusFixture(t)
		r := runStatus(t, "auth", "status", " ")
		refused(t, f, r, clierr.CodeValidation)
		assert.Equal(t, emptyNameMessage("auth status"), r.err.Message)
	})
	t.Run("an unknown name", func(t *testing.T) {
		f := newStatusFixture(t)
		r := runStatus(t, "auth", "status", "nope")
		refused(t, f, r, clierr.CodeNotFound)
		assert.Equal(t, 4, r.code)
		assert.True(t, strings.HasPrefix(r.err.Message, "no profile named 'nope' (given as the name argument); the profiles are a1, a2, b1, b2, c1"), r.err.Message)
		assert.Equal(t, profiles, candidateIDs(r.err.Candidates))
		assert.True(t, strings.HasSuffix(r.err.Hint, " auth list-profiles"), r.err.Hint)
	})
	t.Run("a kubectl login's name", func(t *testing.T) {
		f := newStatusFixture(t)
		r := runStatus(t, "auth", "status", "exec-login-a")
		refused(t, f, r, clierr.CodeNotFound)
		assert.Contains(t, r.err.Message, "no profile named 'exec-login-a' (given as the name argument); 'exec-login-a' is a kubectl login, which auth status does not check; the stored credential of a kubectl login is cleared with: rancher ")
		assert.Contains(t, r.err.Message, " auth logout 'exec-login-a'; the profiles are a1, a2, b1, b2, c1")
		assert.Equal(t, profiles, candidateIDs(r.err.Candidates))
	})
	t.Run("a name and RANCHER_CLI_TOKEN", func(t *testing.T) {
		f := newStatusFixture(t)
		t.Setenv(config.EnvToken, "other-id:secret")
		r := runStatus(t, "auth", "status", "a1")
		refused(t, f, r, clierr.CodeValidation)
		assert.True(t, strings.HasPrefix(r.err.Message, "the name argument 'a1' conflicts with RANCHER_CLI_TOKEN, which may be another user's"), r.err.Message)
	})
	t.Run("a name and RANCHER_CLI_URL for another server", func(t *testing.T) {
		f := newStatusFixture(t)
		t.Setenv(config.EnvURL, f.b.srv.URL)
		r := runStatus(t, "auth", "status", "a1")
		refused(t, f, r, clierr.CodeValidation)
		assert.True(t, strings.HasPrefix(r.err.Message, "the name argument 'a1' is a profile at the server "), r.err.Message)
		assert.Contains(t, r.err.Message, "two sources disagree")
	})
	t.Run("a name and RANCHER_CLI_URL for its own server", func(t *testing.T) {
		f := newStatusFixture(t)
		t.Setenv(config.EnvURL, f.a.srv.URL)
		checksA1(t, f, runStatus(t, "auth", "status", "a1"))
	})
	t.Run("no name and RANCHER_CLI_TOKEN", func(t *testing.T) {
		f := newStatusFixture(t)
		t.Setenv(config.EnvToken, "other-id:secret")
		f.b.answer("other-id:secret", "u-other")
		r := runStatus(t, "auth", "status")
		require.Zero(t, r.code, r.stdout)
		assert.Nil(t, r.Data["user"])
		assert.Equal(t, map[string]any{"source": "RANCHER_CLI_TOKEN", "helper": nil, "provenance": nil, "authConfig": nil, "tokenRef": nil, "expiresAt": nil}, r.Data["credential"])
		assert.Equal(t, map[string]any{"userID": "u-other"}, r.Data["identity"], "nothing is compared")
	})
	t.Run("a logged-out profile", func(t *testing.T) {
		f := newStatusFixture(t)
		require.Zero(t, runStatus(t, "auth", "logout", "a2").code)
		f.a.bearers()
		r := runStatus(t, "auth", "status", "a2")
		require.NotZero(t, r.code)
		assert.Equal(t, clierr.CodeNotLoggedIn, r.err.Code)
		assert.Contains(t, r.err.Message+r.err.Hint, "a2")
		for _, b := range f.a.bearers() {
			assert.NotEqual(t, statusToken("a1"), b)
		}
	})
}

// TestAuthStatusFailsWhenTheServerAnswersForAnotherUser asserts auth status
// fails with AUTH (exit 3) and prints no report when the profile records a
// user id and the server answers another, with and without a name argument;
// both ids are in the message and in details. A profile that records no
// user, and an identity probe that fails, are not compared: the report
// prints.
func TestAuthStatusFailsWhenTheServerAnswersForAnotherUser(t *testing.T) {
	restoreRawArgv(t)
	for _, tc := range []struct {
		name, recorded string
		argv           []string
		srv            func(*statusFixture) *statusServer
	}{
		{"a name", "u-a1", []string{"auth", "status", "a1"}, func(f *statusFixture) *statusServer { return f.a }},
		{"the default", "u-b2", []string{"auth", "status"}, func(f *statusFixture) *statusServer { return f.b }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStatusFixture(t)
			tc.srv(f).answer(statusToken(strings.TrimPrefix(tc.recorded, "u-")), "u-intruder")
			r := runStatus(t, tc.argv...)
			assert.Equal(t, 3, r.code)
			assert.Equal(t, clierr.CodeAuth, r.err.Code)
			assert.Empty(t, r.stdout, "no report")
			recorded := tc.recorded
			assert.Contains(t, r.err.Message, "records Rancher user "+recorded+", but the server reports that the credential belongs to Rancher user u-intruder; a profile is for one user")
			assert.Equal(t, map[string]any{"recordedUserId": recorded, "serverUserId": "u-intruder"}, r.err.Details)
		})
	}
	t.Run("no recorded user", func(t *testing.T) {
		newStatusFixture(t)
		r := runStatus(t, "auth", "status", "c1")
		require.Zero(t, r.code)
		assert.Nil(t, r.Data["user"])
		assert.Equal(t, map[string]any{"userID": "u-c1"}, r.Data["identity"])
	})
	t.Run("an identity probe that fails", func(t *testing.T) {
		f := newStatusFixture(t)
		f.a.answer(statusToken("a1"), "")
		r := runStatus(t, "auth", "status", "a1")
		require.Zero(t, r.code)
		assert.Nil(t, r.Data["identity"])
		assert.True(t, slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.HasPrefix(w, "identity metadata unavailable") }), r.Warnings)
	})
}

// TestAuthStatusWithANameReadsOnlyThatProfilesKeychainAccount asserts that
// auth status <name> on the keychain reads the named profile's account and no
// other, beside a default and a variable that name other profiles, and
// writes nothing; and that a profile whose identity record another version
// wrote is CONFIG_VERSION with no keychain read and no request.
func TestAuthStatusWithANameReadsOnlyThatProfilesKeychainAccount(t *testing.T) {
	restoreRawArgv(t)
	t.Run("a name", func(t *testing.T) {
		f := newStatusFixtureIn(t, statusKeychainStore)
		t.Setenv(config.EnvProfile, "b1")
		r := runStatus(t, "auth", "status", "a1")
		require.Zero(t, r.code, r.stdout)
		assert.Equal(t, "a1", r.Data["server"])
		accounts, changed := f.keychainReads()
		require.NotEmpty(t, accounts, "the named profile's account is read")
		for _, account := range accounts {
			assert.True(t, strings.HasPrefix(account, "profile:") && strings.HasSuffix(account, ":a1"), "only a1's account is read: %v", accounts)
		}
		assert.False(t, changed, "nothing is written to the keychain")
		assert.Empty(t, f.b.bearers(), "server b receives nothing")
	})
	t.Run("an identity record of another version", func(t *testing.T) {
		f := newStatusFixtureIn(t, statusKeychainStore)
		cmdtest.RewriteIdentityRecordVersion(t, f.dir, "a1", "version: 2")
		r := runStatus(t, "auth", "status", "a1")
		assert.Equal(t, 15, r.code)
		assert.Equal(t, clierr.CodeConfigVersion, r.err.Code)
		accounts, changed := f.keychainReads()
		assert.Empty(t, accounts, "no keychain read")
		assert.False(t, changed)
		assert.Empty(t, f.a.bearers(), "no request")
		assert.Empty(t, f.b.bearers(), "no request")
	})
}

// TestAuthStatusRefusesANameBeforeTheStoreProbe asserts that under the auto
// policy with no pin, where auth status reads credentials.yaml to report
// which store holds the stored credentials, a name that is no profile and a
// name beside RANCHER_CLI_TOKEN or another server's RANCHER_CLI_URL are
// refused with no credential read, no keychain read and no request.
func TestAuthStatusRefusesANameBeforeTheStoreProbe(t *testing.T) {
	restoreRawArgv(t)
	for _, tc := range []struct {
		name, code string
		// env is a variable the run sets to the value value gives; none
		// when empty.
		env   string
		value func(f *statusFixture) string
		argv  []string
	}{
		{"an unknown name", clierr.CodeNotFound, "", nil, []string{"auth", "status", "nope"}},
		{"a name and RANCHER_CLI_TOKEN", clierr.CodeValidation, config.EnvToken, func(*statusFixture) string { return "other-id:secret" }, []string{"auth", "status", "a1"}},
		{"a name and RANCHER_CLI_URL for another server", clierr.CodeValidation, config.EnvURL, func(f *statusFixture) string { return f.b.srv.URL }, []string{"auth", "status", "a1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStatusFixtureIn(t, statusAutoStore)
			if tc.env != "" {
				t.Setenv(tc.env, tc.value(f))
			}
			f.credentialReads()
			r := runStatus(t, tc.argv...)
			assert.Equal(t, tc.code, r.err.Code)
			assert.Zero(t, f.credentialReads(), "no credential read")
			accounts, _ := f.keychainReads()
			assert.Empty(t, accounts, "no keychain read")
			assert.Empty(t, f.a.bearers(), "no request")
			assert.Empty(t, f.b.bearers(), "no request")
		})
	}
	t.Run("a name that is a profile", func(t *testing.T) {
		f := newStatusFixtureIn(t, statusAutoStore)
		f.credentialReads()
		r := runStatus(t, "auth", "status", "a1")
		require.Zero(t, r.code, r.stdout)
		assert.NotZero(t, f.credentialReads(), "the run reads credentials.yaml once the name is accepted")
	})
}

// candidateIDs is the id of each candidate.
func candidateIDs(cands []clierr.Candidate) []string {
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.ID)
	}
	return out
}
