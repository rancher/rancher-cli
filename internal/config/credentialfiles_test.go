package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/testfs"
)

// assertFileVersionRefusal asserts err is the CONFIG_VERSION refusal of the
// credential file at path, which holds the version found (nil for none)
// where this build writes expected: exit 15, the details an agent compares,
// and the remedy of its direction.
func assertFileVersionRefusal(t *testing.T, err error, path string, found *int64, expected int64) {
	t.Helper()
	require.Error(t, err)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%T %v", err, err)
	assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
	assert.Equal(t, 15, ce.ExitCode())
	assert.True(t, IsCredentialFileVersionError(err))
	d := configVersionFields(t, ce)
	assert.Equal(t, path, d["file"])
	require.Contains(t, d, "foundVersion", "present when the file has none")
	if found == nil {
		assert.Nil(t, d["foundVersion"])
	} else {
		assert.InDelta(t, *found, d["foundVersion"], 0)
	}
	assert.InDelta(t, expected, d["expectedVersion"], 0)
	msg := clierr.ExpandRemedies(ce.Message, "")
	assert.Contains(t, msg, path)
	if found != nil && *found > expected {
		assert.Contains(t, msg, "a newer release of the CLI wrote it")
		for _, w := range []string{"remove", "delete", "logout", "log out"} {
			assert.NotContains(t, msg, w)
		}
		return
	}
	assert.Contains(t, msg, "an earlier release of the CLI wrote it")
	assert.Contains(t, msg, "auth logout --all")
	assert.Contains(t, msg, "remove the directory "+clierr.ShellQuote(filepath.Dir(path)))
}

// assertNotIntegerVersion asserts err is the VALIDATION refusal, in the form
// of a parse error, of the file at path whose version is not an integer.
func assertNotIntegerVersion(t *testing.T, err error, path string, expected int) {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%T %v", err, err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.True(t, strings.HasPrefix(ce.Message, "parsing "+path+": "), ce.Message)
	assert.Contains(t, ce.Message, "version must be the integer "+string(rune('0'+expected)))
	assert.False(t, IsCredentialFileVersionError(err))
	for _, w := range []string{"remove", "delete", "logout", "log out"} {
		assert.NotContains(t, ce.Message+ce.Hint, w)
	}
}

