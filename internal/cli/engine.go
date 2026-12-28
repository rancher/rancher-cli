package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/kube"
	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/telemetry"
)

// rootTimeout bounds the rootClient's HTTP requests. A package var (rather
// than a constant) so tests can shrink it - mirrors keyringProbeTimeout's
// test-shrinkable pattern in internal/config/credstore.go.
var rootTimeout = 30 * time.Second

// actionTimeout bounds one steve action POST: Rancher fetches the chart and
// creates the operation's objects before it answers. A package var so tests
// can shrink it.
var actionTimeout = 5 * time.Minute

// clientFactory implements engine.ClusterClientFactory for one invocation.
// Config + credentials resolve exactly once: one server, one token,
// one context snapshot per invocation - a concurrent `auth login` cannot
// swap identity between Plan and Execute.
type clientFactory struct {
	dir   string
	store config.CredStore
	// cfg is the config the run loaded, which the factory resolves its
	// server and credential from: it loads none of its own.
	cfg *config.Config
	// afterResolve is called with the connection right after it is
	// resolved; nil when nothing follows the resolution.
	afterResolve func(config.Effective)

	once       sync.Once
	eff        config.Effective
	resolveErr error

	// clustersOnce reads the clusters the caller can read at most once per
	// invocation, so resolving N distinct display names (create kubeconfig
	// --clusters a,b,c) costs one collection read, not N.
	clustersOnce sync.Once
	clusterList  []steve.Cluster
	clustersErr  error

	mu       sync.Mutex
	cache    map[string]engine.ClusterClient
	resolved map[string]string // ResolveCluster memo: nameOrID → cluster id
	notices  []string          // ResolveCluster warnings, each recorded once

	// rootOnce memoizes the root client (and its underlying httpx-built
	// http.Client) exactly once per invocation, same rationale as the
	// per-cluster cache above: one TLS-configured client, not one per call.
	rootOnce sync.Once
	root     engine.RootClient
	rootErr  error

	// actionOnce builds the action client at most once per invocation, with
	// its own http.Client for its own timeout.
	actionOnce sync.Once
	action     engine.ActionClient
	actionErr  error

	// nodeActionOnce builds the node action client at most once per
	// invocation, with its own http.Client for its own timeout.
	nodeActionOnce sync.Once
	nodeAction     engine.NodeActionClient
	nodeActionErr  error

	// cloudCredentialOnce builds the cloud credential client at most once per
	// invocation, with its own http.Client for its own timeout.
	cloudCredentialOnce sync.Once
	cloudCredential     engine.CloudCredentialClient
	cloudCredentialErr  error

	// normanClusterOnce builds the Norman cluster client at most once per
	// invocation, with its own http.Client for its own timeout.
	normanClusterOnce sync.Once
	normanCluster     engine.NormanClusterClient
	normanClusterErr  error

	// selection is the profile the run named with --profile or
	// RANCHER_CLI_PROFILE; zero for none.
	selection config.Selection

	// serverInfoOnce memoizes the /rancherversion version+edition read
	// exactly once per invocation (f is itself the per-invocation instance):
	// the capability detector and any future consumer sharing this factory
	// issue at most one GET regardless of how many times ServerInfo is
	// called.
	serverInfoOnce sync.Once
	serverInfo     provider.ServerInfo
	serverInfoErr  error
}

func newClientFactory(dir string, store config.CredStore) *clientFactory {
	return &clientFactory{
		dir:      dir,
		store:    store,
		cache:    map[string]engine.ClusterClient{},
		resolved: map[string]string{},
	}
}

// withConfig makes the factory resolve from cfg, the config the run loaded,
// and call afterResolve, when set, with the connection it resolves.
func (f *clientFactory) withConfig(cfg *config.Config, afterResolve func(config.Effective)) *clientFactory {
	f.cfg, f.afterResolve = cfg, afterResolve
	return f
}

// withSelection makes the factory resolve the profile the selection
// names, in place of the default.
func (f *clientFactory) withSelection(sel config.Selection) *clientFactory {
	f.selection = sel
	return f
}

// factoryResolveHook is set by tests only. It is called each time a client
// factory resolves the server and credential of its run, before the
// connection is resolved from the run's config.
var factoryResolveHook func()

