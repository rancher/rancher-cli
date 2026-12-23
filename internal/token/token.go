package token

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/credhelper"
	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/kube"
	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	loginURL        = "%s/v1-public/login"
	authProviderURL = "%s/v1-public/authproviders"
	authTokenURL    = "%s/v1-public/authtokens/%s"
)

const (
	deviceAuthFlow = "devicecode"
	authCodeFlow   = "authcode"
)

// AuthFlowValues is the list of values --auth-flow and its environment
// variables take, in the order every command declares them. It returns a new
// slice.
func AuthFlowValues() []string {
	return []string{deviceAuthFlow, authCodeFlow}
}

var samlProviders = map[string]bool{
	"pingProvider":        true,
	"adfsProvider":        true,
	"keyCloakProvider":    true,
	"oktaProvider":        true,
	"shibbolethProvider":  true,
	"genericSAMLProvider": true,
}

var oauthProviders = map[string]bool{
	"azureADProvider": true,
}

var supportedAuthProviders = map[string]bool{
	"localProvider":           true,
	"freeIpaProvider":         true,
	"openLdapProvider":        true,
	"activeDirectoryProvider": true,
	"pingProvider":            true,
	"adfsProvider":            true,
	"keyCloakProvider":        true,
	"oktaProvider":            true,
	"shibbolethProvider":      true,
	"genericSAMLProvider":     true,
	"azureADProvider":         true,
}

type loginInput struct {
	server       string
	authProvider string
	// configName is the id of the auth config the sign-in uses: the chosen
	// entry's id in the server's provider list, which both login requests
	// send as configName. Empty when the entry has no id, and then none is sent.
	configName string
	// authConfig is the name messages give the chosen auth config: its id,
	// or the provider name of its type when the entry has no id.
	authConfig string
	// exactAuthConfig makes authProvider match an auth config by its exact
	// name only: no provider type or provider name, which another auth config
	// can share. A call with --user-id and --auth-provider sets it, since the
	// token it makes must be made through that one auth config.
	exactAuthConfig bool
	// notice, when set, is said once, right before the sign-in's first
	// prompt or notice that asks someone to act (see signInStarts).
	notice          clierr.Filtered
	authFlow        string
	usernameDefault string
	// caFlag is the CA flag of the command that runs the sign-in, with its
	// dashes, for example --cacert. The caller sets it on every path and a
	// sign-in with none is refused; messages about the identity provider's
	// certificate name it to say the flag does not reach the provider.
	caFlag string
	// responseType is the shape the login request asks Rancher for. Empty
	// is the kubeconfig form the legacy shim without --cluster asks for; the
	// sign-ins that create their own tokens ask for json.
	responseType string
	// description is the description every token this login creates
	// carries. Empty creates an unmarked token.
	description string
	// idpClient dials the identity provider's OAuth endpoints. It trusts the
	// operating system store, never the Rancher entry's CA: the entry's
	// trust must not extend to a third-party origin, and a self-signed
	// Rancher must not break a publicly trusted provider.
	idpClient *http.Client
	// beforeSignIn, when set, runs once, right before the sign-in's first
	// prompt or notice that asks someone to act (see signInStarts).
	beforeSignIn func()
	// openPage opens a sign-in page in the browser; nil is the default
	// opener, as nil idpClient is the production client of the caller.
	openPage openBrowserFunc
}

// signInStarts says the sign-in's notice and runs the hook, each if there
// is one, at most once. Each sign-in flow calls it right before the first
// prompt or notice that asks someone to act, so neither runs for a sign-in
// that refuses first.
func (in *loginInput) signInStarts(p runtime.Prompter) {
	if n := in.notice; !n.IsEmpty() {
		in.notice = clierr.Filtered{}
		p.Notice(n.Marked())
	}
	f := in.beforeSignIn
	if f == nil {
		return
	}
	in.beforeSignIn = nil
	f()
}

// authConfigName is the name a message gives the sign-in's auth config.
func (in *loginInput) authConfigName() string {
	if in.authConfig != "" {
		return in.authConfig
	}
	return providerName(in.authProvider)
}

// runParams carries the resolved flag values for a get-token invocation.
// tokenCmd.run builds it from the Input's flag reads; the legacy token shim
// builds it directly, bypassing the flag layer.
//
// ProbedKey records the cache key already probed by the caller's fast path
// (run's flag-only probe or the shim's pre-probe). runWithParams skips its
// own cache check when its resolved key equals ProbedKey, preventing a double
// "cache read failed" notice on a real store error.
// ProbedNoticed is true when the fast-path probe fired a "cache read failed"
// notice - a real (non-ErrNoToken) store error. When true, the resolved-key
// re-check is quiet so the notice fires exactly once (not zero times: a clean
// miss on the flag key does NOT suppress a distinct error on the resolved key).
//
// legacyShim marks the caller as the legacy token shim - the one structural
// fact behind every shim-only behavior, folded into a single field so a
// caller cannot compile with some of the behaviors and not the others. Only
// shim.go (same package) sets it. It drives:
//   - no environment lookups (forwarded as the ignoreCurrentContext parameter of
//     resolveConn/storedTokenForServer), the gate for the shim's "driven
//     purely by the flags Rancher's kubeconfig template supplies"
//     principle: an absent --server is rejected rather than filled from
//     RANCHER_CLI_URL, an empty --cluster stays unscoped, and stored-login
//     selection ignores wantName (the shim's Name is a cache-slot label, not
//     an entry-name preference).
//   - zero-expiry caching: a created token that carries no expiry is cached
//     (never-expiring on the legacy path); the native path refuses to.
//   - legacy cache slots: a config.LegacyCachePrefix Name passes
//     runWithParams's reservation guard; every other caller is blocked.
//
// SkipVerify is the legacy token shim's --skip-verify, which only the shim
// sets: a new sign-in does not verify the server, and a stored login is
// still sent only over a connection that verifies the server, except for a
// plugin login entry that has no saved CA and whose login came from a
// sign-in that did not verify the server (see callClients). The native
// surface has no skip-verify flag anywhere; pin the CA instead.
type runParams struct {
	Server, Name, Cluster, AuthProvider, AuthFlow, CACert string
	// UserID is --user-id: the Rancher user every token the call hands
	// kubectl must belong to; "" for none. It is part of the cache key.
	UserID          string
	SkipVerify      bool
	UsernameDefault string
	ProbedKey       string
	ProbedNoticed   bool
	// ProbedDue says the probe of ProbedKey found a record that needs a
	// check with the server, which only the resolved path can make: the
	// key is read again there although it was probed.
	ProbedDue  bool
	legacyShim bool
}

// authConfigOfCall is the auth config the call's tokens must be made
// through: its --auth-provider with --user-id. Without --user-id the flag
// only chooses the sign-in's auth config, and nothing is checked.
func (p runParams) authConfigOfCall() string {
	if p.UserID == "" {
		return ""
	}
	return p.AuthProvider
}

// exactAuthConfig reports whether the call's --auth-provider is matched as
// an auth config's exact name: it is, with --user-id.
func (p runParams) exactAuthConfig() bool {
	return p.authConfigOfCall() != ""
}

type typedProvider interface {
	GetType() string
	GetID() string
}

// unsupportedProvidersRFE is the server change that would let the CLI log
// in with the code-exchange providers (GitHub and the like): the server
// holds their client secrets, so the CLI cannot complete the exchange.
const unsupportedProvidersRFE = "rancher/rancher#57034"

type tokenCmd struct {
	dir   string
	store config.CredStore
	// anchor is what every cache hit in this invocation is judged
	// against: the directory, the binding stamp read before the config
	// load, and that load's Config. It is built by the caller, not here,
	// so the stamp provably precedes the load; a nil anchor is a miss.
	anchor *config.CacheAnchor
	// openStore resolves the store the plugin-created login persists
	// through, from the policy read under the config lock; nil means
	// config.OpenStoreWithNotice. Tests inject a failing store.
	openStore func(policy, dir string) (config.CredStore, string, error)
	// newClient builds the client every Rancher request goes through; nil
	// means httpx.New. Tests inject a client bound to an in-memory server
	// so the whole invocation can run on a fake clock.
	newClient func(httpx.Options) (*http.Client, error)
	// newDirectClient builds the client the direct-endpoint probe uses
	// from the exec cluster's rest.Config; nil means kube.HTTPClient. The
	// probe builds its own client, so the Rancher seam cannot reach it.
	newDirectClient directClientFactory
	// resolved is the identification the connection was set up under, when
	// this call read config.yaml to choose the CA. The credential lookup
	// reads config.yaml again; if it identifies another entry the file
	// changed between the two reads, and the call stops rather than pair one
	// entry's trust with another's login.
	resolved entryChoice
	// user is the call's --user-id with what its remedies name, set with
	// resolved: every token the call hands kubectl must be that user's.
	user userCheck
	// recheck is what the check of a cached token needs of the call; set by
	// runWithParams before the first read of the cache, nil elsewhere.
	recheck *recheckCall
	// openPage opens a sign-in page in the browser, beside the identity
	// provider client of the plugin login; nil is the default opener.
	openPage func(pageURL string) error
}

// clientFor is newClient or its production default. opts.WrapTransport
// reaches an injected client too, when that client has a transport to wrap:
// a client with none keeps none, so a test that injects one cannot fall
// through to http.DefaultTransport.
func (t tokenCmd) clientFor(opts httpx.Options) (*http.Client, error) {
	if t.newClient == nil {
		return httpx.New(opts)
	}
	client, err := t.newClient(opts)
	if err != nil || client == nil || opts.WrapTransport == nil || client.Transport == nil {
		return client, err
	}
	wrapped := *client
	wrapped.Transport = opts.WrapTransport(client.Transport)
	return &wrapped, nil
}

// clusterFlag is the shared --cluster declaration with this command's own
// description. The flag is optional: --user-id alone asks for a token for
// Rancher itself, and clusterRequiredError refuses the call with neither.
func clusterFlag() runtime.ArgSpec {
	f := engine.ClusterFlag(false, false)
	f.Desc = "cluster `id|name` to create the exec-credential token for; required unless --user-id is given"
	return f
}

// clusterRequiredError is the refusal for a call with neither --cluster nor
// --user-id. server is the typed --server. When it is not empty the message
// says what the hint lists and shows the server as scheme and host only: the
// value can carry a password; the raw text is never written.
func clusterRequiredError(server string) error {
	msg := engine.ClusterRequiredPlainMessage + ", or --user-id for a token for Rancher itself"
	if shown := config.DisplayServerURL(server); shown != "" {
		msg += "; the command in the hint lists the clusters of the server that command connects to, and --server (" + shown + ") does not change that"
	}
	return inKubeconfig(engine.ClusterRequiredError(msg))
}

// callerCAFlagMissing is the refusal for a sign-in whose caller left out
// its CA flag name (field), which only a mistake in the code can do: the
// text of a certificate refusal would name no flag.
func callerCAFlagMissing(field string) error {
	return withMarker(clierr.New(clierr.CodeGeneric, "internal error: "+field+" is empty; the caller must set it to its CA flag, such as --cacert"), errNoFixInKubeconfig)
}

// caFlagName is the CA flag the command takes, with its dashes: --cacerts for
// the legacy token command (shim), --cacert for every other one.
func caFlagName(shim bool) string {
	if shim {
		return "--cacerts"
	}
	return "--cacert"
}

// tlsRemedyFor words a certificate failure for auth get-token and the
// legacy rancher token: neither names a command, because kubectl runs them
// from a kubeconfig. shim selects the legacy command's --cacerts.
func tlsRemedyFor(from config.CASource, shim bool) tlstrust.Remedy {
	flag := caFlagName(shim)
	r := tlstrust.Remedy{URL: "--server", Fix: flag}
	switch {
	case from.Kind == config.CASourceVariable:
		r.CA = "; the CA came from " + config.EnvCACert + " - pass " + config.CAFileArg(flag) + ", or unset " +
			config.EnvCACert + ", or set it to the server's CA; " + config.CAFileMeaning
	case shim:
		r.CA = " and pass it with " + flag
	default:
		r.CA = " and pass it with " + flag + " (a kubeconfig the CLI wrote also carries the CA in " +
			"certificate-authority-data: save the CA for the profiles at the server and write that kubeconfig again)"
	}
	return r
}

// directClientFor is newDirectClient or its production default.
func (t tokenCmd) directClientFor() directClientFactory {
	if t.newDirectClient != nil {
		return t.newDirectClient
	}
	return kube.HTTPClient
}

// NewTokenCommand builds `auth get-token`. anchor pairs the binding stamp
// read before the caller's config load with that load's Config; a nil one
// makes every cache hit a miss, which is the answer for a config.yaml the
// caller could not read.
func NewTokenCommand(dir string, store config.CredStore, anchor *config.CacheAnchor) runtime.Command {
	return &tokenCmd{dir: dir, store: store, anchor: anchor}
}

// anchorStamp is the binding stamp the invocation read before its first config
// load, "" for a command built without an anchor. A config load of the call
// passes it to config.LoadForPlugin: the empty config of an ignored file
// carries it.
func (t tokenCmd) anchorStamp() string {
	if t.anchor == nil {
		return ""
	}
	return t.anchor.Stamp
}

// cacheDir is the directory a record this invocation writes is bound to:
// the canonical value the anchor already resolved, so the write and every
// later read compare the same form. A command built without an anchor -
// a test, a direct construction - resolves it once here instead.
func (t tokenCmd) cacheDir() string {
	if t.anchor != nil {
		return t.anchor.Dir
	}
	return config.CanonicalDir(t.dir)
}

func (tokenCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:        "auth get-token",
		Usage:       "Authenticate and print a kubeconfig ExecCredential",
		CommandType: runtime.Local,
		Flags: []runtime.ArgSpec{
			{Name: "server", Type: "string", Desc: "Rancher server `url`", Env: []string{"RANCHER_CLI_URL"}},
			clusterFlag(),
			{Name: "name", Type: "string", Desc: "stored server `name` to use"},
			{Name: "auth-provider", Type: "string", Desc: "auth config `name` to sign in with (for example corp-ldap); with --user-id it must be the auth config's exact name, and only tokens made through it are used; without --user-id a provider name or type such as openldap also works, and with several matches the CLI asks, or lists them in the error"},
			{Name: "auth-flow", Type: "string", Enum: AuthFlowValues(), Desc: "identity-provider `flow`", Env: []string{config.EnvOAuthAuthFlow, config.EnvLegacyOAuthAuthFlow}},
			{Name: "cacert", Type: "string", Desc: "PEM CA bundle, a `path` or the literal PEM", Env: []string{"RANCHER_CLI_CACERT"}},
			{Name: userIDFlag, Type: "string", Desc: "Rancher user `id` the token must belong to; with it, --cluster may be omitted for a token for Rancher itself"},
		},
		ServerAccess: runtime.ServerAccessWrite,
		Auth:         true,
		Examples: []string{
			"rancher auth get-token --server https://rancher.example.com --cluster c-1 --name prod",
			"rancher auth get-token --server https://rancher.example.com --cluster c-1 --name prod-c-1 --user-id u-abc12",
			"rancher auth get-token --server https://rancher.example.com --cluster c-1 --user-id u-abc12",
		},
		// The exec-credential plugin's stdout is a bare ExecCredential object
		// kubectl parses directly - no envelope exists to vary with -o. table
		// (the default) and json are the two forms this command has ever
		// honored; every other value is now rejected pre-Plan instead of
		// being silently ignored.
		OutputPolicy: runtime.OutputPolicy{AllowedFormats: []string{"table", "json"}},
		Shape:        runtime.ShapeExecJSON,
		// kubectl runs the plugin with the directory its exec entry names,
		// which the operator's shell does not carry.
		RemedyConfigDir: true,
		// --server may be a URL with a password typed into it, and a flag
		// left without its value takes the next word.
		SecretInput: true,
		// A file Rancher wrote carries no env, and the environment that
		// ran kubectl chose its directory, which a remedy run in the same
		// environment resolves too.
		RemedyConfigDirUnless: func(in runtime.Input) bool {
			return in.String(userIDFlag) != "" && in.String("name") == ""
		},
	}
}

