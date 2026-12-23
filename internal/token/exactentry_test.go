package token

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

const otherServerURL = "https://other.example"

// rowEntry is one server entry a row seeds. url is the fixture server when
// empty. user names the account whose login credential the entry stores;
// empty stores none.
type rowEntry struct {
	name    string
	url     string
	user    string
	plugin  bool
	current bool
	// unreadable makes the store fail every read of the entry's credential,
	// though it holds one.
	unreadable bool
	// ca is the CA the entry records: "server" is the fixture's own
	// certificate, "wrong" a certificate that signed nothing.
	ca string
	// recorded names the account the entry records as its owner, whether or
	// not it stores a credential.
	recorded string
}

// entryRow is one state of the table: the directory, the setting, the
// call and what the call must do.
type entryRow struct {
	name     string
	entries  []rowEntry
	reuse    bool
	flagName string
	cluster  string
	shim     bool
	terminal bool
	// noServer leaves --server off; envURL then sets RANCHER_CLI_URL to the
	// fixture, which is then the call's server, and without it the call has
	// no server.
	noServer bool
	envURL   bool
	// tls serves the fixture over TLS, so the CA an entry records decides
	// whether the call can connect.
	tls bool

	// wantUser is the account the served credential belongs to.
	wantUser string
	// wantCode and wantMsg describe the typed error instead; wantMsg
	// entries all appear in the message.
	wantCode string
	wantMsg  []string
	// wantNotMsg entries appear in no part of the message.
	wantNotMsg []string
	// noNetwork asserts no login was started and no token was created.
	noNetwork bool
	// wantPluginEntry asserts the call left the plugin's login entry.
	wantPluginEntry bool
	// samePlugins asserts the call added no plugin login entry.
	samePlugins bool
	// thenNoTerminal repeats the call after the cache is cleared, with no
	// terminal, and expects the same account.
	thenNoTerminal bool
	// mutation names the change to the production code that makes this
	// row fail.
	mutation string
}

func entryTableUsers() []testrancher.User {
	var users []testrancher.User
	for _, u := range []string{"alice", "bob", "svc", "carol"} {
		users = append(users, testrancher.User{Name: u, Password: "pw-" + u, UserID: "user-" + u})
	}
	return users
}

func acquireFor(t *testing.T, srv *httptest.Server, user string) string {
	t.Helper()
	cred, err := AcquireLoginCredential(t.Context(), srv.Client(),
		LoginRequest{CAFlag: "--cacert", Server: srv.URL, AuthProvider: "localProvider", ResponseType: "json"}, 0,
		ui.New(&bytes.Buffer{}, newLineReader(user, "pw-"+user), false, true))
	require.NoError(t, err)
	return cred.Token
}

func (r entryRow) run(t *testing.T) {
	keyring.MockInit()
	t.Setenv(execInfoEnv, "")
	t.Setenv(config.EnvCredentialStore, "")
	var (
		f   *testrancher.Facade
		srv *httptest.Server
	)
	if r.tls {
		opts := testrancher.Options{Users: entryTableUsers()}
		f = newFacadeWithClusters(&opts)
		srv = httptest.NewTLSServer(f)
		t.Cleanup(srv.Close)
	} else {
		f, srv = newTokenFacade(t, testrancher.Options{Users: entryTableUsers()})
	}
	wrongCA := selfSignedCAPEM(t)

	dir := t.TempDir()
	store := config.NewFileStore(dir)
	cfg := &config.Config{Profiles: map[string]config.Server{}, TokenReuse: r.reuse, CredentialStore: "file"}
	cfg.SetPath(config.FilePath(dir))
	for _, e := range r.entries {
		url := e.url
		if url == "" {
			url = srv.URL
		}
		s := config.Server{URL: url}
		if e.recorded != "" {
			s.User = config.UserByID("user-" + e.recorded)
		}
		switch e.ca {
		case "server":
			s.CA = serverCAPEM(srv)
		case "wrong":
			s.CA = wrongCA
		}
		if e.plugin {
			s.Provenance = clierr.ProvenanceExecLogin
		}
		setEntry(cfg, e.name, s)
		if e.current {
			cfg.DefaultProfile = e.name
		}
		if e.user != "" {
			require.NoError(t, store.SetToken(config.ServerRef{Name: e.name, URL: url}, acquireFor(t, srv, e.user)))
		}
	}
	require.NoError(t, cfg.Write())

	cluster := r.cluster
	if cluster == "" {
		cluster = "c-test"
	}
	if r.envURL {
		t.Setenv(config.EnvURL, srv.URL)
	} else {
		t.Setenv(config.EnvURL, "")
	}
	pluginEntries := func() []string {
		loaded, lerr := config.Load(config.FilePath(dir))
		require.NoError(t, lerr)
		return loaded.PluginLoginEntries(srv.URL)
	}
	pluginsBefore := pluginEntries()
	cmdStore := config.CredStore(store)
	for _, e := range r.entries {
		if e.unreadable {
			cmdStore = entryErrStore{CredStore: store, entry: e.name, err: clierr.New(clierr.CodeGeneric, "credential store unreachable: no session bus")}
		}
	}
	prompter := func(terminal bool) runtime.Prompter {
		if terminal {
			return ui.New(&bytes.Buffer{}, newLineReader("carol", "pw-carol"), false, true)
		}
		return ui.New(io.Discard, strings.NewReader(""), false, false)
	}
	call := func(terminal bool) (runtime.Result, error) {
		if r.shim {
			cmd := NewLegacyTokenCommand(dir, cmdStore, anchorFor(dir)).(runtime.ReadCommand)
			return cmd.Execute(t.Context(), tin{s: map[string]string{
				"server": srv.URL, "user": r.flagName, "cluster": cluster, "auth-provider": "localProvider",
			}}, prompter(terminal))
		}
		cmd := NewTokenCommand(dir, cmdStore, anchorFor(dir)).(runtime.ReadCommand)
		flags := map[string]string{"server": srv.URL, "cluster": cluster, "name": r.flagName, "auth-provider": "localProvider"}
		if r.noServer {
			delete(flags, "server")
		}
		return cmd.Execute(t.Context(), tin{s: flags}, prompter(terminal))
	}
	served := func(res runtime.Result) string {
		cred, ok := res.Data.(*execCredential)
		require.True(t, ok)
		owner, found := f.BearerOwner(cred.Status.Token)
		require.True(t, found, "the served token is one the server issued")
		return strings.TrimPrefix(owner, "user-")
	}

	logins, creates := f.LoginCount(), f.DerivedCreateRequests()
	res, err := call(r.terminal)
	if r.wantCode != "" {
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "want a typed error, got %v", err)
		assert.Equal(t, r.wantCode, ce.Code)
		for _, m := range r.wantMsg {
			assert.Contains(t, ce.Message, strings.ReplaceAll(m, "%URL%", srv.URL))
		}
		for _, m := range r.wantNotMsg {
			assert.NotContains(t, ce.Message, m)
		}
	} else {
		require.NoError(t, err)
		assert.Equal(t, r.wantUser, served(res))
	}
	if r.noNetwork {
		assert.Equal(t, logins, f.LoginCount(), "no login was started")
		assert.Equal(t, creates, f.DerivedCreateRequests(), "no token was created")
	}
	if r.wantPluginEntry {
		reloaded, lerr := config.Load(config.FilePath(dir))
		require.NoError(t, lerr)
		s, ok := reloaded.LookupEntry(config.ExecLoginEntryName(srv.URL))
		require.True(t, ok, "the plugin's login entry was written")
		assert.Equal(t, clierr.ProvenanceExecLogin, s.Provenance)
	}
	if r.samePlugins {
		assert.Equal(t, pluginsBefore, pluginEntries(), "no plugin login entry was added")
	}
	if r.thenNoTerminal {
		require.NoError(t, store.DeleteAllCachedCreds())
		res, err = call(false)
		require.NoError(t, err)
		assert.Equal(t, r.wantUser, served(res), "the next run finds the login the first run left")
	}
}

