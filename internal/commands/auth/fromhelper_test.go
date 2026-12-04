package auth

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// helperFixture is a Rancher, a config directory and the fake credential
// helper on PATH in the mode that answers store with unsupported: the
// requests the server received, the helper's state file and the file its
// verbs are appended to.
type helperFixture struct {
	t       *testing.T
	f       *testrancher.Facade
	srv     *httptest.Server
	dir     string
	state   string
	verbs   string
	mu      sync.Mutex
	methods []string
	// owner is what the owner check answers, and ownerErr its failure.
	owner    string
	ownerErr error
	// loginName is the login name the owner check answers.
	loginName string
	checks    int
}

// newHelperFixture builds the fixture. declared is the store config.yaml
// declares ("" for none) and variable the value of RANCHER_CLI_CREDENTIAL_STORE.
// The helper holds held for the profile prod at the server when held is set.
func newHelperFixture(t *testing.T, declared, variable, held string) *helperFixture {
	t.Helper()
	keyring.MockInit()
	x := &helperFixture{t: t, f: testrancher.New(testrancher.Options{}), owner: "user-alice"}
	x.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x.mu.Lock()
		x.methods = append(x.methods, r.Method)
		x.mu.Unlock()
		x.f.ServeHTTP(w, r)
	}))
	t.Cleanup(x.srv.Close)
	x.state = cmdtest.HelperHolding(t, config.CanonicalServerIdentity(x.srv.URL), "prod", held)
	if held == "" {
		require.NoError(t, os.WriteFile(x.state, []byte(`{"creds":{}}`), 0o600))
	}
	t.Setenv("FAKEHELPER_MODE", "unsupported")
	x.verbs = filepath.Join(t.TempDir(), "verbs.log")
	t.Setenv("FAKEHELPER_LOG", x.verbs)
	t.Setenv(config.EnvCredentialStore, variable)
	x.dir = t.TempDir()
	cfg := &config.Config{CredentialStore: declared, Profiles: map[string]config.Server{}}
	cfg.SetPath(config.FilePath(x.dir))
	require.NoError(t, cfg.Write())
	return x
}

// cmd is auth login over the real stores, whose owner check is the fixture's.
func (x *helperFixture) cmd() *loginCmd {
	return &loginCmd{dir: x.dir, newStore: config.OpenResolvedStore, verify: func(context.Context, config.Effective) (provider.TokenOwner, error) {
		x.checks++
		return provider.TokenOwner{UserID: x.owner, LoginName: x.loginName}, x.ownerErr
	}}
}

// typedInput is an input whose flags were all typed on the command line.
type typedInput struct{ cmdtest.Input }

func (x typedInput) IsSet(k string) bool {
	_, str := x.Str[k]
	return str || x.Flag[k]
}

// fromHelper runs auth login prod --url <server> --from-helper with extra,
// every flag typed.
func (x *helperFixture) fromHelper(extra cmdtest.Input) error {
	x.t.Helper()
	in := cmdtest.Input{Str: map[string]string{"url": x.srv.URL}, Flag: map[string]bool{"from-helper": true}, Pos: []string{"prod"}}
	maps.Copy(in.Str, extra.Str)
	maps.Copy(in.Flag, extra.Flag)
	if extra.Pos != nil {
		in.Pos = extra.Pos
	}
	_, err := x.cmd().Execute(x.t.Context(), typedInput{in}, cmdtest.StdinPrompter(""))
	return err
}

// helperVerbs is every verb the helper was called with, store included.
func (x *helperFixture) helperVerbs() []string {
	b, err := os.ReadFile(x.verbs)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(x.t, err)
	return strings.Fields(string(b))
}

func (x *helperFixture) requests() []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return append([]string(nil), x.methods...)
}

func (x *helperFixture) load() *config.Config {
	x.t.Helper()
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(x.t, err)
	return cfg
}

func (x *helperFixture) configBytes() []byte {
	x.t.Helper()
	b, err := os.ReadFile(config.FilePath(x.dir))
	require.NoError(x.t, err)
	return b
}

