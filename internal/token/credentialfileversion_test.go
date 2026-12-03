package token

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// otherVersionCredential is the token a file of another version holds.
const otherVersionCredential = "stored-credential-of-another-version"

// TestThePluginReadsNoLoginFromACredentialFileOfAnotherVersion asserts that
// in a directory whose config.yaml is version 2, a credentials.yaml another
// version wrote holds no login for the plugin - a --name for a profile, a
// --user-id call with no --name whose candidates include it, and a --name
// that identifies nothing, whose candidate is a plugin login: the call goes
// on to its own sign-in as on a bare install, never sends the credential,
// does not return the refusal, and leaves the file as it was. In a
// directory that declares no store, the check before the cache write meets
// the same file and the record is not written.
func TestThePluginReadsNoLoginFromACredentialFileOfAnotherVersion(t *testing.T) {
	files := []struct {
		name string
		body func(entry string) string
	}{
		{"the flat map an earlier version writes", func(entry string) string { return entry + ": " + otherVersionCredential + "\n" }},
		{"a newer version", func(entry string) string {
			return "version: 3\nprofiles:\n  " + entry + ": " + otherVersionCredential + "\npluginLogins:\n  " + entry + ": " + otherVersionCredential + "\n"
		}},
	}
	rows := []struct {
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
		{"a --name that identifies nothing", false, "exec-login-other", clierr.ProvenanceExecLogin, func(x *pluginFixture) tin { return x.input("c-test", "nothing") }},
	}
	for _, store := range []string{"file", ""} {
		for _, file := range files {
			for _, tc := range rows {
				t.Run("store "+store+", "+file.name+", "+tc.name, func(t *testing.T) {
					var log bearerLog
					x := newPluginFixture(t, tc.reuse, testrancher.Options{RequestHook: log.hook})
					cfg, err := config.Load(config.FilePath(x.dir))
					require.NoError(t, err)
					cfg.CredentialStore = store
					setEntry(cfg, tc.entry, config.Server{URL: x.url, Provenance: tc.prov, User: config.UserByID("user-e2e")})
					require.NoError(t, cfg.Write())
					path := config.CredentialsFilePath(x.dir)
					body := file.body(tc.entry)
					require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
					cfg, err = config.Load(config.FilePath(x.dir))
					require.NoError(t, err)
					s, err := config.NewLazyStore(cfg, x.dir, true)
					require.NoError(t, err)

					res, err := x.command(s).Execute(t.Context(), tc.in(x), localPrompter())
					require.NoError(t, err, "the refusal is not the call's to return")
					assert.NotNil(t, res.Data)
					assert.Equal(t, 1, x.f.LoginCount(), "the call signed in on its own")
					assert.False(t, log.sent(otherVersionCredential), "no request carries the file's credential")
					assert.Equal(t, body, string(readFile(t, path)), "the file of another version is never written")
					if store == "" {
						records, lerr := x.store.ListCachedCreds()
						require.NoError(t, lerr)
						assert.Empty(t, records, "the store check meets the refused file and no record is written")
					}
				})
			}
		}
	}
}