// TestExecPluginEntryStateTable asserts, for every state of the directory,
// the setting and the exec entry's name, which entry's credential the exec
// plugin authenticates with, or the typed error it stops with. Each row
// names the change to the production code that makes it fail.
func TestExecPluginEntryStateTable(t *testing.T) {
	prod := rowEntry{name: "prod", user: "alice"}
	prodEU := rowEntry{name: "prod-eu", user: "bob"}
	prodEUNoCred := rowEntry{name: "prod-eu"}
	prodEURecordsSvc := rowEntry{name: "prod-eu", recorded: "svc"}
	prodEURecordsCarol := rowEntry{name: "prod-eu", recorded: "carol"}
	prodEURecordsBob := rowEntry{name: "prod-eu", recorded: "bob"}
	seed := rowEntry{name: "exec-login-seed", user: "svc", plugin: true, recorded: "svc"}
	seedTwo := rowEntry{name: "exec-login-seed-2", user: "svc", plugin: true, recorded: "svc"}

	rows := []entryRow{
		{
			name:     "entry prod-eu named by entry-cluster uses its own credential, not prod's",
			entries:  []rowEntry{prod, prodEU},
			flagName: "prod-eu-c-test",
			wantUser: "bob",
			mutation: "identify by prefix again: a candidate whose name is a prefix of --name ranks ahead of the rest",
		},
		{
			name:     "entry prod named by entry-cluster uses prod",
			entries:  []rowEntry{prod, prodEU},
			flagName: "prod-c-test",
			wantUser: "alice",
			mutation: "drop the entry-cluster step",
		},
		{
			name:     "an exact entry name uses its own credential",
			entries:  []rowEntry{prod, prodEU},
			flagName: "prod-eu",
			wantUser: "bob",
			mutation: "drop the exact-name step",
		},
		{
			name:     "an exact entry name wins over the entry-cluster form",
			entries:  []rowEntry{prod, prodEU, {name: "prod-eu-c-test"}},
			flagName: "prod-eu-c-test", terminal: true,
			wantUser: "carol",
			mutation: "try the entry-cluster form before the exact name",
		},
		{
			name:     "an identified entry without a credential never falls back to another entry: sign-in with a terminal",
			entries:  []rowEntry{prod, prodEUNoCred},
			flagName: "prod-eu-c-test", terminal: true,
			wantUser: "carol",
			mutation: "read every entry on the URL when the identified entry has no credential",
		},
		{
			name:     "an identified entry without a credential never falls back to another entry: no terminal",
			entries:  []rowEntry{prod, prodEUNoCred},
			flagName: "prod-eu-c-test",
			wantCode: clierr.CodeAuth,
			wantMsg:  []string{"interactive login required", clierr.RancherOwnProfile + " auth login 'prod-eu' --url", "--token-stdin"},
			// prod is not the current server, and its login is not the one
			// the exec entry names, so create kubeconfig is not offered.
			wantNotMsg: []string{"create kubeconfig"},
			noNetwork:  true,
			mutation:   "read every entry on the URL when the identified entry has no credential; suggest the --name as the entry to sign in to",
		},
		{
			name:     "the plugin's login entry of the user an identified entry records answers for it while token reuse is on",
			entries:  []rowEntry{prod, prodEURecordsSvc, seed},
			reuse:    true,
			flagName: "prod-eu-c-test",
			wantUser: "svc",
			mutation: "drop the plugin login entry fallback",
		},
		{
			name:     "an identified entry that records no user falls back to no plugin login: it signs in and keeps no plugin login",
			entries:  []rowEntry{prod, prodEUNoCred, seed},
			reuse:    true,
			flagName: "prod-eu-c-test", terminal: true,
			wantUser: "carol", samePlugins: true,
			mutation: "fall back to any plugin login when the call has no --user-id; send the call to the plugin-created login",
		},
		{
			name:     "an identified entry that records a user falls back to no plugin login of another user",
			entries:  []rowEntry{prod, prodEURecordsBob, seed},
			reuse:    true,
			flagName: "prod-eu-c-test", terminal: true,
			wantCode: clierr.CodeAuth,
			wantMsg:  []string{"profile 'prod-eu'", "user-bob"},
			mutation: "filter the plugin login fallback by --user-id alone",
		},
		{
			name:     "the plugin's login entry is not read with token reuse off",
			entries:  []rowEntry{prod, prodEUNoCred, seed},
			flagName: "prod-eu-c-test", terminal: true,
			wantUser: "carol",
			mutation: "allow the plugin login entry fallback with token reuse off",
		},
		{
			name:     "an identified entry's own credential is preferred to the plugin's login entry",
			entries:  []rowEntry{prod, prodEU, seed},
			reuse:    true,
			flagName: "prod-eu-c-test",
			wantUser: "bob",
			mutation: "read the plugin login entry before the identified entry",
		},
		{
			name:     "a sign-in after a miss leaves the plugin's login entry of the user the entry records, which the next run finds",
			entries:  []rowEntry{prod, prodEURecordsCarol},
			reuse:    true,
			flagName: "prod-eu-c-test", terminal: true,
			wantUser: "carol", wantPluginEntry: true, thenNoTerminal: true,
			mutation: "drop the plugin login entry fallback",
		},
		{
			name:     "a bare install signs in and leaves the plugin's login entry, which the next run finds",
			reuse:    true,
			flagName: "prod-eu-c-test", terminal: true,
			wantUser: "carol", wantPluginEntry: true, thenNoTerminal: true,
			mutation: "drop the plugin login entry fallback",
		},
		{
			name:     "a bare install with no terminal names the remedies",
			flagName: "prod-eu-c-test",
			wantCode: clierr.CodeAuth,
			wantMsg:  []string{"interactive login required", clierr.RancherOwnProfile + " auth login", "--token-stdin"},
			// No login anywhere, so create kubeconfig could not run.
			wantNotMsg: []string{"create kubeconfig"},
			noNetwork:  true,
			mutation:   "none: the bare install is unchanged and the row asserts it stays so",
		},
		{
			name:     "an identified plugin login entry is not read with token reuse off",
			entries:  []rowEntry{prod, seed},
			flagName: "exec-login-seed", terminal: true,
			wantUser: "carol",
			mutation: "read an identified plugin login entry whatever the setting",
		},
		{
			name:      "more than one plugin login entry of the user is an error, not a choice",
			entries:   []rowEntry{prod, prodEURecordsSvc, seed, seedTwo},
			reuse:     true,
			flagName:  "prod-eu-c-test",
			wantCode:  clierr.CodeAmbiguousSelection,
			wantMsg:   []string{"'exec-login-seed'", "'exec-login-seed-2'", clierr.RancherOwnProfile + " auth delete-profile"},
			noNetwork: true,
			mutation:  "use the first plugin login entry",
		},
		{
			name:      "an exact name registered at another URL is an error, not a use of this URL's entries",
			entries:   []rowEntry{prod, {name: "prod-eu", url: otherServerURL, user: "bob"}},
			flagName:  "prod-eu",
			wantCode:  clierr.CodeConflict,
			wantMsg:   []string{"'prod-eu'", otherServerURL, "runs for %URL%", " kubeconfig --cluster 'c-test'"},
			noNetwork: true,
			mutation:  "treat an identified entry on another URL as identifying nothing",
		},
		{
			name:      "an entry-cluster name registered at another URL is an error, not a use of this URL's entries",
			entries:   []rowEntry{prod, {name: "prod-eu", url: otherServerURL, user: "bob"}},
			flagName:  "prod-eu-c-test",
			wantCode:  clierr.CodeConflict,
			wantMsg:   []string{"'prod-eu'", otherServerURL, "%URL%"},
			noNetwork: true,
			mutation:  "treat an identified entry on another URL as identifying nothing",
		},
		{
			name:     "a call naming no entry never uses the default profile's login",
			entries:  []rowEntry{prod, {name: "prod-eu", user: "bob", current: true}},
			terminal: true,
			wantUser: "carol",
			mutation: "restore the current-server rank, or the read of a user entry",
		},
		{
			name:     "a call naming no entry never uses the one user entry that has a login",
			entries:  []rowEntry{prod, prodEUNoCred},
			terminal: true,
			wantUser: "carol",
			mutation: "restore the one-user-entry branch",
		},
		{
			name:      "a call naming no entry and no terminal fails without reading a stored login",
			entries:   []rowEntry{prod, prodEUNoCred},
			wantCode:  clierr.CodeAuth,
			wantMsg:   []string{"interactive login required"},
			noNetwork: true,
			mutation:  "restore the one-user-entry branch",
		},
		{
			name:     "a call naming no entry uses the plugin's login entry, never a user entry's login",
			entries:  []rowEntry{prod, seed},
			reuse:    true,
			wantUser: "svc",
			mutation: "drop the provenance tier; read a user entry",
		},
		{
			name:     "a name that identifies no entry never uses the one user entry that has a login",
			entries:  []rowEntry{prod},
			flagName: "kube-c-test", terminal: true,
			wantUser: "carol",
			mutation: "restore the one-user-entry branch for a --name that identifies nothing",
		},
		{
			name:     "a name that identifies no entry, with several user entries that have a login, signs in",
			entries:  []rowEntry{prod, prodEU},
			flagName: "kube-c-test", terminal: true,
			wantUser: "carol",
			mutation: "pick a user entry at the winning rank",
		},
		{
			name:     "no name, with several user entries that have a login, signs in",
			entries:  []rowEntry{prod, prodEU},
			terminal: true,
			wantUser: "carol",
			mutation: "pick a user entry at the winning rank",
		},
		{
			name:     "an entry-cluster name for another cluster identifies nothing and signs in",
			entries:  []rowEntry{prod, prodEU},
			flagName: "prod-eu-c-other", terminal: true,
			wantUser: "carol",
			mutation: "match the entry-cluster form by prefix instead of by the call's own cluster",
		},
		{
			name:    "several plugin login entries and a call that names no user: it signs in, keeping only the cluster token",
			entries: []rowEntry{seed, seedTwo},
			reuse:   true, terminal: true,
			wantUser: "carol", samePlugins: true,
			mutation: "let the call reach the plugin-created login",
		},
		{
			name:    "the shim with several user entries that have a login signs in",
			entries: []rowEntry{prod, prodEU},
			shim:    true, flagName: "alice", terminal: true,
			wantUser: "carol",
			mutation: "pick a user entry at the winning rank",
		},
		{
			name:    "the shim with a user called like an entry still signs in",
			entries: []rowEntry{prod, prodEU},
			shim:    true, flagName: "prod-eu", terminal: true,
			wantUser: "carol",
			mutation: "pick a user entry at the winning rank",
		},
		{
			name:    "the shim never identifies an entry: one named like its cache slot does not win",
			entries: []rowEntry{{name: "legacy:alice", user: "bob"}, prod},
			shim:    true, flagName: "alice", terminal: true,
			wantUser: "carol",
			mutation: "let the shim identify an entry by its cache-slot name",
		},
		{
			name:    "the shim never uses the one user entry that has a login",
			entries: []rowEntry{prod, prodEUNoCred},
			shim:    true, flagName: "alice", terminal: true,
			wantUser: "carol",
			mutation: "restore the one-user-entry branch for the shim",
		},
		{
			name:    "the shim uses the plugin's login entry, never a user entry's login",
			entries: []rowEntry{prod, seed},
			reuse:   true,
			shim:    true, flagName: "alice",
			wantUser: "svc",
			mutation: "drop the provenance tier; read a user entry",
		},
		{
			name:     "an identified entry's server CA is used, not the current server's",
			entries:  []rowEntry{{name: "prod", user: "alice", current: true, ca: "server"}, {name: "prod-eu", user: "bob", ca: "server"}},
			tls:      true,
			flagName: "prod-eu-c-test",
			wantUser: "bob",
			mutation: "choose the CA of the current server or the first entry by name, whatever the call names",
		},
		{
			name:      "an identified entry at a server whose profiles hold two CAs is refused before any request",
			entries:   []rowEntry{{name: "prod", user: "alice", current: true, ca: "wrong"}, {name: "prod-eu", user: "bob", ca: "server"}},
			tls:       true,
			flagName:  "prod-eu-c-test",
			wantCode:  clierr.CodeValidation,
			wantMsg:   []string{"have different CAs", "auth set-server-ca"},
			noNetwork: true,
			mutation:  "connect with the identified entry's CA when the profiles at its server hold two",
		},
		{
			name:     "a call naming no entry at a server whose profiles hold two CAs is refused before any request",
			entries:  []rowEntry{{name: "prod", user: "alice", ca: "server"}, {name: "prod-eu", user: "bob", current: true, ca: "wrong"}},
			tls:      true,
			flagName: "kube-c-test", terminal: true,
			wantCode:  clierr.CodeValidation,
			wantMsg:   []string{"have different CAs"},
			noNetwork: true,
			mutation:  "connect with the first entry's CA by name when the profiles at the server hold two",
		},
		{
			name:      "with RANCHER_CLI_URL and no --server, an identified entry at a server whose profiles hold two CAs is refused",
			entries:   []rowEntry{{name: "prod", user: "alice", current: true, ca: "server"}, {name: "prod-eu", user: "bob", ca: "wrong"}},
			tls:       true,
			noServer:  true,
			envURL:    true,
			flagName:  "prod-eu-c-test",
			wantCode:  clierr.CodeValidation,
			wantMsg:   []string{"have different CAs"},
			noNetwork: true,
			mutation:  "take the identified entry's CA when --server is absent and the profiles at the server hold two",
		},
		{
			name:     "with RANCHER_CLI_URL and no --server, an identified entry's server CA is used",
			entries:  []rowEntry{{name: "prod", user: "alice", current: true, ca: "server"}, {name: "prod-eu", user: "bob", ca: "server"}},
			tls:      true,
			noServer: true,
			envURL:   true,
			flagName: "prod-eu-c-test",
			wantUser: "bob",
			mutation: "take the default entry's CA when --server is absent, whatever the call names",
		},
		{
			name:      "with no --server and no RANCHER_CLI_URL, the default profile is no server",
			entries:   []rowEntry{{name: "prod", user: "alice", current: true}},
			noServer:  true,
			flagName:  "prod-c-test",
			wantCode:  clierr.CodeValidation,
			wantMsg:   []string{"--server is required: add --server <url> to the exec block's args in the kubeconfig, or set RANCHER_CLI_URL"},
			noNetwork: true,
			mutation:  "fill the server from the default entry",
		},
		{
			name:      "with RANCHER_CLI_URL and no --server, an entry registered at another URL is an error",
			entries:   []rowEntry{{name: "prod", user: "alice", current: true}, {name: "prod-eu", url: otherServerURL, user: "bob"}},
			noServer:  true,
			envURL:    true,
			flagName:  "prod-eu-c-test",
			wantCode:  clierr.CodeConflict,
			wantMsg:   []string{"'prod-eu'", otherServerURL, "runs for %URL%"},
			noNetwork: true,
			mutation:  "identify only when --server is given",
		},
		{
			name:     "with RANCHER_CLI_URL and no --server and no entry identified, the CA of the profiles at the server is used",
			entries:  []rowEntry{{name: "prod", user: "alice", ca: "server"}, {name: "prod-eu", current: true, ca: "server"}},
			tls:      true,
			noServer: true,
			envURL:   true,
			flagName: "kube-c-test", terminal: true,
			wantUser: "carol",
			mutation: "restore the current-server preference in the CA choice",
		},
		{
			name:     "an unreadable user entry is never read by a call that names no entry",
			entries:  []rowEntry{{name: "prod", user: "alice", unreadable: true}, prodEU},
			flagName: "kube-c-test", terminal: true,
			wantUser: "carol",
			mutation: "read the user entries",
		},
		{
			name:      "an unreadable plugin login entry that answers a call is an error, not a sign-in",
			entries:   []rowEntry{{name: "exec-login-seed", user: "svc", plugin: true, unreadable: true}},
			reuse:     true,
			flagName:  "kube-c-test",
			wantCode:  clierr.CodeGeneric,
			wantMsg:   []string{"credential store unreachable"},
			noNetwork: true,
			mutation:  "skip an entry whose credential cannot be read and sign in",
		},
		{
			name:     "the shim ignores the default: two user entries that have a login, one the default, still sign in",
			entries:  []rowEntry{{name: "prod", user: "alice", current: true}, prodEU},
			shim:     true,
			flagName: "alice", terminal: true,
			wantUser: "carol",
			mutation: "let the shim read the default's login",
		},
		{
			name:       "an entry moved to another URL, now the current server, with no entry left at the call's URL: no switch, a login, then the kubeconfig",
			entries:    []rowEntry{{name: "prod-eu", url: otherServerURL, user: "bob", current: true}},
			flagName:   "prod-eu-c-test",
			wantCode:   clierr.CodeConflict,
			wantMsg:    []string{"no profile or kubectl login is at that server", "regenerate the kubeconfig from 'prod-eu': if it has no login, run: " + clierr.RancherOwnProfile + " auth login 'prod-eu'; then " + clierr.RancherOwnProfile + " --profile 'prod-eu' kubeconfig --cluster 'c-test'"},
			wantNotMsg: []string{"use-server", "switch back"},
			noNetwork:  true,
			mutation:   "offer the switch to the entry that is already the current server; leave out the login step",
		},
		{
			name:      "an entry moved to another URL, not the current server: login, then the kubeconfig",
			entries:   []rowEntry{{name: "prod-eu", url: otherServerURL, user: "bob"}, {name: "staging", url: "https://third.example", current: true}},
			flagName:  "prod-eu-c-test",
			wantCode:  clierr.CodeConflict,
			wantMsg:   []string{"no profile or kubectl login is at that server", "if it has no login, run: " + clierr.RancherOwnProfile + " auth login 'prod-eu'; then " + clierr.RancherOwnProfile + " --profile 'prod-eu' kubeconfig --cluster 'c-test'"},
			noNetwork: true,
			mutation:  "leave out the switch for an entry that is not the current server",
		},
		{
			name:      "an entry at another URL with an entry at the call's URL: both routes are offered",
			entries:   []rowEntry{prod, {name: "prod-eu", url: otherServerURL, user: "bob"}},
			flagName:  "prod-eu-c-test",
			wantCode:  clierr.CodeConflict,
			wantMsg:   []string{"to use 'prod-eu', regenerate the kubeconfig from it: if it has no login, run: " + clierr.RancherOwnProfile + " auth login 'prod-eu'", "regenerate it from a profile or kubectl login at that server with: " + clierr.RancherOwnProfile + " --profile <name> kubeconfig --cluster 'c-test'"},
			noNetwork: true,
			mutation:  "offer only the route through an entry at the call's URL",
		},
		{
			name:     "with RANCHER_CLI_URL and no --server, an unreadable default entry does not stop a call that names another entry",
			entries:  []rowEntry{{name: "prod", user: "alice", current: true, unreadable: true, ca: "server"}, {name: "prod-eu", user: "bob", ca: "server"}},
			tls:      true,
			noServer: true,
			envURL:   true,
			flagName: "prod-eu-c-test",
			wantUser: "bob",
			mutation: "read the default entry's credential to find where to connect",
		},
	}
	for _, r := range rows {
		t.Run(r.name, r.run)
	}
}

