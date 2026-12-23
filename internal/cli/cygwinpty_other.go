//go:build !windows

package cli

import "os"

// isCygwinPtyPipe is false: only Windows gives a program the pipe of a
// Cygwin or MSYS terminal.
func isCygwinPtyPipe(*os.File) bool { return false }
