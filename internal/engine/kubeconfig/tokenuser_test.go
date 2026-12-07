package kubeconfig

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestKubeconfigNamesTheTokenUserForARunWithNoProfile asserts the exec entry
// of a run with no profile - RANCHER_CLI_URL and RANCHER_CLI_TOKEN only, or
// RANCHER_CLI_URL moved away from the stored server - names, with --user-id,
// the user the server reports for the token, read once; and that a profile's
// run names the profile's user and reads nothing.
func TestKubeconfigNamesTheTokenUserForARunWithNoProfile(t *testing.T) {
	keyring.MockInit()
	prodOfUser := map[string]config.Server{"prod": {URL: recordsURL, User: config.UserByID("u-prod")}}
	for _, tc := range []struct {
		name    string
		envURL  string
		cfg     config.Config
		envTok  bool
		entry   string
		user    string
		reads   int32
		profile bool
	}{
		{name: "environment only", envURL: "https://env.example.com", envTok: true, entry: "env.example.com-c-1", user: "user-x", reads: 1},
		{name: "RANCHER_CLI_URL moved away from the stored server", envURL: "https://env.example.com", envTok: true, cfg: prodCurrent(prodOfUser),
			entry: "env.example.com-c-1", user: "user-x", reads: 1},
		{name: "a profile", cfg: prodCurrent(prodOfUser), entry: "prod-c-1", user: "u-prod", reads: 0, profile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(config.EnvURL, tc.envURL)
			t.Setenv(config.EnvCACert, "")
			t.Setenv(config.EnvCredentialStore, "")
			t.Setenv(config.EnvToken, "")
			if tc.envTok {
				t.Setenv(config.EnvToken, "env-token")
			}
			dir := t.TempDir()
			cfg := tc.cfg
			cfg.SetPath(config.FilePath(dir))
			require.NoError(t, cfg.Write())
			if tc.profile {
				require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "prod", URL: recordsURL}, "tok-prod"))
			}
			var reads atomic.Int32
			res, err := newTestCommand(dir, config.NewFileStore(dir), stubFactory{identity: "user-x", identityReads: &reads}).(runtime.ReadCommand).
				Execute(t.Context(), execInput{s: map[string]string{"cluster": "c-1"}}, ui.Discard())
			require.NoError(t, err)
			ai, ok := loadKubeconfig(t, res).AuthInfos[tc.entry]
			require.True(t, ok, "the exec entry %s", tc.entry)
			assert.Equal(t, tc.user, userIDArg(t, ai.Exec.Args))
			assert.Equal(t, tc.reads, reads.Load())
		})
	}
}

