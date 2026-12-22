package token

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// The config.yaml of another version each case starts from: an earlier
// version's file, with token reuse on and a server entry, and a newer
// version's file whose body this build cannot decode.
var otherVersionFiles = map[string]string{
	"an earlier version's file": "currentServer: prod\ntokenReuse: true\ncredentialStore: keychain\nservers:\n  prod:\n    url: URL\n    cacheBindingId: b1\n    tokenUserId: user-e2e\n",
	"a newer version's file":    "version: 3\ntokenReuse: [on]\nprofiles: 7\n",
}

// strictLoads records every strict config load of dir while the plugin runs:
// the exec plugin reads config.yaml only through config.LoadForPlugin.
type strictLoads struct {
	mu    sync.Mutex
	paths []string
}

func watchStrictLoads(t *testing.T, dir string) *strictLoads {
	t.Helper()
	w := &strictLoads{}
	file := config.FilePath(dir)
	restore := config.SetStrictLoadHookForTest(func(path string) {
		if path != file {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.paths = append(w.paths, path)
	})
	t.Cleanup(restore)
	return w
}

func (w *strictLoads) none(t *testing.T) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	assert.Empty(t, w.paths, "no strict config load runs under a plugin command")
}

// otherVersionDirectory makes x's directory one another version of the CLI
// uses: body as config.yaml, a binding stamp that holds a value, and in
// token-cache.yaml two live records of that version, bound to its entry: one
// under the key the call writes, with a token reference and another token,
// and one under another key. It returns the bytes of config.yaml, the key the
// call writes, the other key and the reference.
func otherVersionDirectory(t *testing.T, x *pluginFixture, body string) (file []byte, callKey, otherKey string, ref clierr.TokenRef) {
	t.Helper()
	identity := config.CanonicalServerIdentity(x.url)
	callKey = config.CacheKeyFor("n", identity, "c-test", "", "")
	otherKey = config.CacheKeyFor("prod", identity, "c-test", "", "")
	ref = clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-other1", UID: "uid-token-other1"}
	// The records as the other version wrote them, bound to its entry.
	theirs := &config.Config{TokenReuse: true, Profiles: map[string]config.Server{"prod": {URL: x.url, CacheBindingID: "b1", User: config.UserByID("user-e2e")}}}
	canon := config.CanonicalDir(x.dir)
	store := config.NewFileStore(x.dir)
	require.NoError(t, store.SetCachedCred(callKey, "ext/token-other1:theirs", time.Now().Add(time.Hour), "n", x.url, "c-test",
		config.CacheBindingForServer(canon, theirs, x.url, false).WithCreatedToken(&ref, "user-e2e")))
	require.NoError(t, store.SetCachedCred(otherKey, "ext/token-other2:theirs", time.Now().Add(time.Hour), "prod", x.url, "c-test",
		config.CacheBindingFor(canon, theirs, "prod")))
	require.NoError(t, os.WriteFile(config.BindingStampPath(x.dir), []byte("0123456789abcdef0123456789abcdef\n"), 0o600))
	file = []byte(strings.ReplaceAll(body, "URL", x.url))
	require.NoError(t, os.WriteFile(config.FilePath(x.dir), file, 0o600))
	return file, callKey, otherKey, ref
}

// pluginCall is one exec plugin process in dir: a fresh anchor and the store
// the CLI opens for it, both with the plugin's reading.
func pluginCall(t *testing.T, x *pluginFixture, in tin) (string, error) {
	t.Helper()
	anchor := anchorFor(x.dir)
	_, store, err := config.LoadAndStoreWith(config.ReadForPlugin, x.dir, anchor.Stamp, true)
	require.NoError(t, err)
	cmd := tokenCmd{dir: x.dir, store: store, anchor: anchor}
	res, err := cmd.Execute(t.Context(), in, localPrompter())
	if err != nil {
		return "", err
	}
	cred, ok := res.Data.(*execCredential)
	require.True(t, ok)
	return cred.Status.Token, nil
}