func (t tokenCmd) Execute(ctx context.Context, in runtime.Input, p runtime.Prompter) (runtime.Result, error) {
	res, err := t.run(ctx, in, p)
	return res, classifyPluginError(err)
}

func (t tokenCmd) run(ctx context.Context, in runtime.Input, p runtime.Prompter) (runtime.Result, error) {
	name := in.String("name")
	// Reject the reserved prefix before any cache read so a warm legacy:-slot
	// entry is never served by the native command. The runWithParams guard
	// below covers callers that bypass run() (e.g. future direct callers).
	if config.IsLegacyCacheSlot(name) {
		return runtime.Result{}, withMarker(clierr.New(clierr.CodeValidation,
			"--name values starting with '"+config.LegacyCachePrefix+"' are reserved for the legacy token shim's cache slots; use a different name"), errFixInKubeconfig)
	}
	if config.IsUserIDCacheSlot(name) {
		return runtime.Result{}, userIDPrefixRefused()
	}

	// Checked before the cache probe: the value is part of the key.
	userID, err := readUserID(in)
	if err != nil {
		return runtime.Result{}, err
	}
	// Checked with the user id, before the cache probe: the value is part of
	// the key.
	authConfig, err := readAuthConfig(in, userID)
	if err != nil {
		return runtime.Result{}, err
	}
	// Require --cluster, unless --user-id asks for a token for Rancher
	// itself, BEFORE the cache probe, not only in resolveConn: a
	// still-valid cache entry keyed with an empty cluster component would
	// otherwise be served without ever reaching resolveConn's check - a
	// token returned for a cluster the caller didn't name. No flag is
	// required to the pipeline, which refuses a typed empty value, so this
	// is the only guard for a missing one. The shim keeps its unscoped path
	// via runWithParams, which run() never fronts for it.
	switch {
	case in.String("cluster") == "" && in.IsSet("cluster"):
		return runtime.Result{}, inKubeconfig(runtime.EmptyValueError("cluster"))
	case in.String("cluster") == "" && userID == "":
		return runtime.Result{}, clusterRequiredError(in.String("server"))
	}

	flagServer := in.String("server")
	var flagKey string
	var noticed, flagDue bool
	// The flag-only fast path serves a cached credential without reading
	// its readiness record; with a cluster entry in KUBERNETES_EXEC_INFO
	// the resolved path must decide whether that endpoint still needs a
	// probe, so the fast path is skipped.
	// A malformed value takes the resolved path too, where its warning
	// is attached to whatever that path returns.
	if ec, err := loadExecCluster(); err == nil && ec == nil {
		var r runtime.Result
		var hit bool
		var perr error
		flagKey, noticed, r, hit, flagDue, perr = t.probeFlagCache(name, flagServer, in.String("cluster"), userID, authConfig, p)
		if perr != nil {
			return runtime.Result{}, perr
		}
		if hit {
			return r, nil
		}
	}

	res, err := t.runWithParams(ctx, runParams{
		Server:        flagServer,
		Name:          name,
		Cluster:       in.String("cluster"),
		AuthProvider:  in.String("auth-provider"),
		AuthFlow:      in.String("auth-flow"),
		CACert:        in.String("cacert"),
		UserID:        userID,
		ProbedKey:     flagKey,
		ProbedNoticed: noticed,
		ProbedDue:     flagDue,
	}, p)
	if err != nil {
		return res, t.withStoreConflictSteps(err, flagServer, name, in.String("cluster"))
	}
	return res, nil
}

// emptyTokenMessage is the refusal of a sign-in that returned no token.
const emptyTokenMessage = "authentication returned an empty token; check the auth config and credentials"

// runWithParams runs the full get-token flow (config resolution, cache,
// auth) from an already-populated runParams. tokenCmd.run calls it after the
// flag fast path; the legacy token shim calls it directly.
func (t tokenCmd) runWithParams(ctx context.Context, params runParams, p runtime.Prompter) (_ runtime.Result, err error) {
	// Reject any --name starting with the legacy prefix unless the caller is
	// the shim (legacyShim, an unexported field only shim.go sets). This
	// guard lives here - not just in run() - so every runWithParams caller is
	// protected, not only the CLI-flag path.
	if config.IsLegacyCacheSlot(params.Name) && !params.legacyShim {
		return runtime.Result{}, withMarker(clierr.New(clierr.CodeValidation,
			"--name values starting with '"+config.LegacyCachePrefix+"' are reserved for the legacy token shim's cache slots; use a different name"), errFixInKubeconfig)
	}
	if config.IsUserIDCacheSlot(params.Name) {
		return runtime.Result{}, userIDPrefixRefused()
	}

	// Full resolution (config + CA disk I/O): required to authenticate on a miss
	// and to build the definitive cache key when --server was not provided.
	server, caPEM, clusterID, caSource, caFrom, choice, err := t.resolveConnWithCA(params.Server, params.Cluster, params.CACert, params.Name, params.UserID, params.legacyShim)
	if err != nil {
		return runtime.Result{}, err
	}
	// The canonical identity of the resolved server: both the definitive
	// cache key and the subsequent cache write use it. connectionTarget
	// refused every server that fails the check or whose scheme is not http
	// or https, so the verdict is not asked again here.
	serverID, _ := credhelper.CheckServerURL(server)
	cacheKey := config.CacheKeyFor(params.Name, serverID, clusterID, params.UserID, params.authConfigOfCall())

	// The endpoint kubectl is about to use, when the kubeconfig asked
	// kubectl to say: a direct endpoint gets the readiness wait, the
	// Rancher proxy needs none.
	// A token for Rancher itself has no cluster, so no direct endpoint to
	// wait for.
	unscoped := params.UserID != "" && clusterID == ""
	ec, ecErr := loadExecCluster()
	var directTarget *execCluster
	if ec != nil && !unscoped && !isRancherProxy(ec.server, server, clusterID) {
		directTarget = ec
	}
	var loginWarnings []string
	// attempt is set when this run replaces a cached token the server
	// refused.
	var attempt *replacement
	// signIn is set when this invocation signed in to create a cluster
	// token (token reuse off).
	var signIn *clusterSignIn
	if ecErr != nil {
		loginWarnings = append(loginWarnings, execInfoEnv+" could not be read ("+ecErr.Error()+"); not waiting for the direct endpoint")
	}

	clients := t.callClients(server, caPEM, caFrom, params)
	t.recheck = &recheckCall{base: server, clusterID: clusterID, identity: serverID, clients: clients, newDirectClient: t.directClientFor()}
	switch {
	case params.Name == "" && params.UserID == "":
		p.Notice("caching disabled: no --name; each call re-authenticates")
	default:
		// Skip the re-check when the caller already probed this exact key (run's
		// flag fast path or the shim's pre-probe): probing the same key twice would
		// double any "cache read failed" notice on a real store error.
		// When the keys differ (e.g. cluster sourced from config, not from flags),
		// this is the first probe for the resolved key. quiet is set only when the
		// fast-path probe NOTICED a real store error (ProbedNoticed) - a clean miss
		// on the flag key must NOT suppress a distinct error on the resolved key,
		// which would degrade the invariant from "exactly once" to "zero notices".
		if cacheKey != params.ProbedKey || params.ProbedDue {
			quiet := params.ProbedNoticed
			ans, hit, qerr := t.cachedResultQ(ctx, cacheKey, quiet, p, directTarget, params.Name)
			if qerr != nil {
				return runtime.Result{}, qerr
			}
			if hit && ans.Replace == nil {
				r := ans.Result
				r.Warnings = append(r.Warnings, loginWarnings...)
				return r, nil
			}
			if hit {
				// One run at a time replaces the token of a key. The lock stays
				// taken to the end of the run, and the record is read again once
				// it is taken: another run may have replaced it.
				att, release, served, lerr := t.beginReplacement(ctx, cacheKey, quiet, p, directTarget, params.Name)
				if lerr != nil {
					return runtime.Result{}, lerr
				}
				if served != nil {
					release()
					r := *served
					r.Warnings = append(r.Warnings, loginWarnings...)
					return r, nil
				}
				defer release()
				attempt = att
				if attempt != nil {
					// A run that ends without a token and was not cancelled
					// moves the refused record away. The next run starts as a
					// run with no cached token. A cancelled run leaves it for the
					// next one.
					defer func() {
						if err != nil && !attempt.finished && ctx.Err() == nil {
							t.endWithoutToken(attempt, p)
						}
					}()
				}
			}
		}
	}

	input := &loginInput{
		server:          server,
		authProvider:    params.AuthProvider,
		exactAuthConfig: params.exactAuthConfig(),
		authFlow:        params.AuthFlow,
		usernameDefault: params.UsernameDefault,
		caFlag:          caFlagName(params.legacyShim),
		openPage:        t.openPage,
	}

	// The sign-in client is built here, before the stored login is read, as
	// the call's client always was. For a call without --skip-verify it is the
	// verified client, so a CA that does not parse fails the call before any
	// request; with --skip-verify it reads no CA, and a CA that does not parse
	// fails only the verified client of a stored login.
	signInHTTPClient, err := clients.signInClient()
	if err != nil {
		return runtime.Result{}, err
	}

	t.resolved = choice
	t.user = userCheck{userID: params.UserID, authConfig: params.authConfigOfCall(), clusterID: clusterID, serverID: serverID, caSource: caSource, caFrom: caFrom}
	rancherToken, facts, binding, err := t.storedCredToken(ctx, clients, server, clusterID, params.Name, params.legacyShim, p)
	// The user the entry the --name identified records, and the auth config it
	// records, are what every token of this call is checked against, beside
	// --user-id.
	t.user.entry, t.user.entryUser, t.user.entryAuthConfig = facts.entry, facts.entryUser, facts.entryAuthConfig
	// The plugin-created login runs for an invocation that names a cluster
	// or a user, whose token it checks. The legacy shim without --cluster
	// keeps creating the unscoped kubeconfig token from the sign-in. A call
	// that keeps no plugin login signs in as the sign-in lane below does.
	pluginLane := (clusterID != "" || params.UserID != "") && facts.reuseOn && !facts.noPluginLogin
	// An unsettled login counts as a clean miss for this one decision, and
	// only here: parallel kubectl calls made while an operator's login is
	// running must queue on the plugin login's own lock rather than each
	// fail, and the lane re-reads the credential after that lock, where the
	// error is terminal again. A credential another config directory
	// replaced is never a miss anywhere.
	if (errors.Is(err, errNoStoredCredential) || isLoginIncomplete(err)) && pluginLane {
		// A clean miss with the setting on: the plugin-created login. It
		// returns errNoStoredCredential itself when the setting was turned
		// off while it waited for the flock, which the switch below then
		// handles as today's scoped interactive login.
		var pluginWarnings []string
		rancherToken, pluginWarnings, err = t.pluginLogin(ctx, t.pluginInput(server, serverID, caPEM, clusterID, clients, params), p)
		loginWarnings = append(loginWarnings, pluginWarnings...)
	}
	if rej, ok := errors.AsType[*pluginCredentialRejected](err); ok {
		if pluginLane {
			// A rejected plugin-created login: one refresh under the flock.
			in := t.pluginInput(server, serverID, caPEM, clusterID, clients, params)
			in.refreshEntry = rej.name
			in.rejectedOverVerified = isRejectedOverVerified(err)
			var pluginWarnings []string
			rancherToken, pluginWarnings, err = t.pluginLogin(ctx, in, p)
			loginWarnings = append(loginWarnings, pluginWarnings...)
		} else {
			// No cluster to scope a refreshed login to: this invocation
			// takes the interactive login the rejection always falls back to.
			err = markRejection(errStoredCredentialRejected, isRejectedOverVerified(err))
		}
	}
	switch {
	case errors.Is(err, errNoStoredCredential), errors.Is(err, errStoredCredentialRejected):
		// Built only when a live login is needed: the cached-credential
		// path, the steady state under kubectl's exec plugin, never dials
		// an identity provider.
		input.idpClient = httpx.NewExternal(httpx.DefaultTimeout)
		client := signInHTTPClient
		if isRejectedOverVerified(err) {
			// The server rejected a stored login sent over a verified
			// connection: the sign-in verifies the server too.
			var cerr error
			if client, cerr = clients.verified(clients.callRemedy()); cerr != nil {
				return runtime.Result{}, cerr
			}
		}
		// This lane is taken only when the plugin-created login is not,
		// so a sign-in here keeps no login credential.
		call := noTerminalCall{name: params.Name, clusterID: clusterID, serverURL: serverID, caCert: caSource, caFrom: caFrom, shim: params.legacyShim, userID: params.UserID, entryUser: t.user.entryUser, authConfig: t.user.wantAuthConfig()}
		if clusterID != "" || params.UserID != "" {
			// The sign-in creates the cluster token itself, with the login
			// token it just created as bearer, and deletes that login token.
			// A call with --user-id and no cluster takes this lane too, with
			// no cluster: its token comes from a create response, which names
			// the owner and the auth config the call is checked against.
			si, serr := signInForClusterToken(ctx, client, input, clusterID, p)
			if serr != nil {
				return runtime.Result{}, t.withNoTerminalRemedies(serr, call)
			}
			signIn = &si
			fresh := newFreshToken(si.Cluster, client, kube.BaseURL(server), si.Cluster.Bearer)
			if t.user.want() != "" {
				if oerr := t.user.checkSignInOwner(ctx, client, kube.BaseURL(server), si.Cluster, fresh); oerr != nil {
					return runtime.Result{}, si.withSignInFate(oerr, loginWarnings)
				}
			}
			rancherToken = Token{Token: si.Cluster.Bearer, ExpiresAt: si.Cluster.ExpiresAt, fresh: fresh, binding: binding}
			break
		}
		// A token no cluster scopes - the legacy shim without --cluster -
		// is the sign-in's own kubeconfig token.
		var res SessionAcquireResult
		res, err = loginAndGenerateCred(ctx, client, input, p)
		if err == nil && res.Create.Outcome == CreateUnknown {
			// A 201 whose body shows no token: the server may have created one.
			err = withMarker(clierr.New(clierr.CodeAuth, emptyTokenMessage), errNoFixInKubeconfig)
		}
		if err != nil {
			if res.Create.Outcome == CreateUnknown {
				err = unknownCreateError(err)
			}
			return runtime.Result{}, t.withNoTerminalRemedies(err, call)
		}
		// The interactive login's token has no parent bearer: it deletes
		// itself if the wait below is cancelled.
		fresh := newFreshToken(res.Create, client, kube.BaseURL(server), res.Create.Bearer)
		rancherToken = Token{Token: res.Create.Bearer, ExpiresAt: res.Create.ExpiresAt, fresh: fresh, binding: binding, loginToken: res.Create.Bearer, loginClient: client, loginIsNew: true}
	case err != nil:
		// The plugin-created login reaches the same sign-in prompts.
		return runtime.Result{}, t.withNoTerminalRemedies(err, noTerminalCall{name: params.Name, clusterID: clusterID, serverURL: serverID, caCert: caSource, caFrom: caFrom, shim: params.legacyShim, keepsLogin: pluginLane, userID: params.UserID, entryUser: t.user.entryUser, authConfig: t.user.wantAuthConfig()})
	}
	if strings.TrimSpace(rancherToken.Token) == "" {
		return runtime.Result{}, withMarker(clierr.New(clierr.CodeAuth, emptyTokenMessage), errNoFixInKubeconfig)
	}

	var tokenExpiry time.Time
	if rancherToken.ExpiresAt != "" {
		tokenExpiry, err = time.Parse(time.RFC3339, rancherToken.ExpiresAt)
		if err != nil {
			perr := withMarker(clierr.New(clierr.CodeGeneric, "parsing token expiry: "+err.Error()), errNoFixInKubeconfig)
			if signIn != nil && rancherToken.fresh != nil {
				// The sign-in's token is not handed over: it is deleted with
				// its own bearer, and the error reports it and the login
				// token.
				out := revokeRefused(ctx, rancherToken.fresh)
				msg := perr.Message + "; " + signInRevokedClause("the token the sign-in created", rancherToken.fresh.create.Ref, out, rancherToken.fresh.leftover())
				perr = perr.WithMessage(msg).WithDetails(fateDetails(rancherToken.fresh, out))
				return runtime.Result{}, signIn.withSignInFate(perr, loginWarnings)
			}
			return runtime.Result{}, perr
		}
	}

	// A token this invocation created is accepted by a direct endpoint
	// only after Rancher has synced it there; wait for that endpoint to
	// authenticate it before kubectl uses it. One wait, whichever producer
	// made the token; a cached token skips it.
	//
	// A replacement attempt checks every new token this way, the stored
	// login token itself included, and a wait that ends after a 401 refuses
	// the token.
	markReady := false
	var newAnswer config.RefusedAnswer
	if directTarget != nil && (rancherToken.fresh != nil || attempt != nil) {
		ready, refused, werr := waitDirectReady(ctx, directTarget, rancherToken.Token, directWaitBound, t.directClientFor())
		switch {
		case werr == nil && ready:
			markReady = true
		case werr == nil && refused && attempt != nil:
			newAnswer = config.AnswerUnauthorizedAtEndpoint
		case werr == nil:
			loginWarnings = append(loginWarnings, directNotReadyWarning(config.DisplayServerURL(directTarget.server), params.Name))
		default:
			if unavailable, ok := errors.AsType[*directProbeUnavailable](werr); ok {
				loginWarnings = append(loginWarnings, fmt.Sprintf("the direct endpoint %s cannot be probed (%v); the credential is returned without waiting for it", config.DisplayServerURL(directTarget.server), unavailable.err))
				break
			}
			if rancherToken.fresh == nil {
				// No token of this run's making: nothing is revoked.
				return runtime.Result{}, withMarker(clierr.New(clierr.CodeGeneric, "cancelled while waiting for the Authorized Cluster Endpoint to accept the new credential").WithCause(werr), errNoFixInKubeconfig)
			}
			// The caller cancelled: the token that would now be orphaned
			// is revoked with the bearer that created it, detached from the
			// cancellation and bounded, and reported.
			cctx, ccancel := cleanupContext(ctx)
			out := rancherToken.fresh.cleanup(cctx)
			ccancel()
			cancelled := directWaitCancelled(werr, rancherToken.fresh, out)
			if signIn != nil {
				return runtime.Result{}, signIn.withSignInFate(cancelled, loginWarnings)
			}
			return runtime.Result{}, cancelled
		}
	}

	if attempt != nil {
		if directTarget == nil {
			answer, cerr := t.checkNewToken(ctx, rancherToken.Token)
			if cerr != nil {
				return runtime.Result{}, t.newTokenCheckCancelled(ctx, cerr, rancherToken, signIn, loginWarnings)
			}
			newAnswer = answer
		}
		out, winner, ferr := t.finishReplacement(ctx, attempt, replaceInput{
			key: cacheKey, token: rancherToken, expiry: tokenExpiry, name: params.Name, serverID: serverID, clusterID: clusterID,
			answer: newAnswer, legacyShim: params.legacyShim, markReady: markReady, direct: directTarget,
		}, p)
		if ferr != nil {
			if signIn != nil {
				ferr = signIn.withSignInFate(ferr, loginWarnings)
			}
			return runtime.Result{}, ferr
		}
		if out == replaceServeWinner {
			winner.Warnings = append(winner.Warnings, loginWarnings...)
			return winner, nil
		}
	} else if params.Name != "" || params.UserID != "" {
		switch {
		case tokenExpiry.IsZero() && !params.legacyShim:
			// A zero expiry would be cached and read back as never-expiring
			// (GetCachedCred only evicts a past, non-zero expiry) - never
			// cache an immortal stale token on the native path. The legacy
			// `token` shim opts in: the legacy CLI cached these
			// indefinitely, and the read path already treats zero expiry
			// as never-expiring.
			p.Notice("not caching: the new token has no expiry")
		case rancherToken.noDiskCache:
			// A credential-helper short-lived token served through the legacy
			// fallback is memory-only by contract - never write it to disk.
			p.Notice("not caching: the credential helper serves this token from memory only")
		default:
			if t.writeCacheRecord(cacheKey, rancherToken, tokenExpiry, params.Name, serverID, clusterID, p) && markReady {
				if _, merr := t.store.MarkCachedCredReady(cacheKey, rancherToken.Token, directTarget.fingerprint); merr != nil {
					p.Notice("cache readiness write failed: " + merr.Error())
				}
			}
		}
	}

	if signIn != nil {
		// A login token that outlives the call is listed with how it ends.
		if w := signIn.warning(); w != "" {
			loginWarnings = append(loginWarnings, w)
		}
	}
	if rancherToken.loginToken != "" && rancherToken.loginClient != nil {
		// The call got its credential: the install id request after the
		// run carries the login token the call holds, never the token
		// handed to kubectl, over the client that token may be sent over.
		origin := kube.BaseURL(server)
		httpx.RegisterInstallIDFetcher(origin, provider.InstallIDFetch(rancherToken.loginClient, origin, rancherToken.loginToken), rancherToken.loginIsNew)
	}
	return runtime.Result{Raw: true, Kind: "ExecCredential", Warnings: loginWarnings, Data: newExecCredential(rancherToken.Token, tokenExpiry)}, nil
}