// TestCredentialsFileIsJudgedByItsVersionFirst asserts that the file store
// reads credentials.yaml by its version before its body: an earlier version's
// flat map, a file with no version and another integer version are
// CONFIG_VERSION, also when the body does not decode; a version that is not
// an integer is VALIDATION in the form of a parse error; a file that is not
// YAML or not a mapping keeps its decode error; a document that decodes to
// null is the empty file. A refused file is never written: a read, a store
// and a delete each refuse and leave it as it was.
func TestCredentialsFileIsJudgedByItsVersionFirst(t *testing.T) {
	t.Parallel()
	refused := []struct {
		name  string
		body  string
		found *int64
	}{
		{"the flat map an earlier version writes", "prod: tok\nstaging: tok2\n", nil},
		{"a mapping with no version", "profiles:\n  prod: tok\n", nil},
		{"version 1", "version: 1\nprofiles:\n  prod: tok\n", new(int64(1))},
		{"version 3 whose body does not decode", "version: 3\nprofiles: 7\n", new(int64(3))},
		{"version 3 spelled 0x3, with CRLF", "version: 0x3\r\nprofiles:\r\n  prod: tok\r\n", new(int64(3))},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := CredentialsFilePath(dir)
			require.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600))
			f := NewFileStore(dir)
			_, err := f.GetToken(ServerRef{Name: "prod"})
			assertFileVersionRefusal(t, err, path, tc.found, CredentialsVersion)
			assertFileVersionRefusal(t, f.SetToken(ServerRef{Name: "prod"}, "new"), path, tc.found, CredentialsVersion)
			assertFileVersionRefusal(t, f.DeleteToken(ServerRef{Name: "prod"}), path, tc.found, CredentialsVersion)
			assert.Equal(t, tc.body, string(mustRead(t, path)), "a file of another version is never written")
			assert.Empty(t, ReadFileTokenSilent(dir, &Config{}, "prod"), "completion reads no token from it")
		})
	}
	for _, body := range []string{"version: 2.0\nprofiles:\n  prod: tok\n", "version: \"2\"\nprofiles:\n  prod: tok\n", "version:\nprofiles:\n  prod: tok\n"} {
		t.Run("a version that is not an integer: "+strings.SplitN(body, "\n", 2)[0], func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := CredentialsFilePath(dir)
			require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
			_, err := NewFileStore(dir).GetToken(ServerRef{Name: "prod"})
			assertNotIntegerVersion(t, err, path, CredentialsVersion)
			assertNotIntegerVersion(t, NewFileStore(dir).SetToken(ServerRef{Name: "prod"}, "new"), path, CredentialsVersion)
			assert.Equal(t, body, string(mustRead(t, path)))
		})
	}
	for name, body := range map[string]string{"not YAML": "\t: [", "a list": "- prod\n", "a scalar": "prod\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(CredentialsFilePath(dir), []byte(body), 0o600))
			_, err := NewFileStore(dir).GetToken(ServerRef{Name: "prod"})
			require.Error(t, err)
			_, typed := errors.AsType[*clierr.Error](err)
			assert.False(t, typed, "the decode error every earlier build gave, never CONFIG_VERSION: %v", err)
		})
	}
	for name, body := range map[string]string{"no bytes": "", "blank lines": "\n\n", "a comment": "# nothing\n", "null": "null\n"} {
		t.Run("a document that decodes to null: "+name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := CredentialsFilePath(dir)
			require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
			f := NewFileStore(dir)
			_, err := f.GetToken(ServerRef{Name: "prod"})
			require.ErrorIs(t, err, ErrNoToken)
			require.NoError(t, f.SetToken(ServerRef{Name: "prod"}, "tok"))
			dv, err := ReadDocumentVersion(mustRead(t, path))
			require.NoError(t, err)
			assert.Equal(t, int64(CredentialsVersion), dv.Version, "the first write writes this version")
		})
	}
	t.Run("version 2 saved with CRLF", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(CredentialsFilePath(dir), []byte("version: 2\r\nprofiles:\r\n  prod: tok\r\n"), 0o600))
		tok, err := NewFileStore(dir).GetToken(ServerRef{Name: "prod"})
		require.NoError(t, err)
		assert.Equal(t, "tok", tok)
	})
}

// TestTheFileStoreReadsEachNameFromTheSectionOfItsKind asserts that a
// profile's token is read from profiles and a plugin login's from
// pluginLogins, that a write stores each name in the section of its kind, and
// that completion reads profiles only. A file with a name in the other
// section is refused (TestACredentialsFileWithANameInTheOtherSectionIsRefused).
func TestTheFileStoreReadsEachNameFromTheSectionOfItsKind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := CredentialsFilePath(dir)
	require.NoError(t, os.WriteFile(path, []byte("version: 2\nprofiles:\n  prod: p-tok\n"+
		"pluginLogins:\n  exec-login-r.ex: l-tok\n"), 0o600))
	f := NewFileStore(dir)
	for name, want := range map[string]string{"prod": "p-tok", "exec-login-r.ex": "l-tok"} {
		got, err := f.GetToken(ServerRef{Name: name})
		require.NoError(t, err)
		assert.Equal(t, want, got, name)
	}
	_, err := f.GetToken(ServerRef{Name: "staging"})
	require.ErrorIs(t, err, ErrNoToken, "a profile with no token")
	assert.Equal(t, "p-tok", ReadFileTokenSilent(dir, &Config{}, "prod"))
	assert.Empty(t, ReadFileTokenSilent(dir, &Config{}, "exec-login-r.ex"), "completion reads profiles only")

	require.NoError(t, f.SetToken(ServerRef{Name: "staging"}, "s-tok"))
	require.NoError(t, f.SetToken(ServerRef{Name: "exec-login-two.ex"}, "two"))
	var onDisk struct {
		Version      int               `json:"version"`
		Profiles     map[string]string `json:"profiles"`
		PluginLogins map[string]string `json:"pluginLogins"`
	}
	require.NoError(t, yaml.Unmarshal(mustRead(t, path), &onDisk))
	assert.Equal(t, CredentialsVersion, onDisk.Version)
	assert.Equal(t, map[string]string{"prod": "p-tok", "staging": "s-tok"}, onDisk.Profiles)
	assert.Equal(t, map[string]string{"exec-login-r.ex": "l-tok", "exec-login-two.ex": "two"}, onDisk.PluginLogins)
	require.NoError(t, f.DeleteToken(ServerRef{Name: "exec-login-r.ex"}))
	_, err = f.GetToken(ServerRef{Name: "exec-login-r.ex"})
	require.ErrorIs(t, err, ErrNoToken)
}

