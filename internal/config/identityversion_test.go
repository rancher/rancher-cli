package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/yamlwrite"
)

// recordWithVersion is a valid record of entry for token in the form this
// build writes, with its version line replaced by version ("" drops it).
func recordWithVersion(t *testing.T, entry, token, version string) (identityRecord, []byte) {
	t.Helper()
	rec := activeRecord(t, entry, token)
	onDisk := rec
	onDisk.Entry = credentialKey(entry)
	data, err := yamlwrite.Marshal(onDisk)
	require.NoError(t, err)
	text := string(data)
	require.Equal(t, 1, strings.Count(text, "version: 1\n"), text)
	if version != "" {
		version += "\n"
	}
	return rec, []byte(strings.Replace(text, "version: 1\n", version, 1))
}

// placeRecord writes data as entry's identity record and returns its path.
func placeRecord(t *testing.T, dir, entry string, data []byte) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(identityDirPath(dir), identityDirPerm))
	path := filepath.Join(identityDirPath(dir), identityFileName(entry))
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

// assertIdentityVersionRefusal asserts err is the CONFIG_VERSION refusal of
// the record at path for a profile or kubectl login named entry: exit 15,
// the details an agent compares, the entry named in the message, and the
// remedy of its direction, never the delete-the-file text of a broken
// record.
func assertIdentityVersionRefusal(t *testing.T, err error, dir, path, entry string, found *int64) {
	t.Helper()
	require.Error(t, err)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%T %v", err, err)
	assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
	assert.Equal(t, 15, ce.ExitCode())
	assert.True(t, IsIdentityRecordVersionError(err))
	assert.True(t, IsCredentialIdentityError(err), "a refusal of the identity layer")
	d := configVersionFields(t, ce)
	assert.Equal(t, path, d["file"])
	assert.Contains(t, d, "foundVersion", "present when the record has none")
	if found == nil {
		assert.Nil(t, d["foundVersion"])
	} else {
		assert.InDelta(t, *found, d["foundVersion"], 0)
	}
	assert.InDelta(t, identityVersion, d["expectedVersion"], 0)
	msg := clierr.ExpandRemedies(ce.Message, "")
	if entry != "" {
		kind := "profile"
		if IsExecLoginEntryName(entry) {
			kind = "kubectl login"
		}
		assert.Contains(t, msg, "the identity record of "+kind+" "+clierr.ShellQuote(entry)+" ("+path+")")
	}
	assert.NotContains(t, msg, "delete the file")
	assert.NotContains(t, ce.Hint, "delete the file")
	if found != nil && *found > identityVersion {
		assert.Contains(t, msg, "a newer release of the CLI wrote it")
		assert.Contains(t, msg, "run the newer release that wrote it")
		for _, word := range []string{"remove", "delete", "logout"} {
			assert.NotContains(t, msg, word, "a newer version's record is never removed or logged out of")
			assert.NotContains(t, ce.Hint, word)
		}
		return
	}
	assert.Contains(t, msg, "an earlier release of the CLI wrote it")
	assert.Contains(t, msg, "rancher auth logout --all")
	assert.Contains(t, msg, "then remove the directory "+clierr.ShellQuote(dir))
}