// TestFromHelperRefusesEachSignInInputBeforeAnyRequest asserts that auth
// login --from-helper with each sign-in input (--token-stdin,
// --auth-provider, --auth-flow, --ttl, --no-verify) and with
// --credential-store, without a typed name, and outside a helper store, is
// refused with VALIDATION before any request or write: the server receives
// no request, the helper is not called, and config.yaml (with its declared
// store and transition id) is as before, in a directory that declares no
// store and in one that declares another. Mutation: accept any one of the
// six inputs (its row then reaches the server or the helper).
func TestFromHelperRefusesEachSignInInputBeforeAnyRequest(t *testing.T) {
	inputs := []struct {
		name string
		in   cmdtest.Input
	}{
		{"--token-stdin", cmdtest.Input{Flag: map[string]bool{"token-stdin": true}}},
		{"--auth-provider", cmdtest.Input{Str: map[string]string{"auth-provider": "local"}}},
		{"--auth-flow", cmdtest.Input{Str: map[string]string{"auth-flow": "devicecode"}}},
		{"--ttl", cmdtest.Input{Str: map[string]string{"ttl": "1h"}}},
		{"--no-verify", cmdtest.Input{Flag: map[string]bool{"no-verify": true}}},
		{"--credential-store", cmdtest.Input{Str: map[string]string{"credential-store": "exec:fake"}}},
		{"no typed name", cmdtest.Input{Pos: []string{}}},
	}
	for _, d := range []struct{ name, declared, variable string }{
		{"a directory that declares no store", "", "exec:fake"},
		{"a directory that declares another store", "file", ""},
	} {
		rows := inputs
		if d.declared == "file" {
			rows = append(rows, struct {
				name string
				in   cmdtest.Input
			}{"outside a helper store", cmdtest.Input{}})
		}
		for _, row := range rows {
			t.Run(d.name+", "+row.name, func(t *testing.T) {
				x := newHelperFixture(t, d.declared, d.variable, "id:helper")
				before := x.configBytes()
				ce, ok := errors.AsType[*clierr.Error](x.fromHelper(row.in))
				require.True(t, ok)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Empty(t, x.requests(), "no request")
				assert.Zero(t, x.checks, "no owner check")
				assert.Empty(t, x.helperVerbs(), "the helper is not called")
				assert.Equal(t, string(before), string(x.configBytes()), "config.yaml is as before")
			})
		}
	}
}

// TestFromHelperRecordsTheUserAndStoresNothing asserts that auth login
// --from-helper with a new name, where RANCHER_CLI_CREDENTIAL_STORE chooses
// the helper and config.yaml declares no store, creates the profile with the
// user the server reports for the helper's credential, records the helper as
// the directory's store, makes no store call and never revokes the helper's
// credential. Mutation: let --from-helper call store.
func TestFromHelperRecordsTheUserAndStoresNothing(t *testing.T) {
	x := newHelperFixture(t, "", "exec:fake", "id:helper")
	require.NoError(t, x.fromHelper(cmdtest.Input{}))
	cfg := x.load()
	require.True(t, cfg.HasProfile("prod"))
	assert.Equal(t, "user-alice", cfg.Entry("prod").User.ID)
	assert.Nil(t, cfg.Entry("prod").TokenRef, "no token the CLI created")
	assert.Equal(t, "exec:fake", cfg.CredentialStore, "the helper store is recorded")
	assert.NotContains(t, x.helperVerbs(), "store")
	assert.Contains(t, x.helperVerbs(), "get")
	assert.NotContains(t, x.requests(), http.MethodDelete, "the helper's credential is never revoked")
	assert.Equal(t, "id:helper", cmdtest.HelperCreds(t, x.state)[config.CanonicalServerIdentity(x.srv.URL)+"\nprod"])
}

// TestFromHelperWithAFailedOwnerCheckCreatesNoProfile asserts that a
// --from-helper login whose owner check fails creates no profile and calls
// no store. Mutation: create the profile when the owner check fails.
func TestFromHelperWithAFailedOwnerCheckCreatesNoProfile(t *testing.T) {
	x := newHelperFixture(t, "", "exec:fake", "id:helper")
	x.ownerErr = clierr.New(clierr.CodeAuth, "the server rejected the credential")
	ce, ok := errors.AsType[*clierr.Error](x.fromHelper(cmdtest.Input{}))
	require.True(t, ok)
	assert.Equal(t, clierr.CodeAuth, ce.Code)
	assert.False(t, x.load().HasProfile("prod"))
	assert.NotContains(t, x.helperVerbs(), "store")
}

