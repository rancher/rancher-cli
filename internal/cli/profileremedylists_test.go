package cli

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// probeView is a ConfigView with one server entry that records whether a
// completer asked for the names: a completer that asks takes the name of a
// server entry, whatever it does with the names after that.
type probeView struct{ asked bool }

func (v *probeView) ServerNames() []string {
	v.asked = true
	return []string{"zz-entry-probe"}
}

func (*probeView) ConfigDir() string { return "" }

// notEntryNameCommands are the commands of the families that hold the commands
// taking a server entry name, whose argument called name is something else.
var notEntryNameCommands = map[string]string{
	"auth delete-token": "the argument is the name of a token",
}

// entryNameCommands is the name of every command that takes the name of a server
// entry or a profile as its argument: each command whose completer asks the
// view for the server entries when it completes the first or the second
// argument, and each command of the config and auth families with an argument
// called name, except the ones notEntryNameCommands lists. The second rule
// finds config add-server, which has no entry to offer. The limit of the
// derivation: a command outside config and auth that takes the name of an entry
// that does not exist yet (to add, create, rename or copy one) and has no
// completer is not found, since no descriptor field tells such an argument from
// another.
func entryNameCommands(ctx context.Context, cmds []runtime.Command) []string {
	var names []string
	for _, cmd := range cmds {
		d := cmd.Describe()
		takesName := false
		if sc, ok := cmd.(runtime.ShellCompleter); ok && len(d.Args) > 0 {
			for _, typed := range [][]string{nil, {"typed"}} {
				view := &probeView{}
				sc.CompleteArgs(ctx, view, typed)
				takesName = takesName || view.asked
			}
		}
		if family, _, _ := strings.Cut(d.Name, " "); family == "config" || family == "auth" {
			takesName = takesName || slices.ContainsFunc(d.Args, func(a runtime.ArgSpec) bool { return a.Name == "name" })
		}
		if _, other := notEntryNameCommands[d.Name]; takesName && !other {
			names = append(names, d.Name)
		}
	}
	slices.Sort(names)
	return names
}

// formsThatCarryTheProfile is the forms of a remedy for the command that an
// invocation expands with --profile 'bob' after the word rancher: the command
// with a name, with a name that starts with a dash (written after "--"), with a
// placeholder for the name, and with --all or --clear when the command has that
// flag. A command that takes an entry name has none, since it refuses a
// --profile beside its own name.
func formsThatCarryTheProfile(name string, flags []runtime.ArgSpec) []string {
	command := clierr.NewCommand(clierr.CommandWord(name))
	forms := map[string]clierr.Command{
		"a name":        command.Arg("e"),
		"a dashed name": command.Arg("-x").FlagText(" --cacert <file>"),
		"a placeholder": command.Placeholder("<name>"),
	}
	for _, flag := range []string{"all", "clear"} {
		if slices.ContainsFunc(flags, func(a runtime.ArgSpec) bool { return a.Name == flag }) {
			forms["--"+flag] = command.FlagText(clierr.CommandWord(" --" + flag))
		}
	}
	var carried []string
	for form, c := range forms {
		if strings.Contains(clierr.ExpandRemediesProfile(c.String(), "", " --profile 'bob'"), "--profile") {
			carried = append(carried, form)
		}
	}
	slices.Sort(carried)
	return carried
}

// entryNameCommandsOfTheTree is the names entryNameCommands finds in the full
// command tree, found once.
var entryNameCommandsOfTheTree = sync.OnceValue(func() []string {
	wr, err := buildWiredRegistry("v-test")
	if err != nil {
		panic(err)
	}
	return entryNameCommands(context.Background(), wr.reg.Commands())
})

