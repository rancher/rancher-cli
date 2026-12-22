package config

import (
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTheUIDOfATokenSurvivesEveryWriteOfThisBuild asserts that the uid of a
// recorded token is read back unchanged from config.yaml, token-cache.yaml
// (written through a cache binding) and tokens-not-in-use.yaml (written by
// the reader that moves a record), and that the list of tokens not in use
// carries it.
func TestTheUIDOfATokenSurvivesEveryWriteOfThisBuild(t *testing.T) {
	ref := clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-abc", UID: "uid-abc"}

	t.Run("config.yaml", func(t *testing.T) {
		dir := t.TempDir()
		cfg := &Config{Profiles: map[string]Server{"prod": {
			URL: "https://r.ex", TokenRef: &ref,
			SupersededTokens: []SupersededToken{{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-old", UID: "uid-old"},
				LastAttempt: &clierr.RevokeOutcome{Ref: &ref, Result: clierr.ResultFailed}}},
		}}}
		cfg.SetPath(FilePath(dir))
		require.NoError(t, cfg.Write())
		got, err := Load(FilePath(dir))
		require.NoError(t, err)
		require.NotNil(t, got.Entry("prod").TokenRef)
		assert.Equal(t, ref, *got.Entry("prod").TokenRef)
		require.Len(t, got.Entry("prod").SupersededTokens, 1)
		assert.Equal(t, "uid-old", got.Entry("prod").SupersededTokens[0].Ref.UID)
		assert.Equal(t, "uid-abc", got.Entry("prod").SupersededTokens[0].LastAttempt.Ref.UID)
	})

	t.Run("token-cache.yaml", func(t *testing.T) {
		x := newReaderFixture(t)
		cfg, err := Load(FilePath(x.dir))
		require.NoError(t, err)
		b := CacheBindingFor(x.canon, cfg, "prod").WithCreatedToken(&ref, "u-1")
		require.NoError(t, x.store.SetCachedCred("k", "tok", time.Now().Add(time.Hour), "prod", "https://r.ex", "c-1", b))
		creds, err := x.store.ListCachedCreds()
		require.NoError(t, err)
		require.Len(t, creds, 1)
		require.NotNil(t, creds[0].TokenRef)
		assert.Equal(t, ref, *creds[0].TokenRef, "the write of a cache record must keep the uid of the token")
		inUse, _ := x.files()
		require.NotNil(t, inUse["k"].TokenRef)
		assert.Equal(t, "uid-abc", inUse["k"].TokenRef.UID)
	})

	t.Run("tokens-not-in-use.yaml", func(t *testing.T) {
		x := newReaderFixture(t)
		rec := x.ownRecord("t1")
		rec.TokenRef.UID = "uid-t1"
		x.write(map[string]cachedCred{"k": rec})
		x.edit(func(c *Config) { c.DeleteEntry("prod") })
		_, removed, err := x.read("k")
		require.ErrorIs(t, err, ErrNoToken)
		require.NotNil(t, removed)
		assert.Equal(t, "uid-t1", removed.TokenRef.UID)
		_, notInUse := x.files()
		require.Len(t, notInUse, 1)
		for _, c := range notInUse {
			assert.Equal(t, "uid-t1", c.TokenRef.UID, "the moved record keeps the uid")
		}
		listed, err := TokensNotInUse(x.dir)
		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Equal(t, "uid-t1", listed[0].TokenRef.UID)
	})
}

// TestTheCredentialReportWritesTheUIDOfTheToken asserts the credential report
// of an entry carries the recorded uid in tokenRef, and leaves it out of the
// report of a record that has none.
func TestTheCredentialReportWritesTheUIDOfTheToken(t *testing.T) {
	s := Server{Provenance: clierr.ProvenanceDerived, TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-abc", UID: "uid-abc"}}
	r := ReportCredential(s, "")
	require.NotNil(t, r.TokenRef)
	assert.Equal(t, TokenRefReport{Kind: "ext", Name: "token-abc", UID: "uid-abc"}, *r.TokenRef)
	s.TokenRef.UID = ""
	r = ReportCredential(s, "")
	require.NotNil(t, r.TokenRef)
	assert.Empty(t, r.TokenRef.UID)
}
