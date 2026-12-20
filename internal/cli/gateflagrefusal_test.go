package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// nonMutatingCommands returns the wired registry, every command of its
// schema manifest whose command type is not mutating, and the global flags
// of the manifest that only a mutating command takes.
func nonMutatingCommands(t *testing.T) (wiredRegistry, []runtime.SchemaCommand, []runtime.GlobalFlag) {
	t.Helper()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	m := wr.reg.Schema("v-test", config.MinRancherVersion)
	var commands []runtime.SchemaCommand
	for _, c := range m.Commands {
		if c.CommandType != runtime.Mutating {
			commands = append(commands, c)
		}
	}
	var flags []runtime.GlobalFlag
	for _, gf := range m.GlobalFlags {
		if gf.AppliesTo == "mutating" {
			flags = append(flags, gf)
		}
	}
	require.NotEmpty(t, commands)
	require.NotEmpty(t, flags)
	return wr, commands, flags
}

// freshRunDirs gives the current subtest its own home, config and working
// directories. A command that runs instead of being refused then leaves its
// files where only that subtest looks. It returns the directories.
func freshRunDirs(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Chdir(t.TempDir())
	return emptyDirs(t)
}

// commandKindWord is the word the refusals of a gate flag use for a command
// type of the manifest.
func commandKindWord(t *testing.T, c runtime.SchemaCommand) string {
	t.Helper()
	switch c.CommandType {
	case runtime.ReadOnly:
		return "read-only"
	case runtime.Local:
		return "local"
	}
	require.Failf(t, "unknown command type", "%s: %q", c.Name, c.CommandType)
	return ""
}

// TestEveryNonMutatingCommandRefusesAGateFlag asserts that every read-only
// and local command of the built tree refuses each global flag that the
// manifest marks for mutating commands. Each flag is typed ahead of the
// command name and after its arguments, in four spellings: --flag,
// --flag=true, --flag=false and -flag. A run exits 2, sends no request to
// the server it points at, writes no file and starts no prompt or editor.
// --dry-run is refused with DRY_RUN_NOT_APPLICABLE; every other flag with
// VALIDATION, a message that says the command, the flag as the manifest
// spells it, the command type and "does not apply", and the command's own
// --help as the hint. The flags and the commands come from the manifest,
// never from the rule in the pipeline. It asserts what a command does with
// a flag typed once; a flag after "--" is an argument and is not covered.
// Each subtest has its own home, config and working directories; a command
// that runs fails only its own subtests. Not parallel: it sets the process
// environment and the captured command line.
func TestEveryNonMutatingCommandRefusesAGateFlag(t *testing.T) {
	restoreRawArgv(t)
	rec := extraArgsEnv(t)
	wr, commands, flags := nonMutatingCommands(t)
	ran := map[string]bool{}
	for _, c := range commands {
		ran[c.Name] = true
		format := jsonFormatFor(c)
		kind := commandKindWord(t, c)
		for _, form := range []struct {
			name string
			argv func(leaf, args, flag []string) []string
		}{
			{"ahead of the command", func(leaf, args, flag []string) []string {
				return slices.Concat(flag, leaf, args)
			}},
			{"after the arguments", func(leaf, args, flag []string) []string {
				return slices.Concat(leaf, args, flag)
			}},
		} {
			for _, gf := range flags {
				for _, typed := range []string{gf.Name, gf.Name + "=true", gf.Name + "=false", gf.Name[1:]} {
					argv := form.argv(strings.Fields(c.Name), argValues(c.Args), []string{typed})
					if format != "" {
						argv = append(argv, "-o", format)
					}
					t.Run(c.Name+" "+form.name+" "+typed, func(t *testing.T) {
						defer rec.take()
						dirs := freshRunDirs(t)
						_, stderr, code := runBounded(t, wr.root("v-test"), argv)
						label := "rancher " + strings.Join(argv, " ")
						assert.Equal(t, 2, code, label)
						assert.Empty(t, rec.take(), "%s: no request", label)
						assertNoFiles(t, label, dirs...)
						ce := renderedError(t, format, stderr)
						if gf.Name == "--dry-run" {
							assert.Equal(t, clierr.CodeDryRunNotApplicable, ce.Code, label)
							assert.Contains(t, ce.Message, c.Name+" is a "+kind+" command", label)
							return
						}
						assert.Equal(t, clierr.CodeValidation, ce.Code, label)
						assert.Contains(t, ce.Message, c.Name+": "+gf.Name+" does not apply to a "+kind+" command", label)
						assert.Equal(t, "rancher "+c.Name+" --help", ce.Hint, label)
					})
				}
			}
		}
	}
	assert.Greater(t, len(ran), 100, "more than 100 commands ran")
	assert.Len(t, ran, len(commands), "every read-only and local command of the manifest ran")
}

// TestTheGuardKnowsEveryAppliesToValue asserts that the global flags of the
// manifest use only the appliesTo values the guards of this package know.
// A new value fails here until the guards have a row for it.
func TestTheGuardKnowsEveryAppliesToValue(t *testing.T) {
	t.Parallel()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	values := map[string]bool{}
	for _, gf := range wr.reg.Schema("v-test", config.MinRancherVersion).GlobalFlags {
		values[gf.AppliesTo] = true
	}
	var got []string
	for v := range values {
		got = append(got, v)
	}
	slices.Sort(got)
	assert.Equal(t, []string{"all", "declared", "mutating", "notPlugin", "server"}, got,
		"a flag has an appliesTo value the guards do not know: the guard of the gate flags needs a row for it")
}

// TestNoCompletionOffersAGateFlagWhereItIsRefused asserts that completion
// offers none of the flags that only a mutating command takes after a
// read-only or local command, with no flag typed, with --apply typed ahead
// of the command and with --apply typed after it, and that the root offers
// all of them. Not parallel: it sets the process environment and the
// captured command line.
func TestNoCompletionOffersAGateFlagWhereItIsRefused(t *testing.T) {
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Setenv(config.EnvCredentialStore, "file")
	t.Cleanup(func() { CaptureArgv(nil) })
	restoreRawArgv(t)
	_, commands, flags := nonMutatingCommands(t)
	var names []string
	for _, gf := range flags {
		names = append(names, gf.Name)
	}
	for _, c := range commands {
		words := strings.Fields(c.Name)
		for label, line := range map[string][]string{
			"none typed":           words,
			"--apply ahead":        slices.Concat([]string{"--apply"}, words),
			"--apply after":        slices.Concat(words, []string{"--apply"}),
			"--apply after values": slices.Concat(words, argValues(c.Args), []string{"--apply"}),
		} {
			offered := offeredFlagTokens(t, line)
			for _, name := range names {
				assert.NotContains(t, offered, name, "%s offers a flag it refuses (%s)", c.Name, label)
			}
		}
	}
	offered := offeredFlagTokens(t, nil)
	for _, name := range names {
		assert.Contains(t, offered, name, "the root does not offer %s", name)
	}
}
