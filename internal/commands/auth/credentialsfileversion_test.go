package auth

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

// newFileStoreFixture is a directory that declares the file store, on a
// Rancher with one local user, with prod logged in and its token stored in
// credentials.yaml.
func newFileStoreFixture(t *testing.T) *recordVersionFixture {
	t.Helper()
	x := newRecordVersionFixture(t)
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	cfg.CredentialStore = "file"
	require.NoError(t, cfg.Write())
	x.loggedIn("prod")
	return x
}

// credentialsVersion rewrites the version line of x's credentials.yaml to
// line and returns the file's bytes.
func (x *recordVersionFixture) credentialsVersion(line string) []byte {
	x.t.Helper()
	path := config.CredentialsFilePath(x.dir)
	b := mustReadFile(x.t, path)
	require.Equal(x.t, 1, strings.Count(string(b), "version: 2\n"), string(b))
	out := []byte(strings.Replace(string(b), "version: 2\n", line+"\n", 1))
	require.NoError(x.t, os.WriteFile(path, out, 0o600))
	return out
}

// TestALogoutRefusesACredentialsFileWhoseVersionIsNotAnInteger asserts that
// auth logout of a profile, and auth logout --all, under the file store with
// a credentials.yaml whose version is 2.0, refuse with VALIDATION in the form
// of a parse error of that file before any revoke or delete: the Rancher
// answers no DELETE, and config.yaml and credentials.yaml are as they were.
func TestALogoutRefusesACredentialsFileWhoseVersionIsNotAnInteger(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   cmdtest.Input
	}{
		{"by name", cmdtest.Input{Pos: []string{"prod"}}},
		{"--all", cmdtest.Input{Flag: map[string]bool{"all": true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newFileStoreFixture(t)
			creds := x.credentialsVersion("version: 2.0")
			cfgBefore := mustReadFile(t, config.FilePath(x.dir))

			_, err := NewLogout(x.dir).(runtime.ReadCommand).Execute(t.Context(), tc.in, ui.Discard())
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.True(t, strings.HasPrefix(clierr.ExpandRemedies(ce.Message, ""), "parsing "+config.CredentialsFilePath(x.dir)+": "), "the parse error form: %s", clierr.ExpandRemedies(ce.Message, ""))
			assert.Empty(t, x.deleteRequests(), "no revoke and no delete")
			assert.Equal(t, cfgBefore, mustReadFile(t, config.FilePath(x.dir)), "config.yaml is unchanged")
			assert.Equal(t, creds, mustReadFile(t, config.CredentialsFilePath(x.dir)), "credentials.yaml is unchanged")
		})
	}
}

// TestALoginRefusesACredentialsFileOfAnotherVersionBeforeItsSignIn asserts
// that auth login of a profile under the file store refuses a credentials.yaml
// another version wrote with CONFIG_VERSION, and one whose version is not an
// integer with VALIDATION, before it signs in: the Rancher answers no login,
// creates no token and gets no DELETE, and credentials.yaml is unchanged.
func TestALoginRefusesACredentialsFileOfAnotherVersionBeforeItsSignIn(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		code       string
	}{
		{"version 3", "version: 3", clierr.CodeConfigVersion},
		{"no version", "", clierr.CodeConfigVersion},
		{"version 2.0", "version: 2.0", clierr.CodeValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newFileStoreFixture(t)
			creds := x.credentialsVersion(tc.line)
			logins, before := x.f.LoginCount(), x.liveTokens()

			_, err := x.login("prod", "", nil)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.code, ce.Code, clierr.ExpandRemedies(ce.Message, ""))
			assert.Contains(t, clierr.ExpandRemedies(ce.Message, ""), config.CredentialsFilePath(x.dir))
			assert.Equal(t, logins, x.f.LoginCount(), "the refusal comes before the sign-in")
			assert.Equal(t, before, x.liveTokens(), "no token is created")
			assert.Empty(t, tokenDeletes(x.deleteRequests()), "and none is revoked")
			assert.Equal(t, creds, mustReadFile(t, config.CredentialsFilePath(x.dir)), "credentials.yaml is unchanged")
		})
	}
}

// misplacedCredential adds a kubectl login's name under the profiles key of
// x's credentials.yaml, as a hand edit could, and returns the file's bytes.
func (x *recordVersionFixture) misplacedCredential() []byte {
	x.t.Helper()
	path := config.CredentialsFilePath(x.dir)
	text := string(mustReadFile(x.t, path))
	head, rest, ok := strings.Cut(text, "profiles:\n")
	require.True(x.t, ok, text)
	indent := rest[:len(rest)-len(strings.TrimLeft(rest, " "))]
	out := []byte(head + "profiles:\n" + indent + config.ExecLoginPrefix + "stray: stray-id:stray-secret\n" + rest)
	require.NoError(x.t, os.WriteFile(path, out, 0o600))
	return out
}

// TestALogoutRefusesACredentialsFileWithANameUnderTheOtherKey asserts that
// auth logout of a profile, under the file store with a credentials.yaml that
// keeps a kubectl login's name under its profiles key, refuses with
// VALIDATION in the form of a parse error of that file before any revoke or
// delete: the Rancher answers no DELETE, and config.yaml and credentials.yaml
// are as they were.
func TestALogoutRefusesACredentialsFileWithANameUnderTheOtherKey(t *testing.T) {
	x := newFileStoreFixture(t)
	creds := x.misplacedCredential()
	cfgBefore := mustReadFile(t, config.FilePath(x.dir))

	_, err := NewLogout(x.dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.True(t, strings.HasPrefix(clierr.ExpandRemedies(ce.Message, ""), "parsing "+config.CredentialsFilePath(x.dir)+": "), "the parse error form: %s", clierr.ExpandRemedies(ce.Message, ""))
	assert.Empty(t, x.deleteRequests(), "no revoke and no delete")
	assert.Equal(t, cfgBefore, mustReadFile(t, config.FilePath(x.dir)), "config.yaml is unchanged")
	assert.Equal(t, creds, mustReadFile(t, config.CredentialsFilePath(x.dir)), "credentials.yaml is unchanged")
}