// TestFromHelperWithNothingInTheHelperFailsWithItsOwnCode asserts that a
// --from-helper login on a helper that holds nothing for the name fails with
// HELPER_HAS_NO_CREDENTIAL (exit 2, not NOT_LOGGED_IN and not the code of a
// helper that cannot store), names the helper and the profile, and the same
// login as the command to run once the helper has one, asks the server
// nothing and stores and records nothing. Mutation: give the refusal
// NOT_LOGGED_IN, or one code for both refusals.
func TestFromHelperWithNothingInTheHelperFailsWithItsOwnCode(t *testing.T) {
	x := newHelperFixture(t, "", "exec:fake", "")
	before := x.configBytes()
	ce, ok := errors.AsType[*clierr.Error](x.fromHelper(cmdtest.Input{}))
	require.True(t, ok)
	assert.Equal(t, clierr.CodeHelperHasNoCredential, ce.Code)
	assert.NotEqual(t, clierr.CodeHelperCannotStore, ce.Code)
	assert.Equal(t, 2, ce.ExitCode())
	require.ErrorContains(t, ce, "credential helper 'rancher-credential-fake' has no credential for profile 'prod'")
	again := clierr.NewCommand(config.LoginWords).Arg("prod").FlagValue("--url", config.CanonicalServerIdentity(x.srv.URL)).Flag("--from-helper")
	require.ErrorContains(t, ce, "once it does, run: "+again.String())
	assert.Zero(t, x.checks)
	assert.NotContains(t, x.helperVerbs(), "store")
	assert.Equal(t, string(before), string(x.configBytes()), "nothing is recorded")
}

