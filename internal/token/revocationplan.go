package token

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// Where a token a command deletes comes from.
const (
	sourceCache      = "cache"
	sourceSuperseded = "superseded"
	sourceLogin      = "login"
)

// Why a token is not revoked.
const (
	reasonFailed      = "failed"
	reasonUnknown     = "unknown"
	reasonUnconfirmed = "unconfirmed"
	reasonBudget      = "budget"
	reasonCancelled   = "cancelled"
	reasonNoBearer    = "noBearer"
	reasonNoUID       = "noUid"
	// reasonUIDUnconfirmed is a delete the server refused, after which the
	// read of the token by name failed.
	reasonUIDUnconfirmed = "uidUnconfirmed"
	reasonForbidden      = "forbidden"
	reasonV3             = "v3"
	reasonUnproven       = "unproven"
	reasonNoEntry        = "noEntry"
	reasonOtherServer    = "otherServer"
	reasonNotDeleted     = "notDeleted"
	reasonOtherOwner     = "otherOwner"
	reasonUnknownOwner   = "unknownOwner"
	reasonNoCLIBearer    = "noCliBearer"
	reasonUserSupplied   = "userSupplied"
)

// What revokes a token that is not revoked now.
const (
	retryNextLogin = "nextLogin"
	retryManual    = "manual"
	retryNone      = "none"
)

// RevokedToken is a token the server confirmed deleted.
type RevokedToken struct {
	Ref    TokenRef `json:"ref"`
	Source string   `json:"source"`
	Server string   `json:"server"`
}

// NotRevokedToken is a token that may still be live: where it is recorded,
// why it was not revoked, and what revokes it.
type NotRevokedToken struct {
	Ref    *TokenRef `json:"ref,omitempty"`
	Source string    `json:"source"`
	Server string    `json:"server"`
	Entry  string    `json:"entry,omitempty"`
	Reason string    `json:"reason"`
	// Code is TLS_TRUST when the server's certificate failed verification,
	// and Error then says how to fix it. Certificate holds the facts about
	// that certificate.
	Code        string            `json:"code,omitempty"`
	Error       string            `json:"error,omitempty"`
	Certificate *tlstrust.Details `json:"certificate,omitempty"`
	Retry       string            `json:"retry"`
	Recovery    []string          `json:"recovery,omitempty"`
	// AfterRecovery is the sentence that follows the last command of Recovery
	// for an ext token: when to run the delete that Recovery only previews, and
	// the logout of the recovery profile. Omitted for a v3 token, for a token
	// whose server cannot be used and when its commands cannot be printed.
	AfterRecovery string `json:"afterRecovery,omitempty"`
	// LoginAs is the user the first command of Recovery logs in as, the
	// token's owner; omitted when the recovery needs no login.
	LoginAs string `json:"loginAs,omitempty"`
}

// MapLiveTokens returns a copy of list with errorFn applied to each Error and
// to each AfterRecovery, and recoveryFn to each Recovery item; a nil function
// leaves its field as it is. When recoveryFn empties a Recovery item that was
// not empty, the AfterRecovery of that token is emptied too: its words are
// about the commands of the item, and the words alone would point at no
// command. The copy has new slices: a list shared with another value is never
// written into. An item a function empties stays as an empty string, which
// keeps the shape of the list.
func MapLiveTokens(list []NotRevokedToken, errorFn, recoveryFn func(string) string) []NotRevokedToken {
	if list == nil {
		return nil
	}
	out := make([]NotRevokedToken, len(list))
	for i, n := range list {
		if errorFn != nil {
			n.Error = errorFn(n.Error)
			n.AfterRecovery = errorFn(n.AfterRecovery)
		}
		if recoveryFn != nil && n.Recovery != nil {
			rec := make([]string, len(n.Recovery))
			for j, c := range n.Recovery {
				rec[j] = recoveryFn(c)
				if rec[j] == "" && c != "" {
					n.AfterRecovery = ""
				}
			}
			n.Recovery = rec
		}
		out[i] = n
	}
	return out
}

// TextLine is the line a failure's text details give a token that may
// still be live.
func (n NotRevokedToken) TextLine() clierr.DetailLine {
	var parts []clierr.DetailPart
	lead := "not revoked: "
	if n.Reason == reasonUnknown {
		// The delete may have been applied: "not revoked" would say more than
		// the CLI knows.
		lead = "revoke result unknown: "
	}
	if n.Ref != nil {
		parts = clierr.TokenRefParts(lead, *n.Ref)
	} else {
		parts = []clierr.DetailPart{clierr.ValuePart(lead, n.Source), clierr.LabelPart(" token")}
	}
	parts = append(parts, clierr.ValuePart(" on ", n.Server))
	if n.Reason == reasonUnknown {
		// The lead already says the result is unknown.
		if n.Code != "" {
			parts = append(parts, clierr.ValuePart(" (", n.Code), clierr.ValuePart(", retry ", n.Retry))
		} else {
			parts = append(parts, clierr.ValuePart(" (retry ", n.Retry))
		}
		return clierr.Line(append(parts, clierr.LabelPart(")"))...)
	}
	parts = append(parts, clierr.ValuePart(" (", n.Reason))
	if n.Code != "" {
		parts = append(parts, clierr.ValuePart(", ", n.Code))
	}
	return clierr.Line(append(parts, clierr.ValuePart(", retry ", n.Retry), clierr.LabelPart(")"))...)
}

// DetailLines is TextLine and, for a certificate failure, the message and
// the certificate's facts two spaces deeper.
func (n NotRevokedToken) DetailLines() []clierr.DetailLine {
	lines := []clierr.DetailLine{n.TextLine()}
	if n.Code == "" {
		return lines
	}
	for _, l := range certificateFailureDetailLines(n.Error, n.Certificate) {
		l.Indent = "  " + l.Indent
		lines = append(lines, l)
	}
	return lines
}

// certificateFailureDetailLines is the message of a certificate failure and
// the facts about the certificate, one line each, with every value as it is:
// the renderer shows them with their hidden characters as escapes.
func certificateFailureDetailLines(message string, cert *tlstrust.Details) []clierr.DetailLine {
	lines := []clierr.DetailLine{clierr.Line(clierr.ValuePart("", message))}
	if cert != nil {
		lines = append(lines, cert.TextDetails()...)
	}
	return lines
}

