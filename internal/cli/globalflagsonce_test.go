package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// globalValueFlag is a global flag that takes a value, read from the schema
// manifest: its name, every way to type its name (the short name, the long name
// with two dashes and the long name with one) and two different values it
// accepts.
type globalValueFlag struct {
	name      string
	spellings []string
	values    [2]string
	enum      bool
}

// globalValueFlags returns every global flag of the schema manifest that is
// not a bool flag.
func globalValueFlags(t *testing.T) []globalValueFlag {
	t.Helper()
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	var out []globalValueFlag
	for _, g := range m.GlobalFlags {
		if g.Type == "bool" {
			continue
		}
		f := globalValueFlag{values: [2]string{"a", "b"}, enum: len(g.Enum) > 0}
		for spelling := range strings.SplitSeq(g.Name, "/") {
			f.spellings = append(f.spellings, spelling)
			if name, long := strings.CutPrefix(spelling, "--"); long {
				f.name = name
			}
		}
		f.spellings = append(f.spellings, "-"+f.name)
		if f.enum {
			f.values = [2]string{g.Enum[0], g.Enum[1]}
		}
		if f.name == "config" {
			dir := t.TempDir()
			f.values = [2]string{filepath.Join(dir, "a"), filepath.Join(dir, "b")}
		}
		out = append(out, f)
	}
	require.NotEmpty(t, out)
	return out
}

// globalBoolFlags returns the long spelling of every global flag of the schema
// manifest that is a bool flag.
func globalBoolFlags(t *testing.T) []string {
	t.Helper()
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	var out []string
	for _, g := range m.GlobalFlags {
		if g.Type == "bool" {
			out = append(out, g.Name)
		}
	}
	require.NotEmpty(t, out)
	return out
}

// flagWords returns the words that type flag spelling with value, joined by
// "=" or as two words.
func flagWords(spelling, value string, equals bool) []string {
	if equals {
		return []string{spelling + "=" + value}
	}
	return []string{spelling, value}
}

// leafAccepting returns the words that name a leaf that takes f: any leaf for a
// global flag every command takes, a leaf that lists the flag for --project.
func leafAccepting(t *testing.T, root *Command, f globalValueFlag) []string {
	t.Helper()
	if f.name != runtime.FlagProject {
		return []string{"get", "pod"}
	}
	for _, c := range allCommands(root, nil) {
		if _, takes := commandProject(c.cmd); takes && len(c.cmd.Commands) == 0 {
			return c.path
		}
	}
	require.FailNow(t, "no leaf takes --project")
	return nil
}

// twiceLine is a command line that types a flag twice, and the flag as typed
// the second time.
type twiceLine struct {
	typed  string
	argv   []string
	second string
}

// twiceLines returns the lines that type f twice on the leaf at the words
// leaf: in every spelling of the flag for each typing, with the value after
// the flag or joined to it, both typings before the command name, both after
// it, and one on each side.
func twiceLines(f globalValueFlag, leaf []string) []twiceLine {
	var out []twiceLine
	for _, first := range f.spellings {
		for _, second := range f.spellings {
			for _, forms := range [][2]bool{{false, false}, {true, true}, {false, true}, {true, false}} {
				a := flagWords(first, f.values[0], forms[0])
				b := flagWords(second, f.values[1], forms[1])
				typed := strings.Join(slices.Concat(a, b), " ")
				out = append(out,
					twiceLine{"both before the command: " + typed, slices.Concat(a, b, leaf), second},
					twiceLine{"both after the command: " + typed, slices.Concat(leaf, a, b), second},
					twiceLine{"one on each side of the command: " + typed, slices.Concat(a, leaf, b), second},
				)
			}
		}
	}
	return out
}

