package auth

import (
	"errors"
	"os"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestDeleteProfileRunsFromConfigRecoveryCommandAndNamesAnUnwritableDir
// asserts the recovery a failed rollback hands the operator: the emitted
// command removes the profile the rollback left behind, and against an
// unwritable config directory it fails naming a path in that directory.
func TestDeleteProfileRunsFromConfigRecoveryCommandAndNamesAnUnwritableDir(t *testing.T) {
	if goruntime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions do not deny writes here")
	}
	dir, store := cmdtest.FilePolicyDir(t)
	restore := config.SetPersistWriteHookForTest(func(step string) error {
		if step == "rollback" {
			return errors.New("read-only")
		}
		return nil
	})
	out, err := config.PersistLoginCredential(t.Context(), dir, config.PersistLoginInput{
		Name: "r-ex", CanonicalURL: "https://r.ex",
		Provenance: clierr.ProvenanceDerived, TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t"},
		Bearer: "ext/t:s", OwnsEntry: true,
		OpenStore: func(string, string) (config.CredStore, string, error) {
			return cmdtest.SetErrStore{CredStore: store, SetErr: errors.New("refused")}, "", nil
		},
	})
	restore()
	require.Error(t, err)
	require.NotNil(t, out.ConfigRecovery)
	name := strings.Trim(strings.TrimPrefix(clierr.ExpandRemedies(out.ConfigRecovery.Command, ""), "rancher auth delete-profile "), "'")
	_, err = runDeleteProfile(t, dir, name)
	require.NoError(t, err)
	cfg, _ := config.Load(config.FilePath(dir))
	_, present := cfg.LookupEntry(name)
	assert.False(t, present, "the emitted command removes the profile")

	cmdtest.SetEntry(cfg, "r-ex", config.Server{URL: "https://r.ex"})
	require.NoError(t, cfg.Write())
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err = runDeleteProfile(t, dir, "r-ex")
	require.ErrorContains(t, err, dir, "the failure names the directory it could not write")
}

// TestDeleteProfileClearsTheWayForAStoreChangeFromACreateOnlyHelper asserts
// the remedy a store change away from a credential helper names. A helper
// that creates credentials on demand stores nothing a logout can remove and
// keeps answering for the profile afterwards: the change is refused while
// any other profile is configured; removing that profile with auth
// delete-profile works against such a helper - its erase succeeds on a
// credential it never stored - and after it the change goes on.
func TestDeleteProfileClearsTheWayForAStoreChangeFromACreateOnlyHelper(t *testing.T) {
	for _, mode := range []string{"unsupported", "expiresat"} {
		t.Run(mode, func(t *testing.T) {
			dir, _ := cmdtest.SeedExecLogout(t, "prod", "prod", "staging")
			t.Setenv("FAKEHELPER_MODE", mode)
			t.Setenv("FAKEHELPER_EXPIRESAT", time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
			cfg, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			_, err = config.LoginStoreChange(dir, cfg, "prod", "keychain", "keychain")
			require.ErrorContains(t, err, "remove it with: "+clierr.RancherOwnProfile+" auth delete-profile 'staging'; then run this command again")

			_, err = runDeleteProfile(t, dir, "staging")
			require.NoError(t, err, "the helper's erase succeeds on a credential it never stored")

			cfg, err = config.Load(config.FilePath(dir))
			require.NoError(t, err)
			_, ok := cfg.LookupEntry("staging")
			require.False(t, ok, "the profile is gone")
			_, err = config.LoginStoreChange(dir, cfg, "prod", "keychain", "keychain")
			require.NoError(t, err, "with no other profile the change goes on")
		})
	}
}