// certificateFailureLines is the message of a certificate failure and the
// facts about the certificate, one line each, for a success text. The
// certificate comes from a server that just failed verification, so every
// line passes through output.Printable; the message keeps the markers of the
// remedy commands it holds, which the invocation expands when it prints the
// line.
func certificateFailureLines(message string, cert *tlstrust.Details) []string {
	lines := []string{runtime.PrintableRemedies(message)}
	if cert != nil {
		for _, l := range cert.TextDetails() {
			lines = append(lines, output.Printable(l.String()))
		}
	}
	return lines
}

// RevocationReport is the two lists every deleting command reports, and
// the details of a deleting command's failure.
type RevocationReport struct {
	Revoked    []RevokedToken    `json:"revoked"`
	NotRevoked []NotRevokedToken `json:"notRevoked"`
}

// MapText maps the text of each token that may still be live: its error
// message and its recovery commands.
func (r RevocationReport) MapText(f func(string) string) clierr.TextDetails {
	r.NotRevoked = MapLiveTokens(r.NotRevoked, f, f)
	return r
}

// MapCommands maps the recovery commands of each token that may still be
// live, which a renderer that can offer no command empties.
func (r RevocationReport) MapCommands(f func(string) string) clierr.TextDetails {
	r.NotRevoked = MapLiveTokens(r.NotRevoked, nil, f)
	return r
}

// TextDetails lists each token that may still be live.
func (r RevocationReport) TextDetails() []clierr.DetailLine {
	var lines []clierr.DetailLine
	for _, n := range r.NotRevoked {
		lines = append(lines, n.DetailLines()...)
	}
	return lines
}

// revocationItem is one token a local delete may leave live: what it is,
// where it is recorded, and how it is revoked.
type revocationItem struct {
	ref    *TokenRef
	source string
	server string
	// recorded is the server as the record stored it, which may hold user
	// information that server (its identity) does not; empty when the item
	// has no record of its own.
	recorded  string
	cluster   string
	owner     string
	expiresAt string
	// cacheKey and cacheToken identify a cache record for the compare.
	cacheKey, cacheToken string
	// entry is the entry the token is recorded on, empty for none; record
	// asks the first write to add it there, and wrote says it did.
	entry  string
	record bool
	wrote  bool
	// priorURL is the URL the entry held when the delete loaded it. It is set
	// for a superseded or login item of an entry the command targets and empty
	// for every other item, a cache item included. The shown server, the advice
	// and the stored identity are judged by it, which makes it part of what
	// decides a stored server.
	priorURL string
	// maskURL is the URL of an entry that holds an @ after the host at the
	// server of a cache item, decided when the item was planned and before the
	// delete changed any entry, and cleared when the item is recorded on a
	// usable entry that names that server. It decides what is shown and what
	// the advice says. No revoke decision reads it, and it does not decide a
	// stored server unless no entry of the item is usable at that server.
	maskURL string
	// loginTarget is the target whose login token this is.
	loginTarget string
	// matchLogin names the target whose stored login this superseded
	// record is: it is revoked with that token as its own bearer when the
	// run deletes that login.
	matchLogin string
	// hidden is a token expired past the margin: deleted, never listed.
	hidden bool
	// holdsLogin marks the login token of an entry that held a login the
	// CLI created and named.
	holdsLogin bool

	bearer     string
	self       bool
	provenance Provenance
	trust      string

	reason  string
	errText string
	// tlsErr is the TLS_TRUST error of a delete that failed on the server's
	// certificate, and cert the facts about that certificate when it carries
	// them.
	tlsErr    *clierr.Error
	cert      *tlstrust.Details
	attempted bool
	outcome   RevokeOutcome
	// revoked is a revoke the server confirmed: 200/204, or 404 to another
	// token of the same owner.
	revoked bool
}

// judge maps one response onto the item: with its own bearer only 200/204
// confirms, 404 and 401 leave it unconfirmed and 403 is forbidden; with
// another bearer 404 confirms too. A delete whose result is unknown is
// reason unknown, and every other response is failed. A v3 token with its
// own bearer is judged by the responses to both of its requests instead.
func (it *revocationItem) judge(out RevokeOutcome) {
	switch out.Read {
	case clierr.TokenReadGone, clierr.TokenReadOtherUID:
		// The name has no token, or belongs to another one: the recorded
		// token is gone.
		it.revoked = true
		return
	case clierr.TokenReadNoUID:
		it.reason, it.errText = reasonNoUID, out.Error
		return
	case clierr.TokenReadSameUID:
		it.reason, it.errText = reasonFailed, out.Error
		it.noteCertificateFailure(out)
		return
	case clierr.TokenReadFailed:
		it.reason, it.errText = reasonUIDUnconfirmed, out.Error
		return
	}
	if it.self && it.ref != nil && it.ref.Kind == TokenKindV3 {
		it.judgeV3(out)
		return
	}
	switch {
	case out.Status == http.StatusOK || out.Status == http.StatusNoContent:
		it.revoked = true
	case !it.self && out.Status == http.StatusNotFound:
		it.revoked = true
	case it.self && (out.Status == http.StatusNotFound || out.Status == http.StatusUnauthorized):
		it.reason = reasonUnconfirmed
	case it.self && out.Status == http.StatusForbidden:
		it.reason = reasonForbidden
	case out.Result == ResultUnknown:
		it.reason, it.errText = reasonUnknown, out.Error
	default:
		it.reason, it.errText = reasonFailed, out.Error
		it.noteCertificateFailure(out)
	}
}

// noteCertificateFailure keeps the TLS_TRUST error of a delete that failed
// on the server's certificate, and the certificate's facts.
func (it *revocationItem) noteCertificateFailure(out RevokeOutcome) {
	if out.TLSError == nil {
		return
	}
	it.tlsErr = out.TLSError
	if details, ok := out.TLSError.Details.(tlstrust.Details); ok {
		it.cert = &details
	}
}

