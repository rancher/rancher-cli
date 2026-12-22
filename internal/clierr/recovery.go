package clierr

import (
	"net/url"
	"os"
	"strings"
)

// RecoverySequenceAssumption is the sentence every rendering of the
// recovery sequence carries: the sequence binds the delete to the recorded
// server through the --profile it names for the run, and a run with
// --profile is refused while RANCHER_CLI_TOKEN is set or RANCHER_CLI_URL
// names another server.
const RecoverySequenceAssumption = "assumes RANCHER_CLI_URL and RANCHER_CLI_TOKEN are unset; with RANCHER_CLI_TOKEN set, or RANCHER_CLI_URL set to another server, its --profile steps are refused"

// RecoveryEntryName is the profile the recovery sequence logs in
// under: recover-<host>, with -<port> appended when the URL names one, and
// every colon replaced by a dash so the name never reads as a URL
// fragment. It is a convention in the rendered text, not a reserved
// prefix; a later recovery for the same host reuses the entry, and a
// recover-<host> that already names a different URL is refused by auth
// login, which names the profile's removal and a login under that name.
func RecoveryEntryName(serverURL string) string { return HostEntryName("recover-", serverURL) }

// HostEntryName derives an entry name from a server URL: the prefix, the
// host, and -<port> when the URL names one, with every colon replaced by a
// dash so an IPv6 literal yields a plain label. A URL that does not parse
// or names no host yields <prefix>unknown.
func HostEntryName(prefix, serverURL string) string {
	u, err := url.Parse(serverURL)
	if err != nil || u.Hostname() == "" {
		return prefix + "unknown"
	}
	name := prefix + u.Hostname()
	if p := u.Port(); p != "" {
		name += "-" + p
	}
	return strings.ReplaceAll(name, ":", "-")
}

// RecoverySequence is the commands for one token whose entry is not the
// current server: log in to the recorded URL under the recovery profile, then,
// with --profile set to that profile for each run, for an ext token read the
// token and preview its delete; for a v3 token run the administrator's delete
// and log the recovery profile out again, since its login created a CLI-owned
// token of its own. An ext token's sequence ends with the preview. What follows
// it, the delete and the logout, is the sentence of TokenFacts.AfterRecovery,
// because the delete depends on what the read shows.
// Rendered as text, in warnings, and in result data; never as a hint, which
// holds one command. A value that cannot be printed leaves the whole sequence
// out; its text then gives the list command of the token. The caller names
// the server with On.
func RecoverySequence(serverURL string, ref TokenRef) Sequence {
	entry := RecoveryEntryName(serverURL)
	login := NewCommand("auth login").Arg(entry).FlagValue("--url", serverURL)
	if ref.Kind == TokenKindV3 {
		return NewSequence().
			Then("", login).
			Then("", Revoke(ref).Profile(entry)).
			Then("", NewCommand("auth logout").Arg(entry))
	}
	return NewSequence().
		Then("", login).
		Then("", CheckToken(ref).Profile(entry)).
		Then("", PreviewRevoke(ref).Profile(entry))
}

// LoginHost is this machine's name, as a login writes it into the
// description of the token it creates; a machine that cannot name itself is
// "unknown".
func LoginHost() string {
	host, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return host
}

// LoginDescription is the description of a token that a login of this CLI
// creates on host. A token of a login operation continues it with a space and
// the operation marker in brackets.
func LoginDescription(host string) string {
	return "cli.rancher.io login @ " + host
}

// ReadLead is the words that introduce the read in ReadAndPreviewText.
type ReadLead int

const (
	// ReadWith introduces the read with " with: ".
	ReadWith ReadLead = iota
	// ReadRun introduces the read with "; run: ".
	ReadRun
	// ReadColon introduces the read with ": ".
	ReadColon
)

