package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// earlierCredential is the token an earlier version's file holds for prod.
const earlierCredential = "prod-id:prod-secret"

// currentProfile is a version 2 config.yaml with the profile prod at url,
// the default profile.
func currentProfile(url, extra string) string {
	return "version: 2\ndefaultProfile: prod\n" + extra + "profiles:\n  prod:\n    url: " + url + "\n    user: {kind: user, id: u-prod}\n"
}

// TestEveryCommandRefusesAConfigFileAnEarlierVersionWroteOverThisVersions
// asserts, for every command of the manifest that loads the directory, that
// a config.yaml with no version beside a credentials.yaml of this version -
// an earlier version wrote over this version's config file - is refused with
// CONFIG_VERSION at exit 15 before any credential read or request, with the
// message that says so: the tokens of the profiles it dropped stay valid on
// the server until they expire, if they have an expiry, and one is revoked in
// the Rancher web UI only when nothing uses it, and the earlier version's
// logout does not know them. Both files are left as they were.
func TestEveryCommandRefusesAConfigFileAnEarlierVersionWroteOverThisVersions(t *testing.T) {
	restoreRawArgv(t)
	v := newVersionEnvironment(t)
	creds := "version: 2\nprofiles:\n  prod: " + earlierCredential + "\n"
	require.NoError(t, os.WriteFile(config.CredentialsFilePath(v.dir), []byte(creds), 0o600))
	body := strings.ReplaceAll(refusedBodies[0].body, "SERVER", v.url)
	v.write(t, body)
	path := config.FilePath(v.dir)
	v.take()
	checked := 0
	for _, c := range versionedCommands(t) {
		got, code, stderr := runVersioned(t, c)
		requests, ops := v.take()
		if c.class == profileSilent || c.class == profileRefused {
			continue
		}
		checked++
		assert.Empty(t, requests, "rancher %v sent a request: %s", c.argv, stderr)
		assert.Empty(t, ops, "rancher %v read a credential: %s", c.argv, stderr)
		if !assert.Equal(t, clierr.CodeConfigVersion, got.Code, "rancher %v: %s", c.argv, stderr) {
			continue
		}
		assert.Equal(t, 15, code)
		if c.json && assert.NotNil(t, got.Details, "rancher %v", c.argv) {
			assertVersionDetails(t, got.Details, path, nil)
		}
		msg := clierr.RemedyOpenersToWord(got.Message)
		assert.Contains(t, msg, "an earlier release of the CLI wrote over this release's config file. ", "rancher %v", c.argv)
		assert.Contains(t, msg, "stay valid on the server until they expire, if they expire", "rancher %v", c.argv)
		assert.Contains(t, msg, "Revoke such a token in the Rancher UI only when nothing uses it", "rancher %v", c.argv)
	}
	assert.Greater(t, checked, 250, "the commands that load the directory")
	assert.Equal(t, body, string(mustReadFile(t, path)))
	assert.Equal(t, creds, string(mustReadFile(t, config.CredentialsFilePath(v.dir))))
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

// TestACredentialFileOfAnotherVersionIsRefusedWithTheRemedyOfItsDirection
// asserts that credentials.yaml and the record of a credential store change,
// each with no version, an earlier version and a newer one, are refused
// through a command that reads them with CONFIG_VERSION at exit 15 - one
// code for every versioned file - with the file, the version found (null
// for none) and the version this build writes in the details, and the
// remedy of their direction. The file is left as it was and no request
// carries a credential.
func TestACredentialFileOfAnotherVersionIsRefusedWithTheRemedyOfItsDirection(t *testing.T) {
	restoreRawArgv(t)
	v := newVersionEnvironment(t)
	const changeID = "0123456789abcdef0123456789abcdef"
	v1Steps := "id: " + changeID + "\nsteps:\n- kind: pin\n  target: file\n"
	files := []struct {
		name     string
		path     func() string
		body     string
		config   string
		command  []string
		found    *int64
		expected int64
	}{
		{"credentials.yaml: the flat map of an earlier version", func() string { return config.CredentialsFilePath(v.dir) },
			"prod: " + earlierCredential + "\n", "", []string{"auth", "status", "-o", "json"}, nil, config.CredentialsVersion},
		{"credentials.yaml: version 1", func() string { return config.CredentialsFilePath(v.dir) },
			"version: 1\nprofiles:\n  prod: " + earlierCredential + "\n", "", []string{"auth", "status", "-o", "json"}, new(int64(1)), config.CredentialsVersion},
		{"credentials.yaml: version 3 whose body does not decode", func() string { return config.CredentialsFilePath(v.dir) },
			"version: 3\nprofiles: [prod]\n", "", []string{"auth", "status", "-o", "json"}, new(int64(3)), config.CredentialsVersion},
		{"credential-transition.yaml: no version", func() string { return config.TransitionPath(v.dir) },
			v1Steps, "credentialTransitionId: " + changeID + "\n", []string{"auth", "logout", "prod", "-o", "json"}, nil, 2},
		{"credential-transition.yaml: version 1", func() string { return config.TransitionPath(v.dir) },
			"version: 1\n" + v1Steps, "credentialTransitionId: " + changeID + "\n", []string{"auth", "logout", "prod", "-o", "json"}, new(int64(1)), 2},
		{"credential-transition.yaml: version 3 whose body does not decode", func() string { return config.TransitionPath(v.dir) },
			"version: 3\nsteps: 7\n", "credentialTransitionId: " + changeID + "\n", []string{"auth", "logout", "prod", "-o", "json"}, new(int64(3)), 2},
	}
	for _, f := range files {
		t.Run(f.name, func(t *testing.T) {
			dir := t.TempDir()
			v.use(t, dir)
			require.NoError(t, os.WriteFile(config.CredentialsFilePath(dir), []byte("version: 2\nprofiles:\n  prod: "+earlierCredential+"\n"), 0o600))
			v.write(t, currentProfile(v.url, f.config))
			path := f.path()
			require.NoError(t, os.WriteFile(path, []byte(f.body), 0o600))
			v.take()
			_, stderr, code := runCaptured(t, mustBuildRoot(t), f.command)
			got := decodeVersionEnvelope(t, stderr)
			require.Equal(t, clierr.CodeConfigVersion, got.Code, "rancher %v: %s", f.command, stderr)
			assert.Equal(t, 15, code)
			require.NotNil(t, got.Details)
			assert.Equal(t, filepath.Join(dir, filepath.Base(path)), path, "the file under the config directory")
			assertVersionDetails(t, got.Details, path, f.found)
			text := strings.ToLower(clierr.RemedyOpenersToWord(got.Message) + " " + got.Hint)
			assert.Contains(t, got.Message, path)
			if f.found != nil && *f.found > f.expected {
				assert.Contains(t, got.Message, "a newer release of the CLI wrote it")
				assert.Contains(t, got.Message, "run the newer release that wrote it")
				for _, word := range noRemovalWords {
					assert.NotContains(t, text, word, "a newer version's file is never removed")
				}
			} else {
				assert.Contains(t, got.Message, "an earlier release of the CLI wrote it")
				assert.Contains(t, text, "auth logout --all")
				assert.Contains(t, got.Message, "remove the directory")
			}
			assert.Equal(t, f.body, string(mustReadFile(t, path)), "the file is left as it was")
			assert.False(t, v.sentBearer(earlierCredential), "no request carries the credential")
		})
	}
}

// TestNoCommandReadsAnEarlierVersionsCredentialFile asserts, for every
// command of the manifest that loads the directory, in a directory whose
// config.yaml is version 2 and whose credentials.yaml is the flat map an
// earlier version writes: no command sends the token that file holds for the
// profile, none rewrites the file, and a command that reads it is refused
// with CONFIG_VERSION naming it.
func TestNoCommandReadsAnEarlierVersionsCredentialFile(t *testing.T) {
	restoreRawArgv(t)
	v := newVersionEnvironment(t)
	creds := "prod: " + earlierCredential + "\n"
	require.NoError(t, os.WriteFile(config.CredentialsFilePath(v.dir), []byte(creds), 0o600))
	v.write(t, currentProfile(v.url, ""))
	refused := 0
	for _, c := range versionedCommands(t) {
		if c.class == profileSilent || c.class == profileRefused {
			continue
		}
		if c.name == "config edit" {
			// It opens an editor on the config file and reads no credential.
			continue
		}
		v.take()
		got, _, stderr := runVersioned(t, c)
		assert.False(t, v.sentBearer(earlierCredential), "rancher %v sent the earlier version's token: %s", c.argv, stderr)
		if got.Code == clierr.CodeConfigVersion {
			refused++
			if c.json && assert.NotNil(t, got.Details, "rancher %v", c.argv) && assert.NotNil(t, got.Details.File, "rancher %v: %s", c.argv, stderr) {
				assertVersionDetails(t, got.Details, config.CredentialsFilePath(v.dir), nil)
			}
		}
		assert.Equal(t, creds, string(mustReadFile(t, config.CredentialsFilePath(v.dir))), "rancher %v rewrote the file", c.argv)
	}
	assert.Greater(t, refused, 100, "the commands that read the profile's credential refuse the file")
}

// unprefixedKeychainGuard is the keychain mock that records a use of an
// account an earlier version computes: one with no kind prefix.
type unprefixedKeychainGuard struct{ used []string }

func (k *unprefixedKeychainGuard) check(user string) {
	if user != "__rancher_cli_probe__" && !strings.HasPrefix(user, "profile:") && !strings.HasPrefix(user, "plugin-login:") {
		k.used = append(k.used, user)
	}
}

func (k *unprefixedKeychainGuard) Set(service, user, password string) error {
	k.check(user)
	return keyring.Set(service, user, password)
}

func (k *unprefixedKeychainGuard) Get(service, user string) (string, error) {
	k.check(user)
	return keyring.Get(service, user)
}

func (k *unprefixedKeychainGuard) Delete(service, user string) error {
	k.check(user)
	return keyring.Delete(service, user)
}

// TestNoCommandOpensAnEarlierVersionsKeychainLogin asserts, for every command
// of the manifest that loads the directory, in a keychain directory whose
// config.yaml is version 2 with the profile prod and which holds the login
// an earlier version wrote for prod - an identity record whose entry is the
// bare name, under the hash of the bare name, and the account of its id and
// the bare name - that no command opens that account, sends its token or
// changes the record; auth logout --all skips the record.
func TestNoCommandOpensAnEarlierVersionsKeychainLogin(t *testing.T) {
	restoreRawArgv(t)
	v := newVersionEnvironment(t)
	t.Setenv(config.EnvCredentialStore, "keychain")
	require.NoError(t, os.Remove(config.CredentialsFilePath(v.dir)))
	v.write(t, currentProfile(v.url, ""))
	const id = "0123456789abcdef0123456789abcdef"
	account := id + ":prod"
	require.NoError(t, keyring.Set("cli.rancher.io", account, earlierCredential))
	record := "version: 1\nentry: prod\nstate: active\nid: " + id + "\nfingerprint: " + strings.Repeat("a", 64) + "\n"
	sum := sha256.Sum256([]byte("prod"))
	// The record is written the way the record writer writes one: on Windows
	// a file written with os.WriteFile into the record directory loses its
	// access to the hardening of the directory that every record write does.
	recordPath, err := config.WriteIdentityRecordFileForTest(v.dir, hex.EncodeToString(sum[:]), []byte(record))
	require.NoError(t, err)
	require.NotEqual(t, config.IdentityRecordPath(v.dir, "prod"), recordPath, "the earlier record is not filed where this build files the profile's")
	guard := &unprefixedKeychainGuard{}
	t.Cleanup(config.SetKeyringBackendForTest(guard))
	ran := 0
	for _, c := range versionedCommands(t) {
		if c.class == profileSilent || c.class == profileRefused || c.name == "config edit" {
			continue
		}
		v.take()
		_, _, stderr := runVersioned(t, c)
		ran++
		assert.Empty(t, guard.used, "rancher %v opened an earlier version's account: %s", c.argv, stderr)
		guard.used = nil
		assert.False(t, v.sentBearer(earlierCredential), "rancher %v sent the earlier version's token", c.argv)
		assert.Equal(t, record, string(mustReadFile(t, recordPath)), "rancher %v changed the earlier record", c.argv)
	}
	assert.Greater(t, ran, 250)
	_, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"auth", "logout", "--all", "-o", "json"})
	assert.Zero(t, code, "the listing skips the earlier record: %s", stderr)
	stored, err := keyring.Get("cli.rancher.io", account)
	require.NoError(t, err)
	assert.Equal(t, earlierCredential, stored)
}

