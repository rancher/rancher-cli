package auth

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestDeleteProfileTakesTheProfileFromItsArgumentAlone asserts that
// RANCHER_CLI_PROFILE naming another profile is ignored. The CLI checks a
// typed --profile against the argument before the command runs.
func TestDeleteProfileTakesTheProfileFromItsArgumentAlone(t *testing.T) {
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "acme", "https://acme.example.com", "", true)
	seedServer(t, dir, "beta", "https://beta.example.com", "", false)
	ref := func(name string) config.ServerRef {
		return config.ServerRef{Name: name, URL: "https://" + name + ".example.com"}
	}
	require.NoError(t, store.SetToken(ref("acme"), "a-id:a-secret"))
	require.NoError(t, store.SetToken(ref("beta"), "b-id:b-secret"))

	t.Setenv(config.EnvProfile, "beta")
	_, err := NewDeleteProfile(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"acme"}}, ui.Discard())
	require.NoError(t, err, "the variable is ignored beside the argument")
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.False(t, cfg.HasProfile("acme"))
	assert.True(t, cfg.HasProfile("beta"), "the profile the variable names is kept")
}

// TestDeleteProfileRefusesAProfileWhoseRecordIsOfAnotherVersion asserts that
// auth delete-profile of a profile whose identity record another version
// wrote (newer, and with no version) refuses with CONFIG_VERSION before any
// revoke or erase: the Rancher answers no DELETE, and the record, its
// keychain account and config.yaml are as they were.
func TestDeleteProfileRefusesAProfileWhoseRecordIsOfAnotherVersion(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		newer         bool
	}{
		{"a newer record", "version: 2", true},
		{"a record with no version", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newRecordVersionFixture(t)
			x.loggedIn("prod")
			snap := x.recordOfAnotherVersion("prod", tc.version)

			_, err := NewDeleteProfile(x.dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
			requireConfigVersion(t, err, "prod", tc.newer)
			assert.Empty(t, x.deleteRequests(), "no revoke and no delete")
			snap.assertUnchanged(t, x.dir)
		})
	}
}

// TestDeleteProfileRefusesACredentialsFileItCannotRead asserts that auth
// delete-profile under the file store refuses a credentials.yaml another
// version wrote with CONFIG_VERSION, and one whose version is not an integer
// or that keeps a name under the key of the other kind with VALIDATION,
// before any revoke or delete: the Rancher answers no DELETE, and config.yaml
// and credentials.yaml are unchanged.
func TestDeleteProfileRefusesACredentialsFileItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(x *recordVersionFixture) []byte
		code string
	}{
		{"version 3", func(x *recordVersionFixture) []byte { return x.credentialsVersion("version: 3") }, clierr.CodeConfigVersion},
		{"no version", func(x *recordVersionFixture) []byte { return x.credentialsVersion("") }, clierr.CodeConfigVersion},
		{"version 2.0", func(x *recordVersionFixture) []byte { return x.credentialsVersion("version: 2.0") }, clierr.CodeValidation},
		{"a name under the key of the other kind", (*recordVersionFixture).misplacedCredential, clierr.CodeValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newFileStoreFixture(t)
			creds := tc.edit(x)
			cfgBefore := mustReadFile(t, config.FilePath(x.dir))

			_, err := NewDeleteProfile(x.dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.code, ce.Code, clierr.ExpandRemedies(ce.Message, ""))
			assert.Contains(t, clierr.ExpandRemedies(ce.Message, ""), config.CredentialsFilePath(x.dir))
			assert.Empty(t, x.deleteRequests(), "no revoke and no delete")
			assert.Equal(t, cfgBefore, mustReadFile(t, config.FilePath(x.dir)), "config.yaml is unchanged")
			assert.Equal(t, creds, mustReadFile(t, config.CredentialsFilePath(x.dir)), "credentials.yaml is unchanged")
		})
	}
}
