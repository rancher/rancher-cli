package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	rt "github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/token"
)

// execExitRow is one row of the closed allowlist of errors that end a run of
// auth get-token or token with no class: the place the run ended at, the code
// and why the error needs none. A code of "" covers every code. A match covers
// only an error whose causes it accepts; a row with none covers the place and
// code, which are the cause of an error raised there before the command's code
// runs.
type execExitRow struct {
	site   string
	code   string
	reason string
	match  func(ce *clierr.Error) bool
}

// raisedBeforeTheCommand is the reason of every row for an error raised before
// the command's own code runs: the fix is the exec entry's arguments or the
// directory, the same for every command.
const raisedBeforeTheCommand = "raised before the command's code runs; the fix is the exec entry's arguments or the directory, the same for every command"

// pipelineCheckRE matches the refusals the pipeline raises before a command's
// code runs, for a flag typed empty or left out, a value outside a flag's
// values, an extra argument, an output format or a color it cannot use, a
// format the command does not allow, --project and --read-only where they do
// not apply. Three refusals of the plugin's own code share these words
// (--server is required, --user-id typed empty, --auth-flow outside its
// values), so the expression accepts them with no class too; the tests of
// internal/token assert each carries its marker.
var pipelineCheckRE = regexp.MustCompile(`^(` +
	`--[a-z-]+ is empty; pass a value( or omit --[a-z-]+)?` +
	`|--[a-z-]+ is required` +
	`|--[a-z-]+ value is not one of .*` +
	`|--(output|color)[= ].*` +
	`|.* takes no arguments; unexpected argument at position [0-9]+` +
	`|.* does not support --output=.*` +
	`|--project does not apply to .*` +
	`|.* is a local command and --read-only does not apply to it.*` +
	`)$`)

func isPipelineCheck(ce *clierr.Error) bool { return pipelineCheckRE.MatchString(ce.Message) }

var execExitRows = []execExitRow{
	{"flag value", "", raisedBeforeTheCommand, nil},
	{"profile flag", "", raisedBeforeTheCommand, nil},
	{"empty config flag", "", raisedBeforeTheCommand, nil},
	{"directory", "", raisedBeforeTheCommand, nil},
	{"run", clierr.CodeValidation, raisedBeforeTheCommand + " (the pipeline's checks of the output format, the color and a flag typed empty)", isPipelineCheck},
	{"run", clierr.CodeGeneric, "a plain error that reaches kubectl as GENERIC with its own text, and whose cause is a cancelled context, a network failure or a failure the plugin marked where it received it (the credential store, a credential helper, the config file, the sign-in flow): no change in the exec block answers it",
		func(ce *clierr.Error) bool { return token.PluginErrorClass(ce) != clierr.ClassUnset }},
	{"run", clierr.CodeInterrupted, "the run was interrupted while the command ran; nothing is wrong with the exec entry", nil},
}

var (
	execExitMu         sync.Mutex
	execExitViolations []string
)

// execExitVerdict is why an error that ended a run of a command is refused:
// the command is an exec plugin command and the error has neither a class nor
// a row of the allowlist. It is empty otherwise.
func execExitVerdict(site string, c *Command, ce *clierr.Error) string {
	if c == nil || c.descriptor == nil || c.descriptor.Shape != rt.ShapeExecJSON {
		return ""
	}
	if ce.Class() != clierr.ClassUnset {
		return ""
	}
	for _, row := range execExitRows {
		if row.site == site && (row.code == "" || row.code == ce.Code) && (row.match == nil || row.match(ce)) {
			return ""
		}
	}
	return fmt.Sprintf("the %s error ending a run at %q has no class and no allowlist row", ce.Code, site)
}

// judgeExecExit is the test hook: it records the refusal of an error that ends
// a run of an exec plugin command, and the test that ran it.
func judgeExecExit(site string, c *Command, ce *clierr.Error) {
	why := execExitVerdict(site, c, ce)
	if why == "" {
		return
	}
	caller := "an unknown test"
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		if strings.Contains(f.Function, ".Test") {
			caller = f.Function
			break
		}
		if !more {
			break
		}
	}
	execExitMu.Lock()
	defer execExitMu.Unlock()
	execExitViolations = append(execExitViolations, fmt.Sprintf("%s: %s: %q", caller, why, ce.Message))
}

// failOnExecExitViolations fails the package for every error that ended a run
// of an exec plugin command with no class and no allowlist row.
func failOnExecExitViolations(code int, w io.Writer) int {
	execExitMu.Lock()
	defer execExitMu.Unlock()
	if len(execExitViolations) == 0 {
		return code
	}
	_, _ = fmt.Fprintln(w, "errors that ended a run of auth get-token or token without a class or an allowlist row:")
	for _, v := range execExitViolations {
		_, _ = fmt.Fprintln(w, "  "+v)
	}
	return 1
}

