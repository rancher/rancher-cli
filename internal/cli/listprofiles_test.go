package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// keyringTripwire records every keychain call and serves it from the
// go-keyring mock.
type keyringTripwire struct {
	mu    sync.Mutex
	calls []string
}

func (k *keyringTripwire) note(op, user string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls = append(k.calls, op+" "+user)
}

func (k *keyringTripwire) Set(service, user, secret string) error {
	k.note("set", user)
	return keyring.Set(service, user, secret)
}

func (k *keyringTripwire) Get(service, user string) (string, error) {
	k.note("get", user)
	return keyring.Get(service, user)
}

func (k *keyringTripwire) Delete(service, user string) error {
	k.note("delete", user)
	return keyring.Delete(service, user)
}

// forget drops the calls recorded so far.
func (k *keyringTripwire) forget() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls = nil
}

// listFixture is a config directory written from a config.yaml body, with
// a server at {URL} that records every request, a keychain that records
// every call and the record of every identity and credential operation.
type listFixture struct {
	dir     string
	url     string
	keyring *keyringTripwire
	mu      sync.Mutex
	ops     []string
	hits    []string
}

func newListFixture(t *testing.T, body string) *listFixture {
	t.Helper()
	keyring.MockInit()
	f := &listFixture{keyring: &keyringTripwire{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits = append(f.hits, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	home := t.TempDir()
	for _, v := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "APPDATA", "LOCALAPPDATA"} {
		t.Setenv(v, home)
	}
	f.dir = t.TempDir()
	t.Setenv(config.EnvConfigDir, f.dir)
	for _, name := range []string{config.EnvURL, config.EnvToken, config.EnvProfile, config.EnvCredentialStore} {
		t.Setenv(name, "")
	}
	t.Chdir(t.TempDir())
	if body != "" {
		require.NoError(t, os.WriteFile(config.FilePath(f.dir), []byte(strings.ReplaceAll(body, "{URL}", f.url)), 0o600))
	}
	t.Cleanup(config.SetKeyringBackendForTest(f.keyring))
	t.Cleanup(config.SetIdentityObserverForTest(func(op string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ops = append(f.ops, op)
	}))
	return f
}

// take is the set of identity and credential operations and the requests
// since the last call.
func (f *listFixture) take() (ops, hits []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ops = slices.Compact(slices.Sorted(slices.Values(f.ops)))
	hits = f.hits
	f.ops, f.hits = nil, nil
	return ops, hits
}

// profileListJSON is the decoded JSON of auth list-profiles.
type profileListJSON struct {
	Kind     string   `json:"kind"`
	Warnings []string `json:"warnings"`
	Data     struct {
		DefaultProfile string           `json:"defaultProfile"`
		Profiles       []map[string]any `json:"profiles"`
		PluginLogins   []map[string]any `json:"pluginLogins"`
	} `json:"data"`
}

// list runs auth list-profiles with extra in format, first config path on
// the same directory, and asserts the list makes no identity or credential
// operation config path does not make and none beyond the reads of
// config.yaml every command makes, sends no request and touches no keychain.
func (f *listFixture) list(t *testing.T, format string, extra ...string) (stdout string, env profileListJSON) {
	t.Helper()
	_, _, code := runCaptured(t, mustBuildRoot(t), []string{"config", "path"})
	require.Zero(t, code)
	baseline, _ := f.take()
	argv := append([]string{"auth", "list-profiles"}, extra...)
	if format != "" {
		argv = append([]string{"-o", format}, argv...)
	}
	stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
	require.Zero(t, code, stderr)
	ops, hits := f.take()
	assert.Subset(t, baseline, ops, "the list makes no operation config path does not make")
	assert.Subset(t, []string{"configload", "stampread", "versionread"}, ops, "the list reads config.yaml and nothing of the identity records or the credentials")
	assert.NotContains(t, ops, "credentialsread")
	assert.Empty(t, hits, "no request")
	assert.Empty(t, f.keyring.calls, "no keychain call")
	if format == "json" {
		require.NoError(t, json.Unmarshal([]byte(stdout), &env), stdout)
		assert.Equal(t, "ProfileList", env.Kind)
	}
	return stdout, env
}

func entryNamed(t *testing.T, list []map[string]any, name string) map[string]any {
	t.Helper()
	for _, e := range list {
		if e["name"] == name {
			return e
		}
	}
	require.Failf(t, "no entry", "%s is not in the list", name)
	return nil
}

func listedCredential(e map[string]any) map[string]any { return e["credential"].(map[string]any) }

// hostileText is a value written by hand with a newline, a direction
// override and a line separator, over 256 bytes.
var hostileText = "evil\nline\u202eright\u2028sep-" + strings.Repeat("x", 260)

const listBody = `version: 2
credentialStore: keychain
defaultProfile: p-keychain
profiles:
  p-keychain:
    url: {URL}
    provenance: derived
    tokenRef: {kind: ext, name: t1}
    credentialExpiresAt: "2999-01-01T00:00:00Z"
    authConfig: local
    user: {kind: user, id: u-1, name: alice}
  p-noexpiry:
    url: {URL}
    provenance: derived
    tokenRef: {kind: ext, name: t2}
    user: {kind: user, id: u-2, name: bob}
  p-expired:
    url: {URL}
    provenance: derived
    tokenRef: {kind: ext, name: t3}
    credentialExpiresAt: "2020-01-01T00:00:00Z"
    user: {kind: user, id: u-3}
  p-file:
    url: {URL}
    provenance: derived
    user: {kind: user, id: u-4}
  p-loggedout:
    url: {URL}
    provenance: derived
    loggedOutAt: "2026-01-01T00:00:00Z"
    user: {kind: user, id: u-5}
  p-pasted:
    url: {URL}
    provenance: userSupplied
    user: {kind: user, id: u-6}
  p-nouser:
    url: {URL}
    provenance: derived
  p-noid:
    url: {URL}
    provenance: derived
    user: {kind: user, name: carol}
  p-group:
    url: {URL}
    provenance: derived
    user: {kind: group, id: g-1}
  p-paused:
    url: {URL}
    provenance: derived
    tokenRef: {kind: ext, name: t1}
    credentialExpiresAt: "2999-01-01T00:00:00Z"
    authConfig: local
    user: {kind: user, id: u-1, name: alice}
    cacheWritesPaused: "2026-01-01T00:00:00Z"
  p-badca:
    url: https://badca.example
    ca: /no/such/ca.pem
    provenance: derived
  p-nourl:
    provenance: derived
  p-oldrecord:
    url: {URL}
    provenance: derived
pluginLogins:
  exec-login-a:
    url: {URL}
    provenance: execLogin
    tokenRef: {kind: ext, name: t9}
    user: {kind: user, id: u-1}
    signedInWithSkipVerify: true
`

// TestTheProfileListReadsNoCredentialAndSendsNoRequest asserts auth
// list-profiles, through the full command path, makes no identity or
// credential operation beyond the reads of config.yaml, sends no request
// to the server every profile names and makes no keychain call, for every
// state of a record, and reports each from config.yaml: the user, null
// when none is recorded and with a null name when the login name is not
// known; the credential with its source and every key present.
func TestTheProfileListReadsNoCredentialAndSendsNoRequest(t *testing.T) {
	restoreRawArgv(t)
	f := newListFixture(t, listBody)
	path := config.IdentityRecordPath(f.dir, "p-oldrecord")
	_, err := config.WriteIdentityRecordFileForTest(f.dir, filepath.Base(path), []byte("version: 99\nentry: p-oldrecord\n"))
	require.NoError(t, err)
	cfg, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	store, err := config.OpenStoreFor(cfg, f.dir)
	require.NoError(t, err)
	for _, name := range []string{"p-keychain", "p-noexpiry", "p-paused"} {
		require.NoError(t, store.SetToken(config.ServerRef{Name: name, URL: f.url}, "ext/"+name+":secret"))
	}
	require.NoError(t, config.NewFileStore(f.dir).SetToken(config.ServerRef{Name: "p-file", URL: f.url}, "file-id:secret"))
	f.take()
	f.keyring.forget()
	_, env := f.list(t, "json")
	assert.Equal(t, "p-keychain", env.Data.DefaultProfile)
	var names []string
	for _, e := range env.Data.Profiles {
		names = append(names, e["name"].(string))
	}
	assert.True(t, slices.IsSorted(names), "the profiles are in name order")
	assert.Len(t, names, 13)

	keychain := entryNamed(t, env.Data.Profiles, "p-keychain")
	assert.Equal(t, map[string]any{"kind": "user", "id": "u-1", "name": "alice"}, keychain["user"])
	assert.Equal(t, map[string]any{"source": "stored", "helper": nil, "provenance": "derived", "authConfig": "local",
		"tokenRef": map[string]any{"kind": "ext", "name": "t1"}, "expiresAt": "2999-01-01T00:00:00Z"}, listedCredential(keychain))
	assert.Nil(t, listedCredential(entryNamed(t, env.Data.Profiles, "p-noexpiry"))["expiresAt"])
	assert.Equal(t, map[string]any{"kind": "user", "id": "u-3", "name": nil}, entryNamed(t, env.Data.Profiles, "p-expired")["user"])
	assert.Equal(t, "stored", listedCredential(entryNamed(t, env.Data.Profiles, "p-file"))["source"])
	assert.Equal(t, "none", listedCredential(entryNamed(t, env.Data.Profiles, "p-loggedout"))["source"])
	pasted := listedCredential(entryNamed(t, env.Data.Profiles, "p-pasted"))
	assert.Equal(t, "stored", pasted["source"])
	assert.Nil(t, pasted["tokenRef"])
	assert.Nil(t, entryNamed(t, env.Data.Profiles, "p-nouser")["user"])
	assert.Equal(t, map[string]any{"kind": "user", "id": "", "name": "carol"}, entryNamed(t, env.Data.Profiles, "p-noid")["user"])
	assert.Equal(t, "group", entryNamed(t, env.Data.Profiles, "p-group")["user"].(map[string]any)["kind"])
	paused := entryNamed(t, env.Data.Profiles, "p-paused")
	assert.Equal(t, keychain["user"], paused["user"], "a paused record reads as one that is not")
	assert.Equal(t, listedCredential(keychain), listedCredential(paused))
	assert.Equal(t, "", entryNamed(t, env.Data.Profiles, "p-nourl")["url"])
	assert.NotNil(t, entryNamed(t, env.Data.Profiles, "p-badca"))
	assert.NotNil(t, entryNamed(t, env.Data.Profiles, "p-oldrecord"), "a profile whose identity record is of another version is listed")

	require.Len(t, env.Data.PluginLogins, 1)
	plugin := env.Data.PluginLogins[0]
	assert.Equal(t, "exec-login-a", plugin["name"])
	assert.Equal(t, map[string]any{"kind": "user", "id": "u-1", "name": nil}, plugin["user"], "a kubectl login records no login name")

	text, _ := f.list(t, "")
	assert.Contains(t, text, "KUBECTL LOGINS")
	assert.True(t, strings.HasPrefix(text, "DEFAULT  NAME"), "the first column is DEFAULT: %q", text)
	_, kubectlLogins, found := strings.Cut(text, "KUBECTL LOGINS\n")
	require.True(t, found, text)
	assert.True(t, strings.HasPrefix(kubectlLogins, "NAME  "), "a kubectl login cannot be the default, so its table has no DEFAULT column: %q", kubectlLogins)
	assert.NotContains(t, kubectlLogins, "DEFAULT")
	for line := range strings.SplitSeq(text, "\n") {
		switch {
		case strings.Contains(line, "p-keychain"):
			assert.True(t, strings.HasPrefix(line, "*"), "the default is marked: %q", line)
			assert.Contains(t, line, "alice (u-1)")
			assert.Contains(t, line, "expires 2999-01-01T00:00:00Z")
			assert.NotContains(t, line, "expired")
		case strings.Contains(line, "p-expired"):
			assert.Contains(t, line, "expired 2020-01-01T00:00:00Z")
			assert.Contains(t, line, "u-3 (no login name recorded)")
		case strings.Contains(line, "p-loggedout"):
			assert.True(t, strings.HasSuffix(line, "none"), line)
		case strings.Contains(line, "p-nouser"):
			assert.Contains(t, line, "none recorded")
		}
	}
}

// TestTheProfileListShowsHandWrittenServerTextThroughTheFilter asserts a
// user id, auth config, login name, token reference and expiry written by
// hand with a newline, a direction override, a line separator and over 256
// bytes decode to the exact value in the JSON, and the text shows them as
// the output filter does: no forged line, no hidden rune, and an expiry that
// is not a time after "expires", never "expired".
func TestTheProfileListShowsHandWrittenServerTextThroughTheFilter(t *testing.T) {
	restoreRawArgv(t)
	q, err := json.Marshal(hostileText)
	require.NoError(t, err)
	v := string(q)
	f := newListFixture(t, "version: 2\nprofiles:\n  p-hostile:\n    url: {URL}\n    provenance: derived\n    tokenRef: {kind: ext, name: "+v+"}\n"+
		"    credentialExpiresAt: "+v+"\n    authConfig: "+v+"\n    user: {kind: user, id: "+v+", name: "+v+"}\n")
	_, env := f.list(t, "json")
	e := entryNamed(t, env.Data.Profiles, "p-hostile")
	assert.Equal(t, map[string]any{"kind": "user", "id": hostileText, "name": hostileText}, e["user"])
	c := listedCredential(e)
	assert.Equal(t, hostileText, c["authConfig"])
	assert.Equal(t, hostileText, c["expiresAt"])
	assert.Equal(t, hostileText, c["tokenRef"].(map[string]any)["name"])
	text, _ := f.list(t, "")
	assert.NotContains(t, text, "\u202e")
	assert.NotContains(t, text, "\u2028")
	assert.Contains(t, text, "expires ")
	assert.NotContains(t, text, "expired")
	for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
		assert.False(t, strings.HasPrefix(line, "line"), "no value starts a line: %q", line)
	}
}

// TestTheProfileListOfEachDirectoryState asserts the list of a directory
// with no config.yaml, a null document, only plugin logins, no default, a
// default that names no profile (a warning), a declared credential helper
// the variable contradicts (the declared helper, with a warning), a helper
// chosen by the variable alone, and a profile logged out under a helper
// (none); an unknown --profile or RANCHER_CLI_PROFILE warns and lists, and
// RANCHER_CLI_TOKEN or RANCHER_CLI_URL changes nothing.
func TestTheProfileListOfEachDirectoryState(t *testing.T) {
	restoreRawArgv(t)
	t.Run("no config.yaml", func(t *testing.T) {
		f := newListFixture(t, "")
		_, env := f.list(t, "json")
		assert.Empty(t, env.Data.Profiles)
		assert.NotNil(t, env.Data.Profiles)
		assert.Empty(t, env.Data.PluginLogins)
		assert.Equal(t, "", env.Data.DefaultProfile)
		text, _ := f.list(t, "")
		assert.Contains(t, text, "no profiles; <new-name> stands for a name of your choice and <url> for the address of your Rancher server; log in with: rancher ")
		assert.Contains(t, text, " auth login <new-name> --url <url>\n")
	})
	t.Run("a null document", func(t *testing.T) {
		f := newListFixture(t, "null\n")
		_, env := f.list(t, "json")
		assert.Empty(t, env.Data.Profiles)
	})
	t.Run("only kubectl logins", func(t *testing.T) {
		f := newListFixture(t, "version: 2\npluginLogins:\n  exec-login-a:\n    url: {URL}\n    provenance: execLogin\n")
		_, env := f.list(t, "json")
		assert.Empty(t, env.Data.Profiles)
		assert.Len(t, env.Data.PluginLogins, 1)
		text, _ := f.list(t, "")
		assert.Contains(t, text, "no profiles")
		assert.Contains(t, text, "KUBECTL LOGINS")
	})
	t.Run("no default", func(t *testing.T) {
		f := newListFixture(t, "version: 2\nprofiles:\n  p:\n    url: {URL}\n")
		text, _ := f.list(t, "")
		assert.NotContains(t, text, "*")
	})
	t.Run("a default that names no profile", func(t *testing.T) {
		f := newListFixture(t, "version: 2\ndefaultProfile: gone\nprofiles:\n  p:\n    url: {URL}\n")
		stdout, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"-o", "json", "auth", "list-profiles"})
		require.Zero(t, code, stderr)
		var env profileListJSON
		require.NoError(t, json.Unmarshal([]byte(stdout), &env))
		assert.Equal(t, "gone", env.Data.DefaultProfile)
		require.Len(t, env.Warnings, 1)
		assert.Contains(t, env.Warnings[0], "config.yaml sets the default profile to 'gone', and no profile has that name; <name> stands for a profile in the list; set the default profile with: ")
		assert.True(t, strings.HasSuffix(env.Warnings[0], " auth set-default-profile <name>"), env.Warnings[0])
		_ = f
	})
	t.Run("a default that names no profile, with no profile", func(t *testing.T) {
		newListFixture(t, "version: 2\ndefaultProfile: gone\npluginLogins:\n  exec-login-a:\n    url: {URL}\n    provenance: execLogin\n")
		stdout, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"-o", "json", "auth", "list-profiles"})
		require.Zero(t, code, stderr)
		var env profileListJSON
		require.NoError(t, json.Unmarshal([]byte(stdout), &env))
		require.Len(t, env.Warnings, 1)
		assert.Contains(t, env.Warnings[0], "config.yaml sets the default profile to 'gone', and no profile has that name; clear it with: ")
		assert.True(t, strings.HasSuffix(env.Warnings[0], " auth set-default-profile --clear"), env.Warnings[0])
		assert.NotContains(t, env.Warnings[0], "<name>", "no profile exists for a name to stand for")
	})
	t.Run("a declared helper the variable contradicts", func(t *testing.T) {
		state := cmdtest.HelperHolding(t, "https://unused.example", "p", "id:x")
		f := newListFixture(t, "version: 2\ncredentialStore: exec:fake\nprofiles:\n  p:\n    url: {URL}\n    provenance: userSupplied\n  q:\n    url: {URL}\n    loggedOutAt: \"2026-01-01T00:00:00Z\"\n")
		t.Setenv(config.EnvCredentialStore, "file")
		stdout, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"-o", "json", "auth", "list-profiles"})
		require.Zero(t, code, stderr)
		var env profileListJSON
		require.NoError(t, json.Unmarshal([]byte(stdout), &env))
		c := listedCredential(entryNamed(t, env.Data.Profiles, "p"))
		assert.Equal(t, "helper", c["source"])
		assert.NotNil(t, c["helper"])
		assert.Equal(t, "none", listedCredential(entryNamed(t, env.Data.Profiles, "q"))["source"], "logged out under a helper")
		require.NotEmpty(t, env.Warnings)
		assert.Empty(t, cmdtest.HelperLog(t, state), "the helper is never called")
		_, hits := f.take()
		assert.Empty(t, hits)
	})
	t.Run("a helper chosen by the variable alone", func(t *testing.T) {
		state := cmdtest.HelperHolding(t, "https://unused.example", "p", "id:x")
		f := newListFixture(t, "version: 2\nprofiles:\n  p:\n    url: {URL}\n    provenance: userSupplied\n")
		t.Setenv(config.EnvCredentialStore, "exec:fake")
		_, env := f.list(t, "json")
		assert.Equal(t, "helper", listedCredential(entryNamed(t, env.Data.Profiles, "p"))["source"])
		assert.Empty(t, cmdtest.HelperLog(t, state), "the helper is never called")
	})
	for _, tc := range []struct {
		name  string
		env   string
		value string
		argv  []string
	}{
		{name: "an unknown --profile", argv: []string{"--profile", "gone"}},
		{name: "an unknown variable", env: config.EnvProfile, value: "gone"},
		{name: "RANCHER_CLI_TOKEN", env: config.EnvToken, value: "x-id:secret"},
		{name: "RANCHER_CLI_URL", env: config.EnvURL, value: "https://elsewhere.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newListFixture(t, "version: 2\nprofiles:\n  p:\n    url: {URL}\n    provenance: derived\n")
			if tc.env != "" {
				t.Setenv(tc.env, tc.value)
			}
			_, env := f.list(t, "json", tc.argv...)
			require.Len(t, env.Data.Profiles, 1)
			assert.Equal(t, "stored", listedCredential(env.Data.Profiles[0])["source"])
			if tc.value == "gone" || len(tc.argv) > 0 {
				assert.Contains(t, env.Warnings, "no profile named 'gone' (given with "+map[bool]string{true: "--profile", false: config.EnvProfile}[len(tc.argv) > 0]+"); this command does not use a profile and ran anyway")
			}
		})
	}
}
