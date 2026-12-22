package configcmd

import (
	"cmp"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
)

// tokenRecovery is what to do about a token: the administrator's delete for a
// v3 token, which no login of the entry's user can delete, else the sequence
// that logs in as the token's owner, reads the token and previews its delete,
// and the sentence after it (after) that says when to run the delete and ends
// with the logout of the recovery profile. A value that cannot go into a
// command gives the list command of the token instead, with the words to
// compare before a delete. Each command is a remedy command: the json and yaml
// output have the invocation's config directory in it. after is empty for a v3
// token and when no sequence is given. entry is the stored entry the token
// belongs to and entryURL its current URL; serverURL is the server the token
// is recorded on.
func tokenRecovery(entry, entryURL, serverURL, userID string, ref clierr.TokenRef, expiresAt string) (commands []string, after string) {
	if ref.Kind == clierr.TokenKindV3 {
		return []string{clierr.Revoke(ref).Field()}, ""
	}
	if advice := config.AdviseRecord(config.RecordSite{Entry: entry, EntryURL: entryURL, ExpiresAt: expiresAt}, serverURL, userID, ref); advice.Text == "" {
		return advice.Sequence.Field(), advice.After()
	}
	return []string{}, ""
}

// administratorLine is the text that replaces the recovery sequence and
// its assumption for a v3 token. serverURL is the server the token names and
// entryURL the URL of the entry it is reported on: a server read from an entry
// URL that holds an @ after the host shows as unusable.
func administratorLine(entryURL, serverURL string, ref clierr.TokenRef) string {
	return clierr.Text("an administrator logged in to "+config.DisplayStoredRecordServer(entryURL, serverURL)+" can delete it",
		clierr.Lead("; run: "), clierr.Revoke(ref))
}

// tokenReport projects one named token (the entry's current token or a
// superseded record) with its owner, expiry, and recovery commands.
func tokenReport(entry, entryURL, serverURL string, ref clierr.TokenRef, userID, expiresAt string) map[string]any {
	refMap := map[string]any{"kind": string(ref.Kind), "name": ref.Name}
	if ref.UID != "" {
		refMap["uid"] = ref.UID
	}
	recovery, after := tokenRecovery(entry, entryURL, serverURL, userID, ref, expiresAt)
	m := map[string]any{
		"ref":      refMap,
		"recovery": recovery,
	}
	if after != "" {
		m["afterRecovery"] = after
	}
	if userID != "" {
		m["userId"] = userID
	}
	if expiresAt != "" {
		m["expiresAt"] = expiresAt
	}
	return m
}

// recordReport projects one superseded record with its display-time state.
// A record that names its server is reported against that server, which
// may not be the entry's.
func recordReport(entry string, s config.Server, rec config.SupersededToken) map[string]any {
	m := tokenReport(entry, s.URL, cmp.Or(rec.Server, s.URL), rec.Ref, rec.UserID, rec.ExpiresAt)
	m["supersededAt"] = rec.SupersededAt
	m["state"] = recordState(s, rec)
	if rec.Server != "" {
		m["server"] = config.DisplayStoredRecordServer(s.URL, rec.Server)
	}
	if rec.LastAttempt != nil {
		m["lastAttempt"] = map[string]any{"result": string(rec.LastAttempt.Result), "error": rec.LastAttempt.Error}
	}
	return m
}

// entryReport projects the CLI-owned tokens of one profile or kubectl login:
// provenance, the current token (or its logged-out state), and every record.
func entryReport(name string, s config.Server) map[string]any {
	m := map[string]any{"name": name, "url": config.DisplayServerURL(s.URL)}
	if s.Provenance != "" {
		m["provenance"] = string(s.Provenance)
	}
	if s.User.ID != "" {
		m["tokenUserId"] = s.User.ID
	}
	if s.AuthConfig != "" {
		m["tokenAuthConfig"] = s.AuthConfig
	}
	if s.CredentialExpiresAt != "" {
		m["credentialExpiresAt"] = s.CredentialExpiresAt
	}
	if s.LoggedOutAt != "" {
		m["loggedOutAt"] = s.LoggedOutAt
		m["credential"] = "no stored credential"
	}
	switch {
	case s.CLIOwned():
		m["currentToken"] = tokenReport(name, s.URL, s.URL, *s.TokenRef, s.User.ID, s.CredentialExpiresAt)
	case s.CLICreated() && s.LoggedOutAt == "":
		// The CLI created the token but never recorded its name: nothing
		// can be revoked by name, and the surface says so rather than
		// hiding the entry.
		m["currentToken"] = map[string]any{"note": "cannot revoke by name: no tokenRef recorded"}
	}
	recs := make([]map[string]any, 0, len(s.SupersededTokens))
	for _, r := range s.SupersededTokens {
		recs = append(recs, recordReport(name, s, r))
	}
	if len(recs) > 0 {
		m["supersededTokens"] = recs
	}
	return m
}

