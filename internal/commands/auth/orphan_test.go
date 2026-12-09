package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// orphanDir is a directory with one entry and nothing under "acme" in
// config.yaml.
func orphanDir(t *testing.T) string {
	t.Helper()
	t.Setenv(config.EnvCredentialStore, "")
	keyring.MockInit()
	dir := t.TempDir()
	cfg := &config.Config{CredentialStore: "file", Profiles: map[string]config.Server{"prod": {URL: "https://prod.ex"}}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	return dir
}

func loginWithURL(t *testing.T, dir string, reached *bool) (map[string]any, []string, error) {
	t.Helper()
	cmd := &loginCmd{dir: dir, newStore: config.OpenResolvedStore}
	cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) {
		*reached = true
		return provider.TokenOwner{}, nil
	}
	res, err := cmd.Execute(t.Context(),
		cmdtest.Input{Str: map[string]string{"url": "https://acme.ex"}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"acme"}},
		cmdtest.StdinPrompter("id:sec\n"))
	if err != nil {
		return nil, nil, err
	}
	data, _ := res.Data.(map[string]any)
	return data, res.Warnings, nil
}

// TestALoginRegisteringANewNameRemovesACredentialLeftUnderIt asserts what
// `auth login --url` does with a credential stored under the name it creates
// when config.yaml has no such entry: after the sign-in, under the lock of
// the profile write, it removes that credential before it writes the
// profile, and says so in its warnings. Left beside the new profile, it
// would count as the profile's: an unpinned directory would read as keeping
// credentials in both stores until a logout.
func TestALoginRegisteringANewNameRemovesACredentialLeftUnderIt(t *testing.T) {
	dir := orphanDir(t)
	ks, _, err := config.OpenResolvedStore("keychain", dir)
	require.NoError(t, err)
	require.NoError(t, ks.SetToken(config.ServerRef{Name: "acme", URL: "https://acme.ex"}, "acme-orphan-keychain"))
	require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "acme"}, "acme-orphan-file"))

	reached := false
	_, warnings, err := loginWithURL(t, dir, &reached)
	require.NoError(t, err)
	assert.True(t, reached)
	joined := ""
	for _, w := range warnings {
		joined += w + "\n"
	}
	assert.Contains(t, joined, "removed a credential stored under acme that belonged to no profile or kubectl login, from the keychain")
	assert.Contains(t, joined, "removed a credential stored under acme that belonged to no profile or kubectl login, from the plaintext file "+config.CredentialsFilePath(dir))
	ids, ierr := config.IdentityEntries(dir)
	require.NoError(t, ierr)
	assert.NotContains(t, ids, "acme", "the keychain copy and its record are gone")
	tok, gerr := config.NewFileStore(dir).GetToken(config.ServerRef{Name: "acme"})
	require.NoError(t, gerr)
	assert.Equal(t, "id:sec", tok, "and the file store holds the new login's credential")
}

// TestALoginRegisteringANewNameRefusesAnOrphanInAnUnreachableKeychain
// asserts the one case the removal cannot make: an orphan under the name in
// a keychain this process cannot reach. The login signs in, then is refused
// as CREDENTIAL_STORE_UNAVAILABLE at the removal, before the profile is
// written, with the way out.
func TestALoginRegisteringANewNameRefusesAnOrphanInAnUnreachableKeychain(t *testing.T) {
	dir := orphanDir(t)
	ks, _, err := config.OpenResolvedStore("keychain", dir)
	require.NoError(t, err)
	require.NoError(t, ks.SetToken(config.ServerRef{Name: "acme", URL: "https://acme.ex"}, "acme-orphan-keychain"))
	keyring.MockInitWithError(errors.New("dbus: no session bus"))
	t.Cleanup(keyring.MockInit)

	reached := false
	_, _, err = loginWithURL(t, dir, &reached)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeCredentialStoreUnavailable, ce.Code)
	require.ErrorContains(t, err, "then run this command again, or use a different --config")
	assert.True(t, reached, "the removal runs after the sign-in")
	cfg, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.NotContains(t, cfg.EntryNames(), "acme", "refused before the profile was written")
}

// TestAnAbandonedURLLoginLeavesNoHelperOrphanToServe asserts the removal
// reaches the credential helper a directory reads from on the `--url` path.
// A login abandoned before its sign-in finishes writes no profile, so a
// helper credential left under that name and URL - recorded, from an earlier
// profile of that name - is served to no reader. The next login that
// creates the profile erases it through the helper before it writes the
// profile, and a reader of the profile gets that login's credential.
func TestAnAbandonedURLLoginLeavesNoHelperOrphanToServe(t *testing.T) {
	t.Setenv("PATH", cmdtest.BuildFakeHelper(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEHELPER_MODE", "ok")
	t.Setenv("FAKEHELPER_STATE", filepath.Join(t.TempDir(), "state.json"))
	t.Setenv(config.EnvCredentialStore, "")
	keyring.MockInit()
	dir := t.TempDir()
	cfg := &config.Config{CredentialStore: "exec:fake", Profiles: map[string]config.Server{"prod": {URL: "https://prod.ex"}}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	hs, _, err := config.OpenResolvedStore("exec:fake", dir)
	require.NoError(t, err)
	require.NoError(t, hs.SetToken(config.ServerRef{Name: "acme", URL: "https://acme.ex"}, "acme-orphan-helper"))

	in := cmdtest.Input{Str: map[string]string{"url": "https://acme.ex"}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"acme"}}
	cmd := &loginCmd{dir: dir, newStore: config.OpenResolvedStore}
	cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) {
		return provider.TokenOwner{}, errors.New("server unreachable")
	}
	_, lerr := cmd.Execute(t.Context(), in, cmdtest.StdinPrompter("id:sec\n"))
	require.Error(t, lerr, "the login is abandoned before its sign-in finishes")
	after, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	require.NotContains(t, after.EntryNames(), "acme", "an abandoned login writes no profile")

	cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) {
		return provider.TokenOwner{}, nil
	}
	_, lerr = cmd.Execute(t.Context(), in, cmdtest.StdinPrompter("id:new\n"))
	require.NoError(t, lerr)
	after, err = config.Load(config.FilePath(dir))
	require.NoError(t, err)
	store, err := config.OpenStoreFor(after, dir)
	require.NoError(t, err)
	tok, gerr := store.GetToken(config.ServerRef{Name: "acme", URL: after.Entry("acme").URL})
	require.NoError(t, gerr)
	assert.Equal(t, "id:new", tok, "a reader of acme is served the new login's credential, not the one no profile named")
}

