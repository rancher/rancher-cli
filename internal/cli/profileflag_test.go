package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// profileServer is a server that records the method, path and bearer token of
// every request and returns an empty list for each.
type profileServer struct {
	mu       sync.Mutex
	requests []profileRequest
}

type profileRequest struct{ method, path, bearer string }

func (s *profileServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, profileRequest{r.Method, r.URL.Path, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","items":[]}`))
}

func (s *profileServer) take() []profileRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.requests
	s.requests = nil
	return out
}

// profileFixture is a config directory with the server entries alice (the
// default, token alice-id:alice-secret) and bob (token bob-id:bob-secret) at
// one test server, and the process environment that reaches them: the file
// credential store, the server's CA and no URL, token or profile variable.
type profileFixture struct {
	dir string
	srv *profileServer
	url string
	// caFile is a PEM file holding the certificate of the server.
	caFile string
}

const (
	aliceToken = "alice-id:alice-secret"
	bobToken   = "bob-id:bob-secret"
	carolToken = "carol-id:carol-secret"
)

// newProfileFixture builds the fixture. Not for a parallel test: it sets the
// process environment and the working directory.
func newProfileFixture(t *testing.T) *profileFixture {
	t.Helper()
	return newProfileFixtureIn(t, false)
}

// newProfileFixtureIn is newProfileFixture with the directory the platform
// default when inDefault is set: a run then names no --config in its remedies.
func newProfileFixtureIn(t *testing.T, inDefault bool) *profileFixture {
	t.Helper()
	srv := &profileServer{}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("APPDATA", home)
	t.Setenv("LOCALAPPDATA", home)
	dir := t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	if inDefault {
		t.Setenv(config.EnvConfigDir, "")
		t.Setenv("XDG_CONFIG_HOME", "")
		var err error
		dir, err = config.ResolveDir("")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}
	t.Setenv(config.EnvCredentialStore, "file")
	t.Setenv(config.EnvCACert, string(pemFromServer(t, ts)))
	for _, name := range []string{config.EnvURL, config.EnvToken, config.EnvProfile} {
		t.Setenv(name, "")
	}
	t.Chdir(t.TempDir())
	cfg := &config.Config{
		DefaultProfile:  "alice",
		CredentialStore: "file",
		Profiles: map[string]config.Server{
			"alice": {URL: ts.URL, User: config.UserByID("user-alice")},
			"bob":   {URL: ts.URL, User: config.UserByID("user-bob")},
			"carol": {URL: ts.URL},
		},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	store := config.NewFileStore(dir)
	require.NoError(t, store.SetToken(config.ServerRef{Name: "alice", URL: ts.URL}, aliceToken))
	require.NoError(t, store.SetToken(config.ServerRef{Name: "bob", URL: ts.URL}, bobToken))
	require.NoError(t, store.SetToken(config.ServerRef{Name: "carol", URL: ts.URL}, carolToken))
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pemFromServer(t, ts), 0o600))
	return &profileFixture{dir: dir, srv: srv, url: ts.URL, caFile: caFile}
}

// currentServer is the default the directory has on disk.
func (f *profileFixture) currentServer(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	return cfg.DefaultProfile
}

// profileCommand is one command of the manifest as the tests run it.
type profileCommand struct {
	name  string
	words []string
	desc  runtime.Descriptor
	class profileClass
}

// profileCommands is every leaf of the command tree with the class of
// --profile its descriptor gives, and the words that name it with a valid
// number of arguments. A command with no class is a failure: profileClassOf
// returns a class for every descriptor.
func profileCommands(t *testing.T) []profileCommand {
	t.Helper()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	descs := map[string]runtime.Descriptor{}
	for _, c := range wr.reg.Commands() {
		d := c.Describe()
		descs[d.Name] = d
	}
	leaves, _ := commandPaths(wr.root("v-test"), nil)
	require.Len(t, leaves, len(descs), "every command of the registry is a visible leaf")
	var out []profileCommand
	for _, leaf := range leaves {
		name := strings.Join(leaf, " ")
		d, ok := descs[name]
		require.True(t, ok, "leaf %q has a descriptor", name)
		words := slices.Concat(leaf, argValues(d.Args))
		if profileClassOf(d) == profileSelfChecked {
			words = leaf
		}
		out = append(out, profileCommand{name: name, words: words, desc: d, class: profileClassOf(d)})
	}
	return out
}

