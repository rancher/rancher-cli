package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// TestASetServerCADuringAStoreChangeKeepsTheChangeInEffect asserts that a
// config write which changes no credential leaves a change in progress as it
// found it: a change to the keychain whose old copy and credential store pin
// both could not be written has both steps left, `auth set-server-ca
// --cacert` rewrites the profile, a kubectl call runs while readers still
// resolve the old copy, and another command's prelude later finishes the
// change without writing config.yaml.
func TestASetServerCADuringAStoreChangeKeepsTheChangeInEffect(t *testing.T) {
	m := testrancher.NewMadeFrom()
	t.Cleanup(m.Close)
	dir := raceDir(t, m.URL, "auto", "file", func(in *config.PersistLoginInput) { in.Policy = "file" })

	var restores []func()
	restoreHook := config.SetPersistWriteHookForTest(func(step string) error {
		if step == "transition" {
			restores = append(restores, swapFile(t, config.CredentialsFilePath(dir)), swapFile(t, config.PinPath(dir)))
		}
		return nil
	})
	_, err := loginProd(t, dir, m.URL, "bob", func(in *config.PersistLoginInput) { in.Policy = "auto" })
	restoreHook()
	require.ErrorContains(t, err, "neither the old copy nor the credential store pin could be changed")
	for _, r := range restores {
		r()
	}

	_, err = newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CertificatePEM(t)}, Pos: []string{"prod"}}, nil)
	require.NoError(t, err)

	_, err = cmdtest.Kubectl(t, dir, m.URL, "prod")
	require.NoError(t, err)

	require.NoError(t, config.WithLock(t.Context(), dir, func() error {
		cfg, lerr := config.Load(config.FilePath(dir))
		if lerr != nil {
			return lerr
		}
		_, perr := config.PrepareMutation(t.Context(), dir, cfg, config.MutationIntent{})
		return perr
	}))
	require.Equal(t, "keychain", config.ReadPin(dir), "the replay moved readers to the keychain")

	tok, _ := cmdtest.Kubectl(t, dir, m.URL, "prod")
	assert.NotEqual(t, testrancher.MadeFromToken("alice"), tok, "alice's token is not served while prod resolves bob")
}