// lookupStored is the credential lookup as storedCredToken runs it: the
// name is identified once, then the credential is read for that answer.
func lookupStored(cfg *config.Config, store config.CredStore, server, wantName, clusterID string, shim bool) (storedCredential, bool, error) {
	l := lookupStoredLogin(cfg, store, server, wantName, clusterID, shim, entryChoice{}, userCheck{})
	return l.cred, l.Outcome == LookupAnswered, l.Err
}

// TestIdentifyEntry asserts what the lookup makes of config.IdentifyEntry's
// answer (its rules are asserted in internal/config): an identified entry
// is passed through, none is none, and an entry registered at another URL
// is the typed refusal naming the entry, never a reason to use the URL's
// other entries.
func TestIdentifyEntry(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Profiles: map[string]config.Server{
		"prod":       {URL: "https://r.ex"},
		"prod-elsew": {URL: "https://elsewhere.ex"},
	}}
	got, err := identifyEntry(cfg, "https://r.ex", "prod-c-1", "c-1", false)
	require.NoError(t, err)
	assert.Equal(t, "prod", got)

	got, err = identifyEntry(cfg, "https://r.ex", "kube-c-1", "c-1", false)
	require.NoError(t, err)
	assert.Empty(t, got)

	for _, name := range []string{"prod-elsew", "prod-elsew-c-1"} {
		got, err = identifyEntry(cfg, "https://r.ex", name, "c-1", false)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%s: %v", name, err)
		assert.Equal(t, clierr.CodeConflict, ce.Code, name)
		assert.Contains(t, ce.Message, "prod-elsew", name)
		assert.Empty(t, got, name)
	}
}

