package kubeconfig_test

import (
	"bytes"
	"context"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/cli"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine/kubeconfig"
	rt "github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testfs"
)

// noUserCommandRE picks one command out of the refusal: rancher, the
// directory, and the words up to where the sentence goes on.
var noUserCommandRE = regexp.MustCompile(`rancher --config '[^']*'(?: (?:[a-z0-9][a-z0-9.-]*|--[a-z-]+|'[^']*'))+`)

// TestNoUserRefusalRemediesRunInTheCommandTree asserts every command the
// refusal of a profile that records no Rancher user names reaches a real
// command of the tree with --config naming the directory, and that they are
// the commands the refusal means: the piped login of the profile, then the
// kubeconfig again.
func TestNoUserRefusalRemediesRunInTheCommandTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the words are split by a POSIX shell, the one the remedies are quoted for")
	}
	t.Setenv(config.EnvCredentialStore, "file")
	dir := t.TempDir()
	message := rt.IO{RemedyDir: dir}.ExpandText(kubeconfig.UnknownUserRefusalMessageForTest("prod", "c-1"))
	var ran []string
	for _, line := range noUserCommandRE.FindAllString(message, -1) {
		words := shellWords(t, line)
		name, configDir := runInTree(t, words)
		assert.Equal(t, dir, configDir, line)
		ran = append(ran, name)
	}
	assert.Equal(t, []string{"auth login", "kubeconfig"}, ran, message)
}

// shellWords splits line the way a POSIX shell does.
func shellWords(t *testing.T, line string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `printf '%s\n' `+line)
	cmd.Env = testfs.EnvWithoutGit()
	out, err := cmd.Output()
	require.NoError(t, err, line)
	return slices.DeleteFunc(strings.Split(string(out), "\n"), func(s string) bool { return s == "" })
}

// runInTree parses words with the real command tree, every action
// replaced by one that records which command ran and its directory.
func runInTree(t *testing.T, words []string) (ran, configDir string) {
	t.Helper()
	root, err := cli.BuildRoot("v-test")
	require.NoError(t, err)
	var stderr bytes.Buffer
	root.ErrWriter = &stderr
	t.Cleanup(func() { cli.CaptureArgv(nil) })
	var record func(cmds []*cli.Command, prefix string)
	record = func(cmds []*cli.Command, prefix string) {
		for _, c := range cmds {
			name := strings.TrimSpace(prefix + " " + c.Name)
			if len(c.Commands) > 0 {
				record(c.Commands, name)
				continue
			}
			c.Action = func(_ context.Context, c *cli.Command, in *cli.Input) error {
				ran, configDir = name, in.String("config")
				return nil
			}
		}
	}
	record(root.Commands, "")
	// words start with the program name. An unknown command is reported
	// through the exit code, with no error.
	code := cli.Run(t.Context(), root, words)
	require.Zero(t, code, "%v exited %d: %s", words, code, stderr.String())
	require.Empty(t, stderr.String())
	return ran, configDir
}
