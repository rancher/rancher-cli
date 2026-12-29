package testfs

import (
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// denyNewEntries is the access list entry that denies everyone the creation of
// files and directories in the directory that has it. It does not pass to what
// the directory holds.
const denyNewEntries = "everyone deny add_file,add_subdirectory"

// denyWrites puts denyNewEntries first in the access list of dir, before every
// entry that grants, takes the write bits of dir, and returns the function that
// puts both back. The entry is added and removed by its place in the list:
// chmod merges an entry added by its text alone with one like it, and removes
// both by that text. The list must read afterwards as it did before.
func denyWrites(tb testing.TB, dir string) (allow func()) {
	tb.Helper()
	before, err := accessEntries(dir)
	require.NoError(tb, err)
	out, err := addDenial(dir)
	require.NoError(tb, err, "%s", out)
	putBitsBack := denyWriteBits(tb, dir)
	return func() {
		tb.Helper()
		putBitsBack()
		if out, err := removeDenial(dir); err != nil {
			tb.Errorf("remove the denial from the access list of %s: %v: %s", dir, err, out)
		}
		if after, err := accessEntries(dir); err != nil || !slices.Equal(before, after) {
			tb.Errorf("the access list of %s was %q and is %q: %v", dir, before, after, err)
		}
	}
}

// addDenial makes denyNewEntries the first entry of the access list of dir. The
// system's own chmod does it, here and below: another one on the PATH of the
// caller may not know the option.
func addDenial(dir string) ([]byte, error) {
	cmd := exec.Command("/bin/chmod", "+a#", "0", denyNewEntries, dir)
	cmd.Env = EnvWithoutGit()
	return cmd.CombinedOutput()
}

// removeDenial removes the first entry of the access list of dir.
func removeDenial(dir string) ([]byte, error) {
	cmd := exec.Command("/bin/chmod", "-a#", "0", dir)
	cmd.Env = EnvWithoutGit()
	return cmd.CombinedOutput()
}

// accessEntry is a line of ls -e that shows an entry of an access list.
var accessEntry = regexp.MustCompile(`^\s*[0-9]+: `)

// accessEntries returns the entries of the access list of dir, in order,
// without the line that ls prints for dir itself.
func accessEntries(dir string) ([]string, error) {
	cmd := exec.Command("/bin/ls", "-lde", dir)
	cmd.Env = EnvWithoutGit()
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var entries []string
	for line := range strings.Lines(string(out)) {
		if accessEntry.MatchString(line) {
			entries = append(entries, strings.TrimSpace(line))
		}
	}
	return entries, nil
}