// TestTodaysFlatReaderCannotReadAVersion2CredentialsFile asserts, with a copy
// of the parse every earlier version makes (a flat map of names to tokens),
// that the file this build writes cannot be read by an earlier version: an
// earlier version reads and writes nothing in it, and no file of both forms
// can be beside each other.
func TestTodaysFlatReaderCannotReadAVersion2CredentialsFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := NewFileStore(dir)
	require.NoError(t, f.SetToken(ServerRef{Name: "prod"}, "p-tok"))
	require.NoError(t, f.SetToken(ServerRef{Name: "exec-login-r.ex"}, "l-tok"))
	var flat map[string]string
	require.Error(t, yaml.Unmarshal(mustRead(t, CredentialsFilePath(dir)), &flat))
}

// TestTheCredentialStoreChangeRecordIsJudgedByItsVersionFirst asserts that
// credential-transition.yaml is read by its version before its body: an
// earlier version's record (version 1, or no version) and a newer one are
// CONFIG_VERSION, also when the body does not decode, with the same code as
// every other versioned file; a version that is not an integer is VALIDATION
// in the form of a parse error. The record is left as it was.
func TestTheCredentialStoreChangeRecordIsJudgedByItsVersionFirst(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	v1 := "id: " + id + "\nsteps:\n- kind: delete\n  entry: prod\n  source: file\n" +
		"  verificationId: " + id + "\n  credentialDigest: " + strings.Repeat("a", 64) + "\n- kind: pin\n  target: keychain\n"
	for _, tc := range []struct {
		name  string
		body  string
		found *int64
	}{
		{"no version", v1, nil},
		{"version 1, as an earlier version writes it", "version: 1\n" + v1, new(int64(1))},
		{"version 3 whose body does not decode", "version: 3\nid: 7\nsteps: none\n", new(int64(3))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := TransitionPath(dir)
			require.NoError(t, os.WriteFile(path, []byte(tc.body), 0o600))
			_, err := readTransition(dir)
			assertFileVersionRefusal(t, err, path, tc.found, transitionVersion)
			_, _, err = LoadTransition(dir, &Config{CredentialTransitionID: id})
			assertFileVersionRefusal(t, err, path, tc.found, transitionVersion)
			_, _, err = LoadTransition(dir, &Config{})
			assertFileVersionRefusal(t, err, path, tc.found, transitionVersion)
			assert.Equal(t, tc.body, string(mustRead(t, path)), "the record is left as it was")
		})
	}
	for _, version := range []string{"version: 2.0", "version: \"2\"", "version:"} {
		t.Run("a version that is not an integer: "+version, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := TransitionPath(dir)
			body := version + "\nid: " + id + "\nsteps:\n- kind: pin\n  target: file\n"
			require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
			_, err := readTransition(dir)
			assertNotIntegerVersion(t, err, path, transitionVersion)
			assert.Equal(t, body, string(mustRead(t, path)))
		})
	}
}

