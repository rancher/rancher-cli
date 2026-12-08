package token_test

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/cli"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	rt "github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/rancher/rancher-cli/internal/token"
)

// deleteKubectlLoginRE picks the entry out of a command that removes a
// kubectl login with auth delete-profile.
var deleteKubectlLoginRE = regexp.MustCompile(`auth delete-profile '(` + regexp.QuoteMeta(config.ExecLoginPrefix) + `[^']+)'`)

// TestEveryRemovalRemedyOfAKubectlLoginUsesAuthDeleteProfileAndRuns asserts
// that no remedy the exec plugin can print mentions config edit, and that each
// command in them that removes a concrete kubectl login with auth
// delete-profile runs, written as it is, through the real command tree over a
// directory that has that login: it exits 0 and the login is gone. The
// remedies that have a placeholder instead of a name are parsed by
// TestExecPluginRemediesParseAndPassTheGates.
func TestEveryRemovalRemedyOfAKubectlLoginUsesAuthDeleteProfileAndRuns(t *testing.T) {
	testfs.SkipOnWindows(t, "the words are split by a POSIX shell, the one the remedies are quoted for")
	t.Setenv(config.EnvCredentialStore, "file")
	ran := 0
	for site, text := range token.ExecPluginRemedyTextsForTest(t) {
		dir := t.TempDir()
		expanded := rt.IO{RemedyDir: dir}.ExpandText(text)
		assert.NotContains(t, expanded, "config edit", site)
		for _, command := range remedyCommands(expanded) {
			match := deleteKubectlLoginRE.FindStringSubmatch(command)
			if match == nil {
				continue
			}
			entry := match[1]
			t.Run(site+": "+entry, func(t *testing.T) {
				writeKubectlLoginConfig(t, dir, entry, false)
				runRemovalCommand(t, dir, entry, command)
			})
			ran++
		}
	}
	assert.Positive(t, ran, "no remedy removes a concrete kubectl login")
}

// writeKubectlLoginConfig writes a directory that has the kubectl login
// entry, with token reuse as given.
func writeKubectlLoginConfig(t *testing.T, dir, entry string, reuse bool) {
	t.Helper()
	cfg := &config.Config{CredentialStore: "file", TokenReuse: reuse, PluginLogins: map[string]config.Server{
		entry: {URL: "https://r.example.com", Provenance: clierr.ProvenanceExecLogin},
	}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
}

// runRemovalCommand runs command, as the operator reads it, through the real
// command tree and asserts it exits 0 and the entry is gone from dir.
func runRemovalCommand(t *testing.T, dir, entry, command string) {
	t.Helper()
	root, err := cli.BuildRoot("v-test")
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer
	root.Writer, root.ErrWriter = &stdout, &stderr
	root.Reader = strings.NewReader("")
	require.NoError(t, root.Run(t.Context(), shellWords(t, command)), "stderr: %s", stderr.String())
	after, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.False(t, after.HasEntry(entry), "the kubectl login is gone")
}

// TestTheRemovalRemediesOfTheConfigPackageRunThroughAuthDeleteProfile asserts
// that the commands that remove a kubectl login in the refusal of an
// unusable URL, in config.PluginLoginRemoval and in the output of config
// set-token-reuse off use auth delete-profile and no other way, and run,
// written as they are, through the real command tree: each exits 0 and the
// login is gone.
func TestTheRemovalRemediesOfTheConfigPackageRunThroughAuthDeleteProfile(t *testing.T) {
	testfs.SkipOnWindows(t, "the words are split by a POSIX shell, the one the remedies are quoted for")
	t.Setenv(config.EnvCredentialStore, "file")
	const entry = config.ExecLoginPrefix + "r.example.com"
	dir := t.TempDir()
	texts := map[string]string{
		"the removal":     config.PluginLoginRemoval(entry).String(),
		"an unusable URL": config.EntryOrigin(entry).Text(config.ErrServerURLScheme),
	}
	for name, text := range texts {
		expanded := rt.IO{RemedyDir: dir}.ExpandText(text)
		assert.NotContains(t, expanded, "config edit", name)
		assert.NotContains(t, expanded, "auth logout", name)
		var removals []string
		for _, command := range remedyCommands(expanded) {
			if deleteKubectlLoginRE.MatchString(command) {
				removals = append(removals, command)
			}
		}
		require.Len(t, removals, 1, name)
		t.Run(name, func(t *testing.T) {
			writeKubectlLoginConfig(t, dir, entry, false)
			runRemovalCommand(t, dir, entry, removals[0])
		})
	}

	t.Run("config set-token-reuse off", func(t *testing.T) {
		off := t.TempDir()
		writeKubectlLoginConfig(t, off, entry, true)
		root, err := cli.BuildRoot("v-test")
		require.NoError(t, err)
		var stdout, stderr bytes.Buffer
		root.Writer, root.ErrWriter = &stdout, &stderr
		root.Reader = strings.NewReader("")
		require.NoError(t, root.Run(t.Context(), []string{"rancher", "--config", off, "config", "set-token-reuse", "off"}), stderr.String())
		assert.NotContains(t, stdout.String(), "config edit")
		var removals []string
		for _, command := range remedyCommands(stdout.String()) {
			if deleteKubectlLoginRE.MatchString(command) {
				removals = append(removals, command)
			}
		}
		require.Len(t, removals, 1, stdout.String())
		runRemovalCommand(t, off, entry, removals[0])
	})
}
