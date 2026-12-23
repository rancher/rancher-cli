//go:build windows

package token

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestALostClaimOnAnOpenCacheFileIsSilentOnWindows asserts that a due record
// whose claim cannot rename onto token-cache.yaml, because another process
// holds the file open, is served with no check, no request and no notice: a
// lost claim is the expected result of parallel kubectl runs. A rename onto a
// file held with os.Open fails with ERROR_ACCESS_DENIED, which is also a
// permission error. This test guards the whole run and does not by itself
// show that a sharing violation is silent: the test of the claim in
// internal/config drives that error.
func TestALostClaimOnAnOpenCacheFileIsSilentOnWindows(t *testing.T) {
	x := newReplaceFixture(t, testrancher.Options{})
	old := x.seed()
	x.pastTheInterval()
	// os.Open shares the file for reading and writing but not for deletion
	// or replacement.
	held, err := os.Open(filepath.Join(x.dir, "token-cache.yaml"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })

	reviews := x.gate.total()
	tok, notices, err := x.get(t.Context())
	require.NoError(t, err)
	assert.Equal(t, old, tok, "the record is served")
	assert.Empty(t, notices, "a lost claim prints nothing")
	assert.Equal(t, reviews, x.gate.total(), "and sends no request")
}