// TestEveryCommandThatTakesAnEntryNameGetsNoProfileInItsRemedies asserts that
// the commands found by entryNameCommands in the command tree are the six that
// take a server entry or profile name, and that a remedy for each of them
// written with a name, a dashed name, a placeholder, --all or --clear gets no
// --profile of the run. A new command that takes an entry name fails it until
// the remedy rule lists the command.
func TestEveryCommandThatTakesAnEntryNameGetsNoProfileInItsRemedies(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	found := entryNameCommands(t.Context(), wr.reg.Commands())
	assert.Equal(t, []string{
		"auth login", "auth logout", "auth set-default-profile",
		"config add-server", "config delete-server", "config update-server",
	}, found, "the commands of the tree that take an entry name; a new one needs the remedy rule and this list")
	flagsOf := map[string][]runtime.ArgSpec{}
	for _, cmd := range wr.reg.Commands() {
		flagsOf[cmd.Describe().Name] = cmd.Describe().Flags
	}
	for _, name := range found {
		assert.Empty(t, formsThatCarryTheProfile(name, flagsOf[name]), "%s: a remedy form that carries the --profile of the run", name)
	}
}

// scratchEntryNameCommand is a command that takes a server entry name and has
// the flag --all, which the remedy rule does not list.
type scratchEntryNameCommand struct{}

func (scratchEntryNameCommand) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth rename-profile",
		Args:  []runtime.ArgSpec{{Name: "name", Type: "string"}},
		Flags: []runtime.ArgSpec{{Name: "all", Type: "bool"}},
	}
}

func (scratchEntryNameCommand) CompleteArgs(_ context.Context, view runtime.ConfigView, _ []string) []string {
	return view.ServerNames()
}

// scratchSecondArgumentCommand completes the names of the server entries for its
// second argument only.
type scratchSecondArgumentCommand struct{}

func (scratchSecondArgumentCommand) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name: "access copy-server",
		Args: []runtime.ArgSpec{{Name: "from", Type: "string"}, {Name: "to", Type: "string"}},
	}
}

func (scratchSecondArgumentCommand) CompleteArgs(_ context.Context, view runtime.ConfigView, typed []string) []string {
	if len(typed) == 1 {
		return view.ServerNames()
	}
	return nil
}

// scratchCompleterCommand takes an entry name outside the families that
// entryNameCommands reads by name, and is found by its completer alone.
type scratchCompleterCommand struct{ scratchEntryNameCommand }

func (scratchCompleterCommand) Describe() runtime.Descriptor {
	d := scratchEntryNameCommand{}.Describe()
	d.Name = "access rename-server"
	return d
}

// TestACommandThatTakesAnEntryNameIsFoundAndItsRemediesCarryTheProfile asserts
// that entryNameCommands finds a command that takes an entry name by its
// completer, for its first or its second argument, in and outside the families
// it reads by name, and that
// formsThatCarryTheProfile reports every form of a remedy for a command the
// remedy rule does not list, and none for one it lists.
func TestACommandThatTakesAnEntryNameIsFoundAndItsRemediesCarryTheProfile(t *testing.T) {
	t.Parallel()
	reg := runtime.NewRegistry(runtime.MapResolver(provider.NewResolver()))
	reg.Register(scratchEntryNameCommand{})
	reg.Register(scratchCompleterCommand{})
	reg.Register(scratchSecondArgumentCommand{})
	assert.Equal(t, []string{"access copy-server", "access rename-server", "auth rename-profile"}, entryNameCommands(t.Context(), reg.Commands()))
	for _, cmd := range reg.Commands() {
		d := cmd.Describe()
		want := []string{"--all", "a dashed name", "a name", "a placeholder"}
		if len(d.Flags) == 0 {
			want = want[1:]
		}
		assert.Equal(t, want, formsThatCarryTheProfile(d.Name, d.Flags), d.Name)
	}
	assert.Empty(t, formsThatCarryTheProfile("config update-server", nil))
	assert.Empty(t, formsThatCarryTheProfile("auth logout", []runtime.ArgSpec{{Name: "all"}}))
}

