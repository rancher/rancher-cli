package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// recordedUserOf decodes config.yaml of dir and returns the user the profile
// name records, as written in the file.
func recordedUserOf(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	var doc struct {
		Profiles map[string]struct {
			User       map[string]any `json:"user"`
			AuthConfig string         `json:"authConfig"`
		} `json:"profiles"`
	}
	require.NoError(t, yaml.Unmarshal(b, &doc))
	p, ok := doc.Profiles[name]
	require.True(t, ok, "profile %s is in config.yaml", name)
	return p.User
}

// recordedLoginName is the login name the profile name records in
// config.yaml, and whether the file has one. It asserts auth list-profiles
// reports the same login name, null when the file has none.
func recordedLoginName(t *testing.T, dir, name string) (string, bool) {
	t.Helper()
	v, ok := recordedUserOf(t, dir, name)["name"]
	listed := listedUserOf(t, dir, name)
	if !ok {
		if listed != nil {
			assert.Nil(t, listed["name"], "the list reports no login name")
		}
		return "", false
	}
	s, isString := v.(string)
	require.True(t, isString, "user.name is written as a string, got %T", v)
	require.NotNil(t, listed, "the list reports the user")
	assert.Equal(t, s, listed["name"], "the list reports the recorded login name")
	return s, true
}

// listedUserOf is the user auth list-profiles reports for the profile name,
// decoded from its JSON; nil when the list reports none.
func listedUserOf(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	res, err := NewListProfiles(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{}, ui.Discard())
	require.NoError(t, err)
	raw, err := json.Marshal(res.Data)
	require.NoError(t, err)
	var data struct {
		Profiles []struct {
			Name string         `json:"name"`
			User map[string]any `json:"user"`
		} `json:"profiles"`
	}
	require.NoError(t, json.Unmarshal(raw, &data))
	for _, p := range data.Profiles {
		if p.Name == name {
			return p.User
		}
	}
	require.Failf(t, "not listed", "auth list-profiles does not list the profile %s", name)
	return nil
}

// seedRecordedUser writes the user u on the profile name of dir.
func seedRecordedUser(t *testing.T, dir, name string, u config.User) {
	t.Helper()
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	e := cfg.Entry(name)
	e.User = u
	cmdtest.SetEntry(cfg, name, e)
	require.NoError(t, cfg.Write())
}

// loginNameFixture is a Rancher whose users' login names a test chooses, and
// a directory with the profile prod.
type loginNameFixture struct {
	t     *testing.T
	f     *testrancher.Facade
	dir   string
	store config.CredStore
	cmd   *loginCmd
}

func newLoginNameFixture(t *testing.T, opts testrancher.Options) *loginNameFixture {
	t.Helper()
	if opts.Users == nil {
		opts.Users = []testrancher.User{{Name: "alice", Password: "pw", UserID: "user-alice"}}
	}
	f := testrancher.New(opts)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "prod", srv.URL, "", true)
	return &loginNameFixture{t: t, f: f, dir: dir, store: store, cmd: newPlainLoginCmd(dir, store)}
}

// signIn logs in to prod through the local auth config as user.
func (x *loginNameFixture) signIn(user string) error {
	x.t.Helper()
	_, err := x.cmd.Execute(x.t.Context(), signInInput(), ui.New(&bytes.Buffer{}, newLineReader(user, "pw"), false, true))
	return err
}

// paste logs in to prod with a pasted token whose owner check answers owner.
func (x *loginNameFixture) paste(owner provider.TokenOwner) error {
	x.t.Helper()
	x.cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) { return owner, nil }
	in := cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{"prod"}}
	_, err := x.cmd.Execute(x.t.Context(), in, cmdtest.StdinPrompter("id:secret"))
	return err
}

// extDeletes counts the DELETE requests of ext tokens the server received.
func (x *loginNameFixture) extDeletes() int {
	n := 0
	for _, r := range x.f.DeleteRequests() {
		if r.Kind == "ext" {
			n++
		}
	}
	return n
}

