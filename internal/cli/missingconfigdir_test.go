package cli

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testfs"
)

// missingDirWant is what a run against a config directory that does not
// exist leaves behind.
type missingDirWant int

const (
	// missingDirRefused: NOT_FOUND at exit 4, a message that quotes the
	// directory, and nothing created in the directory or beside it.
	missingDirRefused missingDirWant = iota
	// missingDirCreated: exit 0 and the directory exists afterwards.
	missingDirCreated
	// missingDirUntouched: the directory still does not exist and nothing
	// was created beside it; the exit code is the command's own.
	missingDirUntouched
)

// missingDirChoice is how a run chooses the config directory.
type missingDirChoice int

const (
	// missingDirByFlag: a leading --config flag.
	missingDirByFlag missingDirChoice = iota
	// missingDirByEnv: RANCHER_CLI_CONFIG_DIR, with no --config flag.
	missingDirByEnv
	// missingDirByXDG: XDG_CONFIG_HOME, with no --config flag and no
	// RANCHER_CLI_CONFIG_DIR.
	missingDirByXDG
	// missingDirByDefault: none of the three; the directory is the platform
	// default directory of the run's home.
	missingDirByDefault
)

// missingDirRun is one command line of a row, with the text on its stdin and
// the way it chooses the config directory.
type missingDirRun struct {
	argv   []string
	stdin  string
	want   missingDirWant
	choice missingDirChoice
}

// missingDirRow is the row of one Local command: its command lines when the
// default line (a value for every argument and required flag) is not the
// one that reaches its write path, and the reason a command that is not
// refused may create the directory or leave it missing.
type missingDirRow struct {
	reason string
	runs   []missingDirRun
}

func refusedRuns(lines ...string) []missingDirRun {
	return refusedRunsBy(missingDirByFlag, lines...)
}

// refusedRunsBy is refusedRuns for runs that choose the directory as choice
// says.
func refusedRunsBy(choice missingDirChoice, lines ...string) []missingDirRun {
	var out []missingDirRun
	for _, l := range lines {
		out = append(out, missingDirRun{argv: strings.Fields(l), want: missingDirRefused, choice: choice})
	}
	return out
}

