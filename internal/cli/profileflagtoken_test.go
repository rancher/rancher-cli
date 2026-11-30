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
		CurrentServer: "alice",
		Servers: map[string]config.Server{
			"alice": {URL: server, TokenUserID: "user-alice"},
			"bob":   {URL: server, TokenUserID: "user-bob"},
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
// the branch is unchanged: two records give none.
func TestCompletionUnderAProfileUsesOnlyThatProfilesCachedToken(t *testing.T) {
	profileCacheFixture(t, "alice", "bob")
	assert.Empty(t, resolveCompletionToken("c-abc").Token, "no --profile: two records, no token")
	completionProfile(t, "bob")
	assert.Equal(t, "bob-tok", resolveCompletionToken("c-abc").Token)

	profileCacheFixture(t, "alice")
	completionProfile(t, "bob")
	assert.Empty(t, resolveCompletionToken("c-abc").Token, "bob has no record: alice's is never used")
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
