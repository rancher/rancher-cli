package clierr

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const (
	CodeNotLoggedIn                    = "NOT_LOGGED_IN"
	CodeNoDefaultProfile               = "NO_DEFAULT_PROFILE"
	CodeHelperCannotStore              = "HELPER_CANNOT_STORE"
	CodeHelperHasNoCredential          = "HELPER_HAS_NO_CREDENTIAL"
	CodeConfirmationRequired           = "CONFIRMATION_REQUIRED"
	CodeDryRunNotApplicable            = "DRY_RUN_NOT_APPLICABLE"
	CodeAmbiguousSelection             = "AMBIGUOUS_SELECTION"
	CodeConflict                       = "CONFLICT"
	CodeLockTimeout                    = "LOCK_TIMEOUT"
	CodeAuth                           = "AUTH"
	CodeCredentialReplaced             = "CREDENTIAL_REPLACED"
	CodeLoginIncomplete                = "LOGIN_INCOMPLETE"
	CodeCredentialTransitionIncomplete = "CREDENTIAL_TRANSITION_INCOMPLETE"
	CodeCredentialStoreUnavailable     = "CREDENTIAL_STORE_UNAVAILABLE"
	CodeConfigVersion                  = "CONFIG_VERSION"
	CodeNotFound                       = "NOT_FOUND"
	CodeRBAC                           = "RBAC"
	CodeValidation                     = "VALIDATION"
	CodeGeneric                        = "GENERIC"
	CodePrimeRequired                  = "PRIME_REQUIRED"
	CodeTLSTrust                       = "TLS_TRUST"
	CodeCapabilityUnsupported          = "CAPABILITY_UNSUPPORTED"
	CodeInterrupted                    = "INTERRUPTED"
)

// LearnMorePrimeURL is the one stable, product-owned destination a
// PRIME_REQUIRED hint points at. Product owns the redirect target; the CLI
// never embeds a campaign-specific link.
const LearnMorePrimeURL = "https://www.rancher.com/products/rancher-prime"

// TextDetails is the projection a details payload owes the default-format
// error text: the indented lines rendered after the message/hint/candidates
// block. A line holds the CLI's own text as labels and every string read from
// the payload as a value; the renderer shows each value the way IDText shows
// a user id, so a payload never escapes or filters a value itself.
// WithDetails accepts only a value implementing it, so an unprojected details
// type fails to compile rather than silently rendering nothing on the
// default format.
type TextDetails interface {
	TextDetails() []DetailLine
}

// PrimeRequiredDetails is PRIME_REQUIRED's structured details payload: the
// key of the capability and the server the check ran against, which gives an
// agent a fixed shape instead of prose to parse. Feature is the name of the v3
// Feature that the capability check read; for a command with an edition
// requirement it is a fixed key that the CLI does not read from the server.
type PrimeRequiredDetails struct {
	Feature string `json:"feature"`
	Server  string `json:"server"`
}

// TextDetails projects the checked feature and server onto one indented
// line.
func (d PrimeRequiredDetails) TextDetails() []DetailLine {
	return []DetailLine{Line(ValuePart("feature: ", d.Feature), ValuePart(" (checked against server ", d.Server), LabelPart(")"))}
}

// CapabilityUnsupportedDetails is CAPABILITY_UNSUPPORTED's structured
// details payload - the discovery-based detector key and the server the
// check ran against, mirroring PrimeRequiredDetails' shape for a
// non-Prime capability gate (the ext.cattle.io API-discovery tier).
type CapabilityUnsupportedDetails struct {
	Feature string `json:"feature"`
	Server  string `json:"server"`
}

// TextDetails projects the checked capability and server onto one indented
// line.
func (d CapabilityUnsupportedDetails) TextDetails() []DetailLine {
	return []DetailLine{Line(ValuePart("capability: ", d.Feature), ValuePart(" (checked against server ", d.Server), LabelPart(")"))}
}

