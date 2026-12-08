package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/register"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/token"
)

type loginCmd struct {
	dir string
	// selection is the profile the run named with --profile or
	// RANCHER_CLI_PROFILE; zero for none.
	selection config.Selection
	// byProfile is set for a login whose entry came from the selection with no
	// name typed: it may log in to that profile again as the same user only.
	byProfile bool
	// newStore opens the store the credential commits to, from the BACKEND
	// RESOLVED UNDER THE LOCK - a physical value, never a policy.
	// Production wiring uses config.OpenResolvedStore; tests inject a
	// factory returning their fake store. The string return carries any
	// store notice so Execute can route it into res.Warnings rather than
	// writing directly to stderr. Replaces the removed store field (the
	// dependency-resolution store snapshot this race was about).
	newStore func(backend, dir string) (config.CredStore, string, error)
	// tlsPreflight verifies the server's certificate against caPEM (or
	// system roots when caPEM is empty) before any credential is persisted.
	// Plain login (an existing entry) still runs this: it verifies against
	// the entry's saved CA, it just cannot change it - a certificate that
	// the CA no longer verifies fails TLS_TRUST with the remediation in the
	// message body, no machine hint (the new CA path is unknown). Delegated
	// login (--url) never calls this directly: register.Prepare already ran
	// it as part of establishing trust for the entry. nil is a valid,
	// deliberately inert value: tests that do not exercise TLS behavior
	// leave it unset.
	tlsPreflight register.TLSPreflightFunc
	// verify performs an authenticated self-read against the resolved token
	// before it is persisted, and returns the token's owner and login name. Follows
	// tlsPreflight's own nil-skip idiom: production wiring sets it to
	// provider.Owner; a test-constructed
	// struct that leaves it nil never dials out for this check. Skipped
	// unconditionally for a provider-issued token (already authenticated by
	// construction) and whenever --no-verify is set.
	verify loginVerifyFunc
	// newIdPClient builds the client the provider flow dials the identity
	// provider with. Production wiring returns httpx.NewExternal (operating
	// system roots only); tests inject a client pinned to their IdP fixture.
	// nil means the production default.
	newIdPClient func() *http.Client
	// beforeCommitHook runs inside the config lock, before the commit reads
	// the current entry state, so a test can make a concurrent change land
	// exactly in the window the snapshot check guards. nil in production.
	beforeCommitHook func()
	// runDefault is the default profile of the config the run loaded before
	// the command ran, which a login with no name, --url or selection
	// renews; nil for a command built without it, which takes the default of
	// its own load.
	runDefault *string
}

// idpClient resolves newIdPClient with its production default.
func (l loginCmd) idpClient() *http.Client {
	if l.newIdPClient != nil {
		return l.newIdPClient()
	}
	return httpx.NewExternal(httpx.DefaultTimeout)
}

// NewLogin builds the `auth login` command (local). The store is resolved
// inside Execute from the config loaded under the config write lock - never
// from the dependency-resolution snapshot, which can predate a concurrent
// policy change.
func NewLogin(dir string) runtime.Command {
	return NewLoginFor(dir, config.Selection{})
}

// NewLoginFor is NewLogin for a run that may name a profile.
func NewLoginFor(dir string, sel config.Selection) runtime.Command {
	return &loginCmd{dir: dir, selection: sel, newStore: config.OpenResolvedStore, tlsPreflight: register.TLSPreflight, verify: provider.Owner}
}

// NewLoginForRun is NewLoginFor for a run whose config named defaultProfile
// as its default profile: a login with no name, --url or selection renews
// that profile, whatever the default is when the command loads the config.
func NewLoginForRun(dir string, sel config.Selection, defaultProfile string) runtime.Command {
	l := NewLoginFor(dir, sel).(*loginCmd)
	l.runDefault = &defaultProfile
	return l
}

// withRunDefault is cfg for reading only, with the default profile the run's
// config named in place of its own when byDefault is set and the run named
// one (runDefault not nil). It is never written: the command writes cfg. A
// profile the run's config named as its default and cfg no longer has (it
// was deleted after the run loaded its config) is the NOT_FOUND of an
// unknown profile, never the default cfg names now.
func withRunDefault(cfg *config.Config, runDefault *string, byDefault bool) (*config.Config, error) {
	if runDefault == nil || !byDefault {
		return cfg, nil
	}
	if *runDefault != "" && !cfg.HasProfile(*runDefault) {
		ce := register.ServerNotFound(cfg, *runDefault)
		return nil, ce.WithMessage(ce.Message + ": it was the default profile when this command started, and config.yaml no longer has it")
	}
	view := *cfg
	view.DefaultProfile = *runDefault
	return &view, nil
}

// loginVerifyFunc matches provider.Owner's shape: an authenticated
// self-read against a resolved (URL, CA, token) triple that returns the
// token's owner.
type loginVerifyFunc func(ctx context.Context, eff config.Effective) (provider.TokenOwner, error)

// pinnedTrustFailure rewrites a TLS_TRUST error from plain login's preflight
// (an existing entry's saved CA no longer verifies the server, host being
// the server as the preflight named it). The preflight words its message
// for a command that takes --url and --cacert; a plain login takes
// neither, so the message is rebuilt with the wording of the login's own
// verify step: the server URL saved for the profile, a different CA, and
// auth set-server-ca for an unknown authority. The new CA path is
// unknown to the CLI, so no hint is emitted, per the executable-hint
// contract. Non-TLS_TRUST errors (including nil) pass through unchanged.
func pinnedTrustFailure(err error, name, host string) error {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok || ce.Code != clierr.CodeTLSTrust {
		return err
	}
	msg := ce.Message
	if d, ok := ce.Details.(tlstrust.Details); ok {
		msg = clierr.NoteOnce(tlstrust.Message(d, host, verifyTLSRemedy(false, false, name)))
	}
	return ce.WithMessage(msg).WithHint("")
}

// loginVariableRemedy is the remedy an unknown-authority failure names
// when RANCHER_CLI_CACERT supplied the CA a login connected with: the CA
// came from the variable, so the variable is what to change. The --url
// path may be creating the entry, so it can pass the CA to the login; the
// plain path can only point at the entry's saved CA.
func loginVariableRemedy(urlPath bool, name string) string {
	if urlPath {
		return "the CA came from " + config.EnvCACert + " - pass " + config.CAFileArg("--cacert") + " to this login, or unset " +
			config.EnvCACert + ", or set it to the server's CA; " + config.CAFileMeaning
	}
	return clierr.Text("the CA came from "+config.EnvCACert+" - unset it, or set it to the server's CA; "+config.CAFileMeaning,
		clierr.Lead("; to save a CA for the profiles at this server, run: "),
		clierr.NewCommand(config.SetServerCAWords).Arg(name).FlagText(config.CAFileFlag))
}

// loginSaveCARemedy is the remedy of an unknown-authority failure of a
// plain login's verify step: the CA is the one the profiles at the server
// save, so that is where to change it.
func loginSaveCARemedy(name string) string {
	return clierr.Text(config.CAFileMeaning, clierr.Lead("; save it for the profiles at this server with: "),
		clierr.NewCommand(config.SetServerCAWords).Arg(name).FlagText(config.CAFileFlag))
}

// verifyTLSRemedy words a certificate failure of the verify step. The
// --url path takes its CA from a flag, a prompt or the variable and may be
// creating the entry; the plain path signs in to an existing entry, whose
// saved URL and CA are what to change.
func verifyTLSRemedy(delegated, viaVariable bool, name string) tlstrust.Remedy {
	if delegated {
		if viaVariable {
			return tlstrust.Remedy{CA: "; " + loginVariableRemedy(true, name)}
		}
		return tlstrust.Remedy{}
	}
	r := tlstrust.Remedy{URL: "the server URL saved for profile " + clierr.ShellQuote(name), Fix: "a different CA"}
	if viaVariable {
		r.CA = "; " + loginVariableRemedy(false, name)
	} else {
		r.CA = "; " + loginSaveCARemedy(name)
	}
	return r
}

