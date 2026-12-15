package testfs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// systemToolDirs is the fixed list LookSystem searches, in this order.
// /opt/homebrew/bin and /usr/local/bin come first to keep the newer bash, jq
// and python3 that Homebrew links there on macOS (links to the real binaries,
// never to a wrapper); /usr/bin, /bin, /usr/sbin and /sbin have the system
// tools of macOS and of Linux, and /usr/bin has jq, unzip and strace on a CI
// runner. The paths are POSIX paths; no tool is found on Windows.
var systemToolDirs = []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}

// LookSystem returns the path of the executable called name in the first of a
// fixed list of system directories that has one: /opt/homebrew/bin,
// /usr/local/bin, /usr/bin, /bin, /usr/sbin and /sbin. It never reads the PATH
// of the process.
//
// Use it, not exec.LookPath, for every tool that a test links or wraps into a
// directory it then gives a child as its whole PATH. A tool found on the PATH
// of the caller can be a wrapper that runs the next program of that name on
// PATH (a shell's rm guard, a version manager's shim). In a directory with a
// link or a script for that tool, the next program of that name is that link
// or script, which runs the wrapper again in an endless loop. Splitting PATH
// by hand, taking the output of command -v and reading exec.Command(name).Path
// are the same lookup; do not use them to find the target of a link or a
// wrapper either.
//
// A tool that no listed directory has returns an error with the tool name, the
// list and where to install it. The caller decides whether that skips the
// test, fails it or uses a different method (for an optional tool).
func LookSystem(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '/') {
		return "", fmt.Errorf("%q is not a program name; give the name only, without a directory", name)
	}
	for _, dir := range systemToolDirs {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path, nil
		}
	}
	return "", fmt.Errorf("%s is not in any of the system directories searched (%s); install %s in one of them",
		name, strings.Join(systemToolDirs, ":"), name)
}

// SystemTool calls LookSystem and fails the test when the tool is missing. Use
// it where the test cannot run without the tool. A test that skips, or uses a
// different method, when the tool is missing calls LookSystem and handles the
// error.
func SystemTool(tb testing.TB, name string) string {
	tb.Helper()
	path, err := LookSystem(name)
	require.NoError(tb, err)
	return path
}
