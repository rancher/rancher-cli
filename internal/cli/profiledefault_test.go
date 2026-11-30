package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noDefaultEnv writes cfg as the config directory of the run and clears the
// variables that name a server, a token or a profile.
func noDefaultEnv(t *testing.T, cfg *config.Config) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("APPDATA", home)
	t.Setenv("LOCALAPPDATA", home)
	dir := t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	t.Setenv(config.EnvCredentialStore, "file")
	for _, name := range []string{config.EnvURL, config.EnvToken, config.EnvProfile, config.EnvCACert} {
		t.Setenv(name, "")
	}
	t.Chdir(t.TempDir())
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	return dir
}

// requiredFlagWords is one value for each flag of the command the manifest
// marks required: the first enum value, true for a bool flag, a plain word
// otherwise.
func requiredFlagWords(c runtime.SchemaCommand) []string {
	var out []string
	for _, f := range c.Flags {
		if !f.Required {
			continue
		}
		switch {
		case f.Type == "bool":
			out = append(out, "--"+f.Name)
		case len(f.Enum) > 0:
			out = append(out, "--"+f.Name, f.Enum[0])
		default:
			out = append(out, "--"+f.Name, "x")
		}
	}
	return out
}

// noDefaultRetries are the refusals that a command of the checked class gives
// before it connects when a flag it needs is missing, each with the words that
// supply the flag; the run is repeated with them.
var noDefaultRetries = []struct {
	prefix string
	words  []string
}{
	{"a patch is required", []string{"--patch", "{}", "--type", "merge"}},
	{"--namespace is required", []string{"--namespace", "default"}},
	{"--namespace, or --project with --cluster, is required", []string{"--namespace", "default"}},
	{"--cluster is required when you give", []string{"--cluster", "c-1"}},
	{"a scope is required", []string{"--cluster", "c-1"}},
	{"--cluster or --all-clusters is required", []string{"--cluster", "c-1"}},
}

// noDefaultMisses are the commands of the checked class that still fail with
// VALIDATION before they resolve a connection after the retries, each with the
// reason.
var noDefaultMisses = map[string]string{
	"create password-change-request": "needs a password on stdin",
	"create user":                    "needs a password on stdin",
	"create secret":                  "needs --namespace or --project, and the data of the secret",
	"create resource":                "reads a manifest file",
	"create cluster":                 "needs --machine-config for a node-driver cluster",
	"cluster scale":                  "needs a number for --nodes",
	"cluster set-autoscaling":        "needs integers for --min and --max",
	"cluster set-upgrade-strategy":   "needs a flag that sets the upgrade strategy",
	"extension add-repository":       "accepts only the Rancher extension repositories",
	"patch cloud-credential":         "needs --set, --from-file, --display-name or --description",
	"patch management-node":          "refuses a patch: a node is drained, not patched",
	"patch role":                     "refuses a patch: the CLI does not change Kubernetes RBAC objects",
	"patch rolebinding":              "refuses a patch: the CLI does not change Kubernetes RBAC objects",
	"patch clusterrole":              "refuses a patch: the CLI does not change Kubernetes RBAC objects",
	"patch clusterrolebinding":       "refuses a patch: the CLI does not change Kubernetes RBAC objects",
	"patch authconfig":               "refuses a patch: auth configs are read-only",
	"patch etcd-snapshot":            "refuses a patch: Rancher manages etcd snapshot objects",
	"patch clusterrepo":              "refuses a patch: the CLI does not change repositories",
	"patch app":                      "refuses a patch: Rancher manages app objects",
	"patch operation":                "refuses a patch: Rancher manages operation objects",
	"patch uiplugin":                 "refuses a patch: the chart of an extension creates the UIPlugin",
	"patch management-token":         "refuses a patch: Rancher sets the token fields itself",
	"patch clusterregistrationtoken": "refuses a patch: a cluster registration token is read-only",
}

