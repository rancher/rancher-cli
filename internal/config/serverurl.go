package config

import (
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/rancher/rancher-cli/credhelper"
	"github.com/rancher/rancher-cli/internal/clierr"
)

// UnusableURLDisplay is what DisplayServerURL shows for a URL that has no
// scheme and host to show.
const UnusableURLDisplay = "<unusable URL>"

// unusableIdentityPrefix opens the identity of a URL that does not
// canonicalize, so it never equals the identity of a usable server.
const unusableIdentityPrefix = "unusable:"

var urlSchemePrefixRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+\-.]*://`)

// CheckServerURL is credhelper.CheckServerURL's verdict alone, for packages
// that have no other use for credhelper: nil for a URL that parses into a
// scheme and a host and holds no userinfo and no @ after the host, else an
// error whose text holds no part of the URL.
func CheckServerURL(raw string) error {
	_, err := credhelper.CheckServerURL(raw)
	return err
}

// ErrServerURLScheme is the reason for a URL that parses into a scheme and a
// host and whose scheme is not http or https.
var ErrServerURLScheme = errors.New("its scheme is not http or https")

// ServerURLOrigin says where a server URL that cannot be used came from, and
// so which repair its refusal names.
type ServerURLOrigin struct {
	// Source is the flag or variable the URL was typed or set in: "--server",
	// "--url" or RANCHER_CLI_URL. It is empty for the current URL of a stored
	// entry.
	Source string
	// Entry is the name of the stored entry whose current URL it is.
	Entry string
	// ExecEntryArgument is set for a typed --server of a command that
	// kubectl runs from a kubeconfig exec block: the refusal then says where
	// that value is kept.
	ExecEntryArgument bool
}

// EntryOrigin is the origin of the current URL of the stored entry name.
func EntryOrigin(name string) ServerURLOrigin { return ServerURLOrigin{Entry: name} }

// source is the place the refusal names.
func (o ServerURLOrigin) source() string {
	if o.Entry != "" {
		return EntryLabel(o.Entry)
	}
	return o.Source
}

// RefusalWithoutRepair is the refusal of a server URL from this origin for
// reason, the first clause of Text: where the URL came from and why it cannot
// be used. The text holds no part of the URL.
func (o ServerURLOrigin) RefusalWithoutRepair(reason error) string {
	return "the server URL in " + o.source() + " cannot be used: " + reason.Error()
}

// Text is the refusal of a server URL from this origin for reason, the error
// credhelper.CheckServerURL returned or ErrServerURLScheme. The caller
// already knows the URL cannot be used. The text holds no part of the URL. A
// command in it is left out, with a note, when the entry name cannot be
// printed.
func (o ServerURLOrigin) Text(reason error) string {
	head := o.RefusalWithoutRepair(reason) + "; "
	switch {
	case o.Entry == "":
		repair := "give a URL like https://host, without a user name or password"
		if errors.Is(reason, ErrServerURLScheme) {
			repair = "use http:// or https://"
		}
		if o.ExecEntryArgument {
			repair += "; when kubectl runs this command, the URL is the --server argument of the kubeconfig's exec block"
		}
		return head + repair
	case IsExecLoginEntryName(o.Entry):
		return clierr.Text(head, clierr.Lead("remove the kubectl login with: "), PluginLoginRemoval(o.Entry))
	}
	// No command changes a profile's URL: the profile is removed and logged
	// in again under its name.
	move := clierr.NewSequence().
		Then("", clierr.NewCommand(DeleteProfileWords).Arg(o.Entry)).
		Then("then ", clierr.NewCommand(LoginWords).Arg(o.Entry).FlagText(" --url <url>"))
	return clierr.Text(head, clierr.Lead("<url> is the server's address; move the profile to it with: "), move)
}

// RemovedText is the refusal text for the current URL of an entry that the
// running command removes: nothing is left to repair.
func (o ServerURLOrigin) RemovedText(reason error) string {
	return o.RefusalWithoutRepair(reason) + "; this command removes the " + EntryKind(o.Entry)
}

