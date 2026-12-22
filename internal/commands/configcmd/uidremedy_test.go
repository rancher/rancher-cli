package configcmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestConfigStatusRemedyOfAnExtTokenReadsAndPreviewsAndHasNoGateFlag asserts
// config status gives the current token and each superseded record of an ext
// token the login, the read and the preview of its delete in recovery, and
// the sentence after them in afterRecovery (json and yaml) and as the line
// after the commands (text): the delete, said in words, with the recovery
// profile and no gate flag, the logout of that profile as the last command.
// afterRecovery is omitted for a v3 token and for a server that cannot be used.
func TestConfigStatusRemedyOfAnExtTokenReadsAndPreviewsAndHasNoGateFlag(t *testing.T) {
	t.Parallel()
	const server, entry = "https://r.example.com", "recover-r.example.com"
	ext := clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}
	sentence := "if the read's metadata.uid is 'uid-token-abc' and the preview's resourceVersion equals the read's metadata.resourceVersion, " +
		"run the same delete without --dry-run, with the gate flags its preview lists and --profile '" + entry + "'; whether or not you run it, log out of that profile afterwards with: rancher auth logout '" + entry + "'"

	current := tokenReport("prod", server, server, ext, "u-abc12", "")
	recovery, ok := current["recovery"].([]string)
	require.True(t, ok)
	require.Len(t, recovery, 3)
	assert.Equal(t, "rancher --profile '"+entry+"' delete token 'token-abc' --dry-run", clierr.ExpandRemedies(recovery[2], ""), "the recovery ends with the preview")
	after, ok := current["afterRecovery"].(string)
	require.True(t, ok, "currentToken carries afterRecovery")
	assert.Equal(t, sentence, clierr.ExpandRemedies(after, ""))
	assert.NotContains(t, clierr.ExpandRemedies(after, ""), "--apply")

	s := config.Server{URL: server, SupersededTokens: []config.SupersededToken{{Ref: ext, UserID: "u-abc12", SupersededAt: "2026-09-03T00:00:00Z"}}}
	record := recordReport("prod", s, s.SupersededTokens[0])
	assert.Equal(t, after, record["afterRecovery"], "a record carries the same sentence")

	text := clierr.ExpandRemedies(strings.Join(markedLines(recordLines("prod", s, "")), "\n"), "")
	assert.Contains(t, text, "then read it and preview its delete with:")
	assert.Contains(t, text, "\n    rancher --profile '"+entry+"' delete token 'token-abc' --dry-run\n    "+sentence+"\n")
	assert.NotContains(t, text, "--apply")

	field, ok := recoveryField("prod", server, server, "u-abc12", ext, "").val.([]string)
	require.True(t, ok)
	assert.Contains(t, clierr.ExpandRemedies(strings.Join(field, "\n"), ""), "\n"+sentence+"\n(assumes ")

	v3 := tokenReport("prod", server, server, clierr.TokenRef{Kind: clierr.TokenKindV3, Name: "token-v3"}, "u-abc12", "")
	assert.NotContains(t, v3, "afterRecovery", "a v3 token has the administrator's delete and no sentence")
	unusable := tokenReport("prod", server, "", ext, "u-abc12", "")
	assert.NotContains(t, unusable, "afterRecovery", "no command can reach a server that is not recorded")

	noUID := tokenReport("prod", server, server, clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-abc"}, "u-abc12", "2026-12-01T00:00:00Z")
	noUIDAfter, ok := noUID["afterRecovery"].(string)
	require.True(t, ok)
	assert.Contains(t, clierr.ExpandRemedies(noUIDAfter, ""), "if the read's spec.description is 'cli.rancher.io login @ ")
	assert.Contains(t, clierr.ExpandRemedies(noUIDAfter, ""), "and its status.expiresAt is '2026-12-01T00:00:00Z', run the same delete without --dry-run")
}