// missingDirRows has a row for every Local command of the registry. A Local
// command with no row fails the test: a new command states whether it
// refuses a directory that does not exist, creates it, or reads without
// writing.
func missingDirRows(loginURL string) map[string]missingDirRow {
	reads := "reads or writes nothing in a directory that does not exist"
	return map[string]missingDirRow{
		"auth logout": {runs: slices.Concat(
			refusedRuns("auth logout", "auth logout prod", "auth logout --all", "auth logout prod --all"),
			refusedRunsBy(missingDirByEnv, "auth logout", "auth logout --all"),
			refusedRunsBy(missingDirByXDG, "auth logout", "auth logout --all"),
			refusedRunsBy(missingDirByDefault, "auth logout"),
		)},
		"auth delete-profile": {runs: slices.Concat(
			refusedRuns("auth delete-profile", "auth delete-profile prod", "auth delete-profile exec-login-rancher.invalid"),
			refusedRunsBy(missingDirByEnv, "auth delete-profile prod"),
			refusedRunsBy(missingDirByXDG, "auth delete-profile prod"),
			refusedRunsBy(missingDirByDefault, "auth delete-profile prod"),
		)},
		"auth delete-token": {runs: slices.Concat(
			refusedRuns("auth delete-token tok", "auth delete-token --all", "auth delete-token", "auth delete-token tok --all"),
			refusedRunsBy(missingDirByEnv, "auth delete-token tok", "auth delete-token --all"),
			refusedRunsBy(missingDirByXDG, "auth delete-token tok", "auth delete-token --all"),
			refusedRunsBy(missingDirByDefault, "auth delete-token tok"),
		)},
		"auth set-default-profile": {runs: slices.Concat(
			refusedRuns("auth set-default-profile prod", "auth set-default-profile --clear", "auth set-default-profile prod --clear"),
			refusedRunsBy(missingDirByEnv, "auth set-default-profile prod", "auth set-default-profile --clear"),
			refusedRunsBy(missingDirByXDG, "auth set-default-profile prod", "auth set-default-profile --clear"),
			refusedRunsBy(missingDirByDefault, "auth set-default-profile prod"),
		)},

		"auth login": {reason: "writes the first profile and credential of a new directory", runs: []missingDirRun{
			{argv: []string{"auth", "login", "prod", "--url", loginURL, "--token-stdin", "--no-verify"}, stdin: "token-x:y\n", want: missingDirCreated},
		}},
		"config set-completion": {reason: "writes the setting it was asked for", runs: []missingDirRun{
			{argv: []string{"config", "set-completion", "--network", "false"}, want: missingDirCreated},
		}},
		"config set-token-reuse": {reason: "writes the setting it was asked for", runs: []missingDirRun{
			{argv: []string{"config", "set-token-reuse", "on"}, want: missingDirCreated},
		}},
		"telemetry on": {reason: "writes the setting it was asked for", runs: []missingDirRun{
			{argv: []string{"telemetry", "on"}, want: missingDirCreated},
		}},
		"telemetry off": {reason: "writes the setting it was asked for", runs: []missingDirRun{
			{argv: []string{"telemetry", "off"}, want: missingDirCreated},
		}},

		"auth get-token":  {reason: "creates the directory only after a sign-in, which needs a server and a login"},
		"token":           {reason: "creates the directory only after a sign-in, which needs a server and a login"},
		"kubeconfig":      {reason: "reads the stored login; without one it stops before any write"},
		"config edit":     {reason: "creates the editing copy only with a terminal and an editor"},
		"skill install":   {reason: "writes only the harness directories and the user cache directory, which the run points at temporary directories"},
		"skill uninstall": {reason: "writes only the harness directories and the user cache directory, which the run points at temporary directories"},
		"skill status":    {reason: "reads only the harness directories and the user cache directory"},

		"auth list-profiles": {reason: reads},
		"auth list-tokens":   {reason: reads},
		"auth set-server-ca": {reason: "reads the profile before its lock and refuses an unknown one"},
		"auth status":        {reason: reads},
		"completion":         {reason: reads},
		"config path":        {reason: reads},
		"config status":      {reason: reads},
		"telemetry reset":    {reason: reads},
		"telemetry show":     {reason: reads},
		"telemetry status":   {reason: reads},
		"telemetry upload":   {reason: reads},
	}
}

// missingDirEnv gives a run its own home, cache and working directories and
// the file credential store, and returns the home directory, a new directory
// and, below that one, the path of a config directory that does not exist.
// The path is below a directory, never below a plain file: on Windows a path
// below a plain file reads as not-exist, on Linux and macOS as not a
// directory.
func missingDirEnv(t *testing.T) (home, parent, missing string) {
	t.Helper()
	home = directoryRuleEnv(t)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("LocalAppData", filepath.Join(home, "AppData", "Local"))
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	t.Setenv("EDITOR", "rancher-test-no-such-editor")
	t.Setenv("VISUAL", "rancher-test-no-such-editor")
	t.Chdir(t.TempDir())
	parent = t.TempDir()
	return home, parent, filepath.Join(parent, "cfg")
}

// runMissingDir runs argv on a new root with stdin and a time bound, and
// returns stderr and the exit code.
func runMissingDir(t *testing.T, wr wiredRegistry, argv []string, stdin string) (stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	root := wr.root("v-test")
	var out, errOut bytes.Buffer
	root.Writer, root.ErrWriter = &out, &errOut
	root.Reader = strings.NewReader(stdin)
	CaptureArgv(argv)
	err := root.Run(ctx, append([]string{"rancher"}, argv...))
	return errOut.String(), exitCodeOf(root, err)
}