// TestStoredTokenForServerIdentifiedEntryFailuresAreNotMasked asserts that
// any failure reading the identified entry's own credential is returned,
// while another entry on the URL that would answer is never asked: a store
// error, an identity error, and a failure on the plugin's login entry that
// records the identified entry's user.
func TestStoredTokenForServerIdentifiedEntryFailuresAreNotMasked(t *testing.T) {
	unreachable := errors.New(`keyring get "prod-eu": dbus: no session bus`)
	identity := clierr.New(clierr.CodeCredentialReplaced, "the stored credential for 'prod-eu' was replaced").WithCause(config.ErrCredentialIdentity)
	newCfg := func() *config.Config {
		return &config.Config{TokenReuse: true, Profiles: map[string]config.Server{
			"prod":    {URL: "https://r.ex"},
			"prod-eu": {URL: "https://r.ex", User: config.UserByID("u-1")},
		},
			PluginLogins: map[string]config.Server{
				"exec-login-seed": {URL: "https://r.ex", Provenance: clierr.ProvenanceExecLogin, User: config.UserByID("u-1")},
			}}
	}
	cases := []struct {
		name  string
		entry string
		err   error
	}{
		{"a store error on the identified entry", "prod-eu", unreachable},
		{"an identity error on the identified entry", "prod-eu", identity},
		{"a store error on the plugin's login entry, after a miss on the identified entry", "exec-login-seed", unreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := config.NewFileStore(t.TempDir())
			require.NoError(t, base.SetToken(config.ServerRef{Name: "prod"}, "tok-alice"))
			if tc.entry != "prod-eu" {
				require.NoError(t, base.SetToken(config.ServerRef{Name: "exec-login-seed"}, "tok-seed"))
			}
			store := entryErrStore{CredStore: base, entry: tc.entry, err: tc.err}
			got, ok, err := lookupStored(newCfg(), store, "https://r.ex", "prod-eu", "", false)
			require.ErrorIs(t, err, tc.err)
			assert.False(t, ok)
			assert.Empty(t, got.token, "no other entry's credential comes back")
		})
	}
}