func (f *clientFactory) resolve() (config.Effective, error) {
	f.once.Do(func() {
		if factoryResolveHook != nil {
			factoryResolveHook()
		}
		if f.cfg == nil {
			f.resolveErr = clierr.New(clierr.CodeGeneric, "internal error: no config was loaded to resolve the connection from")
			return
		}
		f.eff, f.resolveErr = f.cfg.EffectiveFor(f.store, f.selection)
		if f.afterResolve != nil {
			f.afterResolve(f.eff)
		}
	})
	return f.eff, f.resolveErr
}

func (f *clientFactory) Cluster(_ context.Context, clusterID string) (engine.ClusterClient, error) {
	if clusterID == "" {
		return nil, clierr.New(clierr.CodeValidation, "cluster id must not be empty")
	}
	// Resolve config+credentials before locking: sync.Once serializes its own
	// first run, so the mutex only needs to guard the cache map - not the
	// one-time config file read.
	eff, err := f.resolve()
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.cache[clusterID]; ok {
		return c, nil
	}
	rc, err := kube.RESTConfig(eff, clusterID)
	if err != nil {
		return nil, err
	}
	c, err := provider.NewClusterClient(rc, clusterID, provider.WithLogin(eff.LoginRemedy))
	if err != nil {
		return nil, err
	}
	f.cache[clusterID] = c
	return c, nil
}

// ImpersonatedCluster is Cluster acting as another user; the memo key
// carries the identity so two subjects never share a client.
func (f *clientFactory) ImpersonatedCluster(_ context.Context, clusterID string, as engine.Impersonation) (engine.ClusterClient, error) {
	if clusterID == "" {
		return nil, clierr.New(clierr.CodeValidation, "cluster id must not be empty")
	}
	if as.User == "" {
		return nil, clierr.New(clierr.CodeValidation, "impersonated user must not be empty")
	}
	eff, err := f.resolve()
	if err != nil {
		return nil, err
	}
	// A cluster id cannot contain a NUL byte, so an impersonated key never
	// collides with a plain one.
	key := clusterID + "\x00as\x00" + as.User
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.cache[key]; ok {
		return c, nil
	}
	rc, err := kube.RESTConfigImpersonating(eff, clusterID, as.User)
	if err != nil {
		return nil, err
	}
	c, err := provider.NewClusterClient(rc, clusterID, provider.WithLogin(eff.LoginRemedy))
	if err != nil {
		return nil, err
	}
	f.cache[key] = c
	return c, nil
}

// Root resolves the memoized engine.RootClient for this invocation, building
// the underlying httpx client at most once (one server, one token, one
// TLS config per invocation).
func (f *clientFactory) Root() (engine.RootClient, error) {
	f.rootOnce.Do(func() {
		eff, err := f.resolve()
		if err != nil {
			f.rootErr = err
			return
		}
		if err := kube.RequireLogin(eff); err != nil {
			f.rootErr = err
			return
		}
		caPEM, err := eff.ResolveCA()
		if err != nil {
			f.rootErr = err
			return
		}
		hc, err := httpx.New(httpx.Options{
			CACert:        caPEM,
			Timeout:       rootTimeout,
			WrapTransport: tlstrust.WrapTransportFor(eff.URL, eff.TLSRemedy),
		})
		if err != nil {
			f.rootErr = err
			return
		}
		base := kube.BaseURL(eff.URL)
		f.root = &rootClient{base: base, token: eff.Token, login: eff.LoginRemedy, hc: hc}
		httpx.RegisterInstallIDFetcher(base, provider.InstallIDFetch(hc, base, eff.Token), false)
	})
	return f.root, f.rootErr
}

// rootClient implements engine.RootClient over httpx: one TLS-configured
// http.Client, bearer always attached (one policy - even for routes that
// are unauthenticated server-side), GET only.
type rootClient struct {
	base  string
	token string
	// login is the command a refused token names as the hint of its AUTH
	// error; the zero value names none.
	login clierr.Command
	hc    *http.Client
}

func (r *rootClient) GetJSON(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+path, nil)
	if err != nil {
		return nil, err
	}
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	req.Header.Set("Accept", "application/json")
	resp, body, err := httpx.Do(r.hc, req)
	if err != nil {
		if ce := tlstrust.TypedError(err); ce != nil {
			return nil, ce
		}
		return nil, clierr.New(clierr.CodeGeneric, fmt.Sprintf("GET %s on the Rancher server: %v", path, err))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return body, nil
	}
	return nil, clierr.FromResponse("GET "+path+" on the Rancher server", http.MethodGet, resp.StatusCode, body, &clierr.Request{Server: config.DisplayServerURL(r.base), Login: r.login})
}