// TestEveryCommandThatActsWithAProfileFailsWithNoDefaultProfileOrNotLoggedIn
// asserts, for every command of the checked class run with its required
// flags and no --profile, in a directory with no entry (NOT_LOGGED_IN), with
// one plugin login entry and with two (NOT_LOGGED_IN, no candidates, no
// auth set-default-profile), with entries and no default or a default that names no
// entry (NO_DEFAULT_PROFILE at exit 2, the entries as candidates cut at 10,
// --profile first among the remedies, the dangling name in the message), and
// with exactly one entry (that entry named in the three remedies, no hint).
func TestEveryCommandThatActsWithAProfileFailsWithNoDefaultProfileOrNotLoggedIn(t *testing.T) {
	restoreRawArgv(t)
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	m := wr.reg.Schema("v-test", config.MinRancherVersion)
	byName := map[string]runtime.SchemaCommand{}
	for _, c := range m.Commands {
		byName[c.Name] = c
	}
	srv := "https://rancher.example.test"
	entries := func(names ...string) map[string]config.Server {
		out := map[string]config.Server{}
		for _, n := range names {
			out[n] = config.Server{URL: srv}
		}
		return out
	}
	many := make([]string, 0, 12)
	for i := range 12 {
		many = append(many, fmt.Sprintf("p%02d", i))
	}
	rows := []struct {
		name    string
		cfg     config.Config
		code    string
		contain []string
		absent  []string
		cands   int
	}{
		{"no entry", config.Config{}, clierr.CodeNotLoggedIn, []string{"auth login --url <url>"}, []string{"set-default-profile"}, 0},
		{"one exec plugin login entry", config.Config{Servers: entries(config.ExecLoginPrefix + "x")}, clierr.CodeNotLoggedIn, []string{"the exec plugin's own login entry"}, []string{"set-default-profile"}, 0},
		{"two plugin login entries", config.Config{Servers: entries(config.ExecLoginPrefix+"x", config.ExecLoginPrefix+"y")}, clierr.CodeNotLoggedIn, []string{"every server entry is the exec plugin's own login entry", "auth login <name> --url <url>"}, []string{"set-default-profile"}, 0},
		{"entries and no default", config.Config{Servers: entries("alpha", "beta")}, clierr.CodeNoDefaultProfile, []string{"no default profile; the profiles are the server entries alpha, beta; name one with --profile <name>", "auth set-default-profile <name>", "auth login <name> --default"}, nil, 2},
		{"a default that names no entry", config.Config{CurrentServer: "ghost", Servers: entries("alpha", "beta")}, clierr.CodeNoDefaultProfile, []string{"the default is 'ghost', and no profile has that name", "the profiles are the server entries alpha, beta"}, nil, 2},
		{"twelve entries", config.Config{Servers: entries(many...)}, clierr.CodeNoDefaultProfile, []string{"and 2 more"}, nil, 10},
		{"one entry", config.Config{Servers: entries("alpha")}, clierr.CodeNoDefaultProfile, []string{"the only profile is 'alpha'; name it with --profile 'alpha'", "auth set-default-profile 'alpha'", "auth login 'alpha' --default"}, nil, 1},
		{"one entry and a plugin login entry", config.Config{Servers: entries("alpha", config.ExecLoginPrefix+"x")}, clierr.CodeNoDefaultProfile, []string{"the only profile is 'alpha'"}, []string{config.ExecLoginPrefix + "x'"}, 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			noDefaultEnv(t, &row.cfg)
			checked := 0
			missed := map[string]bool{}
			for _, c := range profileCommands(t) {
				if c.class != profileChecked {
					continue
				}
				sc := byName[c.name]
				jsonWords := []string{"-o", "json"}
				if !(runtime.OutputPolicy{AllowedFormats: sc.OutputPolicy}).Allows("json") {
					jsonWords = nil
				}
				var extra []string
				var stderr string
				var ce cliError
				var code int
				for range len(noDefaultRetries) + 1 {
					argv := slices.Concat(c.words, requiredFlagWords(sc), extra, jsonWords)
					_, stderr, code = runCaptured(t, mustBuildRoot(t), argv)
					ce = renderedErrorAny(t, stderr)
					retry := slices.IndexFunc(noDefaultRetries, func(r struct {
						prefix string
						words  []string
					}) bool {
						return ce.Code == clierr.CodeValidation && strings.HasPrefix(ce.Message, r.prefix) && !slices.Contains(extra, r.words[0])
					})
					if retry < 0 {
						break
					}
					extra = append(extra, noDefaultRetries[retry].words...)
				}
				argv := slices.Concat(c.words, requiredFlagWords(sc), extra, jsonWords)
				if reason, miss := noDefaultMisses[c.name]; miss {
					assert.Equal(t, clierr.CodeValidation, ce.Code, "%s is listed as a miss (%s) and no longer is: remove it; rancher %v: %s", c.name, reason, argv, stderr)
					missed[c.name] = true
					continue
				}
				if !assert.Equal(t, row.code, ce.Code, "rancher %v: %s", argv, stderr) {
					continue
				}
				assert.Equal(t, 2, code, "rancher %v", argv)
				plain := clierr.RemedyOpenersToWord(ce.Message)
				for _, want := range row.contain {
					assert.Contains(t, plain, want, "rancher %v", argv)
				}
				for _, no := range row.absent {
					assert.NotContains(t, plain+ce.Hint, no, "rancher %v", argv)
				}
				if row.code == clierr.CodeNoDefaultProfile {
					assert.Empty(t, ce.Hint, "no hint command: it would contain auth set-default-profile")
				}
				checked++
			}
			for name := range noDefaultMisses {
				assert.True(t, missed[name], "%s is listed as a miss and is no command of the checked class: remove it", name)
			}
			assert.Greater(t, checked, 200, "more than 200 commands reach the refusal")
			t.Logf("%d commands reach the refusal, %d are listed as misses", checked, len(missed))
		})
	}
}

