package token

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// LoginStates is what the persistence step knows at a failure point.
type LoginStates struct {
	Config clierr.ConfigState
	// Commit is the backend's own account of the token write; nil before
	// the store was reached.
	Commit *config.CommitOutcome
	// Compensate is compensated or compensationFailed once compensation
	// ran, empty when it was not attempted.
	Compensate        clierr.CredentialState
	CompensationError string
	// Warnings are the advisories accumulated before the failure (a
	// keyring notice); they belong to steps that did happen and a later
	// failure must not swallow them.
	Warnings []string
	// CredentialCleanup is set when the credential this login created was
	// already revoked before the failure: the derived token on the derived
	// path, the session token itself on the legacy path. FailLogin reports
	// that outcome instead of revoking a second time.
	CredentialCleanup *clierr.RevokeOutcome
	// ConfigRecovery is set when an entry this operation wrote could not be
	// rolled back to its prior state.
	ConfigRecovery *clierr.ConfigRecovery
	// ClusterToken is the plugin-created login's third fate, already
	// carrying its cleanup outcome: the caller revokes the cluster token
	// (with the login credential as bearer) BEFORE calling FailLogin, which
	// then revokes the credential itself.
	ClusterToken *clierr.TokenFate
	// Again is the login the recovery names to log in again when the name
	// has no profile to log in to: a failed first login leaves none, so its
	// login carries --url and the --cacert it was given. Zero means the
	// login of the name.
	Again clierr.Command
	// NoLoginAgain is set for a refusal that the same login meets again: a
	// login cannot change a profile's user or auth config. Its recovery never
	// names the login again: it is empty when the login leaves nothing
	// behind, and otherwise names only what it left.
	NoLoginAgain bool
}

// credentialStateOf derives the reported state from the backend outcome
// and whether compensation ran.
func credentialStateOf(st LoginStates) clierr.CredentialState {
	if st.Commit == nil {
		return clierr.CredentialNotWritten
	}
	if st.Compensate != "" {
		return st.Compensate
	}
	return st.Commit.State
}

// credentialRecoveryFor builds the local half of recovery, only for states
// that can leave a local residue.
func credentialRecoveryFor(st LoginStates, server string) *clierr.CredentialRecovery {
	state := credentialStateOf(st)
	switch state {
	case clierr.CredentialNotWritten, clierr.CredentialCompensated:
		return nil
	}
	if st.Commit == nil {
		return nil
	}
	command := config.LogoutHintFor(server).Field()
	if profileUndone(st.Config, st.Again) {
		// No profile is left to log out of: the login of the name again
		// removes a credential stored under a name no profile has before it
		// writes.
		command = st.Again.Field()
	}
	return &clierr.CredentialRecovery{
		Backend: st.Commit.Backend, State: state, PriorSource: st.Commit.PriorSource,
		HelperRecordRetained: st.Commit.HelperRecordRetained, CompensationError: st.CompensationError,
		Command: command, DataLossRisk: clierr.DataLossRiskText(server),
	}
}

// profileUndone reports whether a failed first login, whose recovery names
// again (LoginStates.Again), left no profile: its rollback wrote config.yaml
// back as it found it, without the profile it created. A profile the failed
// login kept as the handle of a credential the store may hold was written
// (config state written), and its logout is the recovery.
func profileUndone(state clierr.ConfigState, again clierr.Command) bool {
	return hasCommand(again) && state == clierr.ConfigNotWritten
}

// FateOf projects one token's evidence onto the schema.
func FateOf(outcome clierr.CreateOutcome, kind clierr.TokenKind, ref *clierr.TokenRef, marked bool, createdAt, expiresAt string, cleanup clierr.RevokeOutcome, search *SAMLHandoff) *clierr.TokenFate {
	if outcome == "" || outcome == clierr.CreateNotAttempted {
		return nil
	}
	if ref != nil {
		kind = ref.Kind
	}
	f := &clierr.TokenFate{Outcome: outcome, Kind: kind, Ref: ref, Marked: marked, CreatedAt: createdAt, ExpiresAt: expiresAt}
	if cleanup.Result != "" {
		c := cleanup
		f.Cleanup = &c
	}
	if search != nil && !marked {
		f.Search = &clierr.UnmarkedTokenSearch{AuthProvider: search.Provider, HandoffAt: search.HandoffAt,
			PollEndedAt: search.PollEndedAt, RequestExpiresAt: search.RequestExpiresAt}
	}
	return f
}

