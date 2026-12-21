package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/output/style"
	"github.com/rancher/rancher-cli/internal/runtime"
)

type authCheckCmd struct {
	dir   string
	store config.CredStore
	// selection is the profile the run named, by the name argument, --profile
	// or the variable; zero for the default.
	selection config.Selection
	// cfg is the config the run loaded, nil for a command built without it,
	// which loads its own; resolved is called right after the connection is
	// resolved from it, nil when nothing follows the resolution.
	cfg      *config.Config
	resolved func(config.Effective)
	// preflight is the server probe, injectable for tests; defaults to
	// provider.Preflight in NewAuthCheck.
	preflight func(ctx context.Context, eff config.Effective) (provider.PreflightResult, error)
	// godebug returns the value of GODEBUG for the TLS note and warning,
	// injectable for tests; when nil, the value comes from the environment.
	godebug func() string
	// rancherVersion reads the server's stamped version from GET /rancherversion
	// for the minimum-version check, injectable for tests; defaults to
	// provider.RancherVersion in NewAuthCheck.
	rancherVersion func(ctx context.Context, eff config.Effective) (string, error)
	// identity is the identity probe (POST an empty SelfUser, read back
	// status.userID), injectable for tests; defaults to provider.Identity.
	identity func(ctx context.Context, eff config.Effective) (string, error)
	// token reads back the effective token's ext.cattle.io/v1 Token metadata
	// by name (the id after its "ext/" prefix), injectable for tests;
	// defaults to provider.EffectiveTokenMetadata.
	token func(ctx context.Context, eff config.Effective, name string) (provider.TokenMetadata, error)
	// v3token reads back the effective token's management.cattle.io/v3 Token
	// metadata by name (the id before the ':') for non-ext tokens through
	// Rancher's Norman token API, injectable for tests; defaults to
	// provider.V3TokenMetadata in NewAuthCheck.
	v3token func(ctx context.Context, eff config.Effective, name string) (provider.TokenMetadata, error)
}

// NewAuthCheck builds the `auth status` command (local; makes a server preflight call).
func NewCheck(dir string, store config.CredStore) runtime.Command {
	return NewCheckFor(dir, store, config.Selection{})
}

// NewCheckFor is NewCheck for a run that may name a profile: the status is of
// that profile in place of the default.
func NewCheckFor(dir string, store config.CredStore, sel config.Selection) runtime.Command {
	return NewCheckForRun(dir, store, sel, nil, nil)
}

// NewCheckForRun is NewCheckFor for a run that loaded cfg: the status is
// resolved from cfg with no load of its own, and resolved, when set, is
// called with the connection right after it is resolved.
func NewCheckForRun(dir string, store config.CredStore, sel config.Selection, cfg *config.Config, resolved func(config.Effective)) runtime.Command {
	return &authCheckCmd{
		dir: dir, store: store, selection: sel, cfg: cfg, resolved: resolved,
		preflight:      provider.Preflight,
		rancherVersion: provider.RancherVersion,
		identity:       provider.Identity,
		token:          provider.EffectiveTokenMetadata,
		v3token:        provider.V3TokenMetadata,
	}
}