// TestAuthLoginWithNoNameInADirectoryOfPluginLoginEntries asserts that
// auth login with no name, no --url and no profile, in a directory whose only
// entries are the exec plugin's own login entries (one, and two), fails with
// NOT_LOGGED_IN at exit 2 that says every server entry is a plugin login
// entry, names the login command that creates an entry of the reader's own
// and lists no candidates; it is never AMBIGUOUS_SELECTION.
func TestAuthLoginWithNoNameInADirectoryOfPluginLoginEntries(t *testing.T) {
	restoreRawArgv(t)
	srv := "https://rancher.example.test"
	for name, entries := range map[string][]string{
		"one":  {config.ExecLoginPrefix + "x"},
		"two":  {config.ExecLoginPrefix + "x", config.ExecLoginPrefix + "y"},
		"none": nil,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Config{Servers: map[string]config.Server{}}
			for _, n := range entries {
				cfg.Servers[n] = config.Server{URL: srv}
			}
			noDefaultEnv(t, &cfg)
			_, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"auth", "login", "-o", "json"})
			ce := renderedError(t, "json", stderr)
			assert.Equal(t, 2, code, stderr)
			assert.Equal(t, clierr.CodeNotLoggedIn, ce.Code, stderr)
			assert.NotContains(t, stderr, "candidates")
			if len(entries) > 0 {
				assert.Contains(t, clierr.RemedyOpenersToWord(ce.Message), "auth login ")
			}
		})
	}
}

// renderedErrorAny reads the error envelope a run wrote, or the text form's
// code when the run printed no JSON.
func renderedErrorAny(t *testing.T, stderr string) cliError {
	t.Helper()
	if strings.HasPrefix(strings.TrimSpace(stderr), "{") {
		return renderedError(t, "json", stderr)
	}
	return renderedError(t, "", stderr)
}

// bareProfileFixture is the profile fixture with every entry removed from the
// config file: a bare install that reaches the test server.
func bareProfileFixture(t *testing.T) *profileFixture {
	t.Helper()
	f := newProfileFixture(t)
	cfg := &config.Config{CredentialStore: "file"}
	cfg.SetPath(config.FilePath(f.dir))
	require.NoError(t, cfg.Write())
	return f
}