// TestFromHelperKeepsAnExistingProfile asserts that --from-helper onto a
// profile that records the same user keeps its user, auth config, CA and
// token reference, advances its cache binding id (cache records made before
// the login miss once) and clears the pause; and that a helper credential of
// another user is refused with AUTH, keeps the profile as it was and is not
// revoked. Mutations: restore the earlier cache binding id; let a login as
// another user renew.
func TestFromHelperKeepsAnExistingProfile(t *testing.T) {
	seed := func(x *helperFixture) config.Server {
		cfg := x.load()
		cfg.CredentialStore = "exec:fake"
		p := config.Server{URL: config.CanonicalServerIdentity(x.srv.URL), Provenance: clierr.ProvenanceDerived,
			User: config.UserByID("user-alice"), AuthConfig: "local",
			CA:       selfSignedFixture(t, "127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour)).pem,
			TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-kept"}, CacheBindingID: "b-1", CacheWritesPaused: config.PauseNoLock}
		cmdtest.SetEntry(cfg, "prod", p)
		require.NoError(t, cfg.Write())
		return p
	}
	t.Run("the same user", func(t *testing.T) {
		x := newHelperFixture(t, "exec:fake", "", "id:helper")
		p := seed(x)
		require.NoError(t, x.fromHelper(cmdtest.Input{}))
		got := x.load().Entry("prod")
		assert.Equal(t, p.User.ID, got.User.ID)
		assert.Equal(t, p.AuthConfig, got.AuthConfig)
		assert.Equal(t, p.CA, got.CA)
		assert.Equal(t, p.TokenRef, got.TokenRef)
		assert.NotEqual(t, "b-1", got.CacheBindingID, "the cache binding id advances")
		assert.False(t, got.Paused())
		assert.NotContains(t, x.helperVerbs(), "store")
	})
	t.Run("another user", func(t *testing.T) {
		x := newHelperFixture(t, "exec:fake", "", "id:helper")
		seed(x)
		before := x.configBytes()
		x.owner = "user-bob"
		ce, ok := errors.AsType[*clierr.Error](x.fromHelper(cmdtest.Input{}))
		require.True(t, ok)
		assert.Equal(t, clierr.CodeAuth, ce.Code)
		assert.Equal(t, string(before), string(x.configBytes()))
		assert.NotContains(t, x.requests(), http.MethodDelete, "a helper's credential is never revoked")
	})
}

// TestAPlainLoginOnAHelperThatCannotStoreIsRefused asserts a plain auth
// login whose credential helper answers store with unsupported: it signs in,
// then is refused with HELPER_CANNOT_STORE (exit 2, decoded from the error;
// not NOT_LOGGED_IN, GENERIC or VALIDATION), the token it created is revoked,
// a new name leaves no profile, and the remedy is the --from-helper login,
// never in the NAME=value form. A --credential-store the login typed is not
// declared afterwards: in a directory that declared no store the remedy sets
// the variable for one login, which then records the helper store; in one
// that declared another store, which no command changes to that helper, the
// remedy is a different --config, prints no command that would name this
// directory, and following it there records the user. Mutations: let a plain login on
// an unsupported helper succeed; give the refusal GENERIC or NOT_LOGGED_IN;
// skip the revoke of the refused login's token; create the profile before
// the refusal; drop the --from-helper command from the remedy; keep the
// declared store after the refusal.
func TestAPlainLoginOnAHelperThatCannotStoreIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, declared, typed string
		// remedy is a text the message holds.
		remedy string
		// elsewhere says the remedy is a different config directory: the
		// message prints no command, which would name this one.
		elsewhere bool
	}{
		{name: "the directory declares the helper", declared: "exec:fake", remedy: "run: "},
		{name: "--credential-store in a directory that declares no store", typed: "exec:fake",
			remedy: "set " + config.EnvCredentialStore + " to 'exec:fake' for one login, which records it in config.yaml"},
		{name: "--credential-store in a directory that declares another store", declared: "file", typed: "exec:fake",
			remedy: "use a --config directory that is new or declares no credential store. This directory declares 'file', and neither --credential-store nor --from-helper changes that. " +
				"In the other directory, set " + config.EnvCredentialStore + " to 'exec:fake' for its first login", elsewhere: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newHelperFixture(t, tc.declared, "", "")
			in := cmdtest.Input{Str: map[string]string{"url": x.srv.URL, "auth-provider": "localProvider"}, Pos: []string{"prod"}}
			if tc.typed != "" {
				in.Str["credential-store"] = tc.typed
			}
			_, err := x.cmd().Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true))
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeHelperCannotStore, ce.Code)
			assert.Equal(t, 2, ce.ExitCode())
			fromHelper := clierr.NewCommand(config.LoginWords).Arg("prod").FlagValue("--url", config.CanonicalServerIdentity(x.srv.URL)).Flag("--from-helper").String()
			assert.Contains(t, ce.Message, tc.remedy)
			if tc.elsewhere {
				assert.NotContains(t, ce.Message, fromHelper, "no command that would name this directory")
				assert.Empty(t, ce.Hint)
			} else {
				assert.Contains(t, ce.Message, fromHelper)
			}
			assert.NotContains(t, ce.Message, config.EnvCredentialStore+"=", "no NAME=value form")
			assert.Equal(t, 0, x.f.TokenCount(), "the token the login created is revoked")
			cfg := x.load()
			assert.False(t, cfg.HasProfile("prod"), "a new name leaves no profile")
			assert.Equal(t, tc.declared, cfg.CredentialStore, "the declared store is as before")

			if tc.typed != "" && tc.declared == "" {
				// The remedy's way of recording the helper store works: the
				// --from-helper login run with the variable records it.
				t.Setenv(config.EnvCredentialStore, tc.typed)
				require.NoError(t, os.WriteFile(x.state, []byte(`{"creds":{"`+config.CanonicalServerIdentity(x.srv.URL)+`\nprod":"id:helper"}}`), 0o600))
				require.NoError(t, x.fromHelper(cmdtest.Input{}))
				t.Setenv(config.EnvCredentialStore, "")
				assert.Equal(t, tc.typed, x.load().CredentialStore, "a later command reads the recorded store")
			}
			if tc.elsewhere {
				// The remedy works: in a different config directory, the
				// --from-helper login run with the variable records the user
				// and the helper store there.
				require.NoError(t, os.WriteFile(x.state, []byte(`{"creds":{"`+config.CanonicalServerIdentity(x.srv.URL)+`\nprod":"id:helper"}}`), 0o600))
				t.Setenv(config.EnvCredentialStore, tc.typed)
				x.dir = t.TempDir()
				require.NoError(t, x.fromHelper(cmdtest.Input{}))
				t.Setenv(config.EnvCredentialStore, "")
				other := x.load()
				assert.Equal(t, "user-alice", other.Entry("prod").User.ID)
				assert.Equal(t, tc.typed, other.CredentialStore, "a later command there reads the recorded store")
			}
		})
	}
}

// TestTheHelperRefusalRepeatsTheTypedCACert asserts the remedy of a login
// refused on a helper that cannot store repeats the --cacert the login was
// given in the --from-helper command, and names none when none was given.
func TestTheHelperRefusalRepeatsTheTypedCACert(t *testing.T) {
	run := loginRun{name: "prod", serverURL: "https://r.ex", typedCA: "/ca/r.pem"}
	ce, ok := errors.AsType[*clierr.Error](helperCannotStoreError(errors.New("unsupported"), run, "exec:fake", "", "exec:fake"))
	require.True(t, ok)
	want := clierr.NewCommand(config.LoginWords).Arg("prod").FlagValue("--url", "https://r.ex").FlagValue("--cacert", "/ca/r.pem").Flag("--from-helper").String()
	assert.Contains(t, ce.Message, want)
	assert.Equal(t, want, ce.Hint)

	run.typedCA = ""
	ce, ok = errors.AsType[*clierr.Error](helperCannotStoreError(errors.New("unsupported"), run, "exec:fake", "", "exec:fake"))
	require.True(t, ok)
	assert.NotContains(t, ce.Message, "--cacert")
}