// ConfigVersionDetails is CONFIG_VERSION's structured details payload: the
// file of the config directory, the version it holds and the version this
// build writes: an agent compares two integers instead of reading text.
// FoundVersion is null, and always present, for a file with no version.
type ConfigVersionDetails struct {
	File            string `json:"file"`
	FoundVersion    *int64 `json:"foundVersion"`
	ExpectedVersion int64  `json:"expectedVersion"`
}

// TextDetails projects the file and the two versions onto one indented
// line.
func (d ConfigVersionDetails) TextDetails() []DetailLine {
	expected := ValuePart("; this release writes ", strconv.FormatInt(d.ExpectedVersion, 10))
	if d.FoundVersion == nil {
		return []DetailLine{Line(ValuePart("file: ", d.File), LabelPart(" (no version"), expected, LabelPart(")"))}
	}
	return []DetailLine{Line(ValuePart("file: ", d.File), ValuePart(" (version ", strconv.FormatInt(*d.FoundVersion, 10)),
		expected, LabelPart(")"))}
}

// CommittedContextDetails is the details payload for a non-retryable error
// surfaced AFTER a mutation has already committed on the server: a
// post-commit render failure on a Delivery: DeliveryOnceOnly command, a
// missing/malformed delivered value, or a wait timeout. Naming the
// resource and a non-mutating recovery keeps every post-commit failure
// from reading as an invitation to blindly retry - retrying a committed
// create/add/rotate creates a second credential. PartialOutput is set only
// by the render-failure path, when the final stdout write may already have
// exposed part of the payload.
type CommittedContextDetails struct {
	Committed     bool   `json:"committed"`
	ResourceKind  string `json:"resourceKind"`
	ResourceName  string `json:"resourceName"`
	SecretName    string `json:"secretName,omitempty"`
	PartialOutput bool   `json:"partialOutput,omitempty"`
	Recovery      string `json:"recovery"`
}

// TextDetails projects the committed resource, an optional partial-output
// note, and the non-mutating recovery step onto indented lines. Retry
// guidance comes from the error's own Retryable/Recovery fields, never a
// generic line here - a blind "do not retry" would contradict a producer
// whose stated recovery is exactly a re-run.
func (d CommittedContextDetails) TextDetails() []DetailLine {
	lines := []DetailLine{
		Line(ValuePart("committed: ", d.ResourceKind), ValuePart(" ", d.ResourceName), LabelPart(" - the change may already be on the server")),
	}
	if d.PartialOutput {
		lines = append(lines, Line(LabelPart("partial output may already be on stdout")))
	}
	if d.Recovery != "" {
		lines = append(lines, Line(ValuePart("recover: ", d.Recovery)))
	}
	return lines
}

// MapText maps the one field that can hold a command, Recovery, which is
// prose that may name a command in one of its clauses. The resource kind is
// the CLI's own word, and the resource and secret names are the user's or the
// server's text, which never become a command.
func (d CommittedContextDetails) MapText(f func(string) string) TextDetails {
	d.Recovery = f(d.Recovery)
	return d
}