// shownFate is f as an error reports it. A token whose name fails
// config.RecordableServerText is left out of the fate and of its cleanup
// outcome, and an expiry that fails it is left out. No server text that
// config.yaml cannot record reaches an error, whatever the revoke responded
// with. The recovery then names the marker in the token's description as the
// way to find it.
func shownFate(f *clierr.TokenFate) *clierr.TokenFate {
	if f == nil {
		return nil
	}
	c := *f
	if f.Ref != nil && !config.RecordableServerText(f.Ref.Name) {
		c.Ref = nil
	}
	if !config.RecordableServerText(c.ExpiresAt) {
		c.ExpiresAt = ""
	}
	if f.Cleanup != nil {
		o := shownOutcome(*f.Cleanup)
		c.Cleanup = &o
	}
	return &c
}

// shownOutcome is o as an error reports it: the outcome of a revoke of a
// token whose name fails config.RecordableServerText names no token, and the
// error text of the request shows the name as config.ShownServerText does.
// Whatever the name, each response in the error text is cut as
// shownRevokeError cuts it: the DNS names a certificate lists are server
// text too.
func shownOutcome(o clierr.RevokeOutcome) clierr.RevokeOutcome {
	if o.Ref != nil && !config.RecordableServerText(o.Ref.Name) {
		o.Error = strings.ReplaceAll(o.Error, o.Ref.Name, config.ShownServerText(o.Ref.Name))
		o.Ref = nil
	}
	o.Error = shownRevokeError(o.Error)
	return o
}

// sessionRefOf names the session token of a derived credential: its
// revocation attempt is the only place its name survives.
func sessionRefOf(cred LoginCredential) *clierr.TokenRef { return cred.SessionTokenCleanup.Ref }

// primaryOf projects an error onto PrimaryFailure, classifying a plain
// error as GENERIC.
func primaryOf(err error) (*clierr.Error, clierr.PrimaryFailure) {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok {
		ce = clierr.From(err)
	}
	ce = withMarkersOf(ce, err)
	return ce, clierr.PrimaryFailure{Code: ce.Code, Message: ce.Message, Hint: ce.Hint,
		Retryable: ce.Retryable, Candidates: ce.Candidates, Details: ce.Details}
}

// compose builds the outer error: the primary's code, message, hint,
// retryability, candidates, and warnings copied once; the details are the
// LoginFailureDetails around the primary. When a token create in the details
// has an unknown result (createUnknown), compose sets OutcomeUnknown on the
// outer error before it sets the retryability, and makes the primary's copy
// in the details not retryable too. It also drops from the message of both
// the retry ending clierr gives a server error: one of retryEndings
// (" - retrying may succeed", "; retrying may succeed", " - retry later",
// " - retry once the cluster reconnects" and
// " - its agent may not be registered yet; retry once the cluster is active").
// The error and its copy then agree that the error is not retryable.
func compose(primary *clierr.Error, d clierr.LoginFailureDetails) *clierr.Error {
	// The primary stays the cause so errors.Is/As through the composed
	// error still reach context.Canceled, store sentinels, and the
	// classified primary itself; the serialized projection is d.Primary.
	out := clierr.New(primary.Code, primary.Message).WithCause(primary)
	if createUnknown(d) {
		out.OutcomeUnknown = true
		out.Message = withoutRetryEnding(out.Message)
		d.Primary.Retryable = false
		d.Primary.Message = withoutRetryEnding(d.Primary.Message)
	}
	out = out.WithRetryable(primary.Retryable).WithCandidates(primary.Candidates).WithDetails(d)
	if primary.Hint != "" {
		out = out.WithHint(primary.Hint)
	}
	if w := primary.Warnings(); len(w) > 0 {
		out = out.WithWarnings(w...)
	}
	return out
}