// TestADeleteStepNamesTheKindOfItsEntry asserts that every delete step of
// the record names whether its entry is a profile or a plugin login, as the
// name says: the step a plan builds carries it, and a step with no kind or
// with the other kind is refused on the way in and on the way out.
func TestADeleteStepNamesTheKindOfItsEntry(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	step := func(entry, kind string) transitionStep {
		return transitionStep{Kind: transitionDelete, Entry: entry, EntryKind: kind, Source: backendFile,
			VerificationID: id, CredentialDigest: strings.Repeat("a", 64)}
	}
	assert.Equal(t, stepEntryProfile, stepEntryKind("prod"))
	assert.Equal(t, stepEntryPluginLogin, stepEntryKind("exec-login-r.ex"))
	for name, s := range map[string]transitionStep{
		"a profile":      step("prod", stepEntryProfile),
		"a plugin login": step("exec-login-r.ex", stepEntryPluginLogin),
	} {
		dir := t.TempDir()
		require.NoError(t, writeTransition(dir, transitionManifest{Version: transitionVersion, ID: id, Steps: []transitionStep{s}}), name)
		assert.Contains(t, string(mustRead(t, TransitionPath(dir))), "entryKind: "+s.EntryKind, name)
		m, err := readTransition(dir)
		require.NoError(t, err, name)
		assert.Equal(t, s, m.Steps[0], name)
	}
	for name, s := range map[string]transitionStep{
		"no kind":                        step("prod", ""),
		"a profile named a plugin login": step("prod", stepEntryPluginLogin),
		"a plugin login named a profile": step("exec-login-r.ex", stepEntryProfile),
	} {
		dir := t.TempDir()
		err := writeTransition(dir, transitionManifest{Version: transitionVersion, ID: id, Steps: []transitionStep{s}})
		require.ErrorContains(t, err, "names no kind, or the wrong kind, for its profile or kubectl login", name)
		raw := "version: 2\nid: " + id + "\nsteps:\n- kind: delete\n  entry: " + s.Entry + "\n"
		if s.EntryKind != "" {
			raw += "  entryKind: " + s.EntryKind + "\n"
		}
		raw += "  source: file\n  verificationId: " + id + "\n  credentialDigest: " + strings.Repeat("a", 64) + "\n"
		require.NoError(t, os.WriteFile(TransitionPath(dir), []byte(raw), 0o600))
		_, err = readTransition(dir)
		require.ErrorContains(t, err, "names no kind, or the wrong kind, for its profile or kubectl login", name)
	}
	p := &TransitionPlan{manifest: transitionManifest{Version: transitionVersion, ID: id}}
	require.NoError(t, p.AddOldCopyDelete("exec-login-r.ex", backendFile, "tok", "", ""))
	require.Len(t, p.manifest.Steps, 1)
	assert.Equal(t, stepEntryPluginLogin, p.manifest.Steps[0].EntryKind, "the step a plan builds names the kind")
}

// prefixedOnlyKeychain is the keychain mock that fails the test on any
// account an earlier version computes: one with no kind prefix of a profile
// or a plugin login.
type prefixedOnlyKeychain struct {
	t        *testing.T
	accounts []string
}

func (k *prefixedOnlyKeychain) check(user string) {
	k.accounts = append(k.accounts, user)
	if user != "__rancher_cli_probe__" && !strings.HasPrefix(user, profileKeyPrefix) && !strings.HasPrefix(user, pluginLoginKeyPrefix) {
		k.t.Errorf("the keychain account %q has no kind prefix: an earlier version's account", user)
	}
}

func (k *prefixedOnlyKeychain) Set(service, user, password string) error {
	k.check(user)
	return keyring.Set(service, user, password)
}

func (k *prefixedOnlyKeychain) Get(service, user string) (string, error) {
	k.check(user)
	return keyring.Get(service, user)
}

func (k *prefixedOnlyKeychain) Delete(service, user string) error {
	k.check(user)
	return keyring.Delete(service, user)
}

// earlierVersionKeychainLogin writes the keychain login of entry an earlier
// version writes: an identity record under the hash of the bare name, whose
// entry is the bare name, and the credential under the account of the id and
// the bare name. It returns the record's path and bytes and the account.
func earlierVersionKeychainLogin(t *testing.T, dir, entry, token, version string) (string, []byte, string) {
	t.Helper()
	id, err := newKeychainAccountID()
	require.NoError(t, err)
	data := []byte(version + "entry: " + entry + "\nstate: active\nid: " + id + "\nfingerprint: " + credentialFingerprint(id, token) + "\n")
	path := writeRecordFile(t, dir, keyFileName(entry), data)
	account := id + ":" + entry
	require.NoError(t, keyring.Set(keyringService, account, token))
	return path, data, account
}