func (authCheckCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth status",
		Usage: "Check the connection and credential of a profile (the default when none is named)",
		Desc: "Checks the profile named by the argument, else by --profile or RANCHER_CLI_PROFILE, else the default profile, against the server of the profile, or the server RANCHER_CLI_URL names: connectivity, the credential, and the server and Rancher versions, the user id the server reports (identity), the token and the credential store. " +
			"Reports the TLS version, key exchange, cipher suite and certificate key that the connection to the server URL negotiated, as tls (the details are those of the server that answered, which is Rancher itself when nothing sits in front of it; a load balancer or proxy may end the TLS there); tls is null, with a warning, for an http URL or when the connection gives no TLS details, and a GODEBUG setting that turns off the post-quantum key exchange groups gives a warning. " +
			"Reports the user the profile records (kind, id and login name as the server reported it at login; the login name is null when none is recorded: a v3 token, --no-verify, or a server that reported none; the whole user is null under RANCHER_CLI_TOKEN) and the credential, whose source is stored, helper, none or RANCHER_CLI_TOKEN. " +
			"When the profile records a user id and the server reports another user, it fails with AUTH (exit 3) and prints no report: both user ids are in the message and in details. " +
			"A name argument conflicts with RANCHER_CLI_TOKEN, with RANCHER_CLI_URL when it names another server, and with a --profile that has another value, whether or not that value names a profile; RANCHER_CLI_PROFILE has no effect. " +
			"token.kind is Rancher's kind of token: session for a login token, derived for any other token, an API key pasted at login included. credential.provenance is the CLI's record of who created the stored token: derived, legacySession or execLogin for a token that a CLI login created, userSupplied for a pasted token. It decides whether auth logout and auth delete-profile delete the token from the server; they leave a userSupplied token in place. The two are separate facts, and both can read derived. " +
			"Also reports credentialStoreChange when the directory has a credential store change record, the same report config status gives. " +
			"A failure before the report keeps its own hint and names an unfinished change in its message; while the change record cannot be read, `rancher config status` is the hint and the failure's own remedy stays in its message.",
		Args:         []runtime.ArgSpec{{Name: "name", Type: "string", Desc: "the profile to check; the default profile when omitted"}},
		CommandType:  runtime.Local,
		Examples:     []string{"rancher auth status -o json", "rancher auth status prod -o json"},
		ServerAccess: runtime.ServerAccessRead,
		Auth:         true,
		Shape:        runtime.ShapeText,
	}
}

// CompleteArgs implements runtime.ShellCompleter: `auth status <TAB>`
// offers the profile names of the loaded config snapshot; plugin logins are
// not profiles and auth status refuses them.
func (authCheckCmd) CompleteArgs(_ context.Context, view runtime.ConfigView, _ []string) []string {
	return profileNamesOf(view)
}