// writeCacheRecord writes the cache record for a credential this
// invocation made, under the binding the token carries, and reports
// whether it did. Every record the plugin writes passes through here: the
// store check first, then the write, which refuses a binding whose load
// showed any entry it is bound to with its cache writes paused. A record
// that is not written is a notice, never an error, except for a call its
// lookup refuses, which writes nothing and says nothing; the credential is
// returned either way.
func (t tokenCmd) writeCacheRecord(key string, tok Token, expiry time.Time, name, serverID, clusterID string, p runtime.Prompter) bool {
	b, verdict := bindingToWrite(tok, serverID, p)
	if verdict != bindingWritable {
		return false
	}
	err := t.store.SetCachedCred(key, tok.Token, expiry, name, serverID, clusterID, b)
	if err == nil {
		return true
	}
	if paused, ok := errors.AsType[*config.CacheWritesPausedError](err); ok {
		t.resumeCacheWrites(paused.Entry, p)
		return false
	}
	p.Notice("cache write failed: " + err.Error())
	return false
}

// bindingVerdict is whether a record may be written for a credential.
type bindingVerdict int

const (
	bindingWritable bindingVerdict = iota
	// bindingRefused: the call's lookup refuses the call as the directory
	// now stands. Nothing is cached and nothing is said; the next call's
	// refusal gives the remedy.
	bindingRefused
	// bindingStoreChanged: the credential store changed during the call. The
	// notice that nothing is cached has been printed.
	bindingStoreChanged
)

// bindingToWrite is the binding a record for tok is written under and
// whether one may be written. A new record and the replacement of a refused
// one both decide it here.
func bindingToWrite(tok Token, serverID string, p runtime.Prompter) (config.CacheBinding, bindingVerdict) {
	b := tok.recordBinding()
	if b.Refused() {
		return b, bindingRefused
	}
	if err := b.CheckStore(); err != nil {
		cause := err.Error()
		if changed, ok := errors.AsType[*config.CacheStoreChangedError](err); ok {
			cause = changed.Cause
		}
		p.Notice(fmt.Sprintf("not caching: the credential store for %s changed during this call (%s)", recordSubject(b, serverID), cause))
		return b, bindingStoreChanged
	}
	return b, bindingWritable
}

// resumeCacheWrites is what a miss does when its record was refused for
// a pause of entry, one of the entries the record is bound to: it tries the
// config lock once, and holding it resumes every pause a resumer may
// clear, so the next call caches. This call's own record is not written
// either way, because its credential was read before the lock was taken.
// The skipped write is a notice only when entry's pause stays; a resume
// write that failed adds nothing to it, and the next miss tries again.
func (t tokenCmd) resumeCacheWrites(entry string, p runtime.Prompter) {
	res, err := config.TryResumeCacheWrites(t.dir, entry)
	if err == nil && res.Tried && res.Stays == "" {
		return
	}
	msg := fmt.Sprintf("not caching: a credential change for %s has not finished", entry)
	if err == nil && res.Tried {
		// With the lock taken, a pause that stays is one only another
		// command or the operator can clear, and config status names what.
		msg += clierr.Text(clierr.Lead(" (see `"), clierr.NewCommand(config.StatusWords), "`)")
	}
	p.Notice(msg)
}

// recordSubject names what a skipped record would have been for: the
// entry the call identified, or the server for a call that identifies
// none.
func recordSubject(b config.CacheBinding, serverID string) string {
	if b.Entry() != "" {
		return b.Entry()
	}
	return serverID
}

// cachedResultQ returns an ExecCredential result for a warm cache entry and
// whether it hit. When quiet is true a real
// store error is silently treated as a miss rather than noticed. Used when the
// caller's fast-path probe already noticed the error for this invocation so the
// resolved-key re-check does not fire the notice a second time. With a
// direct target whose fingerprint the record does not carry, the cached
// token is re-probed there first (a shorter bound than a fresh token's) and
// the record marked on success; a mark refused because the record changed
// underneath is a miss, and a cancelled re-probe is the error.
func (t tokenCmd) cachedResultQ(ctx context.Context, key string, quiet bool, p runtime.Prompter, direct *execCluster, entry string) (cacheAnswer, bool, error) {
	return config.CachedHit(t.anchor, func(a *config.CacheAnchor) (cacheAnswer, bool, error) {
		return t.cachedResultOnce(ctx, key, quiet, p, direct, entry, a)
	})
}

// cacheAnswer is what a pass over a cache record gives a run that hits.
type cacheAnswer struct {
	// Result is the credential to serve.
	Result runtime.Result
	// Replace is the record the server refused that has a pending replacement:
	// there is nothing to serve, and the run replaces it.
	Replace *config.CachedCredDetail
}

// cachedResultOnce is one pass of the warm-hit path: the record read, the
// check with the server of a record that is due, the readiness re-probe and
// the mark. The binding-stamp confirmation that follows it is the caller's,
// so it lands after the re-probe rather than before - a login that completed
// while this waited on an endpoint must still turn the hit into a miss.
// A record the server refused is never served: it ends in an error, or, for
// a record with a pending replacement, in the result that says to replace it.
// A record that changes under its check is read again, once.
func (t tokenCmd) cachedResultOnce(ctx context.Context, key string, quiet bool, p runtime.Prompter, direct *execCluster, entry string, anchor *config.CacheAnchor) (cacheAnswer, bool, error) {
	for rereads := 0; ; rereads++ {
		d, err := t.store.GetCachedCredDetail(key, anchor)
		if err != nil {
			if removed, ok := errors.AsType[*config.CacheRecordRemovedError](err); ok {
				// Printed whatever quiet says: the record has left its key.
				// No later read reports it again.
				p.Notice(removedRecordNotice(removed, shownCacheKey(anchor, removed)))
			} else if !errors.Is(err, config.ErrNoToken) && !quiet {
				p.Notice("cache read failed: " + err.Error())
			}
			return cacheAnswer{}, false, nil
		}
		state := d.State(cacheRecheckInterval)
		if state == config.CacheRecordRefused {
			if d.ReplacementOwed && d.PausedEntry == "" {
				return cacheAnswer{Replace: &d}, true, nil
			}
			return cacheAnswer{}, false, t.refusedRunError(anchor, key, entry, d)
		}
		proven := false
		if state != config.CacheRecordCurrent {
			outcome, ok, rerr := t.recheckRecord(ctx, key, p, direct, entry, anchor, &d, state)
			if rerr != nil {
				return cacheAnswer{}, false, rerr
			}
			if outcome == recheckReplace {
				return cacheAnswer{Replace: &d}, true, nil
			}
			if outcome == recheckReread {
				if rereads > 0 {
					// A second change during the check: the run cannot tell
					// which record to decide on, and a miss would create a
					// token without the replacement lock.
					return cacheAnswer{}, false, keyChangedWhileCheckedError(entry)
				}
				continue
			}
			proven = ok
		}
		r := runtime.Result{Raw: true, Kind: "ExecCredential", Data: newExecCredential(d.Token, d.Expiry)}
		if direct == nil || proven || slices.Contains(d.ReadyEndpoints, direct.fingerprint) {
			return cacheAnswer{Result: r}, true, nil
		}
		ready, _, werr := waitDirectReady(ctx, direct, d.Token, directRecheckBound, t.directClientFor())
		switch {
		case werr == nil && ready:
			marked, merr := t.store.MarkCachedCredReady(key, d.Token, direct.fingerprint)
			if merr != nil {
				p.Notice("cache readiness write failed: " + merr.Error())
			}
			if merr == nil && !marked {
				// Another process replaced or deleted the record while the
				// endpoint was probed: the token just read is out of date and
				// is never handed to kubectl; this is a miss.
				return cacheAnswer{}, false, nil
			}
		case werr == nil:
			r.Warnings = append(r.Warnings, directNotReadyWarning(direct.server, entry))
		default:
			if unavailable, ok := errors.AsType[*directProbeUnavailable](werr); ok {
				r.Warnings = append(r.Warnings, fmt.Sprintf("the direct endpoint %s cannot be probed (%v); the credential is returned without waiting for it", direct.server, unavailable.err))
				break
			}
			return cacheAnswer{}, false, werr
		}
		return cacheAnswer{Result: r}, true, nil
	}
}

// refusedRunError is the error of a run that finds the record of key
// refused by the server.
func (t tokenCmd) refusedRunError(anchor *config.CacheAnchor, key, entry string, d config.CachedCredDetail) error {
	identity := ""
	if t.recheck != nil {
		identity = t.recheck.identity
	}
	return refusedTokenError(anchor, identity, key, entry, d)
}

// shownCacheKey is the key auth list-tokens shows for the record the reader
// removed, with its server masked as the config requires, and the server in
// the same form.
func shownCacheKey(anchor *config.CacheAnchor, r *config.CacheRecordRemovedError) shownRecord {
	cfg := &config.Config{}
	if anchor != nil && anchor.Cfg != nil {
		cfg = anchor.Cfg
	}
	server, _ := config.MaskedCacheServer(cfg, r.Server)
	return shownRecord{key: config.MaskedCacheKey(cfg, r.Server, r.Key), server: server}
}

// shownRecord is a removed record's key and server as output shows them.
type shownRecord struct{ key, server string }

