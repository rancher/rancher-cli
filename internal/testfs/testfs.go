// Package testfs is test support for the places where Windows differs from
// Unix: symlinks need a privilege, mode bits do not deny access, a
// directory's modification time updates late, an access list can record
// one grant as two entries, and an error of the operating system has another
// number and another text. A test calls these helpers instead of
// runtime.GOOS, os.Symlink, os.Chmod, os.Geteuid, a modification time read
// or the raw access list calls. Each difference is then handled in one place.
// It also writes a file a test then runs, because Linux refuses to run a file
// that a forked child still has open for writing. It also builds the
// environment of a process a test starts, without the variables git sets for
// its hooks. It also finds a system tool that a test links or wraps into a
// directory it gives a child as its PATH, in a fixed list of system
// directories and never on the PATH of the caller.
// Tests only; no production package imports it.
package testfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// The package's own tests replace these to run the Windows branch of each
// helper on every OS.
var (
	goos    = runtime.GOOS
	geteuid = os.Geteuid
	symlink = os.Symlink
	mklink  = makeJunction
	deny    = denyWrites
)

// errPrivilegeNotHeld is ERROR_PRIVILEGE_NOT_HELD, the error a Windows
// process gets when it creates a symlink without the privilege. os.Symlink
// returns it wrapped in an *os.LinkError and returns no other error that
// means symlinks are unavailable (syscall.EWINDOWS comes only from
// syscall.Symlink, which os does not call). The value is numeric because
// syscall.ERROR_PRIVILEGE_NOT_HELD exists only in Windows builds and the
// tests of this package run the Windows branch on every OS.
const errPrivilegeNotHeld syscall.Errno = 1314

// OnWindows reports whether the test runs on Windows. Use it for an
// expectation that differs by OS and does not skip.
func OnWindows() bool {
	return goos == "windows"
}

// SkipOnWindows skips the test on Windows with why.
func SkipOnWindows(tb testing.TB, why string) {
	tb.Helper()
	if OnWindows() {
		tb.Skip(why)
	}
}

// Symlink creates a symlink at link that points to target. On Windows the
// test is skipped when the account lacks the privilege to create symlinks;
// any other error fails the test there and on every other OS.
func Symlink(tb testing.TB, target, link string) {
	tb.Helper()
	err := symlink(target, link)
	if err == nil {
		return
	}
	if OnWindows() && errors.Is(err, errPrivilegeNotHeld) {
		tb.Skipf("this Windows account cannot create symlinks: %v", err)
	}
	tb.Fatalf("create the symlink %s: %v", link, err)
}

// makeJunction runs the Windows command that creates a junction. The process
// takes its environment from EnvWithoutGit.
func makeJunction(target, link string) ([]byte, error) {
	cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
	cmd.Env = EnvWithoutGit()
	return cmd.CombinedOutput()
}

// Junction creates a junction at link that leads to the directory target.
// Creating one needs no privilege, so the test is not skipped. It fails the
// test on every OS other than Windows, where junctions do not exist.
func Junction(tb testing.TB, target, link string) {
	tb.Helper()
	if !OnWindows() {
		tb.Fatalf("create the junction %s: junctions exist on Windows only", link)
	}
	if out, err := mklink(target, link); err != nil {
		tb.Fatalf("create the junction %s: %v: %s", link, err, out)
	}
}

// RestrictAccess sets the mode of path and restores the previous mode when
// the test ends. It skips the test on Windows, where mode bits do not deny
// access, and when running as root, which ignores them.
func RestrictAccess(tb testing.TB, path string, mode fs.FileMode) {
	tb.Helper()
	if OnWindows() {
		tb.Skip("Windows does not deny access by mode bits")
	}
	if geteuid() == 0 {
		tb.Skip("root ignores mode bits")
	}
	info, err := os.Stat(path)
	require.NoError(tb, err)
	previous := info.Mode().Perm()
	tb.Cleanup(func() { _ = os.Chmod(path, previous) })
	require.NoError(tb, os.Chmod(path, mode))
}

// SkipAsRoot skips the test as root, which ignores mode bits. It never skips
// on Windows.
func SkipAsRoot(tb testing.TB) {
	tb.Helper()
	if !OnWindows() && geteuid() == 0 {
		tb.Skip("root ignores mode bits")
	}
}

// DenyWrites makes every create of a file or directory in dir fail, and with
// it every write that renames a new file into place, until allow runs or the
// test ends. Reads still work. Linux uses the mode bits of dir. Windows, where
// they deny nothing, uses an entry of its access list. macOS uses both: an
// access list that grants the creation of entries wins over the mode bits
// there. The test fails when dir still takes a file or a directory. An
// existing file can still be deleted on Windows, whose delete asks the file
// and not the directory: a test that needs a delete to fail uses
// RestrictAccess. The test is skipped as root, which ignores mode bits. A
// skip takes effect on the test's own goroutine only: a test that calls
// DenyWrites on another one, such as a server's handler, calls SkipAsRoot
// first.
func DenyWrites(tb testing.TB, dir string) (allow func()) {
	tb.Helper()
	SkipAsRoot(tb)
	allow = sync.OnceFunc(deny(tb, dir))
	tb.Cleanup(allow)
	requireDenied(tb, dir, allow)
	return allow
}

