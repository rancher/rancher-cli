package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAKeptKeyTakenInTokensNotInUseIsNotGivenToAnotherToken asserts that the
// free-key search of a write that keeps a replaced record covers
// tokens-not-in-use.yaml: a kept-token: key a record there holds is skipped,
// and the kept record takes the next free key, so one key names one token
// across both files.
func TestAKeptKeyTakenInTokensNotInUseIsNotGivenToAnotherToken(t *testing.T) {
	const server = "https://r.ex"
	ref := clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-cch01"}
	dir := t.TempDir()
	cfg := &Config{TokenReuse: true, PluginLogins: map[string]Server{
		"exec-login-x": {URL: server + "/p", CacheBindingID: "b2", Provenance: clierr.ProvenanceExecLogin},
		"exec-login-y": {URL: server, CacheBindingID: "b1", Provenance: clierr.ProvenanceExecLogin},
	}}
	cfg.SetPath(FilePath(dir))
	require.NoError(t, cfg.Write())
	store := NewFileStore(dir)
	write := func(cluster, token string, created clierr.TokenRef) string {
		t.Helper()
		loaded, err := Load(FilePath(dir))
		require.NoError(t, err)
		key := CacheKeyFor("kube", CanonicalServerIdentity(server), cluster, "", "")
		require.NoError(t, store.SetCachedCred(key, token, time.Now().Add(time.Hour), "kube", server, cluster,
			CacheBindingForServer(CanonicalDir(dir), loaded, server, false).WithCreatedToken(&created, "u-a")))
		return key
	}
	first := write("c-1", "tok-a", ref)
	kept, err := SeedTokensNotInUseForTest(dir, first)
	require.NoError(t, err)
	require.Equal(t, []string{KeptTokenKey(server, ref)}, kept)

	write("c-2", "tok-b", ref)
	loaded, err := Load(FilePath(dir))
	require.NoError(t, err)
	e := loaded.Entry("exec-login-x")
	e.URL += "@x"
	loaded.SetEntry("exec-login-x", e)
	require.NoError(t, loaded.Write())
	write("c-2", "tok-new", clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-new"})

	inUse, err := store.(*fileStore).readCache()
	require.NoError(t, err)
	notInUse, err := store.(*fileStore).readNotInUse()
	require.NoError(t, err)
	assert.Equal(t, "tok-a", notInUse[KeptTokenKey(server, ref)].Token, "the record not in use keeps its key")
	assert.Equal(t, "tok-b", inUse[KeptTokenKey(server, ref)+"-2"].Token, "the kept record takes the next free key")
	assert.NotContains(t, inUse, KeptTokenKey(server, ref))
}

// TestDeleteAllCachedCredsRemovesTheNamedFiles asserts that the removal
// auth delete-token --all makes of a file it cannot read removes that file
// only, and that no file named removes both.
func TestDeleteAllCachedCredsRemovesTheNamedFiles(t *testing.T) {
	for _, file := range []string{TokenCacheFile, TokensNotInUseFile} {
		t.Run(file, func(t *testing.T) {
			dir, _ := revokeFixture(t)
			_, err := SeedTokensNotInUseForTest(dir, "own")
			require.NoError(t, err)
			require.NoError(t, NewFileStore(dir).DeleteAllCachedCreds(file))
			for _, f := range []string{TokenCacheFile, TokensNotInUseFile} {
				_, serr := os.Stat(filepath.Join(dir, f))
				assert.Equal(t, f == file, os.IsNotExist(serr), f)
			}
		})
	}
	dir, _ := revokeFixture(t)
	_, err := SeedTokensNotInUseForTest(dir, "own")
	require.NoError(t, err)
	require.NoError(t, NewFileStore(dir).DeleteAllCachedCreds())
	for _, f := range []string{TokenCacheFile, TokensNotInUseFile} {
		_, serr := os.Stat(filepath.Join(dir, f))
		assert.True(t, os.IsNotExist(serr), f)
	}
}

// TestReadOnlyCachedCredsReadsBothFiles asserts that the names auth
// delete-token completion offers include a record not in use.
func TestReadOnlyCachedCredsReadsBothFiles(t *testing.T) {
	dir, _ := revokeFixture(t)
	kept, err := SeedTokensNotInUseForTest(dir, "own")
	require.NoError(t, err)
	infos, err := ReadOnlyCachedCreds(dir)
	require.NoError(t, err)
	var keys []string
	for _, i := range infos {
		keys = append(keys, i.Key)
	}
	assert.ElementsMatch(t, []string{kept[0], "identified", "server"}, keys)
}