// writeRecordFile writes data as the identity record file name in dir with
// the calls the record writer makes: the directory through
// createIdentityRoot and the file through createFileHook, which on Windows
// creates it with an owner-only list of its own. A file written there with
// os.WriteFile carries only the entries its directory passes on, and the
// hardening of the directory that every record write does takes them away.
// It returns the file's path.
func writeRecordFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path, err := WriteIdentityRecordFileForTest(dir, name, data)
	require.NoError(t, err)
	return path
}

// TestAnEarlierVersionsKeychainLoginIsNeverReadForAProfile asserts that a
// keychain login an earlier version wrote under a name - its record under the
// hash of the bare name and its account of the id and the bare name - is
// never a slot a profile of that name reads or writes: this build computes
// only prefixed accounts and records, reads no login for the profile from
// it, stores the profile's own under the prefixed names, leaves the earlier
// login as it was, and its listing of identity records skips the earlier
// record.
func TestAnEarlierVersionsKeychainLoginIsNeverReadForAProfile(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	oldPath, oldData, oldAccount := earlierVersionKeychainLogin(t, dir, "prod", "old-tok", "version: 1\n")
	guard := &prefixedOnlyKeychain{t: t}
	t.Cleanup(SetKeyringBackendForTest(guard))

	store := newPinnedKeyringStore(dir, false)
	ref := ServerRef{Name: "prod", URL: "https://prod.ex"}
	_, err := store.GetToken(ref)
	require.ErrorIs(t, err, ErrNoToken, "the earlier version's login is not the profile's")
	require.NoError(t, store.SetToken(ref, "new-tok"))
	got, err := store.GetToken(ref)
	require.NoError(t, err)
	assert.Equal(t, "new-tok", got)

	rec := recordFor(t, dir, "prod")
	assert.Equal(t, profileKeyPrefix+rec.ID+":prod", rec.Account())
	assert.Contains(t, string(mustRead(t, filepath.Join(identityDirPath(dir), identityFileName("prod")))), "entry: profile:prod")
	assert.NotEqual(t, oldPath, filepath.Join(identityDirPath(dir), identityFileName("prod")))
	assert.Equal(t, oldData, mustRead(t, oldPath), "the earlier record is left as it was")
	stored, err := keyring.Get(keyringService, oldAccount)
	require.NoError(t, err)
	assert.Equal(t, "old-tok", stored, "the earlier account is left as it was")
	assert.NotContains(t, guard.accounts, oldAccount)

	records, err := listIdentityRecords(dir)
	require.NoError(t, err)
	require.Len(t, records, 1, "the earlier record is skipped")
	assert.Equal(t, "prod", records[0].Entry)
	entries, err := IdentityEntries(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"prod"}, entries)
}

// TestAnUnprefixedRecordIsJudgedByItsVersionBeforeItsName asserts the order
// the listing of identity records reads a record whose entry has no kind
// prefix: its version first. One of the version this build reads is not a
// profile's or a plugin login's and is skipped; one with no version or
// another version is the CONFIG_VERSION refusal of the whole listing, named
// by its path alone; neither is read for a profile of that name.
func TestAnUnprefixedRecordIsJudgedByItsVersionBeforeItsName(t *testing.T) {
	keyring.MockInit()
	for _, tc := range []struct {
		name    string
		version string
		found   *int64
		skipped bool
	}{
		{"version 1", "version: 1\n", nil, true},
		{"no version", "", nil, false},
		{"version 2", "version: 2\n", new(int64(2)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path, data, _ := earlierVersionKeychainLogin(t, dir, "prod", "old-tok", tc.version)
			rec, err := readIdentityRecord(dir, "prod")
			require.NoError(t, err)
			assert.Nil(t, rec, "no record of the profile")
			records, err := listIdentityRecords(dir)
			if tc.skipped {
				require.NoError(t, err)
				assert.Empty(t, records)
			} else {
				assertIdentityVersionRefusal(t, err, dir, path, "", tc.found)
				assert.NotContains(t, err.Error(), "profile 'prod'")
			}
			assert.Equal(t, data, mustRead(t, path))
		})
	}
}