// TestAGlobalValueFlagTypedTwiceIsRefused asserts that every global flag that
// takes a value in the schema manifest, typed twice in any spelling and form,
// before the command name, after it or on both sides, is refused with "<the
// flag as typed the second time> may be given once; pass --help for usage".
// The table is read from the manifest, so a global value flag added later
// without the refusal fails it. A command that does not take --project gets
// the same refusal. Not parallel: the functions under test read the captured
// command line, which is process-wide.
func TestAGlobalValueFlagTypedTwiceIsRefused(t *testing.T) {
	restoreRawArgv(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)

	checked := 0
	for _, f := range globalValueFlags(t) {
		leaves := [][]string{leafAccepting(t, root, f)}
		if f.name == runtime.FlagProject {
			for _, c := range allCommands(root, nil) {
				if _, takes := commandProject(c.cmd); !takes && len(c.cmd.Commands) == 0 {
					leaves = append(leaves, c.path)
					break
				}
			}
			require.Len(t, leaves, 2, "no leaf refuses --project")
		}
		for _, leaf := range leaves {
			for _, tc := range twiceLines(f, leaf) {
				msg, hint := flagErrorOf(t, root, tc.argv)
				assert.Equal(t, tc.second+" may be given once"+flagErrorPointer, msg, "rancher %q", tc.argv)
				assert.Equal(t, flagErrorHint, hint, "rancher %q", tc.argv)
				checked++
			}
		}
	}
	t.Logf("%d lines checked", checked)
}

// TestAGlobalValueFlagTypedTwiceFailsTheRunBeforeAnyRequest asserts that a
// run of a line that types a global value flag twice ends with a VALIDATION
// error at exit 2 and sends no request, with the flag before the command name,
// after it and on both sides. Not parallel: it sets the process environment
// and the captured command line.
func TestAGlobalValueFlagTypedTwiceFailsTheRunBeforeAnyRequest(t *testing.T) {
	restoreRawArgv(t)
	rec := bodyRecorderEnv(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)

	for _, f := range globalValueFlags(t) {
		leaf := leafAccepting(t, root, f)
		flag := f.spellings[len(f.spellings)-1]
		a := flagWords(flag, f.values[0], false)
		for name, argv := range map[string][]string{
			"before the command": slices.Concat(a, a, leaf),
			"after the command":  slices.Concat(leaf, a, a),
			"on both sides":      slices.Concat(a, leaf, a),
		} {
			t.Run(f.name+" "+name, func(t *testing.T) {
				rec.take()
				cmd, err := BuildRoot("v-test")
				require.NoError(t, err)
				stdout, stderr, code := runCaptured(t, cmd, argv)
				requests, _ := rec.take()
				assert.Equal(t, 2, code, "rancher %q: stdout %q, stderr %q", argv, stdout, stderr)
				assert.Empty(t, requests, "rancher %q", argv)
				assert.Empty(t, stdout)
				ce := renderedError(t, "", stderr)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Equal(t, flag+" may be given once"+flagErrorPointer, ce.Message)
			})
		}
	}
}

// TestABoolGlobalFlagTypedTwiceIsNotRefused asserts that every bool global flag
// of the schema manifest typed twice, bare and with a value, ends the parse of
// the line in the command running, not in a flag error: typing a bool flag
// twice sets one value. Not parallel: the functions under test read the
// captured command line, which is process-wide.
func TestABoolGlobalFlagTypedTwiceIsNotRefused(t *testing.T) {
	restoreRawArgv(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)

	for _, name := range globalBoolFlags(t) {
		for _, words := range [][]string{{name, name}, {name, name + "=false"}, {name + "=false", name}} {
			argv := slices.Concat([]string{"get", "pod"}, words)
			rawArgv = argv
			p := parseLine(root, argv)
			assert.NotEqual(t, lineError, p.end.kind, "rancher %q", argv)
		}
	}
}