// TestThePluginActsAsOnABareInstallInADirectoryOfAnotherVersion asserts that
// the exec plugin, in a directory whose config.yaml another version wrote,
// signs in on its first call, writes its cache record and serves it on the
// second call, also when the other version wrote its config between the two
// calls (the stamp moved); the config file is byte for byte as it was and
// nothing in it is used; the other version's live records are still in
// token-cache.yaml, except under the key the plugin wrote, whose replaced
// record, with a token reference and another token, is at its kept key; and
// no strict config load ran.
func TestThePluginActsAsOnABareInstallInADirectoryOfAnotherVersion(t *testing.T) {
	for name, body := range otherVersionFiles {
		for _, between := range []bool{false, true} {
			title := name
			if between {
				title += ", the other version writes its config between the calls"
			}
			t.Run(title, func(t *testing.T) {
				keyring.MockInit()
				config.ResetKeyringUsableCacheForTest(t)
				t.Setenv(config.EnvCredentialStore, "file")
				x := newPluginFixture(t, false, testrancher.Options{})
				file, callKey, otherKey, ref := otherVersionDirectory(t, x, body)
				loads := watchStrictLoads(t, x.dir)

				first, err := pluginCall(t, x, x.input("c-test", "n"))
				require.NoError(t, err)
				assert.Equal(t, 1, x.f.LoginCount(), "the first call signs in")
				if between {
					// The other version's config write: the stamp first, then the file.
					require.NoError(t, os.WriteFile(config.BindingStampPath(x.dir), []byte("fedcba9876543210fedcba9876543210\n"), 0o600))
					file = append(file, []byte("readOnly: true\n")...)
					require.NoError(t, os.WriteFile(config.FilePath(x.dir), file, 0o600))
				}
				second, err := pluginCall(t, x, x.input("c-test", "n"))
				require.NoError(t, err)
				assert.Equal(t, first, second, "the second call serves the cached token")
				assert.Equal(t, 1, x.f.LoginCount(), "the second call does not sign in")

				assert.Equal(t, file, readFile(t, config.FilePath(x.dir)), "the config file is unchanged")
				recs := cachedRecordsOf(t, x.dir)
				assert.Equal(t, "ext/token-other2:theirs", recs[otherKey], "the other version's live record is kept")
				assert.Equal(t, first, recs[callKey], "the plugin's record is under the key it wrote")
				assert.Equal(t, "ext/token-other1:theirs", recs[config.KeptTokenKey(x.url, ref)], "the replaced record is at its kept key")
				loads.none(t)
			})
		}
	}
}