// TestAnIdentityRecordOfAnotherVersionIsConfigVersion asserts that both
// readers of an identity record that can meet another version, the read of
// one entry's record and the listing of every record, refuse a record with
// no version (the earlier side), an earlier version and a newer one with
// CONFIG_VERSION, judged before the body: a newer record whose body does not
// decode is refused the same way. The record is left as it was.
func TestAnIdentityRecordOfAnotherVersionIsConfigVersion(t *testing.T) {
	t.Parallel()
	body := "entry: profile:prod\nstate: [not, a, state]\nprior: 7\n"
	for _, tc := range []struct {
		name  string
		bytes func(t *testing.T) []byte
		found *int64
	}{
		{name: "no version", found: nil, bytes: func(t *testing.T) []byte { t.Helper(); _, b := recordWithVersion(t, "prod", "tok", ""); return b }},
		{name: "version 0", found: new(int64(0)), bytes: func(t *testing.T) []byte {
			t.Helper()
			_, b := recordWithVersion(t, "prod", "tok", "version: 0")
			return b
		}},
		{name: "version 2", found: new(int64(2)), bytes: func(t *testing.T) []byte {
			t.Helper()
			_, b := recordWithVersion(t, "prod", "tok", "version: 2")
			return b
		}},
		{name: "version 2 whose body does not decode", found: new(int64(2)), bytes: func(*testing.T) []byte { return []byte("version: 2\n" + body) }},
		{name: "version 7 spelled 0x7, with a CRLF body that does not decode", found: new(int64(7)), bytes: func(*testing.T) []byte {
			return []byte(strings.ReplaceAll("version: 0x7\n"+body, "\n", "\r\n"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := tc.bytes(t)
			for reader, read := range map[string]func(dir string) error{
				"the read": func(dir string) error { _, err := readIdentityRecord(dir, "prod"); return err },
				"the list": func(dir string) error { _, err := listIdentityRecords(dir); return err },
			} {
				dir := t.TempDir()
				path := placeRecord(t, dir, "prod", data)
				err := read(dir)
				t.Log(reader)
				assertIdentityVersionRefusal(t, err, dir, path, "prod", tc.found)
				assert.Equal(t, data, mustRead(t, path), "%s: the record is left as it was", reader)
			}
		})
	}
}

// TestTheRefusalOfAKubectlLoginsRecordNamesTheKubectlLogin asserts the
// message names a plugin login's record by the word users read, and that a
// listed record whose entry cannot be read is named by its file alone.
func TestTheRefusalOfAKubectlLoginsRecordNamesTheKubectlLogin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, data := recordWithVersion(t, "exec-login-r.ex", "tok", "version: 3")
	path := placeRecord(t, dir, "exec-login-r.ex", data)
	_, err := readIdentityRecord(dir, "exec-login-r.ex")
	assertIdentityVersionRefusal(t, err, dir, path, "exec-login-r.ex", new(int64(3)))

	other := t.TempDir()
	path = placeRecord(t, other, "prod", []byte("version: 3\nentry: [prod]\n"))
	_, err = listIdentityRecords(other)
	assertIdentityVersionRefusal(t, err, other, path, "", new(int64(3)))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(ce.Message, "the identity record "+path+" is version 3"), ce.Message)
}

// TestAnIdentityRecordWhoseVersionCannotBeReadIsValidation asserts that a
// record whose version is present and not an integer, or whose bytes are
// not a YAML mapping, is the VALIDATION refusal of a broken record through
// both readers, never CONFIG_VERSION.
func TestAnIdentityRecordWhoseVersionCannotBeReadIsValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, version, read, list string
		whole                     []byte
	}{
		{name: "version 1.0", version: "version: 1.0", read: "carrying a version that is not an integer", list: "has a version that is not an integer"},
		{name: `version "1"`, version: `version: "1"`, read: "carrying a version that is not an integer", list: "has a version that is not an integer"},
		{name: "version with no value", version: "version:", read: "carrying a version that is not an integer", list: "has a version that is not an integer"},
		{name: "version 08", version: "version: 08", read: "carrying a version that is not an integer", list: "has a version that is not an integer"},
		{name: "a list document", whole: []byte("- version: 1\n"), read: "unreadable", list: "does not parse"},
		{name: "a null document", whole: []byte("# nothing\n"), read: "unreadable", list: "does not parse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := tc.whole
			if data == nil {
				_, data = recordWithVersion(t, "prod", "tok", tc.version)
			}
			dir := t.TempDir()
			path := placeRecord(t, dir, "prod", data)

			_, err := readIdentityRecord(dir, "prod")
			require.ErrorContains(t, err, tc.read)
			require.ErrorContains(t, err, "log in again")
			_, lerr := listIdentityRecords(dir)
			require.ErrorContains(t, lerr, tc.list)
			for _, e := range []error{err, lerr} {
				ce, ok := errors.AsType[*clierr.Error](e)
				require.True(t, ok)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.False(t, IsIdentityRecordVersionError(e))
				assert.True(t, IsCredentialIdentityError(e))
			}
			assert.Equal(t, data, mustRead(t, path))
		})
	}
}

// TestCheckIdentityRecordVersionRefusesOnlyAnotherVersion asserts the check
// a command runs before it signs in, revokes or deletes: the refusal of a
// record another version wrote, and nil for no record, a record of this
// version and a broken record, whose refusal the read that needs it gives.
func TestCheckIdentityRecordVersionRefusesOnlyAnotherVersion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, CheckIdentityRecordVersion(dir, "prod"), "no record")
	require.NoError(t, writeIdentityRecord(dir, activeRecord(t, "prod", "tok")))
	require.NoError(t, CheckIdentityRecordVersion(dir, "prod"), "a record of this version")
	placeRecord(t, dir, "broken", []byte(""))
	require.NoError(t, CheckIdentityRecordVersion(dir, "broken"), "an empty record")
	_, data := recordWithVersion(t, "newer", "tok", "version: 2")
	path := placeRecord(t, dir, "newer", data)
	assertIdentityVersionRefusal(t, CheckIdentityRecordVersion(dir, "newer"), dir, path, "newer", new(int64(2)))
}