// Refusal is Text as a validation error.
func (o ServerURLOrigin) Refusal(reason error) *clierr.Error {
	return clierr.New(clierr.CodeValidation, o.Text(reason))
}

// recordServerText is the text for the server recorded for the token ref when
// that server cannot be used and is not an entry's current URL: the token
// stays on the server that issued it, and the delete runs there, as the
// token's owner (owner, when known) or an administrator.
func recordServerText(ref clierr.TokenRef, reason error, owner, expiresAt string) string {
	return clierr.NoteOnce("the server recorded for token " + clierr.ShellQuote(clierr.IDText(ref.Name)) + " cannot be used: " + reason.Error() + "; " + TokenStaysText(ref, owner, expiresAt))
}

// TokenStaysClause begins TokenStaysText.
const TokenStaysClause = "the token stays on the server that issued it"

// TokenStaysText says that a token stays on the server that issued it and how
// to read it there and preview its delete, as the token's owner (owner, when
// known) or an administrator: an ext token is read and its delete previewed,
// and the text says when to run the delete; a v3 token has the administrator's
// delete.
// expiresAt is the recorded expiry of the token, empty when none is recorded.
func TokenStaysText(ref clierr.TokenRef, owner, expiresAt string) string {
	if ref.Kind == clierr.TokenKindV3 {
		return clierr.Text(TokenStaysClause+"; delete it there as "+recordPerson(owner)+" while signed in to that server",
			clierr.Lead(": "), clierr.Revoke(ref))
	}
	return clierr.ReadAndPreviewText(TokenStaysClause+"; read it there as "+recordPerson(owner)+" while signed in to that server", clierr.ReadColon, ref, expiresAt, "")
}

// misreadIdentity is the identity stored for a server read from a URL that
// holds an @ after the host, and errMisread the reason of that URL.
const misreadIdentity = unusableIdentityPrefix + UnusableURLDisplay

var errMisread = CheckServerURL("https://h/x@y")

// identityProblem is why the identity of a server cannot go into a command:
// it holds userinfo, holds an @ after the host, or does not parse into a scheme
// and a host. The reason is the one of the URL the identity stands for, not of
// its prefix; the identity stored for a URL that holds an @ after the host
// gives that reason.
func identityProblem(identity string) error {
	if identity == misreadIdentity {
		return errMisread
	}
	err := CheckServerURL(identity)
	if err == nil {
		return nil
	}
	if derr := CheckServerURL(DisplayServerIdentity(identity)); derr != nil {
		return derr
	}
	return err
}

// RecordOwnerOrAdministrator names who can delete an ext token whose owner is
// not known: the token's owner and an administrator are the only users Rancher
// lets read or delete it. A text about a record with no known owner uses these
// words.
const RecordOwnerOrAdministrator = "its owner or an administrator"

// recordPerson is who runs the delete of a token owned by owner: the user, or
// RecordOwnerOrAdministrator when the owner is not known.
func recordPerson(owner string) string {
	if owner == "" {
		return RecordOwnerOrAdministrator
	}
	return "user " + clierr.ShellQuote(clierr.IDText(owner))
}

// RecordAdvice is what to say about the server a token record names: the
// recovery sequence that revokes the token, or, when no command can name the
// server, the text that says what to do instead. Exactly one is set. A
// sequence with a value that cannot be printed is left out whole: its text
// and json forms name the server and give the command that lists the tokens.
type RecordAdvice struct {
	Sequence clierr.Sequence
	// LoginAs is the user the sequence's first command logs in as: the
	// token's owner exactly as recorded, empty when the owner is unknown. A
	// text that names it passes it through clierr.IDText. Set only with
	// Sequence.
	LoginAs string
	Text    string

	// entry is the recovery profile of Sequence, and facts the recorded values
	// of its token; both are set with Sequence.
	entry string
	facts clierr.TokenFacts
}

