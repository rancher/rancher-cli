package token

import (
	"errors"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCacheProbeKeyGivesNoKeyForAnUnusableServer asserts that the probe key
// of a server URL that carries userinfo or does not parse is none, so the
// probe misses and the run reaches connectionTarget, which refuses it: a hit
// and a miss with the same URL exit the same way.
func TestCacheProbeKeyGivesNoKeyForAnUnusableServer(t *testing.T) {
	t.Parallel()
	for _, server := range []string{
		"https://u:pwzq7@r.ex", "u:pwzq7@r.ex", "https://u@r.ex", "https://:pwzq7@r.ex",
		"https://u:pwzq7@r.ex:abc", "https://u:pwzq7@:443",
	} {
		key, _, ok := computeCacheProbeKey("prod", server, "c-1", "", "")
		assert.False(t, ok, server)
		assert.Empty(t, key, server)
	}
	key, _, ok := computeCacheProbeKey("prod", "r.ex", "c-1", "", "")
	require.True(t, ok)
	assert.Equal(t, config.CacheKeyFor("prod", "https://r.ex", "c-1", "", ""), key)
}

// TestGetTokenProbeMissesForAServerWithUserinfo asserts that a cached
// credential that the same URL without userinfo hits is not served for a
// --server that carries userinfo, on the exec plugin's probe and on the
// legacy token command's.
func TestGetTokenProbeMissesForAServerWithUserinfo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := config.NewFileStore(dir)
	identity := config.CanonicalServerIdentity("https://r.ex")
	exp := time.Now().Add(time.Hour)
	require.NoError(t, seedCache(t, dir, store, config.CacheKey("prod", identity, "c-1"), "cached-tok", exp, "prod", identity, "c-1"))
	shim := config.LegacyCachePrefix + "alice"
	require.NoError(t, seedCache(t, dir, store, config.CacheKey(shim, identity, "c-1"), "cached-tok", exp, shim, identity, "c-1"))

	cmd := tokenCmd{dir: dir, store: store, anchor: anchorFor(dir)}
	_, _, _, hit, _, _ := cmd.probeFlagCache("prod", "https://r.ex", "c-1", "", "", ui.Discard())
	require.True(t, hit, "the same URL without userinfo is a hit")
	_, _, _, hit, _, _ = cmd.probeFlagCache("prod", "https://u:pwzq7@r.ex", "c-1", "", "", ui.Discard())
	assert.False(t, hit, "a URL with userinfo is a miss")

	_, _, _, hit, _, _, _ = shimProbeFlagCache(dir, shim, "https://r.ex", "c-1", anchorFor(dir), ui.Discard())
	require.True(t, hit, "the same URL without userinfo is a hit")
	_, _, _, hit, _, _, _ = shimProbeFlagCache(dir, shim, "https://u:pwzq7@r.ex", "c-1", anchorFor(dir), ui.Discard())
	assert.False(t, hit, "a URL with userinfo is a miss")
}

// TestAServerVariableThatCannotBeUsedIsRefusedWithItsOrigin asserts that a
// RANCHER_CLI_URL the plugin cannot use - one that holds a user name or
// password, does not parse, or has a scheme other than http or https - is
// refused as a validation error that names the variable, before any entry or
// credential is read.
func TestAServerVariableThatCannotBeUsedIsRefusedWithItsOrigin(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{DefaultProfile: "prod", Profiles: map[string]config.Server{"prod": {URL: "https://r.ex"}}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	for _, bad := range []string{"https://u:pwzq7@r.ex", "https://r.ex:abc", "ftp://r.ex"} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv(config.EnvURL, bad)
			store := &errGetTokenStore{CredStore: config.NewFileStore(dir), errName: "prod"}
			_, _, _, err := tokenCmd{dir: dir, store: store}.resolveConn("", "c-1", "", false)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			require.ErrorContains(t, err, config.EnvURL)
			assert.NotContains(t, err.Error(), "pwzq7", "the error holds no part of the password")
		})
	}
}

// TestRecordedUserIDsForAnUnusableServerVariable asserts that completion of
// --user-id gives no value when the server it would use, RANCHER_CLI_URL, is
// refused, none when the variable is unset whatever the current entry is, and
// the owner the entry at the server records when it is usable.
func TestRecordedUserIDsForAnUnusableServerVariable(t *testing.T) {
	for _, tc := range []struct {
		variable string
		url      string
		want     []string
	}{
		{"https://r.ex", "https://r.ex", []string{"u-abc12"}},
		{"https://u:pwzq7@r.ex", "https://r.ex", nil},
		{"https://r.ex:abc", "https://r.ex", nil},
		{"", "https://r.ex", nil},
	} {
		t.Setenv(config.EnvURL, tc.variable)
		cfg := &config.Config{DefaultProfile: "prod", Profiles: map[string]config.Server{"prod": {URL: tc.url, User: config.UserByID("u-abc12")}}}
		assert.Equal(t, tc.want, RecordedUserIDs(cfg, "", "prod", "c-1"), "variable %q", tc.variable)
	}
}
