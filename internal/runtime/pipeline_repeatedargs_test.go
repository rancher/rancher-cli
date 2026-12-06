package runtime

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// repeatingGet is a read command whose one argument takes one or more names.
var repeatingGet = Descriptor{Name: "get widget", CommandType: ReadOnly, Args: []ArgSpec{{Name: "name", Type: "stringSlice"}}}

// TestValidateInputTakesEveryValueOfARepeatingArgument asserts that a command
// whose last argument repeats runs with no value, one value and any number of
// distinct values.
func TestValidateInputTakesEveryValueOfARepeatingArgument(t *testing.T) {
	t.Parallel()
	many := make([]string, 3000)
	for i := range many {
		many[i] = fmt.Sprint("w", i)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no value", nil},
		{"one value", []string{"a"}},
		{"one empty value", []string{""}},
		{"two values", []string{"a", "b"}},
		{"many values", many},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := 0
			var out, errBuf bytes.Buffer
			_, ce := Run(t.Context(), countingRead{d: repeatingGet, runs: &runs}, mapInput{a: tc.args}, IO{Out: &out, Err: &errBuf, Format: "json"}, safety.Binding{})
			require.Nil(t, ce)
			assert.Equal(t, 1, runs)
		})
	}
}

// TestValidateInputRefusesARepeatedValueTypedTwiceOrEmpty asserts that among
// several values of a repeating argument, a value given more than once and an
// empty value are refused before the command runs, with the command's help as
// the hint; a command that takes a secret input names the value by its
// position.
func TestValidateInputRefusesARepeatedValueTypedTwiceOrEmpty(t *testing.T) {
	t.Parallel()
	secret := repeatingGet
	secret.SecretInput = true
	for _, tc := range []struct {
		name    string
		d       Descriptor
		args    []string
		message string
	}{
		{"a value given twice", repeatingGet, []string{"a", "b", "a"}, "get widget: <name> 'a' is given more than once; give each name once"},
		{"a value given twice, adjacent", repeatingGet, []string{"a", "a"}, "get widget: <name> 'a' is given more than once; give each name once"},
		{"a secret input: the value named by its position", secret, []string{"s3cretcanary9", "s3cretcanary9"}, "get widget: <name> at position 2 is given more than once; give each name once"},
		{"an empty value", repeatingGet, []string{"a", ""}, "get widget: argument <name> at position 2 is empty"},
		{"an empty first value", repeatingGet, []string{"", "a"}, "get widget: argument <name> at position 1 is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := 0
			var out, errBuf bytes.Buffer
			_, ce := Run(t.Context(), countingRead{d: tc.d, runs: &runs}, mapInput{a: tc.args}, IO{Out: &out, Err: &errBuf, Format: "json"}, safety.Binding{})
			require.NotNil(t, ce)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, tc.message, ce.Message)
			assert.Equal(t, "rancher get widget --help", ce.Hint)
			assert.Equal(t, 2, ce.ExitCode())
			assert.Zero(t, runs, "the command must not run")
		})
	}
}

// TestRepeatedArgValues asserts which typed words are the values of a
// repeating last argument.
func TestRepeatedArgValues(t *testing.T) {
	t.Parallel()
	two := []ArgSpec{{Name: "client", Type: "string"}, {Name: "name", Type: "stringSlice"}}
	assert.Equal(t, []string{"a", "b"}, RepeatedArgValues(repeatingGet.Args, []string{"a", "b"}))
	assert.Equal(t, []string{"a", "b"}, RepeatedArgValues(two, []string{"c", "a", "b"}))
	assert.Nil(t, RepeatedArgValues(two, []string{"c"}))
	assert.Nil(t, RepeatedArgValues([]ArgSpec{{Name: "name", Type: "string"}}, []string{"a"}))
	assert.Equal(t, 1, MaxArgs([]ArgSpec{{Name: "name", Type: "string"}}))
	assert.False(t, RepeatsLastArg(nil))
	assert.True(t, RepeatsLastArg(two))
}

// TestUsageLinesShowARepeatingArgument asserts that the usage line of
// rancher schema and the argument list of a refusal show a repeating
// argument as [name...].
func TestUsageLinesShowARepeatingArgument(t *testing.T) {
	t.Parallel()
	assert.Equal(t, " [name...]", argSummary(repeatingGet.Args))
	assert.Equal(t, " <client> <name...>", argSummary([]ArgSpec{{Name: "client", Type: "string", Required: true}, {Name: "name", Type: "stringSlice", Required: true}}))
	assert.Equal(t, "takes at most 1 argument ([name...])", declaredArgs(repeatingGet.Args))
}