// TestTheLoginRecordsTheLoginNameTheServerReports asserts auth login writes
// user.name on the profile from the answers it already receives: the ext
// token create's spec.userPrincipal.loginName on a sign-in, none for a create
// answer with no principal and for a v3 login token; for a pasted token the
// first non-empty extra.username of the owner check, none when it has only
// empty values or none, and none with --no-verify. A name whose YAML spelling
// is another type round-trips as a string, and a name that is longer than 256
// bytes or holds a character that cannot be shown is not recorded, with no
// warning.
func TestTheLoginRecordsTheLoginNameTheServerReports(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", config.MaxRecordedServerText+1)
	for _, tc := range []struct {
		name  string
		opts  testrancher.Options
		user  string
		login func(x *loginNameFixture) error
		want  string
	}{
		{name: "a sign-in whose ext create answer has a login name", want: "alice",
			login: func(x *loginNameFixture) error { return x.signIn("alice") }},
		{name: "a sign-in whose ext create answer has no principal", opts: testrancher.Options{OmitPrincipalOnCreate: true},
			login: func(x *loginNameFixture) error { return x.signIn("alice") }},
		{name: "a sign-in with a v3 login token", opts: testrancher.Options{Legacy: true},
			login: func(x *loginNameFixture) error { return x.signIn("alice") }},
		{name: "a sign-in whose login name is over 256 bytes",
			opts:  testrancher.Options{Users: []testrancher.User{{Name: long, Password: "pw", UserID: "user-alice"}}},
			login: func(x *loginNameFixture) error { return x.signIn(long) }},
		{name: "a pasted token whose owner check names the login name", want: "alice",
			login: func(x *loginNameFixture) error {
				return x.paste(provider.TokenOwner{UserID: "user-alice", LoginName: "alice"})
			}},
		{name: "a pasted token whose owner check names none",
			login: func(x *loginNameFixture) error { return x.paste(provider.TokenOwner{UserID: "user-alice"}) }},
		{name: "a pasted token whose login name holds a format character",
			login: func(x *loginNameFixture) error {
				return x.paste(provider.TokenOwner{UserID: "user-alice", LoginName: "ali\u200bce"})
			}},
		{name: "a pasted token whose login name holds a newline",
			login: func(x *loginNameFixture) error {
				return x.paste(provider.TokenOwner{UserID: "user-alice", LoginName: "alice\nbob"})
			}},
		{name: "a pasted token stored with --no-verify",
			login: func(x *loginNameFixture) error {
				in := cmdtest.Input{Flag: map[string]bool{"token-stdin": true, "no-verify": true}, Pos: []string{"prod"}}
				_, err := x.cmd.Execute(x.t.Context(), in, cmdtest.StdinPrompter("id:secret"))
				return err
			}},
		{name: "the name null", want: "null",
			login: func(x *loginNameFixture) error {
				return x.paste(provider.TokenOwner{UserID: "user-alice", LoginName: "null"})
			}},
		{name: "the name 123", want: "123",
			login: func(x *loginNameFixture) error {
				return x.paste(provider.TokenOwner{UserID: "user-alice", LoginName: "123"})
			}},
		{name: "the name true", want: "true",
			login: func(x *loginNameFixture) error {
				return x.paste(provider.TokenOwner{UserID: "user-alice", LoginName: "true"})
			}},
		{name: "the name ~", want: "~",
			login: func(x *loginNameFixture) error {
				return x.paste(provider.TokenOwner{UserID: "user-alice", LoginName: "~"})
			}},
		{name: "a name with a leading space", want: " alice",
			login: func(x *loginNameFixture) error {
				return x.paste(provider.TokenOwner{UserID: "user-alice", LoginName: " alice"})
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := newLoginNameFixture(t, tc.opts)
			require.NoError(t, tc.login(x))
			got, ok := recordedLoginName(t, x.dir, "prod")
			if tc.want == "" {
				assert.False(t, ok, "no login name is recorded, got %q", got)
			} else {
				assert.Equal(t, tc.want, got)
			}
			cfg, err := config.Load(config.FilePath(x.dir))
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Entry("prod").User.Name, "the loaded record holds the same name")
		})
	}
}