// removedRecordNotice is the notice for a cache record a reader moved to
// tokens-not-in-use.yaml, or deleted as another directory's: its token may
// still work, so the notice names the command that revokes it. For another
// directory's record that command names the directory the record names:
// the record is gone from this one, and the run's own directory would find
// nothing to revoke.
func removedRecordNotice(r *config.CacheRecordRemovedError, shown shownRecord) string {
	token := string(r.TokenRef.Kind) + "/" + r.TokenRef.Name
	if r.Moved {
		return clierr.Text(fmt.Sprintf("the cached kubectl credential %s for %s (cluster %s) is not in use (%s); its token %s may still work",
			r.Name, shown.server, r.Cluster, r.Message, token), clierr.Lead("; revoke it with: "), clierr.NewCommand("auth delete-token").Arg(shown.key))
	}
	notice := clierr.Text(fmt.Sprintf("the cached kubectl credential %s was written in %s, not this directory, and was removed here; its token %s may still work",
		r.Name, r.Dir, token), clierr.Lead("; to revoke it in that directory, run: "), clierr.FileCommandIn(r.Dir, "auth delete-token").Arg(shown.key))
	if r.TokenRef.Kind == TokenKindV3 {
		return clierr.Text(notice, clierr.Lead("; if that directory no longer exists, run: "), clierr.Revoke(r.TokenRef))
	}
	return clierr.NoteOnce(clierr.ReadAndPreviewText(notice+"; if that directory no longer exists, read it", clierr.ReadWith, r.TokenRef, "", ""))
}

// directNotReadyWarning names the endpoint that has not accepted the
// credential within the bound and the proxy context to fall back to: the
// kubeconfig's exec user entry name, which is also its proxy context.
func directNotReadyWarning(server, entry string) string {
	fallback := "the proxy context of this kubeconfig"
	if entry != "" {
		fallback = "the proxy context " + entry
	}
	return fmt.Sprintf("the new credential may not yet be accepted at %s; %s is the immediate fallback", server, fallback)
}

// computeCacheProbeKey validates and normalizes name, server, cluster and
// userID into the cache-key string that both probeFlagCache and
// shimProbeFlagCache use, and the canonical identity of the server it has.
// A call with --user-id and no --name has a key
// with an empty name, a form no --name can produce.
// Keeping this logic here means future scheme, normalization, or CacheKey-shape
// changes need only be applied once - the "fast-path probed key == slow-path
// resolved key" invariant and the notice-once suppression both depend on the two
// probes producing identical keys. Returns ("", "", false) when the probe is
// impossible: the server is empty, the name and userID are both empty, the URL
// is not parseable, carries userinfo or holds an @ after the host (the run
// then reaches connectionTarget, which refuses it), or the scheme is not
// http/https.
func computeCacheProbeKey(name, server, cluster, userID, authConfig string) (key, identity string, ok bool) {
	if (name == "" && userID == "") || server == "" {
		return "", "", false
	}
	normalized := ApplyDefaultScheme(server)
	cu, err := credhelper.CheckServerURL(normalized)
	if err != nil {
		return "", "", false
	}
	if !config.IsSupportedScheme(cu) {
		return "", "", false
	}
	return config.CacheKeyFor(name, cu, cluster, userID, authConfig), cu, true
}

// probeFlagCache attempts a flag-only cache probe when name and server are both
// given - the same fast-path logic run uses, factored out so the legacy token
// shim can call it before runWithParams. Returns (key, noticed, result, hit,
// due, err). A miss or any condition that makes the probe impossible returns
// ("", false, {}, false, false, nil). The key is returned even on a miss so
// the caller can set ProbedKey; noticed is true when the probe fired a "cache
// read failed" notice (a real, non-ErrNoToken error). ProbedNoticed in
// runParams uses this flag to distinguish a clean miss (do NOT suppress the
// resolved-key notice) from a noticed error (suppress). due is true for a
// record that needs a check with the server, which only the resolved path
// makes; the err is the refusal of a record the server refused.
//
// The probe itself is probeCacheWith (shared with shimProbeFlagCache),
// parameterized on the store-backed read. The store buffers its own
// notices (drained elsewhere via its NoticeSource) rather than returning
// one inline, so this read closure's own notice is always "" and the
// discarded warn return is never meaningful here.
func (t tokenCmd) probeFlagCache(name, server, cluster, userID, authConfig string, p runtime.Prompter) (key string, noticed bool, r runtime.Result, hit, due bool, err error) {
	key, noticed, r, hit, due, _, err = probeCacheWith(t.anchor, name, server, cluster, userID, authConfig, func(k string) (config.CachedCredDetail, string, error) {
		got, ok, err := config.CachedHit(t.anchor, func(a *config.CacheAnchor) (config.CachedCredDetail, bool, error) {
			d, gerr := t.store.GetCachedCredDetail(k, a)
			if gerr != nil {
				if removed, ok := errors.AsType[*config.CacheRecordRemovedError](gerr); ok {
					p.Notice(removedRecordNotice(removed, shownCacheKey(a, removed)))
				}
				if errors.Is(gerr, config.ErrNoToken) {
					return config.CachedCredDetail{}, false, nil
				}
				return config.CachedCredDetail{}, false, gerr
			}
			return d, true, nil
		})
		if err != nil {
			return config.CachedCredDetail{}, "", err
		}
		if !ok {
			return config.CachedCredDetail{}, "", config.ErrNoToken
		}
		return got, "", nil
	}, p)
	return key, noticed, r, hit, due, err
}

// probeCacheWith is the one flag-only cache probe: compute the key via
// computeCacheProbeKey, read through read, and classify the outcome. Shared
// by probeFlagCache (store-backed) and shimProbeFlagCache (direct read-only
// file probe) so hit construction and the notice-once/notice-zero
// classification - noticed is true only for a real, non-ErrNoToken error -
// cannot drift between the two paths. warn is a notice read returned
// alongside the record (a loose-permission finding on the shim's direct file
// read, say) - fired independently of hit/miss, since read may notice
// before it even knows whether the key is present.
//
// The outcomes: a current record is a hit; a record that needs a check with
// the server (due, or refused with a pending replacement) is reported as due,
// never as a miss, which would create a token; a record the server refused
// with no pending replacement ends in the error, before any request or
// write. The error carries warn.
func probeCacheWith(anchor *config.CacheAnchor, name, server, cluster, userID, authConfig string, read func(string) (config.CachedCredDetail, string, error), p runtime.Prompter) (key string, noticed bool, r runtime.Result, hit, due bool, warn string, err error) {
	key, identity, ok := computeCacheProbeKey(name, server, cluster, userID, authConfig)
	if !ok {
		return "", false, runtime.Result{}, false, false, "", nil
	}
	d, warn, rerr := read(key)
	if rerr != nil {
		noticed = !errors.Is(rerr, config.ErrNoToken)
		if noticed {
			p.Notice("cache read failed: " + rerr.Error())
		}
		return key, noticed, runtime.Result{}, false, false, warn, nil
	}
	switch d.State(cacheRecheckInterval) {
	case config.CacheRecordCurrent:
		r := runtime.Result{Raw: true, Kind: "ExecCredential", Data: newExecCredential(d.Token, d.Expiry)}
		if warn != "" {
			r.Warnings = append(r.Warnings, warn)
		}
		return key, false, r, true, false, warn, nil
	case config.CacheRecordRefused:
		if !d.ReplacementOwed {
			err := refusedTokenError(anchor, identity, key, name, d)
			if warn != "" {
				err = config.WithNotices(err, []string{warn})
			}
			return key, false, runtime.Result{}, false, false, warn, err
		}
	}
	return key, false, runtime.Result{}, false, true, warn, nil
}

type deleteTokenCmd struct {
	dir   string
	store config.CredStore
}

// NewDeleteTokenCommand builds `auth delete-token` (local): clear cached
// exec-credential token(s). A positional name is the cache entry name; --all
// clears every cached credential.
func NewDeleteTokenCommand(dir string, store config.CredStore) runtime.Command {
	return &deleteTokenCmd{dir: dir, store: store}
}

func (deleteTokenCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth delete-token",
		Usage: "Delete cached exec-credential token(s)",
		Desc: "Deletes the exec-credential cache records whose name or key is the argument, or every record with --all, " +
			"then deletes on the server each cached token the exec plugin created and recorded, with the token itself " +
			"as the bearer. Read-only mode set by config or the environment does not stop those deletes. data.deleted " +
			"lists the deleted keys; data.kept " +
			"the keys the exec plugin rewrote meanwhile, left in place; data.revoked and data.notRevoked report each " +
			"token as auth logout does. A token the command could not revoke because the server's certificate " +
			"failed verification is listed with code TLS_TRUST and the certificate's details. Exits 0 when every local delete succeeds, whatever response the server gives, " +
			"unless Ctrl-C or a termination signal leaves a token unreached: then INTERRUPTED (exit 130), with both " +
			"lists in the error's details. Fails with NOT_FOUND, and creates nothing, when the config directory does not exist.",
		CommandType:       runtime.Local,
		RequiresConfigDir: true,
		ServerAccess:      runtime.ServerAccessWrite,
		Args:              []runtime.ArgSpec{{Name: "name", Type: "string"}},
		Flags:             []runtime.ArgSpec{{Name: "all", Type: "bool", Desc: "delete all cached credentials"}},
		Examples: []string{
			"rancher auth delete-token --all",
			"rancher auth delete-token prod",
		},
		Shape: runtime.ShapeText,
		// The text still has certificate text with its hidden characters
		// removed: no filter note until that text is shown with escapes.
		NoFilterNote: true,
	}
}

// CompleteArgs implements runtime.ShellCompleter: `auth delete-token <TAB>`
// completes cached exec-credential entry display names from a strictly
// read-only cache scan. Composite keys are not offered.
func (d deleteTokenCmd) CompleteArgs(_ context.Context, view runtime.ConfigView, _ []string) []string {
	dir := view.ConfigDir()
	if dir == "" {
		return nil
	}
	infos, err := config.ReadOnlyCachedCreds(dir)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, info := range infos {
		if info.Name != "" && !seen[info.Name] {
			seen[info.Name] = true
			out = append(out, info.Name)
		}
	}
	sort.Strings(out)
	return out
}

// LoginRequest is the constructible counterpart to loginInput: loginInput's
// fields are unexported, so no command outside this package could build one
// to drive the identity-provider dance. `auth login`'s own provider flow
// is the first consumer.
type LoginRequest struct {
	Server       string
	AuthProvider string
	// ExactAuthConfig makes AuthProvider match an auth config by its exact
	// name only (see loginInput.exactAuthConfig).
	ExactAuthConfig bool
	AuthFlow        string
	// CAFlag is the CA flag of the calling command, with its dashes, for
	// example --cacert. It is required: a request with none is refused. A
	// message about the identity provider's certificate names it to say the
	// flag does not reach the provider.
	CAFlag string
	// IdPClient dials the identity provider's OAuth endpoints (see
	// loginInput.idpClient). Required for OAuth providers.
	IdPClient *http.Client
	// OpenPage opens a sign-in page in the browser, beside IdPClient; nil
	// opens it with the default opener of the system.
	OpenPage func(pageURL string) error
	// ResponseType is the shape asked of Rancher's login endpoint. Empty
	// asks for json.
	ResponseType string
	// BeforeSignIn, when set, runs once, right before the first prompt or
	// notice that asks someone to act: after the provider is chosen, and
	// never for a sign-in that is refused before it.
	BeforeSignIn func()
}

// loginNotAttempted is the result of a login that failed before its request
// reached the wire: nothing was created, and the marker names nothing.
func loginNotAttempted(input *loginInput) CreateResult {
	return CreateResult{Outcome: CreateNotAttempted, Marked: input.description != ""}
}

// loginResponseType is the responseType a login carries: the caller's when
// set, else the unscoped kubeconfig form the legacy shim without --cluster
// asks for.
func loginResponseType(input *loginInput) string {
	if input.responseType != "" {
		return input.responseType
	}
	return "kubeconfig"
}

// loginAndGenerateCred creates the session token S. Its result is
// authoritative even when the error is non-nil: the outcome says whether S
// may exist, and the SAML handoff says where to look for it.
func loginAndGenerateCred(ctx context.Context, client *http.Client, input *loginInput, p runtime.Prompter) (SessionAcquireResult, error) {
	if input.caFlag == "" {
		return SessionAcquireResult{}, callerCAFlagMissing("loginInput.caFlag")
	}
	authProviders, unsupported, err := getAuthProviders(ctx, client, input.server)
	if err != nil {
		return SessionAcquireResult{}, err
	}
	if err := refuseUnsupportedConfig(input.authProvider, unsupported, authProviders); err != nil {
		return SessionAcquireResult{}, err
	}
	selectedProvider, err := selectAuthProvider(ctx, authProviders, unsupported, input.authProvider, input.exactAuthConfig, p)
	if err != nil {
		return SessionAcquireResult{}, err
	}
	input.authProvider = selectedProvider.GetType()
	input.configName = selectedProvider.GetID()
	input.authConfig = authConfigName(selectedProvider)
	input.notice = signInNotice(authProviders, selectedProvider)

	if samlProviders[input.authProvider] {
		if !p.CanShowSignInPage() {
			return SessionAcquireResult{}, interactiveLoginRequired(input.authConfigName(), p.NoInput())
		}
		return samlAuth(ctx, client, input, p)
	}
	var create CreateResult
	if oauthProviders[input.authProvider] {
		create, err = oauthAuth(ctx, client, input, selectedProvider, p)
	} else {
		create, err = basicAuth(ctx, client, input, p)
	}
	return SessionAcquireResult{Create: create}, err
}

func basicAuth(ctx context.Context, client *http.Client, input *loginInput, p runtime.Prompter) (CreateResult, error) {
	notAttempted := loginNotAttempted(input)
	if !p.CanPrompt() {
		return notAttempted, interactiveLoginRequired(input.authConfigName(), p.NoInput())
	}
	label := "Enter username: "
	if def := input.usernameDefault; def != "" {
		label = "Enter username [" + def + "]: "
	}
	input.signInStarts(p)
	username, err := p.Prompt(ctx, label)
	if err != nil {
		if errors.Is(err, ui.ErrNoInput) {
			return notAttempted, interactiveLoginRequired(input.authConfigName(), p.NoInput())
		}
		return notAttempted, err
	}
	// Trim before both the emptiness check and the request: incidental
	// padding (a paste with a trailing newline) must not reach the auth
	// provider as part of the username.
	username = strings.TrimSpace(username)
	if username == "" {
		username = input.usernameDefault
	}
	password, err := p.PromptSecret(ctx, "Enter password: ")
	if err != nil {
		if errors.Is(err, ui.ErrNoInput) {
			return notAttempted, interactiveLoginRequired(input.authConfigName(), p.NoInput())
		}
		return notAttempted, err
	}

	body := map[string]any{
		"type": input.authProvider, "responseType": loginResponseType(input),
		"username": username, "password": password,
	}
	if input.configName != "" {
		body["configName"] = input.configName
	}
	if input.description != "" {
		body["description"] = input.description
	}
	reqBody, err := json.Marshal(body)
	if err != nil {
		return notAttempted, flowErrorf("failed to marshal request body: %w", err)
	}

	reqURL := fmt.Sprintf(loginURL, input.server)
	// written reports whether the sign-in was sent whole: a lost response
	// after that may follow a token the server created.
	ctx, written := httpx.TraceWrite(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(reqBody))
	if err != nil {
		return notAttempted, flowErrorf("error creating request: %w", err)
	}
	createdAt := time.Now().UTC().Format(time.RFC3339)
	resp, respBody, err := httpx.Do(client, req)
	r := loginCreateResult(resp, respBody, err, written(err), createdAt, input.description != "")
	return r, loginError(resp, respBody, err)
}

