package cli

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// lineOutcome is what one command line did: what it wrote, the exit code
// the process would have, and the code and message of the error envelope
// on stderr (empty when stderr holds none).
type lineOutcome struct {
	stdout, stderr string
	exit           int
	code, message  string
}

// runLine runs argv, which carries -o json when an envelope is wanted,
// through a fresh root. The exit code is the one Run returns.
func runLine(t *testing.T, argv []string) lineOutcome {
	t.Helper()
	stdout, stderr, code := runHelpArgvAsMain(t, argv...)
	out := lineOutcome{stdout: stdout, stderr: stderr, exit: code}
	if stderr != "" {
		var env errEnvelope
		if json.Unmarshal([]byte(stderr), &env) == nil {
			out.code, out.message = env.Data.Error.Code, env.Data.Error.Message
		}
	}
	return out
}

// TestUnknownCommandIsReportedBeforeAnythingAfterIt asserts, for the root
// and every command with subcommands, that a first word the command does
// not know is reported as an unknown command whatever is typed after it (a
// flag the command does not define, -A, --version, -v), that an empty
// first word is reported the same way instead of showing help, that a
// blank first word keeps being reported, and that --help before an empty
// word still shows the command's own help. Every command in the tree must
// stop flag parsing after its first word, which is what makes the first
// word win. Not parallel: the captured argv is process-wide.
func TestUnknownCommandIsReportedBeforeAnythingAfterIt(t *testing.T) {
	restoreRawArgv(t)

	nodes := levelCommands(t)
	paths := []string{}
	for _, path := range slices.Sorted(maps.Keys(nodes)) {
		if path == "" || len(nodes[path].VisibleCommands()) > 0 {
			paths = append(paths, path)
		}
	}
	require.Contains(t, paths, "")
	require.Greater(t, len(paths), 1)

	rows := []struct {
		words   []string
		message string
	}{
		{[]string{"bogusword", "--madeupflag", "v"}, `unknown command "bogusword"`},
		{[]string{"bogusword", "-A"}, `unknown command "bogusword"`},
		{[]string{"bogusword", "--version"}, `unknown command "bogusword"`},
		{[]string{"bogusword", "-v"}, `unknown command "bogusword"`},
		{[]string{""}, `unknown command ""`},
		{[]string{"", "--madeupflag", "v"}, `unknown command ""`},
		{[]string{"", "pod"}, `unknown command ""`},
		{[]string{"", "--help"}, `unknown command ""`},
		{[]string{" "}, `unknown command " "`},
		{[]string{"--help", ""}, ""},
	}

	for _, path := range paths {
		node := nodes[path]
		name := path
		if path == "" {
			name = "root"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("stops flag parsing after the first word", func(t *testing.T) {
				assert.True(t, node.StopAtFirstWord)
			})

			prefix := append([]string{"-o", "json"}, strings.Fields(path)...)
			usageName := strings.TrimSpace("rancher " + path)
			usage := regexp.MustCompile(`(?m)^USAGE:\n\s+` + regexp.QuoteMeta(usageName) + `( |$)`)
			for _, row := range rows {
				quoted := make([]string, len(row.words))
				for i, word := range row.words {
					quoted[i] = strconv.Quote(word)
				}
				t.Run(strings.Join(quoted, " "), func(t *testing.T) {
					got := runLine(t, append(slices.Clone(prefix), row.words...))
					if row.message == "" {
						assert.Equal(t, 0, got.exit)
						assert.Empty(t, got.stderr)
						assert.Regexp(t, usage, got.stdout)
						return
					}
					assert.Equal(t, 2, got.exit)
					assert.Empty(t, got.stdout)
					assert.Equal(t, "VALIDATION", got.code, "stderr: %s", got.stderr)
					assert.Equal(t, row.message, got.message)
				})
			}
		})
	}
}