// TestARenewalByAuthLoginReplacesOrClearsTheLoginName asserts a login of the
// profile's user replaces the recorded login name with the one its answer
// has and clears it when the answer has none or one that cannot be recorded;
// the user id stays. A profile that records the id and no name gains the
// name, and a login refused for another user writes no name.
func TestARenewalByAuthLoginReplacesOrClearsTheLoginName(t *testing.T) {
	t.Parallel()
	recorded := config.User{Kind: config.UserKindUser, ID: "user-alice", Name: "alice"}
	for _, tc := range []struct {
		name   string
		seed   config.User
		owner  provider.TokenOwner
		want   config.User
		refuse bool
	}{
		{name: "another name", seed: recorded, owner: provider.TokenOwner{UserID: "user-alice", LoginName: "alice2"},
			want: config.User{Kind: config.UserKindUser, ID: "user-alice", Name: "alice2"}},
		{name: "no name", seed: recorded, owner: provider.TokenOwner{UserID: "user-alice"},
			want: config.User{Kind: config.UserKindUser, ID: "user-alice"}},
		{name: "a name over 256 bytes", seed: recorded,
			owner: provider.TokenOwner{UserID: "user-alice", LoginName: strings.Repeat("b", config.MaxRecordedServerText+1)},
			want:  config.User{Kind: config.UserKindUser, ID: "user-alice"}},
		{name: "a profile with the id and no name", seed: config.UserByID("user-alice"),
			owner: provider.TokenOwner{UserID: "user-alice", LoginName: "alice"}, want: recorded},
		{name: "another user", seed: recorded, owner: provider.TokenOwner{UserID: "user-bob", LoginName: "bob"},
			want: recorded, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := newLoginNameFixture(t, testrancher.Options{})
			seedRecordedUser(t, x.dir, "prod", tc.seed)
			err := x.paste(tc.owner)
			if tc.refuse {
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "got %v", err)
				assert.Equal(t, clierr.CodeAuth, ce.Code)
			} else {
				require.NoError(t, err)
			}
			cfg, lerr := config.Load(config.FilePath(x.dir))
			require.NoError(t, lerr)
			assert.Equal(t, tc.want, cfg.Entry("prod").User)
		})
	}
}

// TestASignInRenewalReplacesTheLoginName asserts a sign-in of the profile's
// user, whose ext create answer has another login name, replaces the
// recorded one.
func TestASignInRenewalReplacesTheLoginName(t *testing.T) {
	t.Parallel()
	x := newLoginNameFixture(t, testrancher.Options{})
	seedRecordedUser(t, x.dir, "prod", config.User{Kind: config.UserKindUser, ID: "user-alice", Name: "old-name"})
	require.NoError(t, x.signIn("alice"))
	got, _ := recordedLoginName(t, x.dir, "prod")
	assert.Equal(t, "alice", got)
}