// TestKubeconfigWritesNothingWhenTheTokenUserCannotBeRead asserts a run with
// no profile whose read of the token's user fails, or names a user --user-id
// does not accept, is refused before anything is written or printed: a
// failed read keeps its code, and the message says no kubeconfig was written.
// A read the server forbids (RBAC) names the two ways to a file: a token of a
// user who can read itself, or a login to a profile and the kubeconfig
// written from it with RANCHER_CLI_URL and RANCHER_CLI_TOKEN unset, since a
// run with --profile is refused while the token variable is set; no other
// refusal names them.
func TestKubeconfigWritesNothingWhenTheTokenUserCannotBeRead(t *testing.T) {
	keyring.MockInit()
	denied := clierr.New(clierr.CodeAuth, "the server refused the token")
	plain := errors.New("connection reset")
	forbidden := clierr.New(clierr.CodeRBAC, `selfusers.ext.cattle.io is forbidden: User "u-ro" cannot create resource "selfusers"`)
	for _, tc := range []struct {
		name     string
		user     string
		readErr  error
		code     string
		contains string
	}{
		{name: "a read the server forbids", readErr: forbidden, code: clierr.CodeRBAC,
			contains: `reading the Rancher user of the token: selfusers.ext.cattle.io is forbidden: User "u-ro" cannot create resource "selfusers"; ` +
				"a kubeconfig names that user with --user-id, and no kubeconfig was written; " +
				"use a token of a Rancher user who can read itself (the global roles user and user-base allow it), " +
				"or, with RANCHER_CLI_URL and RANCHER_CLI_TOKEN unset, log in to a profile and write the kubeconfig from it; <new-name> stands for a name of your choice: " +
				"rancher auth login <new-name> --url 'https://env.example.com'; then rancher --profile <new-name> kubeconfig --cluster 'c-1'"},
		{name: "an AUTH refusal of the read", readErr: denied, code: clierr.CodeAuth,
			contains: "reading the Rancher user of the token: the server refused the token; a kubeconfig names that user with --user-id, and no kubeconfig was written"},
		{name: "a read that fails with a plain error", readErr: plain, code: clierr.From(plain).Code,
			contains: "reading the Rancher user of the token: connection reset; a kubeconfig names that user with --user-id, and no kubeconfig was written"},
		{name: "a user --user-id does not accept", user: "U/1", code: clierr.CodeValidation,
			contains: "the server names the token's user 'U/1', which --user-id does not accept; no kubeconfig was written"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(config.EnvURL, "https://env.example.com")
			t.Setenv(config.EnvCACert, "")
			t.Setenv(config.EnvCredentialStore, "")
			t.Setenv(config.EnvToken, "env-token")
			dir := t.TempDir()
			var notices bytes.Buffer
			p := ui.New(&notices, nil, true, false)
			res, err := newTestCommand(dir, config.NewFileStore(dir), stubFactory{identity: tc.user, identityErr: tc.readErr,
				resolveErr: errors.New("no cluster is resolved after a refused read")}).(runtime.ReadCommand).
				Execute(t.Context(), execInput{s: map[string]string{"cluster": "c-1"}}, p)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			msg := clierr.RemedyOpenersToWord(ce.Message)
			assert.Contains(t, msg, tc.contains)
			if tc.code != clierr.CodeRBAC {
				assert.NotContains(t, msg, "can read itself", "only a forbidden read names another token")
			}
			assert.Equal(t, tc.code, ce.Code)
			assert.Empty(t, ce.Hint)
			assert.Nil(t, res.RawBytes, "no kubeconfig is written")
			assert.Empty(t, notices.String(), "nothing is printed")
		})
	}
	reference, err := os.ReadFile(filepath.Join("..", "..", "..", "REFERENCE.md"))
	require.NoError(t, err)
	assert.Contains(t, strings.Join(strings.Fields(string(reference)), " "),
		"or, with `RANCHER_CLI_URL` and `RANCHER_CLI_TOKEN` unset (a run with `--profile` is refused while `RANCHER_CLI_TOKEN` is set), `rancher auth login <new-name> --url <url>`, then `rancher --profile <new-name> kubeconfig` from that profile.",
		"REFERENCE.md names the profile's way with the variables unset, as the message does")
}

// TestKubeconfigAuthProviderOfARunWithNoProfileIsTheTokenUsersLogin
// asserts a run with no profile names, with --auth-provider, the auth config
// the stored login the exec plugin will use records, only when that login
// records the user the server reports for the token.
func TestKubeconfigAuthProviderOfARunWithNoProfileIsTheTokenUsersLogin(t *testing.T) {
	keyring.MockInit()
	plugin := config.Server{URL: recordsURL, Provenance: clierr.ProvenanceExecLogin}
	pluginOnly := withReuse(config.Config{PluginLogins: map[string]config.Server{"exec-login-r": plugin}})
	for _, tc := range []struct {
		name, identity, config string
	}{
		{name: "the login of the token's user", identity: "u-exec-login-r", config: "corp-ldap"},
		{name: "another user's login", identity: "u-other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, _, err := runRecords(t, recordsSetup{envURL: recordsURL, envToken: true, cfg: pluginOnly, loggedIn: []string{"exec-login-r"},
				authConfig: "corp-ldap", identity: tc.identity})
			require.NoError(t, err)
			assert.Equal(t, tc.identity, userIDArg(t, e.Args))
			assert.Equal(t, tc.config, authProviderArg(t, e.Args))
		})
	}
}