// Action resolves the memoized engine.ActionClient for this invocation: the
// root client's server, credential and transport (its TLS trust included),
// with actionTimeout in place of the root client's timeout.
func (f *clientFactory) Action() (engine.ActionClient, error) {
	f.actionOnce.Do(func() {
		root, err := f.Root()
		if err != nil {
			f.actionErr = err
			return
		}
		rc, ok := root.(*rootClient)
		if !ok {
			f.actionErr = clierr.New(clierr.CodeGeneric, "internal error: the root client is not the one the action client is built from")
			return
		}
		hc := *rc.hc
		hc.Timeout = actionTimeout
		f.action = &actionClient{base: rc.base, token: rc.token, login: rc.login, hc: &hc}
	})
	return f.action, f.actionErr
}

// actionClient implements engine.ActionClient over httpx: one POST per call,
// no retry.
type actionClient struct {
	base  string
	token string
	// login is the command a refused token names as the hint of its AUTH
	// error; the zero value names none.
	login clierr.Command
	hc    *http.Client
}

func (a *actionClient) PostAction(ctx context.Context, path string, body []byte) ([]byte, error) {
	// written reports, from the call's error, whether the server may have the
	// whole request: an error after that may come after the server ran the action,
	// and its result is unknown.
	ctx, written := httpx.TraceWrite(ctx)
	req, err := kube.NewWriteRequest(ctx, http.MethodPost, a.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, respBody, err := doBounded(a.hc, req)
	if err != nil {
		if written(err) {
			return nil, &engine.ActionOutcomeUnknown{Err: err}
		}
		if ce := tlstrust.TypedError(err); ce != nil {
			return nil, ce
		}
		return nil, clierr.New(clierr.CodeGeneric, fmt.Sprintf("POST %s on the Rancher server: %v", path, err))
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return respBody, nil
	case resp.StatusCode == http.StatusInternalServerError || resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout:
		return nil, &engine.ActionOutcomeUnknown{Err: clierr.ResponseError(http.MethodPost, resp.StatusCode, respBody), Body: respBody}
	}
	request := &clierr.Request{Server: config.DisplayServerURL(a.base), Login: a.login}
	return nil, &engine.ActionRefused{
		Err:     clierr.FromResponse("POST "+path+" on the Rancher server", http.MethodPost, resp.StatusCode, respBody, request),
		Body:    respBody,
		Request: request,
	}
}

// maxActionAnswer bounds the answer body an action request reads: Rancher's
// answer is a short JSON object, and an error answer is shown cut to a few
// hundred bytes, except the admission refusal of the pod Rancher runs Helm in,
// which is shown up to clierr's maxAdmissionMessage bytes.
const maxActionAnswer = 1 << 20

// doBounded sends req once and reads at most maxActionAnswer bytes of the
// answer body, closing it before it returns.
func doBounded(client *http.Client, req *http.Request) (*http.Response, []byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return resp, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxActionAnswer))
	if err != nil {
		return resp, nil, err
	}
	return resp, body, nil
}

// ServerInfo resolves the memoized /rancherversion version+edition for this
// invocation, fetching at most once (mirroring Root's rootOnce): the
// unauthenticated config.Effective-built HTTP path RancherVersion uses
// today, never engine.RootClientFactory.
func (f *clientFactory) ServerInfo(ctx context.Context) (provider.ServerInfo, error) {
	f.serverInfoOnce.Do(func() {
		eff, err := f.resolve()
		if err != nil {
			f.serverInfoErr = err
			return
		}
		f.serverInfo, f.serverInfoErr = provider.GetServerInfo(ctx, eff)
	})
	return f.serverInfo, f.serverInfoErr
}

// ServerVersion implements engine.ServerVersionProvider on the memoized
// ServerInfo.
func (f *clientFactory) ServerVersion(ctx context.Context) (string, error) {
	info, err := f.ServerInfo(ctx)
	if err != nil {
		return "", err
	}
	return info.Version, nil
}

// ServerEdition implements engine.ServerEditionProvider on the memoized
// ServerInfo.
func (f *clientFactory) ServerEdition(ctx context.Context) (engine.Edition, error) {
	info, err := f.ServerInfo(ctx)
	if err != nil {
		return engine.EditionUnknown, err
	}
	return engineEdition(info.Edition), nil
}

