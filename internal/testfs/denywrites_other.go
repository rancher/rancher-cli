//go:build !windows && !darwin

package testfs

import "testing"

// denyWrites takes the write bits from dir and returns the function that puts
// the previous mode back.
func denyWrites(tb testing.TB, dir string) (allow func()) {
	tb.Helper()
	return denyWriteBits(tb, dir)
}