// TestCacheRecordIsAnchoredToTheIdentifiedEntry asserts that the record a
// sign-in leaves is bound to the entry the exec entry names, not to another
// entry on the URL: a change to the named entry's login makes the record a
// miss, and a change to the other entry's leaves it served.
func TestCacheRecordIsAnchoredToTheIdentifiedEntry(t *testing.T) {
	keyring.MockInit()
	t.Setenv(execInfoEnv, "")
	t.Setenv(config.EnvCredentialStore, "")
	_, srv := newTokenFacade(t, testrancher.Options{Users: entryTableUsers()})

	dir := t.TempDir()
	store := config.NewFileStore(dir)
	cfg := &config.Config{CredentialStore: "file", DefaultProfile: "prod", Profiles: map[string]config.Server{
		"prod":    {URL: srv.URL, CacheBindingID: "b-prod"},
		"prod-eu": {URL: srv.URL, CacheBindingID: "b-eu"},
	}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	require.NoError(t, store.SetToken(config.ServerRef{Name: "prod", URL: srv.URL}, acquireFor(t, srv, "alice")))

	cmd := NewTokenCommand(dir, store, anchorFor(dir)).(runtime.ReadCommand)
	_, err := cmd.Execute(t.Context(), tin{s: map[string]string{
		"server": srv.URL, "cluster": "c-test", "name": "prod-eu-c-test", "auth-provider": "localProvider",
	}}, ui.New(&bytes.Buffer{}, newLineReader("carol", "pw-carol"), false, true))
	require.NoError(t, err)

	probe := func() bool {
		c := tokenCmd{dir: dir, store: store, anchor: anchorFor(dir)}
		_, _, _, hit, _, _ := c.probeFlagCache("prod-eu-c-test", srv.URL, "c-test", "", "", ui.Discard())
		return hit
	}
	require.True(t, probe(), "the sign-in's record is served")

	loaded, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	other := loaded.Entry("prod")
	other.CacheBindingID = "b-prod-2"
	setEntry(loaded, "prod", other)
	require.NoError(t, loaded.Write())
	assert.True(t, probe(), "another entry's login changing leaves the record served")

	named := loaded.Entry("prod-eu")
	named.CacheBindingID = "b-eu-2"
	setEntry(loaded, "prod-eu", named)
	require.NoError(t, loaded.Write())
	assert.False(t, probe(), "the named entry's login changing makes it a miss")
}

// TestResolveConnCAFollowsTheIdentifiedEntry asserts which CA a call
// connects with when RANCHER_CLI_CACERT is unset: an explicit --cacert
// first, then the CA of the profiles at the server, which every profile there
// holds, whichever profile is the default. With no --server the server is
// RANCHER_CLI_URL, and with no variable either the call is refused.
// An identified entry at another URL stops the call.
func TestResolveConnCAFollowsTheIdentifiedEntry(t *testing.T) {
	caProd := selfSignedCAPEM(t)
	caElsewhere := selfSignedCAPEM(t)
	caFlag := selfSignedCAPEM(t)
	cfg := &config.Config{DefaultProfile: "prod-elsew", Profiles: map[string]config.Server{
		"prod":       {URL: "https://r.ex", CA: caProd},
		"prod-eu":    {URL: "https://r.ex", CA: caProd},
		"prod-elsew": {URL: "https://elsewhere.ex", CA: caElsewhere},
	}}
	dir := t.TempDir()
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())

	cases := []struct {
		name, wantName, cacert string
		shim, noServer         bool
		noVariable             bool
		want                   string
		wantCode               string
	}{
		{name: "the CA of the identified entry's server, not the default profile's", wantName: "prod-eu-c-1", want: caProd},
		{name: "an exact entry name", wantName: "prod-eu", want: caProd},
		{name: "an explicit --cacert wins", wantName: "prod-eu-c-1", cacert: caFlag, want: caFlag},
		{name: "no name: the CA of the server", want: caProd},
		{name: "a name that identifies nothing: the CA of the server", wantName: "kube-c-1", want: caProd},
		{name: "the shim: the CA of the server, whatever its user is called", wantName: "prod-eu", shim: true, want: caProd},
		{name: "an identified entry at another URL", wantName: "prod-elsew-c-1", wantCode: clierr.CodeConflict},
		{name: "RANCHER_CLI_URL: the CA of the identified entry's server", wantName: "prod-eu-c-1", noServer: true, want: caProd},
		{name: "RANCHER_CLI_URL: an explicit --cacert wins", wantName: "prod-eu-c-1", cacert: caFlag, noServer: true, want: caFlag},
		{name: "RANCHER_CLI_URL, nothing identified: the CA of the server", wantName: "kube-c-1", noServer: true, want: caProd},
		{name: "RANCHER_CLI_URL: an identified entry at another URL", wantName: "prod-elsew-c-1", noServer: true, wantCode: clierr.CodeConflict},
		{name: "no --server and no RANCHER_CLI_URL: the server is required, whatever the default profile is", wantName: "prod-eu-c-1", noServer: true, noVariable: true, wantCode: clierr.CodeValidation},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := tokenCmd{dir: dir, store: config.NewFileStore(dir)}
			flagServer := "https://r.ex"
			if tc.noServer {
				flagServer = ""
				t.Setenv(config.EnvURL, "https://r.ex")
				if tc.noVariable {
					t.Setenv(config.EnvURL, "")
				}
			}
			_, _, _, source, _, _, err := cmd.resolveConnWithCA(flagServer, "c-1", tc.cacert, tc.wantName, "", tc.shim)
			if tc.wantCode != "" {
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, tc.wantCode, ce.Code)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, source)
		})
	}
}