// judgeV3 maps the logout and delete responses for a v3 token revoked with
// its own bearer onto the item, in this order: a 200 or 204 from either
// request confirms; a 404 to the delete is unconfirmed; a 401 from logout
// means the bearer no longer authenticates (the token is deleted, expired
// or disabled, and the CLI cannot tell which): it is unconfirmed too, as is
// a 401 to the delete after a logout whose result is unknown; a delete whose
// result is unknown is reason unknown; anything else is failed. The delete's
// 403 says nothing about the token for a standard user: a v3 item is never
// forbidden, and a forbidden item's record is removed.
func (it *revocationItem) judgeV3(out RevokeOutcome) {
	switch {
	case out.LogoutStatus == http.StatusOK || out.LogoutStatus == http.StatusNoContent,
		out.Status == http.StatusOK || out.Status == http.StatusNoContent:
		it.revoked = true
	case out.Status == http.StatusNotFound, out.LogoutStatus == http.StatusUnauthorized,
		out.LogoutUnknown && out.Status == http.StatusUnauthorized:
		it.reason = reasonUnconfirmed
	case out.Result == ResultUnknown:
		it.reason, it.errText = reasonUnknown, out.Error
	default:
		it.reason, it.errText = reasonFailed, out.Error
		it.noteCertificateFailure(out)
	}
}

// plan classifies every token the delete removes. before holds the
// targets' entries as loaded; recs are every cache record of both cache
// files. A token of one server in both files (a move whose second write
// failed) is planned once; the second hold removes it from both.
func (d *Deletion) plan(cfg *config.Config, before map[string]config.Server, recs []config.CachedRecord) {
	planned := map[string]bool{}
	for _, r := range recs {
		if d.selects(cfg, r) {
			same := r.Server + "\x00" + r.Token
			if r.TokenRef != nil && planned[same] {
				continue
			}
			planned[same] = r.TokenRef != nil
			d.items = append(d.items, d.planCacheRecord(cfg, r))
		} else if d.req.Command == DeleteForLogout || d.req.Command == DeleteForDeleteProfile {
			d.noteLeftRecord(cfg, before, r)
		}
	}
	for _, n := range d.req.Targets {
		if s, ok := before[n]; ok {
			d.planEntry(n, s)
		}
	}
}

// noteLeftRecord adds the key of a cache record a logout or a removal of a
// profile or kubectl login leaves to LeftCache when it is at a target's
// server, not expired, and belongs to no entry: an empty list, or an owner
// record no usable entry records.
func (d *Deletion) noteLeftRecord(cfg *config.Config, before map[string]config.Server, r config.CachedRecord) {
	if r.Listed && len(r.Entries) > 0 || r.Identified != "" || !r.Expiry.IsZero() && expiredPastMargin(r.Expiry.UTC().Format(time.RFC3339), d.now) {
		return
	}
	if r.Kind != config.CacheRecordServer && r.Kind != config.CacheRecordOwner {
		return
	}
	atTarget := false
	for _, n := range d.req.Targets {
		if s, ok := before[n]; ok && config.CacheRecordForServer(r.Server, s.URL) {
			atTarget = true
		}
	}
	if !atTarget {
		return
	}
	if r.Kind == config.CacheRecordOwner && slices.ContainsFunc(cfg.EntryNames(), func(n string) bool { return cfg.RecordsOwnerOf(n, r) }) {
		return
	}
	it := &revocationItem{source: sourceCache, server: config.CanonicalServerIdentity(r.Server), recorded: r.Server, cacheKey: r.Key}
	it.maskURL, _ = config.MisreadEntryURL(cfg, r.Server)
	key := r.Key
	if it.server != "" {
		key = strings.Replace(key, it.server, d.shownServer(it), 1)
	}
	d.LeftCache = append(d.LeftCache, key)
}

// selects reports whether the command deletes the cache record.
func (d *Deletion) selects(cfg *config.Config, r config.CachedRecord) bool {
	switch d.req.Command {
	case DeleteForLogoutAll:
		return true
	case DeleteForDeleteToken:
		return d.req.Select == nil || d.req.Select(r)
	}
	return slices.ContainsFunc(d.req.Targets, func(t string) bool { return cfg.InDeleteScope(r, t) })
}

func (d *Deletion) planCacheRecord(cfg *config.Config, r config.CachedRecord) *revocationItem {
	it := &revocationItem{source: sourceCache, ref: r.TokenRef, server: config.CanonicalServerIdentity(r.Server), recorded: r.Server, cluster: r.Cluster,
		owner: r.TokenUserID, cacheKey: r.Key, cacheToken: r.Token}
	it.maskURL, _ = config.MisreadEntryURL(cfg, r.Server)
	if !r.Expiry.IsZero() {
		it.expiresAt = r.Expiry.UTC().Format(time.RFC3339)
	}
	switch {
	case expiredPastMargin(it.expiresAt, d.now):
		it.hidden = true
		return it
	case r.TokenRef == nil:
		it.reason = reasonUnproven
		return it
	case !usableBearer(r.TokenRef.Kind, r.TokenRef.Name, r.Token):
		it.reason = reasonNoBearer
		return it
	}
	parent := d.parentOf(cfg, r)
	it.entry, it.record = parent, true
	if usableEntry(cfg, parent) && config.SameServerURL(cfg.Entry(parent).URL, r.Server) {
		// The token is recorded on an entry that can be used and names the
		// record's server, so the URL of the entry that cannot be used is not
		// what the item or its advice says.
		it.maskURL = ""
	}
	switch {
	case r.TokenRef.Kind == TokenKindV3 && (r.Cluster != "" || !v3NameRE.MatchString(r.TokenRef.Name)):
		// Only an unscoped token is deleted with its own bearer: Rancher
		// refuses a cluster-scoped one on every request that names no
		// cluster.
		it.reason = reasonV3
	default:
		trust, ok := trustFor(cfg, parent, it.server)
		if !ok {
			it.reason = reasonNoEntry
			break
		}
		it.trust, it.bearer, it.self, it.provenance = trust, r.Token, true, ProvenanceDerived
	}
	return it
}