// TestAnEarlierVersionsLoginUnderACredentialHelperIsRefusedBeforeAnyGet
// asserts the order that protects a profile under a credential helper, whose
// slot is the helper's and keyed by the server and the profile's name: an
// earlier version's login under that name rewrites config.yaml without a
// version before it stores its token in the helper, and every command that
// loads the directory then refuses with CONFIG_VERSION before it asks the
// helper for any credential. No request carries either token.
func TestAnEarlierVersionsLoginUnderACredentialHelperIsRefusedBeforeAnyGet(t *testing.T) {
	restoreRawArgv(t)
	helperDir := cmdtest.BuildFakeHelper(t)
	v := newVersionEnvironment(t)
	t.Setenv("PATH", helperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEHELPER_MODE", "ok")
	t.Setenv("FAKEHELPER_STATE", filepath.Join(t.TempDir(), "state.json"))
	verbs := filepath.Join(t.TempDir(), "verbs.log")
	t.Setenv(config.EnvCredentialStore, "")
	require.NoError(t, os.Remove(config.CredentialsFilePath(v.dir)))
	ref := config.ServerRef{Name: "prod", URL: v.url}

	// This version's profile, its token stored through the helper.
	v.write(t, currentProfile(v.url, "credentialStore: exec:fake\n"))
	st, _, err := config.OpenResolvedStore("exec:fake", v.dir)
	require.NoError(t, err)
	require.NoError(t, st.SetToken(ref, "profile-id:profile-secret"))
	// The earlier version's login under the same name: config.yaml first,
	// without a version, then its token into the same helper slot.
	old := "credentialStore: exec:fake\ncurrentServer: prod\nservers:\n  prod:\n    url: " + v.url + "\n    provenance: derived\n"
	v.write(t, old)
	require.NoError(t, st.SetToken(ref, earlierCredential))
	t.Setenv("FAKEHELPER_LOG", verbs)

	checked := 0
	for _, c := range versionedCommands(t) {
		if c.class == profileSilent || c.class == profileRefused {
			continue
		}
		v.take()
		got, code, stderr := runVersioned(t, c)
		checked++
		if assert.Equal(t, clierr.CodeConfigVersion, got.Code, "rancher %v: %s", c.argv, stderr) {
			assert.Equal(t, 15, code)
		}
	}
	assert.Greater(t, checked, 250)
	log, err := os.ReadFile(verbs)
	if err == nil {
		assert.NotContains(t, strings.Fields(string(log)), "get", "no command asked the helper for a credential")
	} else {
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	assert.False(t, v.sentBearer(earlierCredential))
	assert.False(t, v.sentBearer("profile-id:profile-secret"))
	assert.Equal(t, old, string(mustReadFile(t, config.FilePath(v.dir))))
}
