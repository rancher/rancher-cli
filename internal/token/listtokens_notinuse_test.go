package token

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestListTokensSaysWhichRecordsAreNotInUse asserts the inUse field, the
// reason and message of a record not in use, and the STATE column: after a
// login of prod, the record of its earlier credential is not in use, both
// at its key and once the exec plugin's read moved it to
// tokens-not-in-use.yaml, and a record still served is in use with no reason.
func TestListTokensSaysWhichRecordsAreNotInUse(t *testing.T) {
	dir := t.TempDir()
	seed := &config.Config{Profiles: map[string]config.Server{"prod": {URL: "https://r.ex", CacheBindingID: "b1"}, "dev": {URL: "https://r.ex", CacheBindingID: "b2"}}}
	seed.SetPath(config.FilePath(dir))
	require.NoError(t, seed.Write())
	store := config.NewFileStore(dir)
	ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-prod", UID: "uid-token-prod"}
	require.NoError(t, store.SetCachedCred("prod@https://r.ex/c-1", "ext/token-prod:s", time.Now().Add(time.Hour), "prod", "https://r.ex", "c-1",
		testBinding(t, dir, "prod", "https://r.ex", "c-1").WithCreatedToken(ref, "u-1")))
	require.NoError(t, store.SetCachedCred("dev@https://r.ex/c-2", "ext/token-dev:s", time.Now().Add(time.Hour), "dev", "https://r.ex", "c-2",
		testBinding(t, dir, "dev", "https://r.ex", "c-2").WithCreatedToken(&clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-dev", UID: "uid-token-dev"}, "u-1")))
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	s := cfg.Entry("prod")
	require.NoError(t, config.AdvanceCacheBinding(&s))
	cfg.SetEntry("prod", s)
	require.NoError(t, cfg.Write())

	type item struct {
		Key     string  `json:"key"`
		Name    string  `json:"name"`
		InUse   *bool   `json:"inUse"`
		Reason  *string `json:"reason"`
		Message *string `json:"message"`
	}
	list := func() (map[string]item, map[string][]string) {
		t.Helper()
		res, err := NewListTokensCommand(dir, store).(runtime.ReadCommand).Execute(t.Context(), tin{}, ui.Discard())
		require.NoError(t, err)
		l := res.Data.(credList)
		require.Equal(t, []string{"NAME", "SERVER", "CLUSTER", "TOKEN", "EXPIRY", "STATE"}, l.Columns())
		rows := map[string][]string{}
		for _, r := range l.Rows() {
			rows[r[0]] = r
		}
		raw, err := json.Marshal(res.Data)
		require.NoError(t, err)
		var decoded []item
		require.NoError(t, json.Unmarshal(raw, &decoded))
		items := map[string]item{}
		for _, it := range decoded {
			require.NotNil(t, it.InUse, "every item carries inUse: %s", raw)
			items[it.Name] = it
		}
		return items, rows
	}
	for _, moved := range []bool{false, true} {
		if moved {
			_, err := store.GetCachedCredDetail("prod@https://r.ex/c-1", anchorFor(dir))
			require.ErrorIs(t, err, config.ErrNoToken)
		}
		items, rows := list()
		require.Len(t, items, 2)
		prod, dev := items["prod"], items["dev"]
		assert.False(t, *prod.InUse, "moved %v", moved)
		require.NotNil(t, prod.Reason)
		assert.Equal(t, string(config.NotInUseLogin), *prod.Reason)
		require.NotNil(t, prod.Message)
		assert.Equal(t, "the credential of prod changed since it was cached", *prod.Message)
		assert.Equal(t, moved, prod.Key == config.KeptTokenKey("https://r.ex", *ref), "the key the item shows: %s", prod.Key)
		assert.Equal(t, "not in use", rows["prod"][5])
		assert.True(t, *dev.InUse)
		assert.Nil(t, dev.Reason)
		assert.Nil(t, dev.Message)
		assert.Empty(t, rows["dev"][5])
	}
}