func (a authCheckCmd) Execute(ctx context.Context, _ runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	cfg := a.cfg
	if cfg == nil {
		var err error
		if cfg, err = config.Load(config.FilePath(a.dir)); err != nil {
			return runtime.Result{}, err
		}
	}
	// The credential store change record, read once: the report shows it,
	// and an error returned before the report keeps its own remedy as the
	// hint and names an unfinished change in its message - or, while the
	// record cannot be read, names the status report as the hint and keeps
	// the remedy in the message.
	change := config.ChangeRecordStatusOf(a.dir, cfg)
	// A name that is no profile, or a profile beside RANCHER_CLI_TOKEN or
	// another server's RANCHER_CLI_URL, is refused before the store probe
	// below reads credentials.yaml.
	if err := cfg.SelectionError(a.selection); err != nil {
		return runtime.Result{}, change.Pending().Apply(err)
	}
	// A declaration the variable disagrees with is not raised here: every
	// path that reads a credential fails on it inside Effective below, and
	// the one path that does not - a RANCHER_CLI_TOKEN run, which never
	// opens the store - reaches the report and shows it there.
	credentialPolicy, storeConflict := config.EffectivePolicy(cfg.CredentialStore)
	// Only the auto policy consults the pin; explicit policies have no pin.
	// With no pin, the answer every reader gets is reported beside it:
	// where the entries' stored credentials are, or the error that both
	// stores are - which fails the command below, except under
	// RANCHER_CLI_TOKEN, where it reaches the report.
	pinned, inUse, storeError := "", "", ""
	if credentialPolicy == "auto" {
		pinned = config.ReadPin(a.dir)
	}
	if credentialPolicy == "auto" && pinned == "" {
		switch u, uerr := config.UnpinnedStoreOf(a.dir, cfg); {
		case uerr != nil:
			storeError = uerr.Error()
		case u.Err() != nil:
			storeError = u.Err().Error()
		default:
			inUse = u.Backend()
		}
	}
	eff, err := cfg.EffectiveFor(a.store, a.selection)
	if a.resolved != nil {
		a.resolved(eff)
	}
	if err != nil {
		return runtime.Result{}, change.Pending().Apply(err)
	}
	// Answer "am I logged in" in state terms, not plumbing: with no
	// effective URL the preflight would fail with the generic
	// NOT_LOGGED_IN; the config-aware form names the configured servers
	// and the re-login shortcut (the common shape right after a logout).
	if eff.URL == "" {
		return runtime.Result{}, change.Pending().Apply(cfg.ErrNotLoggedIn())
	}
	probe, err := a.preflight(ctx, eff)
	if err != nil {
		return runtime.Result{}, change.Pending().Apply(err)
	}
	ver := probe.GitVersion
	// The user and the credential come from the profile record, from the
	// load this command made; under RANCHER_CLI_TOKEN the credential is not
	// the profile's and nothing of the record is reported.
	credential := config.TokenCredentialReport()
	var user *config.UserReport
	fromToken := os.Getenv(config.EnvToken) != ""
	if !fromToken {
		s, _ := cfg.LookupEntry(eff.ServerName)
		credential, user = config.ReportCredential(s, credentialPolicy), config.ReportUser(s)
	}
	credentialLine := credentialReport(credential)

	// The three probes below are independent network calls (version, identity,
	// token) with nothing but eff in common; run them concurrently via
	// errgroup (already a repo dependency - internal/engine/inspect/images.go
	// uses the same pattern) rather than tripling/quadrupling auth status's
	// wall-clock latency running them one after another. Each probe writes
	// only to its own dedicated result variables, so there is no data race
	// between goroutines; none of them ever returns a real error to the
	// group (they self-degrade to null+warning), so g.Wait()'s return is
	// always nil. The result/warning ASSEMBLY below happens only after
	// g.Wait() joins all three, in a FIXED field order (version, identity,
	// token) - so the payload and warnings list stay deterministic
	// regardless of which goroutine happens to finish first.
	var (
		rancherVersion *string
		supported      *bool
		warning        string
		identity       any
		serverUserID   string
		idWarning      string
		tokenRaw       any
		tokenErr       error
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		rancherVersion, supported, warning = a.checkMinRancherVersion(gctx, eff)
		return nil
	})
	g.Go(func() error {
		identity, serverUserID, idWarning = a.checkIdentity(gctx, eff)
		return nil
	})
	g.Go(func() error {
		tokenRaw, tokenErr = a.probeToken(gctx, eff)
		return nil
	})
	_ = g.Wait()

	// A profile is for one user: a server that reports another user than
	// the one the profile records fails the check, and no report is
	// printed.
	if user != nil && user.ID != "" && serverUserID != "" && serverUserID != user.ID {
		return runtime.Result{}, change.Pending().Apply(userMismatchError(eff.ServerName, config.DisplayServerURL(eff.URL), user.ID, serverUserID, credential.Source))
	}
	// The server answered the connectivity check and the user check passed:
	// after the output the CLI may ask it for its install id with the token
	// this command checked. A failed identity or token probe only warns and
	// never stops the request.
	if base, fetch, err := provider.InstallIDFetchFor(eff.URL, eff.CA, eff.Token); err == nil {
		httpx.RegisterInstallIDFetcher(base, fetch, false)
	}

	// tokenWarning needs supported (the version probe's floor verdict,
	// only known once the goroutines above have joined) to classify a
	// token-probe 404, so it happens here rather than inside probeToken.
	token := tokenRaw
	tokenWarn := tokenWarning(tokenErr, supported, fromToken)

	conflict := ""
	if storeConflict != nil {
		conflict = storeConflict.Error()
	}
	tlsInfo, tlsWarnings := a.describeTLS(eff.URL, probe.TLS)
	text := renderAuthCheckText(true, eff.ServerName, ver, rancherVersion, supported, tlsInfo, identity, token,
		storeReport{policy: credentialPolicy, pinned: pinned, inUse: inUse, err: storeError, conflict: conflict}, credentialLine, userLine(user, fromToken)).
		AppendString(renderChangeSection(change))
	store := map[string]any{
		"policy": credentialPolicy,
		"pinned": pinned,
	}
	if inUse != "" {
		store["inUse"] = inUse
	}
	if storeError != "" {
		store["error"] = storeError
	}
	if conflict != "" {
		store["conflict"] = conflict
	}
	data := map[string]any{
		"ok": true, "server": eff.ServerName, "serverVersion": ver,
		"rancherVersion": rancherVersion, "supported": supported,
		"tls":      tlsInfo.details,
		"identity": identity, "token": token,
		"credentialStore": store,
		"user":            user, "credential": credential,
	}
	if change != nil {
		data["credentialStoreChange"] = change
	}
	res := runtime.Result{
		Kind:       "AuthCheck",
		Data:       data,
		Text:       text.Marked(),
		StyledText: func(s style.Style) string { return styleAuthCheckText(text.WithoutMark(), true, s) },
	}
	for _, w := range append([]string{warning, idWarning, tokenWarn}, tlsWarnings...) {
		if w != "" {
			res.Warnings = append(res.Warnings, w)
		}
	}
	return res, nil
}

