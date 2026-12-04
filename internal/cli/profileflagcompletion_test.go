package cli_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// profileCompletionServer is a server that records the bearer token of every
// request it gets.
type profileCompletionServer struct {
	mu      sync.Mutex
	bearers []string
}

func (s *profileCompletionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.bearers = append(s.bearers, r.Header.Get("Authorization"))
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v1/management.cattle.io.projects/c-abc" {
		_, _ = w.Write([]byte(`{"count":1,"revision":"1","data":[{"id":"c-abc/p-xyz","metadata":{"name":"p-xyz"},"spec":{"clusterName":"c-abc","displayName":"prod"}}]}`))
		return
	}
	_, _ = w.Write([]byte(`{"items":[]}`))
}

func (s *profileCompletionServer) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.bearers
	s.bearers = nil
	return out
}

// profileCompletionEnv is a directory with the entries alice (default), bob
// and the exec plugin's own login entry exec-login-x at one server, the file
// credential store with a token for alice and bob, and network completion on.
func profileCompletionEnv(t *testing.T) (*profileCompletionServer, string) {
	t.Helper()
	srv := &profileCompletionServer{}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	t.Setenv(config.EnvCredentialStore, "file")
	for _, name := range []string{config.EnvToken, config.EnvURL, config.EnvProfile} {
		t.Setenv(name, "")
	}
	cfg := &config.Config{
		DefaultProfile:  "alice",
		CredentialStore: "file",
		Completion:      config.CompletionConfig{Network: true},
		Profiles: map[string]config.Server{
			"alice": {URL: ts.URL},
			"bob":   {URL: ts.URL},
		},
		PluginLogins: map[string]config.Server{
			"exec-login-x":               {URL: ts.URL},
			config.ExecLoginPrefix + "y": {URL: ts.URL},
		},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	store := config.NewFileStore(dir)
	require.NoError(t, store.SetToken(config.ServerRef{Name: "alice"}, "alice-id:alice-secret"))
	require.NoError(t, store.SetToken(config.ServerRef{Name: "bob"}, "bob-id:bob-secret"))
	return srv, ts.URL
}

// TestProfileValuesCompleteFromTheEntries asserts that --profile <TAB> and
// --profile=<TAB> on the root, a group and a leaf offer the sorted entry names
// without the exec plugin's own login entries, each as the command takes it,
// make no request, and that the exec plugin commands offer nothing.
func TestProfileValuesCompleteFromTheEntries(t *testing.T) {
	srv, _ := profileCompletionEnv(t)
	for _, words := range [][]string{nil, {"get"}, {"get", "pods"}, {"config"}, {"auth", "status"}} {
		got := extractTokens(runNameLikeCompletion(t, slices.Concat(words, []string{"--profile"}), ""))
		assert.Equal(t, []string{"alice", "bob"}, got, "rancher %v --profile <TAB>", words)
		got = extractTokens(runNameLikeCompletion(t, words, "--profile="))
		assert.Equal(t, []string{"--profile=alice", "--profile=bob"}, got, "rancher %v --profile=<TAB>", words)
	}
	for _, words := range [][]string{{"auth", "get-token"}, {"token"}} {
		assert.Empty(t, extractTokens(runNameLikeCompletion(t, slices.Concat(words, []string{"--profile"}), "")), "rancher %v --profile <TAB>", words)
		assert.Empty(t, extractTokens(runNameLikeCompletion(t, words, "--profile=")), "rancher %v --profile=<TAB>", words)
	}
	assert.Empty(t, srv.take(), "no request")
}

// TestLiveCompletionUnderAProfileUsesThatProfilesLoginOrNothing asserts that a
// line with --profile bob completes with the login of bob; a line with a name
// that no server entry has, with RANCHER_CLI_TOKEN set, or with RANCHER_CLI_URL for
// another server completes nothing that needs a server and makes no request.
func TestLiveCompletionUnderAProfileUsesThatProfilesLoginOrNothing(t *testing.T) {
	srv, url := profileCompletionEnv(t)
	base := []string{"get", "pods", "--cluster", "c-abc"}

	got := runNameLikeCompletion(t, slices.Concat(base, []string{"--profile", "bob"}), "--project=")
	assert.Contains(t, got, "p-xyz")
	bearers := srv.take()
	require.NotEmpty(t, bearers)
	for _, b := range bearers {
		assert.Equal(t, "Bearer bob-id:bob-secret", b)
	}

	got = runNameLikeCompletion(t, base, "--project=")
	assert.Contains(t, got, "p-xyz", "the default is alice")
	for _, b := range srv.take() {
		assert.Equal(t, "Bearer alice-id:alice-secret", b)
	}

	t.Setenv(config.EnvProfile, "bob")
	got = runNameLikeCompletion(t, base, "--project=")
	assert.Contains(t, got, "p-xyz", "RANCHER_CLI_PROFILE names bob")
	bearers = srv.take()
	require.NotEmpty(t, bearers)
	for _, b := range bearers {
		assert.Equal(t, "Bearer bob-id:bob-secret", b)
	}
	got = runNameLikeCompletion(t, slices.Concat(base, []string{"--profile", "alice"}), "--project=")
	assert.Contains(t, got, "p-xyz", "--profile alice replaces RANCHER_CLI_PROFILE")
	for _, b := range srv.take() {
		assert.Equal(t, "Bearer alice-id:alice-secret", b)
	}
	t.Setenv(config.EnvProfile, "")

	for name, run := range map[string]func() string{
		"a name that no server entry has": func() string {
			return runNameLikeCompletion(t, slices.Concat(base, []string{"--profile", "gone"}), "--project=")
		},
		"RANCHER_CLI_PROFILE with a name that no server entry has": func() string {
			t.Setenv(config.EnvProfile, "gone")
			return runNameLikeCompletion(t, base, "--project=")
		},
		"the token variable beside RANCHER_CLI_PROFILE": func() string {
			t.Setenv(config.EnvProfile, "bob")
			t.Setenv(config.EnvToken, "t-id:t-secret")
			return runNameLikeCompletion(t, base, "--project=")
		},
		"the token variable": func() string {
			t.Setenv(config.EnvToken, "t-id:t-secret")
			return runNameLikeCompletion(t, slices.Concat(base, []string{"--profile", "bob"}), "--project=")
		},
		"another server's URL": func() string {
			t.Setenv(config.EnvURL, "https://elsewhere.example.com")
			return runNameLikeCompletion(t, slices.Concat(base, []string{"--profile=bob"}), "--project=")
		},
	} {
		srv.take()
		assert.Empty(t, extractTokens(run()), name)
		assert.Empty(t, srv.take(), "%s: no request", name)
		t.Setenv(config.EnvToken, "")
		t.Setenv(config.EnvURL, "")
		t.Setenv(config.EnvProfile, "")
	}
	_ = url
}

// TestAuthStatusCompletesTheProfileNamesOnly asserts auth status <TAB> offers
// exactly the profile names, in order and without the plugin logins, makes
// no request and reads no credential, and that auth status resolves each
// candidate as offered to that profile.
func TestAuthStatusCompletesTheProfileNamesOnly(t *testing.T) {
	srv, _ := profileCompletionEnv(t)
	var mu sync.Mutex
	var ops []string
	t.Cleanup(config.SetIdentityObserverForTest(func(op string) {
		mu.Lock()
		defer mu.Unlock()
		ops = append(ops, op)
	}))
	got := extractTokens(runNameLikeCompletion(t, []string{"auth", "status"}, ""))
	assert.Equal(t, []string{"alice", "bob"}, got)
	assert.Empty(t, srv.take(), "no request")
	mu.Lock()
	assert.NotContains(t, ops, "credentialsread", "no credential is read")
	mu.Unlock()
	dir, err := config.ResolveDir("")
	require.NoError(t, err)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	for _, name := range got {
		eff, err := cfg.EffectiveFor(config.NewFileStore(dir), config.NewArgumentSelection(name))
		require.NoError(t, err, name)
		assert.Equal(t, name, eff.ServerName, "auth status %s checks the profile offered", name)
	}
}