// TestOnlyLoginDefaultAndSetDefaultProfileChangeTheDefault asserts, for every
// command that writes the directory, that the default changes only through
// auth login --default and auth set-default-profile, on a bare install and on
// a directory with a default: a first login, a renewal and a login that
// creates an entry, each with and without --profile or the variable and each
// with and without --default; config add-server on a bare install; config
// update-server after --clear; config delete-server of the default clears it.
func TestOnlyLoginDefaultAndSetDefaultProfileChangeTheDefault(t *testing.T) {
	restoreRawArgv(t)
	token := "t-id:t-secret\n"
	loginURL := func(f *profileFixture, name string, extra ...string) []string {
		argv := []string{"auth", "login", "--url", f.url, "--token-stdin", "--no-verify"}
		if name != "" {
			argv = append(argv, name)
		}
		return slices.Concat(argv, extra)
	}
	run := func(t *testing.T, f *profileFixture, argv []string, stdin string) {
		t.Helper()
		_, stderr, code := runProfileWithStdin(t, argv, stdin)
		require.Zero(t, code, stderr)
	}

	for _, withSelection := range []string{"", "flag", "variable"} {
		for _, withDefault := range []bool{false, true} {
			name := fmt.Sprintf("first login on a bare install, profile named by %q, --default %v", withSelection, withDefault)
			t.Run(name, func(t *testing.T) {
				f := bareProfileFixture(t)
				argv := loginURL(f, "")
				if withDefault {
					argv = append(argv, "--default")
				}
				var want string
				switch withSelection {
				case "flag":
					argv = slices.Concat([]string{"--profile", "first"}, argv)
					want = "first"
				case "variable":
					t.Setenv(config.EnvProfile, "first")
					want = "first"
				default:
					argv = append(argv, "first")
					want = "first"
				}
				run(t, f, argv, token)
				entries := f.loadEntries(t)
				require.Contains(t, entries, want)
				if withDefault {
					assert.Equal(t, want, f.currentServer(t))
				} else {
					assert.Empty(t, f.currentServer(t), "a login without --default never sets the default, a bare install included")
				}
			})
		}
	}

	t.Run("renewal and a new entry with a default", func(t *testing.T) {
		f := newProfileFixture(t)
		run(t, f, slices.Concat([]string{"--profile", "carol"}, []string{"auth", "login", "--token-stdin", "--no-verify"}), token)
		assert.Equal(t, "alice", f.currentServer(t), "a renewal of the profile the run names leaves the default")
		run(t, f, loginURL(f, "dave"), token)
		assert.Equal(t, "alice", f.currentServer(t), "a login that creates an entry leaves the default")
		run(t, f, slices.Concat([]string{"--profile", "carol", "auth", "login", "--token-stdin", "--no-verify", "--default"}), token)
		assert.Equal(t, "carol", f.currentServer(t), "--default with the profile the run names sets it")
	})

	t.Run("set-default-profile sets it and --clear leaves none", func(t *testing.T) {
		f := newProfileFixture(t)
		run(t, f, []string{"--profile", "bob", "auth", "set-default-profile", "bob"}, "")
		assert.Equal(t, "bob", f.currentServer(t))
		run(t, f, []string{"auth", "set-default-profile", "--clear"}, "")
		assert.Empty(t, f.currentServer(t))
		run(t, f, []string{"config", "update-server", "bob", "--url", f.url, "--cacert", f.caFile}, "")
		assert.Empty(t, f.currentServer(t), "config update-server never sets the default")
		run(t, f, []string{"config", "add-server", "erin", "--url", f.url, "--cacert", f.caFile}, "")
		assert.Empty(t, f.currentServer(t), "config add-server never sets the default")
	})

	t.Run("config add-server on a bare install", func(t *testing.T) {
		f := bareProfileFixture(t)
		run(t, f, []string{"config", "add-server", "erin", "--url", f.url, "--cacert", f.caFile}, "")
		assert.Empty(t, f.currentServer(t))
	})

	t.Run("config delete-server of the default clears it", func(t *testing.T) {
		f := newProfileFixture(t)
		run(t, f, []string{"config", "delete-server", "alice"}, "")
		assert.Empty(t, f.currentServer(t))
	})
}

