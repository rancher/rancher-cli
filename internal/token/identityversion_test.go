package token

import (
	"errors"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// keychainLoginOfAnotherVersion stores token for entry in dir's keychain as
// a login does, then rewrites the version line of its identity record to
// version ("" drops it), as another version of the CLI writes it. It returns
// the record's path and bytes.
func keychainLoginOfAnotherVersion(t *testing.T, dir, entry, url, token, version string) (string, []byte) {
	t.Helper()
	ks, _, err := config.OpenResolvedStore("keychain", dir)
	require.NoError(t, err)
	require.NoError(t, ks.SetToken(config.ServerRef{Name: entry, URL: url}, token))
	path := config.IdentityRecordPath(dir, entry)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	text := string(b)
	require.Equal(t, 1, strings.Count(text, "version: 1\n"), text)
	if version != "" {
		version += "\n"
	}
	out := []byte(strings.Replace(text, "version: 1\n", version, 1))
	require.NoError(t, os.WriteFile(path, out, 0o600))
	return path, out
}

// bearerLog records the Authorization header of every request the facade
// answers.
type bearerLog struct {
	mu      sync.Mutex
	bearers []string
}

func (b *bearerLog) hook(r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.bearers = append(b.bearers, r.Header.Get("Authorization"))
}

// count is the number of requests the facade answered.
func (b *bearerLog) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.bearers)
}

func (b *bearerLog) sent(token string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.bearers {
		if strings.Contains(h, token) {
			return true
		}
	}
	return false
}

// requirePluginLoginRefusal asserts err is the plugin login's CONFIG_VERSION
// refusal of an identity record: class "none" with its row of the
// allowlist, and nobody was asked to sign in.
func requirePluginLoginRefusal(t *testing.T, x *pluginFixture, err error, entry string) {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, clierr.CodeConfigVersion, ce.Code, ce.Message)
	assert.Equal(t, 15, ce.ExitCode())
	assert.Contains(t, ce.Message, clierr.ShellQuote(entry))
	assert.Equal(t, clierr.ClassNoFixInKubeconfig, ce.Class())
	assert.Empty(t, pluginErrorVerdict(err), "the refusal has its row of the allowlist")
	assert.Zero(t, x.f.LoginCount(), "nobody was asked to sign in")
}

