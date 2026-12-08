package auth

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

// seedDeleteProfile sets up a temp config dir with a real FileStore and an
// in-memory keychain (keyring.MockInit). defaultProfile is the default
// profile; names lists the profiles to create, each with a stored token.
func seedDeleteProfile(t *testing.T, defaultProfile string, names []string) (string, config.CredStore) {
	t.Helper()
	keyring.MockInit()
	dir := t.TempDir()
	store := config.NewFileStore(dir)
	cfg := &config.Config{
		DefaultProfile: defaultProfile,
		Profiles:       map[string]config.Server{},
	}
	for _, s := range names {
		cmdtest.SetEntry(cfg, s, config.Server{URL: "https://" + s + ".ex"})
		require.NoError(t, store.SetToken(config.ServerRef{Name: s}, "id:sec"))
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	return dir, store
}

// runDeleteProfile runs auth delete-profile on name with the production
// delete.
func runDeleteProfile(t *testing.T, dir, name string) (runtime.Result, error) {
	t.Helper()
	return NewDeleteProfile(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{name}}, ui.Discard())
}

func TestDeleteProfileClearsTheDefaultProfileWhenTheDeletedProfileWasTheDefault(t *testing.T) {
	dir, store := seedDeleteProfile(t, "acme", []string{"acme", "other"})

	res, err := runDeleteProfile(t, dir, "acme")
	require.NoError(t, err)
	assert.Equal(t, "DeletedProfile", res.Kind)

	data, ok := res.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "acme", data["profile"])
	assert.Equal(t, "https://acme.ex", data["url"])
	assert.True(t, data["defaultProfileCleared"].(bool), "the default profile is cleared when the deleted profile was the default")
	assert.Equal(t, map[string][]string{"backend": {"file"}}, data["deletedFrom"])
	assert.Equal(t, "profile acme deleted\n"+
		"  was the default profile - the default is cleared\n"+
		"  credentials removed (file)\n"+
		"  tokens on https://acme.ex:\n"+
		"    not revoked: the pasted login token, which is not the CLI's to revoke\n", res.Text)

	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	_, ok = cfg.LookupEntry("acme")
	assert.False(t, ok, "the profile is removed")
	_, ok = cfg.LookupEntry("other")
	assert.True(t, ok, "an unrelated profile is kept")
	assert.Empty(t, cfg.DefaultProfile, "the default profile is cleared")

	_, err = store.GetToken(config.ServerRef{Name: "acme"})
	require.ErrorIs(t, err, config.ErrNoToken, "the token is deleted")
	_, err = store.GetToken(config.ServerRef{Name: "other"})
	require.NoError(t, err, "an unrelated profile's token is kept")
}

func TestDeleteProfileKeepsTheDefaultProfileWhenADifferentProfileIsDeleted(t *testing.T) {
	dir, _ := seedDeleteProfile(t, "other", []string{"acme", "other"})

	res, err := runDeleteProfile(t, dir, "acme")
	require.NoError(t, err)
	data := res.Data.(map[string]any)
	assert.False(t, data["defaultProfileCleared"].(bool), "the default profile (\"other\") is untouched when a different profile is deleted")
	assert.Equal(t, "profile acme deleted\n  credentials removed (file)\n"+
		"  tokens on https://acme.ex:\n"+
		"    not revoked: the pasted login token, which is not the CLI's to revoke\n", res.Text)

	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, "other", cfg.DefaultProfile)
}

func TestDeleteProfileUnknownNameIsNotFoundWithCandidates(t *testing.T) {
	dir, _ := seedDeleteProfile(t, "", []string{"acme"})

	_, err := runDeleteProfile(t, dir, "nope")
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	require.ErrorContains(t, err, "no profile or kubectl login named 'nope'")
	ids := make([]string, 0, len(ce.Candidates))
	for _, c := range ce.Candidates {
		ids = append(ids, c.ID)
	}
	assert.Contains(t, ids, "acme")
}

