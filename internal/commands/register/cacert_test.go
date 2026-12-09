package register

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testfs"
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

	p, err := PrepareConnecting(t.Context(), preflight, "https://r.ex", saved, flagCA, variable)
	require.NoError(t, err)
	assert.Equal(t, []string{cmdtest.CAPem2}, got)
	assert.Equal(t, saved, p.CASelector)
	assert.Equal(t, cmdtest.CAPem1, p.CABytes, "the saved CA's own bytes")
	assert.Equal(t, cmdtest.CAPem2, p.ConnectionBytes)
	assert.True(t, p.FromEnvironment)

	got = nil
	p, err = PrepareConnecting(t.Context(), preflight, "https://r.ex", "", flagCA, variable)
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
	p, err := PrepareConnecting(t.Context(), nil, "http://r.ex", "", flagCA, "/nonexistent/ca.pem")
	require.NoError(t, err)
	assert.Empty(t, p.ConnectionBytes)
	assert.False(t, p.FromEnvironment)
}

// flagCA is the source of a CA the command was given as --cacert.
var flagCA = config.CASource{Kind: config.CASourceFlag}

// TestPrepareConnectingSaysTheSourceOfAnUnreadableCA asserts an unreadable
// variable is refused with VALIDATION and the whole text "RANCHER_CLI_CACERT
// cannot be read: <reason>; unset it, or set it to the path of a file with the
// server's CA certificate", and an unreadable CA fails first with the whole
// text that says where it came from, the flag or the profile that saves it with
// its clause, even when the variable applies; neither has the path.
func TestPrepareConnectingSaysTheSourceOfAnUnreadableCA(t *testing.T) {
	good := cmdtest.WriteCAFile(t, cmdtest.CAPem1)
	variable := filepath.Join(t.TempDir(), "variable.pem")
	_, err := PrepareConnecting(t.Context(), nil, "https://r.ex", good, flagCA, variable)
	assertCARefusal(t, err, "RANCHER_CLI_CACERT cannot be read: "+testfs.ReadReason(t, variable)+
		"; unset it, or set it to the path of a file with the server's CA certificate")
	assert.NotContains(t, err.Error(), "variable.pem")

	saved := filepath.Join(t.TempDir(), "saved.pem")
	_, err = PrepareConnecting(t.Context(), nil, "https://r.ex", saved, flagCA, good)
	assertCARefusal(t, err, "--cacert cannot be read: "+testfs.ReadReason(t, saved))
	assert.NotContains(t, err.Error(), "saved.pem")

	_, err = PrepareConnecting(t.Context(), nil, "https://r.ex", saved, config.CASource{Kind: config.CASourceEntry, Entry: "prod"}, good)
	assertCARefusal(t, err, clierr.Text(
		"the CA of profile 'prod' cannot be read: "+testfs.ReadReason(t, saved)+
			"; restore the file, or replace the CA saved for the profiles at its server; "+config.CAFileMeaning,
		clierr.Lead("; run: "), clierr.NewCommand(config.SetServerCAWords).Arg("prod").FlagText(config.CAFileFlag)))
	assert.NotContains(t, err.Error(), "saved.pem")
}

// assertCARefusal asserts err is a VALIDATION error with exactly the text want.
func assertCARefusal(t *testing.T, err error, want string) {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, want, ce.Message)
}

// caReaderPrepare and caReaderRecheck are the keys of the rows of
// PrepareConnecting and of the re-read under the lock in caReaders, in
// test/conformance/careads_test.go.
const (
	caReaderPrepare = "internal/commands/register/register.go:PrepareConnecting"
	caReaderRecheck = "internal/commands/register/register.go:recheckBytes"
)

// TestRecheckCASaysTheFlagOfAFileThatCannotBeRead asserts the re-read of the
// --cacert file under the lock, when the file was removed after the probe, is
// "--cacert cannot be read: <reason>" with no part of the path. The reader is
// caReaderRecheck; the first read is caReaderPrepare.
func TestRecheckCASaysTheFlagOfAFileThatCannotBeRead(t *testing.T) {
	good := cmdtest.WriteCAFile(t, cmdtest.CAPem1)
	probe, err := Prepare(t.Context(), nil, "https://r.ex", good)
	require.NoError(t, err, caReaderPrepare)
	require.NoError(t, os.Remove(good))

	same, err := RecheckCA(probe)
	assert.False(t, same)
	cafe, ok := errors.AsType[*config.CAFileError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "--cacert cannot be read: "+testfs.ReadReason(t, good), cafe.Error(), caReaderRecheck)
	assert.NotContains(t, err.Error(), filepath.Base(good))
}
