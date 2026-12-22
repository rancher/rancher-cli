package configcmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestTokenRecordsShowAnUnknownLastAttempt asserts that config status and
// config set-token-reuse show a superseded token whose last delete has an
// unknown result as unknown, in the text and in the JSON report, as they show
// every stored result.
func TestTokenRecordsShowAnUnknownLastAttempt(t *testing.T) {
	t.Parallel()
	s := config.Server{URL: "https://r.example", Provenance: clierr.ProvenanceDerived,
		SupersededTokens: []config.SupersededToken{{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-old", UID: "uid-token-old"}, UserID: "user-a",
			SupersededAt: "2026-12-01T00:00:00Z", LastAttempt: &clierr.RevokeOutcome{Result: clierr.ResultUnknown, Error: "502 Bad Gateway"}}}}
	attempt, ok := recordReport("prod", s, s.SupersededTokens[0])["lastAttempt"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "unknown", attempt["result"])
	var lines []string
	for _, l := range recordLines("prod", s, "") {
		lines = append(lines, l.Marked())
	}
	assert.Contains(t, strings.Join(lines, "\n"), "last attempt: unknown (")
	var b clierr.Builder
	renderFields(entrySection("prod", s), "  ", &b)
	assert.Contains(t, b.Filtered().Marked(), "unknown (")
}