// After is the sentence that follows the last command of Sequence for an ext
// token: when to run the delete the sequence only previews, and the logout of
// the recovery profile. A sequence left out has the words to compare before a
// delete instead. It is empty when the advice is a Text, for a v3 token, whose
// remedy is the administrator's delete, and when no sequence is set.
func (a RecordAdvice) After() string {
	switch {
	case a.Text != "" || a.entry == "" || a.facts.Ref.Kind == clierr.TokenKindV3:
		return ""
	case !a.Sequence.OK():
		return a.facts.Compare()
	}
	return a.facts.AfterRecovery(a.entry)
}

// noServerText is the text for a token record that names no server: no
// command can reach the server, and the token stays on it. The read and the
// preview run as the token's owner (owner, when known) or an administrator.
func noServerText(ref clierr.TokenRef, owner, expiresAt string) string {
	if ref.Kind == clierr.TokenKindV3 {
		return clierr.Text("no server is recorded for token "+clierr.ShellQuote(clierr.IDText(ref.Name))+
			"; delete it as "+recordPerson(owner)+", signed in to the server that issued it",
			clierr.Lead(": "), clierr.Revoke(ref))
	}
	return clierr.ReadAndPreviewText("no server is recorded for token "+clierr.ShellQuote(clierr.IDText(ref.Name))+
		"; read it as "+recordPerson(owner)+", signed in to the server that issued it", clierr.ReadColon, ref, expiresAt, "")
}

// RecordSite says where a token record is reported: on which entry, and
// whether that entry still exists.
type RecordSite struct {
	// ExpiresAt is the recorded expiry of the token the record is for, empty
	// when none is recorded; the text of a token with no recorded uid uses it.
	ExpiresAt string
	// Entry is the name of the stored entry the record is reported on; empty
	// when none is reported for it (the record was dropped, or has no entry).
	Entry string
	// EntryURL is the entry's current URL as stored; set for an entry that
	// was removed as well, so the reason stays the one of that URL.
	EntryURL string
	// PriorEntryURL is the URL the entry held when the command loaded it, for a
	// record of an entry the command targets; it is the same as EntryURL unless
	// the command changed the URL, and empty for any other record. The identity
	// of a record made on that URL names the server the URL was read as, which
	// AdviseRecord and the identity stored judge as they do EntryURL.
	PriorEntryURL string
	// MisreadURL is the URL of an entry that holds an @ after the host at the
	// server a cache record names, decided when the record was planned and
	// cleared when the record is recorded on a usable entry that names that
	// server. It changes what is shown and what AdviseRecord says. It is not
	// what a record's stored identity is judged by, unless no entry of the
	// site is usable at that server.
	MisreadURL string
	// Removed is set when the entry was removed: nothing is left to repair.
	Removed bool
}

// holdsUserinfo reports whether raw parses with a user name or password.
func holdsUserinfo(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.User != nil
}

// misreadURLProblem is why raw, a URL an entry holds or held or a record
// stores, cannot stand for the server identity names, though identity is a
// usable URL: raw holds an @ after the host, so the host url.Parse read is the
// start of a user name and password and not the server the URL was typed for.
// It is nil for any other URL, userinfo included: the host of a URL with
// userinfo is its server.
func misreadURLProblem(identity, raw string) error {
	if raw == "" || holdsUserinfo(raw) || identity != CanonicalServerIdentity(raw) || identityProblem(identity) != nil {
		return nil
	}
	return CheckServerURL(raw)
}

// misreadRecordServer is why the identity of a token's server cannot be used
// as it is: it is the identity of a URL that holds an @ after the host, the
// server as the record stored it, EntryURL, PriorEntryURL or MisreadURL of
// site, and so the start of a user name and password. It is nil when no such
// URL gives the identity. Every decision about the server of a token record
// that depends on this (the advice, the form shown, the identity stored) asks
// it. MisreadURL counts for the form shown and the advice; with forStore, for
// the identity stored, it counts only when no entry of the site is usable at
// that server.
func misreadRecordServer(site RecordSite, recorded, identity string, forStore bool) error {
	for _, raw := range []string{recorded, site.EntryURL, site.PriorEntryURL} {
		if err := misreadURLProblem(identity, raw); err != nil {
			return err
		}
	}
	if site.MisreadURL != "" && (!forStore || !site.vouchesFor(identity)) {
		return misreadURLProblem(identity, site.MisreadURL)
	}
	return nil
}