// createUnknown reports whether a token create that d reports has an unknown
// result: the server may have created a token whose value the CLI never
// received.
func createUnknown(d clierr.LoginFailureDetails) bool {
	return slices.ContainsFunc(fatesOf(d), func(f *clierr.TokenFate) bool {
		return f != nil && f.Outcome == clierr.CreateUnknown
	})
}

// retryEndings are the endings clierr's status mapping gives the message of a
// server error that a retry may get past: a 5xx, a 5xx through a downstream
// cluster's proxy, a body that says the cluster agent disconnected, and a 429.
// "; retrying may succeed" ends the proxy-path clause, which stays.
var retryEndings = []string{
	" - retrying may succeed",
	"; retrying may succeed",
	" - retry later",
	" - retry once the cluster reconnects",
	" - its agent may not be registered yet; retry once the cluster is active",
}

// withoutRetryEnding is msg without its retry ending, for an error whose
// request the server may have applied.
func withoutRetryEnding(msg string) string {
	for _, e := range retryEndings {
		if s, ok := strings.CutSuffix(msg, e); ok {
			return s
		}
	}
	return msg
}

// unknownCreateError returns err, the failure of a sign-in or token create
// that has an unknown result and no token fates, as an error that sets
// OutcomeUnknown, is not retryable, and has a message without the retry ending.
func unknownCreateError(err error) error {
	ce, _ := primaryOf(err)
	out := ce.WithMessage(withoutRetryEnding(ce.Message))
	out.OutcomeUnknown = true
	return out.WithRetryable(false).WithCause(err)
}

// tokenFatesFrom projects a credential's tokens onto their fates given the
// derived token's cleanup outcome: on the derived path the session token's
// fate is the cleanup acquisition already performed and the derived token
// takes dClean; on the legacy path the session token is the credential and
// takes dClean itself; a user-supplied credential has no fates.
func tokenFatesFrom(cred LoginCredential, dClean clierr.RevokeOutcome) (session, derived *clierr.TokenFate) {
	switch cred.Provenance {
	case ProvenanceDerived:
		session = FateOf(clierr.CreateKnown, "", sessionRefOf(cred), !cred.SessionTokenUnmarked, cred.SessionCreatedAt, cred.SessionExpiresAt, cred.SessionTokenCleanup, cred.SessionTokenSearch)
		derived = FateOf(clierr.CreateKnown, clierr.TokenKindExt, cred.Ref, true, cred.DerivedCreatedAt, "", dClean, nil)
	case ProvenanceLegacySession:
		session = FateOf(clierr.CreateKnown, "", cred.Ref, !cred.SessionTokenUnmarked, cred.SessionCreatedAt, cred.ExpiresAt, dClean, cred.SessionTokenSearch)
	}
	return session, derived
}

// fatesOf lists every token a login may have created, in reporting order.
func fatesOf(d clierr.LoginFailureDetails) []*clierr.TokenFate {
	return []*clierr.TokenFate{d.SessionToken, d.DerivedToken, d.ClusterToken}
}

// FailLogin turns a post-credential failure into the one structured shape:
// it revokes what this operation created (never a user-supplied token),
// then composes LoginFailureDetails around the primary error.
func FailLogin(primary error, stage clierr.LoginStage, st LoginStates, cred LoginCredential, server string) error {
	ce, pf := primaryOf(primary)
	d := clierr.LoginFailureDetails{Primary: pf, Stage: stage, OperationMarker: cred.Marker}
	if stage == clierr.StageCommit {
		d.ConfigState = st.Config
		d.CredentialState = credentialStateOf(st)
		d.CredentialRecovery = credentialRecoveryFor(st, server)
	}
	d.ConfigRecovery = st.ConfigRecovery
	// The cluster token is revoked by the caller, with the login credential
	// as bearer, before this call: its fate arrives complete.
	d.ClusterToken = shownFate(st.ClusterToken)
	// The credential is revoked once: when it was already revoked, that
	// outcome is the one reported.
	var dClean clierr.RevokeOutcome
	if st.CredentialCleanup != nil {
		dClean = *st.CredentialCleanup
	} else {
		dClean = cred.Revoke()
	}
	session, derived := tokenFatesFrom(cred, dClean)
	d.SessionToken, d.DerivedToken = shownFate(session), shownFate(derived)
	persisted := d.CredentialState == clierr.CredentialCommitted ||
		d.CredentialState == clierr.CredentialHelperNonAtomic ||
		d.CredentialState == clierr.CredentialCommittedUncompensatable
	again := loginAgain{command: st.Again, refused: st.NoLoginAgain}
	if !st.NoLoginAgain || !leavesNothing(d) {
		d.Recovery = recoveryText(d, server, persisted, again)
	}
	out := compose(ce, d)
	if h, ok := recoveryHint(d, server, persisted, again); ok {
		out = out.WithHintCommand(h)
	}
	if len(st.Warnings) > 0 {
		out = out.WithWarnings(st.Warnings...)
	}
	return out
}