// TestAuthSetDefaultProfileWithProfileFlagAndVariable asserts what auth
// set-default-profile does with --profile and RANCHER_CLI_PROFILE: --profile
// alone does not make it act (AMBIGUOUS_SELECTION with candidates), --profile
// with --clear is VALIDATION, and the variable is ignored, with no warning,
// beside a name argument and beside --clear, also when it names no entry.
func TestAuthSetDefaultProfileWithProfileFlagAndVariable(t *testing.T) {
	restoreRawArgv(t)
	f := newProfileFixture(t)
	for _, argv := range [][]string{{"--profile", "bob", "auth", "set-default-profile"}, {"auth", "set-default-profile", "--profile", "bob"}} {
		_, stderr, code := runCaptured(t, mustBuildRoot(t), slices.Concat(argv, []string{"-o", "json"}))
		assert.Equal(t, 2, code)
		ce := renderedError(t, "json", stderr)
		assert.Equal(t, clierr.CodeAmbiguousSelection, ce.Code, "rancher %v", argv)
		assert.Equal(t, "alice", f.currentServer(t))
	}
	_, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"--profile", "bob", "auth", "set-default-profile", "--clear", "-o", "json"})
	assert.Equal(t, 2, code)
	assert.Equal(t, clierr.CodeValidation, renderedError(t, "json", stderr).Code)
	assert.Equal(t, "alice", f.currentServer(t))

	t.Setenv(config.EnvProfile, "carol")
	_, stderr, code = runCaptured(t, mustBuildRoot(t), []string{"auth", "set-default-profile", "bob"})
	assert.Zero(t, code, stderr)
	assert.Equal(t, "bob", f.currentServer(t), "the variable is ignored beside a name argument")

	t.Setenv(config.EnvProfile, "gone")
	_, stderr, code = runCaptured(t, mustBuildRoot(t), []string{"auth", "set-default-profile", "alice"})
	assert.Zero(t, code, stderr)
	assert.Equal(t, "alice", f.currentServer(t))
	assert.NotContains(t, stderr, "no profile named", "a variable that names no entry is ignored beside a name argument")
	_, stderr, code = runCaptured(t, mustBuildRoot(t), []string{"auth", "set-default-profile", "--clear"})
	assert.Zero(t, code, stderr)
	assert.Empty(t, f.currentServer(t))
	assert.NotContains(t, stderr, "no profile named", "a variable that names no entry is ignored beside --clear")
}

// TestAuthGetTokenWithNoNameAndTwoLoginsAndNoDefaultIsRefusedAsAmbiguous
// asserts what auth get-token does with a directory where two --url logins
// were made without --default: with no default both entries of one server get
// the same rank; an auth get-token call that names no entry and no user is then
// AMBIGUOUS_SELECTION listing both; with --default on the first login that
// login is the default and is used for the call.
func TestAuthGetTokenWithNoNameAndTwoLoginsAndNoDefaultIsRefusedAsAmbiguous(t *testing.T) {
	restoreRawArgv(t)
	f := bareProfileFixture(t)
	for _, name := range []string{"one", "two"} {
		_, stderr, code := runProfileWithStdin(t, []string{"auth", "login", "--url", f.url, "--token-stdin", "--no-verify", name}, name+"-id:"+name+"-secret\n")
		require.Zero(t, code, stderr)
	}
	call := []string{"auth", "get-token", "--server", f.url, "--cluster", "c-abc", "--no-input"}
	_, stderr, code := runCaptured(t, mustBuildRoot(t), call)
	assert.Equal(t, 2, code, stderr)
	assert.Contains(t, stderr, "AMBIGUOUS_SELECTION")
	assert.Contains(t, stderr, "'one', 'two'")

	_, stderr, code = runCaptured(t, mustBuildRoot(t), []string{"auth", "set-default-profile", "one"})
	require.Zero(t, code, stderr)
	f.srv.take()
	_, stderr, _ = runCaptured(t, mustBuildRoot(t), call)
	assert.NotContains(t, stderr, "AMBIGUOUS_SELECTION", "with a default the first login is used for the call")
}