// TestThePluginRefusesAServerWhoseProfilesHoldTwoCAs asserts that a plugin
// call whose CA would come from the profiles at a server that hold two CAs
// (a hand edit) is refused with VALIDATION, names auth set-server-ca and is
// marked as no change inside the kubeconfig, whichever profile the call
// identifies; a CA from --cacert or RANCHER_CLI_CACERT is not refused, and a
// server whose profiles hold one CA works. Mutation: drop the refusal from
// connectionTarget (the refused rows connect with one of the two CAs).
func TestThePluginRefusesAServerWhoseProfilesHoldTwoCAs(t *testing.T) {
	caA, caB, caFlag := selfSignedCAPEM(t), selfSignedCAPEM(t), selfSignedCAPEM(t)
	cfg := &config.Config{Profiles: map[string]config.Server{
		"prod":    {URL: "https://r.ex", CA: caA},
		"prod-eu": {URL: "https://r.ex", CA: caB},
		"other":   {URL: "https://other.ex", CA: caA},
	}}
	dir := t.TempDir()
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())

	for _, tc := range []struct {
		name, server, wantName, cacert, variable string
		want                                     string
		refused                                  bool
	}{
		{name: "an identified profile", server: "https://r.ex", wantName: "prod-eu-c-1", refused: true},
		{name: "nothing identified", server: "https://r.ex", refused: true},
		{name: "--cacert", server: "https://r.ex", wantName: "prod-eu-c-1", cacert: caFlag, want: caFlag},
		{name: "RANCHER_CLI_CACERT", server: "https://r.ex", wantName: "prod-eu-c-1", variable: caFlag, want: caFlag},
		{name: "a server whose profiles hold one CA", server: "https://other.ex", want: caA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(config.EnvCACert, tc.variable)
			cmd := tokenCmd{dir: dir, store: config.NewFileStore(dir)}
			_, _, _, source, _, _, err := cmd.resolveConnWithCA(tc.server, "c-1", tc.cacert, tc.wantName, "", false)
			if !tc.refused {
				require.NoError(t, err)
				assert.Equal(t, tc.want, source)
				return
			}
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			require.ErrorContains(t, ce, "have different CAs")
			require.ErrorContains(t, ce, "auth set-server-ca")
			assert.ErrorIs(t, err, errNoFixInKubeconfig)
		})
	}
}

