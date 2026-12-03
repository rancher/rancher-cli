package auth

import (
	"bytes"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// recordVersionFixture is a keychain directory on a Rancher with one local
// user, and every token request the Rancher answered.
type recordVersionFixture struct {
	t   *testing.T
	dir string
	srv *httptest.Server
	f   *testrancher.Facade

	mu      sync.Mutex
	deletes []string
}

func newRecordVersionFixture(t *testing.T) *recordVersionFixture {
	t.Helper()
	keyring.MockInit()
	t.Setenv(config.EnvCredentialStore, "")
	x := &recordVersionFixture{t: t, dir: t.TempDir()}
	x.f = testrancher.New(testrancher.Options{
		Users: []testrancher.User{{Name: "alice", Password: "pw", UserID: "user-alice"}},
		RequestHook: func(r *http.Request) {
			if r.Method == http.MethodDelete {
				x.mu.Lock()
				x.deletes = append(x.deletes, r.URL.Path)
				x.mu.Unlock()
			}
		},
	})
	x.srv = httptest.NewServer(x.f)
	t.Cleanup(x.srv.Close)
	cfg := &config.Config{CredentialStore: "keychain", Profiles: map[string]config.Server{}}
	cfg.SetPath(config.FilePath(x.dir))
	require.NoError(t, cfg.Write())
	return x
}

// deleteRequests is every DELETE the Rancher answered since the last call.
func (x *recordVersionFixture) deleteRequests() []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := x.deletes
	x.deletes = nil
	return out
}

// login runs auth login name, with --url when url is not empty, as alice.
func (x *recordVersionFixture) login(name, url string, str map[string]string) (runtime.Result, error) {
	x.t.Helper()
	in := cmdtest.Input{Str: map[string]string{"auth-provider": "local"}, Pos: []string{name}}
	maps.Copy(in.Str, str)
	if url != "" {
		in.Str["url"] = url
	}
	cmd := &loginCmd{dir: x.dir, newStore: config.OpenResolvedStore}
	return cmd.Execute(x.t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("alice", "pw"), false, true))
}

// loggedIn logs name in at the fixture's Rancher.
func (x *recordVersionFixture) loggedIn(name string) {
	x.t.Helper()
	_, err := x.login(name, x.srv.URL, nil)
	require.NoError(x.t, err)
	x.deleteRequests()
}

// recordOfAnotherVersion rewrites the version of name's identity record to
// version ("" drops the line) and returns the snapshot of the directory a
// refused command must leave as it was.
func (x *recordVersionFixture) recordOfAnotherVersion(name, version string) recordSnapshot {
	x.t.Helper()
	path := cmdtest.IdentityRecordPath(x.dir, name)
	cmdtest.RewriteIdentityRecordVersion(x.t, x.dir, name, version)
	snap := recordSnapshot{record: mustReadFile(x.t, path), path: path, config: mustReadFile(x.t, config.FilePath(x.dir)), account: cmdtest.IdentityRecordAccount(x.t, x.dir, name)}
	tok, err := keyring.Get("cli.rancher.io", snap.account)
	require.NoError(x.t, err)
	snap.token = tok
	return snap
}

// recordSnapshot is a record, the keychain account it names and config.yaml.
type recordSnapshot struct {
	path, account, token string
	record, config       []byte
}

// assertUnchanged asserts the record, its account and config.yaml are as
// the snapshot found them.
func (s recordSnapshot) assertUnchanged(t *testing.T, dir string) {
	t.Helper()
	assert.Equal(t, s.record, mustReadFile(t, s.path), "the record is left as it was")
	tok, err := keyring.Get("cli.rancher.io", s.account)
	require.NoError(t, err, "the keychain account is left as it was")
	assert.Equal(t, s.token, tok)
	assert.Equal(t, s.config, mustReadFile(t, config.FilePath(dir)), "config.yaml is left as it was")
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

// requireConfigVersion asserts err is CONFIG_VERSION, exit 15, for the
// identity record of name, with the remedy of its direction.
func requireConfigVersion(t *testing.T, err error, name string, newer bool) {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, clierr.CodeConfigVersion, ce.Code, ce.Message)
	assert.Equal(t, 15, ce.ExitCode())
	msg := clierr.ExpandRemedies(ce.Message, "")
	assert.Contains(t, msg, "the identity record of profile '"+name+"'")
	assert.NotContains(t, msg, "delete the file")
	if newer {
		assert.Contains(t, msg, "run the newer release that wrote it")
		for _, word := range []string{"remove", "delete", "logout"} {
			assert.NotContains(t, msg, word)
		}
	} else {
		assert.Contains(t, msg, "rancher auth logout --all")
	}
}