// parentOf is the entry a cache record is written on, by the rule its
// kind was written by. Empty for none.
func (d *Deletion) parentOf(cfg *config.Config, r config.CachedRecord) string {
	exists := func(n string) bool { _, ok := cfg.LookupEntry(n); return ok }
	plugin := func(n string) bool { return exists(n) && cfg.Entry(n).Provenance == clierr.ProvenanceExecLogin }
	switch r.Kind {
	case config.CacheRecordOwnCredential:
		if exists(r.Identified) {
			return r.Identified
		}
	case config.CacheRecordIdentified:
		switch {
		case !r.Listed:
			if exists(r.Identified) {
				return r.Identified
			}
		case plugin(r.Identified) && slices.Contains(r.Entries, r.Identified):
			return r.Identified
		default:
			if i := slices.IndexFunc(r.Entries, plugin); i >= 0 {
				return r.Entries[i]
			}
		}
	case config.CacheRecordServer:
		return d.serverRecordParent(cfg, r)
	case config.CacheRecordOwner:
		return d.ownerRecordParent(cfg, r)
	}
	return ""
}

// serverRecordParent places a record of a call that identified no entry:
// among the existing listed entries that name the record's server, grouped
// by command - a logout's targets first, delete-profile's last - the first
// non-empty group wins, and in it the entry recording the token's owner,
// both known, else the first by name. A record with no listed entry that
// exists has none: the plan revokes its token through the trust of its
// server.
func (d *Deletion) serverRecordParent(cfg *config.Config, r config.CachedRecord) string {
	var names []string
	for _, n := range r.Entries {
		if s, ok := cfg.LookupEntry(n); ok && config.SameServerURL(s.URL, r.Server) {
			names = append(names, n)
		}
	}
	if n, ok := d.pickGrouped(names, func(g []string) string {
		if r.TokenUserID != "" {
			if i := slices.IndexFunc(g, func(n string) bool { return cfg.Entry(n).User.ID == r.TokenUserID }); i >= 0 {
				return g[i]
			}
		}
		return g[0]
	}); ok {
		return n
	}
	return ""
}

// ownerRecordParent places an owner record: the entry its list keeps, as
// serverRecordParent picks it; else a usable entry at the record's server
// that records the record's owner, taken in the same groups and, in the group,
// first by name. A record no step places has no entry.
func (d *Deletion) ownerRecordParent(cfg *config.Config, r config.CachedRecord) string {
	var listed []string
	for _, n := range r.Entries {
		if s, ok := cfg.LookupEntry(n); ok && config.SameServerURL(s.URL, r.Server) {
			listed = append(listed, n)
		}
	}
	first := func(g []string) string { return g[0] }
	if n, ok := d.pickGrouped(listed, first); ok {
		return n
	}
	var owners []string
	for _, n := range cfg.MatchingServerNames(r.Server) {
		if cfg.RecordsOwnerOf(n, r) {
			owners = append(owners, n)
		}
	}
	if n, ok := d.pickGrouped(owners, first); ok {
		return n
	}
	return ""
}

// pickGrouped sorts names into the groups the command revokes in, a logout's
// targets first, delete-profile's last, and returns what pick chooses in the first group that has a name, which pick
// receives sorted.
func (d *Deletion) pickGrouped(names []string, pick func(group []string) string) (string, bool) {
	var targets, others []string
	for _, n := range names {
		if slices.Contains(d.req.Targets, n) {
			targets = append(targets, n)
		} else {
			others = append(others, n)
		}
	}
	var groups [][]string
	switch d.req.Command {
	case DeleteForLogout:
		groups = [][]string{targets, others}
	case DeleteForDeleteProfile:
		groups = [][]string{others, targets}
	default:
		groups = [][]string{slices.Concat(targets, others)}
	}
	for _, g := range groups {
		if len(g) == 0 {
			continue
		}
		slices.Sort(g)
		return pick(g), true
	}
	return "", false
}

// trustFor is the entry whose URL and CA a request for server uses: the
// record's parent when it names that server, else among the entries that
// do the one with a CA fingerprint, then one with a CA, then one that
// connects with RANCHER_CLI_CACERT, then the first by name. None means no current entry names the server, and nothing is
// sent.
func trustFor(cfg *config.Config, parent, server string) (string, bool) {
	if s, ok := cfg.LookupEntry(parent); ok && usableEntry(cfg, parent) && config.SameServerURL(s.URL, server) {
		return parent, true
	}
	names := cfg.MatchingServerNames(server)
	if len(names) == 0 {
		return "", false
	}
	// A parent whose URL cannot be used does not send its token to the host
	// read from that URL. A usable entry registered at the server is where the
	// token lives, so it sends; with none, the unusable entry is the trust, its
	// refusal says why nothing was sent, and the token stays.
	if usable := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return !usableEntry(cfg, n) }); len(usable) > 0 {
		names = usable
	} else if slices.Contains(names, parent) {
		return parent, true
	}
	for _, pick := range []func(config.Server) bool{
		func(s config.Server) bool { return s.CAFingerprint != "" },
		func(s config.Server) bool { return s.CA != "" },
		func(s config.Server) bool { return s.CAFromEnvironment },
	} {
		if i := slices.IndexFunc(names, func(n string) bool { return pick(cfg.Entry(n)) }); i >= 0 {
			return names[i], true
		}
	}
	return names[0], true
}

// planEntry classifies a target's superseded records and its login token.
func (d *Deletion) planEntry(name string, s config.Server) {
	server := config.CanonicalServerIdentity(s.URL)
	login := d.loginRead[name]
	for _, rec := range s.SupersededTokens {
		if s.TokenRef != nil && rec.Ref.SameToken(*s.TokenRef) {
			// The login row decides the token the entry names.
			continue
		}
		ref := rec.Ref
		it := &revocationItem{source: sourceSuperseded, ref: &ref, owner: rec.UserID, expiresAt: rec.ExpiresAt, entry: name,
			server: cmp.Or(config.CanonicalServerIdentity(rec.Server), server), recorded: rec.Server, priorURL: s.URL}
		d.items = append(d.items, it)
		matchesLogin := login != "" && usableBearer(rec.Ref.Kind, rec.Ref.Name, login) && it.server == server && s.CLICreated()
		switch {
		case expiredPastMargin(rec.ExpiresAt, d.now):
			it.hidden = true
		case rec.Ref.Kind == TokenKindV3 && (!matchesLogin || !v3NameRE.MatchString(rec.Ref.Name)):
			// No bearer is stored for a v3 record, except the stored
			// login's own token.
			it.reason = reasonV3
		case matchesLogin:
			it.matchLogin = name
		case it.server != server:
			it.reason = reasonOtherServer
		case !s.CLICreated():
			it.reason = reasonNoCLIBearer
		case config.RecordOwnerState(rec, s.User.ID) == config.OwnerDifferent:
			it.reason = reasonOtherOwner
		case config.RecordOwnerState(rec, s.User.ID) == config.OwnerUnknown:
			it.reason = reasonUnknownOwner
		case login == "" || s.TokenRef == nil || !usableBearer(s.TokenRef.Kind, s.TokenRef.Name, login):
			it.reason = reasonNoBearer
		default:
			it.bearer, it.provenance, it.trust = login, s.Provenance, name
		}
	}
	d.planLogin(name, s, server, login)
}