// TestStoredCredTokenStopsWhenConfigChangedUnderTheCall asserts the two reads
// of config.yaml in one call agree on the entry: the connection was set up
// (its CA chosen) for one identification, and if the credential lookup
// identifies another, the file changed between the reads and the call stops
// with a retryable error rather than pair one entry's trust with another's
// login.
func TestStoredCredTokenStopsWhenConfigChangedUnderTheCall(t *testing.T) {
	dir := t.TempDir()
	store := config.NewFileStore(dir)
	cfg := &config.Config{Profiles: map[string]config.Server{
		"prod":    {URL: "https://r.ex"},
		"prod-eu": {URL: "https://r.ex"},
	}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())

	run := func(resolved entryChoice) error {
		cmd := tokenCmd{dir: dir, store: store, resolved: resolved}
		_, _, _, err := cmd.storedCredToken(t.Context(), clientsOver(failingTransportClient(t)), "https://r.ex", "c-1", "prod-eu-c-1", false, ui.Discard())
		return err
	}

	err := run(entryChoice{known: true, name: "prod"})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.True(t, ce.Retryable)
	assert.Contains(t, ce.Message, "'prod'")
	assert.Contains(t, ce.Message, "'prod-eu'")

	err = run(entryChoice{known: true, name: "prod-eu"})
	require.ErrorIs(t, err, errNoStoredCredential, "the same identification goes on to the lookup")
	err = run(entryChoice{})
	require.ErrorIs(t, err, errNoStoredCredential, "no earlier identification, nothing to compare")
}

// TestCandidateRankerPutsUserEntriesBeforePluginLogins asserts the ranker
// orders by provenance alone: every user entry ahead of every plugin login,
// whichever entry is the default.
func TestCandidateRankerPutsUserEntriesBeforePluginLogins(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Profiles: map[string]config.Server{
		"user-a": {URL: "https://r.ex"},
		"user-b": {URL: "https://r.ex"},
	},
		PluginLogins: map[string]config.Server{
			"exec-login-plugin-a": {URL: "https://r.ex", Provenance: clierr.ProvenanceExecLogin},
		}}
	for _, current := range []string{"user-a", "user-b", "exec-login-plugin-a"} {
		cfg.DefaultProfile = current
		rankOf := candidateRanker(cfg)
		assert.Equal(t, rankOf("user-a"), rankOf("user-b"), "the default is no rank: %s", current)
		assert.Less(t, rankOf("user-a"), rankOf("exec-login-plugin-a"), "the default is no rank: %s", current)
	}
}

// failingTransport fails the test if anything is sent through it.
type failingTransport struct{ t *testing.T }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	f.t.Error("a request was sent")
	return nil, errors.New("no request expected")
}

