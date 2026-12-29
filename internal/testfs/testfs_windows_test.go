//go:build windows

package testfs

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// grantProtected replaces the access list of path with one allow entry for
// each SID, blocking inheritance from the parent so that no inherited entry
// is left.
func grantProtected(t *testing.T, path string, sids ...*windows.SID) {
	t.Helper()
	entries := make([]windows.EXPLICIT_ACCESS, 0, len(sids))
	for _, sid := range sids {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_READ,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.NO_INHERITANCE,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	require.NoError(t, err)
	require.NoError(t, windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil))
}

// TestJunctionCreatesAnEntryThatLstatReportsAsIrregular asserts that a
// junction made by the helper reads as an irregular entry that is not a
// directory, and that a file below it is the file of the target.
func TestJunctionCreatesAnEntryThatLstatReportsAsIrregular(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	require.NoError(t, os.Mkdir(target, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(target, "f"), []byte("x"), 0o644))
	link := filepath.Join(base, "link")
	Junction(t, target, link)
	info, err := os.Lstat(link)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeIrregular)
	assert.False(t, info.Mode().IsDir())
	data, err := os.ReadFile(filepath.Join(link, "f"))
	require.NoError(t, err)
	assert.Equal(t, "x", string(data))
}

func ownerOnlyFile(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	grantProtected(t, file, CurrentUser(t))
	return file
}

// TestReadACLReportsAProtectedOwnerOnlyList asserts the reader returns a
// protected list with one allow entry, for the current user, and no other
// kind of entry.
func TestReadACLReportsAProtectedOwnerOnlyList(t *testing.T) {
	got := ReadACL(t, ownerOnlyFile(t))
	assert.True(t, got.Protected)
	assert.Zero(t, got.Other)
	require.Len(t, got.Allowed, 1)
	assert.True(t, got.Allowed[0].Equals(CurrentUser(t)))
	assert.Len(t, got.Flags, 1)
}

// TestRequireOwnerOnlyAcceptsAnOwnerOnlyFile asserts the Windows branch
// passes a file whose list holds only the current user.
func TestRequireOwnerOnlyAcceptsAnOwnerOnlyFile(t *testing.T) {
	file := ownerOnlyFile(t)
	r := run(t, func(tb testing.TB) { tb.Helper(); RequireOwnerOnly(tb, file) })
	assert.False(t, r.failed, r.text())
}

// TestRequireOwnerOnlyRefusesAnEntryForAnotherUser asserts the Windows
// branch fails a file that also grants read to Everyone.
func TestRequireOwnerOnlyRefusesAnEntryForAnotherUser(t *testing.T) {
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	require.NoError(t, err)
	file := ownerOnlyFile(t)
	grantProtected(t, file, CurrentUser(t), everyone)
	r := run(t, func(tb testing.TB) { tb.Helper(); RequireOwnerOnly(tb, file) })
	assert.True(t, r.failed)
	assert.Contains(t, r.text(), "grants an entry to")
}

// TestRequireOnlyCurrentUserAcceptsTwoEntriesForOneUser asserts a list that
// records one grant as two entries for the current user passes.
func TestRequireOnlyCurrentUserAcceptsTwoEntriesForOneUser(t *testing.T) {
	user := CurrentUser(t)
	acl := ACL{Allowed: []*windows.SID{user, user}, Flags: []byte{0, 0}}
	r := run(t, func(tb testing.TB) { tb.Helper(); acl.RequireOnlyCurrentUser(tb, "a file") })
	assert.False(t, r.failed, r.text())
}

// TestRequireOnlyCurrentUserRefusesAnEmptyListAndOtherEntries asserts a list
// with no allow entry fails and so does one with an entry of another type.
func TestRequireOnlyCurrentUserRefusesAnEmptyListAndOtherEntries(t *testing.T) {
	user := CurrentUser(t)
	for name, acl := range map[string]ACL{
		"no entry":     {},
		"another type": {Allowed: []*windows.SID{user}, Other: 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := run(t, func(tb testing.TB) { tb.Helper(); acl.RequireOnlyCurrentUser(tb, "a file") })
			assert.True(t, r.failed)
		})
	}
}

