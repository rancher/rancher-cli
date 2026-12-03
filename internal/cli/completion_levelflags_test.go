package cli_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rancher/rancher-cli/internal/cli"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// completionServer points the config at a counting server and sets network
// completion as asked. It returns the request count. Every response is an
// empty list.
func completionServer(t *testing.T, network bool) *atomic.Int32 {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		// The project completion reads the steve collection of the
		// cluster's projects; every other request gets a plain list.
		if r.URL.Path == "/v1/management.cattle.io.projects/c-abc" {
			_, _ = w.Write([]byte(`{"count":1,"revision":"1","data":[{"id":"c-abc/p-xyz","metadata":{"name":"p-xyz"},"spec":{"clusterName":"c-abc","displayName":"prod"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"p-xyz"},"spec":{"displayName":"prod"}}]}`))
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	cfg := &config.Config{
		DefaultProfile: "srv",
		Profiles:       map[string]config.Server{"srv": {URL: srv.URL}},
		Completion:     config.CompletionConfig{Network: network},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	t.Setenv(config.EnvConfigDir, dir)
	t.Setenv(config.EnvToken, "tok")
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	cli.SetStoredConfigForTest(t, cfg, dir)
	return &hits
}

// completionLevels returns the argv path of the root (empty), of every group
// and of every leaf in the built tree, so a command added later is covered.
func completionLevels(t *testing.T) (root *cli.Command, groups, leaves [][]string) {
	t.Helper()
	root, err := cli.BuildRoot("test")
	require.NoError(t, err)
	var walk func(c *cli.Command, path []string)
	walk = func(c *cli.Command, path []string) {
		for _, sub := range c.Commands {
			p := append(slices.Clone(path), sub.Name)
			if len(sub.VisibleCommands()) == 0 {
				leaves = append(leaves, p)
				continue
			}
			groups = append(groups, p)
			walk(sub, p)
		}
	}
	walk(root, nil)
	return root, groups, leaves
}

// TestCompletionRejectedAndAcceptedLinesAtEveryLevel asserts, end to end
// through the dispatcher, for the root, every group and every leaf of the built tree,
// that a line with a flag the level does not accept (`--bogus`) or an
// argument typed after a bool flag that accepts it as its value (`--dry-run
// true`)
// offers nothing, and that lines made only of flags the level accepts (a
// global flag with a value, --help) keep the candidates of the line
// without them. The candidates compared are the flag names of the level
// (`<TAB>` after `--`), which every level lists with network completion
// off, so a comparison is never empty against empty. The decision for
// every spelling of a rejected or accepted line is asserted on the tree in
// TestLineRejectedAtEveryLevel; here the rows that prove the decision
// reaches the completion of each level are run, and the version flag
// (accepted at the root only), the bool flag with a joined value, the
// word `-1` (a leaf that declares a positional argument keeps its
// candidates; the root, groups and a leaf that declares none offer
// nothing) and a bare `-`, after which no word is read (every level
// offers nothing) are run for the root, every group and the first leaf of
// each group. NOT parallel: mutates rawArgv and env.
func TestCompletionRejectedAndAcceptedLinesAtEveryLevel(t *testing.T) {
	completionServer(t, false)
	// A word that names no command is recorded as an unknown command.
	root, groups, leaves := completionLevels(t)
	require.NotEmpty(t, groups)
	require.NotEmpty(t, leaves)
	levels := append(append([][]string{nil}, groups...), leaves...)
	flagNames := func(words []string) []string {
		return extractTokens(runNameLikeCompletion(t, words, "--"))
	}

	// The first leaf of each group, for the rows that do not depend on the
	// leaf: they run through the same completion function for every leaf.
	var sampleLeaves [][]string
	seen := map[string]bool{}
	for _, leaf := range leaves {
		if !seen[leaf[0]] {
			seen[leaf[0]] = true
			sampleLeaves = append(sampleLeaves, leaf)
		}
	}
	sampled := append(append([][]string{nil}, groups...), sampleLeaves...)

	for _, path := range levels {
		line := append(slices.Clone(path), "--bogus")
		assert.Empty(t, extractTokens(runNameLikeCompletion(t, line, "")), "rancher %v <TAB>: an undefined flag rejects the line", line)
		boolLine := append(slices.Clone(path), "--dry-run", "true")
		assert.Empty(t, flagNames(boolLine), "rancher %v --<TAB>: a bool value typed after its flag rejects the line", boolLine)
		want := flagNames(path)
		require.NotEmpty(t, want, "rancher %v --<TAB> lists the flags of the level", path)
		for _, typed := range [][]string{{"-o", "json"}, {"--help"}} {
			line := append(slices.Clone(path), typed...)
			expected := want
			if typed[0] == "-o" {
				// A flag that may be given once is not offered again.
				expected = slices.DeleteFunc(slices.Clone(want), func(name string) bool { return name == "--output" })
			}
			assert.Equal(t, expected, flagNames(line), "rancher %v --<TAB>", line)
		}
	}

	var takesArgs, takesNone int
	for _, path := range sampled {
		atRoot := len(path) == 0
		isLeaf := slices.ContainsFunc(sampleLeaves, func(l []string) bool { return slices.Equal(l, path) })
		want := flagNames(path)
		joined := append(slices.Clone(path), "--dry-run=true")
		assert.Equal(t, want, flagNames(joined), "rancher %v --<TAB>: a bool value joined to its flag keeps the candidates", joined)
		// A leaf's ArgsUsage names each positional argument it declares
		// in one word.
		declares := isLeaf && len(strings.Fields(commandAt(root, path).ArgsUsage)) > 0
		if isLeaf && declares {
			takesArgs++
		} else if isLeaf {
			takesNone++
		}
		dash := append(slices.Clone(path), "-")
		assert.Empty(t, flagNames(dash), "rancher %v --<TAB>: no word after a bare - is read", dash)
		number := append(slices.Clone(path), "-1")
		switch {
		case declares:
			assert.Equal(t, want, flagNames(number), "rancher %v --<TAB>: a word at a leaf that takes an argument keeps its candidates", number)
		case isLeaf:
			assert.Empty(t, flagNames(number), "rancher %v --<TAB>: the leaf takes no argument", number)
		default:
			assert.Empty(t, flagNames(number), "rancher %v --<TAB>: a word names no command", number)
		}
		for _, local := range [][]string{{"--version"}, {"-v"}} {
			if slices.ContainsFunc(ownVersionFlags, func(p []string) bool { return slices.Equal(path, p) }) && local[0] == "--version" {
				// app install and app upgrade declare --version themselves,
				// the chart version, which takes a value.
				continue
			}
			line := append(slices.Clone(path), local...)
			got := flagNames(line)
			if atRoot {
				assert.Equal(t, want, got, "rancher %v --<TAB>: the root accepts the version flag", line)
			} else {
				assert.Empty(t, got, "rancher %v --<TAB>: only the root accepts the version flag", line)
			}
		}
	}
	assert.Positive(t, takesArgs, "the sampled leaves include one that takes an argument")
	assert.Positive(t, takesNone, "the sampled leaves include one that takes none")
}

// ownVersionFlags are the leaves that declare a --version flag of their own:
// the version of the chart app install installs and the version app upgrade
// upgrades to. Every other command below the root accepts no --version.
var ownVersionFlags = [][]string{{"app", "install"}, {"app", "upgrade"}, {"extension", "install"}, {"extension", "upgrade"}}

// commandAt returns the command at path below root.
func commandAt(root *cli.Command, path []string) *cli.Command {
	c := root
	for _, name := range path {
		c = c.Command(name)
	}
	return c
}

// TestCompletionRejectedLineMakesNoRequest asserts that a line with a flag
// the level does not accept makes no HTTP request even when it ends at a
// flag with a live source: at a group (`get --cluster=c-abc --project`, the
// flag the group rejects names the cluster the project list needs) and at a
// leaf (`get pods --cluster c-abc --bogus --project`). The same leaf line
// without the undefined flag does fetch, so the zero is the rejection's.
// NOT parallel: mutates rawArgv and env.
func TestCompletionRejectedLineMakesNoRequest(t *testing.T) {
	hits := completionServer(t, true)

	hits.Store(0)
	got := runNameLikeCompletion(t, []string{"get", "pods", "--cluster", "c-abc", "--project"}, "")
	assert.Contains(t, got, "p-xyz", "the accepted line completes projects live")
	assert.Positive(t, hits.Load(), "the accepted line makes a request")

	for _, words := range [][]string{
		{"get", "--cluster=c-abc", "--project"},
		{"get", "--cluster", "c-abc", "--project"},
		{"get", "pods", "--cluster", "c-abc", "--bogus", "--project"},
	} {
		hits.Store(0)
		got := runNameLikeCompletion(t, words, "")
		assert.Empty(t, extractTokens(got), "rancher %v <TAB>", words)
		assert.Zero(t, hits.Load(), "rancher %v <TAB> makes no request", words)
	}
}