// variableTrustFailure rewrites an unknown-authority TLS_TRUST error of a
// login that connected with RANCHER_CLI_CACERT: the error names the
// variable instead of --cacert as the CA to change. The remedy goes into
// the message the same way tlstrust.Classify builds its own, and the error
// carries no hint. Any other error, and every kind a CA cannot fix, passes
// through unchanged.
func variableTrustFailure(err error, remedy string) error {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok || ce.Code != clierr.CodeTLSTrust {
		return err
	}
	d, ok := ce.Details.(tlstrust.Details)
	if !ok || d.Kind != tlstrust.KindUnknownAuthority {
		return err
	}
	return ce.WithMessage(tlstrust.UnknownAuthorityMessage(d.IsLeafCertificate(), "; "+remedy)).WithHint("")
}

// connectionCA is the CA a login connects with when it is not the CA the
// entry saves. On the plain path variable is the selector of
// RANCHER_CLI_CACERT where it applies to the entry's URL, resolved there
// after the saved CA. On the --url path the probe before the sign-in already
// resolved it: bytes is what the preflight connected with and fromEnvironment says
// the variable supplied it.
type connectionCA struct {
	variable        string
	bytes           string
	fromEnvironment bool
}

// variableNotice is the warning of a login that connected with
// RANCHER_CLI_CACERT and leaves a profile whose saved CA is not that CA: the
// variable is never saved, and a command run without it connects with the CA
// saved for the profiles at the server, or with none.
func variableNotice(name, savedSelector string) string {
	q := clierr.ShellQuote(name)
	save := clierr.NewCommand(config.SetServerCAWords).Arg(name).FlagText(config.CAFileFlag)
	lead := "profile " + q + " keeps the CA saved for the profiles at its server, which differs from the CA in " + config.EnvCACert +
		" that this login used; commands run without that variable, and logout, use the saved CA and fail when it does not verify the server; "
	action := clierr.Lead("; to replace it for every profile at this server, run: ")
	if savedSelector == "" {
		lead = "profile " + q + " has no saved CA and this login used " + config.EnvCACert +
			"; commands run without that variable will not trust the server (logout uses the variable for this profile); "
		action = "; to save the CA for every profile at this server, run: "
	}
	return clierr.Text(lead+config.CAFileMeaning, action, save)
}

// profileIdentityError is the refusal of a login onto the existing profile
// name, whose record is rec, by a login of user and authConfig ("" when not
// known) holding a credential of kind: a profile's user never changes, a
// login whose user is not known cannot be stored on a profile that records one, a
// profile's auth config never changes, and a credential of another kind
// replaces the stored one only when the name was typed. A profile that
// records no user or auth config gains this login's. origin says where a
// name that was not typed came from ("" for a typed one). It is nil when the
// login may be stored on the profile.
func profileIdentityError(name, serverURL, origin string, typed bool, rec config.Server, user, authConfig string, kind clierr.Provenance) error {
	given := ""
	if origin != "" {
		given = " (" + origin + ")"
	}
	keepBoth := func(head string) error {
		login := clierr.NewCommand(config.LoginWords).Placeholder("<new-name>").FlagValue("--url", serverURL)
		return clierr.New(clierr.CodeAuth, clierr.Text(head+"; nothing was stored; <new-name> stands for a name of your choice",
			clierr.Lead("; to keep both, log in under another name with: "), login)).WithCause(errProfileIdentityChange)
	}
	switch recorded := rec.User.ID; {
	case recorded != "" && user == "":
		// The user may well be the profile's own: a login that asks the server
		// whose the credential is logs in to the profile again.
		head := "the user of this login is not known, but profile " + clierr.ShellQuote(name) + given +
			" records Rancher user " + clierr.IDText(recorded) + " and a login whose user is not known cannot be stored on it; nothing was stored"
		login := clierr.NewCommand(config.LoginWords).Arg(name)
		if kind == clierr.ProvenanceUserSupplied {
			return clierr.New(clierr.CodeAuth, clierr.Text(head,
				clierr.Lead("; to let the server name the user, log in without --no-verify: "), login.Flag("--token-stdin")))
		}
		return clierr.New(clierr.CodeAuth, clierr.Text(head, clierr.Lead("; log in again with: "), login))
	case recorded != "" && user != recorded:
		return keepBoth("this login is for Rancher user " + clierr.IDText(user) + ", but profile " + clierr.ShellQuote(name) + given +
			" records Rancher user " + clierr.IDText(recorded) + " and a login cannot change a profile's user")
	case rec.AuthConfig != "" && authConfig != "" && authConfig != rec.AuthConfig:
		return keepBoth("this login signed in through auth config " + clierr.ShellQuote(clierr.IDText(authConfig)) + ", but profile " +
			clierr.ShellQuote(name) + given + " records auth config " + clierr.ShellQuote(clierr.IDText(rec.AuthConfig)) +
			" and a login cannot change a profile's auth config")
	case !typed && rec.LoggedOutAt == "" && credentialKind(rec.Provenance) != "" && credentialKind(kind) != credentialKind(rec.Provenance):
		return clierr.New(clierr.CodeValidation, clierr.Text("this login has "+credentialKind(kind)+", but profile "+clierr.ShellQuote(name)+given+
			" has "+credentialKind(rec.Provenance)+"; a different kind of credential replaces it only when the profile name is the argument of the command; nothing was stored",
			clierr.Lead("; give it as the argument with: "), clierr.NewCommand(config.LoginWords).Arg(name)))
	}
	return nil
}

// errProfileIdentityChange marks the refusal of a login that would change a
// profile's user or auth config: the same login is refused again, and its
// recovery never names it.
var errProfileIdentityChange = errors.New("a login cannot change a profile's user or auth config")

// credentialKind names the kind of credential a login of provenance p
// has: a derived token or a pasted API token; "" for a record with no
// credential of either kind.
func credentialKind(p clierr.Provenance) string {
	switch p {
	case clierr.ProvenanceDerived, clierr.ProvenanceLegacySession:
		return "a derived token"
	case clierr.ProvenanceUserSupplied:
		return "a pasted API token"
	}
	return ""
}

// renewalNotice is the line a login with no name typed prints before its
// sign-in asks for anything: the profile it logs in to and that profile's user,
// and how to log in as another user instead.
func renewalNotice(name, user, serverURL string) string {
	whose := "its Rancher user is not known"
	if user != "" {
		whose = "Rancher user " + clierr.IDText(user)
	}
	return clierr.Text("logging in again to profile "+clierr.ShellQuote(name)+" ("+whose+"); a login as another user is refused; <new-name> stands for a name of your choice",
		clierr.Lead("; to log in as another user, run: "),
		clierr.NewCommand(config.LoginWords).Placeholder("<new-name>").FlagValue("--url", serverURL))
}

