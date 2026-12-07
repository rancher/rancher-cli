package kubeconfig

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/remedytest"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// hiddenRunesOwner is a recorded owner that holds a direction override, a
// zero-width space, a bell, a newline and the start of a remedy marker
// followed by the word the marker ends with.
var hiddenRunesOwner = "U/1" + string(rune(0x202e)) + string(rune(0x200b)) + "\a\n" + string(rune(0x2063)) + "rancher-x"

// userIDArg is the --user-id the exec entry's arguments carry right after
// its --name, "" when none follows it.
func userIDArg(t *testing.T, args []string) string {
	t.Helper()
	i := slices.Index(args, "--name")
	require.GreaterOrEqual(t, i, 0, "the exec entry names --name")
	if i+3 < len(args) && args[i+2] == "--user-id" {
		return args[i+3]
	}
	assert.NotContains(t, args, "--user-id", "--user-id, when written, follows --name")
	return ""
}

// TestKubeconfigWritesTheUserOfItsProfile asserts the exec entry of a
// profile's kubeconfig names, with --user-id after --name, the user the
// profile records - also when an entry named <current>-<id> holds another
// user's login, which the plugin then refuses, as the notice says - and that
// an environment-only session names the user the server reports for the
// token, whatever the login that answers the plugin's lookup records. Every
// other outcome of the lookup keeps its notice.
func TestKubeconfigWritesTheUserOfItsProfile(t *testing.T) {
	keyring.MockInit()
	plugin := config.Server{URL: recordsURL, Provenance: clierr.ProvenanceExecLogin}
	pluginOnly := withReuse(config.Config{PluginLogins: map[string]config.Server{"exec-login-r": plugin}})
	prodOfUser := map[string]config.Server{"prod": {URL: recordsURL, User: config.UserByID("u-prod")}}
	for _, tc := range []struct {
		name  string
		setup recordsSetup
		owner string
		// notice is a notice the run prints, "" for none to check.
		notice func(dir string) string
		// lines is how many notices the run prints, the machine line included.
		lines int
	}{
		{name: "the session's own login", setup: recordsSetup{cfg: prodCurrent(nil), loggedIn: []string{"prod"}}, owner: "u-prod", lines: 1},
		{name: "an entry named <current>-<id> holds another user's login", setup: recordsSetup{cfg: prodCurrent(map[string]config.Server{"prod-c-1": {URL: recordsURL}}), loggedIn: []string{"prod", "prod-c-1"}},
			owner: "u-prod", lines: 2,
			notice: func(dir string) string {
				return "kubectl's exec plugin will refuse this kubeconfig: profile 'prod-c-1' has the login of Rancher user 'u-prod-c-1', and this exec block names user 'u-prod' with --user-id; " +
					"pipe an API token of 'u-prod' to: rancher --config '" + dir + "' auth login 'prod-c-1' --token-stdin; " +
					"or regenerate the kubeconfig from a profile that has the login of 'u-prod' with: rancher --config '" + dir + "' --profile <name> kubeconfig --cluster 'c-1'"
			}},
		{name: "a run with no profile, the plugin login of the token's user answers",
			setup: recordsSetup{envURL: recordsURL, envToken: true, cfg: pluginOnly, loggedIn: []string{"exec-login-r"}, identity: "u-exec-login-r"},
			owner: "u-exec-login-r", lines: 2,
			notice: func(string) string {
				return "this kubeconfig authenticates through the kubectl login 'exec-login-r', not through RANCHER_CLI_TOKEN"
			}},
		{name: "a run with no profile, the plugin login records no owner",
			setup: recordsSetup{envURL: recordsURL, envToken: true, cfg: pluginOnly, loggedIn: []string{"exec-login-r"}, unowned: true},
			owner: stubTokenUser, lines: 2},
		{name: "no stored login answers", setup: recordsSetup{cfg: prodCurrent(prodOfUser)}, owner: "u-prod", lines: 2},
		{name: "the plugin refuses", setup: recordsSetup{cfg: prodCurrent(map[string]config.Server{"prod-c-1": {URL: "https://other.example.com"}}), loggedIn: []string{"prod"}}, owner: "u-prod", lines: 2},
		{name: "the store cannot be read", setup: recordsSetup{cfg: prodCurrent(prodOfUser), envToken: true, failRead: errors.New("keychain locked")}, owner: "u-prod", lines: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, lines, dir, err := runRecords(t, tc.setup)
			require.NoError(t, err)
			assert.Equal(t, tc.owner, userIDArg(t, e.Args))
			assert.Len(t, lines, tc.lines, lines)
			if tc.notice != nil {
				assert.Contains(t, lines, tc.notice(dir))
			}
		})
	}
}