// cachedRecordsOf is the token of every record in dir's token-cache.yaml, by
// key, read with no judgement.
func cachedRecordsOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "token-cache.yaml"))
	require.NoError(t, err)
	var m map[string]struct {
		Token string `json:"token"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &m))
	out := map[string]string{}
	for key, rec := range m {
		out[key] = rec.Token
	}
	return out
}

// TestThePluginKeepsTodaysRefusalsOfAConfigFileItCannotIgnore asserts the
// exec plugin's answer for a config.yaml it does not ignore: a version that is
// not an integer, and a version 2 file with a name under the key of the other
// kind or with servers, are the VALIDATION refusal, through the plugin's one error
// check, with the marker its allowlist row matches and no remedy that removes,
// deletes or logs out, also for an exec block with --server and --cacert,
// which reads config.yaml first at the stored-login read; a file that does not
// parse, a list document and a scalar document keep the parse error; a
// document that decodes to null is the bare install. Each case starts from a
// directory of version 2 that the file replaces during the call, after the
// CLI opened it.
func TestThePluginKeepsTodaysRefusalsOfAConfigFileItCannotIgnore(t *testing.T) {
	pem := selfSignedCAPEM(t)
	for _, tc := range []struct {
		name string
		in   func(x *pluginFixture) tin
	}{
		{"an exec block with --name", func(x *pluginFixture) tin { return x.input("c-test", "prod") }},
		{"an exec block with --server, --cacert and --name", func(x *pluginFixture) tin {
			in := x.input("c-test", "prod")
			in.s["cacert"] = pem
			return in
		}},
		{"an exec block with --server and --cacert and no --name", func(x *pluginFixture) tin {
			in := x.input("c-test", "")
			delete(in.s, "name")
			in.s["cacert"] = pem
			return in
		}},
	} {
		for value, body := range map[string]string{
			"a version that is a string":            "version: abc\n",
			"a version that is a float":             "version: 2.0\n",
			"a version that is null":                "version:\n",
			"a version that is a mapping":           "version: {v: 2}\n",
			"a kubectl login's name under profiles": "version: 2\nprofiles:\n  exec-login-r.ex:\n    url: https://r.ex\n",
			"a profile's name under pluginLogins":   "version: 2\npluginLogins:\n  prod:\n    url: https://r.ex\n",
			"servers in a version 2 file":           "version: 2\nservers:\n  prod:\n    url: https://r.ex\n",
		} {
			t.Run(tc.name+", "+value, func(t *testing.T) {
				keyring.MockInit()
				x := newPluginFixture(t, false, testrancher.Options{})
				cmd := x.command(x.store)
				require.NoError(t, os.WriteFile(config.FilePath(x.dir), []byte(body), 0o600))
				loads := watchStrictLoads(t, x.dir)
				_, err := cmd.Execute(t.Context(), tc.in(x), localPrompter())
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "%v", err)
				code, message, hint := decodeEnvelope(t, ce)
				assert.Equal(t, clierr.CodeValidation, code, message)
				assert.True(t, strings.HasPrefix(message, "parsing "+config.FilePath(x.dir)+": "), message)
				require.ErrorIs(t, err, errNoFixInKubeconfig, "the marker the VALIDATION row of the allowlist matches")
				assert.Empty(t, pluginErrorVerdict(err))
				for _, word := range []string{"remove", "delete", "logout"} {
					assert.NotContains(t, message, word)
					assert.NotContains(t, hint, word)
				}
				assert.Zero(t, x.f.LoginCount(), "nobody was asked to sign in")
				loads.none(t)
			})
		}
	}
	for name, body := range map[string]string{
		"a file that is not YAML": "version: 2\n\tbad: [\n",
		"a list document":         "- version: 2\n",
		"a scalar document":       "version 2\n",
	} {
		t.Run(name, func(t *testing.T) {
			keyring.MockInit()
			x := newPluginFixture(t, false, testrancher.Options{})
			cmd := x.command(x.store)
			require.NoError(t, os.WriteFile(config.FilePath(x.dir), []byte(body), 0o600))
			loads := watchStrictLoads(t, x.dir)
			_, err := cmd.Execute(t.Context(), x.input("c-test", "prod"), localPrompter())
			require.ErrorContains(t, err, "parsing "+config.FilePath(x.dir)+": ")
			if ce, ok := errors.AsType[*clierr.Error](err); ok {
				assert.NotEqual(t, clierr.CodeConfigVersion, ce.Code)
				assert.NotEqual(t, clierr.CodeValidation, ce.Code)
			}
			assert.Empty(t, pluginErrorVerdict(err))
			assert.Zero(t, x.f.LoginCount(), "the file is never read as a bare install")
			loads.none(t)
		})
	}
	for name, body := range map[string]string{"no bytes": "", "blank lines": "\n\n", "a comment": "# none\n", "null": "null\n"} {
		t.Run("a document that decodes to null, "+name, func(t *testing.T) {
			keyring.MockInit()
			t.Setenv(config.EnvCredentialStore, "file")
			x := newPluginFixture(t, false, testrancher.Options{})
			// A bare install has no binding stamp either.
			require.NoError(t, os.Remove(config.BindingStampPath(x.dir)))
			require.NoError(t, os.WriteFile(config.FilePath(x.dir), []byte(body), 0o600))
			// A live record bound to a plugin login this directory does not
			// have: a bare install proves it is not its own and deletes it,
			// where a directory whose file is ignored would keep it.
			ref := clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-stale1", UID: "uid-token-stale1"}
			stale := &config.Config{TokenReuse: true, PluginLogins: map[string]config.Server{
				"exec-login-x": {URL: x.url, CacheBindingID: "b1", Provenance: clierr.ProvenanceExecLogin}}}
			callKey := config.CacheKeyFor("n", config.CanonicalServerIdentity(x.url), "c-test", "", "")
			require.NoError(t, config.NewFileStore(x.dir).SetCachedCred(callKey, "ext/token-stale1:s", time.Now().Add(time.Hour), "n", x.url, "c-test",
				config.CacheBindingForServer(config.CanonicalDir(x.dir), stale, x.url, false).WithCreatedToken(&ref, "user-e2e")))
			loads := watchStrictLoads(t, x.dir)
			first, err := pluginCall(t, x, x.input("c-test", "n"))
			require.NoError(t, err, "the bare install signs in")
			second, err := pluginCall(t, x, x.input("c-test", "n"))
			require.NoError(t, err)
			assert.Equal(t, first, second)
			assert.Equal(t, 1, x.f.LoginCount(), "and serves its record")
			assert.NotContains(t, cachedRecordsOf(t, x.dir), config.KeptTokenKey(x.url, ref), "the stale record is deleted, not kept")
			loads.none(t)
		})
	}
}

// TestTheRemedyLoadReturnsTheRefusalOfAVersionThatIsNotAnInteger asserts that
// a no-terminal refusal whose remedy load meets a config.yaml whose version is
// not an integer returns that VALIDATION refusal in its place.
func TestTheRemedyLoadReturnsTheRefusalOfAVersionThatIsNotAnInteger(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(config.FilePath(dir), []byte("version: abc\n"), 0o600))
	cmd := tokenCmd{dir: dir}
	err := classifyPluginError(cmd.withNoTerminalRemedies(interactiveLoginRequired("local", false), noTerminalCall{name: "prod-c-1", serverURL: "https://r.example.com", clusterID: "c-1"}))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	require.ErrorIs(t, err, errNoFixInKubeconfig)
	assert.Empty(t, pluginErrorVerdict(err))
}

// TestTheNoTerminalRefusalInADirectoryOfAnotherVersionNamesItsSteps asserts
// the exec plugin's no-terminal refusals in a directory whose config.yaml
// another version wrote: kubectl run once in a terminal comes first, as on a
// bare install; then the refusal every other command gives the file, and only
// commands that work once it is followed. For an earlier version's file that
// is its steps (the earlier version's logout, the directory removed), then
// the piped login and, for the legacy form, the kubeconfig written from the
// profile the login makes; for a newer version's file, running that version
// and no command of this one. Neither offers the kubeconfig written again
// from an existing profile, and neither has a hint: no command runs as
// written while the file is there. The refusal of an auth config this CLI
// cannot sign in with gets the same steps.
func TestTheNoTerminalRefusalInADirectoryOfAnotherVersionNamesItsSteps(t *testing.T) {
	const url = "https://r.example.com"
	unsupported := clierr.New(clierr.CodeCapabilityUnsupported, "auth config corp-gh cannot be used to sign in by this CLI").
		WithCause(&unsupportedConfigRefused{config: unsupportedAuthConfig{ID: "corp-gh", Type: "githubProvider"}})
	for name, body := range otherVersionFiles {
		for _, tc := range []struct {
			name       string
			refused    error
			call       noTerminalCall
			code       string
			terminal   bool
			login      string
			kubeconfig string
		}{
			{"a named exec block", interactiveLoginRequired("local", false), noTerminalCall{name: "prod-c-1", serverURL: url, clusterID: "c-1", userID: "u-abc12"},
				clierr.CodeAuth, true, "to log in without a terminal, pipe an API token of Rancher user 'u-abc12' to: rancher auth login 'prod' --url '" + url + "' --token-stdin", ""},
			{"the legacy form", interactiveLoginRequired("local", false), noTerminalCall{serverURL: url, clusterID: "c-1", shim: true},
				clierr.CodeAuth, true, "to log in without a terminal, pipe an API token to: rancher auth login <new-name> --url '" + url + "' --token-stdin",
				"; then write the kubeconfig again with: rancher --profile <new-name> kubeconfig --cluster 'c-1'"},
			{"an auth config this CLI cannot sign in with", unsupported, noTerminalCall{name: "prod-c-1", serverURL: url, clusterID: "c-1"},
				clierr.CodeCapabilityUnsupported, false, "to log in with an API token, pipe it to: rancher auth login 'prod' --url '" + url + "' --token-stdin", ""},
		} {
			t.Run(name+", "+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				path := config.FilePath(dir)
				require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
				cmd := tokenCmd{dir: dir}
				err := classifyPluginError(cmd.withNoTerminalRemedies(tc.refused, tc.call))
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "%v", err)
				code, message, hint := decodeEnvelope(t, ce)
				assert.Equal(t, tc.code, code, message)
				assert.Empty(t, hint, "no command runs as written while the file is there")
				opening := "this directory's config file is refused by every command except the kubectl plugin: " + path
				if tc.terminal {
					assert.Contains(t, message, "this call has no terminal to answer it; ")
					opening = "or, without a terminal: " + opening
				}
				require.Contains(t, message, opening)
				steps := message[strings.Index(message, opening):]
				assert.NotContains(t, message, "a profile that has a login")
				assert.NotContains(t, message, "stands for the profile's name")
				if strings.HasPrefix(body, "version: 3") {
					assert.Contains(t, message, "a newer release of the CLI wrote it")
					assert.Contains(t, message, "run the newer release that wrote it")
					for _, word := range []string{"auth login", "--token-stdin", "kubeconfig", "remove", "logout"} {
						assert.NotContains(t, steps, word, "no command of this version for a newer version's file")
					}
					return
				}
				assert.Contains(t, message, "an earlier release of the CLI wrote it")
				assert.Contains(t, message, "run with the earlier release first: rancher auth logout --all; then remove the directory "+clierr.ShellQuote(dir))
				assert.Less(t, strings.Index(message, "remove the directory"), strings.Index(message, tc.login), "the login follows the steps")
				assert.Contains(t, message, "; after those steps: ")
				assert.Contains(t, message, tc.login)
				if tc.kubeconfig != "" {
					assert.True(t, strings.HasSuffix(message, tc.kubeconfig), message)
					assert.Contains(t, message, "<new-name> stands for a name of your choice")
				} else {
					assert.NotContains(t, message, "rancher --profile")
				}
			})
		}
	}
}

// TestTheNoTerminalRefusalInADirectoryAnEarlierVersionWroteOverNamesNoTokenListAndEndsWithThePipedLogin
// asserts the exec plugin's no-terminal refusal in a directory where an
// earlier version wrote over this version's config.yaml beside a
// credentials.yaml of this version: the refusal every other command gives
// says the dropped profiles' tokens stay valid until they expire, if they
// have an expiry, and that one is revoked in the Rancher web UI only when
// nothing uses it, since kubectl may still use some of them; it names no
// token list. The earlier version's logout and the directory removed come
// next, and the piped login ends the message; there is no hint.
func TestTheNoTerminalRefusalInADirectoryAnEarlierVersionWroteOverNamesNoTokenListAndEndsWithThePipedLogin(t *testing.T) {
	const url = "https://r.example.com"
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(otherVersionFiles["an earlier version's file"]), 0o600))
	require.NoError(t, os.WriteFile(config.CredentialsFilePath(dir), []byte("version: 2\nprofiles:\n  prod: tok\n"), 0o600))
	cmd := tokenCmd{dir: dir}
	err := classifyPluginError(cmd.withNoTerminalRemedies(interactiveLoginRequired("local", false),
		noTerminalCall{name: "prod-c-1", serverURL: url, clusterID: "c-1", userID: "u-abc12"}))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	code, message, hint := decodeEnvelope(t, ce)
	assert.Equal(t, clierr.CodeAuth, code, message)
	assert.Empty(t, hint, "no command runs as written while the file is there")
	require.Contains(t, message, "an earlier release of the CLI wrote over this release's config file")
	assert.True(t, strings.HasSuffix(message, " The tokens of the profiles that the earlier release dropped stay valid on the server until they expire, if they expire, "+
		"and the earlier release's logout does not know them. Revoke such a token in the Rancher UI only when nothing uses it (kubectl, on this machine or another, may still use some of them); "+
		"to use this release, run with the earlier release first: rancher auth logout --all; then remove the directory "+clierr.ShellQuote(dir)+
		", log in again, and set the settings the old file had again: readOnly, telemetry, completion, the credential store and token reuse; "+
		"after those steps: to log in without a terminal, pipe an API token of Rancher user 'u-abc12' to: rancher auth login 'prod' --url '"+url+"' --token-stdin"),
		"the web UI, the earlier version's logout and the directory removed, then the piped login last: %s", message)
	assert.NotContains(t, message, "get tokens", "no token list")
}