func (loginCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:         "auth login",
		Usage:        "Login to a Rancher server",
		CommandType:  runtime.Local,
		ServerAccess: runtime.ServerAccessWrite,
		Args:         []runtime.ArgSpec{{Name: "name", Type: "string", Desc: "profile `name`; with --url, a name no profile has creates one"}},
		Flags: []runtime.ArgSpec{
			{Name: "url", Type: "string", Desc: "Rancher server `url` to log into; with a name no profile has, the profile is created; when name is omitted, the server's hostname becomes the profile name"},
			{Name: "token-stdin", Type: "bool", Desc: "read the API token (id:secret) from stdin"},
			{Name: "cacert", Type: "string", Desc: "PEM CA bundle, a `path` or the literal PEM, saved with the profile (requires --url); when absent, RANCHER_CLI_CACERT connects the login with or without --url, and is never saved", Env: []string{config.EnvCACert}},
			{Name: "auth-provider", Type: "string", Desc: "auth config `name` to sign in with (for example corp-ldap); a provider name or type such as openldap also works; with several matches the CLI asks, or lists them in the error"},
			{Name: "auth-flow", Type: "string", Enum: token.AuthFlowValues(), Desc: "identity-provider `flow`", Env: []string{config.EnvOAuthAuthFlow, config.EnvLegacyOAuthAuthFlow}},
			{Name: "ttl", Type: "string", Desc: "session-token lifetime `duration`, e.g. 90d"},
			{Name: "default", Type: "bool", Desc: "make this profile the default for runs that name none with --profile or RANCHER_CLI_PROFILE"},
			{Name: "no-verify", Type: "bool", Desc: "store the token without an authenticated round-trip against the server"},
			{Name: "credential-store", Type: "string", Desc: "credential `store` this directory keeps its credentials in: auto, keychain, file or exec:<name>; a change of store takes only this profile's credential and needs the other profiles and kubectl logins logged out of the store being left first"},
			{Name: "from-helper", Type: "bool", Desc: "for a credential helper that cannot store: record the Rancher user of the credential the helper has for " +
				"the profile, and store nothing; needs the name as an argument, and takes no sign-in flag and no --credential-store"},
		},
		Examples: []string{
			"rancher auth login prod",
			"rancher auth login prod --url https://rancher.ex --token-stdin < token.txt",
		},
		Shape:       runtime.ShapeText,
		SecretInput: true,
	}
}

// CompleteArgs implements runtime.ShellCompleter: `auth login <TAB>`
// completes server names from the already-loaded config snapshot.
func (loginCmd) CompleteArgs(_ context.Context, view runtime.ConfigView, _ []string) []string {
	return view.ServerNames()
}

func (l loginCmd) Execute(ctx context.Context, in runtime.Input, p runtime.Prompter) (runtime.Result, error) {
	name := ""
	if a := in.Args(); len(a) > 0 {
		name = a[0]
	}
	if name == "" && l.selection.Selected() {
		name, l.byProfile = l.selection.Name, true
	}
	url := in.String("url")
	cacert := in.String("cacert")

	// Names in the reserved namespaces - the legacy token shim's cache
	// slots (legacy:), the exec plugin's cache slots of calls with
	// --user-id (user-id:) and its own login entries (exec-login-) - are
	// refused unconditionally: none can be a profile.
	if name != "" && (!l.byProfile || url != "") {
		if ce := config.ValidateEntryName(name); ce != nil {
			return runtime.Result{}, ce
		}
	}
	fromHelper := in.Bool("from-helper")
	if fromHelper {
		if err := fromHelperFlagError(in); err != nil {
			return runtime.Result{}, err
		}
	}

	cfg0, err := config.Load(config.FilePath(l.dir))
	if err != nil {
		return runtime.Result{}, loginConfigLoadError(err)
	}

	// A store this release does not know, or one the variable disagrees
	// with, is refused here: it is an answer about the input alone. A
	// refusal that depends on the directory's state - its other entries, an
	// unfinished change, the keychain probe - comes later, before the
	// sign-in, and writes nothing either: no login writes a profile before
	// its sign-in succeeded.
	policy, _, perr := config.LoginPolicy(in.String("credential-store"), cfg0.CredentialStore)
	if perr != nil {
		return runtime.Result{}, perr
	}

	if l.byProfile && url == "" && !cfg0.HasProfile(name) {
		return runtime.Result{}, cfg0.ErrUnknownProfile(l.selection)
	}
	// A name is typed when it is the command's argument. One from --profile,
	// RANCHER_CLI_PROFILE, the default profile or the host of --url was not,
	// and the refusals say where it came from.
	typed, origin := name != "" && !l.byProfile, ""
	switch {
	case l.byProfile:
		origin = "given with " + l.selection.Where()
	case name == "" && url != "":
		origin = "derived from the host of --url"
	case name == "":
		origin = "the default profile"
	}
	if fromHelper {
		if err := fromHelperStateError(typed, policy); err != nil {
			return runtime.Result{}, err
		}
	}
	targetCfg, err := withRunDefault(cfg0, l.runDefault, name == "" && url == "")
	if err != nil {
		return runtime.Result{}, err
	}
	target, err := resolveLoginTarget(targetCfg, name, url, cacert)
	if err != nil {
		return runtime.Result{}, err
	}
	run := loginRun{name: target.name, serverURL: target.server, caSelector: target.caSelector, caFingerprint: target.caFingerprint,
		typed: typed, origin: origin, recorded: target.existing, fromHelper: fromHelper}
	if url != "" {
		return l.executeURLLogin(ctx, in, p, target, cacert, run)
	}
	run.conn = connectionCA{variable: config.EnvCACertFor(target.server)}
	return l.authenticateAndStore(ctx, in, p, run)
}

// fromHelperInputs are the flags auth login --from-helper refuses, before
// any request or write: the sign-in inputs, since it signs in with nothing,
// and --credential-store, since a declaration that moves credentials runs
// the helper's store.
var fromHelperInputs = []string{"token-stdin", "auth-provider", "auth-flow", "ttl", "no-verify", "credential-store"}

// fromHelperFlagError refuses --from-helper with any flag of
// fromHelperInputs; nil when none was given. --auth-flow counts only when
// typed: RANCHER_CLI_OAUTH_AUTH_FLOW sets it for every login.
func fromHelperFlagError(in runtime.Input) error {
	for _, f := range fromHelperInputs {
		given := in.IsSet(f)
		switch f {
		case "token-stdin", "no-verify":
			given = given || in.Bool(f)
		case "auth-flow":
		default:
			given = given || in.String(f) != ""
		}
		if !given {
			continue
		}
		why := "it reads the credential the credential helper has and signs in with nothing"
		if f == "credential-store" {
			why = "it stores nothing and changes no credential store; it uses the credential helper this directory declares or " +
				config.EnvCredentialStore + " names"
		}
		return clierr.New(clierr.CodeValidation, "--from-helper takes no --"+f+": "+why+"; remove --"+f)
	}
	return nil
}

// fromHelperStateError refuses --from-helper without a typed profile name,
// or in a directory whose credential store, policy, is not a credential
// helper; nil otherwise.
func fromHelperStateError(typed bool, policy string) error {
	if !typed {
		return clierr.New(clierr.CodeValidation, clierr.Text(
			"--from-helper needs the profile name as the argument: it records the user of the credential the helper has under that name",
			clierr.Lead("; run: "), clierr.NewCommand(config.LoginWords).Placeholder("<new-name>").FlagText(" --url <url>").Flag("--from-helper")))
	}
	if _, ok := config.HelperExecutable(policy); !ok {
		return clierr.New(clierr.CodeValidation, fmt.Sprintf(
			"--from-helper reads the credential of a credential helper, and this directory keeps credentials in %s; "+
				"it works where config.yaml declares credentialStore exec:<name> or %s names one", clierr.ShellQuote(policy), config.EnvCredentialStore))
	}
	return nil
}