// loginError classifies the outcome of a login POST the same way for every
// flow that carries credentials to Rancher: a transport error keeps its
// cause, 401 and 403 are AUTH rejections, any other non-201 is classified
// by the status table.
// A caller reading the error code sees one class for one fact.
func loginError(resp *http.Response, body []byte, err error) error {
	if err != nil {
		return flowErrorf("error logging user in: %w", err)
	}
	if resp.StatusCode == http.StatusCreated {
		return nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// Rancher answers a wrong password with 401 and a disabled user's
		// correct one with 403: either way the user cannot sign in.
		return withMarker(clierr.New(clierr.CodeAuth, fmt.Sprintf("login rejected: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))).
			WithCause(clierr.ResponseError(http.MethodPost, resp.StatusCode, body)), errNoFixInKubeconfig)
	}
	return fromBelow(clierr.FromResponse("login failed", http.MethodPost, resp.StatusCode, body, nil))
}

// loginCreateResult classifies a login response: the body declares which
// token kind Rancher created, and the classifier reads the identity out of
// that shape. A response that declares no shape leaves the kind unknown.
func loginCreateResult(resp *http.Response, body []byte, err error, sent bool, createdAt string, marked bool) CreateResult {
	kind, _ := LoginResponseShape(body)
	return classifyCreate(resp, body, err, sent, createdAt, marked, kind)
}

// samlPageResponseType is the responseType of the sign-in URL the browser
// opens. The dashboard sign-in page of current Rancher releases accepts only
// this value and otherwise shows an "invalid parameters" message with no
// sign-in button; the dashboard on Rancher main also accepts
// kubeconfig_<cluster id>, which no released dashboard accepts. Rancher
// creates the same kubeconfig token for json and kubeconfig, so the sign-in
// URL does not use the responseType a sign-in path sends to Rancher's login
// endpoint.
const samlPageResponseType = "kubeconfig"

// samlAuthTimeout and samlPollInterval are package vars so tests can shrink
// the poll interval to exercise the ctx.Done() case deterministically without
// waiting out a real 10s tick.
var (
	samlAuthTimeout  = 15 * time.Minute
	samlPollInterval = 10 * time.Second
)

// SetSAMLTimingForTest shrinks the SAML wait so a test can drive the
// asynchronous state machine without waiting out a real poll tick, and
// returns the function that puts the production timing back.
func SetSAMLTimingForTest(timeout, interval time.Duration) (restore func()) {
	prevTimeout, prevInterval := samlAuthTimeout, samlPollInterval
	samlAuthTimeout, samlPollInterval = timeout, interval
	return func() { samlAuthTimeout, samlPollInterval = prevTimeout, prevInterval }
}

// samlAuth signs in through the browser: it publishes a URL carrying a request
// id and a public key, then polls Rancher's authtokens collection for the
// encrypted token the browser deposits there. Nothing here creates a token -
// the server does, out of band - so every failure after the URL is published
// leaves a kubeconfig token that may exist and can only be found through the
// SAML handoff this returns. The created token is always v3. Rancher sets its
// description to "Kubeconfig token", so the CLI cannot add its marker and the
// token can never be marked.
func samlAuth(ctx context.Context, client *http.Client, input *loginInput, p runtime.Prompter) (SessionAcquireResult, error) {
	res := SessionAcquireResult{Create: CreateResult{Outcome: CreateNotAttempted, Kind: TokenKindV3}}

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return res, flowErrorf("error generating key: %w", err)
	}

	publicKey := privateKey.PublicKey
	marshalKey, err := json.Marshal(publicKey)
	if err != nil {
		return res, flowErrorf("error marshaling public key: %w", err)
	}
	encodedKey := base64.StdEncoding.EncodeToString(marshalKey)

	id, err := generateKey()
	if err != nil {
		return res, flowErrorf("error generating request id: %w", err)
	}

	tokenURL := fmt.Sprintf(authTokenURL, input.server, id)

	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, bytes.NewBuffer(nil))
	if err != nil {
		return res, flowErrorf("error creating get token request: %w", err)
	}
	getReq.Header.Set("content-type", "application/json")
	getReq.Header.Set("accept", "application/json")

	deleteReq, err := http.NewRequestWithContext(ctx, http.MethodDelete, tokenURL, bytes.NewBuffer(nil))
	if err != nil {
		return res, flowErrorf("error creating delete token request: %w", err)
	}
	deleteReq.Header.Set("content-type", "application/json")
	deleteReq.Header.Set("accept", "application/json")

	loginURL, err := url.Parse(input.server + "/dashboard/auth/login")
	if err != nil {
		return res, flowErrorf("error parsing login url: %w", err)
	}

	q := url.Values{}
	q.Set("cli", "true")
	q.Set("requestId", id)
	q.Set("publicKey", encodedKey)
	q.Set("responseType", samlPageResponseType)
	loginURL.RawQuery = q.Encode()

	// The SAML handoff is recorded before the URL reaches the operator: from
	// the moment it can be opened, a token may exist, and every exit below must
	// carry the criteria that find it.
	res.Handoff = &SAMLHandoff{Provider: input.authProvider, RequestID: id, HandoffAt: time.Now().UTC().Format(time.RFC3339)}
	res.Create.Outcome = CreateUnknown
	defer func() { res.Handoff.PollEndedAt = time.Now().UTC().Format(time.RFC3339) }()

	input.signInStarts(p)
	p.Notice(fmt.Sprintf("\nLogin Request Id: %s\n", id))
	showSignInPage(p, samlSignInLead, loginURL.String(), input.pageOpener())

	timeout := time.NewTimer(samlAuthTimeout)
	defer timeout.Stop()
	poll := time.NewTicker(samlPollInterval)
	defer poll.Stop()

	for {
		select {
		case <-poll.C:
			resp, respBody, err := httpx.Do(client, getReq)
			if err != nil {
				return res, flowErrorf("error fetching auth token: %w", err)
			}
			switch resp.StatusCode {
			case http.StatusOK:
			case http.StatusNotFound:
				continue
			default:
				return res, fromBelow(clierr.FromResponse("error fetching auth token", http.MethodGet, resp.StatusCode, respBody,
					&clierr.Request{NoCredential: true}))
			}

			var deposited Token
			err = json.Unmarshal(respBody, &deposited)
			if err != nil {
				return res, flowErrorf("error unmarshaling auth token response: %w", err)
			}
			if deposited.Token == "" {
				continue
			}
			decoded, err := base64.StdEncoding.DecodeString(deposited.Token)
			if err != nil {
				return res, flowErrorf("error decoding auth token: %w", err)
			}
			decryptedBytes, err := privateKey.Decrypt(nil, decoded, &rsa.OAEPOptions{Hash: crypto.SHA256})
			if err != nil {
				return res, flowErrorf("error decrypting auth token: %w", err)
			}
			bearer := string(decryptedBytes)

			var delBody []byte
			resp, delBody, err = httpx.Do(client, deleteReq)
			if err == nil {
				switch resp.StatusCode {
				case http.StatusOK, http.StatusNoContent, http.StatusNotFound:
				default:
					err = clierr.ResponseError(http.MethodDelete, resp.StatusCode, delBody)
				}
			}
			if err != nil {
				p.Notice(clierr.Plain("error deleting auth token: ").Append(runtime.FilterRemedies(clierr.From(err).Message)).Marked())
			}

			res.Create.ExpiresAt = deposited.ExpiresAt
			// The deposited bearer is the only evidence of the token's
			// identity: this flow has no create response to read a name from.
			ref, ok := TokenRefFromValidatedBearer(TokenKindV3, bearer)
			if !ok {
				res.Create.Outcome = CreateUnidentified
				return res, withMarker(clierr.New(clierr.CodeAuth, "the auth token deposited for this login is not a usable Rancher token"), errNoFixInKubeconfig)
			}
			res.Create.Outcome, res.Create.Ref, res.Create.Bearer = CreateKnown, &ref, bearer
			return res, nil

		case <-timeout.C:
			return res, withMarker(clierr.Retryable(clierr.CodeAuth, "timed out waiting for the auth token"), errNoFixInKubeconfig)
		case <-ctx.Done():
			// Abort promptly on caller cancellation (Ctrl-C via main's
			// signal-cancellable context, SIGTERM, test timeout) instead of
			// waiting for the next poll tick, mirroring oauthAuthCodeAuth's wait.
			return res, ctx.Err()
		}
	}
}

// providerList is the server's auth provider list, each element kept as
// JSON for the decode into its provider type.
type providerList struct {
	Data []json.RawMessage `json:"data"`
}

// providerEntry is the part of a provider list element that decides
// whether this CLI supports it. It decodes under the same rules as the
// provider types, so the type it reads is the type the provider decodes
// with.
type providerEntry struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// unsupportedAuthConfig is an entry of the server's list of auth configs
// whose provider type this CLI cannot sign in with. ID is the name of the
// auth config, "" when the server gave none.
type unsupportedAuthConfig struct{ ID, Type string }

// name is what a message calls the auth config: its id, or the provider
// name of its type when it has no id.
func (u unsupportedAuthConfig) name() string {
	if u.ID != "" {
		return u.ID
	}
	return providerName(u.Type)
}

// unsupportedConfigRefused is why a sign-in was refused: --auth-provider
// names an auth config this CLI cannot sign in with. The exec plugin and
// auth login each add the way to a credential that needs no sign-in.
type unsupportedConfigRefused struct{ config unsupportedAuthConfig }

func (e *unsupportedConfigRefused) Error() string {
	return "auth config " + e.config.name() + " is not one this CLI can sign in with"
}

// unsupportedTypes are the provider types of the entries, sorted and
// without repeats.
func unsupportedTypes(entries []unsupportedAuthConfig) []string {
	types := make([]string, 0, len(entries))
	for _, u := range entries {
		types = append(types, u.Type)
	}
	slices.Sort(types)
	return slices.Compact(types)
}

// getAuthProviders lists the server's auth providers: the ones this CLI can
// log in with (local first), and the entries whose type the server
// advertises but this CLI cannot use, in the server's order and without
// repeats, so a caller can name them instead of silently dropping them.
func getAuthProviders(ctx context.Context, client *http.Client, server string) ([]typedProvider, []unsupportedAuthConfig, error) {
	authProvidersURL := fmt.Sprintf(authProviderURL, server)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authProvidersURL, nil)
	if err != nil {
		return nil, nil, flowErrorf("error creating request: %w", err)
	}

	resp, respBody, err := httpx.Do(client, req)
	if err != nil {
		return nil, nil, fmt.Errorf("error listing auth providers: %w", fromBelow(err))
	}
	if resp.StatusCode != http.StatusOK {
		// The provider list names an API, not an object: a 404 means the
		// URL does not lead to Rancher.
		return nil, nil, fromBelow(clierr.FromResponse("error listing auth providers", http.MethodGet, resp.StatusCode, respBody,
			&clierr.Request{Endpoint: true, NoCredential: true}))
	}

	var list providerList
	if err := json.Unmarshal(respBody, &list); err != nil {
		return nil, nil, marked(fmt.Errorf("error decoding the auth provider list: %w; check the server URL", err), errFixInKubeconfig)
	}

	var supportedProviders []typedProvider
	var unsupported []unsupportedAuthConfig
	for _, raw := range list.Data {
		var provider providerEntry
		if err := json.Unmarshal(raw, &provider); err != nil {
			return nil, nil, marked(fmt.Errorf("error decoding the auth provider list: %w; check the server URL", err), errFixInKubeconfig)
		}
		providerType := provider.Type
		if providerType != "" && !supportedAuthProviders[providerType] {
			entry := unsupportedAuthConfig{ID: provider.ID, Type: providerType}
			if !slices.Contains(unsupported, entry) {
				unsupported = append(unsupported, entry)
			}
		}

		if providerType != "" && supportedAuthProviders[providerType] {
			var tp typedProvider

			switch providerType {
			case "azureADProvider":
				tp = &AzureADProvider{}
			case "localProvider":
				tp = &LocalProvider{}
			default:
				tp = &AuthProvider{}
			}

			err = json.Unmarshal(raw, tp)
			if err != nil {
				return nil, nil, flowErrorf("error decoding the auth provider %s: %w", providerType, err)
			}

			if tp.GetType() == "localProvider" {
				supportedProviders = append([]typedProvider{tp}, supportedProviders...)
			} else {
				supportedProviders = append(supportedProviders, tp)
			}
		}
	}

	return supportedProviders, unsupported, nil
}

// refuseUnsupportedConfig refuses an --auth-provider value that is the exact
// name of an auth config whose type this CLI cannot sign in with. The match
// by provider type or name must not run for it: names are unique, so the
// value names that config, and signing in through another config of a
// provider with that name would pick a config the user did not name. The
// auth configs this CLI can sign in with are the candidates, as for a miss.
func refuseUnsupportedConfig(want string, unsupported []unsupportedAuthConfig, providers []typedProvider) error {
	if want == "" {
		return nil
	}
	for _, u := range unsupported {
		if u.ID == want {
			return unsupportedConfigError(want, u, unsupported, providers)
		}
	}
	return nil
}

// unsupportedConfigError is the refusal of an --auth-provider value that
// names the auth config u: CAPABILITY_UNSUPPORTED, with the auth configs this
// CLI can sign in with as candidates (none when it can sign in with none).
// The cause is what the exec plugin and auth login add the remedy from.
func unsupportedConfigError(want string, u unsupportedAuthConfig, unsupported []unsupportedAuthConfig, providers []typedProvider) error {
	msg := "--auth-provider " + want + " names an auth config this CLI cannot sign in with: " +
		u.name() + " (" + u.Type + "); " + unsupportedNote(unsupportedTypes(unsupported))
	return clierr.New(clierr.CodeCapabilityUnsupported, msg).
		WithCandidates(authConfigCandidates(providers)).
		WithCause(&unsupportedConfigRefused{config: u})
}

// unsupportedNote names the providers the server advertises that this CLI
// cannot log in with, the server change that would let it, and the way
// to a login through an API token; "" when there are none.
func unsupportedNote(unsupported []string) string {
	if len(unsupported) == 0 {
		return ""
	}
	return "advertised by the server but not supported by this CLI: " + strings.Join(unsupported, ", ") +
		" (server change requested: " + unsupportedProvidersRFE + ")" + apiTokenSentence
}

// apiTokenSentence follows the types in every note: a person who cannot sign
// in through one of those providers can still log in as a user with an API
// token.
const apiTokenSentence = "; to sign in as a user of one of them, create an API token in the Rancher UI and log in with it using auth login --token-stdin"