// tokenDeletes is the DELETE requests of /v3/tokens.
func tokenDeletes(paths []string) []string {
	var out []string
	for _, p := range paths {
		if strings.Contains(p, "/tokens/") {
			out = append(out, p)
		}
	}
	return out
}

// TestALoginToAProfileWhoseRecordIsNewerRevokesItsSignIn asserts that auth
// login of a profile whose identity record a newer version wrote signs in,
// then refuses at the commit with CONFIG_VERSION, revokes the token it
// created, and leaves the record, its account and config.yaml as they were.
func TestALoginToAProfileWhoseRecordIsNewerRevokesItsSignIn(t *testing.T) {
	x := newRecordVersionFixture(t)
	x.loggedIn("prod")
	snap := x.recordOfAnotherVersion("prod", "version: 2")

	before := x.liveTokens()
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	ref := cfg.Entry("prod").TokenRef
	_, err = x.login("prod", "", nil)
	requireConfigVersion(t, err, "prod", true)
	assert.Len(t, tokenDeletes(x.deleteRequests()), 1, "the token the sign-in created is revoked")
	assert.Equal(t, before, x.liveTokens())
	// The refused login's binding advance stays in config.yaml, as for any
	// login refused at its commit; the profile keeps the login it had.
	snap.config = mustReadFile(t, config.FilePath(x.dir))
	snap.assertUnchanged(t, x.dir)
	after, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	assert.Equal(t, ref, after.Entry("prod").TokenRef)
}

// TestALoginOfANewNameRefusesAnOrphanRecordOfAnotherVersion asserts that
// auth login of a name no profile has, over an identity record of another
// version left under that name, refuses with CONFIG_VERSION, writes no
// profile, keeps no token it created on the server, and leaves the record
// and its account as they were.
func TestALoginOfANewNameRefusesAnOrphanRecordOfAnotherVersion(t *testing.T) {
	x := newRecordVersionFixture(t)
	x.loggedIn("acme")
	snap := x.recordOfAnotherVersion("acme", "version: 2")
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	cfg.DeleteEntry("acme")
	require.NoError(t, cfg.Write())
	snap.config = mustReadFile(t, config.FilePath(x.dir))
	before := x.liveTokens()

	_, err = x.login("acme", x.srv.URL, nil)
	requireConfigVersion(t, err, "acme", true)
	snap.assertUnchanged(t, x.dir)
	assert.Equal(t, before, x.liveTokens(), "no token the login created stays on the server")
}

// liveTokens is the name of every token the Rancher holds.
func (x *recordVersionFixture) liveTokens() []string {
	return append(x.f.TokensWithDescriptionContaining("v3", ""), x.f.TokensWithDescriptionContaining("ext", "")...)
}

// TestALoginThatChangesTheStoreRefusesAnotherProfilesRecordOfAnotherVersion
// asserts that auth login moving the directory off the keychain, while
// another profile's identity record is of another version, refuses with
// CONFIG_VERSION and leaves that record and its account as they were.
func TestALoginThatChangesTheStoreRefusesAnotherProfilesRecordOfAnotherVersion(t *testing.T) {
	x := newRecordVersionFixture(t)
	x.loggedIn("prod")
	x.loggedIn("staging")
	snap := x.recordOfAnotherVersion("staging", "")
	logins, before := x.f.LoginCount(), x.liveTokens()

	_, err := x.login("prod", "", map[string]string{"credential-store": "file"})
	requireConfigVersion(t, err, "staging", false)
	assert.Equal(t, logins, x.f.LoginCount(), "the refusal comes before the sign-in")
	assert.Equal(t, before, x.liveTokens())
	assert.Empty(t, tokenDeletes(x.deleteRequests()))
	snap.assertUnchanged(t, x.dir)
}