// nameCollisionError is the refusal for a login name already taken by a
// profile at a different URL. No command changes a profile's URL: the
// remedy removes the profile and logs in again under the same name, in the
// message body, with no hint, since the removal revokes the profile's tokens.
// A derived name gets no command at all: the name was chosen by this
// command, not the caller, and a suggested removal would delete a profile the
// caller never named. existingURL is the profile's stored URL; a URL that
// cannot be used is never shown, and the refusal says so instead.
func nameCollisionError(name, existingURL, canonical string, derived bool) *clierr.Error {
	move := clierr.NewSequence().
		Then("", clierr.NewCommand(config.DeleteProfileWords).Arg(name)).
		Then("then ", clierr.NewCommand(config.LoginWords).Arg(name).FlagValue("--url", canonical))
	if problem := config.CheckServerURL(existingURL); problem != nil {
		if derived {
			return clierr.New(clierr.CodeValidation, fmt.Sprintf(
				"the server URL of profile %s cannot be used: %s; the name was derived from the host of --url; remove that profile before a login, or pass an explicit name to create a separate profile for this server",
				clierr.ShellQuote(name), problem))
		}
		return clierr.New(clierr.CodeValidation, config.EntryOrigin(name).Text(problem))
	}
	if derived {
		return clierr.New(clierr.CodeValidation,
			fmt.Sprintf("the name %s, derived from the host of --url, is already a profile at %s; pass an explicit name to create a separate profile for this server",
				clierr.ShellQuote(name), config.DisplayServerURL(existingURL)))
	}
	return clierr.New(clierr.CodeValidation,
		clierr.Text(fmt.Sprintf("profile %s is at %s; pass another name to create a separate profile for this server, or move %s to the new URL",
			clierr.ShellQuote(name), config.DisplayServerURL(existingURL), clierr.ShellQuote(name)), clierr.Lead(" with: "), move))
}

// loginUnknownNameError builds NOT_FOUND for an explicit name absent from
// cfg's servers: candidates for a typo, plus body guidance toward the
// registering spelling. No machine hint - the URL isn't known here.
func loginUnknownNameError(cfg *config.Config, name string) *clierr.Error {
	ce := register.ServerNotFound(cfg, name)
	return ce.WithMessage(ce.Message + "; run this command again with --url <url> to create the profile")
}

// loginRun is one auth login: the profile, the server and the CA it
// connects with, and what the --url path decided before the sign-in.
type loginRun struct {
	name, serverURL string
	// caSelector is the CA the profile saves, or the one a profile this
	// login creates will save; caBytes is its PEM as the --url path resolved
	// it, which the write is bound to.
	caSelector, caBytes, caFingerprint string
	conn                               connectionCA
	early                              []string
	// urlPath says the login was given --url: the preflight already ran and
	// caBytes is resolved.
	urlPath bool
	// created says no profile has the name: the login creates it after its
	// sign-in, never before.
	created bool
	// savesCA says caSelector is a CA this login was given (--cacert, or a
	// certificate accepted at the trust prompt) for a profile it creates:
	// it is saved for every profile at the server only once the credential
	// is stored.
	savesCA bool
	// typedCA is --cacert as typed: the remedy of a failed first login
	// repeats it.
	typedCA string
	// serverTrust and serverKnown are register.AuthSnapshot's.
	serverTrust, serverKnown bool
	// recorded is the profile as the login found it; zero for a new one.
	recorded config.Server
	// typed says the profile name was typed; origin says where it came from
	// when it was not.
	typed  bool
	origin string
	// fromHelper is --from-helper: the login reads the credential helper's
	// credential instead of signing in, and stores nothing.
	fromHelper bool
}

// again is the login a failure of a first login names to try again: no
// profile is left, so it carries --url and the --cacert it was given. Zero
// for a login to an existing profile, whose failure names the plain login.
func (r loginRun) again() clierr.Command {
	if !r.created {
		return clierr.Command{}
	}
	c := clierr.NewCommand(config.LoginWords).Arg(r.name).FlagValue("--url", r.serverURL)
	if r.typedCA != "" {
		c = c.FlagValue("--cacert", r.typedCA)
	}
	return c
}

// knownServerTrustFailure rewrites a TLS_TRUST error of a --url login that
// connected with the CA saved for the profiles at its server: that CA no
// longer verifies the server, and auth set-server-ca changes it for every
// profile there, named through profile. A login never replaces it: the trust
// prompt is offered only for a server no profile uses. Any other error
// passes through unchanged.
func knownServerTrustFailure(err error, profile, host string) error {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok || ce.Code != clierr.CodeTLSTrust {
		return err
	}
	msg := ce.Message
	if d, ok := ce.Details.(tlstrust.Details); ok {
		msg = clierr.NoteOnce(tlstrust.Message(d, host, tlstrust.Remedy{CA: "; " + loginSaveCARemedy(profile)}))
	}
	return ce.WithMessage(msg).WithHint("")
}

// executeURLLogin is the --url path: the URL, the name and the CA are
// checked and the server is probed before the sign-in, with nothing written;
// the profile is created, or logged in to again, only by the write that stores the
// credential the sign-in produced. A failed sign-in leaves no profile.
func (l loginCmd) executeURLLogin(ctx context.Context, in runtime.Input, p runtime.Prompter, target loginTarget, cacert string, run loginRun) (runtime.Result, error) {
	name, canonical := target.name, target.server
	caSelector, variableCA := target.caSelector, target.variable
	viaVariable := variableCA != "" && strings.HasPrefix(canonical, "https://")

	probe, err := register.PrepareConnecting(ctx, l.tlsPreflight, canonical, caSelector, variableCA)
	accepted := false
	switch {
	case err != nil && viaVariable:
		// The failure is the variable's: no trust prompt, and no statement
		// about the CA saved for the server.
		err = variableTrustFailure(err, loginVariableRemedy(true, name))
	case err != nil && cacert == "" && target.serverProfile == "":
		// The trust prompt is offered only for a server no profile uses yet
		// and no explicit --cacert: an explicit --cacert failure is never
		// eligible for guided replacement, and a CA saved for other
		// profiles is changed only by auth set-server-ca. A server no
		// profile uses has no prior recorded identity, so there is never a
		// changed-identity warning to show here.
		cand, version, _, gerr := offerGuidedTrust(ctx, err, p, l.tlsPreflight, canonical, "")
		if cand == nil {
			err = gerr
			break
		}
		// offerGuidedTrust already proved the candidate re-verifies; building
		// the probe directly skips a second network round trip against the
		// same candidate. An inline PEM selector resolves to itself.
		warning := config.UnknownServerVersionWarning
		if version != "" {
			_, warning = config.EvalMinVersionSupport(version)
		}
		probe = register.Probe{
			CanonicalURL:    canonical,
			CASelector:      cand.pem,
			CABytes:         cand.pem,
			ConnectionBytes: cand.pem,
			VersionWarning:  warning,
			CAFingerprint:   cand.fingerprint,
		}
		accepted, err = true, nil
	case err != nil && cacert == "":
		err = knownServerTrustFailure(err, target.serverProfile, register.ServerLabel(canonical))
	}
	if err != nil {
		return runtime.Result{}, err
	}
	// The CA a new name took from the profiles at its server keeps their
	// fingerprint: saving it changes none of them.
	if probe.CAFingerprint == "" && probe.CASelector == caSelector && caSelector != "" {
		probe.CAFingerprint = target.caFingerprint
	}

	run.urlPath, run.created, run.typedCA = true, !target.known, cacert
	run.caSelector, run.caBytes, run.caFingerprint = probe.CASelector, probe.CABytes, probe.CAFingerprint
	run.conn = connectionCA{bytes: probe.ConnectionBytes, fromEnvironment: probe.FromEnvironment}
	if probe.VersionWarning != "" {
		run.early = append(run.early, probe.VersionWarning)
	}
	if target.known {
		given, gerr := register.CheckGivenCA(name, target.existing, probe)
		if gerr != nil {
			return runtime.Result{}, gerr
		}
		if given.Kept {
			run.early = append(run.early, register.KeptSavedCAWarning(name))
		}
		run.caSelector, run.caBytes = given.Selector, given.Bytes
	} else {
		// A new profile's CA is the server's when no CA was given: the write
		// is bound to that trust still being the server's. A CA given with
		// --cacert or accepted at the prompt is saved for every profile at
		// the server once the credential is stored.
		run.savesCA = (cacert != "" || accepted) && probe.CASelector != ""
		run.serverTrust = cacert == "" && !accepted
		run.serverKnown = target.serverProfile != ""
	}
	return l.authenticateAndStore(ctx, in, p, run)
}

