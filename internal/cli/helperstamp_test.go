package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/credhelper"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// helperGetWrite is one write the fake credential helper makes during a get.
type helperGetWrite struct {
	Path   string `json:"path"`
	Data   string `json:"data,omitempty"`
	Remove bool   `json:"remove,omitempty"`
}

// helperGetSteps is the fake helper's FAKEHELPER_ON_GET steps: each get makes
// the first, which is then dropped unless it repeats.
type helperGetSteps []struct {
	Repeat bool             `json:"repeat"`
	Writes []helperGetWrite `json:"writes"`
}

// stampedConfig is config.yaml as this version writes it for the directory's
// profiles prod (the default) and qa under the fake credential helper, with
// the binding stamp stamp; change edits the config first.
func stampedConfig(t *testing.T, v *versionDirectory, stamp string, change func(c *config.Config)) string {
	t.Helper()
	other := t.TempDir()
	c := &config.Config{CredentialStore: "exec:fake", DefaultProfile: "prod", Profiles: map[string]config.Server{}}
	c.SetEntry("prod", config.Server{URL: v.url, Provenance: "derived", CacheBindingID: "0123456789abcdef0123456789abcdef"})
	c.SetEntry("qa", config.Server{URL: v.url, Provenance: "derived", CacheBindingID: "fedcba9876543210fedcba9876543210"})
	if change != nil {
		change(c)
	}
	c.SetPath(config.FilePath(other))
	require.NoError(t, c.Write())
	written, ok := config.ReadBindingStamp(other)
	require.True(t, ok)
	b, err := os.ReadFile(config.FilePath(other))
	require.NoError(t, err)
	return strings.Replace(string(b), written, stamp, 1)
}

// helperState is the fake helper's state file holding token for prod.
func helperState(t *testing.T, url, token string) string {
	t.Helper()
	u, err := credhelper.CanonicalServerURL(url)
	require.NoError(t, err)
	b, err := json.Marshal(map[string]any{"creds": map[string]string{u + "\nprod": token}})
	require.NoError(t, err)
	return string(b)
}