// TestALoginThatMovesItsOwnProfileOffTheKeychainRefusesItsRecordOfAnotherVersion
// asserts that auth login of a profile, moving the directory off the
// keychain while that profile's own identity record is of another version
// (newer, and with no version), refuses with CONFIG_VERSION before its
// sign-in: the Rancher answers no login and no DELETE, and config.yaml,
// credentials.yaml, the record and its keychain account are as they were.
func TestALoginThatMovesItsOwnProfileOffTheKeychainRefusesItsRecordOfAnotherVersion(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		newer         bool
	}{
		{"a newer record", "version: 2", true},
		{"a record with no version", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newRecordVersionFixture(t)
			x.loggedIn("prod")
			snap := x.recordOfAnotherVersion("prod", tc.version)
			logins, before := x.f.LoginCount(), x.liveTokens()

			_, err := x.login("prod", "", map[string]string{"credential-store": "file"})
			requireConfigVersion(t, err, "prod", tc.newer)
			assert.Equal(t, logins, x.f.LoginCount(), "the refusal comes before the sign-in")
			assert.Equal(t, before, x.liveTokens())
			assert.Empty(t, tokenDeletes(x.deleteRequests()))
			snap.assertUnchanged(t, x.dir)
			assert.NoFileExists(t, config.CredentialsFilePath(x.dir), "no credential is stored in the file store")
		})
	}
}

// TestALogoutRefusesAProfileWhoseRecordIsOfAnotherVersion asserts that auth
// logout of that profile, and auth logout --all, refuse with CONFIG_VERSION
// before any revoke or delete: the Rancher answers no DELETE, and the
// record, its account and config.yaml are as they were.
func TestALogoutRefusesAProfileWhoseRecordIsOfAnotherVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   cmdtest.Input
	}{
		{"by name", cmdtest.Input{Pos: []string{"prod"}}},
		{"--all", cmdtest.Input{Flag: map[string]bool{"all": true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newRecordVersionFixture(t)
			x.loggedIn("prod")
			x.loggedIn("staging")
			snap := x.recordOfAnotherVersion("prod", "version: 2")

			_, err := NewLogout(x.dir).(runtime.ReadCommand).Execute(t.Context(), tc.in, ui.Discard())
			requireConfigVersion(t, err, "prod", true)
			assert.Empty(t, x.deleteRequests(), "no revoke and no delete")
			snap.assertUnchanged(t, x.dir)
			store, _, serr := config.OpenResolvedStore("keychain", x.dir)
			require.NoError(t, serr)
			_, gerr := store.GetToken(config.ServerRef{Name: "staging", URL: x.srv.URL})
			require.NoError(t, gerr, "the other profile keeps its login")
		})
	}
}

// TestACommandThatReadsTheProfilesCredentialRefuses asserts that a command
// reading the keychain credential of a profile whose record is of another
// version refuses with CONFIG_VERSION, through auth status and through the
// read every server command makes, and that read for another profile runs.
func TestACommandThatReadsTheProfilesCredentialRefuses(t *testing.T) {
	x := newRecordVersionFixture(t)
	x.loggedIn("prod")
	x.loggedIn("staging")
	snap := x.recordOfAnotherVersion("prod", "version: 2")
	store, _, err := config.OpenResolvedStore("keychain", x.dir)
	require.NoError(t, err)
	prod := config.Selection{Name: "prod", Source: config.SelectedByFlag}

	_, err = NewCheckFor(x.dir, store, prod).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{}, ui.Discard())
	requireConfigVersion(t, err, "prod", true)
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	_, err = cfg.EffectiveFor(store, prod)
	requireConfigVersion(t, err, "prod", true)
	snap.assertUnchanged(t, x.dir)

	eff, err := cfg.EffectiveFor(store, config.Selection{Name: "staging", Source: config.SelectedByFlag})
	require.NoError(t, err, "a command that reads another profile's credential runs")
	assert.NotEmpty(t, eff.Token)
}