// exitCodes maps a code to its process exit status.
var exitCodes = map[string]int{
	CodeValidation:           2,
	CodeConfirmationRequired: 2,
	CodeDryRunNotApplicable:  2,
	CodeAmbiguousSelection:   2,
	CodeNotLoggedIn:          2,
	CodeNoDefaultProfile:     2,
	// The fix of either is a change of the command line or of the
	// credential helper's state, never a sign-in.
	CodeHelperCannotStore:     2,
	CodeHelperHasNoCredential: 2,
	CodeAuth:                  3,
	// The stored credential is unusable for the same reason an AUTH failure
	// is: the command cannot authenticate as who it was asked to be.
	CodeCredentialReplaced: 3,
	CodeLoginIncomplete:    3,
	// A store change that did not finish leaves credentials where the
	// directory no longer says they are: the same "cannot authenticate as
	// who it was asked to be" class, and retryable once the backend the
	// remaining work needs is reachable.
	CodeCredentialTransitionIncomplete: 3,
	CodeNotFound:                       4,
	CodeConflict:                       5,
	CodeRBAC:                           6,
	// 7 is not an error exit: `skill status` claims it as a success status
	// (drift detected), and SuccessExitCodes must stay disjoint from this map.
	CodeLockTimeout:           8,
	CodePrimeRequired:         9,
	CodeTLSTrust:              10,
	CodeCapabilityUnsupported: 11,
	// 12 and 13 are `access can`'s success statuses (denied, unknown), so
	// the next error exit is 14.
	CodeCredentialStoreUnavailable: 14,
	// A file of the config directory written by another version of rancher:
	// no flag, login or retry of this version changes it, and exit 3 would
	// send a script to a login.
	CodeConfigVersion: 15,
	// 128 plus SIGINT's number, the shell convention for a process ended
	// by an interrupt. INTERRUPTED exits 130 for either signal the command
	// listens for; only the forced exit on a second signal carries that
	// signal's own number.
	CodeInterrupted: 130,
	CodeGeneric:     1,
}