// TestAConfigFileWrittenOverBesideACurrentCredentialsFileSaysSo asserts the
// message of a config.yaml with no version beside a credentials.yaml of this
// version: an earlier version wrote over this version's config file, the
// tokens of the profiles it dropped stay valid on the server until they
// expire, if they have an expiry, the earlier version's logout does not know
// them, and one is revoked in the Rancher web UI only when nothing uses it;
// the steps name every setting the old file held, and the message names no
// token list. Any other config.yaml of another version, and one beside an
// earlier version's credentials.yaml, gets the message of its direction.
func TestAConfigFileWrittenOverBesideACurrentCredentialsFileSaysSo(t *testing.T) {
	t.Parallel()
	const overwritten = "an earlier release of the CLI wrote over this release's config file. "
	for _, tc := range []struct {
		name, config, credentials string
		says                      bool
	}{
		{"no version beside version 2", "servers:\n  prod:\n    url: https://prod.ex\n", "version: 2\nprofiles:\n  prod: tok\n", true},
		{"no version beside the flat map", "servers:\n  prod:\n    url: https://prod.ex\n", "prod: tok\n", false},
		{"no version and no credentials file", "servers:\n  prod:\n    url: https://prod.ex\n", "", false},
		{"version 1 beside version 2", "version: 1\n", "version: 2\nprofiles:\n  prod: tok\n", false},
		{"version 3 beside version 2", "version: 3\n", "version: 2\nprofiles:\n  prod: tok\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(FilePath(dir), []byte(tc.config), 0o600))
			if tc.credentials != "" {
				require.NoError(t, os.WriteFile(CredentialsFilePath(dir), []byte(tc.credentials), 0o600))
			}
			_, err := Load(FilePath(dir))
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%T %v", err, err)
			assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
			msg := clierr.ExpandRemedies(ce.Message, "")
			if !tc.says {
				assert.NotContains(t, msg, overwritten)
				return
			}
			d := configVersionFields(t, ce)
			assert.Equal(t, FilePath(dir), d["file"])
			require.Contains(t, d, "foundVersion")
			assert.Nil(t, d["foundVersion"])
			assert.InDelta(t, ConfigVersion, d["expectedVersion"], 0)
			assert.Contains(t, msg, overwritten)
			assert.Contains(t, msg, CredentialsFilePath(dir))
			assert.Contains(t, msg, "auth logout --all")
			assert.Contains(t, msg, "remove the directory "+clierr.ShellQuote(dir))
			assert.Contains(t, msg, overwritten+CredentialsFilePath(dir)+" is still version 2")
			assert.Contains(t, msg, "set the settings the old file had again: readOnly, telemetry, completion, the credential store and token reuse")
			assert.Equal(t, FilePath(dir)+" has no version: "+overwritten+CredentialsFilePath(dir)+" is still version 2. "+
				"This release reads only version "+strconv.Itoa(ConfigVersion)+". The tokens of the profiles that the earlier release dropped"+droppedTokensStayValid+
				"and the earlier release's logout does not know them. "+droppedTokenRevoke+rebuildSteps(dir), msg)
		})
	}
}

// droppedTokensStayValid and droppedTokenRevoke are the words both refusals
// of a config.yaml an earlier version wrote over use for the dropped tokens:
// they stay valid until they expire, and a token can have no expiry; one is
// revoked in the Rancher web UI only when nothing uses it, since kubectl may
// still use some of them and no list tells which. No command of the CLI
// finds or revokes them.
const (
	droppedTokensStayValid = " stay valid on the server until they expire, if they expire, "
	droppedTokenRevoke     = "Revoke such a token in the Rancher UI only when nothing uses it (kubectl, on this machine or another, may still use some of them)"
)

