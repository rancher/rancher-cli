package configcmd

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRecordStateIsNoUIDForAnExtRecordWithNoUIDOnly asserts config status
// reports the state noUid for an ext record with no recorded uid, whoever
// owns it, and keeps the owner states for an ext record with a uid and for a
// v3 record, which has no uid by design.
func TestRecordStateIsNoUIDForAnExtRecordWithNoUIDOnly(t *testing.T) {
	t.Parallel()
	s := config.Server{URL: "https://r.ex", User: config.UserByID("user-a")}
	for _, tc := range []struct {
		name string
		rec  config.SupersededToken
		want string
	}{
		{"an ext record with no uid, same owner", config.SupersededToken{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t-1"}, UserID: "user-a"}, "noUid"},
		{"an ext record with no uid, unknown owner", config.SupersededToken{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t-1"}}, "noUid"},
		{"an ext record with a uid, same owner", config.SupersededToken{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t-1", UID: "uid-1"}, UserID: "user-a"}, "sameOwner"},
		{"an ext record with a uid, another owner", config.SupersededToken{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t-1", UID: "uid-1"}, UserID: "user-b"}, "differentOwner"},
		{"a v3 record with no uid, same owner", config.SupersededToken{Ref: clierr.TokenRef{Kind: clierr.TokenKindV3, Name: "t-1"}, UserID: "user-a"}, "sameOwner"},
		{"a v3 record with no uid, another owner", config.SupersededToken{Ref: clierr.TokenRef{Kind: clierr.TokenKindV3, Name: "t-1"}, UserID: "user-b"}, "differentOwner"},
		{"an ext record with no uid, another server", config.SupersededToken{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t-1"}, UserID: "user-a", Server: "https://old.ex"}, "otherServer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, recordState(s, tc.rec), "the state of a record follows its server, its owner and, for an ext token, its uid")
		})
	}
}

// TestConfigStatusWritesTheUIDOfEachToken asserts the report of a profile
// carries ref.uid for the current token and for each superseded record that
// has one, and no uid key for a record that has none.
func TestConfigStatusWritesTheUIDOfEachToken(t *testing.T) {
	t.Parallel()
	s := config.Server{
		URL: "https://r.ex", Provenance: clierr.ProvenanceDerived, User: config.UserByID("user-a"),
		TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t-live", UID: "uid-live"},
		SupersededTokens: []config.SupersededToken{
			{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t-old", UID: "uid-old"}, UserID: "user-a", SupersededAt: "2026-09-01T00:00:00Z"},
			{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t-older"}, UserID: "user-a", SupersededAt: "2026-08-01T00:00:00Z"},
		},
	}
	report := entryReport("prod", s)
	current, ok := report["currentToken"].(map[string]any)
	require.True(t, ok)
	ref, ok := current["ref"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "uid-live", ref["uid"], "config status must write ref.uid of the current token")
	records, ok := report["supersededTokens"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, records, 2)
	byName := map[string]map[string]any{}
	for _, r := range records {
		rr, ok := r["ref"].(map[string]any)
		require.True(t, ok)
		byName[rr["name"].(string)] = rr
	}
	assert.Equal(t, "uid-old", byName["t-old"]["uid"])
	assert.NotContains(t, byName["t-older"], "uid")
}