// TestThePluginLoginRefusesARecordOfAnotherVersionBeforeItsSignIn asserts
// that the plugin login, in a directory with no stored login for the call,
// refuses with CONFIG_VERSION before its sign-in when an identity record of
// another version is under the name it would create, is the record of the
// plugin login it refreshes, or, on a change of the credential store away
// from the keychain, is another profile's; it writes nothing.
func TestThePluginLoginRefusesARecordOfAnotherVersionBeforeItsSignIn(t *testing.T) {
	t.Run("an orphan under the name it would create", func(t *testing.T) {
		keyring.MockInit()
		config.ResetKeyringUsableCacheForTest(t)
		x := newPluginFixture(t, true, testrancher.Options{})
		entry := config.ExecLoginEntryName(x.url)
		path, record := keychainLoginOfAnotherVersion(t, x.dir, entry, x.url, "orphan", "version: 2")
		before := readFile(t, config.FilePath(x.dir))

		_, err := x.getToken(t, "c-test", "n", localPrompter())
		requirePluginLoginRefusal(t, x, err, entry)
		assert.Equal(t, record, readFile(t, path))
		assert.Equal(t, before, readFile(t, config.FilePath(x.dir)), "nothing is written")
	})

	t.Run("the record of the plugin login it refreshes", func(t *testing.T) {
		keyring.MockInit()
		config.ResetKeyringUsableCacheForTest(t)
		x := newPluginFixture(t, true, testrancher.Options{})
		entry := config.ExecLoginEntryName(x.url)
		cfg, err := config.Load(config.FilePath(x.dir))
		require.NoError(t, err)
		cfg.CredentialStore = "keychain"
		setEntry(cfg, entry, config.Server{URL: x.url, Provenance: clierr.ProvenanceExecLogin, User: config.UserByID("user-e2e")})
		require.NoError(t, cfg.Write())
		path, record := keychainLoginOfAnotherVersion(t, x.dir, entry, x.url, "plugin-tok", "")
		ks, _, err := config.OpenResolvedStore("keychain", x.dir)
		require.NoError(t, err)
		before := readFile(t, config.FilePath(x.dir))

		_, err = x.command(ks).Execute(t.Context(), x.input("c-test", "n"), localPrompter())
		requirePluginLoginRefusal(t, x, err, entry)
		assert.Equal(t, record, readFile(t, path))
		assert.Equal(t, before, readFile(t, config.FilePath(x.dir)), "nothing is written")
	})

	t.Run("another profile's record on a change away from the keychain", func(t *testing.T) {
		keyring.MockInit()
		config.ResetKeyringUsableCacheForTest(t)
		x := newPluginFixture(t, true, testrancher.Options{})
		cfg, err := config.Load(config.FilePath(x.dir))
		require.NoError(t, err)
		cfg.CredentialStore = ""
		setEntry(cfg, "prod", config.Server{URL: "https://prod.ex"})
		require.NoError(t, cfg.Write())
		require.NoError(t, config.WritePin(x.dir, "keychain"))
		// The directory reads the keychain its pin names; the plugin login's
		// store is the file the variable names.
		t.Setenv(config.EnvCredentialStore, "file")
		path, record := keychainLoginOfAnotherVersion(t, x.dir, "prod", "https://prod.ex", "prod-tok", "version: 2")
		before := readFile(t, config.FilePath(x.dir))

		_, err = x.getToken(t, "c-test", "n", localPrompter())
		requirePluginLoginRefusal(t, x, err, "prod")
		assert.Equal(t, record, readFile(t, path))
		assert.Equal(t, before, readFile(t, config.FilePath(x.dir)), "nothing is written")
	})

	// While an earlier store change has steps left, the replay under the lock
	// reads the record of the entry a keychain delete step names, and the
	// plan after it reads every entry's record when readers stay on the
	// keychain: the refusal comes before the sign-in in both cases.
	for _, tc := range []struct{ name, steps string }{
		// The pin step after it leaves readers on the file store: only the
		// check of the delete step can refuse.
		{"the record a delete step of an unfinished change names", "- kind: delete\n  entry: prod\n  entryKind: profile\n  source: keychain\n" +
			"  sourceAccountId: ACCOUNT\n  verificationId: fedcba9876543210fedcba9876543210\n" +
			"  credentialDigest: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n" +
			"- kind: pin\n  target: file\n"},
		{"another profile's record while an unfinished change pins the keychain", "- kind: pin\n  target: keychain\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keyring.MockInit()
			config.ResetKeyringUsableCacheForTest(t)
			x := newPluginFixture(t, true, testrancher.Options{})
			cfg, err := config.Load(config.FilePath(x.dir))
			require.NoError(t, err)
			cfg.CredentialStore = ""
			setEntry(cfg, "prod", config.Server{URL: "https://prod.ex"})
			require.NoError(t, cfg.Write())
			require.NoError(t, config.WritePin(x.dir, "keychain"))
			t.Setenv(config.EnvCredentialStore, "file")
			path, record := keychainLoginOfAnotherVersion(t, x.dir, "prod", "https://prod.ex", "prod-tok", "version: 2")
			account := regexp.MustCompile(`(?m)^id: ([0-9a-f]{32})\r?$`).FindSubmatch(record)
			require.NotNil(t, account, "the record names its keychain account")
			seedChange(t, x.dir, strings.ReplaceAll(tc.steps, "ACCOUNT", string(account[1])))
			before := readFile(t, config.FilePath(x.dir))
			manifest := readFile(t, config.TransitionPath(x.dir))

			_, err = x.getToken(t, "c-test", "n", localPrompter())
			requirePluginLoginRefusal(t, x, err, "prod")
			assert.Equal(t, record, readFile(t, path))
			assert.Equal(t, before, readFile(t, config.FilePath(x.dir)), "nothing is written")
			assert.Equal(t, manifest, readFile(t, config.TransitionPath(x.dir)), "the earlier change is left as it was")
		})
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

// TestThePluginReadsALoginWhoseRecordIsOfAnotherVersionAsNoLogin asserts
// the one point every plugin credential read passes: a login whose identity
// record another version wrote holds no login for the call - a --name for
// that profile, a --user-id call with no --name whose candidates include
// it, and a --name that identifies nothing, whose candidate is a plugin
// login - which goes on to its own sign-in, never sends that credential and
// does not return the refusal.
func TestThePluginReadsALoginWhoseRecordIsOfAnotherVersionAsNoLogin(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reuse bool
		entry string
		prov  clierr.Provenance
		in    func(x *pluginFixture) tin
	}{
		{"a --name for that profile", false, "prod", clierr.ProvenanceDerived, func(x *pluginFixture) tin { return x.input("c-test", "prod") }},
		{"a --user-id call with no --name", false, "prod", clierr.ProvenanceDerived, func(x *pluginFixture) tin {
			return tin{s: map[string]string{"server": x.url, "cluster": "c-test", userIDFlag: "user-e2e", "auth-provider": "local"}}
		}},
		{"a --name that identifies nothing", true, "exec-login-other", clierr.ProvenanceExecLogin, func(x *pluginFixture) tin { return x.input("c-test", "nothing") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keyring.MockInit()
			config.ResetKeyringUsableCacheForTest(t)
			var log bearerLog
			x := newPluginFixture(t, tc.reuse, testrancher.Options{RequestHook: log.hook})
			cfg, err := config.Load(config.FilePath(x.dir))
			require.NoError(t, err)
			cfg.CredentialStore = "keychain"
			setEntry(cfg, tc.entry, config.Server{URL: x.url, Provenance: tc.prov, User: config.UserByID("user-e2e")})
			require.NoError(t, cfg.Write())
			path, record := keychainLoginOfAnotherVersion(t, x.dir, tc.entry, x.url, "stored-credential-of-another-version", "version: 2")
			ks, _, err := config.OpenResolvedStore("keychain", x.dir)
			require.NoError(t, err)

			res, err := x.command(ks).Execute(t.Context(), tc.in(x), localPrompter())
			require.NoError(t, err, "the refusal is not the call's to return")
			assert.NotNil(t, res.Data)
			assert.Equal(t, 1, x.f.LoginCount(), "the call signed in on its own")
			assert.False(t, log.sent("stored-credential-of-another-version"), "no request carries that login's credential")
			assert.Equal(t, record, readFile(t, path))
		})
	}
}

// TestReadEntryCredentialMapsOnlyARecordOfAnotherVersionToNoLogin asserts
// the mapping at the one read point: CONFIG_VERSION of an identity record
// is no login, and every other identity error is returned as it came.
func TestReadEntryCredentialMapsOnlyARecordOfAnotherVersionToNoLogin(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	cfg := withEntries(&config.Config{}, map[string]config.Server{"prod": {URL: "https://prod.ex"}})
	keychainLoginOfAnotherVersion(t, dir, "prod", "https://prod.ex", "tok", "version: 2")
	ks, _, err := config.OpenResolvedStore("keychain", dir)
	require.NoError(t, err)
	cred, ok, err := readEntryCredential(cfg, ks, "prod")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Empty(t, cred.token)

	broken := identityErrCredStore{CredStore: ks, err: clierr.New(clierr.CodeValidation, "broken").WithCause(config.ErrCredentialIdentity)}
	_, ok, err = readEntryCredential(cfg, broken, "prod")
	require.Error(t, err, "a broken record is not a miss")
	assert.False(t, ok)
}