// selectAuthProvider picks the auth config to sign in with. want is the
// --auth-provider value: an auth config's name (an entry's id) matches that
// entry; otherwise every entry whose provider type (openLdapProvider) or
// provider name (openldap) equals it. One match is the choice; several ask
// with a terminal, among only those, and fail with their names without one.
// When nothing this CLI can sign in with matches, an entry in unsupported
// whose provider type or provider name equals want is refused, the first in
// the server's order, also when no auth config can be signed in with at all.
// With exact, only an auth config's name matches: the provider type and
// provider name do not, and a miss is NOT_FOUND naming the enabled auth
// configs. A miss names the auth configs as candidates and, in the message,
// the advertised types this CLI cannot use, so an operator can tell "not
// configured on the server" from "not supported here". The same note
// precedes the prompt, also when only one entry is left to prompt for: a
// user who came for GitHub must not type those credentials into the local
// password prompt.
func selectAuthProvider(ctx context.Context, providers []typedProvider, unsupported []unsupportedAuthConfig, want string, exact bool, p runtime.Prompter) (typedProvider, error) {
	note := unsupportedNote(unsupportedTypes(unsupported))
	if want != "" && !exact && !slices.ContainsFunc(providers, func(prov typedProvider) bool {
		return prov.GetID() == want || prov.GetType() == want || providerName(prov.GetType()) == want
	}) {
		for _, u := range unsupported {
			if u.Type == want || providerName(u.Type) == want {
				return nil, unsupportedConfigError(want, u, unsupported, providers)
			}
		}
	}
	if len(providers) == 0 {
		msg := "this server has no auth config this CLI can sign in with"
		if note != "" {
			msg += "; " + note
		}
		return nil, withMarker(clierr.New(clierr.CodeGeneric, msg), errNoFixInKubeconfig)
	}

	if want != "" {
		for _, prov := range providers {
			if prov.GetID() != "" && prov.GetID() == want {
				return prov, nil
			}
		}
		if exact {
			msg := "--auth-provider " + want + " names no enabled auth config on this server"
			if note != "" {
				msg += "; " + note
			}
			return nil, withMarker(clierr.New(clierr.CodeNotFound, msg).WithCandidates(authConfigCandidates(providers)), errFixInKubeconfig)
		}
		matches := slices.DeleteFunc(slices.Clone(providers), func(prov typedProvider) bool {
			return prov.GetType() != want && providerName(prov.GetType()) != want
		})
		switch len(matches) {
		case 0:
			msg := "--auth-provider " + want + " matches no auth config this CLI can sign in with on this server"
			if note != "" {
				msg += "; " + note
			}
			return nil, withMarker(clierr.New(clierr.CodeNotFound, msg).WithCandidates(authConfigCandidates(providers)), errFixInKubeconfig)
		case 1:
			return matches[0], nil
		}
		return chooseAuthConfig(ctx, matches, note, p, fmt.Sprintf("--auth-provider %s matches %d auth configs (%s); pass one of those names instead",
			want, len(authConfigNames(matches)), strings.Join(authConfigNames(matches), ", ")))
	}

	if len(providers) == 1 {
		if note != "" && p.CanPrompt() {
			p.Notice(clierr.Plain("Auth config: ").Append(output.FilterValue(authConfigLabel(providers[0]))).AppendString("\n").Append(output.FilterValue(note)).Marked())
		}
		return providers[0], nil
	}
	failure := "this server has several auth configs"
	if names := authConfigNames(providers); len(names) > 0 {
		failure += ": " + strings.Join(names, ", ")
	}
	return chooseAuthConfig(ctx, providers, note, p, failure+"; pass one of them with --auth-provider")
}

// chooseAuthConfig asks which of several auth configs to sign in with, on a
// terminal. failure is the message of the refusal when nothing can be
// chosen: no terminal, or an answer that names none of the entries.
func chooseAuthConfig(ctx context.Context, entries []typedProvider, note string, p runtime.Prompter, failure string) (typedProvider, error) {
	if p.CanPrompt() {
		var b clierr.Builder
		b.WriteString("Auth configs:\n")
		for i, prov := range entries {
			b.Printf("%d - %s\n", i, output.FilterValue(authConfigLabel(prov)))
		}
		if note != "" {
			b.Write(output.FilterValue(note).AppendString("\n"))
		}
		p.Notice(b.Filtered().Marked())
		sel, err := p.Prompt(ctx, "Select auth config: ")
		if err != nil {
			return nil, err
		}
		if idx, aerr := strconv.Atoi(strings.TrimSpace(sel)); aerr == nil && idx >= 0 && idx < len(entries) {
			return entries[idx], nil
		}
		// invalid (non-numeric / out-of-range) pick → fall through to AMBIGUOUS_SELECTION
	}

	msg := failure
	if note != "" {
		msg += "; " + note
	}
	ce := withMarker(clierr.New(clierr.CodeAmbiguousSelection, msg).WithCandidates(authConfigCandidates(entries)), errFixInKubeconfig)
	if !p.CanPrompt() {
		// Nobody could answer the menu: the exec plugin builds its remedies
		// from this cause. A SAML or OAuth auth config is offered as a
		// remedy only when a person can see its sign-in page.
		cause := &providerChoiceNeedsTerminal{text: failure, note: note, noInput: p.NoInput()}
		for _, prov := range entries {
			if prov.GetID() == "" {
				continue
			}
			cause.configs = append(cause.configs, prov.GetID())
			typ := prov.GetType()
			if p.CanShowSignInPage() && (samlProviders[typ] || oauthProviders[typ]) {
				cause.browserSignIn = append(cause.browserSignIn, clierr.Candidate{ID: prov.GetID(), Name: authConfigLabel(prov)})
			}
		}
		ce = ce.WithCause(cause)
	}
	return nil, ce
}

func generateKey() (string, error) {
	characters := "abcdfghjklmnpqrstvwxz12456789"
	tokenLength := 32
	token := make([]byte, tokenLength)
	for i := range token {
		r, err := rand.Int(rand.Reader, big.NewInt(int64(len(characters))))
		if err != nil {
			return "", err
		}
		token[i] = characters[r.Int64()]
	}

	return string(token), nil
}

// resolveConn fills server/CA/cluster from flags, falling back to
// RANCHER_CLI_URL for the server. The CA is the first of: --cacert (--cacerts
// for the shim); RANCHER_CLI_CACERT, unless RANCHER_CLI_URL names another
// server or the call skips verification; the CA of the configured profile or
// kubectl login the call identifies or, among the profiles and kubectl logins
// whose URL matches, the first by name (see caForServer). A CA saved for one
// server is never used for another. When ignoreCurrentContext is true (the
// legacy shim) an empty --cluster stays unscoped and an absent --server is
// refused - driven purely by the flags.
// resolveConn accepts the three flag values that drive connection resolution
// as plain strings rather than a runtime.Input, so callers (runWithParams)
// can pass runParams fields directly without an adapter wrapper.
func (t tokenCmd) resolveConn(flagServer, flagCluster, caIn string, ignoreCurrentContext bool) (server, caPEM, cluster string, err error) {
	server, caPEM, cluster, _, _, _, err = t.resolveConnWithCA(flagServer, flagCluster, caIn, "", "", ignoreCurrentContext)
	return server, caPEM, cluster, err
}

// resolveConnWithCA is resolveConn that also returns the CA as it was
// chosen - a path or an inline PEM, before it is read - where it came
// from, and the identification the CA was chosen under when config.yaml was
// read to make it. config.yaml is read, and the entry identified, whatever
// supplies the CA: the identification decides which credential and cache
// record the call uses.
func (t tokenCmd) resolveConnWithCA(flagServer, flagCluster, caIn, wantName, userID string, ignoreCurrentContext bool) (server, caPEM, cluster, caSource string, from config.CASource, choice entryChoice, err error) {
	cluster = flagCluster
	if flagServer == "" && ignoreCurrentContext {
		return "", "", "", "", config.CASource{}, entryChoice{}, serverRequiredError()
	}

	// The native get-token path requires --cluster unless the call names a
	// user, which asks for a token for Rancher itself: a token must never be
	// created for a cluster the caller didn't name. Shim calls
	// (ignoreCurrentContext) keep the legacy semantic where an empty
	// --cluster is a deliberate unscoped create - still purely flag-driven,
	// never filled from stored state.
	if cluster == "" && userID == "" && !ignoreCurrentContext {
		return "", "", "", "", config.CASource{}, entryChoice{}, clusterRequiredError(flagServer)
	}

	var cfg *config.Config
	if flagServer == "" || caIn == "" {
		loaded, cerr := config.LoadForPlugin(t.dir, t.anchorStamp())
		if cerr != nil {
			return "", "", "", "", config.CASource{}, entryChoice{}, fromBelow(cerr)
		}
		cfg = loaded
	}
	server, caSource, from, choice, err = connectionTarget(cfg, flagServer, cluster, caIn, wantName, ignoreCurrentContext)
	if err != nil {
		return "", "", "", "", config.CASource{}, entryChoice{}, err
	}
	caPEM, err = config.ResolveCAFrom(caSource, from)
	if err != nil {
		return "", "", "", "", config.CASource{}, entryChoice{}, caReadError(from, err)
	}
	return server, caPEM, cluster, caSource, from, choice, nil
}

// serverRequiredError is the refusal of a flag-driven call with no --server:
// it is never filled from the current server.
func serverRequiredError() *clierr.Error {
	return withMarker(clierr.New(clierr.CodeValidation, "--server is required"), errFixInKubeconfig)
}

// connectionTarget is the part of resolveConnWithCA that reads only cfg, the
// environment and nothing else: the server a call connects to and the CA it
// is chosen as, before the CA is read (a path or an inline PEM), where it
// came from, and the entry the call's --name identified when config.yaml
// was read to choose the CA. cfg may be nil only when flagServer and caIn
// are both set. The server is --server, else RANCHER_CLI_URL, never an
// entry's or the current server's; a server from the variable takes its CA
// as a typed --server does. The exec plugin's completion of --auth-provider
// asks it the same question the call itself would answer. The shim argument
// is the legacy token command, which requires --server.
func connectionTarget(cfg *config.Config, flagServer, cluster, caIn, wantName string, shim bool) (server, ca string, from config.CASource, choice entryChoice, err error) {
	server = flagServer
	if caIn != "" {
		// shim is the legacy token command, whose flag is --cacerts.
		from = config.CASource{Kind: config.CASourceFlag, Shim: shim}
	}
	// Normalize the flag value's scheme here, once: it must happen before
	// caForServer below, and a variable's value is used as written (a
	// schemeless one is refused). Guarded on a typed server - an empty server
	// must stay "" for the variable check below, not become the bogus
	// non-empty "https://".
	if server != "" {
		server = ApplyDefaultScheme(server)
		if err := checkServerOrigin(server, config.ServerURLOrigin{Source: "--server", ExecEntryArgument: true}); err != nil {
			return "", "", config.CASource{}, entryChoice{}, err
		}
	}

	// A shim call is flag-driven by definition: an absent --server must fail
	// here, never be filled from the environment below.
	if server == "" && shim {
		return "", "", config.CASource{}, entryChoice{}, serverRequiredError()
	}
	if server == "" {
		server = os.Getenv(config.EnvURL)
		if server == "" {
			return "", "", config.CASource{}, entryChoice{}, serverNeededError()
		}
		if err := checkServerOrigin(server, config.ServerURLOrigin{Source: config.EnvURL}); err != nil {
			return "", "", config.CASource{}, entryChoice{}, err
		}
	}

	if caIn == "" {
		if cfg == nil {
			return "", "", config.CASource{}, entryChoice{}, marked(errors.New("config is not loaded"), errNoFixInKubeconfig)
		}
		identified, ierr := identifyEntry(cfg, server, wantName, cluster, shim)
		if ierr != nil {
			return "", "", config.CASource{}, entryChoice{}, ierr
		}
		choice = entryChoice{known: true, name: identified}
		if variable := config.EnvCACertFor(server); variable != "" {
			caIn, from = variable, config.CASource{Kind: config.CASourceVariable}
		} else {
			if err := serverCARefusal(cfg, server, identified); err != nil {
				return "", "", config.CASource{}, entryChoice{}, err
			}
			var entry string
			caIn, entry = caForServer(cfg, server, identified)
			if caIn != "" {
				from = config.CASource{Kind: config.CASourceEntry, Entry: entry}
			}
		}
	}
	return server, caIn, from, choice, nil
}

// serverNeededError is the refusal of a call with no server: the exec
// entry's arguments come first, then the variable.
func serverNeededError() *clierr.Error {
	return withMarker(clierr.New(clierr.CodeValidation,
		"--server is required: add --server <url> to the exec block's args in the kubeconfig, or set "+config.EnvURL), errFixInKubeconfig)
}

// checkServerOrigin refuses a server URL the plugin cannot use: one that
// carries userinfo, holds an @ after the host or does not parse, or whose
// scheme is not http or https. origin names where the URL came from.
func checkServerOrigin(server string, origin config.ServerURLOrigin) error {
	canonical, cerr := credhelper.CheckServerURL(server)
	if cerr != nil {
		return inKubeconfig(origin.Refusal(cerr))
	}
	if !config.IsSupportedScheme(canonical) {
		return inKubeconfig(origin.Refusal(config.ErrServerURLScheme))
	}
	return nil
}

// caReadError is the refusal of a CA that cannot be read. The flag and the
// variable are values the exec block or the environment of kubectl supplies,
// so a change there answers it; the CA path a profile or plugin login saves
// is in config.yaml, which no change inside kubectl or the kubeconfig reaches.
func caReadError(from config.CASource, cause error) *clierr.Error {
	marker := errFixInKubeconfig
	if from.Kind == config.CASourceEntry {
		marker = errNoFixInKubeconfig
	}
	if ce, ok := errors.AsType[*clierr.Error](config.CAFileRefusal(cause)); ok {
		return withMarker(ce, marker)
	}
	return withMarker(clierr.New(clierr.CodeValidation, cause.Error()), marker)
}

// schemeRE matches an explicit URI scheme followed by "://", independent of
// url.Parse's inference. url.Parse parses "host:8443" as scheme "host" and
// fails on schemeless bracketed IPv6, so syntactic detection is necessary.
var schemeRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+\-.]*://`)

// ApplyDefaultScheme prepends "https://" when the value has no scheme, so
// that both the flag fast path and resolveConn share one normalization policy.
// An empty input is returned unchanged so the caller can detect the "no flag"
// case. Scheme detection uses schemeRE rather than url.Parse to handle
// host:port and bracketed IPv6 authorities correctly.
func ApplyDefaultScheme(s string) string {
	if s == "" {
		return s
	}
	if !schemeRE.MatchString(s) {
		return "https://" + s
	}
	return s
}

// extTokensPath and ErrExtGroupAbsent are reached ONLY through the Rancher
// proxy path on the LOCAL cluster's apiserver - ext.cattle.io is an
// aggregated/CRD API, never served at the server root, so a bare /apis/...
// 404s on every Rancher.
const ExtTokensPath = "/k8s/clusters/local/apis/ext.cattle.io/v1/tokens"

// ErrExtGroupAbsent signals a 404 on the derived token create call itself - the aggregated
// ext.cattle.io API isn't served (an older Rancher), not that some other
// resource is missing.
var ErrExtGroupAbsent = errors.New("ext.cattle.io not served")

// errCredentialUnauthorized and errCredentialForbidden wrap the two
// rejections a request made with a stored credential can receive, as
// opposed to a network/TLS failure or a server error. They are separate
// because they need different handling: a 401 says the credential itself is
// no longer valid, a 403 says the credential is valid but the permission is
// missing, which no re-authentication fixes.
var (
	errCredentialUnauthorized = errors.New("credential rejected")
	errCredentialForbidden    = errors.New("credential lacks permission to create tokens")
)

// CreateDerivedToken asks the ext Token store to create a purpose-made derived
// token (bearer bearerToken), scoped to clusterID when set (spec.clusterName,
// the same field internal/engine/extres/create.go's `create token --cluster`
// uses), carrying description as spec.description. It returns what the create
// left behind - the resource name, bearer, and expiry when the response
// identified them - on the error path too, so a caller that must clean up
// knows what exists. ErrExtGroupAbsent signals the group-level 404 that means
// an older Rancher; errCredentialUnauthorized and errCredentialForbidden
// signal a 401 and a 403 (the bearer credential is bad, or lacks the
// permission), distinct from any other error (network/TLS/5xx), which
// callers must treat as a real failure, not a "try something else" signal. ttlMs <= 0 omits
// spec.ttl entirely (server default). This is the SAME derived-token path
// `auth login` uses (via resolveProviderLoginToken in package auth), so
// get-token's stored-credential path creates exactly the same shape of token.
//
// The create is a raw request, built by kube.NewWriteRequest so it carries
// the field manager, and does not go through the provider's cluster client
// for two reasons: it sends on the *http.Client its caller passes, built by
// httpx.New for the Rancher server with the CA that caller resolved and, for
// the token commands, the wrapper that words a certificate failure for the
// command that ran, while the cluster client builds its own transport from
// the connection settings; and it returns the sentinels and the partial
// result described above, which every caller reads and answers with its own
// fallback, while the cluster client returns neither.
func CreateDerivedToken(ctx context.Context, client *http.Client, base, bearerToken, clusterID string, ttlMs int64, description string) (CreateResult, error) {
	spec := map[string]any{
		"description": description,
	}
	if ttlMs > 0 {
		spec["ttl"] = ttlMs
	}
	if clusterID != "" {
		spec["clusterName"] = clusterID
	}
	r, resp, err := postTokenCreate(ctx, client, base+ExtTokensPath, bearerToken, map[string]any{"spec": spec}, TokenKindExt, description, extCreateVerb)
	if err != nil {
		return r, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return r, ErrExtGroupAbsent
	}
	if r.Bearer == "" {
		return r, withMarker(clierr.New(clierr.CodeGeneric, "token create response contained no bearer token"), errNoFixInKubeconfig)
	}
	return r, nil
}