// TestACommandResolvesOnceMoreWhenConfigChangesDuringAHelperRead asserts,
// through a command, what happens when config.yaml changes between the
// command's load and the end of its credential helper get: the token is
// dropped before any request carries it and config.yaml is loaded again. An
// earlier version's file is refused with CONFIG_VERSION, also when that login
// wrote its binding stamp before the command's load; a login of another
// profile goes on with prod's token; a renewal of prod goes on with the token
// the second get returns, never the first; a delete of the profile the run
// names is not found, with the profiles as candidates; a second change
// during the second get is the retryable CONFLICT. The profile object of the
// envelope follows the config.yaml the connection was resolved from: after
// the second load it names the profile as that file has it, through the
// client factory and through auth status, and the object of a profile the
// second load no longer finds is the name-only one of an unknown name.
func TestACommandResolvesOnceMoreWhenConfigChangesDuringAHelperRead(t *testing.T) {
	const (
		first   = "prod-id:first-secret"
		renewed = "prod-id:renewed-secret"
		earlier = "earlier-id:earlier-secret"
		moved   = "abababababababababababababababab"
		// movedAgain is the stamp a second write during the second get
		// leaves.
		movedAgain = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
		current    = "0101010101010101010101010101010a"
	)
	rows := []struct {
		name    string
		profile string
		steps   func(t *testing.T, v *versionDirectory) helperGetSteps
		code    string
		sent    string
		// stampFirst writes the binding stamp moved before the command runs;
		// the steps make the rest of that write during the get.
		stampFirst bool
	}{
		{name: "an earlier version's login", code: clierr.CodeConfigVersion, steps: func(t *testing.T, v *versionDirectory) helperGetSteps {
			t.Helper()
			return helperGetSteps{{Writes: []helperGetWrite{
				{Path: config.BindingStampPath(v.dir), Data: moved + "\n"},
				{Path: config.FilePath(v.dir), Data: "credentialStore: exec:fake\ncurrentServer: prod\nservers:\n  prod:\n    url: " + v.url + "\n"},
			}}}
		}},
		{name: "an earlier version's login whose stamp came before the load", stampFirst: true, code: clierr.CodeConfigVersion, steps: func(t *testing.T, v *versionDirectory) helperGetSteps {
			t.Helper()
			return helperGetSteps{{Writes: []helperGetWrite{
				{Path: config.FilePath(v.dir), Data: "credentialStore: exec:fake\ncurrentServer: prod\nservers:\n  prod:\n    url: " + v.url + "\n"},
				{Path: os.Getenv("FAKEHELPER_STATE"), Data: helperState(t, v.url, earlier)},
			}}}
		}},
		{name: "a login of another profile", sent: first, steps: func(t *testing.T, v *versionDirectory) helperGetSteps {
			t.Helper()
			return helperGetSteps{{Writes: []helperGetWrite{
				{Path: config.BindingStampPath(v.dir), Data: moved + "\n"},
				{Path: config.FilePath(v.dir), Data: stampedConfig(t, v, moved, func(c *config.Config) {
					c.SetEntry("staging", config.Server{URL: "https://staging.example.com"})
				})},
			}}}
		}},
		{name: "a renewal of the profile", sent: renewed, steps: func(t *testing.T, v *versionDirectory) helperGetSteps {
			t.Helper()
			return helperGetSteps{
				{Writes: []helperGetWrite{
					{Path: config.BindingStampPath(v.dir), Data: moved + "\n"},
					{Path: config.FilePath(v.dir), Data: stampedConfig(t, v, moved, func(c *config.Config) {
						s := c.Entry("prod")
						s.CacheBindingID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
						c.SetEntry("prod", s)
					})},
				}},
				{Writes: []helperGetWrite{{Path: os.Getenv("FAKEHELPER_STATE"), Data: helperState(t, v.url, renewed)}}},
			}
		}},
		{name: "a delete of the profile", profile: "prod", code: clierr.CodeNotFound, steps: func(t *testing.T, v *versionDirectory) helperGetSteps {
			t.Helper()
			return helperGetSteps{{Writes: []helperGetWrite{
				{Path: config.BindingStampPath(v.dir), Data: moved + "\n"},
				{Path: config.FilePath(v.dir), Data: stampedConfig(t, v, moved, func(c *config.Config) {
					delete(c.Profiles, "prod")
					c.DefaultProfile = ""
				})},
			}}}
		}},
		{name: "a second change during the second get", code: clierr.CodeConflict, steps: func(t *testing.T, v *versionDirectory) helperGetSteps {
			t.Helper()
			return helperGetSteps{
				{Writes: []helperGetWrite{{Path: config.BindingStampPath(v.dir), Data: moved + "\n"}}},
				{Writes: []helperGetWrite{{Path: config.BindingStampPath(v.dir), Data: movedAgain + "\n"}}},
			}
		}},
	}
	lines := map[string][]string{"get cluster": {"get", "cluster", "a1", "-o", "json"}, "auth status": {"auth", "status", "-o", "json"}}
	for _, tc := range rows {
		for line, words := range lines {
			if line == "auth status" && tc.name != "a renewal of the profile" && tc.name != "a delete of the profile" {
				continue
			}
			t.Run(tc.name+"/"+line, func(t *testing.T) {
				resolvesOnceMore(t, tc.name, tc.profile, tc.code, tc.sent, tc.stampFirst, line, words, func(t *testing.T, v *versionDirectory) []byte {
					t.Helper()
					b, err := json.Marshal(tc.steps(t, v))
					require.NoError(t, err)
					return b
				})
			})
		}
	}
}