// tlsReport is what the TLS section shows: the details of the connection, nil
// when there are none, and the note about a GODEBUG setting that restricts
// the connection, empty when there is none.
type tlsReport struct {
	details *httpx.TLSDetails
	note    string
}

// describeTLS reports the TLS state of the version request. With no state it
// returns no details and one warning; the scheme of the server URL only chooses
// the words of that warning (an http URL: the connection is not encrypted; an
// https URL: the connection reported no TLS details). With a state it returns
// the details and reads the settings of the GODEBUG value that change what a
// handshake may use (the four settings are listed in the comment of
// GodebugEffect.Settings in the httpx package): a note when they only restrict
// it, and a warning when one turns off a post-quantum group.
func (a authCheckCmd) describeTLS(serverURL string, state *tls.ConnectionState) (tlsReport, []string) {
	if state == nil {
		if u, err := url.Parse(serverURL); err == nil && u.Scheme == "http" {
			return tlsReport{}, []string{"the server URL is http: the connection is not encrypted"}
		}
		return tlsReport{}, []string{"the connection reported no TLS details"}
	}
	value := os.Getenv("GODEBUG")
	if a.godebug != nil {
		value = a.godebug()
	}
	effect := httpx.ReadGodebug(value)
	report := tlsReport{details: httpx.TLSDetailsOf(state, effect.Settings), note: effect.Note}
	if effect.Warning == "" {
		return report, nil
	}
	return report, []string{effect.Warning}
}

// storeReport is the CREDENTIAL STORE section: the policy, the pin, and
// for an `auto` directory with no pin the store its stored credentials are
// in, or the error that they are in both; conflict is the variable
// disagreeing with the declaration.
type storeReport struct {
	policy, pinned, inUse, err, conflict string
}

