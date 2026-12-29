package testfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadReasonIsTheReasonOfTheOperatingSystem asserts ReadReason gives the
// reason of the path error of reading a missing file and of a directory, with
// no part of the path.
func TestReadReasonIsTheReasonOfTheOperatingSystem(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "s3cretpath9")
	_, err := os.ReadFile(missing)
	require.ErrorContains(t, err, ReadReason(t, missing))
	assert.NotContains(t, ReadReason(t, missing), "s3cretpath9")
	assert.NotEmpty(t, ReadReason(t, dir))
}

// TestNotEmptyReasonIsTheReasonOfTheOperatingSystem asserts NotEmptyReason
// gives the reason of the error of removing a directory that holds a file.
func TestNotEmptyReasonIsTheReasonOfTheOperatingSystem(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "f"), nil, 0o600))
	reason := NotEmptyReason(t)
	assert.NotEmpty(t, reason)
	err := os.Remove(dir)
	require.ErrorContains(t, err, reason)
	require.EqualError(t, err, "remove "+dir+": "+reason)
}