// TestThePluginActsAsOnABareInstallWhenACredentialFileIsOfAnotherVersion
// asserts that with token reuse on in a version 2 config.yaml, a
// credentials.yaml or a credential store change record another version
// wrote makes the call act as on a bare install: it signs in on its own and
// returns the token, keeps no login (the plugin login is not saved), writes
// no cache record, changes no file of the directory and never sends the
// file's credential.
func TestThePluginActsAsOnABareInstallWhenACredentialFileIsOfAnotherVersion(t *testing.T) {
	const changeID = "0123456789abcdef0123456789abcdef"
	files := []struct {
		name string
		// credentials is the credentials.yaml body for entry, "" for no file;
		// change is the change record's body, "" for none.
		credentials func(entry string) string
		change      string
	}{
		{"credentials.yaml in the flat map an earlier version writes", func(entry string) string { return entry + ": " + otherVersionCredential + "\n" }, ""},
		{"credentials.yaml of version 1", func(entry string) string {
			return "version: 1\nprofiles:\n  " + entry + ": " + otherVersionCredential + "\n"
		}, ""},
		{"credentials.yaml of version 3", func(entry string) string {
			return "version: 3\nprofiles:\n  " + entry + ": " + otherVersionCredential + "\npluginLogins:\n  " + entry + ": " + otherVersionCredential + "\n"
		}, ""},
		{"a change record of version 1", func(string) string { return "" }, "version: 1\nid: " + changeID + "\nsteps:\n- kind: pin\n  target: file\n"},
		{"a change record of version 3", func(string) string { return "" }, "version: 3\nid: " + changeID + "\nsteps: []\n"},
	}
	rows := []struct {
		name  string
		entry string
		prov  clierr.Provenance
		call  string
	}{
		{"a --name for a profile", "prod", clierr.ProvenanceDerived, "prod"},
		{"a --name that identifies nothing", "", "", "nothing"},
	}
	for _, store := range []string{"file", ""} {
		for _, file := range files {
			for _, tc := range rows {
				t.Run("store "+store+", "+file.name+", "+tc.name, func(t *testing.T) {
					var log bearerLog
					x := newPluginFixture(t, true, testrancher.Options{RequestHook: log.hook})
					cfg, err := config.Load(config.FilePath(x.dir))
					require.NoError(t, err)
					cfg.CredentialStore = store
					if tc.entry != "" {
						setEntry(cfg, tc.entry, config.Server{URL: x.url, Provenance: tc.prov, User: config.UserByID("user-e2e")})
					}
					if file.change != "" {
						cfg.CredentialTransitionID = changeID
					}
					require.NoError(t, cfg.Write())
					credentials := config.CredentialsFilePath(x.dir)
					if body := file.credentials("prod"); body != "" {
						require.NoError(t, os.WriteFile(credentials, []byte(body), 0o600))
					}
					if file.change != "" {
						require.NoError(t, os.WriteFile(config.TransitionPath(x.dir), []byte(file.change), 0o600))
					}
					before := directoryFiles(t, x.dir)
					cfg, err = config.Load(config.FilePath(x.dir))
					require.NoError(t, err)
					s, err := config.NewLazyStore(cfg, x.dir, true)
					require.NoError(t, err)

					res, err := x.command(s).Execute(t.Context(), x.input("c-test", tc.call), localPrompter())
					require.NoError(t, err, "a file of another version is not the call's to refuse")
					assert.NotEmpty(t, res.Data.(*execCredential).Status.Token, "the call returns the token of its own sign-in")
					assert.Equal(t, 1, x.f.LoginCount(), "the call signed in on its own")
					assert.False(t, log.sent(otherVersionCredential), "no request carries the file's credential")
					assert.Equal(t, before, directoryFiles(t, x.dir), "no file of the directory is written: no login, no cache record")
				})
			}
		}
	}
}

// directoryFiles is every regular file under dir, by its path below dir,
// with its content.
func directoryFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil {
			return rerr
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		out[filepath.ToSlash(rel)] = string(b)
		return nil
	}))
	return out
}

// TestThePluginRefusesACredentialsFileItCannotParse asserts that a --name
// call for a profile, under the declared file store and under a directory
// that declares no store, refuses with VALIDATION in the form of a parse
// error of credentials.yaml when the file's version is not an integer or the
// file has a name under the key of the other kind: no request carries the
// file's credential, and the file is left as it was.
func TestThePluginRefusesACredentialsFileItCannotParse(t *testing.T) {
	files := []struct {
		name, body string
	}{
		{"a version that is not an integer", "version: 2.0\nprofiles:\n  prod: " + otherVersionCredential + "\n"},
		{"a name under the key of the other kind", "version: 2\nprofiles:\n  prod: " + otherVersionCredential + "\n  exec-login-x: " + otherVersionCredential + "\n"},
	}
	for _, store := range []string{"file", ""} {
		for _, file := range files {
			t.Run("store "+store+", "+file.name, func(t *testing.T) {
				var log bearerLog
				x := newPluginFixture(t, false, testrancher.Options{RequestHook: log.hook})
				cfg, err := config.Load(config.FilePath(x.dir))
				require.NoError(t, err)
				cfg.CredentialStore = store
				setEntry(cfg, "prod", config.Server{URL: x.url, Provenance: clierr.ProvenanceDerived, User: config.UserByID("user-e2e")})
				require.NoError(t, cfg.Write())
				path := config.CredentialsFilePath(x.dir)
				require.NoError(t, os.WriteFile(path, []byte(file.body), 0o600))
				cfg, err = config.Load(config.FilePath(x.dir))
				require.NoError(t, err)
				s, err := config.NewLazyStore(cfg, x.dir, true)
				require.NoError(t, err)

				_, err = x.command(s).Execute(t.Context(), x.input("c-test", "prod"), localPrompter())
				require.Error(t, err)
				ce := clierr.From(err)
				assert.Equal(t, clierr.CodeValidation, ce.Code, ce.Message)
				assert.Contains(t, ce.Message, "parsing "+path+": ")
				assert.False(t, log.sent(otherVersionCredential), "no request carries the file's credential")
				assert.Equal(t, file.body, string(readFile(t, path)), "the file is left as it was")
			})
		}
	}
}