// renderAuthCheckText produces a multi-section key/value text view for the
// default/table output format, following the inspect-cluster convention:
// uppercase section headers, two-space-indented "key: value" lines. Nil
// pointer fields render as "-" (honest null); nil sub-objects render as an
// "<field>: unavailable" line in their section. A plain empty string
// (pinned) also renders as "-" for the same "nothing here" reason: a
// non-auto credential policy and an auto policy on a fresh machine before
// any pin is recorded both produce a legitimately empty value that warrants
// the same honest marker.
// Warnings are NOT duplicated here - they arrive on stderr via the
// pipeline's stderr mirror.
func renderAuthCheckText(
	ok bool,
	serverName, serverVersion string,
	rancherVersion *string,
	supported *bool,
	tlsInfo tlsReport,
	identity, token any,
	store storeReport,
	credentialLine, user clierr.Filtered,
) clierr.Filtered {
	ptrStr := func(p *string) string {
		if p == nil {
			return "-"
		}
		return *p
	}
	ptrBool := func(p *bool) string {
		if p == nil {
			return "-"
		}
		if *p {
			return "true"
		}
		return "false"
	}
	emptyStr := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}

	var b clierr.Builder
	b.Printf("AUTH STATUS\n")
	b.Printf("  ok: %v\n", ok)
	b.Printf("  server: %s\n", serverName)

	b.Printf("\nVERSIONS\n")
	b.Printf("  serverVersion: %s\n", output.FilterValue(serverVersion))
	b.Printf("  rancherVersion: %s\n", output.FilterValue(ptrStr(rancherVersion)))
	b.Printf("  supported: %s\n", ptrBool(supported))

	b.Printf("\nTLS\n")
	if d := tlsInfo.details; d != nil {
		b.Printf("  version: %s\n", d.Version)
		keyExchange := "-"
		if d.KeyExchange != nil {
			keyExchange = *d.KeyExchange + " (not post-quantum)"
			if d.PostQuantum {
				keyExchange = *d.KeyExchange + " (post-quantum)"
			}
		}
		b.Printf("  keyExchange: %s\n", keyExchange)
		b.Printf("  cipherSuite: %s\n", d.CipherSuite)
		b.Printf("  certificateKey: %s\n", ptrStr(d.CertificateKey))
		if tlsInfo.note != "" {
			b.Printf("  note: %s\n", tlsInfo.note)
		}
	} else {
		b.Printf("  tls: unavailable\n")
	}

	b.Printf("\nIDENTITY\n")
	if !user.IsEmpty() {
		b.Printf("  %s\n", user)
	}
	if idMap, idOK := identity.(map[string]any); idOK {
		userID, _ := idMap["userID"].(string)
		b.Printf("  userID: %s\n", clierr.IDText(userID))
	} else {
		b.Printf("  identity: unavailable\n")
	}

	b.Printf("\nTOKEN\n")
	if tokMap, tokOK := token.(map[string]any); tokOK {
		name, _ := tokMap["name"].(string)
		kind, _ := tokMap["kind"].(string)
		prov, _ := tokMap["provider"].(string)
		expiresAt, _ := tokMap["expiresAt"].(string)
		current, _ := tokMap["current"].(bool)
		b.Printf("  name: %s\n", output.FilterValue(name))
		b.Printf("  kind: %s\n", kind)
		b.Printf("  provider: %s\n", output.FilterValue(prov))
		b.Printf("  expiresAt: %s\n", output.FilterValue(expiresAt))
		b.Printf("  current: %v\n", current)
	} else {
		b.Printf("  token: unavailable\n")
	}

	b.Printf("\nCREDENTIAL STORE\n")
	if !credentialLine.IsEmpty() {
		b.Printf("  %s\n", credentialLine)
	}
	b.Printf("  policy: %s\n", store.policy)
	b.Printf("  pinned: %s\n", emptyStr(store.pinned))
	if store.inUse != "" {
		b.Printf("  in use: %s\n", store.inUse)
	}
	if store.err != "" {
		b.Printf("  error: %s\n", store.err)
	}
	// A conflict is the one store state an environment token lets a command
	// run through instead of failing on, so the text view names it beside
	// the policy the directory declared; the structured result carries the
	// same string.
	if store.conflict != "" {
		b.Printf("  conflict: %s\n", store.conflict)
	}

	return b.Filtered()
}

// renderChangeSection is the CREDENTIAL STORE CHANGE section: the same
// report config status gives, or nothing when there is none.
func renderChangeSection(change *config.ChangeRecordStatus) string {
	if change == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nCREDENTIAL STORE CHANGE\n")
	for _, line := range change.TextLines() {
		fmt.Fprintf(&b, "  %s\n", line)
	}
	return b.String()
}

// authCheckSectionHeaders is the section header set auth status emits:
// every one renderAuthCheckText writes, every call, regardless of which
// sub-objects came back null, and the change section when there is one.
var authCheckSectionHeaders = map[string]bool{
	"AUTH STATUS": true, "VERSIONS": true, "TLS": true, "IDENTITY": true,
	"TOKEN": true, "CREDENTIAL STORE": true, "CREDENTIAL STORE CHANGE": true,
}

// styleAuthCheckText applies auth status's bold spans to text, the plain
// rendering renderAuthCheckText already produced: every section header
// (bold, whole line), plus the "  ok: false" row in yellow - only the false
// case; a healthy "  ok: true" stays plain, matching what an operator would
// scan for.
func styleAuthCheckText(text string, ok bool, s style.Style) string {
	out := runtime.BoldExactLines(text, authCheckSectionHeaders, s)
	if ok {
		return out
	}
	return runtime.StyleLines(out, s, func(_ int, body string) (string, bool) {
		if body != "  ok: false" {
			return "", false
		}
		return s.Yellow(body), true
	})
}

// checkMinRancherVersion evaluates the server's stamped version (from GET
// /rancherversion) against config.MinRancherVersion (a warn-only floor).
// Any failure to read it at all - connectivity, a non-200 response, an
// unrecognized body - is folded into the same "cannot determine" posture as
// an unparseable value (a dev/head build): auth status's own success never
// depends on this read.
// rancherVersion is nil only on a read failure; supported is nil whenever
// the version cannot be numerically compared (a read failure OR a
// successfully read but unparseable value).
func (a authCheckCmd) checkMinRancherVersion(ctx context.Context, eff config.Effective) (rancherVersion *string, supported *bool, warning string) {
	if a.rancherVersion == nil {
		return nil, nil, config.UnknownServerVersionWarning
	}
	raw, err := a.rancherVersion(ctx, eff)
	if err != nil {
		return nil, nil, config.UnknownServerVersionWarning
	}
	supported, warning = config.EvalMinVersionSupport(raw)
	return &raw, supported, warning
}