// TestEveryCommandRunsAgainstAMissingConfigDirectoryAsItsRowSays asserts the
// behavior of every command of the registry against a config directory that
// does not exist. A Local command that only removes or changes what the
// directory has (auth logout, auth delete-profile, auth delete-token and auth
// set-default-profile, in every form) is refused with NOT_FOUND at exit 4
// with the directory in its message, and creates nothing; this includes a
// form that the argument checks, the flag checks or the command's own checks
// would refuse with a usage error, because all of them come after the
// directory check. Each of the four commands also has a refused run that
// chooses the directory with RANCHER_CLI_CONFIG_DIR, one that chooses it
// with XDG_CONFIG_HOME and one that uses the platform default directory. A
// command that saves a login, a cached credential or a setting (auth login,
// the setting commands) creates the directory. Every other command, run with no server, leaves the directory
// missing and creates nothing beside it, up to the point where it needs a
// server; a server read that succeeds is run by
// TestAServerCommandThatSucceedsCreatesNothingInAMissingConfigDirectory, two
// reads only. Every Local command needs a row with its expected outcome,
// written here and never read from the descriptor; the author of a Local row
// that is not refused runs the command's write path by hand against a missing
// directory once, because a default line that stops early passes the row. A
// command that is not Local runs its default line (a value for every argument
// and required flag). The test fails when a row, or a descriptor that sets
// RequiresConfigDir, disagrees with the others. Not parallel: it sets the
// process environment and the captured command line.
func TestEveryCommandRunsAgainstAMissingConfigDirectoryAsItsRowSays(t *testing.T) {
	restoreRawArgv(t)
	keyring.MockInit()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	rows := missingDirRows("https://rancher.invalid")

	var descs []runtime.Descriptor
	for _, c := range wr.reg.Commands() {
		descs = append(descs, c.Describe())
	}
	slices.SortFunc(descs, func(a, b runtime.Descriptor) int { return strings.Compare(a.Name, b.Name) })
	require.Greater(t, len(descs), 150)

	known := map[string]bool{}
	ran := 0
	for _, d := range descs {
		known[d.Name] = true
		local := d.CommandType == runtime.Local
		row, hasRow := rows[d.Name]
		require.Equal(t, local, hasRow, "%s: exactly the Local commands have a row", d.Name)

		runs := row.runs
		if len(runs) == 0 {
			line, err := directoryLine(d)
			require.NoError(t, err, "a command whose line cannot be built is a failure")
			runs = []missingDirRun{{argv: line, want: missingDirUntouched}}
		}
		refuses := slices.ContainsFunc(runs, func(r missingDirRun) bool { return r.want == missingDirRefused })
		assert.Equal(t, refuses, d.RequiresConfigDir, "%s: RequiresConfigDir is set exactly on the commands the rows expect to be refused", d.Name)
		if d.RequiresConfigDir {
			assert.True(t, local, "%s: RequiresConfigDir is for Local commands", d.Name)
		}
		for _, r := range runs {
			if r.want != missingDirRefused && local {
				assert.NotEmpty(t, row.reason, "%s: a Local command that is not refused has a reason", d.Name)
			}
			name := strings.Join(r.argv, " ")
			switch r.choice {
			case missingDirByEnv:
				name += " with RANCHER_CLI_CONFIG_DIR"
			case missingDirByXDG:
				name += " with XDG_CONFIG_HOME"
			case missingDirByDefault:
				name += " with the platform default directory"
			}
			t.Run(name, func(t *testing.T) {
				home, parent, missing := missingDirEnv(t)
				argv := slices.Clone(r.argv)
				switch r.choice {
				case missingDirByFlag:
					argv = append([]string{"--config", missing}, argv...)
				case missingDirByEnv:
					t.Setenv(config.EnvConfigDir, missing)
				case missingDirByXDG:
					t.Setenv("XDG_CONFIG_HOME", parent)
					missing = filepath.Join(parent, "rancher")
				case missingDirByDefault:
					def, err := config.PlatformDefaultDir()
					require.NoError(t, err)
					parent, missing = home, def
				}
				label := "rancher " + strings.Join(r.argv, " ")
				stderr, code := runMissingDir(t, wr, argv, r.stdin)
				switch r.want {
				case missingDirRefused:
					assert.Equal(t, 4, code, "%s: %s", label, stderr)
					ce := renderedError(t, "", stderr)
					assert.Equal(t, clierr.CodeNotFound, ce.Code, label)
					assert.Contains(t, ce.Message, clierr.ShellQuote(missing), label)
					assert.Contains(t, ce.Message, "nothing was changed", label)
					assert.NoDirExists(t, missing, label)
					assertNoFiles(t, label, parent)
				case missingDirCreated:
					assert.Equal(t, 0, code, "%s: %s", label, stderr)
					assert.DirExists(t, missing, label)
				case missingDirUntouched:
					assert.NoDirExists(t, missing, label)
					assertNoFiles(t, label, parent)
				}
			})
			ran++
		}
	}
	for name := range rows {
		assert.True(t, known[name], "the row %q is not a command of the registry", name)
	}
	assert.GreaterOrEqual(t, ran, len(descs), "every command runs at least once")
}