// TestCallStopsWhenConfigChangesBetweenItsTwoReads asserts, end to end, that
// the call sets its connection up under one identification (the CA is chosen
// from prod-eu), config.yaml gains an entry named exactly like the exec entry's
// --name before the credential lookup reads it again, and the call stops with
// the retryable CONFLICT before any login or request, instead of pairing
// prod-eu's trust with the new entry's login.
func TestCallStopsWhenConfigChangesBetweenItsTwoReads(t *testing.T) {
	t.Setenv(execInfoEnv, "")
	dir := t.TempDir()
	store := config.NewFileStore(dir)
	cfg := &config.Config{Profiles: map[string]config.Server{
		"prod":    {URL: "https://r.ex"},
		"prod-eu": {URL: "https://r.ex"},
	}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	require.NoError(t, store.SetToken(config.ServerRef{Name: "prod-eu", URL: "https://r.ex"}, "tok-eu"))

	cmd := tokenCmd{dir: dir, store: store, anchor: anchorFor(dir)}
	cmd.newClient = recordedClients(newClientRecorder(t, dir, store), func(httpx.Options) (*http.Client, error) {
		// The client is built between the two reads of config.yaml.
		changed, err := config.Load(config.FilePath(dir))
		require.NoError(t, err)
		setEntry(changed, "prod-eu-c-test", config.Server{URL: "https://r.ex"})
		require.NoError(t, changed.Write())
		return &http.Client{Transport: failingTransport{t}}, nil
	})

	_, err := cmd.Execute(t.Context(), tin{s: map[string]string{
		"server": "https://r.ex", "cluster": "c-test", "name": "prod-eu-c-test", "auth-provider": "localProvider",
	}}, ui.New(io.Discard, strings.NewReader(""), false, false))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.True(t, ce.Retryable)
	assert.Contains(t, ce.Message, "config.yaml changed while this call was running")
	assert.Contains(t, ce.Message, "'prod-eu'")
	assert.Contains(t, ce.Message, "'prod-eu-c-test'")
}

// TestCallStopsWhenConfigCannotBeReadAtTheSecondRead asserts that a call that
// names an entry with --name stops with the retryable GENERIC refusal before
// any login or request when config.yaml cannot be read where the stored login
// is looked up, instead of signing in with nothing to check the user against.
// A call with --cacert reads config.yaml nowhere before that, so it is
// refused too, and its refusal names the --name value the exec block passes,
// not an entry: no read matched it to one, and the value of a generated block
// is the entry's name and the cluster id joined.
func TestCallStopsWhenConfigCannotBeReadAtTheSecondRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cacert bool
		text   string
		absent string
	}{
		{"the entry is identified when the connection is set up", false, "the exec block's --name names profile 'prod-eu'", "passes --name"},
		{"a --cacert and nothing read config.yaml before", true, "the exec block passes --name 'prod-eu-c-test'", "names server entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(execInfoEnv, "")
			dir := t.TempDir()
			store := config.NewFileStore(dir)
			cfg := &config.Config{Profiles: map[string]config.Server{
				"prod-eu": {URL: "https://r.ex", User: config.UserByID("u-alice")},
			}}
			cfg.SetPath(config.FilePath(dir))
			require.NoError(t, cfg.Write())

			cmd := tokenCmd{dir: dir, store: store, anchor: anchorFor(dir)}
			cmd.newClient = recordedClients(newClientRecorder(t, dir, store), func(httpx.Options) (*http.Client, error) {
				// The client is built between the two reads of config.yaml.
				require.NoError(t, os.WriteFile(config.FilePath(dir), []byte("servers: [unclosed"), 0o600))
				return &http.Client{Transport: failingTransport{t}}, nil
			})

			args := map[string]string{
				"server": "https://r.ex", "cluster": "c-test", "name": "prod-eu-c-test", "auth-provider": "localProvider",
			}
			if tc.cacert {
				path := filepath.Join(t.TempDir(), "ca.pem")
				require.NoError(t, os.WriteFile(path, []byte(selfSignedCAPEM(t)), 0o600))
				args["cacert"] = path
			}
			_, err := cmd.Execute(t.Context(), tin{s: args}, ui.New(io.Discard, strings.NewReader(""), false, false))
			require.ErrorContains(t, err, "config.yaml could not be read while this call was running")
			require.ErrorContains(t, err, tc.text)
			assert.NotContains(t, err.Error(), tc.absent)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.True(t, ce.Retryable)
			// The recorder reads config.yaml when the test ends.
			require.NoError(t, cfg.Write())
		})
	}
}

// TestTheLegacyShimNoticesAnUnreadableConfigAtTheSecondRead asserts the legacy
// token command, whose --user is only a cache label, is never refused for an
// unreadable config.yaml where the stored login is looked up: the call
// notices it and goes on without a stored login, as a call that names no
// entry does. It has no entry to check a sign-in against, and its own read
// of the file succeeded before.
func TestTheLegacyShimNoticesAnUnreadableConfigAtTheSecondRead(t *testing.T) {
	t.Setenv(execInfoEnv, "")
	dir := t.TempDir()
	store := config.NewFileStore(dir)
	require.NoError(t, os.WriteFile(config.FilePath(dir), []byte("servers: [unclosed"), 0o600))
	path := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(path, []byte(selfSignedCAPEM(t)), 0o600))

	var notices bytes.Buffer
	cmd := NewLegacyTokenCommand(dir, store, anchorFor(dir)).(runtime.ReadCommand)
	_, err := cmd.Execute(t.Context(), tin{s: map[string]string{
		"server": "https://r.ex", "user": "alice", "cluster": "c-test", "cacerts": path,
	}}, ui.New(&notices, strings.NewReader(""), true, false))
	require.Error(t, err, "no stored login and no reachable server: some error is expected")
	assert.NotContains(t, err.Error(), "config.yaml could not be read while this call was running")
	assert.Contains(t, notices.String(), "config unreadable")
}