// requireDenied fails the test unless dir refuses a new file and a new
// directory. Both get a name that dir does not hold, so no entry of the test is
// touched. What dir took is removed after allow, because a directory that
// denies one kind of entry can also refuse the removal.
func requireDenied(tb testing.TB, dir string, allow func()) {
	tb.Helper()
	var made []string
	file, fileErr := os.CreateTemp(dir, ".testfs-probe-*")
	if fileErr == nil {
		made = append(made, file.Name())
		_ = file.Close()
	}
	sub, subErr := os.MkdirTemp(dir, ".testfs-probe-*") //nolint:usetesting // the directory has to be in dir, which tb.TempDir does not take
	if subErr == nil {
		made = append(made, sub)
	}
	if errors.Is(fileErr, fs.ErrPermission) && errors.Is(subErr, fs.ErrPermission) {
		return
	}
	allow()
	for _, path := range made {
		if err := os.Remove(path); err != nil {
			tb.Errorf("remove the probe: %v", err)
		}
	}
	tb.Fatalf("%s still takes a new entry: a file gave %v, a directory gave %v", dir, fileErr, subErr)
}

// wsaConnRefused is WSAECONNREFUSED, the error of a Windows connect that the
// other side refuses. syscall.ECONNREFUSED exists on Windows too, with a
// number no system call returns, so errors.Is never matches it there.
const wsaConnRefused syscall.Errno = 10061

// ConnectionRefused is the error the operating system gives a connect to a
// port on which nothing listens. A test compares with it, or takes the text
// it expects from it, and never writes the text out.
func ConnectionRefused() error {
	if OnWindows() {
		return wsaConnRefused
	}
	return syscall.ECONNREFUSED
}

// errorDirNotEmpty is ERROR_DIR_NOT_EMPTY, the error of a Windows removal of a
// directory that holds an entry. syscall.ENOTEMPTY has another number on
// Windows, which no system call returns.
const errorDirNotEmpty syscall.Errno = 145

// directoryNotEmpty is the error the operating system gives for removing a
// directory that holds an entry.
func directoryNotEmpty() error {
	if OnWindows() {
		return errorDirNotEmpty
	}
	return syscall.ENOTEMPTY
}

// DirectoryInPlaceOfFile creates a directory at path, with its parents. A
// read of path as a file then fails with an error other than not-exist on
// every OS. A plain file in place of a parent directory reads as not-exist on
// Windows and does not do this.
func DirectoryInPlaceOfFile(tb testing.TB, path string) {
	tb.Helper()
	require.NoError(tb, os.MkdirAll(path, 0o700))
}

// Snapshot returns one sorted line for every path under dir, dir itself
// included as ".": the slash-separated path relative to dir, the file mode,
// the size, the modification time and, for a regular file, the contents or,
// for a symlink, its target as os.Readlink returns it (not slash-normalized:
// a comparison holds on one OS only). Every entry is read with os.Lstat and not from
// the directory listing, whose size and time can be out of date on NTFS. A
// test compares two snapshots to see that an operation changed nothing. A dir
// that does not exist, or lies below a plain file, gives the one line
// "missing" on every OS.
//
// A directory's own modification time is left out on Windows, where NTFS
// updates it some time after an entry changes. The names below the directory
// still show a created or removed entry.
func Snapshot(tb testing.TB, dir string) []string {
	tb.Helper()
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return []string{"missing"}
	}
	var out []string
	require.NoError(tb, filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		require.NoError(tb, err)
		info, err := os.Lstat(p)
		require.NoError(tb, err)
		rel, err := filepath.Rel(dir, p)
		require.NoError(tb, err)
		modified := info.ModTime().UnixNano()
		if info.IsDir() && OnWindows() {
			modified = 0
		}
		line := fmt.Sprintf("%s %v %d %d", filepath.ToSlash(rel), info.Mode(), info.Size(), modified)
		switch {
		case info.Mode().IsRegular():
			data, err := os.ReadFile(p)
			require.NoError(tb, err)
			line += " " + string(data)
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			require.NoError(tb, err)
			line += " -> " + target
		}
		out = append(out, line)
		return nil
	}))
	slices.Sort(out)
	return out
}

// Tree returns the sorted, slash-separated paths of everything below dir,
// relative to dir. dir itself is not listed.
func Tree(tb testing.TB, dir string) []string {
	tb.Helper()
	var out []string
	require.NoError(tb, filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		require.NoError(tb, err)
		rel, err := filepath.Rel(dir, p)
		require.NoError(tb, err)
		if rel != "." {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	}))
	slices.Sort(out)
	return out
}

// RequireOwnerOnly fails the test unless only the owner can reach path. On
// Unix that is no group or other permission bit. On Windows it is an access
// list with at least one allow entry, every entry for the current user and
// no entry of another type; one inheritable grant is recorded as two
// entries and passes.
func RequireOwnerOnly(tb testing.TB, path string) {
	tb.Helper()
	if OnWindows() {
		requireOwnerOnlyACL(tb, path)
		return
	}
	info, err := os.Stat(path)
	require.NoError(tb, err)
	require.Zero(tb, info.Mode().Perm()&0o077, "%s must be owner-only, its mode is %v", path, info.Mode().Perm())
}
