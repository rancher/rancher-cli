package conformance

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	k3kCRDScript = "scripts/k3k-crd"
	k3kCRDCommit = "0123456789abcdef0123456789abcdef01234567"
	k3kCRDNewer  = "fedcba9876543210fedcba9876543210fedcba98"
)

// k3kCRDSource is a stand-in for the CRD of k3k: the line that the script checks,
// a description on one line, one in a block with a blank line, and a property
// named description.
const k3kCRDSource = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: clusters.k3k.io\nspec:\n  group: k3k.io\n" +
	"  versions:\n  - schema:\n      openAPIV3Schema:\n        description: one line\n        properties:\n          spec:\n" +
	"            description: |-\n              a block\n\n              with a blank line\n            type: object\n" +
	"          description:\n            type: string\n        type: object\n"

// k3kCRDStripped is k3kCRDSource as the script records it: without its
// description fields.
const k3kCRDStripped = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: clusters.k3k.io\nspec:\n  group: k3k.io\n" +
	"  versions:\n  - schema:\n      openAPIV3Schema:\n        properties:\n          spec:\n            type: object\n" +
	"          description:\n            type: string\n        type: object\n"

// k3kTypesSource is a stand-in for pkg/apis/k3k.io/v1beta1/types.go: two
// modes, in the order upstream declares them.
const k3kTypesSource = `package v1beta1

type PersistenceMode string

const (
	EphemeralPersistenceMode = PersistenceMode("ephemeral")
	DynamicPersistenceMode   = PersistenceMode("dynamic")
)
`

type k3kCRDResult struct {
	stdout, stderr string
	exit           int
}

// k3kCRDExec runs scripts/k3k-crd with the stub programs in a directory that
// comes first on PATH, and returns the result and the file that the stubs
// record their calls in (K3K_CRD_TEST_CALLS).
func k3kCRDExec(t *testing.T, stubs map[string]string, env ...string) (k3kCRDResult, string) {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	for name, body := range stubs {
		testfs.WriteExecutable(t, filepath.Join(dir, name), []byte(body))
	}
	cmd := exec.CommandContext(t.Context(), "bash", k3kCRDScript)
	cmd.Env = append(testfs.EnvWithoutGit(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"K3K_CRD_TEST_CALLS="+calls,
		"K3K_CRD_UPDATE=",
		"K3K_CRD_SOURCE_DIR=",
		"K3K_CRD_TAG=",
		"K3K_CRD_COMMIT=",
		"K3K_CRD_FIXTURE_DIR=",
	)
	cmd.Env = append(cmd.Env, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	res := k3kCRDResult{}
	if err := cmd.Run(); err != nil {
		exit, ok := errors.AsType[*exec.ExitError](err)
		require.True(t, ok, "%v", err)
		res.exit = exit.ExitCode()
	}
	res.stdout, res.stderr = stdout.String(), stderr.String()
	return res, calls
}

// k3kCRDRun runs scripts/k3k-crd in a PATH whose git and curl fail and record
// the call; a call to either fails the test unless gitBody stands in for git.
func k3kCRDRun(t *testing.T, gitBody string, env ...string) k3kCRDResult {
	t.Helper()
	stubs := map[string]string{}
	for _, name := range []string{"git", "curl"} {
		stubs[name] = "#!/bin/sh\necho " + name + " >> \"$K3K_CRD_TEST_CALLS\"\nexit 99\n"
	}
	if gitBody != "" {
		stubs["git"] = gitBody
	}
	res, calls := k3kCRDExec(t, stubs, env...)
	if gitBody == "" {
		assert.NoFileExists(t, calls, "the script called git or curl")
	} else if data, err := os.ReadFile(calls); err == nil {
		assert.NotContains(t, string(data), "curl", "the script called curl")
	}
	return res
}

// k3kCRDSourceDir writes the two upstream files to a new directory.
func k3kCRDSourceDir(t *testing.T, crd, types string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "k3k.io_clusters.yaml"), []byte(crd), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "types.go"), []byte(types), 0o644))
	return dir
}