// TestNoBareCommandSetsRequiresConfigDir asserts that no command wired as
// bare sets RequiresConfigDir: the bare branch of the engine opens no
// directory and never reads the field.
func TestNoBareCommandSetsRequiresConfigDir(t *testing.T) {
	bare := 0
	for _, e := range buildEntries() {
		if !e.bare {
			continue
		}
		bare++
		d := e.make(runDeps{}).Describe()
		assert.False(t, d.RequiresConfigDir, "%s is bare and its descriptor sets RequiresConfigDir", d.Name)
	}
	assert.Positive(t, bare)
}

// TestRequireConfigDirRefusesOnlyAMissingDirectory asserts the check of a
// command whose descriptor sets RequiresConfigDir: NOT_FOUND for a path that
// reads as not-exist, nothing for a directory, for a plain file (the command
// reports it as it does without the check) and, on Linux and macOS, for a path below a
// plain file, which reads as not a directory there and as not-exist on
// Windows. The check creates nothing.
func TestRequireConfigDirRefusesOnlyAMissingDirectory(t *testing.T) {
	root := t.TempDir()
	plain := filepath.Join(root, "plain")
	require.NoError(t, os.WriteFile(plain, []byte("x"), 0o600))

	cases := []struct {
		name    string
		dir     string
		missing bool
	}{
		{"an existing directory", root, false},
		{"a missing directory", filepath.Join(root, "missing"), true},
		{"a missing directory with missing parents", filepath.Join(root, "a", "b", "c"), true},
		{"a plain file", plain, false},
		{"a path below a plain file", filepath.Join(plain, "cfg"), testfs.OnWindows()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := requireConfigDir(tc.dir)
			if !tc.missing {
				require.NoError(t, err)
				return
			}
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeNotFound, ce.Code)
			assert.Contains(t, ce.Message, clierr.ShellQuote(tc.dir))
		})
	}
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "the check creates nothing")
}

// TestAServerCommandThatSucceedsCreatesNothingInAMissingConfigDirectory
// asserts a read that sends requests to a server and gets answers, with the
// server and token from the environment, leaves a config directory that does
// not exist missing and creates nothing beside it. Not parallel: it sets the
// process environment and the captured command line.
func TestAServerCommandThatSucceedsCreatesNothingInAMissingConfigDirectory(t *testing.T) {
	restoreRawArgv(t)
	keyring.MockInit()
	extraArgsEnv(t)
	rec := &requestRecorder{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.paths = append(rec.paths, r.Method+" "+r.URL.Path)
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","metadata":{},"items":[]}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv(config.EnvURL, srv.URL)
	t.Setenv(config.EnvCACert, string(pemFromServer(t, srv)))
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	for _, line := range []string{"get clusters", "get namespaces --cluster local"} {
		t.Run(line, func(t *testing.T) {
			parent := t.TempDir()
			missing := filepath.Join(parent, "cfg")
			rec.take()
			stderr, code := runMissingDir(t, wr, append([]string{"--config", missing}, strings.Fields(line)...), "")
			assert.Equal(t, 0, code, stderr)
			assert.NotEmpty(t, rec.take(), "the command reached the server")
			assert.NoDirExists(t, missing)
			assertNoFiles(t, line, parent)
		})
	}
}