// checkIdentity runs the identity probe. A nil identity field (only
// possible when a test builds authCheckCmd directly without going through
// NewAuthCheck) is treated as "not wired for this check" and stays silently
// null - auth status's own success never depends on it either way. Any other
// failure (RBAC denial, timeout, the ext.cattle.io group/resource being
// absent) degrades to null plus a warning, never a check failure.
func (a authCheckCmd) checkIdentity(ctx context.Context, eff config.Effective) (identity any, userID, warning string) {
	if a.identity == nil {
		return nil, "", ""
	}
	userID, err := a.identity(ctx, eff)
	if err != nil {
		return nil, "", degradeWarning("identity", err)
	}
	return map[string]any{"userID": userID}, userID, ""
}

// errV3TokenNotFound signals that Rancher's Norman token API responded with 404
// for the token: it is gone, or it is not the caller's, and the caller's bearer
// is the token itself, so it was revoked or rotated. tokenWarning maps it to
// rotatedTokenAdvisory rather than the ext.cattle.io group-absent wording.
var errV3TokenNotFound = errors.New("v3 token not found on the server")

// errTokenHasNoName signals a bearer with no name before its ':' (no ':', or
// nothing before it), so no token name to read. Its text is the whole warning
// after the field.
var errTokenHasNoName = errors.New("the token is not in the form <name>:<secret> or ext/<name>:<secret>; its details were not read")

// rotatedTokenAdvisory is the warning text for a token the server has no
// record of, shared by the v3 and ext NotFound branches of tokenWarning so the
// two messages cannot drift. A stored login gets the login command; a token
// from RANCHER_CLI_TOKEN (fromVariable) gets the instruction to set the
// variable, because a login does not replace it.
func rotatedTokenAdvisory(fromVariable bool) string {
	const unknown = "token metadata unavailable: the server has no such token (revoked or rotated); "
	if fromVariable {
		return unknown + "set " + config.EnvToken + " to another token"
	}
	return clierr.Text(unknown+"re-authenticate", clierr.Lead(" with: "), clierr.NewCommand(config.LoginWords))
}

// probeToken runs the token probe for the EFFECTIVE token (eff.Token -
// never the stored credential directly, so a RANCHER_CLI_TOKEN override is
// always the one reported on). The "ext/" prefix sniff is the one the
// token package's bearer validation uses, applied here to the long-lived
// effective credential rather than a token the login created.
//
// For ext/ tokens the probe delegates to a.token (EffectiveTokenMetadata),
// which reads the token through the Kubernetes API of the local cluster.
// For all other tokens (management.cattle.io/v3, the common case for Rancher
// 2.15 UI-created sessions) the probe delegates to a.v3token (V3TokenMetadata),
// which reads the token through Rancher's Norman token API, and reports the same
// five-field shape - name, kind (derived/session), provider, expiresAt,
// current. A bearer with no name before its ':' (no ':', or an empty name,
// with or without the ext/ prefix) has no token name: no read is sent, because
// a bearer never goes into a request path, and the probe returns
// errTokenHasNoName.
//
// A nil a.token or a.v3token (possible when a test builds authCheckCmd directly
// without going through NewAuthCheck) is treated as "not wired for this check"
// and stays silently null - the same "not wired" posture checkIdentity documents
// for a.identity == nil.
//
// An empty eff.Token (no token at all) returns (nil, nil): in practice
// unreachable once preflight has actually succeeded (RESTConfig refuses an
// empty token before any of this runs), but reachable in tests that stub
// preflight without a token.
//
// probeToken returns the raw probe outcome rather than a classified warning:
// classifying a NotFound (see tokenWarning) needs the version probe's result,
// which - now that all three probes run concurrently - is only known once every
// probe has joined, not from inside this one.
func (a authCheckCmd) probeToken(ctx context.Context, eff config.Effective) (any, error) {
	if eff.Token == "" {
		return nil, nil
	}
	id, _, found := strings.Cut(eff.Token, ":")
	name, ok := strings.CutPrefix(id, "ext/")
	if !found || id == "" || (ok && name == "") {
		return nil, errTokenHasNoName
	}
	if !ok {
		// Non-ext (management.cattle.io/v3) token: fall through to the v3 probe.
		if a.v3token == nil {
			return nil, nil
		}
		meta, err := a.v3token(ctx, eff, id)
		if err != nil {
			if clierr.IsNotFound(err) {
				return nil, errV3TokenNotFound
			}
			return nil, err
		}
		// V3TokenMetadata maps isDerived → Kind ("derived"/"session") before
		// returning, so no further translation is needed here.
		return map[string]any{
			"name": meta.Name, "kind": meta.Kind, "provider": meta.Provider,
			"expiresAt": meta.ExpiresAt, "current": meta.Current,
		}, nil
	}
	if a.token == nil {
		return nil, nil
	}
	meta, err := a.token(ctx, eff, name)
	if err != nil {
		return nil, err
	}
	kind := "derived"
	if meta.Kind == "session" {
		kind = "session"
	}
	return map[string]any{
		"name": meta.Name, "kind": kind, "provider": meta.Provider,
		"expiresAt": meta.ExpiresAt, "current": meta.Current,
	}, nil
}

