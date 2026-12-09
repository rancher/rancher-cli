package config

import (
	"context"
	"errors"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// orphanFixture is an `auto` directory with no pin whose only entry,
// staging, keeps its credential in the keychain; the plugin login
// exec-login-prod is not in config.yaml.
func orphanFixture(t *testing.T) string {
	t.Helper()
	t.Setenv(EnvCredentialStore, "")
	keyring.MockInit()
	dir := t.TempDir()
	orig := keyringUsable
	keyringUsable = func() error { return nil }
	resetKeyringUsableCache()
	t.Cleanup(func() { keyringUsable = orig; resetKeyringUsableCache() })
	cfg := &Config{CredentialStore: "auto", Profiles: map[string]Server{"staging": {URL: "https://staging.ex"}}}
	cfg.SetPath(FilePath(dir))
	require.NoError(t, cfg.Write())
	seedKeychainCredential(t, dir, "staging", "staging-tok")
	return dir
}

func pluginCreateInput() PersistLoginInput {
	return PersistLoginInput{
		Name: "exec-login-prod", CanonicalURL: "https://r.ex", Bearer: "id:new",
		Provenance: clierr.ProvenanceExecLogin, OwnsEntry: true,
		Policy: "auto", ObservedDeclaration: "auto",
		Declaration: DeclarationFor("auto", "", "auto"),
		OpenStore:   OpenResolvedStore,
	}
}

// TestALoginCreatingAnEntryRemovesACredentialLeftUnderItsName asserts
// what a login that creates its entry does with a credential stored under
// that name when config.yaml has none: it removes it from the keychain and
// the file store under the locks, before the entry write, and says so for
// each. A login that updates an entry it already has removes nothing.
func TestALoginCreatingAnEntryRemovesACredentialLeftUnderItsName(t *testing.T) {
	dir := orphanFixture(t)
	require.NoError(t, NewFileStore(dir).SetToken(ServerRef{Name: "exec-login-prod"}, "exec-login-prod-orphan-file"))
	seedKeychainCredential(t, dir, "exec-login-prod", "exec-login-prod-orphan-keychain")

	out, err := PersistLoginCredential(t.Context(), dir, pluginCreateInput())
	require.NoError(t, err)
	warnings := joinWarnings(out.Warnings)
	assert.Contains(t, warnings, "removed a credential stored under exec-login-prod that belonged to no profile or kubectl login, from the keychain")
	assert.Contains(t, warnings, "removed a credential stored under exec-login-prod that belonged to no profile or kubectl login, from the plaintext file "+CredentialsFilePath(dir))
	assert.Empty(t, storedFileToken(t, dir), "the file copy is gone")
	assert.Equal(t, "id:new", keychainTokenFor(t, dir, "exec-login-prod"), "and the entry holds the new login's credential")
	assert.Equal(t, "staging-tok", keychainTokenFor(t, dir, "staging"), "another entry is untouched")

	again, err := PersistLoginCredential(t.Context(), dir, pluginCreateInput())
	require.NoError(t, err)
	assert.NotContains(t, joinWarnings(again.Warnings), "belonged to no profile or kubectl login", "an entry that exists has no orphan to remove")
}

// TestALoginCreatingAnEntryRefusesAnOrphanInAnUnreachableKeychain asserts
// the refusal both halves give when the orphan is in a keychain the process
// cannot reach: the check before the sign-in, and the login under the lock
// with nothing written - no entry, no pin, no change record.
func TestALoginCreatingAnEntryRefusesAnOrphanInAnUnreachableKeychain(t *testing.T) {
	dir := orphanFixture(t)
	seedKeychainCredential(t, dir, "exec-login-prod", "exec-login-prod-orphan-keychain")
	cfg, err := Load(FilePath(dir))
	require.NoError(t, err)
	t.Cleanup(SetKeyringBackendForTest(unreachableKeyring{}))

	for name, run := range map[string]func() error{
		"the check before the sign-in": func() error { return CheckOrphanCredentials(dir, cfg, "exec-login-prod") },
		"the login under the lock": func() error {
			_, err := PersistLoginCredential(t.Context(), dir, pluginCreateInput())
			return err
		},
	} {
		err := run()
		assertStoreUnavailable(t, err)
		require.ErrorContains(t, err, "a credential stored under 'exec-login-prod' that belongs to no profile or kubectl login is in the keychain and has to be removed before this command creates a profile or kubectl login with that name: the keychain could not", name)
		assert.NotContains(t, err.Error(), "no profile or kubectl login names", name)
		assert.NotContains(t, err.Error(), "creates one with that name", name)
		require.ErrorContains(t, err, keychainRemedy()+", then run this command again, or use a different --config", name)
		require.ErrorIs(t, err, errUnreachableKeyring, name)
	}
	after, err := Load(FilePath(dir))
	require.NoError(t, err)
	assert.NotContains(t, after.EntryNames(), "exec-login-prod", "no entry was written")
	assert.NoFileExists(t, PinPath(dir))
	assert.NoFileExists(t, TransitionPath(dir))
	require.NoError(t, CheckOrphanCredentials(dir, &Config{PluginLogins: map[string]Server{"exec-login-prod": {}}}, "exec-login-prod"),
		"an entry that exists is not an orphan")
}

// tooBigGetKeyring is a keychain whose Get fails with an error that is not
// the store being unavailable: an oversized value.
type tooBigGetKeyring struct{}

func (tooBigGetKeyring) Set(string, string, string) error { return nil }
func (tooBigGetKeyring) Get(string, string) (string, error) {
	return "", keyring.ErrSetDataTooBig
}
func (tooBigGetKeyring) Delete(string, string) error { return nil }

// cancelOnDeleteKeyring is a keychain that deletes the credential and then
// cancels the context of the command; the removal of the identity record
// that follows the delete then fails while the keychain delete itself worked.
type cancelOnDeleteKeyring struct {
	inner  KeyringOps
	cancel context.CancelFunc
}

func (k cancelOnDeleteKeyring) Set(service, account, value string) error {
	return k.inner.Set(service, account, value)
}

func (k cancelOnDeleteKeyring) Get(service, account string) (string, error) {
	return k.inner.Get(service, account)
}

func (k cancelOnDeleteKeyring) Delete(service, account string) error {
	err := k.inner.Delete(service, account)
	k.cancel()
	return err
}

// TestAnOrphanRefusalThatIsNotStoreUnavailableSaysItCouldNotRemoveIt
// asserts the refusal for an error that is not the store being unavailable:
// a VALIDATION error that says removing the credential did not complete and
// has to finish before the command creates a profile or kubectl login with
// that name, not that the keychain cannot be reached, with the remedy "run
// this command again, or use a different --config". Two failures end here:
// a keychain read that fails with an oversized value, and a removal of the
// identity record that fails after the keychain delete worked.
func TestAnOrphanRefusalThatIsNotStoreUnavailableSaysItCouldNotRemoveIt(t *testing.T) {
	const want = "removing a credential stored under 'exec-login-prod' that belongs to no profile or kubectl login did not complete, and that has to finish before this command creates a profile or kubectl login with that name: "
	for _, tc := range []struct {
		name  string
		cause error
		run   func(t *testing.T) error
	}{
		{"a keychain read that fails with an oversized value", keyring.ErrSetDataTooBig, func(t *testing.T) error {
			t.Helper()
			dir := orphanFixture(t)
			seedKeychainCredential(t, dir, "exec-login-prod", "exec-login-prod-orphan-keychain")
			cfg, err := Load(FilePath(dir))
			require.NoError(t, err)
			t.Cleanup(SetKeyringBackendForTest(tooBigGetKeyring{}))
			return CheckOrphanCredentials(dir, cfg, "exec-login-prod")
		}},
		{"an identity record removal that fails after the keychain delete", context.Canceled, func(t *testing.T) error {
			t.Helper()
			dir := orphanFixture(t)
			seedKeychainCredential(t, dir, "exec-login-prod", "exec-login-prod-orphan-keychain")
			cfg, err := Load(FilePath(dir))
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			t.Cleanup(SetKeyringBackendForTest(cancelOnDeleteKeyring{inner: keyringBackend, cancel: cancel}))
			_, err = RemoveOrphanCredentials(ctx, dir, cfg, "exec-login-prod")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run(t)
			require.Error(t, err)
			ce, ok := errorsAsClierr(err)
			require.True(t, ok)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			require.ErrorContains(t, err, want)
			require.ErrorContains(t, err, "; run this command again, or use a different --config")
			assert.NotContains(t, err.Error(), "cannot be reached")
			assert.NotContains(t, err.Error(), "make the keychain reachable")
			assert.NotContains(t, err.Error(), "creates one with that name")
			assert.NotContains(t, err.Error(), "no profile or kubectl login names")
			require.ErrorIs(t, err, tc.cause)
		})
	}
}

// TestAnOrphanInTheFileStoreThatCannotBeRemovedSaysItBelongsToNoProfileOrKubectlLogin
// asserts the error for a credential in credentials.yaml that cannot be
// removed, because the file cannot be written, says the credential belongs
// to no profile or kubectl login.
func TestAnOrphanInTheFileStoreThatCannotBeRemovedSaysItBelongsToNoProfileOrKubectlLogin(t *testing.T) {
	dir := orphanFixture(t)
	require.NoError(t, NewFileStore(dir).SetToken(ServerRef{Name: "exec-login-prod"}, "exec-login-prod-orphan-file"))
	cfg, err := Load(FilePath(dir))
	require.NoError(t, err)
	testfs.RestrictAccess(t, dir, 0o500)

	_, err = RemoveOrphanCredentials(t.Context(), dir, cfg, "exec-login-prod")
	require.ErrorContains(t, err, "removing the credential stored under exec-login-prod that belongs to no profile or kubectl login, from "+CredentialsFilePath(dir)+": ")
	assert.NotContains(t, err.Error(), "no profile or kubectl login named")
}

// helperOrphanFixture is a directory declared exec:fake, with a
// store-capable helper, where the helper has a credential under
// exec-login-prod - recorded in the helper records - and config.yaml has no
// entry of that name.
func helperOrphanFixture(t *testing.T) (dir, statePath string) {
	t.Helper()
	statePath = useFakeHelper(t, "ok")
	t.Setenv(EnvCredentialStore, "")
	keyring.MockInit()
	dir = t.TempDir()
	cfg := &Config{CredentialStore: "exec:fake", Profiles: map[string]Server{"staging": {URL: "https://staging.ex"}}}
	cfg.SetPath(FilePath(dir))
	require.NoError(t, cfg.Write())
	require.NoError(t, newExecStore("fake", dir, nil).SetToken(ServerRef{Name: "exec-login-prod", URL: "https://r.ex"}, "exec-login-prod-orphan-helper"))
	return dir, statePath
}

// TestALoginCreatingAnEntryRemovesAnOrphanFromARecordedHelper asserts the
// removal reaches a credential helper that holds a leftover credential
// under the new entry's name and URL when the directory's records name it,
// here the helper the directory declares and the login commits to. A
// helper is asked directly, never through its records, so that credential
// would be served to a reader of the entry from the moment the entry is
// written. The login erases it through the helper and removes the record,
// before the entry write, and says so; no reader of the login is ever served
// the orphan.
func TestALoginCreatingAnEntryRemovesAnOrphanFromARecordedHelper(t *testing.T) {
	dir, _ := helperOrphanFixture(t)
	var served []string
	t.Cleanup(SetAfterWriteHookForTest(func(string) {
		c, err := Load(FilePath(dir))
		if err != nil || c.Entry("exec-login-prod").URL == "" {
			return
		}
		if tok, gerr := newExecStore("fake", dir, nil).GetToken(ServerRef{Name: "exec-login-prod", URL: c.Entry("exec-login-prod").URL}); gerr == nil && tok == "exec-login-prod-orphan-helper" {
			served = append(served, tok)
		}
	}))
	in := pluginCreateInput()
	in.Policy, in.ObservedDeclaration = "exec:fake", "exec:fake"
	in.Declaration = DeclarationFor("exec:fake", "", "exec:fake")

	out, err := PersistLoginCredential(t.Context(), dir, in)
	require.NoError(t, err)
	assert.Empty(t, served, "no reader of exec-login-prod is served the orphan")
	assert.Contains(t, joinWarnings(out.Warnings), "removed a credential stored under exec-login-prod that belonged to no profile or kubectl login, from the credential helper fake")
	tok, gerr := newExecStore("fake", dir, nil).GetToken(ServerRef{Name: "exec-login-prod", URL: "https://r.ex"})
	require.NoError(t, gerr)
	assert.Equal(t, "id:new", tok, "the helper has the new login's credential")
}

// TestALoginCreatingAnEntryRefusesAnOrphanTheHelperCannotErase asserts
// the refusal: a helper that fails to erase the orphan stops the login
// with nothing written - no entry, and the orphan still recorded.
func TestALoginCreatingAnEntryRefusesAnOrphanTheHelperCannotErase(t *testing.T) {
	dir, _ := helperOrphanFixture(t)
	t.Setenv("FAKEHELPER_MODE", "fail")
	in := pluginCreateInput()
	in.Policy, in.ObservedDeclaration = "exec:fake", "exec:fake"
	in.Declaration = DeclarationFor("exec:fake", "", "exec:fake")

	_, err := PersistLoginCredential(t.Context(), dir, in)
	require.ErrorContains(t, err, "credential helper")
	require.ErrorContains(t, err, "belongs to no profile or kubectl login and could not erase it")
	assert.NotContains(t, err.Error(), "no profile or kubectl login names")
	after, lerr := Load(FilePath(dir))
	require.NoError(t, lerr)
	assert.NotContains(t, after.EntryNames(), "exec-login-prod", "no entry was written")
	var recorded bool
	require.NoError(t, withHelperRecordsLock(t.Context(), dir, func(st *helperRecords) error {
		recorded = len(st.forServer("exec-login-prod")) > 0
		return nil
	}))
	assert.True(t, recorded, "the orphan is still recorded for a later attempt")
}

// TestRemoveOrphanCredentialsLeavesAConfiguredEntryAlone asserts the guard
// every caller relies on: a name config.yaml has is not an orphan, and
// nothing stored under it is touched.
func TestRemoveOrphanCredentialsLeavesAConfiguredEntryAlone(t *testing.T) {
	dir := orphanFixture(t)
	require.NoError(t, NewFileStore(dir).SetToken(ServerRef{Name: "staging"}, "staging-file"))
	cfg, err := Load(FilePath(dir))
	require.NoError(t, err)

	notices, err := RemoveOrphanCredentials(t.Context(), dir, cfg, "staging")
	require.NoError(t, err)
	assert.Empty(t, notices)
	assert.Equal(t, "staging-tok", keychainTokenFor(t, dir, "staging"))
	tok, gerr := NewFileStore(dir).GetToken(ServerRef{Name: "staging"})
	require.NoError(t, gerr)
	assert.Equal(t, "staging-file", tok)
}

// TestTheOrphanNoticeSaysWhatWasRemoved asserts the notice names what the
// removal did: when the orphan's keychain slot now holds another config
// directory's credential, or is already gone, only the record goes, and the
// notice says that rather than claiming a removal from the keychain.
func TestTheOrphanNoticeSaysWhatWasRemoved(t *testing.T) {
	for name, seed := range map[string]func(t *testing.T, dir string){
		"a slot another directory owns": func(t *testing.T, dir string) {
			t.Helper()
			id := seedKeychainCredential(t, dir, "prod", "ours")
			require.NoError(t, keyringSet(keychainAccount(id, "prod"), "another-directorys"))
		},
		"a slot already gone": func(t *testing.T, dir string) {
			t.Helper()
			id := seedKeychainCredential(t, dir, "prod", "ours")
			require.NoError(t, keyringDelete(keychainAccount(id, "prod")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := orphanFixture(t)
			seed(t, dir)
			cfg, err := Load(FilePath(dir))
			require.NoError(t, err)
			notices, err := RemoveOrphanCredentials(t.Context(), dir, cfg, "prod")
			require.NoError(t, err)
			joined := joinWarnings(notices)
			assert.Contains(t, joined, "removed the keychain identity record of a credential stored under prod that belonged to no profile or kubectl login; nothing was deleted from the keychain")
			assert.NotContains(t, joined, "that belonged to no profile or kubectl login, from the keychain", "no claim that the keychain copy went")
			rec, rerr := readIdentityRecord(dir, "prod")
			require.NoError(t, rerr)
			assert.Nil(t, rec, "the record is gone")
		})
	}
}

// TestWithNoticesLetsACancellationThrough asserts the notices ride on a
// command's error, and that a cancellation is returned as it is: wrapped,
// it would read as a failure of its own rather than as the interruption.
func TestWithNoticesLetsACancellationThrough(t *testing.T) {
	t.Parallel()
	notices := []string{"removed a credential stored under prod that belonged to no profile or kubectl login, from file"}

	failed := WithNotices(errors.New("disk full"), notices)
	ce, ok := errors.AsType[*clierr.Error](failed)
	require.True(t, ok)
	assert.Equal(t, notices, ce.Warnings())
	require.ErrorContains(t, failed, "disk full")

	canceled := WithNotices(context.Canceled, notices)
	require.ErrorIs(t, canceled, context.Canceled)
	_, wrapped := errors.AsType[*clierr.Error](canceled)
	assert.False(t, wrapped, "a cancellation passes through unchanged")

	plain := errors.New("disk full")
	assert.Equal(t, plain, WithNotices(plain, nil), "with nothing to carry the error is returned as it is")
}