// TestEveryCommandHasAProfileClass asserts the classes of --profile by name:
// the exec plugin commands refuse it, the
// commands that read no config directory ignore it, the login, logout and
// status commands check it themselves, every other command that connects to a
// server or reads a credential (read-only and mutating commands and
// kubeconfig) checks it, and every other command that opens the directory
// warns. A command added with no class gets one of them from its descriptor,
// and each name in the tables of the silent and self-checked classes is a
// command of the manifest.
func TestEveryCommandHasAProfileClass(t *testing.T) {
	restoreRawArgv(t)
	byName := map[string]profileClass{}
	counts := map[profileClass]int{}
	for _, c := range profileCommands(t) {
		byName[c.name] = c.class
		counts[c.class]++
	}
	assert.Equal(t, profileRefused, byName["auth get-token"])
	assert.Equal(t, profileRefused, byName["token"])
	for name := range profileSilentCommands {
		assert.Equal(t, profileSilent, byName[name], name)
	}
	for name := range profileSelfCheckedCommands {
		assert.Equal(t, profileSelfChecked, byName[name], name)
	}
	assert.Equal(t, 2, counts[profileRefused], "only the exec plugin commands refuse --profile")
	assert.Equal(t, profileChecked, byName["kubeconfig"])
	for _, name := range []string{"config status", "config path", "config edit", "telemetry status", "auth list-tokens", "auth delete-token", "auth list-profiles"} {
		assert.Equal(t, profileWarned, byName[name], name)
	}
	assert.Greater(t, counts[profileChecked], 200, "the server commands are checked")
	t.Logf("classes: refused %d, silent %d, self-checked %d, checked %d, warned %d",
		counts[profileRefused], counts[profileSilent], counts[profileSelfChecked], counts[profileChecked], counts[profileWarned])
}

// TestTheExecPluginCommandsRefuseTheProfileFlag asserts that --profile typed
// before or after the name of auth get-token or token is a VALIDATION error at
// exit 2, with no request, and that every other command accepts the flag with
// a profile that a server entry has.
func TestTheExecPluginCommandsRefuseTheProfileFlag(t *testing.T) {
	restoreRawArgv(t)
	f := newProfileFixture(t)
	for _, c := range profileCommands(t) {
		for _, before := range []bool{true, false} {
			argv := slices.Concat(c.words, []string{"--profile", "alice"})
			if before {
				argv = slices.Concat([]string{"--profile", "alice"}, c.words)
			}
			t.Run(strings.Join(argv, " "), func(t *testing.T) {
				_, stderr, code := runCaptured(t, mustBuildRoot(t), slices.Concat(argv, []string{"-o", "json"}))
				requests := f.srv.take()
				if c.class != profileRefused {
					assert.NotContains(t, stderr, "--profile does not apply")
					return
				}
				assert.Equal(t, 2, code, stderr)
				assert.Empty(t, requests)
				ce := renderedError(t, "json", stderr)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Equal(t, c.name+": --profile does not apply; the exec plugin uses the profile or kubectl login its kubeconfig names", ce.Message)
				assert.Equal(t, "rancher "+c.name+" --help", ce.Hint)
			})
		}
	}
}

func mustBuildRoot(t *testing.T) *Command {
	t.Helper()
	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	return root
}

// buildRoots returns a function that builds a new root command with BuildRoot
// on each call, for a caller that runs one line and has no registry to share.
func buildRoots(t *testing.T) func() *Command {
	t.Helper()
	return func() *Command { return mustBuildRoot(t) }
}

// wiredRoots builds the wired registry once and returns a function that
// returns a new root command over it on each call, as BuildRoot does. Two
// roots share no command, so a test that runs many lines calls wiredRoots
// once and a root per line instead of building the registry per line. A
// parallel subtest calls wiredRoots itself, so no two subtests share a
// registry.
func wiredRoots(t *testing.T) func() *Command {
	t.Helper()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	return func() *Command { return wr.root("v-test") }
}