// TestTheCutOfALeftOutRemedyKeepsTheValueOfAFlagTheCLIKnows asserts that the
// command tree sets the check that tells a flag that takes a value from one that
// does not: after a kept auth login remedy that ends in --credential-store with
// an unquoted value, or in --no-verify, and is followed by prose with no
// separator and another remedy, the cut keeps the value of the first and stops
// before the next word of the second.
func TestTheCutOfALeftOutRemedyKeepsTheValueOfAFlagTheCLIKnows(t *testing.T) {
	mustBuildRoot(t)
	const note, dir = "the note", " --config 'd'"
	plain := clierr.NewCommand("access clusters").String()
	withValue := clierr.NewCommand("auth login").Arg("e").FlagText(" --credential-store file").String()
	assert.Equal(t, "keep with: rancher --config 'd' auth login 'e' --credential-store file; "+note,
		clierr.ExpandRemediesLeavingProfile("keep with: "+withValue+" or run: "+plain, dir, note))
	withFlag := clierr.NewCommand("auth login").Arg("e").Flag("--no-verify").String()
	assert.Equal(t, "keep with: rancher --config 'd' auth login 'e' --no-verify; "+note,
		clierr.ExpandRemediesLeavingProfile("keep with: "+withFlag+" or run: "+plain, dir, note))
}

// flagNamesWithBothKinds is the flag names and aliases that are boolean for a
// global flag or a command and take a value for another, over the global flags
// and the flags of cmds.
func flagNamesWithBothKinds(cmds []runtime.Command) []string {
	leaves := make(map[string]runtime.Descriptor, len(cmds))
	for _, cmd := range cmds {
		d := cmd.Describe()
		leaves[d.Name] = d
	}
	kinds := map[string][2]bool{}
	eachFlag(leaves, nil, func(f runtime.ArgSpec) {
		kind := 1
		if f.Type == "bool" {
			kind = 0
		}
		for _, name := range append([]string{f.Name}, f.Aliases...) {
			seen := kinds[name]
			seen[kind] = true
			kinds[name] = seen
		}
	})
	var both []string
	for name, seen := range kinds {
		if seen[0] && seen[1] {
			both = append(both, name)
		}
	}
	slices.Sort(both)
	return both
}

// TestNoFlagNameIsBooleanOnOneCommandAndTakesAValueOnAnother asserts that no
// flag name or alias of the global flags and the registered commands is boolean
// on one and takes a value on another, which the check that keeps the value
// word of a flag in a cut remedy relies on.
func TestNoFlagNameIsBooleanOnOneCommandAndTakesAValueOnAnother(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	assert.Empty(t, flagNamesWithBothKinds(wr.reg.Commands()))
}

// scratchFlagCommand is a command with one flag called mixed of the given type.
type scratchFlagCommand struct{ name, flagType string }

func (c scratchFlagCommand) Describe() runtime.Descriptor {
	return runtime.Descriptor{Name: c.name, Flags: []runtime.ArgSpec{{Name: "mixed", Type: c.flagType, Aliases: []string{"m"}}}}
}

// TestAFlagNameThatIsBooleanAndTakesAValueIsFound asserts that
// flagNamesWithBothKinds reports a name, and its alias, that two commands
// declare with a boolean and with a string type, that it reports nothing when
// they agree, and that a command flag that takes a value and has the name of a
// boolean global flag is found.
func TestAFlagNameThatIsBooleanAndTakesAValueIsFound(t *testing.T) {
	t.Parallel()
	mixed := []runtime.Command{scratchFlagCommand{"a one", "bool"}, scratchFlagCommand{"a two", "string"}}
	assert.Equal(t, []string{"m", "mixed"}, flagNamesWithBothKinds(mixed))
	assert.Empty(t, flagNamesWithBothKinds([]runtime.Command{scratchFlagCommand{"a one", "bool"}, scratchFlagCommand{"a two", "bool"}}))
	assert.Equal(t, []string{"apply"}, flagNamesWithBothKinds([]runtime.Command{scratchApplyCommand{}}),
		"a command flag that takes a value, named like the boolean global flag --apply")
}

// scratchApplyCommand has a flag called apply that takes a value.
type scratchApplyCommand struct{}

func (scratchApplyCommand) Describe() runtime.Descriptor {
	return runtime.Descriptor{Name: "a three", Flags: []runtime.ArgSpec{{Name: "apply", Type: "string"}}}
}