// TestAPlainLoginOnAHelperThatCannotStoreKeepsAnExistingProfile asserts a
// plain login of an existing profile, refused because its credential helper
// cannot store: the profile keeps its user, auth config, CA and token
// reference, keeps the cache binding id the login advanced (cache records
// made before the login miss once) with the pause cleared, and the token the
// login created is revoked. Mutation: restore the earlier cache binding id in
// the rollback.
func TestAPlainLoginOnAHelperThatCannotStoreKeepsAnExistingProfile(t *testing.T) {
	x := newHelperFixture(t, "exec:fake", "", "")
	cfg := x.load()
	p := config.Server{URL: config.CanonicalServerIdentity(x.srv.URL), Provenance: clierr.ProvenanceDerived,
		User: config.UserByID("user-e2e"), AuthConfig: "local",
		TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-kept"}, CacheBindingID: "b-1"}
	cmdtest.SetEntry(cfg, "prod", p)
	require.NoError(t, cfg.Write())
	in := cmdtest.Input{Str: map[string]string{"auth-provider": "localProvider"}, Pos: []string{"prod"}}
	_, err := x.cmd().Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeHelperCannotStore, ce.Code)
	got := x.load().Entry("prod")
	assert.Equal(t, p.User.ID, got.User.ID)
	assert.Equal(t, p.AuthConfig, got.AuthConfig)
	assert.Equal(t, p.CA, got.CA)
	assert.Equal(t, p.TokenRef, got.TokenRef)
	assert.NotEqual(t, "b-1", got.CacheBindingID, "the advanced cache binding id is kept")
	assert.False(t, got.Paused())
	assert.Equal(t, 0, x.f.TokenCount(), "the token the login created is revoked")
}

// TestARefusedLoginThatTypedAStoreChangeKeepsTheDeclaredStore asserts a
// login of an existing profile whose credential is in the declared file
// store, with --credential-store naming a credential helper that cannot
// store: the change of store is recorded before the credential is stored,
// and the refusal puts back the declared store and the transition id, and
// leaves the profile's credential in the file store. Mutation: keep the
// declared store after the refusal.
func TestARefusedLoginThatTypedAStoreChangeKeepsTheDeclaredStore(t *testing.T) {
	x := newHelperFixture(t, "file", "", "")
	cfg := x.load()
	url := config.CanonicalServerIdentity(x.srv.URL)
	cmdtest.SetEntry(cfg, "prod", config.Server{URL: url, Provenance: clierr.ProvenanceUserSupplied, User: config.UserByID("user-e2e")})
	require.NoError(t, cfg.Write())
	require.NoError(t, config.NewFileStore(x.dir).SetToken(config.ServerRef{Name: "prod", URL: url}, "id:old"))
	in := cmdtest.Input{Str: map[string]string{"auth-provider": "localProvider", "credential-store": "exec:fake"}, Pos: []string{"prod"}}
	_, err := x.cmd().Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeHelperCannotStore, ce.Code)
	after := x.load()
	assert.Equal(t, "file", after.CredentialStore, "the declared store is put back")
	assert.Empty(t, after.CredentialTransitionID, "no change of store is in effect")
	tok, gerr := config.NewFileStore(x.dir).GetToken(config.ServerRef{Name: "prod", URL: url})
	require.NoError(t, gerr)
	assert.Equal(t, "id:old", tok, "the profile's credential stays in the file store")
}

// TestFromHelperWorksInADirectoryWithNoConfig asserts the first run of a
// credential helper that cannot store, as CREDENTIAL_HELPERS.md gives it: in
// a config directory with no config.yaml and no binding stamp file, with
// RANCHER_CLI_CREDENTIAL_STORE choosing the helper, auth login <name> --url
// <url> --from-helper records the profile with the user the server reports
// and the helper store, and calls no store.
func TestFromHelperWorksInADirectoryWithNoConfig(t *testing.T) {
	x := newHelperFixture(t, "", "exec:fake", "id:helper")
	x.dir = t.TempDir()
	_, err := os.Stat(config.FilePath(x.dir))
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, x.fromHelper(cmdtest.Input{}))
	cfg := x.load()
	assert.Equal(t, "user-alice", cfg.Entry("prod").User.ID)
	assert.Equal(t, "exec:fake", cfg.CredentialStore)
	assert.NotContains(t, x.helperVerbs(), "store")
}