// keychainLoginOfAnotherVersion stores token for entry in dir's keychain as
// a login does, then rewrites the version of its identity record. It
// returns the record's path, its bytes and the account it names.
func keychainLoginOfAnotherVersion(t *testing.T, dir, entry, token, version string) (string, []byte, string) {
	t.Helper()
	store := newPinnedKeyringStore(dir, false)
	require.NoError(t, store.SetToken(ServerRef{Name: entry, URL: "https://" + entry + ".ex"}, token))
	rec := recordFor(t, dir, entry)
	path := filepath.Join(identityDirPath(dir), identityFileName(entry))
	text := string(mustRead(t, path))
	require.Equal(t, 1, strings.Count(text, "version: 1\n"))
	data := []byte(strings.Replace(text, "version: 1\n", version+"\n", 1))
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path, data, rec.Account()
}

// assertKeychainUnchanged asserts the record holds data and the account
// still holds token.
func assertKeychainUnchanged(t *testing.T, path string, data []byte, account, token string) {
	t.Helper()
	assert.Equal(t, data, mustRead(t, path), "the record is left as it was")
	got, err := keyring.Get(keyringService, account)
	require.NoError(t, err, "the keychain account is left as it was")
	assert.Equal(t, token, got)
}

// TestTheKeychainRefusesAnEntryWhoseRecordAnotherVersionWrote asserts every
// keychain path that reads the record refuses with CONFIG_VERSION and
// leaves the record and its account as they were: the credential read, the
// erase of a logout, and a login's write over the record. A read of another
// entry's credential runs.
func TestTheKeychainRefusesAnEntryWhoseRecordAnotherVersionWrote(t *testing.T) {
	keyring.MockInit()
	for _, version := range []string{"version: 2", ""} {
		t.Run("record "+version, func(t *testing.T) {
			dir := t.TempDir()
			found := new(int64(2))
			if version == "" {
				found = nil
			}
			path, data, account := keychainLoginOfAnotherVersion(t, dir, "prod", "prod-tok", version)
			store := newPinnedKeyringStore(dir, false)
			require.NoError(t, store.SetToken(ServerRef{Name: "staging", URL: "https://staging.ex"}, "staging-tok"))
			ref := ServerRef{Name: "prod", URL: "https://prod.ex"}

			_, err := store.GetToken(ref)
			assertIdentityVersionRefusal(t, err, dir, path, "prod", found)
			_, _, err = DeleteLoginToken(t.Context(), dir, ref, "keychain")
			assertIdentityVersionRefusal(t, err, dir, path, "prod", found)
			err = store.SetToken(ref, "another-tok")
			assertIdentityVersionRefusal(t, err, dir, path, "prod", found)
			assertKeychainUnchanged(t, path, data, account, "prod-tok")

			tok, err := store.GetToken(ServerRef{Name: "staging", URL: "https://staging.ex"})
			require.NoError(t, err, "another entry's credential is read")
			assert.Equal(t, "staging-tok", tok)
		})
	}
}

// TestAStoreChangeAwayFromTheKeychainRefusesAnotherEntrysRecordOfAnotherVersion
// asserts the check of a login that moves the directory's readers off the
// keychain reads the record of every other entry, a plugin login's too, and
// refuses on one another version wrote.
func TestAStoreChangeAwayFromTheKeychainRefusesAnotherEntrysRecordOfAnotherVersion(t *testing.T) {
	keyring.MockInit()
	for _, other := range []string{"staging", "exec-login-r.ex"} {
		t.Run(other, func(t *testing.T) {
			dir := t.TempDir()
			path, data, account := keychainLoginOfAnotherVersion(t, dir, other, "other-tok", "version: 2")
			cfg := &Config{Profiles: map[string]Server{"prod": {URL: "https://prod.ex"}}}
			cfg.SetEntry(other, Server{URL: "https://" + other + ".ex"})
			err := CheckTransitionSources(dir, cfg, "prod", backendKeychain, backendFile)
			assertIdentityVersionRefusal(t, err, dir, path, other, new(int64(2)))
			assertKeychainUnchanged(t, path, data, account, "other-tok")
		})
	}
}

