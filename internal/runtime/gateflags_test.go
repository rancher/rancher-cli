package runtime

import (
	"bytes"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func typedFlags(names ...string) mapInput {
	in := mapInput{b: map[string]bool{}, is: map[string]bool{}}
	for _, n := range names {
		in.is[n] = true
	}
	return in
}

// TestGateFlagsAreTheRegistryEntriesOnlyAMutatingCommandTakes asserts that
// the flags a read-only or local command refuses are the global flags the
// registry marks for mutating commands, other than --dry-run, in registry
// order. A flag added to the registry is refused without another edit.
func TestGateFlagsAreTheRegistryEntriesOnlyAMutatingCommandTakes(t *testing.T) {
	t.Parallel()
	var want []string
	for _, f := range GlobalFlags() {
		if f.AppliesTo == "mutating" && f.Name != "--dry-run" {
			want = append(want, f.Name[2:])
		}
	}
	require.NotEmpty(t, want)
	assert.Equal(t, want, gateFlags())
}

// TestRunRefusesTypedGateFlagsOnReadOnlyAndLocalCommands asserts that a
// read-only or local command given any of the gate flags, alone or
// together, typed true or false, is refused with VALIDATION, the exact
// text and a hint to its help, and that the command does not run.
func TestRunRefusesTypedGateFlagsOnReadOnlyAndLocalCommands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind    CommandType
		name    string
		word    string
		typed   []string
		message string
	}{
		{ReadOnly, "get pod", "read-only", []string{"apply"}, "get pod: --apply does not apply to a read-only command; run it without --apply"},
		{ReadOnly, "get pod", "read-only", []string{"yes"}, "get pod: --yes does not apply to a read-only command; run it without --yes"},
		{ReadOnly, "get pod", "read-only", []string{"allow-deprecated"}, "get pod: --allow-deprecated does not apply to a read-only command; run it without --allow-deprecated"},
		{Local, "config path", "local", []string{"apply"}, "config path: --apply does not apply to a local command; run it without --apply"},
		{Local, "config path", "local", []string{"apply", "yes"}, "config path: --apply and --yes do not apply to a local command; run it without --apply and --yes"},
		{Local, "config path", "local", []string{"yes", "allow-deprecated"}, "config path: --yes and --allow-deprecated do not apply to a local command; run it without --yes and --allow-deprecated"},
		{Local, "config path", "local", []string{"apply", "yes", "allow-deprecated"}, "config path: --apply, --yes and --allow-deprecated do not apply to a local command; run it without --apply, --yes and --allow-deprecated"},
		{ReadOnly, "get pod", "read-only", []string{"apply", "yes", "allow-deprecated"}, "get pod: --apply, --yes and --allow-deprecated do not apply to a read-only command; run it without --apply, --yes and --allow-deprecated"},
	} {
		for _, value := range []bool{true, false} {
			t.Run(tc.name+" "+tc.message+" "+map[bool]string{true: "true", false: "false"}[value], func(t *testing.T) {
				t.Parallel()
				calls := 0
				in := typedFlags(tc.typed...)
				for _, n := range tc.typed {
					in.b[n] = value
				}
				var out, errBuf bytes.Buffer
				_, ce := Run(t.Context(), countingLocal{d: Descriptor{Name: tc.name, CommandType: tc.kind}, calls: &calls}, in,
					IO{Out: &out, Err: &errBuf, Format: "json", Apply: value, Yes: value, AllowDeprecated: value}, safety.Binding{})
				require.NotNil(t, ce)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Equal(t, tc.message, ce.Message)
				assert.Equal(t, "rancher "+tc.name+" --help", ce.Hint)
				assert.Zero(t, calls, "Execute is not called")
			})
		}
	}
}

// TestRunTakesGateFlagsOnAMutatingCommand asserts that checkLine accepts a
// mutating command with every gate flag and --dry-run typed.
func TestRunTakesGateFlagsOnAMutatingCommand(t *testing.T) {
	t.Parallel()
	in := typedFlags(append(gateFlags(), FlagDryRun)...)
	assert.Nil(t, checkLine(fakeMutating{d: mutatingDesc()}, mutatingDesc(), in, IO{Format: "json", DryRun: true}))
}

// TestRunRefusesATypedDryRunWhateverItsValue asserts that --dry-run typed
// on a read-only or local command is refused with DRY_RUN_NOT_APPLICABLE
// and its message, whether it is typed true or false and whether a gate
// flag is typed beside it.
func TestRunRefusesATypedDryRunWhateverItsValue(t *testing.T) {
	t.Parallel()
	for _, kind := range []CommandType{ReadOnly, Local} {
		for _, tc := range []struct {
			name   string
			in     mapInput
			dryRun bool
		}{
			{"true", mapInput{b: map[string]bool{FlagDryRun: true}, is: map[string]bool{FlagDryRun: true}}, true},
			{"false", mapInput{b: map[string]bool{FlagDryRun: false}, is: map[string]bool{FlagDryRun: true}}, false},
			{"with a gate flag", typedFlags(FlagDryRun, "apply"), false},
		} {
			t.Run(string(kind)+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				calls := 0
				var out, errBuf bytes.Buffer
				_, ce := Run(t.Context(), countingLocal{d: Descriptor{Name: "get thing", CommandType: kind}, calls: &calls}, tc.in,
					IO{Out: &out, Err: &errBuf, Format: "json", DryRun: tc.dryRun}, safety.Binding{})
				require.NotNil(t, ce)
				assert.Equal(t, clierr.CodeDryRunNotApplicable, ce.Code)
				assert.Equal(t, "get thing is a "+commandKind(kind)+" command; re-run without --dry-run; it needs no --apply, --yes or --allow-deprecated either", ce.Message)
				assert.Zero(t, calls)
			})
		}
	}
}

// TestRunPassesAReadOnlyOrLocalCommandWithNoGateFlag asserts that a
// read-only or local command runs when a global flag that is not a gate
// flag (--no-input) is typed.
func TestRunPassesAReadOnlyOrLocalCommandWithNoGateFlag(t *testing.T) {
	t.Parallel()
	for _, kind := range []CommandType{ReadOnly, Local} {
		calls := 0
		var out, errBuf bytes.Buffer
		_, ce := Run(t.Context(), countingLocal{d: Descriptor{Name: "config path", CommandType: kind}, calls: &calls},
			typedFlags("no-input"), IO{Out: &out, Err: &errBuf, Format: "json"}, safety.Binding{})
		require.Nil(t, ce, kind)
		assert.Equal(t, 1, calls, kind)
	}
}