// TestGrantEveryoneReadGivesNewFilesAnEntryForEveryone asserts a file made
// with no access list of its own in a directory the helper changed holds an
// entry for Everyone beside the one for the current user, and a directory
// the helper changed has a protected list.
func TestGrantEveryoneReadGivesNewFilesAnEntryForEveryone(t *testing.T) {
	dir := t.TempDir()
	GrantEveryoneRead(t, dir)
	assert.True(t, ReadACL(t, dir).Protected)

	file := filepath.Join(dir, "f")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	got := ReadACL(t, file)
	assert.True(t, got.HasEntryForAnotherUser(t), "the file must hold an inherited entry for Everyone")
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(got.Allowed, everyone.Equals))
}

// TestDenyWritesPutsTheAccessListBack asserts that the access list after
// DenyWrites is the one before it, for a list that inherits and for a
// protected one, and that the entry it adds does not pass to a file in the
// directory.
func TestDenyWritesPutsTheAccessListBack(t *testing.T) {
	for _, protected := range []bool{false, true} {
		dir := t.TempDir()
		file := filepath.Join(dir, "f")
		if protected {
			GrantEveryoneRead(t, dir)
		}
		require.NoError(t, os.WriteFile(file, nil, 0o600))
		// The entries alone: a list that was set once can carry a flag that
		// the list of a new directory does not.
		text := func(path string) string {
			sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
			require.NoError(t, err)
			_, entries, found := strings.Cut(sd.String(), "(")
			require.True(t, found, "%s has no entry", path)
			return entries
		}
		dirBefore, fileBefore := text(dir), text(file)
		allow := DenyWrites(t, dir)
		assert.NotEqual(t, dirBefore, text(dir))
		assert.Equal(t, fileBefore, text(file))
		allow()
		assert.Equal(t, dirBefore, text(dir), "protected: %v", protected)
		assert.Equal(t, protected, ReadACL(t, dir).Protected)
	}
}

// TestOwnConsoleKeepsTheCodePageOfTheTest asserts that a process that sets the
// input code page of a console of its own leaves the console of the test as it
// was, and that attributes set before stay set.
func TestOwnConsoleKeepsTheCodePageOfTheTest(t *testing.T) {
	before, beforeErr := windows.GetConsoleCP()
	other := "437"
	if before == 437 {
		other = "65001"
	}
	cmd := exec.Command("cmd", "/c", "chcp "+other)
	cmd.Env = EnvWithoutGit()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	OwnConsole(cmd)
	assert.Equal(t, uint32(windows.CREATE_NEW_PROCESS_GROUP|windows.CREATE_NO_WINDOW), cmd.SysProcAttr.CreationFlags)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Contains(t, string(out), other)
	after, afterErr := windows.GetConsoleCP()
	assert.Equal(t, before, after)
	assert.Equal(t, beforeErr, afterErr)
}

// TestHasEntryForAnotherUser asserts the check is false for entries of the
// current user alone and true for an entry of another SID or of another type.
func TestHasEntryForAnotherUser(t *testing.T) {
	user := CurrentUser(t)
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	require.NoError(t, err)
	assert.False(t, ACL{Allowed: []*windows.SID{user, user}}.HasEntryForAnotherUser(t))
	assert.True(t, ACL{Allowed: []*windows.SID{user, everyone}}.HasEntryForAnotherUser(t))
	assert.True(t, ACL{Allowed: []*windows.SID{user}, Other: 1}.HasEntryForAnotherUser(t))
}

// TestReadHandleACLMatchesReadACL asserts the list read through an open
// handle is the list read through the path.
func TestReadHandleACLMatchesReadACL(t *testing.T) {
	file := ownerOnlyFile(t)
	f, err := os.Open(file)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	byHandle := ReadHandleACL(t, windows.Handle(f.Fd()))
	byPath := ReadACL(t, file)
	assert.Equal(t, byPath.Protected, byHandle.Protected)
	assert.Equal(t, byPath.Other, byHandle.Other)
	assert.Equal(t, byPath.Flags, byHandle.Flags)
	require.Len(t, byHandle.Allowed, len(byPath.Allowed))
	for i, sid := range byPath.Allowed {
		assert.True(t, sid.Equals(byHandle.Allowed[i]))
	}
}