// ReadAndPreviewText is head, the read of an ext token by name, the preview
// of its delete and the sentence that says when to run the delete, for a text
// that has no recovery profile. lead says how the read is introduced. A
// profile placeholder, when given, is the profile both commands run with and
// the delete step uses. When the read is left out the sentence says what to
// compare before a delete.
func ReadAndPreviewText(head string, lead ReadLead, ref TokenRef, expiresAt string, profile CommandWord) string {
	check, preview := CheckToken(ref), PreviewRevoke(ref)
	if profile != "" {
		check, preview = check.ProfilePlaceholder(profile), preview.ProfilePlaceholder(profile)
	}
	facts := TokenFacts{Ref: ref, ExpiresAt: expiresAt}
	if !check.OK() {
		switch lead {
		case ReadRun:
			return Text(head, Lead("; run: "), check, "; "+facts.Compare())
		case ReadColon:
			return Text(head, Lead(": "), check, "; "+facts.Compare())
		}
		return Text(head, Lead(" with: "), check, "; "+facts.Compare())
	}
	after := "; " + facts.AfterRead(profile)
	switch lead {
	case ReadRun:
		return Text(head, Lead("; run: "), check, Lead("; then preview its delete with: "), preview, after)
	case ReadColon:
		return Text(head, Lead(": "), check, Lead("; then preview its delete with: "), preview, after)
	}
	return Text(head, Lead(" with: "), check, Lead("; then preview its delete with: "), preview, after)
}

// TokenFacts are the recorded values of an ext token that the sentence after
// a read and a preview uses to tell the token from another one of the same
// name.
type TokenFacts struct {
	Ref TokenRef
	// ExpiresAt is the recorded status.expiresAt, empty when none is recorded.
	ExpiresAt string
	// Host is the machine name a login writes into the description; empty
	// stands for the name of this machine.
	Host string
}

// condition is what the read must show before the token is deleted: its
// metadata.uid and the resourceVersion of the preview when the uid is
// recorded and can be printed, else its description and expiry.
func (f TokenFacts) condition() string {
	if uid, ok := quotedValue(f.Ref.UID); ok {
		return "the read's metadata.uid is " + uid + " and the preview's resourceVersion equals the read's metadata.resourceVersion"
	}
	return f.sameTokenWords("the read's")
}

// quotedValue is v as one single-quoted word of a sentence, and false for an
// empty value or one that cannot be printed so that every supported shell
// reads it as written.
func quotedValue(v string) (string, bool) {
	if v == "" {
		return "", false
	}
	return FlagFragment("", v)
}

// sameTokenWords says which description and expiry the token shown by
// subject has when it has no printable uid. subject is "the read's" for a
// sentence that follows the read and "its" for a sentence with no read.
func (f TokenFacts) sameTokenWords(subject string) string {
	host := f.Host
	if host == "" {
		host = LoginHost()
	}
	var words string
	expiry, hasExpiry := quotedValue(f.ExpiresAt)
	if NotQuotable(host) {
		words = subject + " spec.description starts with " + quoteExact(LoginDescription(""))
		if hasExpiry {
			words += " and its status.expiresAt is " + expiry
		}
		return words
	}
	words = subject + " spec.description is " + quoteExact(LoginDescription(host)) + " or starts with " + quoteExact(LoginDescription(host)+" [")
	if hasExpiry {
		words += ", and its status.expiresAt is " + expiry
	}
	return words
}

// AfterRecovery is the sentence after the last command of an ext token's
// recovery sequence: the delete, when the read shows the recorded token, with
// the gate flags the preview lists and --profile set to the recovery profile,
// and the logout of that profile whether or not the delete runs, since the
// recovery login created a token of its own. The last command is the logout.
func (f TokenFacts) AfterRecovery(entry string) string {
	return Text("if "+f.condition()+", run the same delete without --dry-run, with the gate flags its preview lists and --profile "+ShellQuote(entry)+
		"; whether or not you run it, log out of that profile afterwards", Lead(" with: "), NewCommand("auth logout").Arg(entry))
}

// AfterRead is the sentence after the read and the preview of an ext token
// when no recovery profile is involved: the delete, when the read shows the
// recorded token, with the gate flags the preview lists, and --profile
// <profile> when the commands use a profile placeholder.
func (f TokenFacts) AfterRead(profile CommandWord) string {
	text := "if " + f.condition() + ", run the same delete without --dry-run, with the gate flags its preview lists"
	if profile != "" {
		text += " and --profile " + string(profile)
	}
	return text
}

// Compare is the sentence for a token whose read and preview commands are
// left out: what to compare before any delete.
func (f TokenFacts) Compare() string {
	if uid, ok := quotedValue(f.Ref.UID); ok {
		return "compare the token's metadata.uid with " + uid + " before you delete it"
	}
	return "before you delete it, check that " + f.sameTokenWords("its")
}