// postTokenCreate POSTs one token create and classifies what it left
// behind. verb names the operation in error text ("creating derived
// token"). Every failure the two create routes answer the same way is
// returned here: a transport failure (cause kept, so a cancelled operation
// stays recognizable as cancellation after cleanup wraps it), a 401 or a
// 403 on the bearer, and any status other than 200, 201, and 404. The
// caller is left with 404 and success, which mean different things on each
// route. kind decides how the request is built: the ext route builds it with
// kube.NewWriteRequest, so the create names the field manager, and the v3
// route with http.NewRequestWithContext because Rancher's own API takes no
// field manager.
func postTokenCreate(ctx context.Context, client *http.Client, url, bearer string, body map[string]any, kind TokenKind, description, verb string) (CreateResult, *http.Response, error) {
	notAttempted := CreateResult{Outcome: CreateNotAttempted, Kind: kind, Marked: description != ""}
	raw, err := json.Marshal(body)
	if err != nil {
		return notAttempted, nil, flowErrorf("building the token create request: %w", err)
	}
	// written reports whether the create was sent whole: a lost response
	// after that may follow a token the server created.
	ctx, written := httpx.TraceWrite(ctx)
	var req *http.Request
	if kind == TokenKindExt {
		req, err = kube.NewWriteRequest(ctx, http.MethodPost, url, bytes.NewReader(raw))
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	}
	if err != nil {
		return notAttempted, nil, flowErrorf("building the token create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)

	createdAt := time.Now().UTC().Format(time.RFC3339)
	resp, respBody, err := httpx.Do(client, req)
	r := classifyCreate(resp, respBody, err, written(err), createdAt, description != "", kind)
	if err != nil {
		if ce := tlstrust.TypedError(err); ce != nil {
			return r, nil, fromBelow(ce)
		}
		return r, nil, withMarker(clierr.New(clierr.CodeGeneric, verb+": "+err.Error()).WithCause(err), errNoFixInKubeconfig)
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNotFound:
		return r, resp, nil
	case http.StatusUnauthorized:
		return r, resp, fmt.Errorf("%w: %w", errCredentialUnauthorized, clierr.ResponseError(http.MethodPost, resp.StatusCode, respBody))
	case http.StatusForbidden:
		return r, resp, fmt.Errorf("%w: %w", errCredentialForbidden, clierr.ResponseError(http.MethodPost, resp.StatusCode, respBody))
	default:
		return r, resp, fromBelow(clierr.FromResponse(verb, http.MethodPost, resp.StatusCode, respBody, nil))
	}
}

// hostLoginDescription is the description a token create carries when no
// login operation owns it: get-token's per-cluster creates, which no cleanup
// path has to find again.
func hostLoginDescription() string {
	return clierr.LoginDescription(hostname())
}

// hostname is this machine's name for a token description; a machine that
// cannot name itself is "unknown".
func hostname() string {
	return clierr.LoginHost()
}

// matchingServerNames returns the names of the profiles and plugin logins whose URL
// matches server (compared by scheme+host via config.SameServerURL), sorted
// for determinism. caForServer and storedTokenForServer both select from this
// one candidate set, so a change to the matching policy cannot apply to one
// and silently diverge in the other.
func matchingServerNames(cfg *config.Config, server string) []string {
	return cfg.MatchingServerNames(server)
}

// errNoStoredCredential is storedCredToken's clean-miss sentinel: no
// eligible stored credential exists at all. Any other error
// storedCredToken returns is a real
// failure (network/TLS/5xx, or a resolution error for --cluster) that the
// caller must surface directly, never paper over with "interactive login
// required".
var errNoStoredCredential = errors.New("no usable stored login credential")

// errStoredCredentialRejected is a 401 on a user's stored credential, from
// the cluster list or the create: the caller runs the scoped interactive
// login for this invocation and never a plugin login.
var errStoredCredentialRejected = errors.New("the stored login credential was rejected")

// pluginCredentialRejected is a 401 on a plugin-created login: the caller
// takes the plugin-login flock and refreshes, at most one prompt.
type pluginCredentialRejected struct {
	name string
}

func (e *pluginCredentialRejected) Error() string {
	return "the kubectl login " + e.name + " was rejected by the server"
}

// storedCredential is one stored login credential with the entry it came
// from, so the caller can apply provenance-specific rules.
type storedCredential struct {
	name  string
	token string
	ref   config.ServerRef
	entry config.Server
}

// lookupFacts is what a call learns from reading config.yaml for the stored
// login lookup beyond the credential: the token-reuse setting as it read it
// (a config it could not read reads as off), the entry its --name identified
// and the user and auth config it records ("" for none), and whether the call
// keeps no plugin login (see StoredLogin).
type lookupFacts struct {
	reuseOn                    bool
	entry                      string
	entryUser, entryAuthConfig string
	noPluginLogin              bool
}

// provenanceTier orders candidates before any other rank: every user entry
// (any provenance but execLogin, including pre-provenance entries) ranks
// ahead of every plugin login entry.
func provenanceTier(s config.Server) int {
	if s.Provenance == clierr.ProvenanceExecLogin {
		return 1
	}
	return 0
}

// candidateRanker orders the entries that answer for one server URL when
// the call names none of them: lower is preferred. The provenance tier alone
// ranks them; the current server is no input. One ranker for both callers, for
// the reason MatchingServerNames gives for the candidate set itself - the entry
// a cache record is bound to and the entry a credential is read from must be
// the same entry, and a tie-break changed at one site and not the other would
// bind a record to an entry the credential lookup never chooses, so every
// record for that server becomes a miss.
func candidateRanker(cfg *config.Config) func(string) int {
	return func(n string) int {
		return provenanceTier(cfg.Entry(n))
	}
}

// isLoginIncomplete reports whether err says a login for the entry wrote
// its identity and has not settled it. It is the one identity verdict the
// plugin's lane decision treats as a clean miss; every other one, that
// code included, is terminal wherever it is met.
func isLoginIncomplete(err error) bool {
	ce, ok := errors.AsType[*clierr.Error](err)
	return ok && ce.Code == clierr.CodeLoginIncomplete
}

// storedTokenForServer finds the stored login credential the call may use
// for server. identified is the entry identifyEntry chose; when it is set,
// only that entry's credential is read, with a plugin login entry of the
// user the call names as the one fallback while token reuse is on (see
// identifiedCredential). With --user-id and no entry the call chooses among
// the entries that record that user (ownerCredential), and, with an auth
// config, that auth config or none. A call that names no entry and no user
// reads no user entry's login (pluginOnlyCredential). A plugin login entry
// is a candidate only while the token-reuse setting is on. The third result
// says the call keeps no plugin login: it signs in and keeps only the cluster
// token.
func storedTokenForServer(cfg *config.Config, store CredentialReader, server, identified string, user userCheck) (storedCredential, bool, bool, error) {
	switch {
	case identified != "":
		return identifiedCredential(cfg, store, server, identified, user)
	case user.userID != "":
		sc, ok, err := ownerCredential(cfg, store, server, user)
		return sc, ok, false, err
	}
	return pluginOnlyCredential(cfg, store, server)
}

// ownerCredential is the lookup for a call with --user-id that named no
// entry: the entries for the URL that record the user, user entries before
// plugin login entries (the latter only while token reuse is on), then by
// name. The first that holds a credential answers and the rest are not
// read; a read that fails ends the lookup with the failure, since the entry
// that failed might have been the answer. An entry that records no owner is
// never a candidate.
func ownerCredential(cfg *config.Config, store CredentialReader, server string, user userCheck) (storedCredential, bool, error) {
	candidates := cfg.OwnedServerNames(server, user.userID, user.authConfig)
	// An entry whose URL cannot be used answers no call: its login is never
	// read for the host read from that URL.
	candidates = slices.DeleteFunc(candidates, func(n string) bool { return !usableEntry(cfg, n) })
	if !cfg.TokenReuse {
		candidates = slices.DeleteFunc(candidates, func(n string) bool {
			return cfg.Entry(n).Provenance == clierr.ProvenanceExecLogin
		})
	}
	rankOf := candidateRanker(cfg)
	// With an auth config the entries that recorded it come first, then the
	// ones that recorded none; each group keeps the fixed order.
	sort.SliceStable(candidates, func(i, j int) bool {
		if gi, gj := cfg.OwnedGroupOrder(candidates[i], user.authConfig), cfg.OwnedGroupOrder(candidates[j], user.authConfig); gi != gj {
			return gi < gj
		}
		return rankOf(candidates[i]) < rankOf(candidates[j])
	})
	for _, n := range candidates {
		cred, ok, err := readEntryCredential(cfg, store, n)
		if err != nil || ok {
			return cred, ok, err
		}
	}
	return storedCredential{}, false, nil
}

// pluginOnlyCredential is the lookup for a call that named no entry and no
// user: it reads no login stored with auth login, whatever user entries the
// server has. Only the plugin's own login entries answer, and only while
// token reuse is on: one answers whatever its user. With several the call
// signs in and keeps only the cluster token, so no plugin login is read or
// written for it (the third result), and a cache record of that sign-in is
// bound to the exact list of plugin logins.
func pluginOnlyCredential(cfg *config.Config, store CredentialReader, server string) (storedCredential, bool, bool, error) {
	if !cfg.TokenReuse {
		return storedCredential{}, false, false, nil
	}
	// An entry whose URL cannot be used answers no call: its login is never
	// read for the host read from that URL.
	plugins := slices.DeleteFunc(cfg.PluginLoginEntries(server), func(n string) bool { return !usableEntry(cfg, n) })
	switch len(plugins) {
	case 0:
		return storedCredential{}, false, false, nil
	case 1:
		cred, ok, err := readEntryCredential(cfg, store, plugins[0])
		return cred, ok, false, err
	}
	return storedCredential{}, false, true, nil
}

// resolveClusterIDForCreate resolves clusterID (an id, a display name, "",
// or "local") to its Cluster id before creating, reading the clusters the
// bearer's user can read from steve. "" and "local" send no request: an
// omitted --cluster creates an unscoped token, and "local" always means the
// local cluster. An id that is also another cluster's display name wins;
// warning names the others.
func resolveClusterIDForCreate(ctx context.Context, client *http.Client, base, bearerToken, clusterID string) (id, warning string, err error) {
	if clusterID == "" || clusterID == "local" {
		return clusterID, "", nil
	}
	get := pluginGetter(client, base, bearerToken)
	list, err := steve.Clusters(ctx, get)
	if err != nil {
		return "", "", fromBelow(err)
	}
	id, warning, err = steve.ResolveCluster(ctx, get, list, clusterID, pluginClusterText(clusterID, list))
	if ce, ok := errors.AsType[*clierr.Error](err); ok && (ce.Code == clierr.CodeNotFound || ce.Code == clierr.CodeAmbiguousSelection) {
		// The text asks for another --cluster value in the exec block.
		return id, warning, inKubeconfig(err)
	}
	return id, warning, fromBelow(err)
}

// pluginClusterListMax bounds the clusters a plugin NOT_FOUND names.
const pluginClusterListMax = 10

// pluginClusterText returns the message texts for the exec plugin's lookup of
// cluster v. Its NOT_FOUND error and its RBAC error for a refused (HTTP 403)
// get of the cluster by its id list the clusters the user can read and give no
// hint. When v can be a cluster id both end with reimportedClusterRemedy: the
// lookup is where the call for a deleted cluster fails. With no cluster to
// list the suffix is empty and steve.ResolveCluster writes the RBAC message
// for a user who can read none.
func pluginClusterText(v string, list []steve.Cluster) engine.MatchText {
	names := make([]string, 0, min(len(list), pluginClusterListMax)+1)
	for _, c := range list[:min(len(list), pluginClusterListMax)] {
		n := clierr.ShellQuote(c.ID)
		if c.DisplayName != "" {
			n += " (" + c.DisplayName + ")"
		}
		names = append(names, n)
	}
	if more := len(list) - pluginClusterListMax; more > 0 {
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	readable := ""
	if len(names) > 0 {
		readable = "; the clusters you can read: " + strings.Join(names, ", ")
		if len(validation.IsDNS1123Subdomain(v)) == 0 {
			readable += "; " + reimportedClusterRemedy()
		}
	}
	return engine.MatchText{Noun: "cluster", Plural: "clusters", Flag: "--cluster",
		NotFound: "cluster not found: " + clierr.ShellQuote(v) +
			"; it is not among the clusters you can read; pass a cluster id or display name" + readable,
		RBACSuffix: readable}
}

// pluginGetter sends steve GETs with bearer through client. Every non-2xx
// answer's error holds the status (clierr.HTTPStatus), which the steve
// readers word; a 401's also matches errCredentialUnauthorized, so
// classifyRejection keeps its sign-in rule, and any other is classified by
// the status table.
func pluginGetter(client *http.Client, base, bearer string) steve.Getter {
	return func(ctx context.Context, r steve.Request) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+r.Path(), nil)
		if err != nil {
			return nil, withMarker(clierr.New(clierr.CodeGeneric, "resolving --cluster: "+err.Error()), errNoFixInKubeconfig)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Accept", "application/json")
		resp, body, err := httpx.Do(client, req)
		if err != nil {
			if ce := tlstrust.TypedError(err); ce != nil {
				return nil, fromBelow(ce)
			}
			return nil, withMarker(clierr.New(clierr.CodeGeneric, "resolving --cluster: "+err.Error()), errNoFixInKubeconfig)
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return body, nil
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("resolving --cluster: %w: %w", errCredentialUnauthorized,
				clierr.ResponseError(http.MethodGet, resp.StatusCode, body))
		}
		return nil, fromBelow(clierr.FromResponse("resolving --cluster", http.MethodGet, resp.StatusCode, body, nil))
	}
}

// legacyTokenTTL is the bounded staleness a legacy (pre-ext.cattle.io)
// Rancher's stored-credential fallback caches under, since the raw stored
// login token carries no expiry of its own to propagate: caching nothing
// (a zero expiry) would force a full create-then-404 round trip on every
// single invocation, but caching forever would mean serving a revoked
// token indefinitely. 15 minutes trades a little staleness for a lot fewer
// round trips.
const legacyTokenTTL = 15 * time.Minute

// storedCredToken creates a cluster-scoped token from the stored login
// credential for server, non-interactively: a user credential takes the
// same derived-token path `auth login` uses, a plugin-created one takes
// the fail-closed cluster-token chain. errNoStoredCredential means no eligible stored
// credential was found; errStoredCredentialRejected and
// *pluginCredentialRejected are the two 401 outcomes, and a 403 is an RBAC
// error; see classifyRejection. An unreadable config.yaml is noticed
// and also falls through to errNoStoredCredential, unless the call names an
// entry (its --name) or the connection setup identified one: the sign-in that follows is then
// checked against that entry's recorded user, which this load would have
// read, so the call stops with configUnreadableError. Any other non-nil error
// is a real failure (network/TLS/5xx, or an unresolvable --cluster) that
// the caller must surface directly.
// wantName is the exec block's --name; identifyEntry decides which profile or
// kubectl login, if any, it means, and everything below reads only that one.
// ignoreCurrentContext is the shim's flag-driven mode - see
// runParams.legacyShim.
// The second result is the token-reuse setting as this call read it, so the
// caller decides the plugin lane without loading config.yaml again; a config
// it could not read reads as off.
// storedCredToken also reports the cache binding a record written on this
// invocation belongs to, from the same config load it made here: the
// identified entry alone when its own credential answered, and otherwise
// what the lookup for this call reads (config.CacheBindingForLookup),
// which also binds the record of an interactive sign-in that follows.
// storedCredToken sends every request with the stored login over one client
// from clients: one that verifies the server, except for a plugin login
// entry that has no saved CA and whose login came from a sign-in that did
// not verify the server, when the call passes --skip-verify. A 401 over the
// client that verifies the server is marked (rejectedOverVerified), and the
// sign-in that follows verifies the server too.
func (t tokenCmd) storedCredToken(ctx context.Context, clients *callClients, server, clusterID, wantName string, ignoreCurrentContext bool, p runtime.Prompter) (Token, lookupFacts, config.CacheBinding, error) {
	cfg, err := config.LoadForPlugin(t.dir, t.anchorStamp())
	if err != nil {
		return Token{}, lookupFacts{}, config.CacheBinding{}, t.unreadableConfig(err, wantName, ignoreCurrentContext, p)
	}
	// With token reuse on, a credentials.yaml or a credential store change
	// record another version of the CLI wrote is a file the plugin login
	// would read or write, and that version still uses it: this call acts as
	// on a bare install. Token reuse is off for it: no login is kept, and it
	// writes no cache record. The change lives in this call's own load.
	noRecord := cfg.TokenReuse && config.CheckCredentialFilesVersion(t.dir, cfg) != nil
	if noRecord {
		cfg.TokenReuse = false
	}
	bindingOf := func(b config.CacheBinding) config.CacheBinding {
		if noRecord {
			return config.NoCacheRecord()
		}
		return b
	}
	lookup := lookupStoredLogin(cfg, t.store, server, wantName, clusterID, ignoreCurrentContext, t.resolved, t.user)
	if first := lookup.Err; config.IsConfigChangedDuringRead(first) {
		// config.yaml changed while a credential helper was read: the token
		// is dropped before anything is sent with it, config.yaml is built
		// again through the one builder, with the binding stamp read before
		// that load, and the call is resolved once more against it - an
		// ignored file is the bare install, a profile that is gone identifies
		// nothing, a renewed one is read again. A change during this second
		// read is the error, retryable; there is no third. When nothing moved
		// during it, the stamp file and config.yaml disagree and stay so:
		// the error is config.SecondReadError's refusal, whose remedy is a
		// login.
		cfg, err = config.LoadForPlugin(t.dir, config.NewCacheAnchor(t.dir).Stamp)
		if err != nil {
			return Token{}, lookupFacts{}, config.CacheBinding{}, t.unreadableConfig(err, wantName, ignoreCurrentContext, p)
		}
		noRecord = cfg.TokenReuse && config.CheckCredentialFilesVersion(t.dir, cfg) != nil
		if noRecord {
			cfg.TokenReuse = false
		}
		lookup = lookupStoredLogin(cfg, t.store, server, wantName, clusterID, ignoreCurrentContext, t.resolved, t.user)
		if lookup.Err != nil {
			lookup.Err = fromBelow(config.SecondReadError(t.dir, first, lookup.Err))
		}
	}
	facts := lookupFacts{reuseOn: cfg.TokenReuse, entry: lookup.Identified, entryUser: lookup.entryUser, entryAuthConfig: lookup.entryAuthConfig, noPluginLogin: lookup.noPluginLogin}
	if lookup.identifiedErr {
		return Token{}, facts, config.CacheBinding{}, lookup.Err
	}
	identified := lookup.Identified
	// Every record this call leads to is made after a read of t.store,
	// the stored credential's or the interactive fallback's because the
	// store held nothing, so each binding names that store; which backend
	// it read is asked at the write, once the read has fixed it. The
	// binding is built from this load alone, so building it after the read
	// changes nothing.
	binding := bindingOf(config.CacheBindingForLookup(t.cacheDir(), cfg, server, identified, "", t.user.userID, t.user.authConfig, ignoreCurrentContext).ReadFrom(t.store))
	switch lookup.Outcome {
	case LookupRefused, LookupReadFailed:
		// A hard store/helper failure (missing binary, timeout, malformed
		// response, version mismatch, backend outage) must surface, never be
		// papered over by falling through to interactive auth.
		return Token{}, facts, binding, lookup.Err
	case LookupNone:
		return Token{}, facts, binding, errNoStoredCredential
	}
	sc := lookup.cred
	// The entry that answered decides the binding: the identified entry's
	// own credential binds the record to that entry alone, and so does a
	// sign-in after the server rejects it.
	binding = bindingOf(config.CacheBindingForLookup(t.cacheDir(), cfg, server, identified, sc.name, t.user.userID, t.user.authConfig, ignoreCurrentContext).ReadFrom(t.store))
	// The one stored login reused without verifying the server: a plugin
	// login entry that was signed in with --skip-verify and saves no CA, by a
	// call that passes --skip-verify. Every other goes over a verified client,
	// whose refusal under --skip-verify names the entry and its remedies.
	var client *http.Client
	lead := ""
	verified := !clients.skipVerify || sc.entry.Provenance != clierr.ProvenanceExecLogin || !sc.entry.SignedInWithSkipVerify || sc.entry.CA != ""
	if verified {
		remedy := clients.callRemedy()
		if clients.skipVerify {
			// The entry whose CA the call reads from config.yaml: the save
			// names it when the CA did not come from an entry.
			_, caEntry := caForServer(cfg, server, identified)
			lead, remedy = clients.storedLoginRefusal(sc, caEntry)
		}
		client, err = clients.verified(remedy)
	} else {
		client, err = clients.signInClient()
	}
	if err != nil {
		return Token{}, facts, binding, err
	}
	stored, ref := sc.token, sc.ref
	base := kube.BaseURL(server)
	resolvedCluster, warning, rerr := resolveClusterIDForCreate(ctx, client, base, stored, clusterID)
	if rerr != nil {
		return Token{}, facts, binding, withLead(markRejection(t.classifyRejection(rerr, sc, clusterID, true, p), verified), lead)
	}
	if warning != "" {
		p.Notice(warning)
	}
	isPlugin := sc.entry.Provenance == clierr.ProvenanceExecLogin
	var created CreateResult
	if isPlugin {
		created, err = createClusterToken(ctx, client, base, stored, resolvedCluster, hostLoginDescription())
	} else {
		created, err = CreateDerivedToken(ctx, client, base, stored, resolvedCluster, 0, hostLoginDescription())
	}
	bearer, expiresAt := created.Bearer, created.ExpiresAt
	if err != nil {
		switch {
		case errors.Is(err, ErrExtGroupAbsent) && !isPlugin && t.user.userID != "":
			// The stored login itself would be handed kubectl, and no
			// response says whose it is.
			return Token{}, facts, binding, t.user.noOwnerWithoutExtTokens(sc.name)
		case errors.Is(err, ErrExtGroupAbsent) && !isPlugin:
			// Legacy Rancher with no ext.cattle.io: use the stored token
			// itself, matching auth login's own fallback. The stored token
			// normally carries no expiry of its own, so cache it for a
			// bounded, conservative TTL rather than never (a zero expiry) or
			// forever.
			//
			// But when the backing store is a credential helper serving a
			// SHORT-LIVED token (one with a real expiresAt, held in memory
			// only), that token must NOT be persisted to the on-disk cache,
			// and its returned expiry must never outlast the helper's real
			// one: cap the expiry at the helper's, and mark it noDiskCache.
			expiry := time.Now().Add(legacyTokenTTL)
			noDiskCache := false
			if slt, isSLT := t.store.(config.ShortLivedTokenStore); isSLT {
				if helperExp, short := slt.ShortLivedTokenExpiry(ref); short {
					noDiskCache = true
					if helperExp.Before(expiry) {
						expiry = helperExp
					}
				}
			}
			if noDiskCache {
				p.Notice("this Rancher does not serve ext.cattle.io; serving the credential-helper token from memory only (not cached to disk)")
			} else {
				p.Notice(fmt.Sprintf("this Rancher does not serve ext.cattle.io; caching the stored login token for %s", legacyTokenTTL))
			}
			return Token{Token: stored, ExpiresAt: expiry.UTC().Format(time.RFC3339), noDiskCache: noDiskCache, binding: binding, loginToken: stored, loginClient: client, storedName: sc.name, storedEntry: sc.entry}, facts, binding, nil
		case errors.Is(err, errCredentialUnauthorized), errors.Is(err, errCredentialForbidden):
			return Token{}, facts, binding, markRejection(t.classifyRejection(err, sc, resolvedCluster, created.Kind == TokenKindExt, p), verified)
		default:
			if created.Outcome == CreateUnknown {
				err = unknownCreateError(err)
			}
			return Token{}, facts, binding, withLead(missingClusterCreateError(err, resolvedCluster), lead)
		}
	}
	// The child token is CLI-created even when the stored parent is not:
	// its cleanup deletes it with the parent bearer whatever the parent's
	// provenance.
	fresh := newFreshToken(created, client, base, stored)
	if t.user.userID != "" {
		if oerr := t.user.checkCreatedOwner(ctx, cfg, created, fresh, sc); oerr != nil {
			return Token{}, facts, binding, oerr
		}
		if t.user.authConfig != "" {
			// A response that names no auth config cannot be checked. One that
			// names another is recorded on an entry that recorded none, so a
			// later call without --name goes on to the next entry and one with
			// a --name that identifies it is refused before any request, and
			// the call fails.
			if created.AuthConfig == "" {
				return Token{}, facts, binding, t.user.refuseNoAuthConfig(ctx, created, fresh, sc)
			}
			if sc.entry.User.ID != "" && sc.entry.AuthConfig == "" {
				if !config.RecordableServerText(created.AuthConfig) {
					return Token{}, facts, binding, t.user.refuseUnrecordableAuthConfig(ctx, created, fresh)
				}
				binding, _ = binding.RecordAuthConfig(t.dir, sc.name, created.AuthConfig)
			}
			if created.AuthConfig != t.user.authConfig {
				return Token{}, facts, binding, t.user.refuseOtherAuthConfig(ctx, cfg, created, fresh, sc)
			}
		}
	}
	return Token{Token: bearer, ExpiresAt: expiresAt, fresh: fresh, binding: binding, loginToken: stored, loginClient: client, storedName: sc.name, storedEntry: sc.entry}, facts, binding, nil
}

// unreadableConfig is what a load of config.yaml in storedCredToken that
// failed gives the call. A version that is not an integer, or a body no build
// of this version writes, is refused as at every other load of the call. A call that names an entry may have read
// config.yaml for it only there (one with --cacert reads it nowhere before),
// so the name is the condition, not what the first read identified; it stops
// with configUnreadableError. The shim's name is a cache label, not an entry.
// Any other call is noticed and goes on as one with no stored credential.
func (t tokenCmd) unreadableConfig(err error, wantName string, ignoreCurrentContext bool, p runtime.Prompter) error {
	if config.IsConfigValidationRefusal(err) {
		return fromBelow(err)
	}
	entry, identified := t.resolved.name, t.resolved.name != ""
	if !identified && !ignoreCurrentContext {
		entry = wantName
	}
	if entry != "" {
		return configUnreadableError(entry, identified, err)
	}
	p.Notice(fmt.Sprintf("config unreadable: %v - skipping token creation from the stored credential", err))
	return errNoStoredCredential
}

// classifyRejection maps a 401 or 403 from any credential-authenticated
// request before or at the create onto the provenance-specific rule. A
// 403 authenticates but cannot create tokens: the permission error is
// surfaced and never prompts, because a new login yields the same RBAC.
// cluster is the cluster the create names, "" for a token for Rancher
// itself. The 403 of a create for a token for Rancher itself is the user's
// missing permission to create tokens, which an administrator grants. The
// 403 of a create that names a cluster is Rancher's refusal of the user's
// access to that cluster, which a stored login that could create tokens
// before shows; the text names who can give the access. ext says the refused
// create was of an ext token: a stored plugin login on a Rancher without
// ext.cattle.io creates through the Norman route, whose text names no ext
// resource.
func (t tokenCmd) classifyRejection(err error, sc storedCredential, cluster string, ext bool, p runtime.Prompter) error {
	switch {
	case errors.Is(err, errCredentialForbidden) && cluster != "":
		return withMarker(clierr.New(clierr.CodeRBAC,
			fmt.Sprintf("the stored login credential for %q cannot create tokens: %s; "+grantCluster, sc.name, clierr.From(err).Message, clierr.ShellQuote(cluster))).WithCause(err), errNoFixInKubeconfig)
	case errors.Is(err, errCredentialForbidden):
		return withMarker(clierr.New(clierr.CodeRBAC,
			fmt.Sprintf("the stored login credential for %q cannot create tokens: %s; %s", sc.name, clierr.From(err).Message, noTokenPermissionTextOf(sc.entry.User.ID, configStatusEntry(sc), ext))).WithCause(err), errNoFixInKubeconfig)
	case errors.Is(err, errCredentialUnauthorized) && sc.entry.Provenance == clierr.ProvenanceExecLogin:
		return &pluginCredentialRejected{name: sc.name}
	case errors.Is(err, errCredentialUnauthorized):
		msg := clierr.Sprintf("the stored login credential for %q was rejected (%s); falling back to interactive login", sc.name, runtime.FilterRemedies(clierr.From(err).Message))
		// auth login refuses a name of the exec plugin's own login entries;
		// the sign-in this falls back to is the one way to a login there.
		if login, ok := config.LoginHintFor(sc.name); ok {
			msg = clierr.TextOf(msg, clierr.Lead("; refresh it with: "), login)
		}
		p.Notice(msg.Marked())
		return errStoredCredentialRejected
	}
	return err
}

// serverCARefusal is the refusal of a call whose CA comes from the profiles
// at server when they do not all hold the same CA: the identified profile's,
// or with none identified the first profile's at server. Every profile at one
// server uses one CA, and the plugin never picks one of two. A call that
// identified a plugin login reads that login's own CA and is not refused.
func serverCARefusal(cfg *config.Config, server, identified string) error {
	name := identified
	if name == "" {
		profiles := cfg.ProfilesAtServer(server)
		if len(profiles) == 0 {
			return nil
		}
		name = profiles[0]
	}
	err := cfg.CheckServerCA(name)
	if ce, ok := errors.AsType[*clierr.Error](err); ok {
		return withMarker(ce, errNoFixInKubeconfig)
	}
	return err
}

// caForServer returns the CA of the profile or plugin login the call means,
// and its name: the identified entry's, when identifyEntry found one, even
// if it has none. Otherwise the CA of the profiles whose URL matches server
// (compared by scheme+host via SameServerURL), which every profile at one
// server shares; with no profile there, the CA of a plugin login there; ""
// if none matches - an explicit --server with no --cacert never silently
// borrows a different server's trust root. The name is the first by sorted
// name, so repeated calls with the same config always return the same CA
// regardless of map-iteration order; no profile is preferred for being the
// default.
func caForServer(cfg *config.Config, server, identified string) (ca, entry string) {
	if identified != "" {
		return cfg.Entry(identified).CA, identified
	}
	if profiles := cfg.ProfilesAtServer(server); len(profiles) > 0 {
		return cfg.Profiles[profiles[0]].CA, profiles[0]
	}
	matches := matchingServerNames(cfg, server)
	if len(matches) == 0 {
		return "", ""
	}
	return cfg.Entry(matches[0]).CA, matches[0]
}