// rebuildSteps is the end of both refusals of a config.yaml an earlier
// version wrote over: the earlier version's logout, then the directory
// removed, a login and the settings the old file held.
func rebuildSteps(dir string) string {
	return "; to use this release, run with the earlier release first: rancher auth logout --all; then remove the directory " + clierr.ShellQuote(dir) +
		", log in again, and set the settings the old file had again: readOnly, telemetry, completion, the credential store and token reuse"
}

// TestAConfigFileWrittenOverInAKeychainDirectorySaysSo asserts the message of
// a config.yaml with no version in a keychain directory whose identity
// records are of this version, after an earlier version's login under a
// profile's name rewrote the file: an earlier version wrote over this
// version's config file, the tokens of the profiles and kubectl logins it
// dropped stay valid on the server until they expire, if they have an expiry,
// and one is revoked in the Rancher web UI only when nothing uses it, the
// earlier version's logout removes neither them nor their keychain entries,
// each of which is named with its account (a pending record's prior account
// too), and the steps that make the directory usable again end the message,
// which names no token list. A keychain directory that holds only an earlier
// version's records gets the message of an earlier version's file. The
// accounts are read as the contained reader reads records: a record that is
// a link to another directory's record is not named, and an identity
// directory others can read names nothing.
func TestAConfigFileWrittenOverInAKeychainDirectorySaysSo(t *testing.T) {
	keyring.MockInit()
	const overwritten = "an earlier release of the CLI wrote over this release's config file. "
	for _, tc := range []struct {
		name                string
		this, pending, link bool
		open                bool
	}{
		{name: "records of this version beside the earlier version's", this: true},
		{name: "a pending record names the account it reverts to", this: true, pending: true},
		{name: "only the earlier version's records"},
		{name: "a record that is a link to another directory's record", this: true, link: true},
		{name: "an identity directory others can read", this: true, open: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, store := keychainDir(t)
			var accounts, foreign []string
			if tc.this {
				require.NoError(t, store.SetToken(ServerRef{Name: "prod", URL: "https://prod.ex"}, "prod-tok"))
				require.NoError(t, store.SetToken(ServerRef{Name: "exec-login-prod.ex", URL: "https://prod.ex"}, "plugin-tok"))
				prod, plugin := recordFor(t, dir, "prod"), recordFor(t, dir, "exec-login-prod.ex")
				require.True(t, strings.HasPrefix(prod.Account(), "profile:"), "the profile's account")
				require.True(t, strings.HasPrefix(plugin.Account(), "plugin-login:"), "the kubectl login's account")
				accounts = []string{prod.Account(), plugin.Account()}
				switch {
				case tc.pending:
					pending := prod
					pending.State = identityPending
					pending.Prior = &identityPrior{ID: prod.ID, Fingerprint: prod.Fingerprint}
					id, err := newKeychainAccountID()
					require.NoError(t, err)
					pending.ID, pending.Fingerprint = id, credentialFingerprint(id, "prod-tok-2")
					require.NoError(t, writeIdentityRecord(dir, pending))
					require.Equal(t, prod.Account(), pending.PriorAccount())
					accounts = append(accounts, pending.Account())
				case tc.link:
					other, otherStore := keychainDir(t)
					require.NoError(t, otherStore.SetToken(ServerRef{Name: "prod", URL: "https://prod.ex"}, "other-tok"))
					foreign = []string{recordFor(t, other, "prod").Account()}
					name := identityFileName("prod")
					own := filepath.Join(identityDirPath(dir), name)
					require.NoError(t, os.Remove(own))
					testfs.Symlink(t, filepath.Join(identityDirPath(other), name), own)
					foreign = append(foreign, prod.Account())
					accounts = []string{plugin.Account()}
				case tc.open:
					foreign = accounts
					accounts = nil
				}
				slices.Sort(accounts)
			}
			_, _, earlier := earlierVersionKeychainLogin(t, dir, "prod", "old-tok", "version: 1\n")
			if tc.link {
				// The earlier version's login writes no record of this version:
				// its file is the hash of the bare name.
				require.NotEqual(t, identityFileName("prod"), keyFileName("prod"))
			}
			if tc.open {
				testfs.RestrictAccess(t, identityDirPath(dir), 0o750)
			}
			require.NoError(t, os.WriteFile(FilePath(dir), []byte("servers:\n  prod:\n    url: https://prod.ex\n"), 0o600))

			_, err := Load(FilePath(dir))
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%T %v", err, err)
			assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
			d := configVersionFields(t, ce)
			assert.Equal(t, FilePath(dir), d["file"])
			require.Contains(t, d, "foundVersion")
			assert.Nil(t, d["foundVersion"])
			msg := clierr.ExpandRemedies(ce.Message, "")
			assert.NotContains(t, msg, earlier, "the earlier version's own account is not this version's")
			for _, account := range foreign {
				assert.NotContains(t, msg, account, "an account the contained reader would not reach")
			}
			assert.Contains(t, msg, "auth logout --all")
			assert.Contains(t, msg, "remove the directory "+clierr.ShellQuote(dir))
			if len(accounts) == 0 {
				assert.NotContains(t, msg, overwritten)
				assert.Contains(t, msg, "an earlier release of the CLI wrote it")
				return
			}
			assert.Contains(t, msg, overwritten+"This release reads only version "+strconv.Itoa(ConfigVersion)+". The identity records in "+identityDirPath(dir)+" are still this release's.")
			assert.Contains(t, msg, "and the earlier release's logout does not remove them or their keychain entries. ")
			assert.Contains(t, msg, ", and delete the "+keyringService+
				" keychain entries whose account names are "+strings.Join(accounts, ", ")+";")
			for _, account := range accounts {
				assert.Equal(t, 1, strings.Count(msg, account), "%s is named once", account)
			}
			assert.Contains(t, msg, "set the settings the old file had again: readOnly, telemetry, completion, the credential store and token reuse")
			assert.Equal(t, FilePath(dir)+" has no version: "+overwritten+"This release reads only version "+strconv.Itoa(ConfigVersion)+". "+
				"The identity records in "+identityDirPath(dir)+" are still this release's. The tokens of the profiles and kubectl logins that the earlier release dropped"+droppedTokensStayValid+
				"and the earlier release's logout does not remove them or their keychain entries. "+droppedTokenRevoke+", "+
				"and delete the "+keyringService+
				" keychain entries whose account names are "+strings.Join(accounts, ", ")+rebuildSteps(dir), msg)
		})
	}
}

