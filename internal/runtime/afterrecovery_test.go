package runtime_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/token"
)

// TestAfterRecoveryOfAFailedRevokeHasTheDirectoryOrIsEmpty asserts, for the
// details of a failed logout and of a failed delete-token, that the sentence
// after the recovery commands of a kept ext token has the invocation's
// config directory in its logout command, and is empty, with the recovery
// commands, when the directory cannot be printed: the words before the logout
// are never left without it.
func TestAfterRecoveryOfAFailedRevokeHasTheDirectoryOrIsEmpty(t *testing.T) {
	t.Parallel()
	ref := clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}
	const server = "https://r.example.com"
	live := func() token.NotRevokedToken {
		n := token.NotRevokedToken{Ref: &ref, Source: "cache", Server: server, Reason: "failed", Retry: "manual", LoginAs: "u-abc12"}
		n.Recovery = clierr.RecoverySequence(server, ref).Field()
		n.AfterRecovery = clierr.TokenFacts{Ref: ref}.AfterRecovery(clierr.RecoveryEntryName(server))
		return n
	}
	cases := map[string]func(token.NotRevokedToken) clierr.TextDetails{
		"a failed logout": func(n token.NotRevokedToken) clierr.TextDetails {
			return token.RevocationReport{NotRevoked: []token.NotRevokedToken{n}}
		},
		"a failed delete-token": func(n token.NotRevokedToken) clierr.TextDetails {
			return token.DeleteTokenFailure{NotRevoked: []token.NotRevokedToken{n}}
		},
	}
	notRevoked := func(d any) token.NotRevokedToken {
		switch v := d.(type) {
		case token.RevocationReport:
			return v.NotRevoked[0]
		case token.DeleteTokenFailure:
			return v.NotRevoked[0]
		}
		require.Fail(t, "unexpected details")
		return token.NotRevokedToken{}
	}
	for name, details := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ce := clierr.New(clierr.CodeGeneric, "failed").WithDetails(details(live()))

			shown := notRevoked(runtime.IO{RemedyDir: "/d"}.ExpandError(ce).Details)
			assert.Contains(t, shown.AfterRecovery, "rancher --config '/d' auth logout 'recover-r.example.com'", "the logout has the directory")
			assert.Contains(t, shown.AfterRecovery, "whether or not you run it, log out of that profile afterwards")
			assert.NotContains(t, shown.AfterRecovery, "--apply")
			require.Len(t, shown.Recovery, 3)
			assert.Contains(t, shown.Recovery[2], "delete token 'token-abc' --dry-run", "the recovery ends with the preview")

			cut := notRevoked(runtime.IO{RemedyDir: "/d\x01"}.ExpandError(ce).Details)
			assert.Empty(t, cut.AfterRecovery, "no words are left without the command they point at")
			for _, c := range cut.Recovery {
				assert.NotContains(t, c, "rancher ")
			}
		})
	}
}
