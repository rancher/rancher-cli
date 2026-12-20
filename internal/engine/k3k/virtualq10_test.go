package k3k

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// jobCommand is the command of the container of the import Job.
func jobCommand(t *testing.T, imp importObjects) []any {
	t.Helper()
	containers, _, _ := unstructured.NestedSlice(imp.job.Object, "spec", "template", "spec", "containers")
	require.Len(t, containers, 1)
	command, _ := containers[0].(map[string]any)["command"].([]any)
	require.Len(t, command, 3)
	return command
}

// TestTheJobRunsOnlyTheFilesThatThePreviewShows asserts that the Job's
// command checks the sha256 of each file of the ConfigMap that the command
// writes, the CA file when there is one, before it runs the script.
func TestTheJobRunsOnlyTheFilesThatThePreviewShows(t *testing.T) {
	t.Parallel()
	for _, ca := range []string{"", "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"} {
		imp := buildImport("vc1", "vc", defaultShellImage, ca, importURLPlaceholder)
		command := jobCommand(t, imp)
		assert.Equal(t, []any{"sh", "-c"}, command[:2])
		line := command[2].(string)
		data, _, _ := unstructured.NestedStringMap(imp.configMap.Object, "data")
		for key, value := range data {
			assert.Contains(t, line, "'"+scriptHash(value)+"' '"+key+"'", "the command has the hash of %s", key)
		}
		check, run, ok := strings.Cut(line, "exec sh ./"+scriptKey)
		require.True(t, ok, "the command runs the copied script")
		assert.Empty(t, run, "the script is the last thing that the command runs")
		copyPart, rest, ok := strings.Cut(check, `"$d"/ && cd "$d"`)
		require.True(t, ok, "the command copies the files to its own directory and works there")
		for key := range data {
			assert.Contains(t, copyPart, "cp -L", "the copy follows the links of the volume")
			assert.Contains(t, copyPart, "/scripts/"+key, "the copy has %s", key)
		}
		assert.NotContains(t, rest, "/scripts", "after the copy, the command reads only the copies")
		assert.Contains(t, rest, "sha256sum -c", "the check comes before the script")
		assert.Contains(t, rest, "|| {", "a failed check ends the command before the script")
		if ca != "" {
			script := data[scriptKey]
			assert.Contains(t, script, "--cacert "+caKey+" ", "the script reads the copied CA file")
			assert.NotContains(t, script, "/scripts/", "the script reads nothing from the volume")
		}
	}
}

// TestTheJobCommandRunsOnlyTheCheckedCopies runs the Job's command with this
// machine's sh and sha256sum. A test directory takes the place of the volume's
// directory, and a cat of the files that the script would read takes the place
// of the run of the script. The command prints the bytes that it checked even
// when the files of the volume change after the copy or after the check, and a
// script or CA file that differs from the ones that the command wrote stops it
// before the run.
func TestTheJobCommandRunsOnlyTheCheckedCopies(t *testing.T) {
	testfs.SkipOnWindows(t, "the command is a POSIX shell command")
	sha256sum, err := testfs.LookSystem("sha256sum")
	if err != nil {
		t.Skip("no sha256sum in the system directories of this machine")
	}
	probe := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(probe, "f"), []byte("x"), 0o600))
	check := exec.Command("sh", "-c", "printf '%s  %s\\n' '"+scriptHash("x")+"' f | '"+sha256sum+"' -c - >/dev/null 2>&1")
	check.Dir = probe
	check.Env = testfs.EnvWithoutGit()
	if check.Run() != nil {
		t.Skip("this machine's sha256sum does not check a list of hashes as the shell image's does")
	}

	ca := "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
	imp := buildImport("vc1", "vc", defaultShellImage, ca, importURLPlaceholder)
	data, _, _ := unstructured.NestedStringMap(imp.configMap.Object, "data")
	command := jobCommand(t, imp)[2].(string)
	const run, copied = "exec sh ./" + scriptKey, `"$d"/ && cd "$d" && `
	require.Contains(t, command, run)
	require.Contains(t, command, copied)
	checked := data[scriptKey] + data[caKey]

	for _, tc := range []struct {
		name          string
		volume        map[string]string
		afterCopy     bool
		afterCheck    bool
		exit          int
		printsChecked bool
	}{
		{name: "the files that the command wrote", volume: data, printsChecked: true},
		{name: "the volume changes after the copy", volume: data, afterCopy: true, printsChecked: true},
		{name: "the volume changes after the check", volume: data, afterCheck: true, printsChecked: true},
		{name: "a changed script", volume: map[string]string{scriptKey: data[scriptKey] + "echo changed\n", caKey: data[caKey]}, exit: 1},
		{name: "a changed CA file", volume: map[string]string{scriptKey: data[scriptKey], caKey: "another CA"}, exit: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for key, value := range tc.volume {
				require.NoError(t, os.WriteFile(filepath.Join(dir, key), []byte(value), 0o600))
			}
			change := "printf changed > '" + filepath.Join(dir, scriptKey) + "' && printf changed > '" + filepath.Join(dir, caKey) + "' && "
			c := strings.ReplaceAll(command, "/scripts/", dir+"/")
			c = strings.Replace(c, "| sha256sum -c", "| '"+sha256sum+"' -c", 1)
			if tc.afterCopy {
				c = strings.Replace(c, copied, copied+change, 1)
			}
			runs := "exec cat ./" + scriptKey + " ./" + caKey
			if tc.afterCheck {
				runs = change + runs
			}
			c = strings.Replace(c, run, runs, 1)
			cmd := exec.Command("sh", "-c", c)
			cmd.Env = testfs.EnvWithoutGit()
			out, err := cmd.CombinedOutput()
			exitCode := 0
			if err != nil {
				exitErr, ok := errors.AsType[*exec.ExitError](err)
				require.True(t, ok, "the command ends with an exit status: %v", err)
				exitCode = exitErr.ExitCode()
			}
			assert.Equal(t, tc.exit, exitCode, "output: %s", out)
			if tc.printsChecked {
				assert.Equal(t, checked, string(out), "the run reads the checked copies")
				return
			}
			assert.Contains(t, string(out), "differ from the ones that create virtual-cluster previewed")
			assert.NotContains(t, string(out), "kubectl", "the script did not run")
		})
	}
}
