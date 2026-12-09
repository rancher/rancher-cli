package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testfs"
)

// TestSetServerCAConflictWritesNothingAndKeepsCredentials exercises the
// CONFLICT path at the command level: the injected tlsPreflight rotates the
// bytes of the CA file between the command's read and the check under the
// lock - a real Execute call reaching a genuine two-phase conflict with no
// concurrency. A conflict leaves the stored token and config.yaml untouched.
func TestSetServerCAConflictWritesNothingAndKeepsCredentials(t *testing.T) {
	path := cmdtest.WriteCAFile(t, cmdtest.CAPem1)
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", "", false)
	require.NoError(t, store.SetToken(config.ServerRef{Name: "qa1", URL: "https://qa1.example.com"}, "tok"))
	before, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)

	c := &setServerCACmd{dir: dir, tlsPreflight: func(context.Context, string, string) (string, error) {
		require.NoError(t, os.WriteFile(path, []byte(cmdtest.CAPem2), 0o600))
		return "", nil
	}}
	_, err = c.Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": path}, Pos: []string{"qa1"}}, nil)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	require.ErrorContains(t, err, "the CA changed while the command ran; nothing was written")

	tok, terr := store.GetToken(config.ServerRef{Name: "qa1", URL: "https://qa1.example.com"})
	require.NoError(t, terr, "a conflict never touches the credential")
	assert.Equal(t, "tok", tok)
	after, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "a conflict never writes config.yaml")
}

// TestSetServerCAConflictSaysTheFlagWhenTheFileCannotBeReadUnderTheLock
// asserts that a CA file removed between the command's read and the check
// under the lock is a CONFLICT that says --cacert cannot be read and gives the
// reason the operating system gives, with no part of the path, and writes
// nothing.
func TestSetServerCAConflictSaysTheFlagWhenTheFileCannotBeReadUnderTheLock(t *testing.T) {
	path := cmdtest.WriteCAFile(t, cmdtest.CAPem1)
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", "", false)
	c := &setServerCACmd{dir: dir, tlsPreflight: func(context.Context, string, string) (string, error) {
		require.NoError(t, os.Remove(path))
		return "", nil
	}}
	_, err := c.Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": path}, Pos: []string{"qa1"}}, nil)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.True(t, strings.HasPrefix(ce.Message, "the CA changed while the command ran (--cacert cannot be read: "+testfs.ReadReason(t, path)+"); nothing was written"), ce.Message)
	assert.NotContains(t, ce.Message, filepath.Base(path))
	after, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Empty(t, after.Entry("qa1").CA)
}

// TestSetServerCAConflictsWhenTheProfileMovedBeforeTheLock asserts that a
// profile whose URL changed between the command's first read and the check
// under the lock is a CONFLICT and nothing is written.
func TestSetServerCAConflictsWhenTheProfileMovedBeforeTheLock(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", "", false)
	c := &setServerCACmd{dir: dir, tlsPreflight: func(context.Context, string, string) (string, error) {
		cfg, err := config.Load(config.FilePath(dir))
		require.NoError(t, err)
		s := cfg.Entry("qa1")
		s.URL = "https://moved.example.com"
		cmdtest.SetEntry(cfg, "qa1", s)
		require.NoError(t, cfg.Write())
		return "", nil
	}}
	_, err := c.Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"qa1"}}, nil)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	after, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Empty(t, after.Entry("qa1").CA)
}

// TestSetServerCAChecksTheServerWithTheNewCA asserts the TLS preflight gets
// the CA the command is given, and that a failed preflight writes nothing.
func TestSetServerCAChecksTheServerWithTheNewCA(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", cmdtest.CAPem2, false)
	var seenURL, seenCA string
	failing := errors.New("the server refused the CA")
	c := &setServerCACmd{dir: dir, tlsPreflight: func(_ context.Context, url, ca string) (string, error) {
		seenURL, seenCA = url, ca
		return "", failing
	}}
	_, err := c.Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"qa1"}}, nil)
	require.ErrorIs(t, err, failing)
	assert.Equal(t, "https://qa1.example.com", seenURL)
	assert.Equal(t, cmdtest.CAPem1, seenCA, "the preflight uses the new CA, not the saved one")
	after, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Equal(t, cmdtest.CAPem2, after.Entry("qa1").CA, "nothing was written")
}