// engineEdition maps the edition the version read decoded to the engine's.
func engineEdition(e provider.Edition) engine.Edition {
	switch e {
	case provider.EditionPrime:
		return engine.EditionPrime
	case provider.EditionCommunity:
		return engine.EditionCommunity
	}
	return engine.EditionUnknown
}

// StoredLoginName implements engine.StoredLoginNamer: the name of the
// profile the run uses when its stored token is the bearer, "" when
// RANCHER_CLI_TOKEN supplies the bearer or RANCHER_CLI_URL names another
// server (which clears the profile's name).
func (f *clientFactory) StoredLoginName() (string, error) {
	eff, err := f.resolve()
	if err != nil {
		return "", err
	}
	// RANCHER_CLI_TOKEN takes precedence over the stored token, as in
	// config.Effective.
	if os.Getenv(config.EnvToken) != "" {
		return "", nil
	}
	return eff.ServerName, nil
}

// ServerBaseURL implements engine.ServerBaseURLProvider: the same
// kube.BaseURL(eff.URL) value Root() bakes into rootClient.base - scheme
// preserved, no trailing slash, honoring a RANCHER_CLI_URL override or an
// http development server. Deliberately NOT eff.ServerName (a display-only
// value): that name is cleared under a URL override and carries no scheme.
func (f *clientFactory) ServerBaseURL() (string, error) {
	eff, err := f.resolve()
	if err != nil {
		return "", err
	}
	return kube.BaseURL(eff.URL), nil
}

// ActiveTokenID implements engine.SessionTokenNamer. It returns the name
// component of the current bearer token. For id:secret bearers it is the id
// half. For Rancher-issued JWTs (three dot-separated base64url segments, no
// colon) the payload's "token" claim is used when "token_kind" is "v3"; for
// ext-kind JWTs the backing token is an ext.cattle.io Token (a different
// resource), so "" is returned and the guard skips. Unparseable bearers also
// return "" - the guard is best-effort convenience, not an authorization
// decision; the server enforces authz on the delete itself.
// Returns "" when no credential is stored or resolved. The secret half is
// never exposed.
func (f *clientFactory) ActiveTokenID() (string, error) {
	eff, err := f.resolve()
	if err != nil {
		return "", err
	}
	return jwtTokenID(eff.Token), nil
}