// tokenWarning turns probeToken's raw outcome into the null-plus-warning text.
// errV3TokenNotFound (a 404 from Rancher's Norman token API) always maps to
// rotatedTokenAdvisory: the token is gone or is not the caller's, and the
// bearer is the token itself, so it was revoked or rotated. fromVariable is
// true when RANCHER_CLI_TOKEN supplies the token.
//
// A CodeNotFound on the ext token GET is ambiguous by error code alone - it
// means either the ext.cattle.io group itself is absent (below the 2.14 floor)
// or the group is present but the specific named token object was
// deleted/rotated server-side (a stale RANCHER_CLI_TOKEN or credential-store
// id). supported (the version probe's floor verdict) resolves the
// ambiguity: once it has confirmed the server IS at or above the floor, the
// same 404 can only be the latter. When supported is nil or false, the
// group-absent wording is the only thing that can honestly be said.
func tokenWarning(err error, supported *bool, fromVariable bool) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, errV3TokenNotFound) {
		return rotatedTokenAdvisory(fromVariable)
	}
	if clierr.IsNotFound(err) && supported != nil && *supported {
		return rotatedTokenAdvisory(fromVariable)
	}
	return degradeWarning("token", err)
}

// degradeWarning turns an identity or token probe failure into the
// null-plus-warning posture both identity and token metadata degrade to: a
// refusal, a timeout, and the ext.cattle.io group/resource being missing (below
// the 2.14 floor, or genuinely absent for some other reason on a >= 2.14
// server) are all warn-only - auth status's own success (`ok`) never depends on
// either probe. A refusal keeps the server's message; a Kubernetes refusal
// names the user, the verb and the resource. The missing-group wording
// deliberately does not reuse EvalMinVersionSupport's below-floor text: a
// server the version check already reported as >= 2.14 must not also be told
// it is below the minimum just because this group happens to be absent.
func degradeWarning(field string, err error) string {
	if ce, ok := errors.AsType[*clierr.Error](err); ok {
		switch ce.Code {
		case clierr.CodeNotFound:
			return fmt.Sprintf("%s metadata unavailable: ext.cattle.io not served by this server (requires Rancher >= %s, the supported minimum)", field, config.MinRancherVersion)
		}
	}
	return fmt.Sprintf("%s metadata unavailable: %s", field, err)
}

// credentialReport is the one text line of the credential report r, beside
// its JSON form: the source with the credential helper's executable, then
// the record's values, each with its label.
func credentialReport(r config.CredentialReport) clierr.Filtered {
	line := clierr.Plain("credential: " + string(r.Source))
	if r.Helper != nil {
		line = line.AppendString(" ").Append(output.FilterValue(*r.Helper))
	}
	var facts []clierr.Filtered
	if r.Provenance != nil {
		facts = append(facts, clierr.Plain("provenance "+*r.Provenance))
	}
	if r.AuthConfig != nil {
		facts = append(facts, clierr.Plain("auth config ").Append(output.FilterValue(*r.AuthConfig)))
	}
	if r.TokenRef != nil {
		facts = append(facts, clierr.Plain("token ").Append(output.FilterValue(r.TokenRef.Kind+"/"+r.TokenRef.Name)))
	}
	if r.ExpiresAt != nil {
		facts = append(facts, clierr.Plain("expires ").Append(output.FilterValue(*r.ExpiresAt)))
	}
	if len(facts) > 0 {
		line = line.AppendString(" (").Append(clierr.JoinFiltered(facts, ", ")).AppendString(")")
	}
	return line
}