// planLogin classifies a target's login token.
func (d *Deletion) planLogin(name string, s config.Server, server, login string) {
	it := &revocationItem{source: sourceLogin, server: server, owner: s.User.ID, expiresAt: s.CredentialExpiresAt, loginTarget: name, priorURL: s.URL}
	switch {
	case s.CLIOwned():
		// An entry an earlier version's logout stamped keeps the name but
		// no login: nothing was read for it, so it has no bearer.
		ref := *s.TokenRef
		it.ref, it.entry, it.record, it.holdsLogin = &ref, name, true, s.LoggedOutAt == ""
		switch {
		case expiredPastMargin(it.expiresAt, d.now):
			it.hidden, it.entry, it.record = true, "", false
		case ref.Kind == TokenKindV3 && !v3NameRE.MatchString(ref.Name):
			it.reason = reasonV3
		case login != "" && usableBearer(ref.Kind, ref.Name, login):
			it.bearer, it.self, it.provenance, it.trust = login, true, ProvenanceDerived, name
		default:
			it.reason = reasonNoBearer
		}
	case s.LoggedOutAt != "":
		// Logged out already: no login is stored.
		return
	case s.CLICreated():
		it.reason = reasonUnproven
	default:
		it.reason = reasonUserSupplied
	}
	d.items = append(d.items, it)
}

// firstWrite applies the first write to cfg: the binding advance and its
// pause on every target, a superseded record for every token planned to be
// recorded that its entry does not hold already, and for a logout the cleared TokenRef and the
// LoggedOutAt stamp on every target. It reports whether anything changed.
func (d *Deletion) firstWrite(cfg *config.Config) (bool, error) {
	changed := false
	stamp := d.now.Format(time.RFC3339)
	for _, n := range d.req.Targets {
		e, ok := cfg.LookupEntry(n)
		if !ok {
			continue
		}
		if d.req.Command.advancesBinding() {
			if err := config.StartCredentialChange(&e); err != nil {
				return false, err
			}
			changed = true
		}
		if d.req.Command.readsLogin() {
			e.TokenRef, e.LoggedOutAt, changed = nil, stamp, true
		}
		cfg.SetEntry(n, e)
	}
	for _, it := range d.items {
		if !it.record || it.entry == "" {
			continue
		}
		e, ok := cfg.LookupEntry(it.entry)
		if !ok {
			continue
		}
		if i := slices.IndexFunc(e.SupersededTokens, func(r config.SupersededToken) bool { return r.Ref.SameToken(*it.ref) }); i >= 0 {
			// The record stays and keeps the uid the other copy of the token has.
			if e.SupersededTokens[i].Ref.UID == "" && it.ref.UID != "" {
				e.SupersededTokens[i].Ref.UID = it.ref.UID
				cfg.SetEntry(it.entry, e)
				changed = true
			}
			continue
		}
		e.SupersededTokens = append(e.SupersededTokens, config.SupersededToken{Ref: *it.ref, UserID: it.owner, ExpiresAt: it.expiresAt,
			SupersededAt: stamp, Server: config.RecordServerIdentity(d.site(it), it.recorded, it.server)})
		cfg.SetEntry(it.entry, e)
		it.wrote, changed = true, true
	}
	return changed, nil
}

// ordered is the order the revokes are sent in: by server, and in each the
// cache tokens, then the records found on the entries, then the login
// tokens, which are the bearer of those records.
func (d *Deletion) ordered() []*revocationItem {
	rank := map[string]int{sourceCache: 0, sourceSuperseded: 1, sourceLogin: 2}
	out := slices.Clone(d.items)
	slices.SortStableFunc(out, func(a, b *revocationItem) int {
		return cmp.Or(strings.Compare(a.server, b.server), cmp.Compare(rank[a.source], rank[b.source]))
	})
	return out
}

// retryLogin is the target whose stored login retries an unconfirmed cache
// token: one read this run, CLI-created and named, of the token's server,
// whose entry records the token's owner, both known.
func (d *Deletion) retryLogin(it *revocationItem) (string, bool) {
	if it.owner == "" {
		return "", false
	}
	for _, n := range d.req.Targets {
		s, ok := d.cfg.LookupEntry(n)
		login := d.loginRead[n]
		if !ok || login == "" || !s.CLICreated() || s.User.ID != it.owner || config.CanonicalServerIdentity(s.URL) != it.server {
			continue
		}
		if ref := d.loginRef(n); ref != nil && usableBearer(ref.Kind, ref.Name, login) {
			return n, true
		}
	}
	return "", false
}

// loginRef is the ref of the target's login token as the delete found it.
func (d *Deletion) loginRef(target string) *TokenRef {
	for _, it := range d.items {
		if it.source == sourceLogin && it.loginTarget == target {
			return it.ref
		}
	}
	return nil
}

// Report is the two lists, in send order. A login token the CLI did not
// create or name is listed only when the delete found one or did not
// complete.
func (d *Deletion) Report() RevocationReport {
	rep := RevocationReport{Revoked: []RevokedToken{}, NotRevoked: []NotRevokedToken{}}
	for _, it := range d.ordered() {
		if !d.listed(it) {
			continue
		}
		if it.revoked {
			rep.Revoked = append(rep.Revoked, RevokedToken{Ref: *it.ref, Source: it.source, Server: d.shownServer(it)})
			continue
		}
		recovery, loginAs, after := d.recovery(it)
		n := NotRevokedToken{Ref: it.ref, Source: it.source, Server: d.shownServer(it),
			Entry: d.reportedEntry(it), Reason: it.reason, Error: it.errText, Retry: d.retry(it), Recovery: recovery, AfterRecovery: after, LoginAs: loginAs}
		if it.tlsErr != nil {
			n.Code, n.Error, n.Certificate = clierr.CodeTLSTrust, d.tlsMessage(it), it.cert
		}
		rep.NotRevoked = append(rep.NotRevoked, n)
	}
	return rep
}