// TestARefusedURLLoginRemovesNothing asserts that a login refused before its
// sign-in (here by the store-change check) removes nothing: a credential
// left under the new name stays where it was, and the refusal carries no
// removal notice.
func TestARefusedURLLoginRemovesNothing(t *testing.T) {
	dir := orphanDir(t)
	require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "prod", URL: "https://prod.ex"}, "prod-tok"))
	require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "acme"}, "acme-orphan-file"))

	cmd := &loginCmd{dir: dir, newStore: config.OpenResolvedStore}
	reached := false
	cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) {
		reached = true
		return provider.TokenOwner{}, nil
	}
	_, err := cmd.Execute(t.Context(),
		cmdtest.Input{Str: map[string]string{"url": "https://acme.ex", "credential-store": "keychain"}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"acme"}},
		cmdtest.StdinPrompter("id:sec\n"))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	require.ErrorContains(t, err, "the credential of prod is still in the plaintext file")
	assert.False(t, reached)
	for _, w := range ce.Warnings() {
		assert.NotContains(t, w, "removed a credential")
	}
	tok, gerr := config.NewFileStore(dir).GetToken(config.ServerRef{Name: "acme"})
	require.NoError(t, gerr)
	assert.Equal(t, "acme-orphan-file", tok, "the credential left under acme stays")
}

// TestAnAbandonedURLLoginKeepsAnExistingEntrysCredential asserts the
// removal never reaches a configured entry: `auth login prod --url` for an
// entry that is already registered at that URL and logged in writes no new
// entry, removes nothing, and a login abandoned after it leaves prod's
// credential where it was.
func TestAnAbandonedURLLoginKeepsAnExistingEntrysCredential(t *testing.T) {
	dir := orphanDir(t)
	require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "prod", URL: "https://prod.ex"}, "prod-tok"))

	cmd := &loginCmd{dir: dir, newStore: config.OpenResolvedStore}
	cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) {
		return provider.TokenOwner{}, errors.New("server unreachable")
	}
	_, err := cmd.Execute(t.Context(),
		cmdtest.Input{Str: map[string]string{"url": "https://prod.ex"}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"prod"}},
		cmdtest.StdinPrompter("id:sec\n"))
	require.Error(t, err, "the login is abandoned")
	tok, gerr := config.NewFileStore(dir).GetToken(config.ServerRef{Name: "prod", URL: "https://prod.ex"})
	require.NoError(t, gerr)
	assert.Equal(t, "prod-tok", tok, "the logged-in entry's credential survives")
}

// TestAURLLoginErasesAnOrphanFromAHelperItDoesNotUse asserts the login
// `auth login --url` makes of a new name erases a leftover credential from a
// helper this directory's records name even though the login stores
// somewhere else: on a directory that declares no store, a reader whose
// RANCHER_CLI_CREDENTIAL_STORE names that helper would be served the
// credential from the profile write on. A login abandoned before its sign-in
// finishes writes no profile and erases nothing; the login that creates the
// profile erases it, and the helper has nothing under the name afterwards.
func TestAURLLoginErasesAnOrphanFromAHelperItDoesNotUse(t *testing.T) {
	t.Setenv("PATH", cmdtest.BuildFakeHelper(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEHELPER_MODE", "ok")
	statePath := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("FAKEHELPER_STATE", statePath)
	t.Setenv(config.EnvCredentialStore, "")
	keyring.MockInit()
	dir := t.TempDir()
	cmdtest.SeedUnpinned(t, dir, map[string]string{"prod": "prod-tok"}, nil)
	hs, _, err := config.OpenResolvedStore("exec:fake", dir)
	require.NoError(t, err)
	require.NoError(t, hs.SetToken(config.ServerRef{Name: "acme", URL: "https://acme.ex"}, "acme-orphan-helper"))

	in := cmdtest.Input{Str: map[string]string{"url": "https://acme.ex"}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"acme"}}
	cmd := &loginCmd{dir: dir, newStore: config.OpenResolvedStore}
	cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) {
		return provider.TokenOwner{}, errors.New("server unreachable")
	}
	_, lerr := cmd.Execute(t.Context(), in, cmdtest.StdinPrompter("id:sec\n"))
	require.Error(t, lerr, "the login is abandoned before its sign-in finishes")
	assert.NotEmpty(t, cmdtest.HelperCreds(t, statePath), "an abandoned login erases nothing")

	cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) {
		return provider.TokenOwner{}, nil
	}
	_, lerr = cmd.Execute(t.Context(), in, cmdtest.StdinPrompter("id:sec\n"))
	require.NoError(t, lerr)
	assert.Empty(t, cmdtest.HelperCreds(t, statePath), "the helper no longer holds the orphan")
}
