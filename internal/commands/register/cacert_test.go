package register

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
)

// TestPrepareConnectingPreflightsWithTheVariableAndKeepsTheSavedCA asserts
// the probe of a login that connects with RANCHER_CLI_CACERT: the preflight
// runs with the variable's bytes, while the saved selector and its own
// bytes, which the commit rechecks, are the entry's.
func TestPrepareConnectingPreflightsWithTheVariableAndKeepsTheSavedCA(t *testing.T) {
	saved := cmdtest.WriteCAFile(t, cmdtest.CAPem1)
	variable := cmdtest.WriteCAFile(t, cmdtest.CAPem2)
	var got []string
	preflight := func(_ context.Context, _, ca string) (string, error) {
		got = append(got, ca)
		return "v2.20.0", nil
	}

	p, err := PrepareConnecting(t.Context(), preflight, "https://r.ex", saved, variable)
	require.NoError(t, err)
	assert.Equal(t, []string{cmdtest.CAPem2}, got)
	assert.Equal(t, saved, p.CASelector)
	assert.Equal(t, cmdtest.CAPem1, p.CABytes, "the saved CA's own bytes")
	assert.Equal(t, cmdtest.CAPem2, p.ConnectionBytes)
	assert.True(t, p.FromEnvironment)

	got = nil
	p, err = PrepareConnecting(t.Context(), preflight, "https://r.ex", "", variable)
	require.NoError(t, err)
	assert.Equal(t, []string{cmdtest.CAPem2}, got)
	assert.Empty(t, p.CASelector, "the variable is never the saved CA")
	assert.Empty(t, p.CABytes)
	assert.True(t, p.FromEnvironment)

	got = nil
	p, err = Prepare(t.Context(), preflight, "https://r.ex", saved)
	require.NoError(t, err)
	assert.Equal(t, []string{cmdtest.CAPem1}, got, "no variable: the saved CA connects")
	assert.Equal(t, cmdtest.CAPem1, p.ConnectionBytes)
	assert.False(t, p.FromEnvironment)
}

// TestPrepareConnectingReadsTheVariableOnlyForHTTPS asserts the variable is
// not resolved for an http URL, where no CA applies: nothing was connected
// with it.
func TestPrepareConnectingReadsTheVariableOnlyForHTTPS(t *testing.T) {
	p, err := PrepareConnecting(t.Context(), nil, "http://r.ex", "", "/nonexistent/ca.pem")
	require.NoError(t, err)
	assert.Empty(t, p.ConnectionBytes)
	assert.False(t, p.FromEnvironment)
}

// TestPrepareConnectingNamesTheUnreadableCA asserts an unreadable variable
// is "reading RANCHER_CLI_CACERT: ...", and an unreadable saved CA fails
// first with its own text, even when the variable applies.
func TestPrepareConnectingNamesTheUnreadableCA(t *testing.T) {
	good := cmdtest.WriteCAFile(t, cmdtest.CAPem1)
	_, err := PrepareConnecting(t.Context(), nil, "https://r.ex", good, "/nonexistent/variable.pem")
	require.ErrorContains(t, err, "reading RANCHER_CLI_CACERT: ")
	require.ErrorContains(t, err, "the file does not exist")
	assert.NotContains(t, err.Error(), "variable.pem")

	_, err = PrepareConnecting(t.Context(), nil, "https://r.ex", "/nonexistent/saved.pem", good)
	require.ErrorContains(t, err, "reading --cacert: ")
	require.ErrorContains(t, err, "the file does not exist")
	assert.NotContains(t, err.Error(), "saved.pem")
}