// FailAcquire reports a failure that happened while the credential was
// still being acquired: the token fates are the ones acquisition recorded,
// and no persistence system was reached. The exec plugin's login reports
// with it; its error sets OutcomeUnknown when the create of the session token,
// or of the derived token, has an unknown result.
func FailAcquire(ae *AcquireError, server string) error {
	return failAcquire(ae, server, clierr.Command{})
}

// FailAcquireAgain is FailAcquire for a login whose recovery names again to
// log in again (LoginStates.Again); a zero again names the login of server.
// auth login reports with it: its error sets OutcomeUnknown when the
// session token or the derived token create has an unknown result.
func FailAcquireAgain(ae *AcquireError, server string, again clierr.Command) error {
	return failAcquire(ae, server, again)
}

// failAcquire is the error of FailAcquire and FailAcquireAgain.
func failAcquire(ae *AcquireError, server string, again clierr.Command) error {
	ce, pf := primaryOf(ae.Err)
	d := clierr.LoginFailureDetails{Primary: pf, Stage: clierr.StageAuthentication, OperationMarker: ae.Marker,
		SessionToken: shownFate(FateOf(ae.SessionTokenOutcome, ae.SessionTokenKind, ae.SessionTokenRef, !ae.SessionTokenUnmarked,
			ae.SessionCreatedAt, ae.SessionExpiresAt, ae.SessionTokenCleanup, ae.SessionTokenSearch)),
		DerivedToken: shownFate(FateOf(ae.DerivedCreateOutcome, clierr.TokenKindExt, ae.DerivedTokenRef, true,
			ae.DerivedCreatedAt, "", ae.DerivedTokenCleanup, nil)),
	}
	d.Recovery = recoveryText(d, server, false, loginAgain{command: again})
	if errors.Is(ae.Err, errCredentialForbidden) {
		d.Recovery = withTokenPermission(ae.SessionUserID, d.Recovery, server)
	}
	out := compose(ce, d)
	if h, ok := recoveryHint(d, server, false, loginAgain{command: again}); ok {
		out = out.WithHintCommand(h)
	}
	return out
}

// reLogin renders how to sign in again after this failure, and the command
// that does it. A plugin login entry has neither: auth login refuses the
// reserved namespace, so the kubectl command that drives the exec plugin is
// named in prose and no hint is offered.
func reLogin(server string) (text string, hint clierr.Command) {
	return reLoginWith(server, clierr.Command{})
}

// reLoginWith is reLogin with again, when it is set, as the login.
func reLoginWith(server string, again clierr.Command) (text string, hint clierr.Command) {
	if hasCommand(again) {
		return clierr.Text("log in again", clierr.Lead(" with: "), again), again
	}
	login, ok := config.LoginHintFor(server)
	if !ok {
		return "run the kubectl command again; the exec plugin logs in when token reuse is on", clierr.Command{}
	}
	return clierr.Text("log in again", clierr.Lead(" with: "), login), login
}

// ResidualRecovery renders the recovery for one token fate. A hint is
// returned only when the name is known and a credential the command can
// use was persisted; every other case is prose, and an unmarked token
// never mentions a marker.
func ResidualRecovery(f clierr.TokenFate, server, marker string, persisted bool) (text string, hint clierr.Command) {
	return residualRecovery(f, server, marker, persisted, loginAgain{})
}