// k3kCRDEnv is the environment that points the script at a source directory,
// a tag, a commit and a fixture directory.
func k3kCRDEnv(source, tag, commit, fixtures string) []string {
	return []string{"K3K_CRD_SOURCE_DIR=" + source, "K3K_CRD_TAG=" + tag, "K3K_CRD_COMMIT=" + commit, "K3K_CRD_FIXTURE_DIR=" + fixtures}
}

// k3kCRDRecord runs the script in update mode and returns the fixture
// directory it wrote.
func k3kCRDRecord(t *testing.T) string {
	t.Helper()
	fixtures := t.TempDir()
	res := k3kCRDRun(t, "", append(k3kCRDEnv(k3kCRDSourceDir(t, k3kCRDSource, k3kTypesSource), "v1.2.1", k3kCRDCommit, fixtures), "K3K_CRD_UPDATE=1")...)
	require.Equal(t, 0, res.exit, res.stderr)
	return fixtures
}

// TestK3kCRDScriptWritesTheFixtures asserts update mode copies the CRD
// without its description fields, a property named description kept, and
// writes the tag, the commit and the modes sorted, indented with two spaces
// and ending with one newline.
func TestK3kCRDScriptWritesTheFixtures(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, posixOnlyReason)
	fixtures := k3kCRDRecord(t)
	crd, err := os.ReadFile(filepath.Join(fixtures, "k3k.io_clusters.yaml"))
	require.NoError(t, err)
	assert.Equal(t, k3kCRDStripped, string(crd))
	data, err := os.ReadFile(filepath.Join(fixtures, "k3k-persistence-modes.json"))
	require.NoError(t, err)
	var got struct {
		Tag    string   `json:"tag"`
		Commit string   `json:"commit"`
		Modes  []string `json:"modes"`
	}
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "v1.2.1", got.Tag)
	assert.Equal(t, k3kCRDCommit, got.Commit)
	assert.Equal(t, []string{"dynamic", "ephemeral"}, got.Modes)
	var indented bytes.Buffer
	require.NoError(t, json.Indent(&indented, bytes.TrimSpace(data), "", "  "))
	assert.Equal(t, indented.String()+"\n", string(data), "the file is indented with two spaces and ends with one newline")
}

// TestK3kCRDScriptComparesTheFixtures asserts compare mode passes on what it
// recorded, on a newer release with the same files and on one that changes
// only a description, and fails and says so when the rest of the CRD or the
// modes differ.
func TestK3kCRDScriptComparesTheFixtures(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, posixOnlyReason)
	fixtures := k3kCRDRecord(t)
	check := func(crd, types, tag, commit string) k3kCRDResult {
		return k3kCRDRun(t, "", k3kCRDEnv(k3kCRDSourceDir(t, crd, types), tag, commit, fixtures)...)
	}
	res := check(k3kCRDSource, k3kTypesSource, "v1.2.1", k3kCRDCommit)
	assert.Equal(t, 0, res.exit, res.stderr)

	res = check(k3kCRDSource, k3kTypesSource, "v1.3.0", k3kCRDNewer)
	assert.Equal(t, 0, res.exit, "a newer release with the same files passes: %s", res.stderr)
	assert.Contains(t, res.stdout, "v1.3.0")

	described := strings.Replace(k3kCRDSource, "description: one line", "description: another line", 1)
	require.NotEqual(t, k3kCRDSource, described)
	res = check(described, k3kTypesSource, "v1.3.0", k3kCRDNewer)
	assert.Equal(t, 0, res.exit, "a release that changes only a description passes: %s", res.stdout)

	res = check(k3kCRDSource+"  scope: Namespaced\n", k3kTypesSource, "v1.3.0", k3kCRDNewer)
	assert.Equal(t, 1, res.exit)
	assert.Contains(t, res.stdout, "changed in k3k v1.3.0: charts/k3k/templates/crds/k3k.io_clusters.yaml without its description fields differs")

	added := strings.Replace(k3kTypesSource, ")\n)", ")\n\tStaticPersistenceMode = PersistenceMode(\"static\")\n)", 1)
	require.NotEqual(t, k3kTypesSource, added)
	res = check(k3kCRDSource, added, "v1.3.0", k3kCRDNewer)
	assert.Equal(t, 1, res.exit)
	assert.Contains(t, res.stdout, "the PersistenceMode values are dynamic,ephemeral,static")
}

