//go:build windows

package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// TestAClaimLostToASharingViolationIsNotAnErrorOnWindows asserts that a claim
// whose rename fails with ERROR_SHARING_VIOLATION, the error Windows returns
// for some holders of an open file, is not granted and is no error. That
// error does not match fs.ErrPermission. Only the check of the share error
// keeps the claim silent.
func TestAClaimLostToASharingViolationIsNotAnErrorOnWindows(t *testing.T) {
	useClock(t)
	onceRenameHook = func(oldpath, newpath string) error {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: windows.ERROR_SHARING_VIOLATION}
	}
	t.Cleanup(func() { onceRenameHook = nil })
	x := newReaderFixture(t)
	x.write(map[string]cachedCred{"k": x.refusedRecord("t1", time.Time{}, time.Time{}, false)})

	got, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
	require.NoError(t, err, "a lost claim is no error")
	assert.False(t, got)
	inUse, _ := x.files()
	assert.True(t, inUse["k"].CheckedAt.IsZero(), "the record is as it was")
}

// TestAClaimDoesNotRetryAnOpenFileOnWindows asserts that a reader that holds
// token-cache.yaml open, which makes the rename onto it fail, makes the
// claim return at once instead of retrying for the time limit of the
// other writers: the limit is set far above the bound the test asserts.
func TestAClaimDoesNotRetryAnOpenFileOnWindows(t *testing.T) {
	useClock(t)
	x := newReaderFixture(t)
	x.write(map[string]cachedCred{"k": x.refusedRecord("t1", time.Time{}, time.Time{}, false)})
	old := shareRetryBudget
	shareRetryBudget = 30 * time.Second
	t.Cleanup(func() { shareRetryBudget = old })

	// os.Open shares the file for reading and writing but not for deletion
	// or replacement.
	held, err := os.Open(filepath.Join(x.dir, TokenCacheFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })

	start := time.Now()
	got, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
	require.NoError(t, err, "a lost claim is no error")
	assert.False(t, got, "a claim that cannot rename is not granted")
	assert.Less(t, time.Since(start), 4*time.Second)
}
