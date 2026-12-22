package token

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// keptTokenFixture is a manual cached token on a server of a profile that is
// being removed, as the delete commands report it.
func keptTokenFixture(ref *TokenRef, server string) (*Deletion, *revocationItem) {
	cfg := &config.Config{Profiles: map[string]config.Server{"prod": {URL: server}}}
	d := &Deletion{cfg: cfg, view: cfg, removed: map[string]bool{"prod": true}, req: LocalDelete{Rerun: clierr.NewCommand("auth logout").Arg("prod")}}
	it := &revocationItem{source: sourceCache, ref: ref, server: config.CanonicalServerIdentity(server), owner: "u-abc12", entry: "prod", reason: reasonFailed}
	d.items = []*revocationItem{it}
	return d, it
}

// TestTheRemedyOfAKeptExtTokenReadsAndPreviewsAndHasNoGateFlag asserts, for the
// warning of a delete command and its report, that the remedy of a kept ext
// token is the login, the read and the preview of its delete, each run with the
// recovery profile, followed by one sentence: the condition on the read, the
// delete said in words, with the recovery profile and no gate flag, and the
// unconditional logout of that profile as the last command. A token with no
// recorded uid is told apart by its description and expiry, a v3 token keeps
// the administrator's delete and has no sentence, and a sequence that is left
// out gives the words to compare before a delete.
func TestTheRemedyOfAKeptExtTokenReadsAndPreviewsAndHasNoGateFlag(t *testing.T) {
	t.Parallel()
	const server, entry = "https://r.example.com", "recover-r.example.com"
	tail := "run the same delete without --dry-run, with the gate flags its preview lists and --profile '" + entry + "'; whether or not you run it, log out of that profile afterwards with: rancher auth logout '" + entry + "'"

	t.Run("a recorded uid", func(t *testing.T) {
		t.Parallel()
		d, it := keptTokenFixture(&TokenRef{Kind: TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}, server)
		warning := clierr.ExpandRemedies(d.manualWarning(it), "")
		sentence := "if the read's metadata.uid is 'uid-token-abc' and the preview's resourceVersion equals the read's metadata.resourceVersion, " + tail
		assert.Contains(t, warning, "rancher --profile '"+entry+"' get token 'token-abc' -o yaml; rancher --profile '"+entry+"' delete token 'token-abc' --dry-run; "+sentence)
		assert.NotContains(t, warning, "--apply")
		assert.NotContains(t, warning, "--yes")
		assert.Contains(t, warning, "whether or not you run it", "the logout does not depend on the read")

		rep := d.Report()
		require.Len(t, rep.NotRevoked, 1)
		n := rep.NotRevoked[0]
		require.Len(t, n.Recovery, 3)
		assert.Equal(t, "rancher --profile '"+entry+"' delete token 'token-abc' --dry-run", clierr.ExpandRemedies(n.Recovery[2], ""), "the sequence ends with the preview")
		assert.Equal(t, sentence, clierr.ExpandRemedies(n.AfterRecovery, ""))
		assert.NotContains(t, clierr.ExpandRemedies(n.AfterRecovery, ""), "--apply")
	})

	t.Run("no recorded uid", func(t *testing.T) {
		t.Parallel()
		d, it := keptTokenFixture(&TokenRef{Kind: TokenKindExt, Name: "token-abc"}, server)
		it.expiresAt = "2026-12-01T00:00:00Z"
		after := clierr.ExpandRemedies(d.Report().NotRevoked[0].AfterRecovery, "")
		assert.Contains(t, after, "if the read's spec.description is 'cli.rancher.io login @ ")
		assert.Contains(t, after, "and its status.expiresAt is '2026-12-01T00:00:00Z', "+tail)
	})

	t.Run("a v3 token", func(t *testing.T) {
		t.Parallel()
		d, _ := keptTokenFixture(&TokenRef{Kind: TokenKindV3, Name: "token-v3"}, server)
		d.items[0].reason = reasonV3
		n := d.Report().NotRevoked[0]
		assert.Empty(t, n.AfterRecovery)
		require.Len(t, n.Recovery, 1)
		assert.Contains(t, clierr.ExpandRemedies(n.Recovery[0], ""), "delete management-token 'token-v3' --apply --yes --allow-deprecated")
	})

	t.Run("a sequence that is left out", func(t *testing.T) {
		t.Parallel()
		const hostile = "https://o\xe2\x80\x8bb.example"
		d, it := keptTokenFixture(&TokenRef{Kind: TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}, hostile)
		it.recorded = hostile
		n := d.Report().NotRevoked[0]
		assert.Equal(t, "compare the token's metadata.uid with 'uid-token-abc' before you delete it", n.AfterRecovery)
		assert.Equal(t, "rancher get tokens", clierr.ExpandRemedies(n.Recovery[0], ""))
	})
}

