package clierr

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shellFields runs `printf '%s\n' <line>` through /bin/sh and returns the
// words the shell produced, proving the quoting round-trips; skipped where
// there is no POSIX shell.
func shellFields(t *testing.T, line string) []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no POSIX shell")
	}
	cmd := exec.Command("/bin/sh", "-c", "printf '%s\\n' "+strings.TrimPrefix(line, "rancher "))
	cmd.Env = testfs.EnvWithoutGit()
	out, err := cmd.Output()
	require.NoError(t, err)
	return append([]string{"rancher"}, strings.Split(strings.TrimRight(string(out), "\n"), "\n")...)
}

// TestHostEntryName asserts the shared derivation: the host after the
// prefix, the port appended with a dash when the URL names one, and never
// a colon (an IPv6 literal's colons become dashes).
func TestHostEntryName(t *testing.T) {
	t.Parallel()
	cases := []struct{ url, want string }{
		{"https://rancher.example.com", "p-rancher.example.com"},
		{"https://rancher.example.com:8443/", "p-rancher.example.com-8443"},
		{"https://RANCHER.example.com", "p-RANCHER.example.com"},
		{"https://[2001:db8::1]:8443", "p-2001-db8--1-8443"},
		{"https://[fe80::1%25eth0]:8443", "p-fe80--1%eth0-8443"},
		{"::not a url", "p-unknown"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, HostEntryName("p-", c.url), c.url)
	}
}

// TestRecoveryEntryName asserts the recovery entry carries the recover-
// prefix over the shared derivation. Host case is preserved: the entry
// name is a label, and the URL it binds to is canonical.
func TestRecoveryEntryName(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "recover-rancher.example.com-8443", RecoveryEntryName("https://rancher.example.com:8443/"))
	assert.Equal(t, "recover-unknown", RecoveryEntryName("::not a url"))
}

// expandedSequence is the recovery sequence as an invocation with the
// default directory prints it.
func expandedSequence(serverURL string, ref TokenRef) []string {
	seq := RecoverySequence(serverURL, ref).Lines()
	out := make([]string, len(seq))
	for i, c := range seq {
		out[i] = ExpandRemedies(c, "")
	}
	return out
}

// TestRecoverySequenceBindsLoginAndDeleteToTheRecordedURL asserts the
// commands, in order, every dynamic value shell-quoted, each opens with a
// marker, and no command has a comment. A v3 token has the login, the
// administrator's delete run with --profile set to the recovery profile, and
// the closing logout. An ext token has the login, the read and the preview of
// its delete, both run with --profile set to the recovery profile; the sequence
// ends with the preview and has no command with --apply.
func TestRecoverySequenceBindsLoginAndDeleteToTheRecordedURL(t *testing.T) {
	t.Parallel()
	got := RecoverySequence("https://r.ex:8443", TokenRef{Kind: TokenKindV3, Name: "kubeconfig-u-x"}).Lines()
	require.Len(t, got, 3)
	for _, c := range got {
		assert.True(t, strings.HasPrefix(c, Rancher+" ") || strings.HasPrefix(c, RancherOwnProfile+" "), "%q opens with a marker", c)
		assert.NotContains(t, c, "#")
	}
	assert.Equal(t, []string{
		"rancher auth login 'recover-r.ex-8443' --url 'https://r.ex:8443'",
		"rancher --profile 'recover-r.ex-8443' delete management-token 'kubeconfig-u-x' --apply --yes --allow-deprecated",
		"rancher auth logout 'recover-r.ex-8443'",
	}, expandedSequence("https://r.ex:8443", TokenRef{Kind: TokenKindV3, Name: "kubeconfig-u-x"}))

	ext := expandedSequence("https://r.ex", TokenRef{Kind: TokenKindExt, Name: "token-1"})
	assert.Equal(t, "rancher auth login 'recover-r.ex' --url 'https://r.ex'", ext[0])
	assert.Equal(t, "rancher --profile 'recover-r.ex' get token 'token-1' -o yaml", ext[1])
	assert.Equal(t, "rancher --profile 'recover-r.ex' delete token 'token-1' --dry-run", ext[2], "the last command previews the delete")
	for _, c := range ext {
		assert.NotContains(t, c, "--apply")
	}
	assert.Contains(t, RecoverySequenceAssumption, "RANCHER_CLI_URL")
	assert.Contains(t, RecoverySequenceAssumption, "RANCHER_CLI_TOKEN")
	assert.Equal(t, 3, len(ext), "the login, the read and the preview, as the docs say")
	assert.Contains(t, RecoverySequenceAssumption, "with RANCHER_CLI_TOKEN set, or RANCHER_CLI_URL set to another server, its --profile steps are refused")
	assert.NotContains(t, RecoverySequenceAssumption, "override", "a run with --profile is refused, never sent to another server")
	reference, err := os.ReadFile(filepath.Join("..", "..", "REFERENCE.md"))
	require.NoError(t, err)
	assert.Contains(t, strings.Join(strings.Fields(string(reference)), " "),
		"`RANCHER_CLI_URL` and `RANCHER_CLI_TOKEN` are unset; with `RANCHER_CLI_TOKEN` set, or `RANCHER_CLI_URL` set to another server, the steps with `--profile` are refused.",
		"REFERENCE.md states the assumption as the text does")
	assert.NotContains(t, RecoverySequenceAssumption, "current server", "the sequence selects a profile with --profile")
}