// loginConfigLoadError is the error of a login whose config load failed. A
// refusal Load builds itself (CONFIG_VERSION, or VALIDATION for a version
// that is not an integer) keeps its code: another build can rewrite
// config.yaml while the login runs, and the refusal is the same one every
// command gives for that file. Any other load error is GENERIC.
func loginConfigLoadError(err error) error {
	if ce, ok := errors.AsType[*clierr.Error](err); ok {
		return ce
	}
	return clierr.New(clierr.CodeGeneric, "reading config: "+err.Error())
}

// authenticateAndStore runs the auth flow for run and, on success, commits
// the credential under a fresh config.WithLock acquisition: the profile is
// written there, after the sign-in, never before it.
func (l loginCmd) authenticateAndStore(ctx context.Context, in runtime.Input, p runtime.Prompter, run loginRun) (runtime.Result, error) {
	name, serverURL, caSelector, caBytes := run.name, run.serverURL, run.caSelector, run.caBytes
	earlyWarnings := run.early
	// The credential store is resolved before the sign-in, not under the
	// commit lock: the declaration the commit writes has to be the one this
	// login resolved against, and a variable that disagrees with the
	// directory must stop the login before it asks anyone to authenticate.
	// Every refusal here keeps the early warnings: the warnings of the
	// probe before the sign-in belong to a step that did happen.
	declCfg, err := config.Load(config.FilePath(l.dir))
	if err != nil {
		return runtime.Result{}, config.WithNotices(loginConfigLoadError(err), earlyWarnings)
	}
	observedDeclaration := declCfg.CredentialStore
	requested := in.String("credential-store")
	policy, _, policyErr := config.LoginPolicy(requested, observedDeclaration)
	if policyErr != nil {
		return runtime.Result{}, config.WithNotices(policyErr, earlyWarnings)
	}
	// What this login would do to the directory's credential store,
	// answered before anyone is asked to authenticate: a change that
	// cannot be made, or a change record that cannot be read, costs no
	// server-issued token this way. Steps an earlier change left are
	// replayed under the lock, which then decides; here only an identity
	// record of another version that the replay or the plan after it would
	// read refuses the login.
	if _, serr := config.LoginStoreChange(l.dir, declCfg, name,
		policy, config.DeclarationFor(observedDeclaration, requested, policy)); serr != nil {
		return runtime.Result{}, config.WithNotices(serr, earlyWarnings)
	}
	if run.fromHelper {
		if serr := config.HelperLoginStore(l.dir, declCfg, name, policy, config.DeclarationFor(observedDeclaration, "", policy)); serr != nil {
			return runtime.Result{}, config.WithNotices(serr, earlyWarnings)
		}
	}
	// A credentials.yaml another version wrote, or one whose version is not
	// an integer, refuses the login before the sign-in when the store the
	// login stores into is the file store: the commit would refuse it only
	// after the server created a token.
	storeCfg := *declCfg
	storeCfg.CredentialStore = cmp.Or(requested, observedDeclaration)
	if cerr := config.CheckCredentialsFileVersion(l.dir, &storeCfg); cerr != nil {
		return runtime.Result{}, config.WithNotices(cerr, earlyWarnings)
	}

	isHTTPS := strings.HasPrefix(serverURL, "https://")
	// caBytes is the saved selector's bytes, which the snapshot below binds
	// the commit to; connBytes is what every request of this login is
	// verified against: the same bytes, unless RANCHER_CLI_CACERT supplied
	// the CA.
	connBytes, viaVariable := run.conn.bytes, run.conn.fromEnvironment
	if !run.urlPath {
		// register.ResolveCA is the one place "resolve CA bytes only
		// under https, and only when the selector names something" is
		// encoded - sharing it here keeps this gate from drifting against
		// register.Prepare's copy.
		b, raerr := register.ResolveCA(serverURL, caSelector)
		if raerr != nil {
			return runtime.Result{}, clierr.New(clierr.CodeValidation,
				fmt.Sprintf("reading the CA saved for profile %s: %s; restore the file, or replace the CA; ", clierr.ShellQuote(name), config.CAFileProblem(raerr))+
					loginSaveCARemedy(name))
		}
		caBytes, connBytes = b, b
		if run.conn.variable != "" {
			vb, verr := register.ResolveCA(serverURL, run.conn.variable)
			if verr != nil {
				return runtime.Result{}, clierr.New(clierr.CodeValidation, "reading "+config.EnvCACert+": "+config.CAFileProblem(verr))
			}
			connBytes, viaVariable = vb, vb != ""
		}
		if isHTTPS && l.tlsPreflight != nil {
			if _, perr := l.tlsPreflight(ctx, serverURL, connBytes); perr != nil {
				if viaVariable {
					// The failure is the variable's: no statement about the
					// CA saved for the server.
					return runtime.Result{}, variableTrustFailure(perr, loginVariableRemedy(false, name))
				}
				// A login never replaces the CA saved for the profiles at a
				// server: no trust prompt, and the refusal names the command
				// that changes it for every profile there.
				return runtime.Result{}, pinnedTrustFailure(perr, name, register.ServerLabel(serverURL))
			}
		}
	}
	if viaVariable && (caSelector == "" || caBytes != connBytes) {
		// The entry is saved either way, so the notice does not wait for the
		// preflight to reach the server.
		earlyWarnings = append(slices.Clone(earlyWarnings), variableNotice(name, caSelector))
	}

	// snap binds the commit below to what this preflight verified against: a
	// concurrent writer that changed the profile, created one of the same
	// name or changed the CA of the server between this preflight and the
	// commit is caught as drift.
	snap := register.AuthSnapshot{Name: name, CanonicalURL: serverURL, CASelector: caSelector, CABytes: caBytes,
		New: run.created, ServerTrust: run.serverTrust, ServerKnown: run.serverKnown}
	// A login to a profile it was not told the name of says which
	// one, and whose, before it asks for anything.
	if !run.created && !run.typed && p.CanPrompt() && !in.Bool("token-stdin") {
		p.Notice(renewalNotice(name, run.recorded.User.ID, serverURL))
	}
	if run.fromHelper {
		return l.recordFromHelper(ctx, in, run, declCfg, policy, observedDeclaration,
			connectionCA{bytes: connBytes, fromEnvironment: viaVariable}, snap, earlyWarnings)
	}

	// st accumulates what each persistence system holds as the login
	// proceeds, plus every advisory learned so far, so any failure reports
	// the state reached and keeps the warnings that belong to steps that
	// did happen.
	st := token.LoginStates{Config: clierr.ConfigNotWritten, Again: run.again()}
	st.Warnings = append(st.Warnings, earlyWarnings...)
	cred, authErr := resolveLoginToken(ctx, serverURL, connBytes, l.idpClient, in, p)
	bearer := cred.Token
	viaProvider := cred.Provenance != token.ProvenanceUserSupplied
	if ae, ok := errors.AsType[*token.AcquireError](authErr); ok {
		authErr = token.FailAcquireAgain(ae, name, run.again())
	}
	// carriesWarnings is set when authErr is built from st, whose warnings
	// already hold the early ones; any other failure of the sign-in has
	// none yet, and the early warnings (the variable notice, a removed
	// orphan credential) belong to steps that did happen.
	carriesWarnings := false
	if authErr == nil {
		id, secret, ok := strings.Cut(bearer, ":")
		if !ok || id == "" || secret == "" {
			// The credential this operation created is unusable: revoke it and
			// report it with the same shape every later failure carries.
			carriesWarnings = true
			authErr = token.FailLogin(clierr.New(clierr.CodeValidation,
				"invalid token (expected non-empty id:secret); get one from the Rancher UI"),
				clierr.StageCommit, st, cred, name)
		}
	}
	if authErr != nil {
		if !carriesWarnings {
			authErr = config.WithNotices(authErr, earlyWarnings)
		}
		// The remedy is a piped login for the profile, which names the
		// profile's own CA or none (never RANCHER_CLI_CACERT's). A failed
		// first login left no profile: its piped login carries --url and the
		// --cacert it was given, and a certificate accepted at the prompt,
		// which has no file, is asked for again.
		if run.created {
			return runtime.Result{}, token.AuthLoginRemedy(authErr, declCfg, name, serverURL, run.typedCA)
		}
		return runtime.Result{}, token.AuthLoginRemedy(authErr, declCfg, name, serverURL, caSelector)
	}

	// A provider-issued token is authenticated by construction - the server
	// just issued it during the sign-in dance - so a second round-trip here
	// would be pure overhead, never a real check. --no-verify skips the
	// round-trip for a pasted/piped token instead; the success text below
	// says so.
	noVerify := in.Bool("no-verify")
	pastedTokenChecked := false
	if !viaProvider && !noVerify && l.verify != nil {
		owner, verr := l.verify(ctx, config.Effective{
			URL: serverURL, CA: connBytes, Token: bearer, ServerName: name,
			TLSRemedy: verifyTLSRemedy(run.urlPath, viaVariable, name),
		})
		if verr != nil {
			// A token for a server whose certificate fails verification helps
			// no later command, so a certificate failure never suggests
			// storing it unchecked; neither does a failure onto a profile that
			// records a user, which refuses a token whose user is not known.
			if ce, ok := errors.AsType[*clierr.Error](verr); ok && ce.Code != clierr.CodeTLSTrust && run.recorded.User.ID == "" {
				verr = ce.WithMessage(ce.Message + "; re-run with --no-verify to store the token without checking it").
					WithHint("")
			}
			return runtime.Result{}, token.FailLogin(verr, clierr.StageCommit, st, cred, name)
		}
		// The request that proved the token also named its owner and login
		// name, which the login records as a create response's are recorded.
		cred.UserID, cred.LoginName = owner.UserID, owner.LoginName
		pastedTokenChecked = true
	}

	// A new profile's CA: the server's, written with the profile, or one this
	// login was given, written for every profile at the server only once the
	// credential is stored, so a failed login changes no other profile's CA.
	var createCA, createFingerprint string
	var pendingCA *config.PendingTrust
	switch {
	case run.created && run.savesCA:
		pendingCA = &config.PendingTrust{CA: caSelector, Fingerprint: run.caFingerprint}
	case run.created:
		createCA, createFingerprint = caSelector, run.caFingerprint
	}
	persist, berr := config.PersistLoginInput{
		Name: name, CanonicalURL: serverURL, CAFromEnvironment: viaVariable, MakeDefault: in.Bool("default"),
		OwnsEntry: run.created, CA: createCA, CAFingerprint: createFingerprint,
		Provenance: cred.Provenance, TokenRef: cred.Ref, TokenUserID: cred.UserID, TokenAuthConfig: cred.AuthConfig,
		TokenLoginName: cred.LoginName,
		Bearer:         bearer, ExpiresAt: cred.ExpiresAt,
		Policy: policy, ObservedDeclaration: observedDeclaration,
		Declaration:  config.DeclarationFor(observedDeclaration, requested, policy),
		OpenStore:    l.newStore,
		PendingTrust: pendingCA,
		PreCheck:     l.commitPreCheck(run, snap, cred.UserID, cred.AuthConfig, cred.Provenance),
	}.WithRecordableServerText()
	if berr != nil {
		st.NoLoginAgain = true
		return runtime.Result{}, token.FailLogin(berr, clierr.StageCommit, st, cred, name)
	}
	out, perr := config.PersistLoginCredential(ctx, l.dir, persist)
	st.Warnings = append(st.Warnings, out.Warnings...)
	st.Config, st.Commit, st.ConfigRecovery = out.ConfigState, out.Commit, out.ConfigRecovery
	st.Compensate, st.CompensationError = "", out.CompensationError
	if out.CredentialState == clierr.CredentialCompensated || out.CredentialState == clierr.CredentialCompensationFailed {
		st.Compensate = out.CredentialState
	}
	residual := []clierr.TokenFate{}
	persisted := perr == nil
	// After the run the CLI may ask the server it reached for its install
	// id with the token the store just took: a token the server issued in
	// this run, or a pasted token the verify call accepted. A pasted token
	// stored with --no-verify was never checked and is not sent; neither is a
	// token the store refused, because no stored login holds it. The request
	// is sent after the output, and asks again whatever failure the server's
	// facts file holds for an earlier token.
	if persisted && (viaProvider || pastedTokenChecked) {
		if base, fetch, err := provider.InstallIDFetchFor(serverURL, connBytes, bearer); err == nil {
			httpx.RegisterInstallIDFetcher(base, fetch, true)
		}
	}
	if perr != nil {
		// A cancelled operation is reported as cancellation: the local
		// symptom (a lock timeout, a half-read config) describes the
		// cancellation, not a fault of its own.
		primary := perr
		if errors.Is(perr, config.ErrTokenStoreUnsupported) {
			primary = helperCannotStoreError(perr, run, policy, requested, observedDeclaration)
		}
		if cerr := ctx.Err(); cerr != nil {
			primary = cerr
		}
		st.NoLoginAgain = errors.Is(primary, errProfileIdentityChange)
		return runtime.Result{}, token.FailLogin(primary, clierr.StageCommit, st, cred, name)
	}
	if in.Bool("default") && !out.DefaultSet {
		st.Warnings = append(st.Warnings, clierr.Text("--default was not applied because the config file could not be written",
			clierr.Lead("; make it the default with: "), clierr.NewCommand("auth set-default-profile").Arg(name)))
	}

	// verified mirrors the headline choice below exactly: false only when
	// the round-trip was explicitly skipped via --no-verify for a
	// pasted/piped token. A provider-issued token is authenticated by
	// construction, so it reads true even though no explicit round-trip ran.
	verified := !noVerify || viaProvider

	// A token this login created and could not revoke outlives the login
	// that succeeded: it is listed with how it ends.
	if persisted {
		f := token.SessionTokenFate(cred)
		if w, ok := token.LoginTokenWarning(f, func(f clierr.TokenFate) string {
			text, _ := token.ResidualRecovery(f, name, cred.Marker, true)
			return text
		}); ok {
			st.Warnings = append(st.Warnings, w)
			residual = append(residual, *token.ShownFate(f))
		}
	}

	var retired []clierr.TokenRef
	if len(out.SupersededTokens) > 0 {
		rep := token.RetireSuperseded(ctx, config.ReadStrict, l.dir, name, serverURL, cred, out.SupersededTokens)
		retired = rep.Retired
		st.Warnings = append(st.Warnings, rep.Warnings...)
	}

	res := runtime.Result{Kind: "LoginResult", Data: map[string]any{
		"server": name, "url": config.DisplayServerURL(serverURL), "defaultProfile": out.CurrentServer, "madeDefault": out.DefaultSet, "added": run.created, "verified": verified,
		"residualTokens": residual, "provenance": string(cred.Provenance), "tokenUserId": cred.UserID,
		"tokenAuthConfig": cred.AuthConfig, "retiredTokens": retired,
	}}
	res.Warnings = st.Warnings
	lines := resultLines(name, run.created, out)
	shownURL := config.DisplayServerURL(serverURL)
	headline := fmt.Sprintf("logged in to %s (%s)", name, shownURL)
	if !verified {
		headline = fmt.Sprintf("token stored for %s (%s) - not verified", name, shownURL)
	}
	tr := runtime.TextLines(headline, lines...)
	if !verified {
		tr = runtime.AccentLine(tr, headline)
	}
	res.Text, res.StyledText = tr.Text, tr.StyledText
	return res, nil
}