// TestTheKeptWarningOfARetireReadsAndPreviews asserts the warning for a
// superseded ext record that could not be retired gives the same sequence and
// sentence, and no command with a gate flag.
func TestTheKeptWarningOfARetireReadsAndPreviews(t *testing.T) {
	t.Parallel()
	rec := config.SupersededToken{Ref: TokenRef{Kind: TokenKindExt, Name: "token-old", UID: "uid-token-old"}, UserID: "u-abc12", SupersededAt: "2026-09-01T00:00:00Z"}
	warning := clierr.ExpandRemedies(keptWarning(rec, "https://r.example.com", "the server refused"), "")
	assert.Contains(t, warning, "read it and preview its delete as user 'u-abc12' with: rancher auth login 'recover-r.example.com' --url 'https://r.example.com'; "+
		"rancher --profile 'recover-r.example.com' get token 'token-old' -o yaml; rancher --profile 'recover-r.example.com' delete token 'token-old' --dry-run; "+
		"if the read's metadata.uid is 'uid-token-old'")
	assert.NotContains(t, warning, "--apply")
	assert.Contains(t, warning, "whether or not you run it, log out of that profile afterwards with: rancher auth logout 'recover-r.example.com'")
}

// TestTheTextsWithNoLoginCommandHaveNoLogout asserts the texts for a
// token that stays on its server (no server recorded, a server that cannot be
// used) read and preview the token and say when to run the delete, with no
// logout, and that the same-run sites keep the profile placeholder on the read
// and the preview and name it in the delete step.
func TestTheTextsWithNoLoginCommandHaveNoLogout(t *testing.T) {
	t.Parallel()
	ref := TokenRef{Kind: TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}
	for name, text := range map[string]string{
		"a token that stays": config.TokenStaysText(ref, "u-abc12", ""),
		"no server":          config.AdviseRecord(config.RecordSite{}, "", "u-abc12", ref).Text,
	} {
		plain := clierr.ExpandRemedies(text, "")
		assert.Contains(t, plain, "rancher get token 'token-abc' -o yaml; then preview its delete with: rancher delete token 'token-abc' --dry-run; if the read's metadata.uid is 'uid-token-abc'", name)
		assert.Contains(t, plain, "run the same delete without --dry-run, with the gate flags its preview lists", name)
		assert.NotContains(t, plain, "auth logout", name)
		assert.NotContains(t, plain, "--apply", name)
	}
	refused := clierr.ExpandRemedies(refusedLoginRecovery(clierr.TokenFate{Ref: &ref}, "m"), "")
	assert.Contains(t, refused, "rancher --profile <new-name> get token 'token-abc' -o yaml; then preview its delete with: rancher --profile <new-name> delete token 'token-abc' --dry-run")
	assert.Contains(t, refused, "run the same delete without --dry-run, with the gate flags its preview lists and --profile <new-name>")
	assert.NotContains(t, refused, "--apply")
}