// TestKubeconfigRefusesAProfileWhoseUserIsNotKnown asserts the kubeconfig of
// a profile that records no Rancher user, or one --user-id does not accept,
// is refused with VALIDATION and nothing is written: a profile with no user
// gets the piped login that gains one and the command that writes the
// kubeconfig again, whichever login would answer; a user --user-id does not
// accept, which a login cannot change, gets no command and is shown with
// escapes.
func TestKubeconfigRefusesAProfileWhoseUserIsNotKnown(t *testing.T) {
	keyring.MockInit()
	plugin := config.Server{URL: recordsURL, Provenance: clierr.ProvenanceExecLogin}
	noUser := func(dir string) string {
		return "profile 'prod' records no Rancher user; a kubeconfig names the profile's user with --user-id, and the exec plugin then uses no other user's login; " +
			"pipe an API token to: rancher --config '" + dir + "' auth login 'prod' --token-stdin; then write this kubeconfig again with: rancher --config '" + dir + "' --profile 'prod' kubeconfig --cluster 'c-1'"
	}
	for _, tc := range []struct {
		name    string
		setup   recordsSetup
		message func(dir string) string
		planted string
	}{
		{name: "the session's own login records no owner", setup: recordsSetup{cfg: prodCurrent(nil), loggedIn: []string{"prod"}, unowned: true}, message: noUser},
		{name: "no login at all", setup: recordsSetup{cfg: prodCurrent(nil)}, message: noUser},
		{name: "a plugin login of a user would answer", setup: recordsSetup{cfg: withReuse(prodCurrent(map[string]config.Server{"prod-c-1": {URL: recordsURL}, "exec-login-r": plugin})), loggedIn: []string{"exec-login-r"}},
			message: noUser},
		{name: "a user --user-id does not accept", setup: recordsSetup{cfg: prodCurrent(map[string]config.Server{"prod": {URL: recordsURL, User: config.UserByID("U/1")}}), loggedIn: []string{"prod"}, unowned: true},
			message: func(string) string {
				return "profile 'prod' records the user 'U/1', which --user-id does not accept; a kubeconfig names the profile's user with --user-id, and the exec plugin then uses no other user's login; no kubeconfig can be written for this user"
			}},
		{name: "a user with hidden runes", setup: recordsSetup{cfg: prodCurrent(map[string]config.Server{"prod": {URL: recordsURL, User: config.UserByID(hiddenRunesOwner)}}), loggedIn: []string{"prod"}, unowned: true},
			planted: hiddenRunesOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, dir, err := runRecords(t, tc.setup)
			require.Nil(t, e, "nothing is written")
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			text := runtime.IO{RemedyDir: dir}.ExpandText(ce.Message)
			if tc.message != nil {
				assert.Equal(t, tc.message(dir), text)
			}
			if tc.planted != "" {
				remedytest.AssertIDShownWithEscapes(t, ce.Message, tc.planted)
				assert.NotContains(t, text, "auth login")
			}
		})
	}
}

// TestKubeconfigWritesTheOwnerWithoutAPrompter asserts the lookup that
// decides --user-id runs when there is no prompter to print a notice to.
func TestKubeconfigWritesTheOwnerWithoutAPrompter(t *testing.T) {
	t.Setenv(config.EnvURL, "")
	t.Setenv(config.EnvToken, "")
	t.Setenv(config.EnvCredentialStore, "")
	dir := writeTestConfig(t, "")
	writeLoggedIn(t, dir)
	res, err := newTestCommand(dir, config.NewFileStore(dir), stubFactory{}).(runtime.ReadCommand).
		Execute(t.Context(), execInput{s: map[string]string{"cluster": "c-1"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, loggedInOwner, userIDArg(t, loadKubeconfig(t, res).AuthInfos["prod-c-1"].Exec.Args))
}

// TestKubeconfigRefusesANameAuthGetTokenRefuses asserts a --name that
// auth get-token would refuse - an environment-only session's host in the
// namespace of the --user-id cache slots, or of the legacy shim's - is
// never written: the run fails and names a login under an entry of
// another name, with the session's CA as a path, or the clause asking for
// one, naming RANCHER_CLI_CACERT as the holder, when the CA is inline.
func TestKubeconfigRefusesANameAuthGetTokenRefuses(t *testing.T) {
	keyring.MockInit()
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	pemCA := string(testCAPEM(t))
	require.NoError(t, os.WriteFile(caPath, []byte(pemCA), 0o600))
	for _, tc := range []struct {
		name, url, prefix, ca, caFlag, caClause string
	}{
		{"user-id:", "https://user-id:8443", "user-id:", "", "", ""},
		{"legacy:", "https://legacy:8443", "legacy:", "", "", ""},
		{"a CA path", "https://user-id:8443", "user-id:", caPath, " --cacert '" + caPath + "'", ""},
		{"an inline CA", "https://user-id:8443", "user-id:", pemCA, " " + config.CAFileArg("--cacert"), "RANCHER_CLI_CACERT carries the CA inline and --cacert needs a file; " + config.CAFileMeaning + "; "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, dir, err := runRecords(t, recordsSetup{envURL: tc.url, envToken: true, envCA: tc.ca})
			require.Nil(t, e, "nothing is written")
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			host := tc.url[len("https://"):]
			assert.Equal(t, "the kubeconfig's --name '"+host+"-c-1' would start with '"+tc.prefix+"', which auth get-token refuses; "+
				"<new-name> stands for a name of your choice; "+tc.caClause+"to log in under a profile of another name, pipe an API token to: rancher --config '"+dir+"' auth login <new-name> --url '"+tc.url+"'"+tc.caFlag+" --token-stdin; "+
				"then write this kubeconfig again with: rancher --config '"+dir+"' --profile <new-name> kubeconfig --cluster 'c-1'",
				runtime.IO{RemedyDir: dir}.ExpandText(ce.Message))
		})
	}
}