// resultLines are the lines a login's text output prints under its
// headline: the profile it created, and what the default profile is after
// the login, or that there is none, with the ways to use this profile when it
// is not the default. A login makes its profile the default only with
// --default.
func resultLines(name string, created bool, out config.PersistLoginOutcome) []string {
	var lines []string
	if created {
		lines = append(lines, "profile "+name+" created")
	}
	use := func(prefix string) string {
		pass := ""
		if frag, ok := clierr.FlagFragment("--profile", name); ok && !strings.HasPrefix(name, "-") {
			pass = ", pass " + frag + " or set RANCHER_CLI_PROFILE"
		}
		return clierr.Text(prefix+" to use "+clierr.ShellQuote(name)+pass,
			clierr.Lead(", or make it the default with: "), clierr.NewCommand("auth set-default-profile").Arg(name))
	}
	switch {
	case out.DefaultSet:
		lines = append(lines, "default profile set to "+name)
	case !out.CurrentServerValid:
		lines = append(lines, use("there is no default profile;"))
	case out.CurrentServer != name:
		lines = append(lines, use("the default profile is "+clierr.ShellQuote(out.CurrentServer)+";"))
	}
	return lines
}

// helperCannotStoreError is the refusal of a login whose credential helper
// answered store with unsupported: the token the login created is revoked
// by the caller, and the remedy is the --from-helper login of the profile,
// with the --cacert the login was given. A --credential-store the login
// typed was undone with the rest of it: the remedy says how the helper store
// gets recorded, and for a directory that declares another store, which no
// command changes to that helper, it names a different --config. It never
// sets the variable on the command line, a form some shells do not have.
func helperCannotStoreError(cause error, run loginRun, policy, requested, declared string) error {
	store := "the credential store"
	if helper, ok := config.HelperExecutable(cmp.Or(requested, policy)); ok {
		store = "credential helper " + clierr.ShellQuote(helper)
	}
	fromHelper := clierr.NewCommand(config.LoginWords).Arg(run.name).FlagValue("--url", run.serverURL)
	if run.typedCA != "" {
		fromHelper = fromHelper.FlagValue("--cacert", run.typedCA)
	}
	fromHelper = fromHelper.Flag("--from-helper")
	head := store + " cannot store a credential: nothing was stored; " +
		"to record the user of the credential the helper has for " + clierr.ShellQuote(run.name) + " instead"
	switch {
	case requested == "" || requested == declared:
		return clierr.New(clierr.CodeHelperCannotStore, clierr.Text(head, clierr.Lead(", run: "), fromHelper)).
			WithCause(cause).WithHintCommand(fromHelper)
	case declared == "":
		return clierr.New(clierr.CodeHelperCannotStore, clierr.Text(head+", set "+config.EnvCredentialStore+" to "+clierr.ShellQuote(requested)+
			" for one login, which records it in config.yaml", clierr.Lead(", and run: "), fromHelper)).WithCause(cause)
	default:
		// No command changes the declaration to a helper that cannot store,
		// and a command printed here would name this directory: the remedy
		// is another directory, in words.
		cacert := ""
		if run.typedCA != "" {
			cacert = ", --cacert " + clierr.ShellQuote(run.typedCA)
		}
		return clierr.New(clierr.CodeHelperCannotStore, head+", use a --config directory that is new or declares no credential store. This directory declares "+clierr.ShellQuote(declared)+
			", and neither --credential-store nor --from-helper changes that. In the other directory, set "+
			config.EnvCredentialStore+" to "+clierr.ShellQuote(requested)+" for its first login, which records it in that directory's config.yaml. "+
			"Then log in to "+clierr.ShellQuote(run.name)+" there with --url "+clierr.ShellQuote(config.DisplayServerURL(run.serverURL))+cacert+
			" and --from-helper, without the sign-in flags and without --credential-store").WithCause(cause)
	}
}