// TestFromHelperRecordsTheLoginNameAndNeverClearsIt asserts auth login
// --from-helper writes the login name the owner check answered: a profile
// with no recorded id gains the id and the name (none when the answer has
// none); a profile with the same id gains or replaces the name when the
// answer has one and keeps the recorded name when it has none; a profile
// with another id is refused and no name is written.
func TestFromHelperRecordsTheLoginNameAndNeverClearsIt(t *testing.T) {
	alice := func(name string) config.User {
		return config.User{Kind: config.UserKindUser, ID: "user-alice", Name: name}
	}
	for _, tc := range []struct {
		name      string
		seed      *config.User
		loginName string
		owner     string
		want      config.User
		refuse    bool
	}{
		{name: "a new profile, a name", loginName: "alice", want: alice("alice")},
		{name: "a new profile, no name", want: alice("")},
		{name: "the same id and no name, a name", seed: new(alice("")), loginName: "alice", want: alice("alice")},
		{name: "the same id and a name, another name", seed: new(alice("old")), loginName: "alice", want: alice("alice")},
		{name: "the same id and a name, no name", seed: new(alice("old")), want: alice("old")},
		{name: "the same id and a name, a name that cannot be recorded", seed: new(alice("old")), loginName: "a\nb", want: alice("old")},
		{name: "another id", seed: new(config.User{Kind: config.UserKindUser, ID: "user-bob", Name: "bob"}), loginName: "alice",
			want: config.User{Kind: config.UserKindUser, ID: "user-bob", Name: "bob"}, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newHelperFixture(t, "", "exec:fake", "id:helper")
			x.loginName = tc.loginName
			in := cmdtest.Input{}
			if tc.seed != nil {
				require.NoError(t, x.fromHelper(cmdtest.Input{}))
				seedRecordedUser(t, x.dir, "prod", *tc.seed)
				in = cmdtest.Input{Str: map[string]string{"url": ""}}
			}
			err := x.fromHelper(in)
			if tc.refuse {
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "got %v", err)
				assert.Equal(t, clierr.CodeAuth, ce.Code)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, x.load().Entry("prod").User)
		})
	}
}

// TestALoginWhoseUserIDOrAuthConfigCannotBeRecordedIsRefused asserts auth
// login refuses, with VALIDATION and before anything is stored, a sign-in
// whose user id or auth config is longer than 256 bytes or holds a
// character that cannot be shown: the message names the field and shows the
// value cut at a whole character, at most 64 bytes, with escapes, and its
// length; the hint says to report it to the administrator of the Rancher
// server; the token
// the login created is revoked and the profile is as before.
func TestALoginWhoseUserIDOrAuthConfigCannotBeRecordedIsRefused(t *testing.T) {
	t.Parallel()
	longID := "user-" + strings.Repeat("\u00e9", 200)
	for _, tc := range []struct {
		name, field, value string
		opts               testrancher.Options
	}{
		{name: "a user id over 256 bytes", field: "user id", value: longID,
			opts: testrancher.Options{Users: []testrancher.User{{Name: "alice", Password: "pw", UserID: longID}}}},
		{name: "a user id with a direction override", field: "user id", value: "user-\u202ealice",
			opts: testrancher.Options{Users: []testrancher.User{{Name: "alice", Password: "pw", UserID: "user-\u202ealice"}}}},
		{name: "an auth config over 256 bytes", field: "auth config", value: strings.Repeat("c", 300),
			opts: testrancher.Options{PrincipalAuthConfig: strings.Repeat("c", 300)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := newLoginNameFixture(t, tc.opts)
			before, err := os.ReadFile(config.FilePath(x.dir))
			require.NoError(t, err)
			deletes := x.extDeletes()
			ce, ok := errors.AsType[*clierr.Error](x.signIn("alice"))
			require.True(t, ok)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			shown := tc.value
			if len(shown) > 64 {
				shown = shown[:64]
				for !utf8.ValidString(shown) {
					shown = shown[:len(shown)-1]
				}
			}
			require.ErrorContains(t, ce, "the server returned "+map[string]string{"user id": "a ", "auth config": "an "}[tc.field]+tc.field+" that config.yaml cannot record: "+clierr.IDText(shown)+" ("+strconv.Itoa(len(tc.value))+" bytes")
			if len(tc.value) > 64 {
				require.ErrorContains(t, ce, ", the first "+strconv.Itoa(len(shown))+" bytes shown); nothing was stored")
			}
			assert.LessOrEqual(t, len(shown), 64)
			assert.Equal(t, "the "+tc.field+" is longer than 256 bytes or has a character that cannot be shown; report it to the administrator of the Rancher server", ce.Hint)
			assert.Equal(t, deletes+1, x.extDeletes(), "the token the login created is revoked")
			after, err := os.ReadFile(config.FilePath(x.dir))
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), "nothing was stored")
		})
	}
}