// TestKnownCommandLinesKeepTheirResult asserts the result of command lines
// that name a known command first, or end flag parsing before any word, so
// that stopping flag parsing after an unknown first word leaves them as
// they were: flag errors from a leaf and from before the first word, the
// -A detail, a leaf run after --, an unknown argument after --, the version,
// the help pages and the refusal of a bare - before more arguments. Not
// parallel: the captured command line is process-wide.
func TestKnownCommandLinesKeepTheirResult(t *testing.T) {
	restoreRawArgv(t)

	const flagError = "flag provided but not defined: --madeupflag; pass --help for usage"
	const helpPointer = "; pass --help for usage"
	const allNamespaces = "flag provided but not defined: -A; there is no all-namespaces flag"
	// A group that reports an undefined flag with no leaf command left on the
	// line may hold a command that takes a secret, so the flag is named by its
	// position, not as typed.
	const noLeafFlagError = "unknown flag at argument 4 after rancher; pass --help for usage"
	const noLeafAllNamespaces = "unknown flag at argument 4 after rancher; there is no all-namespaces flag"
	const getDetail = " - a get command lists every namespace when you omit --namespace, except for a kind with a default namespace (fleet-default); use --namespace for a kind that takes one"

	rows := []struct {
		argv    []string
		exit    int
		message string
		stdout  string
	}{
		{[]string{"-o", "json", "get", "pod", "--madeupflag", "v"}, 2, flagError, ""},
		{[]string{"get", "-o", "json", "pod", "--madeupflag", "v"}, 2, flagError, ""},
		{[]string{"-o", "json", "get", "--madeupflag", "v", "pod"}, 2, noLeafFlagError, ""},
		{[]string{"-o", "json", "get", "-A"}, 2, noLeafAllNamespaces + getDetail + helpPointer, ""},
		{[]string{"-o", "json", "get", "pod", "-A"}, 2, allNamespaces + getDetail + helpPointer, ""},
		{[]string{"-o", "json", "access", "-A", "list"}, 2, allNamespaces + helpPointer, ""},
		{[]string{"-o", "json", "get", "--", "pod"}, 2, "--cluster is required; Rancher's own namespaces (cattle-system, cattle-tokens, cattle-fleet-system) live on the local cluster, pass --cluster local", ""},
		{[]string{"-o", "json", "get", "bogus", "--", "--madeupflag"}, 2, `unknown command "bogus"`, ""},
		{[]string{"-o", "json", "get", "-", "--madeupflag", "v"}, 2, bareDashCountMessage(2), ""},
		{[]string{"--version"}, 0, "", `^rancher version v-test\n$`},
		{[]string{"-v"}, 0, "", `^rancher version v-test\n$`},
		{[]string{"get"}, 0, "", `(?m)^USAGE:\n\s+rancher get( |$)`},
		{nil, 0, "", `(?m)^USAGE:\n\s+rancher( |$)`},
	}

	for _, row := range rows {
		name := strings.Join(row.argv, " ")
		if name == "" {
			name = "no words"
		}
		t.Run(name, func(t *testing.T) {
			got := runLine(t, row.argv)
			assert.Equal(t, row.exit, got.exit)
			if row.message != "" {
				assert.Empty(t, got.stdout)
				assert.Equal(t, "VALIDATION", got.code, "stderr: %s", got.stderr)
				assert.Equal(t, row.message, got.message)
				return
			}
			assert.Empty(t, got.stderr)
			assert.Regexp(t, row.stdout, got.stdout)
		})
	}
}

// TestWrongGuessesOfTheAuthCommandsPointAtTheRealOnes asserts that auth
// list, auth ls and a top-level login are unknown commands whose message
// says which command does the job, with a hint that shows the help of the
// group or the command, and that the guess of another command keeps the
// generic hint. Not parallel: the captured argv is process-wide.
func TestWrongGuessesOfTheAuthCommandsPointAtTheRealOnes(t *testing.T) {
	restoreRawArgv(t)
	dir := t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	t.Setenv(config.EnvProfile, "")
	dirFragment, ok := clierr.FlagFragment("--config", config.CanonicalDir(dir))
	require.True(t, ok)
	for _, row := range []struct {
		argv []string
		want string
		hint string
	}{
		{[]string{"-o", "json", "auth", "list"}, `unknown command "list"; there is no auth list command; ` + "`rancher " + dirFragment + " auth list-profiles`" + " lists the profiles", "rancher auth --help"},
		{[]string{"-o", "json", "auth", "ls"}, `unknown command "ls"; there is no auth ls command; ` + "`rancher " + dirFragment + " auth list-profiles`" + " lists the profiles", "rancher auth --help"},
		{[]string{"-o", "json", "login"}, `unknown command "login"; there is no login command; ` + "`rancher " + dirFragment + " auth login`" + " logs in to a Rancher server", "rancher auth login --help"},
		{[]string{"-o", "json", "auth", "bogus"}, `unknown command "bogus"`, "rancher schema"},
		{[]string{"-o", "json", "get", "login"}, `unknown command "login"`, "rancher schema"},
	} {
		t.Run(strings.Join(row.argv, " "), func(t *testing.T) {
			stdout, stderr, code := runHelpArgvAsMain(t, row.argv...)
			assert.Equal(t, 2, code)
			assert.Empty(t, stdout)
			var env errEnvelope
			require.NoError(t, json.Unmarshal([]byte(stderr), &env), stderr)
			assert.Equal(t, "VALIDATION", env.Data.Error.Code)
			assert.Equal(t, row.want, env.Data.Error.Message)
			assert.Equal(t, row.hint, env.Data.Error.Hint)
		})
	}
}