// tlsMessage is the message of a certificate failure, worded for what
// revokes the token now that the command's entries are final. Its remedy
// commands carry the marker; the invocation that prints the message expands
// them.
func (d *Deletion) tlsMessage(it *revocationItem) string {
	msg := it.tlsErr.Message
	if ce := tlstrust.Classify(it.tlsErr.Unwrap(), d.clients[it.trust].hostPort, time.Now(), d.revokeTLSRemedy(it)); ce != nil {
		msg = ce.Message
	}
	return msg
}

// revokeTLSRemedy words a certificate failure of the revoke request by what
// revokes the token: the next login of the entry it is recorded on, the
// recovery login, or a Rancher administrator's delete. The URL clause names
// the entry the failed request used; the CA clause names the entry the token
// is recorded on, which a next login uses.
func (d *Deletion) revokeTLSRemedy(it *revocationItem) tlstrust.Remedy {
	r := tlstrust.Remedy{URL: "the server URL of " + config.EntryLabel(it.trust), Fix: "a different CA"}
	fromVariable := d.clients[it.trust].fromVariable
	if d.retry(it) == retryNextLogin {
		entry := clierr.ShellQuote(it.entry)
		save, ok := config.SaveServerCA(it.entry)
		save = save.FlagText(config.CAFileFlag)
		meaning := config.CAFileMeaning
		switch {
		case !ok && fromVariable:
			r.CA = "; the CA came from " + config.EnvCACert + " - unset it, or set it to the server's CA"
		case !ok:
			r.CA = kubectlLoginCARemedy(it.entry)
		case fromVariable:
			r.CA = clierr.Text("; the CA came from "+config.EnvCACert+" - unset it, or set it to the server's CA; "+meaning+"; to save a CA for the profiles at the server of profile "+entry, clierr.Lead(", run: "), save)
		default:
			r.CA = clierr.Text("; "+meaning+"; save it for the profiles at the server of profile "+entry, clierr.Lead(" with: "), save)
		}
		return r
	}
	switch {
	case it.ref != nil && it.ref.Kind == TokenKindV3 && fromVariable:
		r.CA = "; the CA came from " + config.EnvCACert + " in this command's environment - " +
			"a Rancher administrator who deletes the token sets it to the server's CA in their own environment"
	case it.ref != nil && it.ref.Kind == TokenKindV3:
		r.CA = clierr.Text("; a Rancher administrator who deletes the token needs that CA saved for their own profile at this server; "+config.CAFileMeaning,
			clierr.Lead("; run: "), clierr.NewCommand(config.SetServerCAWords).Placeholder("<name>").FlagText(config.CAFileFlag))
	case fromVariable:
		r.CA = "; the CA came from " + config.EnvCACert + " - set it to the server's CA before the recovery steps"
	default:
		r.CA = " and add " + config.CAFileArg("--cacert") + " to the auth login in the recovery steps; " + config.CAFileMeaning
	}
	return r
}

// kubectlLoginCARemedy is the CA clause for a token recorded on kubectl
// login entry: no command saves a kubectl login's CA, which is the one it
// signed in with. Its removal lets the next kubectl call sign in again with
// the CA its kubeconfig names.
func kubectlLoginCARemedy(entry string) string {
	return clierr.Text("; kubectl login "+clierr.ShellQuote(entry)+" keeps the CA it signed in with; to sign in with another, remove it",
		clierr.Lead(" with: "), config.PluginLoginRemoval(entry), "; the next kubectl call then signs in with the CA its kubeconfig names")
}

func (d *Deletion) listed(it *revocationItem) bool {
	switch {
	case it.hidden:
		return false
	case it.source == sourceLogin && (it.reason == reasonUserSupplied || it.reason == reasonUnproven):
		return len(d.DeletedFrom[it.loginTarget]) > 0 || !d.loginDeleted[it.loginTarget]
	}
	return true
}

// reportedEntry is the entry a token is recorded on as the command ends:
// none for a record the write after the revokes removed, one on an entry
// the command left for its rerun to remove, or one on an entry that no
// longer exists.
func (d *Deletion) reportedEntry(it *revocationItem) string {
	if it.entry == "" || it.reason == reasonForbidden || d.removed[it.entry] {
		return ""
	}
	if _, ok := d.view.LookupEntry(it.entry); !ok {
		return ""
	}
	return it.entry
}

// retry is what revokes the token later: the next login the CLI creates
// for the entry it is recorded on, only while that entry records the
// token's owner (both known) and names the token's server; else a manual
// step; none for a pasted token.
func (d *Deletion) retry(it *revocationItem) string {
	switch it.reason {
	case reasonUserSupplied:
		return retryNone
	}
	if it.ref != nil && it.ref.Kind == TokenKindV3 && it.reason != reasonNotDeleted {
		// No later login deletes a v3 token.
		return retryManual
	}
	if it.ref != nil && it.ref.Kind == TokenKindExt && it.ref.UID == "" {
		// A login deletes a token with another token's bearer only by its
		// uid, and no login sends anything for a record that has none.
		return retryManual
	}
	switch it.reason {
	case reasonUnproven, reasonNoUID, reasonForbidden, reasonNotDeleted, reasonV3, reasonNoEntry, reasonOtherServer, reasonOtherOwner, reasonUnknownOwner:
		return retryManual
	}
	if it.entry == "" || d.removed[it.entry] {
		return retryManual
	}
	e, ok := d.view.LookupEntry(it.entry)
	if !ok || it.owner == "" || e.User.ID != it.owner || config.CanonicalServerIdentity(e.URL) != it.server {
		return retryManual
	}
	if config.CheckServerURL(e.URL) != nil {
		// A login of an entry whose URL cannot be used is refused, so none
		// revokes the token now. After the repair of the URL a login retires it
		// only when the record's server is then the entry's.
		return retryManual
	}
	return retryNextLogin
}

