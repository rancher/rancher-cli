package cli

import (
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testfs"
)

// profileNameForms is, for each command that takes a profile name, the words
// that run it on the name {name}; the rows of the tests below. A command that
// completes profile names and has no row fails
// TestTheCommandsThatTakeAProfileNameAreTheOnesThatCompleteOne.
var profileNameForms = map[string][]string{
	"auth login":               {"auth", "login", "{name}", "--token-stdin", "--no-verify"},
	"auth logout":              {"auth", "logout", "{name}"},
	"auth status":              {"auth", "status", "{name}"},
	"auth set-default-profile": {"auth", "set-default-profile", "{name}"},
	"auth delete-profile":      {"auth", "delete-profile", "{name}"},
	"auth set-server-ca":       {"auth", "set-server-ca", "{name}", "--clear-cacert"},
}

func profileNameArgv(command, name string, before ...string) []string {
	argv := append([]string{"-o", "json"}, before...)
	for _, w := range profileNameForms[command] {
		argv = append(argv, strings.ReplaceAll(w, "{name}", name))
	}
	return argv
}

// TestTheCommandsThatTakeAProfileNameAreTheOnesThatCompleteOne asserts the
// set of commands whose first argument completes every profile name, found
// by calling each command's completer over a config with three profiles and
// a plugin login, equals clierr.ProfileNameCommandWords - the table the
// profile selection of a run and the remedy opener read - and has a row in
// profileNameForms. A command that completes profile names and is in
// neither fails.
func TestTheCommandsThatTakeAProfileNameAreTheOnesThatCompleteOne(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Profiles:     map[string]config.Server{"p1": {URL: "https://a.example"}, "p2": {URL: "https://a.example"}, "p3": {URL: "https://b.example"}},
		PluginLogins: map[string]config.Server{"exec-login-a": {URL: "https://a.example"}},
	}
	view := newConfigView(cfg, t.TempDir())
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	var found []string
	for _, c := range wr.reg.Commands() {
		sc, ok := c.(runtime.ShellCompleter)
		if !ok {
			continue
		}
		got := sc.CompleteArgs(t.Context(), view, nil)
		if slices.Contains(got, "p1") && slices.Contains(got, "p2") && slices.Contains(got, "p3") {
			found = append(found, c.Describe().Name)
		}
	}
	slices.Sort(found)
	assert.Equal(t, clierr.ProfileNameCommandWords(), found)
	assert.Equal(t, slices.Sorted(maps.Keys(profileNameForms)), found)
}

// TestEveryCommandThatTakesAProfileNameFollowsTheSameRules asserts, for each
// command that takes a profile name, through the full command path: a
// --profile that is not the name argument, whether or not it names a
// profile, is VALIDATION with one text before any request or write; with
// RANCHER_CLI_PROFILE naming another profile the run takes the argument and
// warns of nothing; beside RANCHER_CLI_TOKEN or RANCHER_CLI_URL for another
// server only auth status refuses the argument; and a --profile beside
// --all or --clear is VALIDATION with the text of each flag.
func TestEveryCommandThatTakesAProfileNameFollowsTheSameRules(t *testing.T) {
	restoreRawArgv(t)
	for _, command := range clierr.ProfileNameCommandWords() {
		for _, other := range []string{"bob", "gone"} {
			t.Run(command+", --profile "+other, func(t *testing.T) {
				f := newProfileFixture(t)
				before := testfs.Snapshot(t, f.dir)
				_, stderr, code := runWithStdin(t, profileNameArgv(command, "carol", "--profile", other), "tok-id:secret\n")
				assert.Equal(t, 2, code, stderr)
				ce := renderedError(t, "json", stderr)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Equal(t, "--profile '"+other+"' conflicts with the name argument 'carol'; remove one of them", ce.Message)
				assert.Empty(t, f.srv.take(), "no request")
				assert.Equal(t, before, testfs.Snapshot(t, f.dir), "nothing written")
			})
		}
		t.Run(command+", the variable naming another profile", func(t *testing.T) {
			newProfileFixture(t)
			t.Setenv(config.EnvProfile, "bob")
			stdout, stderr, _ := runWithStdin(t, profileNameArgv(command, "carol"), "tok-id:secret\n")
			assert.NotContains(t, stdout+stderr, "bob", "the variable is not read: no warning and no remedy names it")
		})
		for _, env := range []string{config.EnvToken, config.EnvURL} {
			t.Run(command+", "+env, func(t *testing.T) {
				f := newProfileFixture(t)
				if env == config.EnvToken {
					t.Setenv(env, "env-id:secret")
				} else {
					t.Setenv(env, "https://elsewhere.example")
				}
				_, stderr, _ := runWithStdin(t, profileNameArgv(command, "carol"), "tok-id:secret\n")
				if command == "auth status" {
					ce := renderedError(t, "json", stderr)
					assert.Equal(t, clierr.CodeValidation, ce.Code)
					assert.True(t, strings.HasPrefix(ce.Message, "the name argument 'carol' "), ce.Message)
					assert.Empty(t, f.srv.take(), "no request")
					return
				}
				assert.NotContains(t, stderr, "the name argument", "the argument is not resolved as the run's selection")
			})
		}
	}
	t.Run("auth logout of a kubectl login", func(t *testing.T) {
		f := newProfileFixture(t)
		addPluginLogin(t, f, "exec-login-x")
		_, stderr, code := runWithStdin(t, profileNameArgv("auth logout", "exec-login-x"), "")
		assert.Zero(t, code, stderr)
	})
	t.Run("auth login of a new name with --url", func(t *testing.T) {
		f := newProfileFixture(t)
		_, stderr, code := runWithStdin(t, []string{"-o", "json", "auth", "login", "dave", "--url", f.url, "--token-stdin", "--no-verify"}, "tok-id:secret\n")
		assert.Zero(t, code, stderr)
	})
	for _, tc := range []struct{ command, flag string }{{"auth logout", "--all"}, {"auth set-default-profile", "--clear"}} {
		t.Run(tc.command+" "+tc.flag+" and --profile", func(t *testing.T) {
			f := newProfileFixture(t)
			before := testfs.Snapshot(t, f.dir)
			_, stderr, code := runWithStdin(t, []string{"-o", "json", "--profile", "bob", "auth", strings.TrimPrefix(tc.command, "auth "), tc.flag}, "")
			assert.Equal(t, 2, code, stderr)
			ce := renderedError(t, "json", stderr)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, "--profile conflicts with "+tc.flag+"; remove one of them", ce.Message)
			assert.Empty(t, f.srv.take(), "no request")
			assert.Equal(t, before, testfs.Snapshot(t, f.dir), "nothing written")
		})
	}
}