// TestTheConfigFlagWinsOverTheEnvironmentVariable asserts that
// RANCHER_CLI_CONFIG_DIR set and one -c typed is not a repetition: the line
// runs and the directory of the flag is used.
func TestTheConfigFlagWinsOverTheEnvironmentVariable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	fromVariable, fromFlag := t.TempDir(), t.TempDir()
	t.Setenv(config.EnvConfigDir, fromVariable)

	stdout, stderr := runConfigCLI(t, "-c", fromFlag, "config", "path", "-o", "json")
	var out struct {
		Data struct {
			Path string `json:"path"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &out), "stdout %q, stderr %q", stdout, stderr)
	assert.True(t, strings.HasPrefix(out.Data.Path, fromFlag), "path %q", out.Data.Path)
	assert.NotContains(t, stderr, "may be given once")
}

// TestGlobalArgSpecsOnceMatchesTheFlagTree asserts that the list of global
// flags completion reads has an entry for every flag of the root, none
// without a flag, and that each entry is marked Once as its flag is.
func TestGlobalArgSpecsOnceMatchesTheFlagTree(t *testing.T) {
	t.Parallel()
	root, err := BuildRoot("v-test")
	require.NoError(t, err)

	specs := map[string]runtime.ArgSpec{}
	for _, s := range globalArgSpecs {
		specs[s.Name] = s
	}
	once := 0
	for _, f := range root.Flags {
		if f.Local {
			continue
		}
		s, ok := specs[f.Name]
		if !assert.True(t, ok, "root flag --%s has no entry in globalArgSpecs", f.Name) {
			continue
		}
		assert.Equal(t, f.Once, s.Once, "--%s: Once differs between the flag and its entry in globalArgSpecs", f.Name)
		assert.Equal(t, f.Aliases, s.Aliases, "--%s: aliases differ between the flag and its entry in globalArgSpecs", f.Name)
		if f.Once {
			once++
		}
		delete(specs, f.Name)
	}
	assert.Empty(t, specs, "entries of globalArgSpecs with no root flag")
	assert.NotZero(t, once, "no root flag is marked Once")
}

// TestOnceFlagNamesOwnFlagWinsAndLocalIsSkipped asserts, on a tree built here,
// that the names onceFlagNames returns for a command leave out a root flag
// that may be given once when the command has a flag of the same name or of the
// same alias (that flag wins, whether or not it may be given once, and the
// root flag's other names go with it), leave out a root flag that is local to
// the root, and keep a root flag that may be given once and has no clash and
// the command's own flag that may be given once.
func TestOnceFlagNamesOwnFlagWinsAndLocalIsSkipped(t *testing.T) {
	t.Parallel()
	noop := func(context.Context, *Command, *Input) error { return nil }
	child := &Command{Name: "child", Action: noop, Flags: []*Flag{
		{Name: "output", Kind: stringFlag},
		{Name: "tint", Aliases: []string{"c"}, Kind: stringFlag},
		{Name: "limit", Aliases: []string{"l"}, Kind: stringFlag, Once: true},
	}}
	root := link(&Command{
		Name:     "rancher",
		Commands: []*Command{child},
		Flags: []*Flag{
			{Name: "output", Aliases: []string{"o"}, Kind: stringFlag, Once: true},
			{Name: "color", Aliases: []string{"c"}, Kind: stringFlag, Once: true},
			{Name: "scope", Kind: stringFlag, Once: true, Local: true},
			{Name: "zone", Aliases: []string{"z"}, Kind: stringFlag, Once: true},
		},
	})

	assert.Equal(t, map[string]string{
		"zone": "zone", "z": "zone",
		"limit": "limit", "l": "limit",
	}, onceFlagNames(child))
	assert.Equal(t, map[string]string{
		"output": "output", "o": "output",
		"color": "color", "c": "color",
		"scope": "scope",
		"zone":  "zone", "z": "zone",
	}, onceFlagNames(root), "the root keeps its own flags, local ones included")
}

// completionTokensOf returns the completion candidates for the words typed
// before the cursor and the word being completed, as the shipped scripts send
// them, without the usage text of each.
func completionTokensOf(t *testing.T, typed []string, current string) []string {
	t.Helper()
	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	var out bytes.Buffer
	root.Writer, root.ErrWriter = &out, io.Discard
	require.Zero(t, runCompletionRequest(t, root, typed, current), "typed %q, current %q", typed, current)
	var tokens []string
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if line != "" {
			tokens = append(tokens, candidateToken(line))
		}
	}
	return tokens
}

// completionPath is a command the completion tests run on: what it is and the
// words that name it.
type completionPath struct {
	level string
	words []string
}

// completionPaths returns the root, the group of the leaf and the leaf.
func completionPaths(leaf []string) []completionPath {
	return []completionPath{{"the root", nil}, {"a group", leaf[:1]}, {"a leaf", leaf}}
}

// TestCompletionOffersNothingAfterAGlobalValueFlagTypedTwice asserts that a
// line that types a global value flag twice, before the command name, after it
// or on both sides, gets no candidates at the root, at a group and at a leaf,
// for the word being completed empty, a flag name and the second typing joined
// to its value with "=". That a rejected line makes no request is asserted by
// TestCompletionOfASecondProjectFlagMakesNoRequest, which turns network
// completion on. Not parallel: it sets the process environment and the
// captured command line.
func TestCompletionOffersNothingAfterAGlobalValueFlagTypedTwice(t *testing.T) {
	extraArgsEnv(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)

	checked := 0
	for _, f := range globalValueFlags(t) {
		leaf := leafAccepting(t, root, f)
		for _, p := range completionPaths(leaf) {
			for _, first := range f.spellings {
				for _, second := range f.spellings {
					a := flagWords(first, f.values[0], false)
					b := flagWords(second, f.values[1], false)
					lines := map[string][]string{"both before the command name": slices.Concat(a, b, p.words)}
					if len(p.words) > 0 {
						lines["both after the command name"] = slices.Concat(p.words, a, b)
						lines["on both sides of the command name"] = slices.Concat(a, p.words, b)
					}
					for name, typed := range lines {
						for _, current := range []string{"", "-", "--"} {
							assert.Empty(t, completionTokensOf(t, typed, current), "%s, %s: typed %q, current %q", p.level, name, typed, current)
							checked++
						}
					}
				}
				once := flagWords(first, f.values[0], false)
				for _, equals := range []string{"--" + f.name + "=", first + "="} {
					typed := slices.Concat(once, p.words)
					assert.Empty(t, completionTokensOf(t, typed, equals), "%s: typed %q, current %q", p.level, typed, equals)
					typed = slices.Concat(p.words, once)
					assert.Empty(t, completionTokensOf(t, typed, equals), "%s: typed %q, current %q", p.level, typed, equals)
					checked += 2
				}
				if p.level == "the root" && f.enum {
					assert.NotEmpty(t, completionTokensOf(t, nil, "--"+f.name+"="), "the value of --%s completes when the flag is typed once", f.name)
				}
			}
		}
	}
	t.Logf("%d lines checked", checked)
}

// TestCompletionDoesNotOfferAGlobalValueFlagAlreadyTyped asserts that a flag
// name is not offered again when the line already types the global value flag,
// in any spelling and form, before the command name or after it, at the root,
// at a group and at a leaf; and that the name is offered when it is not typed.
// Not parallel: it sets the process environment and the captured command line.
func TestCompletionDoesNotOfferAGlobalValueFlagAlreadyTyped(t *testing.T) {
	extraArgsEnv(t)
	root, err := BuildRoot("v-test")
	require.NoError(t, err)

	checked := 0
	for _, f := range globalValueFlags(t) {
		leaf := leafAccepting(t, root, f)
		for _, p := range completionPaths(leaf) {
			assert.Contains(t, completionTokensOf(t, p.words, "--"), "--"+f.name, "%s: the flag name is offered when the flag is not typed", p.level)
			for _, first := range f.spellings {
				for _, equals := range []bool{false, true} {
					once := flagWords(first, f.values[0], equals)
					lines := map[string][]string{"before the command name": slices.Concat(once, p.words)}
					if len(p.words) > 0 {
						lines["after the command name"] = slices.Concat(p.words, once)
					}
					for name, typed := range lines {
						for _, current := range []string{"-", "--"} {
							tokens := completionTokensOf(t, typed, current)
							assert.NotEmpty(t, tokens, "%s, %s: typed %q, current %q", p.level, name, typed, current)
							for _, spelling := range f.spellings {
								assert.NotContains(t, tokens, spelling, "%s, %s: typed %q, current %q", p.level, name, typed, current)
							}
							checked++
						}
					}
				}
			}
		}
	}
	t.Logf("%d lines checked", checked)
}