// recovery is a manual token's way out: the reason's remedy, the
// administrator's delete for a v3 token, or the sequence that logs in as
// its owner, reads the token and previews its delete. loginAs is the user the
// sequence logs in as, empty for every other way out. after is the sentence
// that follows the sequence, empty for every other way out.
func (d *Deletion) recovery(it *revocationItem) (commands []string, loginAs, after string) {
	if d.retry(it) != retryManual {
		return nil, "", ""
	}
	switch {
	case it.reason == reasonNotDeleted && hasCommand(d.req.Rerun):
		if rerun := d.req.Rerun.Field(); rerun != "" {
			return []string{rerun}, "", ""
		}
		return nil, "", ""
	case it.reason == reasonUnproven || it.ref == nil:
		return []string{clierr.NewCommand("get tokens").Field()}, "", ""
	case it.ref.Kind == TokenKindV3:
		return []string{clierr.Revoke(*it.ref).Field()}, "", ""
	}
	advice := d.advise(it)
	switch {
	case advice.Text != "":
		return nil, "", ""
	case !advice.Sequence.OK():
		return advice.Sequence.Field(), "", advice.After()
	}
	return advice.Sequence.Field(), advice.LoginAs, advice.After()
}

// site is where the item is reported: the entry it is recorded on, that
// entry's URL as stored and the URL it held when the delete was planned, and
// whether the entry was removed.
func (d *Deletion) site(it *revocationItem) config.RecordSite {
	e, exists := d.view.LookupEntry(it.entry)
	if !exists && d.cfg != nil {
		e = d.cfg.Entry(it.entry)
	}
	return config.RecordSite{Entry: d.reportedEntry(it), EntryURL: e.URL, PriorEntryURL: it.priorURL, MisreadURL: it.maskURL,
		Removed: it.entry != "" && (d.removed[it.entry] || !exists)}
}

// shownKeys is the cache keys as output may show them: a key holds the
// server of its record, so it shows that server as shownServer does.
func (d *Deletion) shownKeys(keys []string) []string {
	if keys == nil {
		return nil
	}
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k
		for _, it := range d.items {
			if it.source == sourceCache && it.cacheKey == k && it.server != "" {
				out[i] = strings.Replace(k, it.server, d.shownServer(it), 1)
				break
			}
		}
	}
	return out
}

// shownServer is the server of an item as output may show it. Every field of
// a report or a key that names the server of an item takes it from here.
func (d *Deletion) shownServer(it *revocationItem) string {
	return config.DisplayRecordServer(d.site(it), it.recorded, it.server)
}

// advise is what config.AdviseRecord says about the server of a manual
// token: where it is reported and the token's server.
func (d *Deletion) advise(it *revocationItem) config.RecordAdvice {
	site := d.site(it)
	site.ExpiresAt = it.expiresAt
	return config.AdviseRecord(site, cmp.Or(it.recorded, it.server), it.owner, *it.ref)
}

// serverCATail says how a login connects to a server whose certificate a
// private CA signs.
var serverCATail = "add " + config.CAFileArg("--cacert") + " to the login, or set " + config.EnvCACert + " to that file; " + config.CAFileMeaning

// Warnings are one line per manual token, its remedy marked, and one line
// per entry for the tokens its next login revokes.
func (d *Deletion) Warnings() []string {
	var out []string
	next := map[string]int{}
	needsCA := map[string]int{}
	for _, it := range d.ordered() {
		if !d.listed(it) || it.revoked {
			continue
		}
		switch d.retry(it) {
		case retryNextLogin:
			next[it.entry]++
			if it.cert != nil && it.cert.Kind == tlstrust.KindUnknownAuthority && !d.clients[it.trust].fromVariable {
				needsCA[it.entry]++
			}
		case retryManual:
			out = append(out, d.manualWarning(it))
		}
	}
	for _, e := range slices.Sorted(maps.Keys(next)) {
		line := fmt.Sprintf("%d token(s) recorded on %s are revoked by %s", next[e], e, d.nextLoginText(e, true, clierr.IDText))
		if k := needsCA[e]; k > 0 {
			// Only a CA fixes an unknown authority, and the next login meets
			// the same certificate until the profiles at the server save it.
			save, ok := config.SaveServerCA(e)
			save = save.FlagText(config.CAFileFlag)
			var failed string
			switch {
			case next[e] == 1:
				failed = "; its revoke failed on the server's certificate"
			case k == next[e]:
				failed = "; their revokes failed on the server's certificate"
			case k == 1:
				failed = "; the revoke of 1 of them failed on the server's certificate"
			default:
				failed = fmt.Sprintf("; the revokes of %d of them failed on the server's certificate", k)
			}
			if !ok {
				line = clierr.NoteOnce(line + failed + kubectlLoginCARemedy(e))
			} else {
				line = clierr.NoteOnce(line + clierr.Text(failed+"; "+config.CAFileMeaning+"; first save the server's CA", clierr.Lead(" with: "), save))
			}
		}
		out = append(out, line)
	}
	return out
}