// TestRecoverySequenceQuotesHostileValues asserts values from persisted or
// server data cannot break out of their argument: whitespace, quotes, shell
// metacharacters and an IPv6 zone in the URL all round-trip as one argument
// each.
func TestRecoverySequenceQuotesHostileValues(t *testing.T) {
	t.Parallel()
	// net/url decodes the RFC 6874 zone: Hostname() of [fe80::1%25eth0] is
	// fe80::1%eth0, so the derived entry carries %eth0 while the --url value
	// is the input string unchanged.
	got := expandedSequence("https://[fe80::1%25eth0]:8443/;rm", TokenRef{Kind: TokenKindExt, Name: "token-1"})
	assert.Equal(t, "rancher auth login 'recover-fe80--1%eth0-8443' --url 'https://[fe80::1%25eth0]:8443/;rm'", got[0])
	assert.Equal(t, "rancher --profile 'recover-fe80--1%eth0-8443' get token 'token-1' -o yaml", got[1])
	assert.Equal(t, "rancher --profile 'recover-fe80--1%eth0-8443' delete token 'token-1' --dry-run", got[2])
	for _, line := range got {
		assert.Equal(t, 1, strings.Count(line, "rancher "), "one rancher invocation per line: %s", line)
	}
	// Round trip: a POSIX shell splits each quoted value back to itself.
	assert.Equal(t, []string{"rancher", "auth", "login", "recover-fe80--1%eth0-8443", "--url", "https://[fe80::1%25eth0]:8443/;rm"}, shellFields(t, got[0]))
	assert.Equal(t, []string{"rancher", "--profile", "recover-fe80--1%eth0-8443", "get", "token", "token-1", "-o", "yaml"}, shellFields(t, got[1]))
	assert.Equal(t, []string{"rancher", "--profile", "recover-fe80--1%eth0-8443", "delete", "token", "token-1", "--dry-run"}, shellFields(t, got[2]))
}

// TestRecoverySequenceQuotesADashedName asserts a token name that starts
// with a dash is written after "--" so the delete reads it as a name, and the
// recovery entry, which always opens with "recover-", needs no such form.
func TestRecoverySequenceQuotesADashedName(t *testing.T) {
	t.Parallel()
	got := expandedSequence("https://-x.example.com", TokenRef{Kind: TokenKindExt, Name: "-t"})
	assert.Equal(t, "rancher auth login 'recover--x.example.com' --url 'https://-x.example.com'", got[0])
	assert.Equal(t, "rancher --profile 'recover--x.example.com' get token -o yaml -- '-t'", got[1])
	assert.Equal(t, "rancher --profile 'recover--x.example.com' delete token --dry-run -- '-t'", got[2])
}

// TestRecoverySequenceIsLeftOutForAValueThatCannotBePrinted asserts a server
// URL or token name that holds a quote, a right single quotation mark, a zero
// width space or two backslashes leaves the whole sequence out: no command
// lines, the list command in the json form, and a text that names the server,
// gives the list command and the note.
func TestRecoverySequenceIsLeftOutForAValueThatCannotBePrinted(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		server string
		ref    TokenRef
	}{
		{"quote in the server", "https://o'b.example", TokenRef{Kind: TokenKindExt, Name: "token-1"}},
		{"curly quote in the server", "https://o\u2019b.example", TokenRef{Kind: TokenKindExt, Name: "token-1"}},
		{"zero width space in the server", "https://o\u200bb.example", TokenRef{Kind: TokenKindExt, Name: "token-1"}},
		{"quote in the name", "https://r.example", TokenRef{Kind: TokenKindExt, Name: "a'b"}},
		{"zero width space in the name", "https://r.example", TokenRef{Kind: TokenKindExt, Name: "abc\u200b"}},
		{"two backslashes in the name", "https://r.example", TokenRef{Kind: TokenKindV3, Name: `a\\b`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			seq := RecoverySequence(c.server, c.ref).On("https://shown.example")
			assert.False(t, seq.OK())
			assert.Nil(t, seq.Lines())
			list := "rancher get tokens"
			if c.ref.Kind == TokenKindV3 {
				list = "rancher get management-tokens"
			}
			require.Len(t, seq.Field(), 1)
			assert.Equal(t, list, ExpandRemedies(seq.Field()[0], ""))
			text := ExpandRemedies(seq.String(), "")
			assert.Contains(t, text, "the token stays on https://shown.example; log in there and run: "+list)
			assert.Contains(t, text, LeftOutNote)
			assert.NotContains(t, text, "delete token")
			assert.NotContains(t, text, "delete management-token")
		})
	}
}

// TestTheSentenceForATokenWithNoUIDHasTheWholeDescription asserts the words
// that tell a token of this CLI from another one of the same name: the
// description is the login text of the machine, alone or followed by the
// operation marker. A machine whose name starts with another's does not
// match.
func TestTheSentenceForATokenWithNoUIDHasTheWholeDescription(t *testing.T) {
	t.Parallel()
	facts := TokenFacts{Ref: TokenRef{Kind: TokenKindExt, Name: "token-a"}, Host: "foo", ExpiresAt: "2027-01-01T00:00:00Z"}
	got := facts.AfterRead("")
	assert.Contains(t, got, "the read's spec.description is 'cli.rancher.io login @ foo' or starts with 'cli.rancher.io login @ foo [', and its status.expiresAt is '2027-01-01T00:00:00Z'")
	assert.NotContains(t, got, "starts with 'cli.rancher.io login @ foo'", "a bare prefix also matches the machine foobar")

	facts.Host = "foo\nbar"
	assert.Contains(t, facts.AfterRead(""), "the read's spec.description starts with 'cli.rancher.io login @ '", "a machine name that cannot be printed leaves only the product text")
}