// loginAgain is how a failed login's recovery logs in again: command is
// LoginStates.Again (zero for the login of the name), and refused is
// LoginStates.NoLoginAgain, a login the same rule refuses again, whose
// recovery names no login.
type loginAgain struct {
	command clierr.Command
	refused bool
}

// residualRecovery is ResidualRecovery with again as the login to log in
// again. For a login refused again, the token is revoked by its owner, the
// user the refused login signed in as, or by an administrator, from a login
// the recovery does not name.
func residualRecovery(f clierr.TokenFate, server, marker string, persisted bool, again loginAgain) (text string, hint clierr.Command) {
	if again.refused && !persisted {
		return refusedLoginRecovery(f, marker), clierr.Command{}
	}
	login, loginCommand := reLoginWith(server, again.command)
	switch {
	case f.Ref != nil && f.Ref.Kind == clierr.TokenKindV3:
		// The delete command is admin-only (Rancher grants a standard user no
		// rule on management.cattle.io tokens), so it is not valid verbatim
		// for every caller and no hint is offered.
		remedy := v3AdminRemedy(*f.Ref, f.ExpiresAt)
		if persisted {
			return remedy, clierr.Command{}
		}
		if !loginCommand.OK() {
			expiry := " expires"
			if f.ExpiresAt != "" {
				expiry += " at " + f.ExpiresAt
			}
			return clierr.NoteOnce(clierr.Text(fmt.Sprintf("no credential was stored; %s; %s%s; then an administrator can find it", login, f.Ref.String(), expiry),
				clierr.Lead(" with: "), clierr.NewCommand("get management-tokens"))), clierr.Command{}
		}
		return clierr.NoteOnce("no credential was stored; " + login + "; " + remedy), clierr.Command{}
	case f.Ref != nil:
		check := clierr.CheckToken(*f.Ref)
		if persisted {
			return clierr.ReadAndPreviewText("read "+f.Ref.String(), clierr.ReadWith, *f.Ref, f.ExpiresAt, ""), check
		}
		if !loginCommand.OK() {
			return clierr.NoteOnce(clierr.Text(fmt.Sprintf("no credential was stored; %s; then find %s", login, f.Ref.String()),
				clierr.Lead(" with: "), clierr.NewCommand("get tokens"))), clierr.Command{}
		}
		return clierr.NoteOnce(clierr.ReadAndPreviewText(fmt.Sprintf("no credential was stored; %s; then read %s", login, f.Ref.String()), clierr.ReadWith, *f.Ref, f.ExpiresAt, "")), clierr.Command{}
	case f.Marked:
		then, steps := markedTokenSteps(f, marker, "")
		if !persisted {
			return clierr.NoteOnce("no credential was stored; " + login + "; " + then + steps), clierr.Command{}
		}
		return steps, clierr.Command{}
	case f.Search != nil:
		// A SAML sign-in carries no description to mark, so only the provider
		// and the client-side window of the browser handoff are known. They
		// narrow the candidates; they cannot identify one token, and the text
		// says so rather than offering a command that would delete the wrong
		// one.
		return signInLeftover(f, "", marker), clierr.Command{}
	}
	return "", clierr.Command{}
}