func (d *Deletion) manualWarning(it *revocationItem) string {
	what := describe(it)
	switch it.reason {
	case reasonNotDeleted:
		return clierr.Text(fmt.Sprintf("the %s was not revoked: its local copy was not deleted and it stays in use", what), clierr.Lead("; to delete it, run: "), d.req.Rerun)
	case reasonUnproven:
		return clierr.Text(fmt.Sprintf("the %s was not revoked: nothing proves the CLI created it", what), clierr.Lead("; find it with: "), clierr.NewCommand("get tokens"))
	case reasonV3:
		return fmt.Sprintf("the %s was not revoked: %s", what, v3Remedy(*it.ref, it.expiresAt))
	}
	verb := " was not revoked"
	if it.reason == reasonUnknown {
		verb = ": the result of its revoke is unknown"
	}
	why := reasonClause(it)
	if it.ref != nil && it.ref.Kind == TokenKindV3 {
		return fmt.Sprintf("the %s%s%s; %s", what, verb, why, v3AdminRemedy(*it.ref, it.expiresAt))
	}
	advice := d.advise(it)
	if advice.Text != "" {
		text := fmt.Sprintf("the %s%s%s; %s", what, verb, why, advice.Text)
		if site := d.site(it); site.Entry != "" && config.CheckServerURL(site.EntryURL) != nil && it.ref != nil {
			// A login of the entry the token is recorded on is refused while its
			// URL cannot be used, so none revokes the token now: it is deleted
			// where it lives. The advice already says so for a record of a server
			// that cannot be used.
			if !strings.Contains(advice.Text, config.TokenStaysClause) {
				text += "; " + config.TokenStaysText(*it.ref, it.owner, it.expiresAt)
			}
		}
		return clierr.NoteOnce(text)
	}
	who := config.RecordOwnerOrAdministrator
	if advice.LoginAs != "" {
		who = "user " + clierr.ShellQuote(clierr.IDText(advice.LoginAs))
	}
	if !advice.Sequence.OK() {
		return clierr.NoteOnce(clierr.Text(fmt.Sprintf("the %s%s%s; read it and preview its delete as %s", what, verb, why, who),
			clierr.Lead(" with: "), advice.Sequence) + "; " + advice.After())
	}
	text := clierr.Text(fmt.Sprintf("the %s%s%s; the sequence %s; read it and preview its delete as %s", what, verb, why, clierr.RecoverySequenceAssumption, who),
		clierr.Lead(" with: "), advice.Sequence, "; "+advice.After())
	switch {
	case it.reason == reasonNoEntry:
		// No entry names the server, so the login in the sequence has no CA
		// to connect with; a private CA has to come from the operator.
		text += "; for a server whose certificate a private CA signs, " + serverCATail
	case it.cert != nil && it.cert.Kind == tlstrust.KindUnknownAuthority:
		// Only a CA fixes an unknown authority, and this line leaves out
		// the message that says so.
		text += "; " + serverCATail
	}
	return text
}

// successTextID is id as the success text of a revoke writes it: unchanged
// when no rune clierr.IsUnsafeToDisplay matches, else the whole id as a
// double-quoted Go string. An invalid UTF-8 byte is left as it is, for
// output.Printable to write as U+FFFD, so the text keeps its form.
func successTextID(id string) string {
	if strings.IndexFunc(id, clierr.IsUnsafeToDisplay) < 0 {
		return id
	}
	return strconv.Quote(id)
}

// nextLoginText names the login that revokes an entry's recorded tokens,
// with the command that makes it when withCommand is set. writeID writes the
// owner's id into the text.
func (d *Deletion) nextLoginText(entry string, withCommand bool, writeID func(string) string) string {
	e := d.view.Entry(entry)
	as := ""
	if e.User.ID != "" {
		as = " as " + writeID(e.User.ID)
	}
	if e.Provenance == clierr.ProvenanceExecLogin || config.IsExecLoginEntryName(entry) {
		return "the exec plugin's next sign-in through " + entry + as
	}
	text := "the next login of " + entry + as
	if withCommand {
		return clierr.Text(text, clierr.Lead("; run it with: "), clierr.NewCommand(config.LoginWords).Arg(entry))
	}
	return text
}

// describe names a token in text: its ref and what it is.
func describe(it *revocationItem) string {
	kind := map[string]string{sourceCache: cacheTokenText(it), sourceSuperseded: "superseded token", sourceLogin: "login token"}[it.source]
	if it.ref == nil {
		return kind + " with no name recorded"
	}
	return kind + " " + it.ref.String()
}

// cacheTokenText names a cache token in text: a token with no cluster is
// a cached token, one with a cluster a cluster token.
func cacheTokenText(it *revocationItem) string {
	if it.cluster == "" {
		return "cached token"
	}
	return "cluster token"
}

// reasonText is the reason and what is known of its cause. For reason
// unknown it is the cause alone, because the words around it already say the
// result is unknown, and it is empty when nothing is known of the cause.
func reasonText(it *revocationItem) string {
	if it.reason == reasonUnknown {
		if it.tlsErr != nil {
			return clierr.CodeTLSTrust
		}
		return it.errText
	}
	if it.tlsErr != nil {
		return it.reason + ", " + clierr.CodeTLSTrust
	}
	if it.errText != "" {
		return it.reason + ": " + it.errText
	}
	return it.reason
}

// reasonClause is reasonText in parentheses after a space, or nothing when
// reasonText is empty.
func reasonClause(it *revocationItem) string {
	if text := reasonText(it); text != "" {
		return " (" + text + ")"
	}
	return ""
}

// TextLines renders the report under each server: one line per token.
func (d *Deletion) TextLines() []string {
	var lines []string
	server, shownHeader := "\x00", ""
	for _, it := range d.ordered() {
		if !d.listed(it) {
			continue
		}
		shown := d.shownServer(it)
		if it.server != server || shown != shownHeader {
			server, shownHeader = it.server, shown
			header := "tokens on " + shown + ":"
			if server == "" {
				header = "tokens with no server recorded:"
			}
			lines = append(lines, header)
		}
		lines = append(lines, "  "+d.textLine(it))
		if it.tlsErr != nil && !it.revoked {
			for _, l := range certificateFailureLines(d.tlsMessage(it), it.cert) {
				lines = append(lines, "    "+l)
			}
		}
	}
	return lines
}

func (d *Deletion) textLine(it *revocationItem) string {
	name := describe(it)
	if it.ref != nil {
		name = output.Printable(it.ref.String())
	}
	if it.revoked {
		what := map[string]string{sourceCache: cacheTokenText(it), sourceSuperseded: "superseded token", sourceLogin: "login token"}[it.source]
		if it.source == sourceCache && it.cluster != "" {
			what += ", " + it.cluster
		}
		return fmt.Sprintf("revoked %s (%s)", name, what)
	}
	if it.reason == reasonUserSupplied {
		if it.ref == nil {
			return "not revoked: the pasted login token, which is not the CLI's to revoke"
		}
		return fmt.Sprintf("not revoked %s (pasted login token)", name)
	}
	detail := runtime.PrintableRemedies(reasonText(it))
	if e := d.reportedEntry(it); e != "" {
		if detail != "" {
			detail += "; "
		}
		detail += "recorded on " + e
		if d.retry(it) == retryNextLogin {
			detail += ": " + runtime.PrintableRemedies(d.nextLoginText(e, false, successTextID)) + " revokes it"
		}
	}
	lead := "not revoked"
	if it.reason == reasonUnknown {
		lead = "revoke result unknown"
	}
	if detail == "" {
		return lead + " " + name
	}
	return fmt.Sprintf("%s %s (%s)", lead, name, detail)
}