// resolvesOnceMore is one row of
// TestACommandResolvesOnceMoreWhenConfigChangesDuringAHelperRead.
func resolvesOnceMore(t *testing.T, name, profile, wantCode, sent string, stampFirst bool, line string, words []string, steps func(t *testing.T, v *versionDirectory) []byte) {
	t.Helper()
	const (
		first   = "prod-id:first-secret"
		earlier = "earlier-id:earlier-secret"
		moved   = "abababababababababababababababab"
		current = "0101010101010101010101010101010a"
	)
	tc := struct {
		profile, code, sent string
		stampFirst          bool
	}{profile, wantCode, sent, stampFirst}
	restoreRawArgv(t)
	helperDir := cmdtest.BuildFakeHelper(t)
	v := newVersionEnvironment(t)
	t.Setenv("PATH", helperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEHELPER_MODE", "ok")
	state := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("FAKEHELPER_STATE", state)
	t.Setenv(config.EnvCredentialStore, "")
	require.NoError(t, os.Remove(config.CredentialsFilePath(v.dir)))
	require.NoError(t, os.WriteFile(state, []byte(helperState(t, v.url, first)), 0o600))
	require.NoError(t, os.WriteFile(config.BindingStampPath(v.dir), []byte(current+"\n"), 0o600))
	v.write(t, stampedConfig(t, v, current, nil))
	b := steps(t, v)
	onGet := filepath.Join(t.TempDir(), "on-get.json")
	require.NoError(t, os.WriteFile(onGet, b, 0o600))
	t.Setenv("FAKEHELPER_ON_GET", onGet)
	if tc.stampFirst {
		require.NoError(t, os.WriteFile(config.BindingStampPath(v.dir), []byte(moved+"\n"), 0o600))
	}

	argv := words
	if tc.profile != "" {
		argv = append([]string{"--profile", tc.profile}, argv...)
	}
	stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
	if env, ok := envelopeObject(stdout, stderr, code); ok && tc.code != clierr.CodeConfigVersion {
		obj, _ := env["profile"].(map[string]any)
		switch {
		case tc.code == clierr.CodeNotFound:
			assert.Equal(t, map[string]any{"name": "prod", "chosenBy": "flag"}, obj, "the name-only object of a profile the second load does not find: %s%s", stdout, stderr)
		case name == "a renewal of the profile" && line == "get cluster" && code == 0:
			assert.Equal(t, map[string]any{"name": "prod", "credential": map[string]any{"source": "helper", "helper": "fake"}}, obj, "%s", stdout)
		default:
			require.NotNil(t, obj, "%s%s", stdout, stderr)
			assert.Equal(t, "prod", obj["name"], "%s%s", stdout, stderr)
		}
	}
	if line == "auth status" {
		return
	}
	if tc.code == "" {
		assert.True(t, v.sentBearer(tc.sent), "a request carries %s: exit %d: %s", tc.sent, code, stderr)
		if tc.sent != first {
			assert.False(t, v.sentBearer(first), "the token of the first get is never sent")
		}
		return
	}
	require.NotZero(t, code)
	var env struct {
		Data struct {
			Error struct {
				Code       string             `json:"code"`
				Retryable  bool               `json:"retryable"`
				Candidates []clierr.Candidate `json:"candidates"`
			} `json:"error"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(stderr), &env), stderr)
	assert.Equal(t, tc.code, env.Data.Error.Code, stderr)
	assert.False(t, v.sentBearer(first), "no request carries the dropped token")
	assert.False(t, v.sentBearer(earlier), "no request carries the earlier version's token")
	switch tc.code {
	case clierr.CodeConfigVersion:
		assert.Equal(t, 15, code)
	case clierr.CodeConflict:
		assert.True(t, env.Data.Error.Retryable)
	case clierr.CodeNotFound:
		assert.True(t, slices.ContainsFunc(env.Data.Error.Candidates, func(c clierr.Candidate) bool { return c.ID == "qa" }), stderr)
	}
}

// helperStampEnvironment is the version environment with config.yaml of this
// version under the fake credential helper, which holds token for prod, and
// the stamp file holding the stamp config.yaml carries.
func helperStampEnvironment(t *testing.T, token string) *versionDirectory {
	t.Helper()
	const current = "0101010101010101010101010101010a"
	helperDir := cmdtest.BuildFakeHelper(t)
	v := newVersionEnvironment(t)
	t.Setenv("PATH", helperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEHELPER_MODE", "ok")
	t.Setenv("FAKEHELPER_ON_GET", "")
	state := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("FAKEHELPER_STATE", state)
	t.Setenv(config.EnvCredentialStore, "")
	require.NoError(t, os.Remove(config.CredentialsFilePath(v.dir)))
	require.NoError(t, os.WriteFile(state, []byte(helperState(t, v.url, token)), 0o600))
	require.NoError(t, os.WriteFile(config.BindingStampPath(v.dir), []byte(current+"\n"), 0o600))
	v.write(t, stampedConfig(t, v, current, nil))
	return v
}

// TestACommandRefusesAHelperTokenUntilALoginWhileTheStampFileDisagrees
// asserts, through a command, that while the binding stamp file and
// config.yaml disagree with nothing moving - a config write that failed after
// its stamp write, a damaged stamp file, an absent one, a config.yaml with no
// bindingStamp - every run refuses the helper's token with the refusal of its
// own: CONFLICT, not retryable, the login of the profile as its hint, and no
// request carries the token. The login the remedy names reads no helper
// credential and rewrites both files; the run after it sends the new token.
func TestACommandRefusesAHelperTokenUntilALoginWhileTheStampFileDisagrees(t *testing.T) {
	const (
		stored = "prod-id:stored-secret"
		fresh  = "prod-id:fresh-secret"
	)
	for _, tc := range []struct {
		name  string
		state func(t *testing.T, v *versionDirectory)
	}{
		{"a config write that failed after its stamp write", func(t *testing.T, v *versionDirectory) {
			t.Helper()
			require.NoError(t, os.WriteFile(config.BindingStampPath(v.dir), []byte("abababababababababababababababab\n"), 0o600))
		}},
		{"a damaged stamp file", func(t *testing.T, v *versionDirectory) {
			t.Helper()
			require.NoError(t, os.WriteFile(config.BindingStampPath(v.dir), []byte("not a stamp\n"), 0o600))
		}},
		{"an absent stamp file", func(t *testing.T, v *versionDirectory) {
			t.Helper()
			require.NoError(t, os.Remove(config.BindingStampPath(v.dir)))
		}},
		{"a config.yaml with no bindingStamp", func(t *testing.T, v *versionDirectory) {
			t.Helper()
			b, err := os.ReadFile(config.FilePath(v.dir))
			require.NoError(t, err)
			var kept []string
			for line := range strings.SplitSeq(string(b), "\n") {
				if !strings.HasPrefix(line, "bindingStamp:") {
					kept = append(kept, line)
				}
			}
			v.write(t, strings.Join(kept, "\n"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restoreRawArgv(t)
			v := helperStampEnvironment(t, stored)
			tc.state(t, v)
			for range 2 {
				_, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"get", "cluster", "a1", "-o", "json"})
				require.NotZero(t, code, stderr)
				var env struct {
					Data struct {
						Error struct {
							Code      string `json:"code"`
							Message   string `json:"message"`
							Hint      string `json:"hint"`
							Retryable bool   `json:"retryable"`
						} `json:"error"`
					} `json:"data"`
				}
				require.NoError(t, json.Unmarshal([]byte(stderr), &env), stderr)
				assert.Equal(t, clierr.CodeConflict, env.Data.Error.Code, stderr)
				assert.False(t, env.Data.Error.Retryable, "running the command again gives the same refusal")
				assert.Contains(t, env.Data.Error.Message, "does not match config.yaml")
				assert.Contains(t, env.Data.Error.Hint, "auth login 'prod'")
				assert.False(t, v.sentBearer(stored), "no request carries the helper's token")
			}

			_, stderr, code := runProfileWithStdin(t, []string{"auth", "login", "prod", "--token-stdin", "--no-verify"}, fresh+"\n")
			require.Zero(t, code, stderr)
			// The test server answers every request with an empty list: the
			// run gets past its credential and fails on the answer's shape.
			_, stderr, _ = runCaptured(t, mustBuildRoot(t), []string{"get", "cluster", "a1", "-o", "json"})
			assert.True(t, v.sentBearer(fresh), "the run after the login sends the token it stored: %s", stderr)
			assert.False(t, v.sentBearer(stored))
		})
	}
}