// recordFromHelper is auth login --from-helper after the trust step: it
// reads the credential the directory's credential helper holds for the
// profile, asks the server whose it is, and records that user, storing
// nothing; a profile it creates is written only then. The credential is the
// helper's, and no failure revokes it.
func (l loginCmd) recordFromHelper(ctx context.Context, in runtime.Input, run loginRun, declCfg *config.Config, policy, observed string,
	conn connectionCA, snap register.AuthSnapshot, early []string) (runtime.Result, error) {
	name, serverURL := run.name, run.serverURL
	bearer, err := config.ReadHelperCredential(declCfg, l.dir, config.ServerRef{Name: name, URL: serverURL})
	if errors.Is(err, config.ErrNoToken) {
		helper, _ := config.HelperExecutable(policy)
		again := clierr.NewCommand(config.LoginWords).Arg(name)
		if run.urlPath {
			again = again.FlagValue("--url", serverURL)
			if run.typedCA != "" {
				again = again.FlagValue("--cacert", run.typedCA)
			}
		}
		err = clierr.New(clierr.CodeHelperHasNoCredential, clierr.Text(fmt.Sprintf(
			"credential helper %s has no credential for profile %s at %s: the helper must have one for that name and server, or create one; nothing was stored or recorded",
			clierr.ShellQuote(helper), clierr.ShellQuote(name), config.DisplayServerURL(serverURL)),
			clierr.Lead("; once it does, run: "), again.Flag("--from-helper")))
	}
	if err != nil {
		return runtime.Result{}, config.WithNotices(err, early)
	}
	var owner provider.TokenOwner
	if l.verify != nil {
		owner, err = l.verify(ctx, config.Effective{
			URL: serverURL, CA: conn.bytes, Token: bearer, ServerName: name,
			TLSRemedy: verifyTLSRemedy(run.urlPath, conn.fromEnvironment, name),
		})
		if err != nil {
			return runtime.Result{}, config.WithNotices(err, early)
		}
	}
	var createCA, createFingerprint string
	var pendingCA *config.PendingTrust
	switch {
	case run.created && run.savesCA:
		pendingCA = &config.PendingTrust{CA: run.caSelector, Fingerprint: run.caFingerprint}
	case run.created:
		createCA, createFingerprint = run.caSelector, run.caFingerprint
	}
	persist, err := config.PersistLoginInput{
		Name: name, CanonicalURL: serverURL, CAFromEnvironment: conn.fromEnvironment, MakeDefault: in.Bool("default"),
		OwnsEntry: run.created, CA: createCA, CAFingerprint: createFingerprint, PendingTrust: pendingCA,
		Provenance: token.ProvenanceUserSupplied, TokenUserID: owner.UserID, TokenLoginName: owner.LoginName, RecordOnly: true,
		Policy: policy, ObservedDeclaration: observed, Declaration: config.DeclarationFor(observed, "", policy),
		OpenStore: l.newStore,
		PreCheck:  l.commitPreCheck(run, snap, owner.UserID, "", token.ProvenanceUserSupplied),
	}.WithRecordableServerText()
	if err != nil {
		return runtime.Result{}, config.WithNotices(err, early)
	}
	out, perr := config.PersistLoginCredential(ctx, l.dir, persist)
	warnings := append(slices.Clone(early), out.Warnings...)
	if perr != nil {
		if cerr := ctx.Err(); cerr != nil {
			perr = cerr
		}
		return runtime.Result{}, config.WithNotices(perr, warnings)
	}
	if in.Bool("default") && !out.DefaultSet {
		warnings = append(warnings, clierr.Text("--default was not applied because the config file could not be written",
			clierr.Lead("; make it the default with: "), clierr.NewCommand("auth set-default-profile").Arg(name)))
	}
	res := runtime.Result{Kind: "LoginResult", Data: map[string]any{
		"server": name, "url": config.DisplayServerURL(serverURL), "defaultProfile": out.CurrentServer, "madeDefault": out.DefaultSet,
		"added": run.created, "verified": l.verify != nil, "residualTokens": []clierr.TokenFate{},
		"provenance": string(token.ProvenanceUserSupplied), "tokenUserId": owner.UserID, "tokenAuthConfig": "", "retiredTokens": []clierr.TokenRef(nil),
	}}
	res.Warnings = warnings
	tr := runtime.TextLines(fmt.Sprintf("logged in to %s (%s) with the credential the credential helper has; nothing was stored",
		name, config.DisplayServerURL(serverURL)), resultLines(name, run.created, out)...)
	res.Text, res.StyledText = tr.Text, tr.StyledText
	return res, nil
}