// TestThePluginServesItsOwnLoginBesideAChangeRecordOfAnotherVersion asserts
// that with token reuse off in a version 2 config.yaml that names a
// credential store change, a change record another version wrote (no
// version, version 1, version 3 with a body that does not decode) leaves the
// profile login this version stored in use, under the declared file store
// and the keychain - a --name for the profile and a --user-id call with no
// --name whose candidates include it: the call returns no error and no
// CONFIG_VERSION, sends the stored credential, signs nobody in, never opens
// the change record and leaves it as it was. The call is a cache miss: the
// store check before its cache write opens no change record either and lets
// the write through, and the same call run again is served from the record
// it wrote, with no request. With token reuse off the plugin reads no plugin
// login; with it on, the version check before the lookup meets the change
// record (TestThePluginActsAsOnABareInstallWhenACredentialFileIsOfAnotherVersion).
func TestThePluginServesItsOwnLoginBesideAChangeRecordOfAnotherVersion(t *testing.T) {
	const changeID = "0123456789abcdef0123456789abcdef"
	records := []struct{ name, body string }{
		{"no version", "id: " + changeID + "\nsteps:\n- kind: pin\n  target: file\n"},
		{"version 1", "version: 1\nid: " + changeID + "\nsteps:\n- kind: pin\n  target: file\n"},
		{"version 3 with a body that does not decode", "version: 3\nid: " + changeID + "\nsteps: not-a-list\n"},
	}
	rows := []struct {
		name  string
		entry string
		prov  clierr.Provenance
		in    func(x *pluginFixture) tin
	}{
		{"a --name for that profile", "prod", clierr.ProvenanceDerived, func(x *pluginFixture) tin { return x.input("c-test", "prod") }},
		{"a --user-id call with no --name", "prod", clierr.ProvenanceDerived, func(x *pluginFixture) tin {
			return tin{s: map[string]string{"server": x.url, "cluster": "c-test", userIDFlag: "user-e2e", "auth-provider": "local"}}
		}},
	}
	for _, store := range []string{"file", "keychain"} {
		for _, rec := range records {
			for _, tc := range rows {
				t.Run("store "+store+", "+rec.name+", "+tc.name, func(t *testing.T) {
					keyring.MockInit()
					var log bearerLog
					x := newPluginFixture(t, false, testrancher.Options{RequestHook: log.hook})
					login, err := AcquireLoginCredential(t.Context(), x.client(),
						LoginRequest{CAFlag: "--cacert", Server: x.url, AuthProvider: "localProvider", ResponseType: "json"}, 0, localPrompter())
					require.NoError(t, err)
					credential, logins := login.Token, x.f.LoginCount()
					cfg, err := config.Load(config.FilePath(x.dir))
					require.NoError(t, err)
					cfg.CredentialStore = store
					setEntry(cfg, tc.entry, config.Server{URL: x.url, Provenance: tc.prov, User: config.UserByID("user-e2e"), CacheBindingID: "b1"})
					require.NoError(t, cfg.Write())
					stored, _, err := config.OpenResolvedStore(store, x.dir)
					require.NoError(t, err)
					require.NoError(t, stored.SetToken(config.ServerRef{Name: tc.entry, URL: x.url}, credential))

					cfg, err = config.Load(config.FilePath(x.dir))
					require.NoError(t, err)
					cfg.CredentialTransitionID = changeID
					require.NoError(t, cfg.Write())
					require.NoError(t, os.WriteFile(config.TransitionPath(x.dir), []byte(rec.body), 0o600))

					run := func() (runtime.Result, error) {
						loaded, lerr := config.Load(config.FilePath(x.dir))
						require.NoError(t, lerr)
						s, serr := config.NewLazyStore(loaded, x.dir, true)
						require.NoError(t, serr)
						return x.command(s).Execute(t.Context(), tc.in(x), localPrompter())
					}
					ops := map[string]int{}
					restore := config.SetIdentityObserverForTest(func(op string) { ops[op]++ })
					res, err := run()
					restore()
					require.NoError(t, err, "a change record of another version is not the call's to refuse")
					assert.NotEmpty(t, res.Data.(*execCredential).Status.Token)
					assert.True(t, log.sent(credential), "the stored credential is used")
					assert.Equal(t, logins, x.f.LoginCount(), "nobody was asked to sign in")
					assert.Zero(t, ops["manifeststat"], "the change record is never opened, the store check before the cache write included")
					assert.Equal(t, rec.body, string(readFile(t, config.TransitionPath(x.dir))), "the change record is never written")

					requests := log.count()
					res, err = run()
					require.NoError(t, err)
					assert.NotEmpty(t, res.Data.(*execCredential).Status.Token)
					assert.Equal(t, requests, log.count(), "the record the store check let through serves the call again, with no request")
					assert.Equal(t, logins, x.f.LoginCount())
				})
			}
		}
	}
}