// TestK3kCRDScriptRefusesWhatItCannotRead asserts a hook set alone, a source
// that is not the CRD, types with no mode, a bad commit or tag and a missing
// fixture each stop the script with one plain error.
func TestK3kCRDScriptRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, posixOnlyReason)
	for _, env := range [][]string{
		{"K3K_CRD_SOURCE_DIR=" + t.TempDir()},
		{"K3K_CRD_TAG=v1.2.1"},
		{"K3K_CRD_TAG=v1.2.1", "K3K_CRD_COMMIT=" + k3kCRDCommit},
	} {
		res := k3kCRDRun(t, "", env...)
		assert.Equal(t, 1, res.exit, "%v", env)
		assert.Contains(t, res.stderr, "are used together", "%v", env)
	}
	fixtures := t.TempDir()
	for _, c := range []struct {
		name, crd, types, tag, commit, want string
	}{
		{"not the CRD", "kind: Other\n", k3kTypesSource, "v1.2.1", k3kCRDCommit, "is not the CRD clusters.k3k.io"},
		{"no mode", k3kCRDSource, "package v1beta1\n", "v1.2.1", k3kCRDCommit, "has no PersistenceMode"},
		{"a bad commit", k3kCRDSource, k3kTypesSource, "v1.2.1", "ABC", "not 40 lowercase hex digits"},
		{"a bad tag", k3kCRDSource, k3kTypesSource, "v1.2.1-rc1", k3kCRDCommit, "is not vMAJOR.MINOR.PATCH"},
		{"no fixture", k3kCRDSource, k3kTypesSource, "v1.2.1", k3kCRDCommit, "cannot read the fixture"},
	} {
		res := k3kCRDRun(t, "", k3kCRDEnv(k3kCRDSourceDir(t, c.crd, c.types), c.tag, c.commit, fixtures)...)
		assert.Equal(t, 1, res.exit, c.name)
		assert.Contains(t, res.stderr, "error: ", c.name)
		assert.Contains(t, res.stderr, c.want, c.name)
		assert.Equal(t, 1, strings.Count(strings.TrimSpace(res.stderr), "\n")+1, "%s: want one line on stderr, got %q", c.name, res.stderr)
	}
}

// TestK3kCRDScriptReportsATagListWithNoRelease asserts a git ls-remote that
// returns no vMAJOR.MINOR.PATCH tag stops the script with that message,
// before any download.
func TestK3kCRDScriptReportsATagListWithNoRelease(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, posixOnlyReason)
	git := "#!/bin/sh\nprintf '%s\\trefs/tags/v1.3.0-rc1\\n' " + k3kCRDCommit + "\n"
	res := k3kCRDRun(t, git, "K3K_CRD_FIXTURE_DIR="+t.TempDir())
	assert.Equal(t, 1, res.exit)
	assert.Contains(t, res.stderr, "printed no release tag")
}

// TestK3kCRDScriptMode asserts the script and its update twin are executable,
// because the Makefile runs ./scripts/<target>.
func TestK3kCRDScriptMode(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, posixOnlyReason)
	for _, script := range []string{k3kCRDScript, k3kCRDScript + "-update"} {
		info, err := os.Stat(filepath.FromSlash(script))
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&0o111, "%s must have an execute bit", script)
	}
}

const (
	k3kCRDTagObject  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	k3kCRDOlder      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	k3kCRDPrerelease = "cccccccccccccccccccccccccccccccccccccccc"
)