// TestNoCommandThatTakesAProfileNameResolvesThroughTheClientFactory asserts
// that no command that takes a profile name resolves a server or credential
// through the client factory, with a name argument, with --all or with
// --clear. The factory resolves --profile and the variable, never the name
// argument: a command of the set that starts to build a client through it
// fails here until its selection is decided.
func TestNoCommandThatTakesAProfileNameResolvesThroughTheClientFactory(t *testing.T) {
	restoreRawArgv(t)
	var resolved atomic.Int32
	factoryResolveHook = func() { resolved.Add(1) }
	t.Cleanup(func() { factoryResolveHook = nil })
	lines := map[string][]string{}
	for _, command := range clierr.ProfileNameCommandWords() {
		lines[command+" alice"] = profileNameArgv(command, "alice")
	}
	lines["auth logout --all"] = []string{"-o", "json", "auth", "logout", "--all"}
	lines["auth set-default-profile --clear"] = []string{"-o", "json", "auth", "set-default-profile", "--clear"}
	for _, name := range slices.Sorted(maps.Keys(lines)) {
		t.Run(name, func(t *testing.T) {
			newProfileFixture(t)
			resolved.Store(0)
			_, stderr, _ := runWithStdin(t, lines[name], "tok-id:secret\n")
			assert.Zero(t, resolved.Load(), "the client factory resolved a server: %s", stderr)
		})
	}
	t.Run("get cluster resolves through the factory", func(t *testing.T) {
		newProfileFixture(t)
		resolved.Store(0)
		runWithStdin(t, []string{"-o", "json", "get", "cluster"}, "")
		assert.Positive(t, resolved.Load(), "the hook sees a command that builds a client")
	})
}

// TestTheRemedyProfileOfANameArgumentIsNeverTheVariable asserts the profile
// a run's remedies of other commands name, for each command that takes a
// profile name, given the profile alice as its argument while
// RANCHER_CLI_PROFILE names bob: alice for auth status, which checks the
// profile and leaves it as it was; none for the commands that log in to, log
// out of, delete or change the profile they name; alice for each of them when
// --profile alice is typed beside the argument; and never bob.
func TestTheRemedyProfileOfANameArgumentIsNeverTheVariable(t *testing.T) {
	t.Setenv(config.EnvProfile, "bob")
	cfg := &config.Config{Profiles: map[string]config.Server{"alice": {URL: "https://a.example"}, "bob": {URL: "https://a.example"}}}
	root := mustBuildRoot(t)
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	descs := map[string]runtime.Descriptor{}
	for _, c := range wr.reg.Commands() {
		descs[c.Describe().Name] = c.Describe()
	}
	for _, command := range clierr.ProfileNameCommandWords() {
		want := ""
		if command == "auth status" {
			want = "alice"
		}
		for _, tc := range []struct {
			name   string
			before []string
			want   string
		}{{"the variable", nil, want}, {"--profile alice", []string{"--profile", "alice"}, "alice"}} {
			t.Run(command+", "+tc.name, func(t *testing.T) {
				p := parseLine(root, profileNameArgv(command, "alice", tc.before...))
				run := buildProfileRun(descs[command], &Input{p: &p, level: p.end.level}, cfg)
				require.NoError(t, run.err)
				assert.Equal(t, tc.want, run.remedyProfile)
				assert.Equal(t, config.SelectedByArgument, run.sel.Source)
			})
		}
	}
}

// addPluginLogin adds a plugin login called name, at the fixture's server,
// to the fixture's directory.
func addPluginLogin(t *testing.T, f *profileFixture, name string) {
	t.Helper()
	cfg, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	if cfg.PluginLogins == nil {
		cfg.PluginLogins = map[string]config.Server{}
	}
	cfg.PluginLogins[name] = config.Server{URL: f.url, Provenance: clierr.ProvenanceExecLogin}
	require.NoError(t, cfg.Write())
}