func TestDeleteProfileDeletesExecCredentialCache(t *testing.T) {
	dir, store := seedDeleteProfile(t, "", []string{"acme"})
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	// A record of acme's own credential is in acme's delete scope. A record
	// bound to no profile (a cluster token kubectl got by signing in by
	// itself) is in no profile's scope and stays.
	require.NoError(t, store.SetCachedCred(config.CacheKey("kubeuser", "acme.ex", "c-1"), "tok", time.Time{}, "kubeuser", "acme.ex", "c-1", config.CacheBindingFor(config.CanonicalDir(dir), cfg, "acme")))
	unbound := config.CacheKey("signedin", "acme.ex", "c-2")
	require.NoError(t, store.SetCachedCred(unbound, "tok2", time.Time{}, "signedin", "acme.ex", "c-2", config.CacheBindingForTest(dir, "", "")))

	res, err := runDeleteProfile(t, dir, "acme")
	require.NoError(t, err)
	data := res.Data.(map[string]any)
	assert.Equal(t, []string{config.CacheKey("kubeuser", "acme.ex", "c-1")}, data["deletedCache"])
	assert.Equal(t, "profile acme deleted\n"+
		"  credentials removed (file)\n"+
		"  1 cached kubectl credentials removed\n"+
		"  tokens on https://acme.ex:\n"+
		"    not revoked: the pasted login token, which is not the CLI's to revoke\n"+
		"  tokens on acme.ex:\n"+
		"    not revoked cluster token with no name recorded (unproven)\n"+
		"  left 1 exec-credential cache record for https://acme.ex that belongs to no profile or kubectl login (made when kubectl signed in on its own); delete it with: rancher auth delete-token '"+unbound+"'\n",
		clierr.ExpandRemedies(res.Text, ""))
	assert.Equal(t, []string{unbound}, data["leftCache"])

	_, _, err = store.GetCachedCred(config.CacheKey("kubeuser", "acme.ex", "c-1"), cmdtest.CacheAnchor(t, dir))
	require.ErrorIs(t, err, config.ErrNoToken)
	_, _, err = store.GetCachedCred(unbound, cmdtest.CacheAnchor(t, dir))
	assert.NoError(t, err, "a record bound to no profile is left in place")
}

// TestDeleteProfileWritesNoCredstorePin asserts the command writes no
// credential store pin: it opens the stores itself and never resolves the
// injected one.
func TestDeleteProfileWritesNoCredstorePin(t *testing.T) {
	t.Setenv(config.EnvCredentialStore, "")
	dir, _ := seedDeleteProfile(t, "acme", []string{"acme"})

	_, err := runDeleteProfile(t, dir, "acme")
	require.NoError(t, err)

	_, statErr := os.Stat(config.PinPath(dir))
	assert.True(t, os.IsNotExist(statErr), "delete must not write a credstore pin")
}

func TestDeleteProfileErasesThroughHelper(t *testing.T) {
	dir, statePath := cmdtest.SeedExecLogout(t, "acme", "acme")
	_, err := runDeleteProfile(t, dir, "acme")
	require.NoError(t, err)
	assert.Empty(t, cmdtest.HelperCreds(t, statePath), "helper-held credential erased before config removal")
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	_, ok := cfg.LookupEntry("acme")
	assert.False(t, ok, "the profile is removed after a successful delete")
}

func TestDeleteProfileFailedEraseBlocksRemoval(t *testing.T) {
	dir, statePath := cmdtest.SeedExecLogout(t, "acme", "acme")
	t.Setenv("FAKEHELPER_MODE", "fail") // helper now refuses to erase
	_, err := runDeleteProfile(t, dir, "acme")
	require.Error(t, err)
	assert.NotEmpty(t, cmdtest.HelperCreds(t, statePath), "credential still held by the helper")
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	_, ok := cfg.LookupEntry("acme")
	assert.True(t, ok, "a failed delete leaves the profile config untouched")
}

// TestDeleteProfileCompleteArgsOffersEveryProfileAndKubectlLogin asserts only
// that the command offers every name of the ConfigView; the sort order is
// asserted once at newConfigView in internal/cli.
func TestDeleteProfileCompleteArgsOffersEveryProfileAndKubectlLogin(t *testing.T) {
	t.Parallel()
	view := cmdtest.View{Servers: []string{"acme", "exec-login-r.ex"}}
	got := deleteProfileCmd{}.CompleteArgs(t.Context(), view, nil)
	assert.Equal(t, []string{"acme", "exec-login-r.ex"}, got)
}
