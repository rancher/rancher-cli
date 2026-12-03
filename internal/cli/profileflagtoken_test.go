package cli

import (
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// completionProfile makes the line being completed name profile with
// --profile, until the test ends.
func completionProfile(t *testing.T, profile string) {
	t.Helper()
	storedConfigMu.Lock()
	storedProfileFlag.value, storedProfileFlag.typed = profile, true
	storedConfigMu.Unlock()
	t.Cleanup(func() {
		storedConfigMu.Lock()
		storedProfileFlag.value, storedProfileFlag.typed = "", false
		storedConfigMu.Unlock()
	})
}

// storedProfileUnset makes the line being completed type no --profile.
func storedProfileUnset(t *testing.T) {
	t.Helper()
	storedConfigMu.Lock()
	storedProfileFlag.value, storedProfileFlag.typed = "", false
	storedConfigMu.Unlock()
}

// profileCacheFixture is a directory with the entries alice (default) and bob
// at one server, bob's recorded user, and the kubectl cache record of each
// entry for the cluster c-abc when the names are listed.
func profileCacheFixture(t *testing.T, cached ...string) {
	t.Helper()
	profileCacheFixtureWithDefault(t, "alice", cached...)
}

// profileCacheFixtureWithDefault is profileCacheFixture with defaultProfile as
// the default profile, empty for none.
func profileCacheFixtureWithDefault(t *testing.T, defaultProfile string, cached ...string) {
	t.Helper()
	keyring.MockInit()
	storedConfigMu.Lock()
	storedProfileFlag.value, storedProfileFlag.typed = "", false
	storedConfigMu.Unlock()
	t.Setenv(config.EnvToken, "")
	t.Setenv(config.EnvURL, "")
	t.Setenv(config.EnvProfile, "")
	const server = "https://rancher.example.com"
	dir := t.TempDir()
	cfg := &config.Config{
		DefaultProfile: defaultProfile,
		Profiles: map[string]config.Server{
			"alice": {URL: server, User: config.UserByID("user-alice"), CacheBindingID: "b-alice"},
			"bob":   {URL: server, User: config.UserByID("user-bob"), CacheBindingID: "b-bob"},
		},
	}
	store := config.NewFileStore(dir)
	for _, name := range cached {
		require.NoError(t, store.SetCachedCred(
			config.CacheKey(name, server, "c-abc"),
			name+"-tok", time.Now().Add(time.Hour), name, server, "c-abc",
			config.CacheBindingForSeed(dir, cfg, name, server, "c-abc"),
		))
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	setStoredConfigForTest(t, cfg, dir)
}

// TestCompletionUnderAProfileUsesOnlyThatProfilesCachedToken asserts that the
// kubectl cache branch of the completion token, under --profile bob, keeps
// only the records of bob before it checks that exactly one record matches:
// two profiles for one server, each with its record, give bob's token; with
// only alice's record bob gets no token, and never alice's. With no --profile
// the default profile's record is used: alice's with two records, nothing
// with only bob's.
func TestCompletionUnderAProfileUsesOnlyThatProfilesCachedToken(t *testing.T) {
	profileCacheFixture(t, "alice", "bob")
	assert.Equal(t, "alice-tok", resolveCompletionToken("c-abc").Token, "no --profile: the default profile's record")
	profileCacheFixture(t, "bob")
	assert.Empty(t, resolveCompletionToken("c-abc").Token, "no --profile: bob's record is never the default profile's")
	profileCacheFixture(t, "alice", "bob")
	completionProfile(t, "bob")
	assert.Equal(t, "bob-tok", resolveCompletionToken("c-abc").Token)

	profileCacheFixture(t, "alice")
	completionProfile(t, "bob")
	assert.Empty(t, resolveCompletionToken("c-abc").Token, "bob has no record: alice's is never used")
}

// TestCompletionWithNoProfileThatResolvesUsesNoCachedToken asserts that with
// no --profile, no default profile and RANCHER_CLI_URL naming the server, the
// kubectl cache branch of the completion token offers no token, whatever
// records the cache holds for that server: no profile's user is the record's
// owner, and the line would otherwise send one profile's token on behalf of
// none.
func TestCompletionWithNoProfileThatResolvesUsesNoCachedToken(t *testing.T) {
	profileCacheFixtureWithDefault(t, "", "alice")
	t.Setenv(config.EnvURL, "https://rancher.example.com")
	require.Equal(t, "https://rancher.example.com", resolveCompletionConnection().ServerURL, "the variable names the server")
	assert.Empty(t, resolveCompletionToken("c-abc").Token, "one record, no profile: no token")

	profileCacheFixtureWithDefault(t, "", "alice", "bob")
	t.Setenv(config.EnvURL, "https://rancher.example.com")
	assert.Empty(t, resolveCompletionToken("c-abc").Token, "two records, no profile: no token")
}

// TestCompletionWithTheDefaultAtAnotherServerUsesNoCachedToken asserts that
// with no --profile the default profile is the profile of the kubectl cache
// branch only for the server it is at: with RANCHER_CLI_URL naming another
// server no profile resolves there, so no record at that server is judged as
// the default's, also one made from a credential of an entry named like the
// default. At its own server the default's record is used.
func TestCompletionWithTheDefaultAtAnotherServerUsesNoCachedToken(t *testing.T) {
	keyring.MockInit()
	storedProfileUnset(t)
	t.Setenv(config.EnvToken, "")
	t.Setenv(config.EnvProfile, "")
	const (
		serverA = "https://a.example.com"
		serverB = "https://b.example.com"
	)
	dir := t.TempDir()
	cfg := &config.Config{
		DefaultProfile: "alice",
		Profiles:       map[string]config.Server{"alice": {URL: serverA, CacheBindingID: "b-alice"}},
	}
	// alice was at the other server before it moved: a record made from its
	// credential there names alice and the other server.
	before := &config.Config{Profiles: map[string]config.Server{"alice": {URL: serverB, CacheBindingID: "b-alice"}}}
	store := config.NewFileStore(dir)
	require.NoError(t, store.SetCachedCred(config.CacheKey("alice", serverA, "c-abc"),
		"alice-tok", time.Now().Add(time.Hour), "alice", serverA, "c-abc",
		config.CacheBindingForSeed(dir, cfg, "alice", serverA, "c-abc")))
	require.NoError(t, store.SetCachedCred(config.CacheKey("alice", serverB, "c-abc"),
		"b-tok", time.Now().Add(time.Hour), "alice", serverB, "c-abc",
		config.CacheBindingForSeed(dir, before, "alice", serverB, "c-abc")))
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	setStoredConfigForTest(t, cfg, dir)

	name, ok := completionCacheProfile(config.Selection{}, serverA)
	assert.True(t, ok, "the default's own server")
	assert.Equal(t, "alice", name)
	_, ok = completionCacheProfile(config.Selection{}, serverB)
	assert.False(t, ok, "no profile at the other server")
	name, ok = completionCacheProfile(config.Selection{Name: "bob", Source: config.SelectedByFlag}, serverB)
	assert.True(t, ok, "a profile the line names is the line's own")
	assert.Equal(t, "bob", name)

	t.Setenv(config.EnvURL, serverA)
	require.Equal(t, serverA, resolveCompletionConnection().ServerURL)
	assert.Equal(t, "alice-tok", resolveCompletionToken("c-abc").Token, "the default's own server: its record")

	t.Setenv(config.EnvURL, serverB)
	require.Equal(t, serverB, resolveCompletionConnection().ServerURL, "the variable names the other server")
	assert.Empty(t, resolveCompletionToken("c-abc").Token, "the record at the other server is never the default's")
}

// TestCompletionUnderAProfileThatIsRefusedHasNoConnection asserts that a line
// whose profile (from --profile or RANCHER_CLI_PROFILE) no server entry has,
// comes with RANCHER_CLI_TOKEN, or comes with RANCHER_CLI_URL for another
// server resolves no connection and no token.
func TestCompletionUnderAProfileThatIsRefusedHasNoConnection(t *testing.T) {
	profileCacheFixture(t, "bob")
	completionProfile(t, "bob")
	require.Equal(t, "https://rancher.example.com", resolveCompletionConnection().ServerURL)
	storedProfileUnset(t)
	t.Setenv(config.EnvProfile, "bob")
	require.Equal(t, "https://rancher.example.com", resolveCompletionConnection().ServerURL, "RANCHER_CLI_PROFILE names bob")
	t.Setenv(config.EnvProfile, "")

	for name, set := range map[string]func(){
		"a name that no server entry has":      func() { completionProfile(t, "gone") },
		"RANCHER_CLI_PROFILE with such a name": func() { storedProfileUnset(t); t.Setenv(config.EnvProfile, "gone") },
		"the token variable":                   func() { t.Setenv(config.EnvToken, "t-id:t-secret") },
		"another server's URL":                 func() { t.Setenv(config.EnvURL, "https://other.example.com") },
		"an empty --profile":                   func() { completionProfile(t, " ") },
	} {
		profileCacheFixture(t, "bob")
		completionProfile(t, "bob")
		set()
		assert.Empty(t, resolveCompletionConnection().ServerURL, name)
		assert.Empty(t, resolveCompletionToken("c-abc").Token, name)
	}
}

// TestCompletionUnderAProfileWithNoStoredConfigHasNoConnection asserts that a
// line that names a profile, with --profile or RANCHER_CLI_PROFILE, resolves
// no connection and no token when the run has no config (the file does not
// parse), also with RANCHER_CLI_URL and RANCHER_CLI_TOKEN set: the run would
// refuse the config.
func TestCompletionUnderAProfileWithNoStoredConfigHasNoConnection(t *testing.T) {
	profileCacheFixture(t, "bob")
	setStoredConfig(nil, t.TempDir())
	t.Cleanup(func() { setStoredConfig(nil, "") })
	t.Setenv(config.EnvURL, "https://rancher.example.com")
	t.Setenv(config.EnvToken, "t-id:t-secret")
	require.Equal(t, "https://rancher.example.com", resolveCompletionConnection().ServerURL, "no profile: the variables stand")
	completionProfile(t, "bob")
	assert.Empty(t, resolveCompletionConnection().ServerURL, "--profile bob")
	assert.Empty(t, resolveCompletionToken("c-abc").Token, "--profile bob")
	storedProfileUnset(t)
	t.Setenv(config.EnvProfile, "bob")
	assert.Empty(t, resolveCompletionConnection().ServerURL, "RANCHER_CLI_PROFILE=bob")
	assert.Empty(t, resolveCompletionToken("c-abc").Token, "RANCHER_CLI_PROFILE=bob")
}