// commitPreCheck is the check under the config lock before a login writes:
// the profile and the CA of its server are still what the login verified
// against (snap), and the profile accepts a login of user through authConfig
// with a credential of kind.
func (l loginCmd) commitPreCheck(run loginRun, snap register.AuthSnapshot, user, authConfig string, kind clierr.Provenance) func(*config.Config) error {
	name, serverURL := run.name, run.serverURL
	return func(cfg *config.Config) error {
		if l.beforeCommitHook != nil {
			l.beforeCommitHook()
			// The hook stands in for a writer that lands inside the lock
			// window, after the primitive read the config: the drift check
			// below must see what it wrote, so re-read it.
			fresh, err := config.Load(config.FilePath(l.dir))
			if err != nil {
				return err
			}
			cfg = fresh
		}
		if !register.SnapshotMatchesCurrent(cfg, snap) {
			if run.created {
				return clierr.New(clierr.CodeConflict, fmt.Sprintf(
					"a profile named %s was created, or the CA of the profiles at %s changed, during this login; nothing was stored; run the command again",
					clierr.ShellQuote(name), config.DisplayServerURL(serverURL))).WithRetryable(true)
			}
			ce := clierr.New(clierr.CodeConflict, fmt.Sprintf("profile %q changed during login", name))
			if login, ok := config.LoginHintFor(name); ok {
				ce = ce.WithHintCommand(login)
			}
			return ce
		}
		if run.created {
			return nil
		}
		return profileIdentityError(name, serverURL, run.origin, run.typed, cfg.Entry(name), user, authConfig, kind)
	}
}

// resolveLoginToken returns the credential to store. Its provenance says
// where it came from: only a credential the provider sign-in flow produced
// needs no second verification round-trip, since a server-issued token is
// authenticated by construction.
func resolveLoginToken(ctx context.Context, server, caPEM string, newIdPClient func() *http.Client, in runtime.Input, p runtime.Prompter) (token.LoginCredential, error) {
	if in.Bool("token-stdin") {
		if in.String("auth-provider") != "" || in.String("auth-flow") != "" || in.String("ttl") != "" {
			return token.LoginCredential{}, clierr.New(clierr.CodeValidation,
				"--auth-provider/--auth-flow/--ttl apply to the provider sign-in flow and are incompatible with --token-stdin; "+
					"drop --token-stdin to use the provider flow, or drop the provider flags to paste/pipe a token")
		}
	}
	if in.Bool("no-verify") && (in.String("auth-provider") != "" || in.String("auth-flow") != "") {
		return token.LoginCredential{}, clierr.New(clierr.CodeValidation,
			"--no-verify has no effect on the provider sign-in flow, which is already authenticated by construction; "+
				"drop --no-verify, or drop the provider flags to skip verification for a pasted token")
	}

	var (
		cred token.LoginCredential
		err  error
	)
	switch {
	case in.Bool("token-stdin"):
		var pasted string
		pasted, err = p.ReadLine(ctx)
		cred = token.UserSupplied(pasted)
	// The provider flow is allowed without a TTY when --auth-provider is
	// explicitly named: the finer-grained gates already inside it (SAML's
	// NoInput check, basicAuth's per-prompt CanPrompt check, OAuth's lack of
	// any TTY requirement) are the real gate - mirroring how `auth get-token`
	// already runs its OAuth device-code/auth-code flows headlessly. Without
	// an explicit provider, the paste-or-provider menu itself needs a TTY.
	case p.CanPrompt() || in.String("auth-provider") != "":
		cred, err = promptForToken(ctx, server, caPEM, newIdPClient, in, p)
	default:
		return token.LoginCredential{}, clierr.New(clierr.CodeValidation, "token required; pipe it via --token-stdin, or run in a terminal")
	}
	if err != nil {
		// A typed clierr (from the provider flow, or an invalid menu pick) is
		// already the right error to surface - the io.EOF/generic mapping
		// below is for the plain-paste read paths only. An AcquireError
		// carries its own primary and all the cleanup evidence, so it is
		// surfaced whole.
		if _, ok := errors.AsType[*token.AcquireError](err); ok {
			return token.LoginCredential{}, err
		}
		if _, ok := errors.AsType[*clierr.Error](err); ok {
			return token.LoginCredential{}, err
		}
		if errors.Is(err, io.EOF) {
			return token.LoginCredential{}, clierr.New(clierr.CodeValidation, "no token provided; pipe it via --token-stdin, or enter it at the prompt")
		}
		return token.LoginCredential{}, clierr.New(clierr.CodeGeneric, "reading token: "+err.Error())
	}
	cred.Token = strings.TrimSpace(cred.Token)
	if cred.Token == "" {
		return token.LoginCredential{}, clierr.New(clierr.CodeValidation, "no token provided; pipe it via --token-stdin, or enter it at the prompt")
	}
	return cred, nil
}

// promptForToken offers the paste-or-provider choice: --auth-provider
// or --auth-flow already signal provider intent and skip straight to it,
// mirroring get-token's own explicit-flag shortcut past its provider menu.
// newIdPClient is a constructor, not a client: the identity-provider client
// is built only on the provider branches, so a pasted or piped token never
// pays for a transport it will not use.
func promptForToken(ctx context.Context, server, caPEM string, newIdPClient func() *http.Client, in runtime.Input, p runtime.Prompter) (token.LoginCredential, error) {
	if in.String("auth-provider") != "" || in.String("auth-flow") != "" {
		return resolveProviderLoginToken(ctx, server, caPEM, newIdPClient(), in, p)
	}
	p.Notice("1) paste an API token\n2) sign in via an identity provider")
	choice, err := p.Prompt(ctx, "Select [1]: ")
	if err != nil {
		return token.LoginCredential{}, err
	}
	switch strings.TrimSpace(choice) {
	case "", "1":
		pasted, err := p.PromptSecret(ctx, "Enter token (id:secret): ")
		return token.UserSupplied(pasted), err
	case "2":
		return resolveProviderLoginToken(ctx, server, caPEM, newIdPClient(), in, p)
	default:
		return token.LoginCredential{}, clierr.New(clierr.CodeAmbiguousSelection, "select 1 (paste) or 2 (identity provider); re-run and answer 1 or 2")
	}
}