// ShellQuote quotes s for a POSIX sh command line: wrapped in single quotes,
// with each embedded single quote closed, escaped, and reopened. It is for a
// value named in a sentence; a value in a printed command goes through the
// Command builder, which leaves out a command with a value it cannot print
// exactly. U+2063, the first character of the remedy marker, is removed from
// the value, so no name, URL or path can hold a marker; no other character is
// removed.
func ShellQuote(s string) string {
	s = withoutSeparator(s)
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellQuoteArgs writes the arguments of a command for a POSIX sh command
// line: the positional values, each quoted by ShellQuote, and the flags that
// follow them, which are complete text starting with a space ("" when there
// are none). When one value, as ShellQuote writes it and with the whitespace
// around it cut off, starts with "-", the flags come first and "--" ends them;
// every value is then read as an argument, because the command parser reads no
// flag after "--".
func shellQuoteArgs(flags string, values ...string) string {
	var sb strings.Builder
	dashed := false
	for _, v := range values {
		if strings.HasPrefix(strings.TrimSpace(withoutSeparator(v)), "-") {
			dashed = true
		}
	}
	if dashed {
		sb.WriteString(flags)
		sb.WriteString(" --")
	}
	for _, v := range values {
		sb.WriteString(" ")
		sb.WriteString(ShellQuote(v))
	}
	if !dashed {
		sb.WriteString(flags)
	}
	return sb.String()
}

// RedactURLUserinfo returns text with the user and password of a URL in it
// replaced by "<redacted>", so a message can name the URL the user typed
// without the password. It fails closed, whether or not the text is a
// well-formed URL: a password can hold "/", "?", "#", "@" or "://", and a
// URL typed without its scheme, or with one slash, has no "://".
//
// A text with no "@" is returned unchanged. Otherwise k is its last "@". When
// the text has a "://" before k and what precedes the first "://" is a URL
// scheme (a letter, then letters, digits, "+", "-" or "."), the part between
// that "://" and k is replaced and the scheme is kept: "https://u:p@host"
// becomes "https://<redacted>@host". In every other case the part from the
// start of the text to k is replaced: "u:p@host", "//u:p@host",
// "https:/u:p@host" and "u:pa://ss@host" become "<redacted>@host".
//
// The argument is the URL value as typed, never a whole message: in "invalid
// server URL: https://u:p@h" what precedes the first "://" is not a scheme,
// and the rule would replace the words of the message too. A caller builds
// the message around the redacted URL.
//
// The cost is over-redaction. A plain text that holds an "@" loses what
// precedes it, and an "@" in a path or query redacts the host and path before
// it: "https://host/a@b" becomes "https://<redacted>@b". A text with "://"
// twice is cut at the first one when that comes before k, so a second URL
// before k is replaced too and one after k is kept.
func RedactURLUserinfo(text string) string {
	k := strings.LastIndex(text, "@")
	if k < 0 {
		return text
	}
	if j := strings.Index(text, "://"); j >= 0 && j+len("://") <= k && isURLScheme(text[:j]) {
		return text[:j+len("://")] + "<redacted>" + text[k:]
	}
	return "<redacted>" + text[k:]
}

// isURLScheme reports whether s is a URL scheme: a letter, then letters,
// digits, "+", "-" or ".".
func isURLScheme(s string) bool {
	for i, r := range s {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		digit := r >= '0' && r <= '9'
		if i == 0 && !letter {
			return false
		}
		if !letter && !digit && r != '+' && r != '-' && r != '.' {
			return false
		}
	}
	return s != ""
}

// Candidate is a selectable option returned with AMBIGUOUS_SELECTION,
// and with NOT_FOUND when the command holds the list.
type Candidate struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Error is the structured CLI error emitted in the error envelope.
type Error struct {
	Code       string      `json:"code"`
	Message    string      `json:"message"`
	Hint       string      `json:"hint,omitempty"`
	Candidates []Candidate `json:"candidates,omitempty"`
	// CandidatesTotal is the size of the full list Candidates was cut from.
	// It is set only when the cut dropped entries; absent means Candidates
	// is the full list.
	CandidatesTotal int  `json:"candidatesTotal,omitempty"`
	Retryable       bool `json:"retryable"`
	// Details carries an optional command-specific structured payload
	// (e.g. revoke's partial-failure split). Shape is owned by the
	// producing command; consumers decode by command context.
	Details any `json:"details,omitempty"`
	// OutcomeUnknown is true on the error of a write whose request was sent
	// and whose result the CLI does not know: the server did not say whether
	// it applied the change. Such an error is never retryable: running the
	// command again can apply the change a second time, and WithRetryable
	// leaves Retryable false.
	OutcomeUnknown bool  `json:"outcomeUnknown,omitempty"`
	class          Class // not serialized; the exec plugin's class of the refusal
	// localProxyRefused is not serialized; LocalProxyRefused reads it.
	localProxyRefused bool
	cause             error    // not serialized; enables errors.Is/As chaining
	warnings          []string // not serialized directly; rides the envelope's top-level "warnings", never data.error
}

func New(code, message string) *Error { return &Error{Code: code, Message: message} }

// Error is the message on one line: a line break is written as "; ".
func (e *Error) Error() string { return FlattenBreak(e.Message) }
func (e *Error) Unwrap() error { return e.cause }

// ExitCode returns the process exit status for this error's code.
func (e *Error) ExitCode() int { return ExitCode(e.Code) }

// ExitCode returns the process exit status for code; unknown codes exit 1.
func ExitCode(code string) int {
	if c, ok := exitCodes[code]; ok {
		return c
	}
	return 1
}

// CodeExits returns a copy of the full code→exit mapping (for the schema
// manifest's exitCodes field).
func CodeExits() map[string]int {
	out := make(map[string]int, len(exitCodes))
	maps.Copy(out, exitCodes)
	return out
}

func (e *Error) WithHint(h string) *Error { e.Hint = h; return e }

// WithMessage returns a copy of e with msg as its message; every other
// field (code, hint, cause, retryable, OutcomeUnknown, candidates and their
// total, details, warnings) carries over. A caller amending the text cannot
// silently drop the rest.
func (e *Error) WithMessage(msg string) *Error {
	c := *e
	c.Message = msg
	// The struct copy above aliases e's warnings backing array; clone it so
	// a later WithWarnings append on c (or e) can never overwrite the
	// other's slice.
	c.warnings = slices.Clone(e.warnings)
	return &c
}

func (e *Error) WithCause(err error) *Error { e.cause = err; return e }

// WithRetryable sets whether the error is worth retrying. An error with
// OutcomeUnknown stays not retryable whatever b is: running the command
// again can apply the change a second time.
func (e *Error) WithRetryable(b bool) *Error { e.Retryable = b && !e.OutcomeUnknown; return e }

// WithCandidates sets the candidates to c as the full list: it clears any
// total an earlier WithCandidatesCut set.
func (e *Error) WithCandidates(c []Candidate) *Error {
	e.Candidates = c
	e.CandidatesTotal = 0
	return e
}

// CandidateLimit is how many candidates an error lists. A longer list is cut
// to this many and the size of the full list goes in CandidatesTotal; past a
// screenful the list stops helping.
const CandidateLimit = 10

// WithCandidatesMatchesFirst sets the candidates to the first CandidateLimit
// entries of full, and records the size of full when it is longer. The entries
// whose id or name contains typed, whatever the case, come first and the others
// after them, each part in the order of the ids; an empty typed matches every
// entry. An error whose list is one the server returns, a NOT_FOUND or the
// VALIDATION error of --project without --cluster, uses it: the server's order
// is not stable, and the list says how much it left out.
func (e *Error) WithCandidatesMatchesFirst(full []Candidate, typed string) *Error {
	needle := strings.ToLower(typed)
	var matches, others []Candidate
	for _, c := range full {
		if strings.Contains(strings.ToLower(c.ID+" "+c.Name), needle) {
			matches = append(matches, c)
		} else {
			others = append(others, c)
		}
	}
	byID := func(a, b Candidate) int { return strings.Compare(a.ID, b.ID) }
	slices.SortStableFunc(matches, byID)
	slices.SortStableFunc(others, byID)
	return e.WithCandidatesCut(append(matches, others...), CandidateLimit)
}

// WithCandidatesOf sets the candidates and their total to those of from. An
// error that replaces another error uses it to keep the other's cut list and
// its total.
func (e *Error) WithCandidatesOf(from *Error) *Error {
	e.Candidates = from.Candidates
	e.CandidatesTotal = from.CandidatesTotal
	return e
}

// WithCandidatesCut sets the candidates to the first limit entries of full.
// When full is longer than limit it also sets CandidatesTotal to len(full);
// otherwise the total is cleared. A negative limit counts as 0. The
// candidates have no spare capacity, so appending to them never writes into
// full.
func (e *Error) WithCandidatesCut(full []Candidate, limit int) *Error {
	limit = max(limit, 0)
	e.Candidates = slices.Clip(full[:min(len(full), limit)])
	e.CandidatesTotal = 0
	if len(full) > limit {
		e.CandidatesTotal = len(full)
	}
	return e
}

// WithDetails attaches d as the error's structured details payload: d must
// implement TextDetails, so a details type with no reviewed default-format
// projection fails to compile rather than shipping silent on stderr. The
// full value still marshals into the envelope unchanged for -o json/-o yaml.
func (e *Error) WithDetails(d TextDetails) *Error { e.Details = d; return e }

// WithWarnings appends w to the error's warning ride: advisories that belong
// on the same channel as a success result's Warnings, but attached to a
// command that ultimately failed. The field is never serialized as part of
// the Error value itself (it carries no json tag and the field is
// unexported) - a renderer reads it through Warnings() and places it at the
// envelope's top level or as "# warning:" stderr lines, never under
// data.error, so a warning cannot print twice.
func (e *Error) WithWarnings(w ...string) *Error {
	e.warnings = append(e.warnings, w...)
	return e
}

// Warnings returns a copy of the error's warning ride, in the order they
// were added.
func (e *Error) Warnings() []string {
	return slices.Clone(e.warnings)
}

// Retryable builds a new Error with the given code and message with Retryable
// set to true. It is shorthand for New(code, message).WithRetryable(true).
func Retryable(code, message string) *Error { return New(code, message).WithRetryable(true) }

// AllCodes lists every stable error code (for the schema manifest).
func AllCodes() []string {
	return []string{
		CodeNotLoggedIn, CodeNoDefaultProfile, CodeHelperCannotStore, CodeHelperHasNoCredential,
		CodeConfirmationRequired, CodeDryRunNotApplicable,
		CodeAmbiguousSelection, CodeConflict, CodeLockTimeout,
		CodeAuth, CodeCredentialReplaced, CodeLoginIncomplete,
		CodeCredentialTransitionIncomplete, CodeCredentialStoreUnavailable, CodeConfigVersion,
		CodeNotFound, CodeRBAC, CodeValidation, CodePrimeRequired, CodeTLSTrust,
		CodeCapabilityUnsupported, CodeInterrupted, CodeGeneric,
	}
}

// CodeInfo describes one stable error code: the code, the process exit
// status it maps to, and what a caller may read into it. Retryability is a
// property of each error, not of its code, and travels in the envelope.
type CodeInfo struct {
	Code string `json:"code"`
	Exit int    `json:"exit"`
	Desc string `json:"desc"`
}

// codeDescs is the one place a code's meaning is written down. It covers
// exactly the codes AllCodes lists, which a test asserts, so the schema
// manifest and the reference can never carry a code without a meaning.
var codeDescs = map[string]string{
	CodeNotLoggedIn:                    "the config directory has no profile, or the selected profile has no stored credential and RANCHER_CLI_TOKEN is not set",
	CodeNoDefaultProfile:               "the config directory has profiles but no default profile, or its default names no profile, and the run named none with --profile or RANCHER_CLI_PROFILE",
	CodeHelperCannotStore:              "a login signed in and the directory's credential helper responded that it cannot store a credential: nothing was stored and the token the login created was revoked; a login with --from-helper records the user of the credential the helper has instead",
	CodeHelperHasNoCredential:          "a login with --from-helper found no credential in the directory's credential helper for the profile at its server: the helper must have one, or create one; nothing was stored or recorded",
	CodeConfirmationRequired:           "the mutation was not applied because a required gate flag (--apply, --yes, --allow-deprecated) was missing; the message names the flags",
	CodeDryRunNotApplicable:            "--dry-run was given to a command that does not mutate",
	CodeAmbiguousSelection:             "more than one value matched and none was selected; the error lists the candidates the command has",
	CodeConflict:                       "a write collided with existing state: a resource changed on the server since it was read, a name already exists, a profile has a different CA saved for its server than the one --cacert names, the config directory changed while the command ran, or the server returned 409",
	CodeLockTimeout:                    "a config-directory lock was not released within the wait, usually because another rancher process is writing",
	CodeAuth:                           "authentication failed: the server rejected the credential (HTTP 401), Rancher refused the sign-in, the exchange with the identity provider failed or timed out, an environment URL was set without RANCHER_CLI_TOKEN, or the credential belongs to another Rancher user than the call names",
	CodeCredentialReplaced:             "the stored credential of a profile or kubectl login was replaced by another config directory that shares this one's identity, or by a login in progress",
	CodeLoginIncomplete:                "a login for a profile or kubectl login is in progress, or ended before it recorded its credential identity",
	CodeCredentialTransitionIncomplete: "a change of this directory's credential store has work left: the old copy of the credential it changed, or the store pin, is not settled yet; a second store change is refused until it is, and other commands proceed",
	CodeCredentialStoreUnavailable:     "the credential store this directory uses cannot be read or written right now: a locked keychain, a keychain prompt that was cancelled, a keychain that cannot be reached, or a credential helper that is missing, timed out or failed; the message gives the store, the name the credential is stored under when one credential failed, the cause as far as it is known, and the remedy",
	CodeConfigVersion:                  "a file of the config directory was written by another release of the CLI; details name the file (file), the version number it has (foundVersion, null when it has none) and the version number this release writes (expectedVersion), both integers; a file with no version number or a lower one was written by an earlier release, and the message gives the steps that remove the directory and log in again with this release; a higher one was written by a newer release, and the remedy is to run that newer release",
	CodeNotFound:                       "no such resource, profile, or name: the server returned 404 for an object or for an API through a downstream cluster, the config directory has no such profile, the config directory does not exist (for a command that only removes or changes what it has), or the name matched nothing in already-fetched data; when the command has the list of names it could have meant, the error lists them as candidates",
	CodeRBAC:                           "the server denied the request for lack of permission (HTTP 403, except a 403 from Kubernetes admission that the VALIDATION description lists, and a temporary 403 from Kubernetes admission (the server could not check the request yet), which is a retryable GENERIC; and for `create password-change-request` the 401 Rancher sends when you change another user's password without permission)",
	CodeValidation:                     "the request was refused before or by the server: a missing or invalid flag or argument, a mutation under read-only mode, a disabled feature, a config.yaml whose `version` is not an integer, an object the server refused (HTTP 400 or 422, or a 403 from Kubernetes admission: a ResourceQuota, a LimitRanger, PodSecurity, a namespace that is being deleted or may not be deleted, a ValidatingAdmissionPolicy, or a refusal by one of the ServiceAccount, Priority, RuntimeClass, PersistentVolumeClaimResize or CertificateSubjectRestriction admission plugins; for `app install`, `app upgrade` and `app uninstall`, also the 500 that Rancher returns when Kubernetes admission refuses the pod it runs Helm in), or, for `create password-change-request`, a missing or wrong current password that Rancher reports with a 500",
	CodeGeneric:                        "an error with no more specific code, including a server or transport failure",
	CodePrimeRequired:                  "the command requires Rancher Prime and the connected server does not have it",
	CodeTLSTrust:                       "the server's TLS certificate is not trusted and was not accepted",
	CodeCapabilityUnsupported:          "the workflow the command needs is not supported by the connected server or by this CLI",
	CodeInterrupted:                    "the command was ended by Ctrl-C or a termination signal",
}

// Codes lists every stable error code with its exit status and meaning, in
// AllCodes order; the schema manifest and the reference table both render
// this list.
func Codes() []CodeInfo {
	codes := AllCodes()
	out := make([]CodeInfo, 0, len(codes))
	for _, c := range codes {
		out = append(out, CodeInfo{Code: c, Exit: ExitCode(c), Desc: codeDescs[c]})
	}
	return out
}

// Interrupted is the error for a command the operator ended (Ctrl-C or a
// termination signal): not retryable as such, no hint, exit 130.
func Interrupted() *Error { return New(CodeInterrupted, "interrupted") }

// Wrap re-messages err for a caller adding command context: when err carries
// a structured *Error its classification (code, retryability, hint,
// candidates, details) survives with msg as the new message; otherwise a
// plain GENERIC error with msg is built, keeping err as the cause. Use it
// where a wrapper would otherwise flatten a classified error (e.g. a
// LOCK_TIMEOUT from a store) into the catch-all shape.
func Wrap(err error, msg string) *Error {
	if ce, ok := errors.AsType[*Error](err); ok {
		return ce.WithMessage(msg)
	}
	return New(CodeGeneric, msg).WithCause(err)
}

// AsNotFound returns err's *Error when err is a structured NOT_FOUND error,
// nil otherwise - for callers that also need the concrete error (message,
// hint) without a second chain walk.
func AsNotFound(err error) *Error {
	if ce, ok := errors.AsType[*Error](err); ok && ce.Code == CodeNotFound {
		return ce
	}
	return nil
}

// IsNotFound reports whether err is a structured NOT_FOUND error.
func IsNotFound(err error) bool { return AsNotFound(err) != nil }

// Classified reports whether e carries a specific classification beyond the
// mapErr catch-all default: a non-Generic code, a retry signal, or a
// caller-facing hint. The catch-all shape (CodeGeneric, Retryable false,
// Hint "") is indistinguishable from transport noise and must not pass through
// identity-critical guards unchanged.
func Classified(e *Error) bool {
	return e.Code != CodeGeneric || e.Retryable || e.Hint != ""
}