// unknownProfileWarning is the warning of a command that uses no profile and
// was given a name that no server entry has.
const unknownProfileWarning = "no profile named 'gone' (given with --profile); this command does not use a profile and ran anyway"

// TestAProfileNameThatMatchesNoServerEntryFailsOrWarnsByClass asserts, for every command of
// the manifest and --profile gone typed before the command and after it, also
// with RANCHER_CLI_URL set: the exec plugin commands refuse the flag, the
// commands that act with a profile fail with NOT_FOUND naming the flag and
// listing the entries, the commands that open the directory without a profile
// run and say so once in the notices, and the commands that read no directory
// say nothing. auth set-default-profile asks for a name, and the two commands
// that take their profile from a required argument alone (auth set-server-ca,
// auth delete-profile) refuse the line for its missing argument, with no
// request.
func TestAProfileNameThatMatchesNoServerEntryFailsOrWarnsByClass(t *testing.T) {
	restoreRawArgv(t)
	f := newProfileFixture(t)
	t.Setenv(config.EnvURL, f.url)
	for _, c := range profileCommands(t) {
		if c.class == profileRefused {
			continue
		}
		for _, before := range []bool{true, false} {
			argv := slices.Concat(c.words, []string{"--profile", "gone"})
			if before {
				argv = slices.Concat([]string{"--profile", "gone"}, c.words)
			}
			t.Run(strings.Join(argv, " "), func(t *testing.T) {
				defer f.srv.take()
				_, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
				switch c.class {
				case profileChecked, profileSelfChecked:
					assert.NotZero(t, code)
					switch c.name {
					case "auth set-default-profile":
						assert.Contains(t, stderr, "error (AMBIGUOUS_SELECTION): profile name required", "the command takes no profile from --profile and asks for a name")
						return
					case "auth set-server-ca", "auth delete-profile":
						assert.Contains(t, stderr, "error (VALIDATION): argument <"+c.desc.Args[0].Name+"> is required", "the command takes no profile from --profile")
						assert.Empty(t, f.srv.take(), "no request")
						return
					}
					assert.Contains(t, stderr, "error (NOT_FOUND): no profile named 'gone' (given with --profile); the profiles are alice, bob, carol; list them with: rancher --config '"+f.dir+"' auth list-profiles")
					assert.Empty(t, f.srv.take(), "no request")
				case profileWarned:
					assert.Equal(t, 1, strings.Count(stderr, unknownProfileWarning), stderr)
				default:
					assert.NotContains(t, stderr, "no profile named")
				}
			})
		}
	}
}

// TestAProfileNameThatMatchesAServerEntryAddsNoWarning asserts that --profile bob and
// RANCHER_CLI_PROFILE=bob on a command that uses no profile say nothing.
func TestAProfileNameThatMatchesAServerEntryAddsNoWarning(t *testing.T) {
	restoreRawArgv(t)
	newProfileFixture(t)
	for _, argv := range [][]string{{"--profile", "bob", "config", "path"}, {"config", "path", "--profile", "bob"}} {
		_, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
		assert.Zero(t, code, stderr)
		assert.NotContains(t, stderr, "no profile named")
	}
	t.Setenv(config.EnvProfile, "bob")
	_, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"config", "path"})
	assert.Zero(t, code, stderr)
	assert.Empty(t, stderr)
}

// TestAnEmptyProfileFlagIsRefused asserts that --profile typed empty or blank
// is refused on a command that accepts it and on one that reads no directory,
// with the words of --output and --config, and a variable set to "" is unset.
func TestAnEmptyProfileFlagIsRefused(t *testing.T) {
	restoreRawArgv(t)
	newProfileFixture(t)
	for _, argv := range [][]string{{"config", "path", "--profile", ""}, {"--profile", " ", "get", "cluster"}, {"schema", "--profile="}} {
		_, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
		assert.Equal(t, 2, code, "rancher %q: %s", argv, stderr)
		assert.Contains(t, stderr, "--profile is empty; pass a value or omit --profile", "rancher %q", argv)
	}
	_, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"config", "path"})
	assert.Zero(t, code, stderr)
}

