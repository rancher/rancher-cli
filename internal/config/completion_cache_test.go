package config_test

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadOnlyCachedCredNoticesLoosePermissions asserts ReadOnlyCachedCred's
// standalone-function notice return (no store receiver exists to buffer it
// on): a group/world-readable token-cache.yaml notices once, and the
// second read for the same path is silent - the same dedupe fileStore's
// own loose-permission check applies, since both share the underlying
// warnLoosePermFI implementation.
func TestReadOnlyCachedCredNoticesLoosePermissions(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("loose-permission notice is intentionally disabled on Windows; ACL enforcement is the guarantee there")
	}
	dir := t.TempDir()
	store := config.NewFileStore(dir)
	require.NoError(t, store.SetCachedCred("k", "tok", time.Now().Add(time.Hour), "", "", "", config.CacheBindingForTest(dir, "", "")))
	require.NoError(t, os.Chmod(filepath.Join(dir, "token-cache.yaml"), 0o644))

	tok, _, notice, err := config.ReadOnlyCachedCred(dir, "k", testAnchorExternal(t, dir))
	require.NoError(t, err)
	assert.Equal(t, "tok", tok)
	assert.Contains(t, notice, "group/world-readable")

	_, _, notice2, err := config.ReadOnlyCachedCred(dir, "k", testAnchorExternal(t, dir))
	require.NoError(t, err)
	assert.Empty(t, notice2, "notice must fire once per path per process")
}

// TestReadOnlyCachedCredsNeverWrites is a pure file-store test: ReadOnlyCachedCreds
// reads token-cache.yaml directly and never touches the keyring.
// keyring.MockInit() is NOT needed.
// t.Parallel() is safe because no global state (keyring or env) is mutated.
func TestReadOnlyCachedCredsNeverWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := config.NewFileStore(dir)

	// Write one live and one expired entry.
	require.NoError(t, store.SetCachedCred(
		config.CacheKey("live", "https://rancher.example.com", "c-abc"),
		"token-live", time.Now().Add(time.Hour),
		"live", "https://rancher.example.com", "c-abc",
		config.CacheBindingForTest(dir, "", "")))
	require.NoError(t, store.SetCachedCred(
		config.CacheKey("expired", "https://rancher.example.com", "c-abc"),
		"token-expired", time.Now().Add(-time.Hour),
		"expired", "https://rancher.example.com", "c-abc",
		config.CacheBindingForTest(dir, "", "")))

	infos, err := config.ReadOnlyCachedCreds(dir)
	require.NoError(t, err)

	// Only the live entry is returned.
	assert.Len(t, infos, 1)
	assert.Equal(t, "live", infos[0].Name)

	// The file must not have been modified (expired entry still on disk).
	infos2, err := config.ReadOnlyCachedCreds(dir)
	require.NoError(t, err)
	assert.Len(t, infos2, 1, "expired entry must remain on disk (no prune write)")
}

// TestReadOnlyCachedCredsForClusterWithTokens verifies that the token is
// propagated in a single file read (no second parse needed).
func TestReadOnlyCachedCredsForClusterWithTokens(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := config.NewFileStore(dir)

	require.NoError(t, store.SetCachedCred(
		config.CacheKey("ctx", "https://rancher.example.com", "c-abc"),
		"my-token", time.Now().Add(time.Hour),
		"ctx", "https://rancher.example.com", "c-abc",
		config.CacheBindingForTest(dir, "", "")))

	entries, err := config.ReadOnlyCachedCredsForClusterWithTokens(dir, "https://rancher.example.com", "c-abc", testAnchorExternal(t, dir))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "ctx", entries[0].Name)
	assert.Equal(t, "my-token", entries[0].Token, "token must be present without a second file read")
}

func TestReadOnlyCachedCredsForClusterWithTokensExpiredExcluded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := config.NewFileStore(dir)

	require.NoError(t, store.SetCachedCred(
		config.CacheKey("ctx", "https://rancher.example.com", "c-abc"),
		"expired-tok", time.Now().Add(-time.Hour),
		"ctx", "https://rancher.example.com", "c-abc",
		config.CacheBindingForTest(dir, "", "")))

	entries, err := config.ReadOnlyCachedCredsForClusterWithTokens(dir, "https://rancher.example.com", "c-abc", testAnchorExternal(t, dir))
	require.NoError(t, err)
	assert.Empty(t, entries, "expired entries must be excluded")
}

// testAnchorExternal is the anchor a reader in dir holds: the binding
// stamp read first, the config loaded after it. A directory with no
// entries serves a record bound to no entry, which is what these tests
// write.
func testAnchorExternal(t *testing.T, dir string) *config.CacheAnchor {
	t.Helper()
	anchor := config.NewCacheAnchor(dir)
	cfg, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	return anchor.WithConfig(cfg)
}