// vouchesFor reports whether an entry of the site is usable at the server
// identity names: its URL passes the check and has that identity. A record the
// entry owns is then stored with that server whatever other entry holds an @
// after the host at it.
func (s RecordSite) vouchesFor(identity string) bool {
	for _, raw := range []string{s.EntryURL, s.PriorEntryURL} {
		if raw != "" && CanonicalServerIdentity(raw) == identity && CheckServerURL(raw) == nil {
			return true
		}
	}
	return false
}

// DisplayRecordServer is the form of the identity of a token's server that
// output may show on the site the token is reported on: DisplayServerIdentity,
// except that an identity read from a URL that holds an @ after the host shows
// as unusable (see misreadRecordServer).
func DisplayRecordServer(site RecordSite, recorded, identity string) string {
	if misreadRecordServer(site, recorded, identity, false) != nil {
		return UnusableURLDisplay
	}
	return DisplayServerIdentity(identity)
}

// DisplayStoredRecordServer is the form of the server a stored token record
// names that output may show: DisplayServerURL, except that a server that is
// the identity of the entry's URL (entryURL) when that URL holds an @ after the
// host shows as unusable, because it is the start of a user name and password.
func DisplayStoredRecordServer(entryURL, recorded string) string {
	if misreadRecordServer(RecordSite{EntryURL: entryURL}, recorded, CanonicalServerIdentity(recorded), false) != nil {
		return UnusableURLDisplay
	}
	return DisplayServerURL(recorded)
}

// RecordServerIdentity is the identity to store as the server of a token
// record: identity, except that one read from a URL that holds an @ after the
// host is the unusable identity, which holds no part of that URL and names no
// server a later command could log in to. A reader judges it with
// identityProblem and shows it as DisplayServerIdentity does.
func RecordServerIdentity(site RecordSite, recorded, identity string) string {
	if misreadRecordServer(site, recorded, identity, true) != nil {
		return misreadIdentity
	}
	return identity
}

// AdviseRecord is the one place that decides what to say about a token record
// whose server is recordServer (the entry's own URL stands for the entry's own
// token, and a record may name no server). It decides in this order:
//   - no server: the token stays, and the text says no server is recorded;
//   - the record has the identity of the entry's URL, that URL fails the check
//     and the entry exists (not site.Removed): the entry's repair, or with no
//     entry reported the text for the record, with the reason of the entry's
//     own URL;
//   - the identity does not canonicalize: the token stays, with the reason of
//     the entry's own URL when the record is at it, else of the identity;
//   - the identity is a usable URL that the record's stored server, the
//     entry's URL or its URL before the command (site.PriorEntryURL) was read
//     as, and that URL holds an @ after the host: the token stays, with the
//     reason of that URL, because no login can name the server it was meant
//     for;
//   - the identity is a usable URL, the stored text held a user name or
//     password and the scheme is not http or https: the token stays (no login
//     takes such a URL), with the reason of the entry's own URL when that URL
//     fails, so one value gets one reason. A plain non-http(s) server is not
//     judged by its scheme;
//   - otherwise the recovery sequence, built from the identity and never from
//     the text as stored.
func AdviseRecord(site RecordSite, recordServer, userID string, ref clierr.TokenRef) RecordAdvice {
	owner := userID
	if recordServer == "" {
		return RecordAdvice{Text: noServerText(ref, owner, site.ExpiresAt)}
	}
	id := CanonicalServerIdentity(recordServer)
	atEntry := site.EntryURL != "" && id == CanonicalServerIdentity(site.EntryURL)
	var entryProblem error
	if atEntry {
		entryProblem = CheckServerURL(site.EntryURL)
	}
	if entryProblem != nil && !site.Removed {
		if site.Entry != "" {
			return RecordAdvice{Text: EntryOrigin(site.Entry).Text(entryProblem)}
		}
		return RecordAdvice{Text: recordServerText(ref, entryProblem, owner, site.ExpiresAt)}
	}
	if err := identityProblem(id); err != nil {
		if entryProblem != nil {
			err = entryProblem
		}
		return RecordAdvice{Text: recordServerText(ref, err, owner, site.ExpiresAt)}
	}
	if err := misreadRecordServer(site, recordServer, id, false); err != nil {
		return RecordAdvice{Text: recordServerText(ref, err, owner, site.ExpiresAt)}
	}
	if (holdsUserinfo(recordServer) || (atEntry && holdsUserinfo(site.EntryURL))) && !IsSupportedScheme(id) {
		reason := ErrServerURLScheme
		if entryProblem != nil {
			reason = entryProblem
		}
		return RecordAdvice{Text: recordServerText(ref, reason, owner, site.ExpiresAt)}
	}
	return RecordAdvice{Sequence: clierr.RecoverySequence(id, ref).On(DisplayServerURL(id)), LoginAs: owner,
		entry: clierr.RecoveryEntryName(id), facts: clierr.TokenFacts{Ref: ref, ExpiresAt: site.ExpiresAt}}
}