// TestFromHelperRefusesAUserIDThatCannotBeRecorded asserts auth login
// --from-helper refuses an owner whose user id cannot be recorded with
// VALIDATION, and records nothing.
func TestFromHelperRefusesAUserIDThatCannotBeRecorded(t *testing.T) {
	x := newHelperFixture(t, "", "exec:fake", "id:helper")
	x.owner = "user-\u2028alice"
	before := x.configBytes()
	ce, ok := errors.AsType[*clierr.Error](x.fromHelper(cmdtest.Input{}))
	require.True(t, ok)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	require.ErrorContains(t, ce, "the server returned a user id that config.yaml cannot record: "+clierr.IDText(x.owner))
	assert.Equal(t, string(before), string(x.configBytes()), "nothing was recorded")
}

// TestAFailedLoginKeepsTheRecordedUserAndAuthConfig asserts a login of the
// profile's user whose credential cannot be saved leaves the user id, the
// login name and the auth config in config.yaml as they were.
func TestAFailedLoginKeepsTheRecordedUserAndAuthConfig(t *testing.T) {
	t.Parallel()
	x := newLoginNameFixture(t, testrancher.Options{})
	require.NoError(t, x.signIn("alice"))
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	before := cfg.Entry("prod")
	require.Equal(t, "alice", before.User.Name)
	require.NotEmpty(t, before.AuthConfig)
	failing := &loginCmd{dir: x.dir, newStore: func(string, string) (config.CredStore, string, error) {
		return cmdtest.SetErrStore{CredStore: x.store, SetErr: errors.New("keychain refused")}, "", nil
	}, verify: func(context.Context, config.Effective) (provider.TokenOwner, error) {
		return provider.TokenOwner{UserID: "user-alice", LoginName: "another-name"}, nil
	}}
	in := cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{"prod"}}
	_, err = failing.Execute(t.Context(), in, cmdtest.StdinPrompter("id:secret"))
	require.Error(t, err)
	cfg, err = config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	assert.Equal(t, before.User, cfg.Entry("prod").User)
	assert.Equal(t, before.AuthConfig, cfg.Entry("prod").AuthConfig)
}