// TestCacheReadersAgreeOnTheOwnerOfARecord asserts that the reader the cluster
// completion uses, the reader of the delete-token completion and the file
// store's listing report the same owner for every kind of cached record: the
// user the server reported for a token the exec plugin created, and no owner
// for a record whose token the plugin did not create, whatever user the call
// gave with --user-id. The test first asserts that the reader of the cluster
// completion returns every seeded record; the three readers then compare the
// same records.
func TestCacheReadersAgreeOnTheOwnerOfARecord(t *testing.T) {
	t.Parallel()
	const (
		server  = "https://rancher.example.com"
		cluster = "c-abc"
	)
	dir := t.TempDir()
	cfg := &config.Config{
		Profiles: map[string]config.Server{
			"entry-a": {URL: server, CacheBindingID: "b-a"},
			"entry-b": {URL: server, CacheBindingID: "b-b"},
			"entry-c": {URL: server, CacheBindingID: "b-c"},
		},
	}
	store := config.NewFileStore(dir)
	ref := func(name string) *clierr.TokenRef {
		return &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: name}
	}
	var keys []string
	seed := func(key string, name string, binding config.CacheBinding) {
		t.Helper()
		keys = append(keys, key)
		require.NoError(t, store.SetCachedCred(key, "tok-"+name, time.Now().Add(time.Hour), name, server, cluster, binding))
	}
	keyOf := func(name, user string) string { return config.CacheKeyFor(name, server, cluster, user, "") }
	seedOf := func(name, user string) config.CacheBinding {
		return config.CacheBindingForSeedOf(dir, cfg, name, server, cluster, user, "")
	}

	want := map[string]string{}
	expect := func(key, owner string) { want[key] = owner }

	// The entry's own credential, with and without a created token.
	seed(keyOf("entry-a", ""), "entry-a", seedOf("entry-a", ""))
	expect(keyOf("entry-a", ""), "")
	seed(keyOf("entry-b", ""), "entry-b", seedOf("entry-b", "").WithCreatedToken(ref("token-own"), "user-b"))
	expect(keyOf("entry-b", ""), "user-b")

	// A call whose --name is the name of an entry, made without that entry's
	// own credential.
	seed(keyOf("entry-c", "user-c"), "entry-c",
		config.CacheBindingForLookup(dir, cfg, server, "entry-c", "", "user-c", "", false).WithCreatedToken(ref("token-identified"), "user-c"))
	expect(keyOf("entry-c", "user-c"), "user-c")

	// A call with a user and a name that identifies no entry.
	seed(keyOf("owner-d", "user-d"), "owner-d", seedOf("owner-d", "user-d").WithCreatedToken(ref("token-d"), "user-d"))
	expect(keyOf("owner-d", "user-d"), "user-d")
	seed(keyOf("owner-g", "user-g"), "owner-g", seedOf("owner-g", "user-g"))
	expect(keyOf("owner-g", "user-g"), "")
	// The plugin never writes a user that differs from the owner of the token
	// it created; the owner is the one the server reported, never the call's.
	seed(keyOf("owner-e", "user-e"), "owner-e", seedOf("owner-e", "user-e").WithCreatedToken(ref("token-e"), "user-f"))
	expect(keyOf("owner-e", "user-e"), "user-f")

	// A call with no user and no entry.
	seed(keyOf("slot", ""), "slot", seedOf("slot", ""))
	expect(keyOf("slot", ""), "")

	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())

	forCluster, err := config.ReadOnlyCachedCredsForClusterWithTokens(dir, server, cluster, testAnchorExternal(t, dir))
	require.NoError(t, err)
	clusterOwners := map[string]string{}
	for _, e := range forCluster {
		clusterOwners[e.Key] = e.TokenUserID
	}
	require.Len(t, clusterOwners, len(keys), "the anchor accepts every seeded record")
	for _, key := range keys {
		require.Contains(t, clusterOwners, key, "the anchor accepts the record")
	}

	readOnly, err := config.ReadOnlyCachedCreds(dir)
	require.NoError(t, err)
	readOnlyOwners := map[string]string{}
	for _, info := range readOnly {
		readOnlyOwners[info.Key] = info.TokenUserID
	}
	listed, err := store.ListCachedCreds()
	require.NoError(t, err)
	listedOwners := map[string]string{}
	for _, info := range listed {
		listedOwners[info.Key] = info.TokenUserID
	}

	for _, key := range keys {
		assert.Equal(t, want[key], clusterOwners[key], "cluster reader, %s", key)
		assert.Equal(t, want[key], readOnlyOwners[key], "read-only reader, %s", key)
		assert.Equal(t, want[key], listedOwners[key], "file store listing, %s", key)
	}
}