// jwtTokenID extracts the backing token name from a bearer credential.
// For id:secret bearers it returns the id half. For Rancher-issued JWTs it
// decodes the payload (base64url, no padding) and reads the "token" claim
// when "token_kind" is "v3". Returns "" for ext-kind claims, malformed input,
// or empty input.
//
// NO signature verification is performed: this is a local footgun guard
// resolving the caller's own identity hint, not an authorization decision -
// the server enforces authz on the delete itself.
func jwtTokenID(bearer string) string {
	if id, _, ok := strings.Cut(bearer, ":"); ok {
		return id
	}
	parts := strings.Split(bearer, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Token string `json:"token"`
		Kind  string `json:"token_kind"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	if claims.Kind != "v3" {
		return ""
	}
	return claims.Token
}

// clusters returns the clusters the caller can read, read through steve at
// most once per invocation regardless of how many distinct names
// ResolveCluster is asked to resolve. Concurrent callers block on the same
// sync.Once rather than racing duplicate reads.
func (f *clientFactory) clusters(ctx context.Context) (steve.Getter, []steve.Cluster, error) {
	root, err := f.Root()
	if err != nil {
		return nil, nil, err
	}
	get := steve.RootGetter(root)
	f.clustersOnce.Do(func() {
		f.clusterList, f.clustersErr = steve.Clusters(ctx, get)
	})
	return get, f.clusterList, f.clustersErr
}

// ResolveCluster accepts a cluster id or display name among the clusters
// the caller can read (agents pass names; rancher-ai-mcp accepts both -
// keep the semantics aligned). "" and "local" are the local cluster and
// send no request. An id that is also another cluster's display name wins,
// with a warning the factory hands to the pipeline as a notice.
func (f *clientFactory) ResolveCluster(ctx context.Context, nameOrID string) (string, error) {
	return f.resolveCluster(ctx, nameOrID, "--cluster")
}

// ResolveClusterArgument implements engine.ClusterArgumentResolver: the
// warning of a positional value or a list entry names no flag.
func (f *clientFactory) ResolveClusterArgument(ctx context.Context, nameOrID string) (string, error) {
	return f.resolveCluster(ctx, nameOrID, "")
}

// resolveCluster is ResolveCluster with its warning naming flag, "" for a
// positional value or a list entry.
func (f *clientFactory) resolveCluster(ctx context.Context, nameOrID string, flag clierr.CommandWord) (string, error) {
	if nameOrID == "" || nameOrID == engine.LocalCluster {
		return engine.LocalCluster, nil
	}
	f.mu.Lock()
	if id, ok := f.resolved[nameOrID]; ok {
		f.mu.Unlock()
		return id, nil
	}
	f.mu.Unlock()
	get, list, err := f.clusters(ctx)
	if err != nil {
		return "", err
	}
	t := steve.ClusterText(nameOrID)
	t.Flag = flag
	id, warning, err := steve.ResolveCluster(ctx, get, list, nameOrID, t)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	if _, ok := f.resolved[nameOrID]; !ok {
		f.resolved[nameOrID] = id
		if warning != "" {
			f.notices = append(f.notices, warning)
		}
	}
	f.mu.Unlock()
	return id, nil
}

// ListProjects implements engine.ProjectNameLister: the projects the caller
// can read on clusterID, read through steve.
func (f *clientFactory) ListProjects(ctx context.Context, clusterID string) ([]engine.ProjectRef, error) {
	root, err := f.Root()
	if err != nil {
		return nil, err
	}
	projects, err := steve.Projects(ctx, steve.RootGetter(root), clusterID)
	if err != nil {
		return nil, err
	}
	refs := make([]engine.ProjectRef, 0, len(projects))
	for _, p := range projects {
		refs = append(refs, engine.ProjectRef{ID: p.ID, DisplayName: p.DisplayName})
	}
	return refs, nil
}

// DrainNotices implements runtime.NoticeSource: the warnings of the
// cluster lookups so far, each once.
func (f *clientFactory) DrainNotices() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.notices
	f.notices = nil
	return out
}

// noticeSources drains each source in order.
type noticeSources []runtime.NoticeSource

func (s noticeSources) DrainNotices() []string {
	var out []string
	for _, src := range s {
		out = append(out, src.DrainNotices()...)
	}
	return out
}

// runDeps bundles everything a command constructor might need for one run: the
// per-run cluster client factory, the file source for create's -f and patch's
// --patch-file input, and the resolved config dir/store. Each entry's
// constructor takes what it needs and ignores the rest, so a command is one
// entry row - no per-shape adapter or wiring switch.
type runDeps struct {
	clients     engine.ClusterClientFactory
	roots       engine.RootClientFactory
	actions     engine.ActionClientFactory
	nodeActions engine.NodeActionClientFactory
	cloudCreds  engine.CloudCredentialClientFactory
	// normanClusters hands out the client of the imported cluster updates
	// through Rancher's Norman API.
	normanClusters engine.NormanClusterClientFactory
	serverBase     engine.ServerBaseURLProvider
	src            engine.FileSource
	dir            string
	store          config.CredStore
	// anchor pairs the binding stamp read before this invocation's config
	// load with that load's Config, for the commands that read the
	// exec-credential cache.
	anchor       *config.CacheAnchor
	version      string
	sessionNamer engine.SessionTokenNamer
	// experiments is what the experiment variable turned on for this run, for
	// the one command that lists it.
	experiments telemetry.ExperimentView
	// upload runs the attempt of `telemetry upload`; nil for a bare command and
	// for the registry probe.
	upload telemetry.UploadFunc
	// selection is the profile the run named with --profile or
	// RANCHER_CLI_PROFILE; zero for a bare command and for the exec plugin.
	selection config.Selection
	// cfg is the config the run loaded, which every command that resolves a
	// connection resolves it from; nil for a bare command and for the
	// registry probe.
	cfg *config.Config
	// resolved is called with each connection a command resolves from cfg
	// itself, so the profile object follows the config the connection was
	// resolved from; nil when the run carries no profile object.
	resolved func(config.Effective)
}

// adaptEntry wires one declarative entry through the single run path: it
// resolves the config dir/store, builds the client factory and file source,
// stamps server identity, derives the resolver binding, and runs the command
// through the pipeline. The registry probe passes a zero runDeps - a
// constructor MUST NOT touch its deps in Describe() (Describe is
// dir/store/client-independent); one that does would panic here rather than in
// production.
//
// When bare is true the action skips resolveDeps, newClientFactory, and
// newFileSource entirely and constructs the command with only version set.
// Schema, completion, and wireEntry validation are unaffected.
func adaptEntry(reg *runtime.Registry, version string, bare bool, make func(runDeps) runtime.Command) *Command {
	// probe is the SAME zero-runDeps instance used for both Describe() and the
	// ShellCompleter type-assert below - its dir field is permanently "". A
	// completer wired here is later called with this exact probe at real
	// TAB time too, so CompleteArgs must use only its dir PARAMETER, never
	// receiver state (a completer reading its own dir field would pass a unit
	// test built with a real dir and return empty forever at real TAB time).
	probe := make(runDeps{})
	d := probe.Describe()
	b := reg.Binding(d.Name)
	cmd := leafCommand(d)
	cmd.Before = func(ctx context.Context, c *Command, in *Input) error {
		// Flags have already parsed successfully at this point, so the
		// invocation's own --output value is trusted directly.
		if ce := checkFlagValues(d.Flags, rawArgv, completionActive(), d.SecretInput); ce != nil {
			runtime.WriteError(c.Root().ErrWriter, in.String("output"), ce, errStyle(c, in.String("color")), "")
			noteExecExit("flag value", c, ce)
			return exit(ce)
		}
		if ce := profileUsageError(d, in); ce != nil {
			runtime.WriteError(c.Root().ErrWriter, in.String("output"), ce, errStyle(c, in.String("color")), "")
			noteExecExit("profile flag", c, ce)
			return exit(ce)
		}
		return nil
	}
	cmd.Action = func(ctx context.Context, c *Command, in *Input) error {
		io := buildIO(c, in)
		if ce := emptyConfigFlag(in); ce != nil {
			runtime.WriteError(c.Root().ErrWriter, io.Format, ce, errStyle(c, io.Color), "")
			noteExecExit("empty config flag", c, ce)
			return exit(ce)
		}
		var cmd runtime.Command
		if bare {
			// A bare command that sets RemedyConfigDir resolves the
			// directory only to name it; it opens nothing.
			if d.RemedyConfigDir {
				dir, err := config.ResolveDir(in.String("config"))
				if err != nil {
					return renderDepsError(c, io, err)
				}
				io.RemedyDir = remedyDirOf(d, in, dir)
			}
			cmd = make(runDeps{version: version})
		} else {
			// One resolution: the directory the command opens is the
			// one its remedies name, set before the config load, so a
			// load error that carries a remedy names it.
			dir, err := config.ResolveDir(in.String("config"))
			if err != nil {
				return renderDepsError(c, io, err)
			}
			io.RemedyDir = remedyDirOf(d, in, dir)
			if d.RequiresConfigDir {
				if err := requireConfigDir(dir); err != nil {
					return renderDepsError(c, io, err)
				}
			}
			store, anchor, err := openDirectory(dir, d.SecretInput, configReading(d))
			if err != nil {
				return renderDepsError(c, io, err)
			}
			// The exec plugin builds no profile run: the variable is never
			// read and no remedy it prints carries --profile.
			var cfg *config.Config
			if anchor != nil {
				cfg = anchor.Cfg
			}
			var run profileRun
			if profileClassOf(d) != profileRefused {
				run = buildProfileRun(d, in, cfg)
			}
			io.RemedyProfile = run.remedyProfile
			object := newProfileObject(d, in, cfg, run)
			io.Profile = object.forPipeline()
			if run.err != nil {
				return renderDepsError(c, io, run.err)
			}
			// The factory (a cluster lookup's warning) and the store (a
			// loose-permission finding, a keychain degrade) are the drain
			// handles for every notice recorded outside a Result, in that
			// order - wired here so renderErr/renderResult can drain them
			// ahead of rendering. The server's warnings (the Warning
			// headers of its responses, each text once) are drained after
			// the command's own warnings.
			f := newClientFactory(dir, store).withConfig(cfg, object.resolvedFunc()).withSelection(run.flagSel)
			serverWarnings := &kube.ServerWarnings{}
			ctx = kube.WithServerWarnings(ctx, serverWarnings)
			sources := noticeSources{f}
			if run.notices != nil {
				sources = append(sources, run.notices)
			}
			if ns, ok := store.(runtime.NoticeSource); ok {
				sources = append(sources, ns)
			}
			io.Notices = sources
			io.TrailingNotices = serverWarnings
			io.Capability = newCapabilityChecker(f)
			io.Projects = projectResolver{f}
			view := experimentView()
			cmd = make(runDeps{clients: f, roots: f, actions: f, nodeActions: f, cloudCreds: f, normanClusters: f, serverBase: f, src: newFileSource(io.In), dir: dir, store: store, anchor: anchor, version: version, sessionNamer: f, experiments: view, upload: commandUpload(c, dir, version, view), selection: run.sel, cfg: cfg, resolved: object.resolvedFunc()})
		}
		addExperimentNotices(&io, d.Name)
		status, ce := runtime.Run(ctx, cmd, in, io, b)
		if ce != nil {
			noteExecExit("run", c, ce)
			return exit(ce)
		}
		if status != 0 {
			return statusExit(status)
		}
		return nil
	}
	installShellComplete(probe, cmd)
	return cmd
}

// requireConfigDir returns the NOT_FOUND error when dir does not exist, for a
// command whose descriptor sets RequiresConfigDir. It makes one stat call and
// creates nothing. Any other stat error is left to the command, which reports
// it as it would without the check. A path below a plain file reads as
// not-exist on Windows, and the check refuses it; elsewhere it reads as "not
// a directory", and the check leaves it to the command.
func requireConfigDir(dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return clierr.ConfigDirMissing(dir)
	}
	return nil
}

// remedyDirOf is the directory the remedies of a run of d against dir name
// after --config, "" for none. A command that sets RemedyConfigDir names it
// always, unless its RemedyConfigDirUnless says the environment of the call
// already carries it. Every other command names it unless a command pasted
// without --config in this environment would open the same directory: dir
// is the platform default and config.ResolveDir("") is dir too. So a run
// against another directory is named, and so is a run against the default
// when RANCHER_CLI_CONFIG_DIR or XDG_CONFIG_HOME points elsewhere. A
// directory that cannot be compared is named, since naming one is never
// wrong and leaving it out can be; the ResolveDir error check is kept for
// that reason although IsDefaultDir fails first today.
func remedyDirOf(d runtime.Descriptor, in runtime.Input, dir string) string {
	if d.RemedyConfigDir {
		if d.RemedyConfigDirUnless != nil && d.RemedyConfigDirUnless(in) {
			return ""
		}
		return remedyDirFor(dir)
	}
	if isDefault, err := config.IsDefaultDir(dir); err != nil || !isDefault {
		return remedyDirFor(dir)
	}
	pasted, err := config.ResolveDir("")
	if err != nil || !sameDirectory(dir, pasted) {
		return remedyDirFor(dir)
	}
	return ""
}

// sameDirectory reports whether a and b name one directory: equal absolute
// forms, or, when both exist, the same file, so a symlink or a differently
// cased spelling of one directory is the same as it.
func sameDirectory(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	if absA == absB {
		return true
	}
	infoA, errA := os.Stat(absA)
	infoB, errB := os.Stat(absB)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// blankGlobalFlagRefused reports whether the command line holds a blank value
// that the run refuses before it reads anything: a blank --config or a blank
// --profile. Completion reads it to offer nothing on such a line. A command
// that is not known yet, as at the root or a group, is described by an empty
// descriptor: every command refuses a blank --profile.
func blankGlobalFlagRefused(in *Input) bool {
	return emptyConfigFlag(in) != nil || profileUsageError(runtime.Descriptor{}, in) != nil
}

// emptyConfigFlag refuses a blank --config. The flag also reads
// RANCHER_CLI_CONFIG_DIR: a variable set to "" is the shell's way to unset
// it, so a blank value with the variable set to "" is not refused (a typed
// empty --config then cannot be told apart and runs as the default
// directory); a value equal to a blank variable is refused naming the
// variable.
func emptyConfigFlag(in *Input) *clierr.Error {
	v := in.String("config")
	if !in.IsSet("config") && !in.fromEnv("config") || strings.TrimSpace(v) != "" {
		return nil
	}
	env, set := os.LookupEnv(config.EnvConfigDir)
	switch {
	case set && env == "":
		return nil
	case set && env == v:
		return clierr.New(clierr.CodeValidation,
			config.EnvConfigDir+" is empty; set it to a directory or unset it")
	default:
		return runtime.EmptyValueError("config")
	}
}