// recordLines renders an entry's records as indented text lines: one
// header per record, then state, last attempt, and the recovery sequence
// with its assumption, or for a v3 token the administrator's delete. A server
// URL that cannot be used gives the repair in words instead of the sequence.
func recordLines(entry string, s config.Server, indent string) []clierr.Filtered {
	var lines []clierr.Filtered
	for _, r := range s.SupersededTokens {
		owner := r.UserID
		if owner == "" {
			owner = "unknown owner"
		}
		lines = append(lines, clierr.Sprintf("%ssuperseded token %s (%s, superseded %s)", indent, output.FilterValue(r.Ref.String()), clierr.IDText(owner), r.SupersededAt))
		lines = append(lines, clierr.Plain(indent+"  state: "+recordState(s, r)))
		if r.LastAttempt != nil {
			lines = append(lines, clierr.Plain(indent+"  last attempt: "+string(r.LastAttempt.Result)+" (").Append(output.FilterValue(r.LastAttempt.Error)).AppendString(")"))
		}
		ref := r.Ref
		userID := r.UserID
		if r.Ref.Kind == clierr.TokenKindV3 {
			lines = append(lines, clierr.Plain(indent+"  "+administratorLine(s.URL, cmp.Or(r.Server, s.URL), ref)))
			continue
		}
		advice := config.AdviseRecord(config.RecordSite{Entry: entry, EntryURL: s.URL, ExpiresAt: r.ExpiresAt}, cmp.Or(r.Server, s.URL), userID, ref)
		if advice.Text != "" {
			lines = append(lines, clierr.Plain(indent+"  "+advice.Text))
			continue
		}
		for _, line := range sequenceLines(indent+"  ", advice.LoginAs, advice.Sequence, advice.After()) {
			lines = append(lines, clierr.Plain(line))
		}
	}
	return lines
}

// recordState is a record's display-time state: otherServer when it names
// a server the entry no longer does (no login of the entry retires it),
// noUid for an ext token whose uid was not recorded (logging in again does not
// delete it),
// else how its owner compares with the entry's.
func recordState(s config.Server, rec config.SupersededToken) string {
	if rec.Server != "" && config.CanonicalServerIdentity(rec.Server) != config.CanonicalServerIdentity(s.URL) {
		return "otherServer"
	}
	if rec.Ref.Kind == clierr.TokenKindExt && rec.Ref.UID == "" {
		return "noUid"
	}
	return string(config.RecordOwnerState(rec, s.User.ID))
}

// sequenceLines renders the recovery sequence, one command per line, then
// the sentence after it (after), then its assumption, after a line that says
// who logs in: loginAs, the user the first command logs in as, or, when it is
// empty because the owner is unknown, the token's owner or an administrator.
func sequenceLines(indent, loginAs string, seq clierr.Sequence, after string) []string {
	if !seq.OK() {
		return []string{indent + clierr.NoteOnce(seq.String()+"; "+after)}
	}
	lines := []string{indent + "log in as the token's owner or an administrator, then read it and preview its delete with:"}
	if loginAs != "" {
		lines = []string{indent + "log in as user " + clierr.ShellQuote(clierr.IDText(loginAs)) + " (the token's owner), then read it and preview its delete with:"}
	}
	for _, c := range seq.Lines() {
		lines = append(lines, indent+"  "+c)
	}
	if after != "" {
		lines = append(lines, indent+"  "+after)
	}
	return append(lines, indent+"  ("+clierr.RecoverySequenceAssumption+")")
}
