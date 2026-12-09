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