// markedTokenSteps is how to find and revoke a marked token whose name is
// not known. A nameless marked token of known kind is listed in its
// collection; of unknown kind (a lost or unrecognizable login response) it
// may be in either, and both are named so the marker search cannot miss it.
// The management-token list and delete commands are an administrator's to
// run: Rancher grants a standard user no rule on management.cattle.io
// tokens. then is "then " when the steps start with a command a standard
// user runs. A profile, when given, is the placeholder of the profile every
// command runs with; the steps then start with a command for any kind, and
// the text before them says who logs in to that profile.
func markedTokenSteps(f clierr.TokenFate, marker string, profile clierr.CommandWord) (then, steps string) {
	extList, v3List := clierr.NewCommand("get tokens"), clierr.NewCommand("get management-tokens")
	if profile != "" {
		extList, v3List = extList.ProfilePlaceholder(profile), v3List.ProfilePlaceholder(profile)
	}
	carries := fmt.Sprintf("a leftover token created by this login carries %q in its description", "[op:"+marker+"]")
	switch {
	case f.Kind == clierr.TokenKindV3 && profile != "":
		return "then ", clierr.Text("list tokens", clierr.Lead(" with: "), v3List, "; "+carries+"; revoke it with the found name")
	case f.Kind == clierr.TokenKindV3:
		return "", clierr.Text("an administrator can list tokens", clierr.Lead(" with: "), v3List, "; "+carries+"; an administrator can revoke it with the found name")
	case f.Kind == "":
		return "then ", clierr.Text("list tokens", clierr.Lead(" with: "), extList, "; an administrator can also list management tokens", clierr.Lead(" with: "), v3List,
			"; "+carries+"; revoke it with the found name; an administrator can revoke one from the management-token list")
	}
	return "then ", clierr.Text("list tokens", clierr.Lead(" with: "), extList, "; "+carries+"; revoke it with the found name")
}

// refusedLoginRecovery is the recovery of a token that a login refused by a
// rule it meets again could not revoke: nothing was stored, and the token
// belongs to the user that login signed in as. A v3 token's delete is an
// administrator's; any other is run by the token's owner, from a profile of
// that user (the refusal names the login under another name), or by an
// administrator. No command in it is valid verbatim for every caller, and
// none is a hint. A login does not make its profile the default, and the
// default profile may be the refused one, of the other user: every command
// names the profile of that login, with the placeholder the refusal's own
// login under another name uses.
func refusedLoginRecovery(f clierr.TokenFate, marker string) string {
	const name = "<new-name>"
	profile := clierr.CommandWord(name)
	login := func(who string) string {
		return "log in to a profile as " + who + " (" + name + " stands for its name)"
	}
	owner := login("the token's owner or an administrator") + ", then "
	switch {
	case f.Ref != nil && f.Ref.Kind == clierr.TokenKindV3:
		expiry := " expires"
		if f.ExpiresAt != "" {
			expiry += " at " + f.ExpiresAt
		}
		return clierr.NoteOnce(clierr.Text(fmt.Sprintf("no credential was stored; %s%s; to delete it sooner, %s", f.Ref.String(), expiry, login("an administrator")),
			clierr.Lead(", then run: "), clierr.Revoke(*f.Ref).ProfilePlaceholder(profile)))
	case f.Ref != nil:
		return clierr.NoteOnce(clierr.ReadAndPreviewText(fmt.Sprintf("no credential was stored; %sread %s", owner, f.Ref.String()), clierr.ReadWith, *f.Ref, f.ExpiresAt, profile))
	case f.Marked:
		_, steps := markedTokenSteps(f, marker, profile)
		if f.Kind == clierr.TokenKindV3 {
			return clierr.NoteOnce("no credential was stored; " + login("an administrator") + ", then " + steps)
		}
		return clierr.NoteOnce("no credential was stored; " + owner + steps)
	case f.Search != nil:
		return signInLeftover(f, "", marker)
	}
	return ""
}

// cleanFate is true when a token's create is settled and nothing it created
// outlives this operation.
func cleanFate(f *clierr.TokenFate) bool {
	if f == nil {
		return true
	}
	switch f.Outcome {
	case clierr.CreateNotAttempted, clierr.CreateNotCreated:
		return true
	case clierr.CreateKnown:
		return f.Cleanup != nil && (f.Cleanup.Result == clierr.ResultRevoked || f.Cleanup.Result == clierr.ResultAlreadyGone)
	}
	return false
}

// leavesNothing reports whether a failed login left nothing for its recovery
// to name: every token it created is settled, and neither the credential
// store nor the config file holds anything of it.
func leavesNothing(d clierr.LoginFailureDetails) bool {
	for _, f := range fatesOf(d) {
		if !cleanFate(f) {
			return false
		}
	}
	return d.CredentialRecovery == nil && d.ConfigRecovery == nil
}