// TestRawArgvErrorCommandsCarryTheConfigDirectoryAndProfileOfTheRun asserts
// that a command in the message of an unknown command or of a flag error (both
// raised before any flag has parsed) carries the --config of the line (in each
// spelling of the flag) or of RANCHER_CLI_CONFIG_DIR, and the --profile of the
// line as typed; that pasting the command then opens the same directory; that
// a blank --profile value leaves --profile out and a blank --config value is
// read as not typed; and that RANCHER_CLI_PROFILE is not read. Not parallel:
// the captured argv is process-wide.
func TestRawArgvErrorCommandsCarryTheConfigDirectoryAndProfileOfTheRun(t *testing.T) {
	restoreRawArgv(t)
	keyring.MockInit()
	t.Setenv(config.EnvConfigDir, "")
	t.Setenv(config.EnvProfile, "")
	dir := t.TempDir()
	dirFragment, ok := clierr.FlagFragment("--config", config.CanonicalDir(dir))
	require.True(t, ok)

	listProfiles := "`rancher " + dirFragment + " auth list-profiles`"
	login := "`rancher " + dirFragment + " auth login`"
	projects := "`rancher " + dirFragment + " access projects`"
	plainProjects := "`rancher access projects`"
	profileFragment, ok := clierr.ProfileFragment("work")
	require.True(t, ok)
	listProfilesOfProfile := "`rancher " + dirFragment + " " + profileFragment + " auth list-profiles`"
	projectsOfProfile := "`rancher " + dirFragment + " " + profileFragment + " access projects`"
	for _, row := range []struct {
		name     string
		env      map[string]string
		argv     []string
		contains string
	}{
		{"unknown command, --config", nil, []string{"-o", "json", "--config", dir, "auth", "list"}, listProfiles},
		{"unknown command, -c", nil, []string{"-o", "json", "-c", dir, "auth", "ls"}, listProfiles},
		{"unknown command, --config=", nil, []string{"-o", "json", "--config=" + dir, "login"}, login},
		{"unknown command, --config after the words", nil, []string{"-o", "json", "auth", "list", "--config", dir}, listProfiles},
		{"flag error, -A", nil, []string{"-o", "json", "--config", dir, "get", "project", "-A"}, projects},
		{"flag error, --all-clusters", nil, []string{"-o", "json", "--config", dir, "get", "project", "--all-clusters"}, projects},
		{"RANCHER_CLI_CONFIG_DIR", map[string]string{config.EnvConfigDir: dir}, []string{"-o", "json", "get", "project", "-A"}, projects},
		{"unknown command, --profile", nil, []string{"-o", "json", "--config", dir, "--profile", "work", "auth", "list"}, listProfilesOfProfile},
		{"unknown command, --profile=", nil, []string{"-o", "json", "--config", dir, "--profile=work", "auth", "list"}, listProfilesOfProfile},
		{"flag error, --profile", nil, []string{"-o", "json", "--config", dir, "--profile", "work", "get", "project", "-A"}, projectsOfProfile},
		{"flag error, --profile after the words", nil, []string{"-o", "json", "--config", dir, "get", "project", "-A", "--profile", "work"}, projectsOfProfile},
		{"RANCHER_CLI_PROFILE", map[string]string{config.EnvProfile: "work"}, []string{"-o", "json", "--config", dir, "get", "project", "-A"}, projects},
		{"a blank --profile", nil, []string{"-o", "json", "--config", dir, "--profile", " ", "get", "project", "-A"}, projects},
		{"a blank --config", nil, []string{"-o", "json", "--config", " ", "get", "project", "-A"}, plainProjects},
	} {
		t.Run(row.name, func(t *testing.T) {
			for name, value := range row.env {
				t.Setenv(name, value)
			}
			got := runLine(t, row.argv)
			assert.Equal(t, 2, got.exit, "stderr: %s", got.stderr)
			assert.Equal(t, "VALIDATION", got.code, "stderr: %s", got.stderr)
			assert.Contains(t, got.message, row.contains)
		})
	}
}