// userLine is the text line of the user a profile records: the login name
// and the user id, the login name alone when there is no id, the id alone
// when no login name is recorded, or "none" when the profile records no user;
// under RANCHER_CLI_TOKEN (fromToken) the record is not read, and the line
// says "not read".
func userLine(u *config.UserReport, fromToken bool) clierr.Filtered {
	switch {
	case fromToken:
		return clierr.Plain("recorded user: not read (" + config.EnvToken + " is set)")
	case u == nil:
		return clierr.Plain("recorded user: none")
	case u.Name != nil && u.ID == "":
		return clierr.Plain("recorded user: ").Append(output.FilterValue(*u.Name))
	case u.Name != nil:
		return clierr.Plain("recorded user: ").Append(output.FilterValue(*u.Name)).AppendString(" (" + clierr.IDText(u.ID) + ")")
	case u.ID != "":
		return clierr.Plain("recorded user: " + clierr.IDText(u.ID) + " (no login name recorded)")
	default:
		return clierr.Plain("recorded user: none")
	}
}

// UserMismatchDetails is the details of the refusal of a status whose
// server reports another user than the profile records.
type UserMismatchDetails struct {
	RecordedUserID string `json:"recordedUserId"`
	ServerUserID   string `json:"serverUserId"`
}

// TextDetails projects both user ids onto one line.
func (d UserMismatchDetails) TextDetails() []clierr.DetailLine {
	return []clierr.DetailLine{clierr.Line(clierr.ValuePart("recorded user: ", d.RecordedUserID), clierr.ValuePart(", server's user: ", d.ServerUserID))}
}

// userMismatchError is the AUTH failure of a status of profile name, at
// serverURL, that records Rancher user recorded while the server reports
// server: a profile is for one user. A credential helper returns the
// credential on each read, and the error cannot tell whether it also stores
// what auth login gives it: a plain login of the profile works only on a
// helper that stores credentials, so the remedies for a helper name it as
// that case, then making the helper return the recorded user's credential,
// then making it return the other user's credential for a new name and a
// --from-helper login under that name, which needs that credential.
func userMismatchError(name, serverURL, recorded, server string, source config.CredentialSource) *clierr.Error {
	head := "profile " + clierr.ShellQuote(name) + " records Rancher user " + clierr.IDText(recorded) + ", but the server reports that the credential belongs to Rancher user " +
		clierr.IDText(server) + "; a profile is for one user"
	var text string
	if source == config.CredentialHelper {
		text = clierr.Text(head+"; the credential comes from the credential helper; <new-name> stands for a name of your choice",
			clierr.Lead("; if the credential helper stores credentials, log in to the profile again as its recorded user: "), clierr.NewCommand(config.LoginWords).Arg(name),
			"; or make the credential helper return the credential of Rancher user "+clierr.IDText(recorded)+" and check the profile again",
			clierr.Lead("; or, to keep both users, make the credential helper return the other user's credential for <new-name>, then record that user under it: "),
			clierr.NewCommand(config.LoginWords).Placeholder("<new-name>").FlagValue("--url", serverURL).Flag("--from-helper"))
	} else {
		text = clierr.Text(head+"; <new-name> stands for a name of your choice",
			clierr.Lead("; log in to the profile again with the credential of its recorded user: "), clierr.NewCommand(config.LoginWords).Arg(name),
			clierr.Lead("; or log in under another name for the other user: "), clierr.NewCommand(config.LoginWords).Placeholder("<new-name>").FlagValue("--url", serverURL))
	}
	return clierr.New(clierr.CodeAuth, text).WithDetails(UserMismatchDetails{RecordedUserID: recorded, ServerUserID: server})
}