// TestALoginUndoneAfterTheEntryWriteKeepsTheRecordedUserAndAuthConfig
// asserts that a login of the profile's user that wrote the profile and was
// then undone leaves the user id, the login name and the auth config in
// config.yaml as they were: a credential helper that refuses to store the
// token, and a store write that fails while the revoke of the token the
// login created fails too. The recorded login name differs from the one the
// server reports, which the login wrote before it was undone.
func TestALoginUndoneAfterTheEntryWriteKeepsTheRecordedUserAndAuthConfig(t *testing.T) {
	t.Run("a credential helper that refuses to store", func(t *testing.T) {
		x := newHelperFixture(t, "exec:fake", "", "")
		in := cmdtest.Input{Str: map[string]string{"url": x.srv.URL, "auth-provider": "localProvider"}, Pos: []string{"prod"}}
		signIn := func() error {
			_, err := x.cmd().Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true))
			return err
		}
		t.Setenv("FAKEHELPER_MODE", "ok")
		require.NoError(t, signIn())
		before := x.load().Entry("prod")
		require.NotEmpty(t, before.User.ID)
		require.NotEmpty(t, before.User.Name)
		require.NotEmpty(t, before.AuthConfig)
		seedRecordedUser(t, x.dir, "prod", config.User{Kind: before.User.Kind, ID: before.User.ID, Name: "old-name"})
		want := x.load().Entry("prod")

		t.Setenv("FAKEHELPER_MODE", "unsupported")
		ce, ok := errors.AsType[*clierr.Error](signIn())
		require.True(t, ok)
		assert.Equal(t, clierr.CodeHelperCannotStore, ce.Code)
		after := x.load().Entry("prod")
		assert.Equal(t, want.User, after.User)
		assert.Equal(t, want.AuthConfig, after.AuthConfig)
		assert.Equal(t, "old-name", recordedUserOf(t, x.dir, "prod")["name"], "the decoded file keeps the login name")
	})
	t.Run("a failed store write whose revoke fails", func(t *testing.T) {
		f := testrancher.New(testrancher.Options{Users: []testrancher.User{{Name: "alice", Password: "pw", UserID: "user-alice"}}})
		var mu sync.Mutex
		failRevoke, revokes := false, 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			fail := failRevoke && r.Method == http.MethodDelete
			if fail {
				revokes++
			}
			mu.Unlock()
			if fail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		dir, store := cmdtest.FilePolicyDir(t)
		seedServer(t, dir, "prod", srv.URL, "", true)
		_, err := newPlainLoginCmd(dir, store).Execute(t.Context(), signInInput(), ui.New(&bytes.Buffer{}, newLineReader("alice", "pw"), false, true))
		require.NoError(t, err)
		cfg, err := config.Load(config.FilePath(dir))
		require.NoError(t, err)
		before := cfg.Entry("prod")
		require.Equal(t, "alice", before.User.Name)
		require.NotEmpty(t, before.AuthConfig)
		seedRecordedUser(t, dir, "prod", config.User{Kind: before.User.Kind, ID: before.User.ID, Name: "old-name"})

		mu.Lock()
		failRevoke = true
		mu.Unlock()
		failing := &loginCmd{dir: dir, newStore: func(string, string) (config.CredStore, string, error) {
			return cmdtest.SetErrStore{CredStore: store, SetErr: errors.New("keychain refused")}, "", nil
		}}
		_, err = failing.Execute(t.Context(), signInInput(), ui.New(&bytes.Buffer{}, newLineReader("alice", "pw"), false, true))
		require.Error(t, err)
		mu.Lock()
		assert.Positive(t, revokes, "the login tried to revoke the token it created")
		mu.Unlock()
		cfg, err = config.Load(config.FilePath(dir))
		require.NoError(t, err)
		assert.Equal(t, config.User{Kind: before.User.Kind, ID: before.User.ID, Name: "old-name"}, cfg.Entry("prod").User)
		assert.Equal(t, before.AuthConfig, cfg.Entry("prod").AuthConfig)
	})
}

