package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/config"
)

// objectServer is a Rancher stand-in for the profile object tests: it answers
// the version reads, the SelfUser create with the user its users map gives
// the bearer, a dry-run create with the object it was sent and every other
// read with an empty list, and records the bearer of every request. With
// failAll set it answers every request with HTTP 500.
type objectServer struct {
	mu      sync.Mutex
	users   map[string]string
	bearers []string
	failAll bool
	srv     *httptest.Server
}

func newObjectServer(t *testing.T, users map[string]string) *objectServer {
	t.Helper()
	s := &objectServer{users: users}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		s.bearers = append(s.bearers, bearer)
		user := s.users[bearer]
		failAll := s.failAll
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case failAll:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"InternalError","code":500}`))
		case strings.HasSuffix(r.URL.Path, "/version"):
			_, _ = w.Write([]byte(`{"major":"1","minor":"31","gitVersion":"v1.31.0"}`))
		case r.URL.Path == "/rancherversion":
			_, _ = w.Write([]byte(`{"Version":"v2.15.2","GitCommit":"abc","RancherPrime":"false"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/apis/ext.cattle.io/v1/selfusers") && user != "":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"ext.cattle.io/v1","kind":"SelfUser","status":{"userID":"` + user + `"}}`))
		case r.Method == http.MethodPost && r.URL.Query().Get("dryRun") != "" && user != "":
			body, _ := io.ReadAll(r.Body)
			var obj map[string]any
			if json.Unmarshal(body, &obj) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(obj)
		case r.Method == http.MethodGet && user != "" && strings.HasSuffix(r.URL.Path, "/users/"+user):
			_, _ = w.Write([]byte(`{"apiVersion":"management.cattle.io/v3","kind":"User","metadata":{"name":"` + user + `"},"username":"` + user + `"}`))
		case r.Method == http.MethodGet && user != "":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","metadata":{},"items":[]}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Unauthorized","code":401}`))
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// takeBearers is the bearer of every request since the last call.
func (s *objectServer) takeBearers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.bearers
	s.bearers = nil
	return out
}

// The credential stores an object fixture can declare.
const (
	objectFileStore     = "file"
	objectKeychainStore = "keychain"
)

// objectFixture is a config directory written from cfg, with each profile's
// token, <name>-id:secret, in the declared store, a server that answers each
// token with the profile's recorded user id, and the record of every
// identity, credential and keychain operation of a run.
type objectFixture struct {
	dir     string
	srv     *objectServer
	keyring *keyringTripwire
	store   config.CredStore

	mu  sync.Mutex
	ops []string
}

func objectToken(name string) string { return name + "-id:secret" }

// newObjectFixture writes the config build returns for the server URL into a
// new directory that RANCHER_CLI_CONFIG_DIR names, under store, and stores
// the token of every profile in the config whose record says it is stored.
func newObjectFixture(t *testing.T, store string, build func(url string) *config.Config) *objectFixture {
	t.Helper()
	keyring.MockInit()
	f := &objectFixture{keyring: &keyringTripwire{}}
	home := t.TempDir()
	for _, v := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "APPDATA", "LOCALAPPDATA"} {
		t.Setenv(v, home)
	}
	f.dir = t.TempDir()
	t.Setenv(config.EnvConfigDir, f.dir)
	for _, name := range []string{config.EnvURL, config.EnvToken, config.EnvProfile, config.EnvCredentialStore} {
		t.Setenv(name, "")
	}
	t.Chdir(t.TempDir())
	users := map[string]string{}
	f.srv = newObjectServer(t, users)
	t.Setenv(config.EnvCACert, string(pemFromServer(t, f.srv.srv)))
	cfg := build(f.srv.srv.URL)
	cfg.CredentialStore = store
	cfg.SetPath(config.FilePath(f.dir))
	require.NoError(t, cfg.Write())
	t.Cleanup(config.SetKeyringBackendForTest(f.keyring))
	if store == objectKeychainStore {
		var err error
		f.store, _, err = config.OpenResolvedStore("keychain", f.dir)
		require.NoError(t, err)
	} else {
		f.store = config.NewFileStore(f.dir)
	}
	for name, s := range cfg.Profiles {
		f.setToken(t, name, s)
	}
	f.keyring.forget()
	t.Cleanup(config.SetIdentityObserverForTest(f.note))
	config.SetKeyringObserverForTest(func(op string) { f.note("keyring" + op) })
	t.Cleanup(func() { config.SetKeyringObserverForTest(nil) })
	return f
}

// setToken stores the token of the profile name when its record says a login
// is stored, and makes the server answer the record's user id for it.
func (f *objectFixture) setToken(t *testing.T, name string, s config.Server) {
	t.Helper()
	// A profile named empty... records a stored login whose store holds no
	// token.
	if s.Provenance == "" && s.TokenRef == nil || s.LoggedOutAt != "" || strings.HasPrefix(name, "empty") {
		return
	}
	f.srv.mu.Lock()
	f.srv.users[objectToken(name)] = "u-" + name
	if s.User.ID != "" {
		f.srv.users[objectToken(name)] = s.User.ID
	}
	f.srv.mu.Unlock()
	require.NoError(t, f.store.SetToken(config.ServerRef{Name: name, URL: s.URL}, objectToken(name)))
}

func (f *objectFixture) note(op string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, op)
}

// counts is how many times each operation ran since the last call.
func (f *objectFixture) counts() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for _, op := range f.ops {
		out[op]++
	}
	f.ops = nil
	return out
}