// stripURLUserinfo is steps 1 to 3 of the identity of a URL that does not
// canonicalize: it keeps a leading scheme and "://", removes everything up
// to the last "@" of the rest, and cuts the rest at its first "/", "?" or
// "#". The result holds no "@" and no text a user information part could
// hold.
func stripURLUserinfo(raw string) string {
	scheme := urlSchemePrefixRE.FindString(raw)
	rest := raw[len(scheme):]
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	return scheme + rest
}

// DisplayServerURL is the form of a stored, effective or prior server URL
// that output may show: scheme://host[:port] when the URL parses into a
// scheme and a host (userinfo, path, query and fragment dropped), the same
// form of the text left after the userinfo is removed when it does not parse
// and that text parses, else "<unusable URL>". A URL that holds an @ after the
// host also shows as unusable: its host is the start of a user name and
// password. An empty URL shows as empty.
// For a URL that does not parse, the userinfo is looked for only before the
// first "/", "?" or "#": an "@" in a path or query is not the end of a
// userinfo, and what follows it is no host.
func DisplayServerURL(raw string) string {
	if raw == "" {
		return ""
	}
	if shown, ok := schemeAndHost(raw); ok {
		if !holdsUserinfo(raw) && strings.Contains(raw, "@") {
			return UnusableURLDisplay
		}
		return shown
	}
	scheme := urlSchemePrefixRE.FindString(raw)
	rest := raw[len(scheme):]
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if shown, ok := schemeAndHost(stripURLUserinfo(scheme + rest)); ok {
		return shown
	}
	return UnusableURLDisplay
}

func schemeAndHost(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// unusableIdentity is the identity of a URL that does not canonicalize. An
// empty input stays empty (callers use "" for "no server recorded"); an input
// that already starts with the prefix and holds no "@" is returned as it is,
// which makes a second pass return the first pass's result.
func unusableIdentity(raw string) string {
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, unusableIdentityPrefix) && !strings.Contains(raw, "@") {
		return raw
	}
	return unusableIdentityPrefix + strings.ToLower(stripURLUserinfo(raw))
}

// DisplayServerIdentity is the form of a server identity
// (CanonicalServerIdentity) that output may show: the identity of a URL that
// does not canonicalize loses its prefix, so a legacy record that names a
// bare host shows that host. An identity holds no user information.
func DisplayServerIdentity(identity string) string {
	return strings.TrimPrefix(identity, unusableIdentityPrefix)
}