// TestTheProfileVariableAndTheFlagChooseTheEntryOfTheRun asserts that a
// command that connects to a server sends the token of the entry the flag
// names, else of the entry the variable names, else of the default, and that
// the flag wins over the variable.
func TestTheProfileVariableAndTheFlagChooseTheEntryOfTheRun(t *testing.T) {
	restoreRawArgv(t)
	f := newProfileFixture(t)
	bearer := func(argv ...string) string {
		t.Helper()
		_, stderr, code := runCaptured(t, mustBuildRoot(t), slices.Concat([]string{"get", "cluster"}, argv))
		require.Zero(t, code, stderr)
		requests := f.srv.take()
		require.NotEmpty(t, requests)
		for _, r := range requests {
			assert.Equal(t, requests[0].bearer, r.bearer, "one entry for the whole run")
		}
		return requests[0].bearer
	}
	assert.Equal(t, aliceToken, bearer())
	assert.Equal(t, bobToken, bearer("--profile", "bob"))
	assert.Equal(t, bobToken, bearer("--profile=bob"))
	t.Setenv(config.EnvProfile, "bob")
	assert.Equal(t, bobToken, bearer())
	assert.Equal(t, aliceToken, bearer("--profile", "alice"), "the flag wins over the variable")
}

// TestTheProfileFlagAndVariableAreNotConfigFields asserts that Config has no
// field for the profile a run names: a field there would be written to disk by
// any command that writes the loaded config.
func TestTheProfileFlagAndVariableAreNotConfigFields(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "config", "config.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "Selection")
}

// TestTheExecPluginNeverReadsTheProfileVariable asserts that auth get-token
// and token behave the same with RANCHER_CLI_PROFILE naming no entry, or an
// entry, as without it: the same output, exit code and requests, and no
// remedy of an error gets --profile; a stale variable cannot break kubectl or
// change what the plugin prints.
func TestTheExecPluginNeverReadsTheProfileVariable(t *testing.T) {
	restoreRawArgv(t)
	f := newProfileFixture(t)
	cfg, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	setEntry(cfg, "dave", config.Server{URL: "https://u:p@c.test"})
	require.NoError(t, cfg.Write())
	for _, argv := range [][]string{
		{"auth", "get-token", "--server", "https://c.test", "--name", "dave", "--cluster", "c-abc", "--no-input"},
		{"auth", "get-token", "--server", f.url, "--cluster", "c-abc", "--no-input"},
		{"token", "--server", f.url, "--cluster", "c-abc"},
		{"auth", "get-token", "--server", f.url, "--name", "alice", "--cluster", "c-abc", "--no-input"},
		{"auth", "get-token", "--cluster", "c-abc", "--no-input"},
		{"auth", "get-token", "--user-id", "user-alice", "--cluster", "c-abc", "--no-input"},
		{"token", "--cluster", "c-abc"},
	} {
		type result struct {
			stdout, stderr string
			code           int
			requests       []profileRequest
		}
		run := func(variable string) result {
			t.Setenv(config.EnvProfile, variable)
			stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
			return result{stdout, stderr, code, f.srv.take()}
		}
		without := run("")
		for _, variable := range []string{"gone", "bob"} {
			with := run(variable)
			assert.Equal(t, without, with, "rancher %v with RANCHER_CLI_PROFILE=%s", argv, variable)
			assert.NotContains(t, with.stderr, "no profile named", "rancher %v", argv)
			assert.NotContains(t, with.stderr, "--profile", "rancher %v", argv)
		}
	}
}

// TestTheFlagsOfEveryCommandAreFlagsForProfileNames asserts that, once the
// command tree is built, a profile name is also a flag of the CLI when it is a
// global flag or alias, a flag of an adapted command, or a flag of the schema
// command, and is not when it is a word no command defines.
func TestTheFlagsOfEveryCommandAreFlagsForProfileNames(t *testing.T) {
	_, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	for _, name := range []string{"-o", "--output", "--read-only", "--cluster", "--kind", "--search", "--mutating", "-o=json"} {
		assert.True(t, clierr.ProfileNameIsFlagSpelling(name), name)
	}
	for _, name := range []string{"-x", "--nonesuch", "kind", "-"} {
		assert.False(t, clierr.ProfileNameIsFlagSpelling(name), name)
	}
}