// recoveryText joins the recovery for every token this operation may have left
// behind with the local credential's recovery text and the own recovery text of
// the profile or kubectl login.
func recoveryText(d clierr.LoginFailureDetails, server string, persisted bool, again loginAgain) string {
	var parts []string
	for _, f := range fatesOf(d) {
		if cleanFate(f) {
			continue
		}
		if text, _ := residualRecovery(*f, server, d.OperationMarker, persisted, again); text != "" {
			parts = append(parts, text)
		}
	}
	if t := credentialRecoveryText(d.CredentialRecovery, server); t != "" {
		if profileUndone(d.ConfigState, again.command) {
			// A token's recovery above may already name the login: the
			// text names it once.
			if login, _ := reLoginWith(server, again.command); login != "" && strings.Contains(strings.Join(parts, "; "), login) {
				t += "; profile " + clierr.ShellQuote(server) + " was not created"
			} else {
				t = clierr.Text(t+"; profile "+clierr.ShellQuote(server)+" was not created", clierr.Lead("; log in again with: "), again.command)
			}
		}
		parts = append(parts, t)
	}
	if t := configRecoveryText(d.ConfigRecovery); t != "" {
		parts = append(parts, t)
	}
	if len(parts) == 0 {
		if again.refused {
			return ""
		}
		text, _ := reLoginWith(server, again.command)
		return text
	}
	return clierr.NoteOnce(strings.Join(parts, "; "))
}

// credentialRecoveryText states what the reached backend may hold; the
// command that clears it rides CredentialRecovery itself. An empty command
// means it was left out because a value in it cannot be printed, which the
// text says.
func credentialRecoveryText(cr *clierr.CredentialRecovery, server string) string {
	if cr == nil {
		return ""
	}
	text := credentialHoldText(cr, server)
	if cr.Command == "" {
		return clierr.WithLeftOutNote(text)
	}
	return text
}

// credentialHoldText is what the reached backend may hold.
func credentialHoldText(cr *clierr.CredentialRecovery, server string) string {
	switch {
	case cr.State == clierr.CredentialCompensationFailed:
		return fmt.Sprintf("the %s entry for %s may still have this login's token; restoring the earlier value failed (%s)",
			cr.Backend, server, cr.CompensationError)
	case cr.Backend == clierr.BackendExec:
		return fmt.Sprintf("the credential helper may have either this login's token or a credential from an earlier login for %s", server)
	case cr.Backend == clierr.BackendKeyring && cr.State == clierr.CredentialPossiblyCommitted:
		return fmt.Sprintf("the keychain item for %s may be this login's token, the earlier value, or another value; the CLI could not confirm which", server)
	case cr.Backend == clierr.BackendKeyring && cr.State == clierr.CredentialCommittedUncompensatable:
		return fmt.Sprintf("the keychain has this login's token for %s and the earlier item could not be read; it was not restored", server)
	}
	return fmt.Sprintf("the %s entry for %s has this login's token", cr.Backend, server)
}

// configRecoveryText names the profile or kubectl login that could not be
// restored; the command that removes it rides ConfigRecovery itself. An empty
// command means it was left out because the name cannot be printed, which the
// text says.
func configRecoveryText(cr *clierr.ConfigRecovery) string {
	if cr == nil {
		return ""
	}
	text := fmt.Sprintf("the %s could not be restored to its prior state", config.EntryLabel(cr.Entry))
	if cr.Command == "" {
		return clierr.WithLeftOutNote(text)
	}
	return text + "; remove it with: " + cr.Command
}

// recoveryHint offers a command only when running it is the right next
// step: the exact revoke when a name is known and a usable credential was
// persisted, a re-login when nothing was persisted and something may
// outlive this operation, unless the same login is refused again. Otherwise
// the primary keeps its own hint.
func recoveryHint(d clierr.LoginFailureDetails, server string, persisted bool, again loginAgain) (clierr.Command, bool) {
	unclean := false
	for _, f := range fatesOf(d) {
		if cleanFate(f) {
			continue
		}
		unclean = true
		if _, hint := residualRecovery(*f, server, d.OperationMarker, persisted, again); hasCommand(hint) {
			return hint, true
		}
	}
	if !persisted && unclean && !again.refused {
		_, hint := reLoginWith(server, again.command)
		return hint, hasCommand(hint)
	}
	return clierr.Command{}, false
}