// TestTheListingRefusesARecordItsEntrysReaderRefuses asserts that a record at
// a profile's own file name whose key lost the prefix of its kind, or names
// no entry, stops the listing of identity records with VALIDATION, as the
// reader of that profile refuses it: the listing skips only a record an
// earlier version filed under its own key.
func TestTheListingRefusesARecordItsEntrysReaderRefuses(t *testing.T) {
	keyring.MockInit()
	for _, tc := range []struct{ name, entry string }{
		{"entry: prod", "entry: prod\n"},
		{"no entry", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, store := keychainDir(t)
			ref := ServerRef{Name: "prod", URL: "https://prod.ex"}
			require.NoError(t, store.SetToken(ref, "tok"))
			path := filepath.Join(identityDirPath(dir), identityFileName("prod"))
			var kept []string
			for line := range strings.Lines(string(mustRead(t, path))) {
				if !strings.HasPrefix(line, "entry:") {
					kept = append(kept, line)
				}
			}
			body := strings.Join(kept, "") + tc.entry
			require.NoError(t, os.WriteFile(path, []byte(body), 0o600))

			_, rerr := readIdentityRecord(dir, "prod")
			require.ErrorContains(t, rerr, "is a record for another profile or kubectl login")

			_, err := listIdentityRecords(dir)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			require.ErrorContains(t, err, "the identity record "+path+" names a profile or kubectl login it is not the record for")
			assert.True(t, IsCredentialIdentityError(err))
			assert.Equal(t, body, string(mustRead(t, path)), "the record is unchanged")
		})
	}
}