// TestAuthStatusOnACredentialHelperFailsForAnotherUser asserts auth status
// of a profile on a credential helper reports the user the profile records,
// with the helper as the credential's source, and registers the install id
// request; when the helper's credential is another user's it fails with
// AUTH, registers no install id request, and gives the same remedies for a
// helper that stores credentials and for one that cannot: a login of the
// profile as the recorded user, for a helper that stores credentials; making
// the helper return the recorded user's credential; making the helper return
// the other user's credential for a new name, then a --from-helper login under
// it, which fails with HELPER_HAS_NO_CREDENTIAL before the helper has one and
// records the other user after. The login the first remedy names works on
// the helper that stores credentials and is refused by the other one, which
// is why the remedy names that case.
func TestAuthStatusOnACredentialHelperFailsForAnotherUser(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		loginCode  string
	}{
		{name: "a credential helper that stores credentials", mode: "ok"},
		{name: "a credential helper that cannot store credentials", mode: "unsupported", loginCode: clierr.CodeHelperCannotStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newHelperFixture(t, "", "exec:fake", "id:helper")
			t.Setenv("FAKEHELPER_MODE", tc.mode)
			x.loginName = "alice"
			require.NoError(t, x.fromHelper(cmdtest.Input{}))
			store, _, err := config.OpenResolvedStore("exec:fake", x.dir)
			require.NoError(t, err)
			answer := "user-alice"
			cmd := &authCheckCmd{dir: x.dir, store: store, selection: config.NewArgumentSelection("prod"), preflight: alwaysOKPreflight, rancherVersion: alwaysOKVersion,
				identity: func(context.Context, config.Effective) (string, error) { return answer, nil }}
			httpx.ClearRecords()
			t.Cleanup(httpx.ClearRecords)
			res, err := cmd.Execute(t.Context(), cmdtest.Input{}, ui.Discard())
			require.NoError(t, err)
			data := res.Data.(map[string]any)
			cred := data["credential"].(config.CredentialReport)
			assert.Equal(t, config.CredentialHelper, cred.Source)
			require.NotNil(t, cred.Helper)
			assert.Contains(t, res.Text, "\nCREDENTIAL STORE\n  credential: helper "+*cred.Helper+" (provenance userSupplied)\n")
			assert.Equal(t, &config.UserReport{Kind: config.UserKindUser, ID: "user-alice", Name: new("alice")}, data["user"])
			_, registered := httpx.RegisteredInstallIDFetcher()
			assert.True(t, registered, "a check that passes registers the install id request")

			httpx.ClearRecords()
			answer = "user-bob"
			_, err = cmd.Execute(t.Context(), cmdtest.Input{}, ui.Discard())
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			_, registered = httpx.RegisteredInstallIDFetcher()
			assert.False(t, registered, "a check that fails for another user registers no install id request")
			msg := clierr.ExpandRemedies(ce.Message, "")
			assert.True(t, strings.HasPrefix(msg, "profile 'prod' records Rancher user user-alice, but the server reports that the credential belongs to Rancher user user-bob; "+
				"a profile is for one user; the credential comes from the credential helper; <new-name> stands for a name of your choice; "), msg)
			assert.Contains(t, msg, "; if the credential helper stores credentials, log in to the profile again as its recorded user: rancher auth login 'prod'; ")
			assert.Contains(t, msg, "; or make the credential helper return the credential of Rancher user user-alice and check the profile again; ")
			assert.Contains(t, msg, "; or, to keep both users, make the credential helper return the other user's credential for <new-name>, then record that user under it: rancher auth login <new-name> --url ")
			assert.True(t, strings.HasSuffix(msg, " --from-helper"), msg)
			assert.NotContains(t, msg, "sign in")
			assert.Equal(t, UserMismatchDetails{RecordedUserID: "user-alice", ServerUserID: "user-bob"}, ce.Details)

			err = x.fromHelper(cmdtest.Input{Pos: []string{"work"}})
			ce, ok = errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeHelperHasNoCredential, ce.Code, "the third remedy fails while the helper has no credential for the new name")
			assert.False(t, x.load().HasProfile("work"))
			identity := config.CanonicalServerIdentity(x.srv.URL)
			require.NoError(t, os.WriteFile(x.state, []byte(`{"creds":{"`+identity+`\nprod":"id:helper","`+identity+`\nwork":"id:other"}}`), 0o600))
			x.owner, x.loginName = "user-bob", "bob"
			require.NoError(t, x.fromHelper(cmdtest.Input{Pos: []string{"work"}}), "the third remedy records the other user once the helper returns the credential for the new name")
			cfg := x.load()
			assert.Equal(t, "user-bob", cfg.Entry("work").User.ID)
			assert.Equal(t, "user-alice", cfg.Entry("prod").User.ID, "the profile of the recorded user is unchanged")
			x.owner, x.loginName = "user-alice", "alice"

			in := cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{"prod"}}
			_, err = x.cmd().Execute(t.Context(), in, cmdtest.StdinPrompter("id:secret"))
			if tc.loginCode == "" {
				require.NoError(t, err, "a login of the profile as its recorded user stores on a helper that stores credentials")
				return
			}
			ce, ok = errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, tc.loginCode, ce.Code, "a helper that cannot store refuses the login the first remedy names")
		})
	}
}