// TestTheOldCopyReadRefusesTheLoginsOwnRecordOfAnotherVersion asserts that
// the plan of a login moving the directory off the keychain, under the lock,
// refuses with CONFIG_VERSION when the login's own identity record is of
// another version, never turning it into the notice of a store that could
// not be read; and that the check before the sign-in refuses the same record.
func TestTheOldCopyReadRefusesTheLoginsOwnRecordOfAnotherVersion(t *testing.T) {
	keyring.MockInit()
	for _, version := range []string{"version: 2", ""} {
		t.Run("record "+version, func(t *testing.T) {
			dir := t.TempDir()
			found := new(int64(2))
			if version == "" {
				found = nil
			}
			path, data, account := keychainLoginOfAnotherVersion(t, dir, "prod", "prod-tok", version)
			cfg := &Config{Profiles: map[string]Server{"prod": {URL: "https://prod.ex"}}}
			b := loginBackends{ReadsNow: backendKeychain, CommitsTo: backendFile, ReadsAfter: backendFile}

			_, notice, err := oldCopyOf(dir, nil, "prod", "https://prod.ex", backendKeychain)
			assertIdentityVersionRefusal(t, err, dir, path, "prod", found)
			assert.Empty(t, notice)
			_, err = planStoreChange(dir, cfg, "prod", "https://prod.ex", b)
			assertIdentityVersionRefusal(t, err, dir, path, "prod", found)
			err = checkStoreChange(dir, cfg, "prod", b)
			assertIdentityVersionRefusal(t, err, dir, path, "prod", found)
			assertKeychainUnchanged(t, path, data, account, "prod-tok")
			assert.NoFileExists(t, TransitionPath(dir), "no store change is recorded")
		})
		t.Run("record "+version+", a credential helper destination", func(t *testing.T) {
			dir := t.TempDir()
			found := new(int64(2))
			if version == "" {
				found = nil
			}
			path, data, account := keychainLoginOfAnotherVersion(t, dir, "prod", "prod-tok", version)
			cfg := &Config{Profiles: map[string]Server{"prod": {URL: "https://prod.ex"}}}
			b := loginBackends{ReadsNow: backendKeychain, CommitsTo: "exec:fake", ReadsAfter: "exec:fake"}

			err := checkStoreChange(dir, cfg, "prod", b)
			assertIdentityVersionRefusal(t, err, dir, path, "prod", found)
			assertKeychainUnchanged(t, path, data, account, "prod-tok")
			assert.NoFileExists(t, TransitionPath(dir), "no store change is recorded")
		})
	}
}

// TestTheOrphanRemovalAndCheckRefuseARecordOfAnotherVersion asserts that a
// login creating an entry over a credential no entry names refuses, at the
// check before its sign-in and at the removal under the lock, when the
// orphan's record is of another version, and removes neither the record nor
// the account.
func TestTheOrphanRemovalAndCheckRefuseARecordOfAnotherVersion(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	path, data, account := keychainLoginOfAnotherVersion(t, dir, "prod", "orphan-tok", "version: 2")
	cfg := &Config{}
	cfg.SetPath(FilePath(dir))

	assertIdentityVersionRefusal(t, CheckOrphanCredentials(dir, cfg, "prod"), dir, path, "prod", new(int64(2)))
	_, err := RemoveOrphanCredentials(t.Context(), dir, cfg, "prod")
	assertIdentityVersionRefusal(t, err, dir, path, "prod", new(int64(2)))
	assertKeychainUnchanged(t, path, data, account, "orphan-tok")
}

// TestTheReplayOfAStoreChangeRefusesAStepWhoseRecordAnotherVersionWrote
// asserts that a command replaying an unfinished store change whose
// keychain step names an entry with a record of another version refuses
// with CONFIG_VERSION, and leaves the record, the account it names and the
// step as they were.
func TestTheReplayOfAStoreChangeRefusesAStepWhoseRecordAnotherVersionWrote(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	path, data, account := keychainLoginOfAnotherVersion(t, dir, "prod", "old-tok", "version: 2")
	acct, _, ok := strings.Cut(strings.TrimPrefix(account, profileKeyPrefix), ":")
	require.True(t, ok)
	cfg := activeTransition(t, dir, keychainDeleteStep(t, "prod", acct, "old-tok"))
	require.NoError(t, keyring.Set(keyringService, account, "old-tok"), "activeTransition starts a new keychain")
	manifest := mustRead(t, TransitionPath(dir))

	_, err := PrepareMutation(t.Context(), dir, cfg, MutationIntent{})
	assertIdentityVersionRefusal(t, err, dir, path, "prod", new(int64(2)))
	assertKeychainUnchanged(t, path, data, account, "old-tok")
	assert.Equal(t, manifest, mustRead(t, TransitionPath(dir)), "the step stays as it was")
}