// k3kCRDRelease runs the script in update mode against a git that prints the
// tag list and a curl that records each address and copies the stand-in files
// of the upstream, and returns the fixture directory, the addresses that the
// script downloaded and the result.
func k3kCRDRelease(t *testing.T, tags string) (string, []string, k3kCRDResult) {
	t.Helper()
	files := k3kCRDSourceDir(t, k3kCRDSource, k3kTypesSource)
	tagFile := filepath.Join(t.TempDir(), "tags")
	require.NoError(t, os.WriteFile(tagFile, []byte(tags), 0o644))
	urls := filepath.Join(t.TempDir(), "urls")
	curl := "#!/bin/sh\nout=\nurl=\nwhile [ $# -gt 0 ]; do\n  case $1 in\n    -o) out=$2; shift 2 ;;\n    --retry | --retry-delay | --max-time) shift 2 ;;\n    -*) shift ;;\n    *) url=$1; shift ;;\n  esac\ndone\n" +
		"echo \"$url\" >> \"$K3K_CRD_TEST_URLS\"\ncase $url in\n  *k3k.io_clusters.yaml) cat \"$K3K_CRD_TEST_FILES/k3k.io_clusters.yaml\" > \"$out\" ;;\n  *types.go) cat \"$K3K_CRD_TEST_FILES/types.go\" > \"$out\" ;;\n  *) exit 22 ;;\nesac\n"
	git := "#!/bin/sh\ncat \"$K3K_CRD_TEST_TAGS\"\n"
	fixtures := t.TempDir()
	res, _ := k3kCRDExec(t, map[string]string{"git": git, "curl": curl},
		"K3K_CRD_UPDATE=1", "K3K_CRD_FIXTURE_DIR="+fixtures, "K3K_CRD_TEST_TAGS="+tagFile, "K3K_CRD_TEST_URLS="+urls, "K3K_CRD_TEST_FILES="+files)
	data, err := os.ReadFile(urls)
	if err != nil {
		require.True(t, os.IsNotExist(err), "%v", err)
	}
	return fixtures, strings.Fields(string(data)), res
}

// k3kCRDRecorded reads the tag and commit that the script recorded.
func k3kCRDRecorded(t *testing.T, fixtures string) (tag, commit string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixtures, "k3k-persistence-modes.json"))
	require.NoError(t, err)
	var got struct {
		Tag    string `json:"tag"`
		Commit string `json:"commit"`
	}
	require.NoError(t, json.Unmarshal(data, &got))
	return got.Tag, got.Commit
}

// TestK3kCRDScriptChoosesTheNewestTagByVersion asserts the script downloads
// the highest vMAJOR.MINOR.PATCH tag in version order, v1.10.0 over v1.9.0,
// which a sort by letters would not choose, and skips a tag with a suffix.
func TestK3kCRDScriptChoosesTheNewestTagByVersion(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, posixOnlyReason)
	tags := k3kCRDOlder + "\trefs/tags/v1.9.0\n" + k3kCRDCommit + "\trefs/tags/v1.10.0\n" + k3kCRDPrerelease + "\trefs/tags/v1.11.0-rc1\n"
	fixtures, urls, res := k3kCRDRelease(t, tags)
	require.Equal(t, 0, res.exit, res.stderr)
	require.Len(t, urls, 2)
	for _, u := range urls {
		assert.Contains(t, u, "/rancher/k3k/v1.10.0/", "the download is at the newest tag")
	}
	tag, commit := k3kCRDRecorded(t, fixtures)
	assert.Equal(t, "v1.10.0", tag)
	assert.Equal(t, k3kCRDCommit, commit)
}

// TestK3kCRDScriptRecordsTheCommitOfAnAnnotatedTag asserts the commit that the
// script records for an annotated tag is the one on the line of the tag with
// `^{}`, not the id of the tag object on the line of the tag.
func TestK3kCRDScriptRecordsTheCommitOfAnAnnotatedTag(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, posixOnlyReason)
	tags := k3kCRDOlder + "\trefs/tags/v1.9.0\n" +
		k3kCRDTagObject + "\trefs/tags/v1.10.0\n" + k3kCRDCommit + "\trefs/tags/v1.10.0^{}\n"
	fixtures, _, res := k3kCRDRelease(t, tags)
	require.Equal(t, 0, res.exit, res.stderr)
	tag, commit := k3kCRDRecorded(t, fixtures)
	assert.Equal(t, "v1.10.0", tag)
	assert.Equal(t, k3kCRDCommit, commit)
}