// TestTheExecExitHookRefusesAnErrorWithNoClassAndNoRow asserts what the hook
// judges at the exit of an exec plugin command: an error raised before the
// command's code with a site and code no row names is refused; an error with a
// class, a row, or a command that is no exec plugin command is not. A new
// refusal before the command with no row fails here and in every test that
// reaches it.
func TestTheExecExitHookRefusesAnErrorWithNoClassAndNoRow(t *testing.T) {
	t.Parallel()
	plugin := &Command{descriptor: &rt.Descriptor{Shape: rt.ShapeExecJSON}}
	other := &Command{descriptor: &rt.Descriptor{Shape: rt.ShapeTabular}}
	unclassified := clierr.New(clierr.CodeAuth, "x")

	assert.NotEmpty(t, execExitVerdict("run", plugin, unclassified), "an Execute error with no class and no row")
	assert.NotEmpty(t, execExitVerdict("run", plugin, clierr.New(clierr.CodeGeneric, "x")), "a plain failure whose causes hold no type or marker")
	assert.NotEmpty(t, execExitVerdict("run", plugin, clierr.New(clierr.CodeGeneric, "x").WithCause(errors.New("a failure nothing marked"))))
	assert.Empty(t, execExitVerdict("run", plugin, clierr.New(clierr.CodeGeneric, "x").WithCause(context.DeadlineExceeded)), "a stopped call")
	assert.Empty(t, execExitVerdict("run", plugin, clierr.New(clierr.CodeGeneric, "x").WithCause(&url.Error{Op: "Get", URL: "https://r.example.com", Err: io.EOF})), "a network failure")
	assert.NotEmpty(t, execExitVerdict("a new place", plugin, clierr.New(clierr.CodeValidation, "x")), "a refusal before the command with no row")
	assert.Empty(t, execExitVerdict("run", plugin, clierr.New(clierr.CodeAuth, "x").WithClass(clierr.ClassFixInKubeconfig)))
	assert.Empty(t, execExitVerdict("flag value", plugin, clierr.New(clierr.CodeValidation, "x")))
	assert.NotEmpty(t, execExitVerdict("run", plugin, clierr.New(clierr.CodeValidation, "x")), "a refusal of the command's code that nothing marked")
	assert.NotEmpty(t, execExitVerdict("run", plugin, clierr.New(clierr.CodeValidation, "the plugin cannot name its login entry for this server")))
	for _, ce := range []*clierr.Error{
		rt.EmptyValueError("output"),
		rt.EmptyValueError("color"),
		clierr.New(clierr.CodeValidation, "--user-id is empty; pass a value"),
		clierr.New(clierr.CodeValidation, "--output template is empty; pass -o template='{{ .field }}'"),
		clierr.New(clierr.CodeValidation, "--color=\"x\" is not one of auto|always|never"),
		clierr.New(clierr.CodeValidation, "--output=\"x\" is not one of table|wide|json|yaml|name|template=<go-template>"),
		clierr.New(clierr.CodeValidation, "auth get-token does not support --output=name; allowed: json"),
		clierr.New(clierr.CodeValidation, "--auth-flow value is not one of devicecode|authcode"),
		clierr.New(clierr.CodeValidation, "--user is required"),
		clierr.New(clierr.CodeValidation, "auth get-token takes no arguments; unexpected argument at position 1"),
		clierr.New(clierr.CodeValidation, "--project does not apply to token"),
		clierr.New(clierr.CodeValidation, "token is a local command and --read-only does not apply to it; run it without --read-only"),
	} {
		assert.Empty(t, execExitVerdict("run", plugin, ce), "a check of the pipeline: %s", ce.Message)
	}
	for _, text := range []string{
		"--server is required",
		"--user-id is empty; pass a value or omit --user-id",
		"--auth-flow value is not one of devicecode|authcode",
	} {
		assert.Empty(t, execExitVerdict("run", plugin, clierr.New(clierr.CodeValidation, text)), "a refusal of the plugin with a pipeline's wording, which this hook cannot refuse unmarked: %s", text)
	}
	assert.Empty(t, execExitVerdict("a new place", other, unclassified), "a command that is no exec plugin command")
}

// TestEveryExecExitRowHasItsReason asserts each row of the closed allowlist
// names a place and a reason.
func TestEveryExecExitRowHasItsReason(t *testing.T) {
	t.Parallel()
	for _, row := range execExitRows {
		require.NotEmpty(t, row.site)
		assert.NotEmpty(t, row.reason, row.site+" "+row.code)
	}
}
