package token

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestPluginRefusalsThatShareAPipelineTextCarryTheirMarker asserts each
// refusal of auth get-token and token whose wording is also the wording of a
// check the command pipeline raises before any command runs (a flag that is
// required, typed empty, or outside its values) says the exec block is the
// fix. The hook in internal/cli accepts the pipeline's own checks only by the
// pipeline's marker. A refusal here that lost its marker fails the hook in
// any internal/cli test that reaches it, and always fails this test. The
// --cluster refusal is a second check behind the pipeline's own refusal of the
// same words; the hook never sees it from a command line.
func TestPluginRefusalsThatShareAPipelineTextCarryTheirMarker(t *testing.T) {
	isolateIdPCalls(t)
	for _, tc := range []struct {
		name string
		text string
		err  func(t *testing.T) error
	}{
		{"a flag-driven call with no --server", "--server is required", func(*testing.T) error {
			return serverRequiredError()
		}},
		{"a --user-id typed empty", "--user-id is empty; pass a value or omit --user-id", func(*testing.T) error {
			_, err := readUserID(tin{s: map[string]string{"user-id": ""}})
			return err
		}},
		{"a --cluster typed empty", "--cluster is empty; pass a value or omit --cluster", func(t *testing.T) error {
			t.Helper()
			_, err := tokenCmd{}.Execute(t.Context(), tin{s: map[string]string{"cluster": ""}}, nil)
			return err
		}},
		{"an --auth-flow outside its values", "--auth-flow value is not one of ", func(t *testing.T) error {
			t.Helper()
			_, _, err := runIdPCall(t, idpCalls[0], deviceFailsServer(t), map[string]string{"auth-flow": "x"})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.err(t)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			require.Contains(t, ce.Message, tc.text)
			assert.Equal(t, clierr.ClassFixInKubeconfig, PluginErrorClass(err), "the refusal carries the marker: %s", ce.Message)
		})
	}
}
