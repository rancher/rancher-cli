package cli

import (
	"fmt"
	"slices"
	"sync"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// profileClass says what a command does with --profile.
type profileClass int

const (
	// profileRefused: the exec plugin commands, which never read the
	// selection; --profile is a usage error there.
	profileRefused profileClass = iota
	// profileSilent: the commands that read no config directory; no check and
	// no warning.
	profileSilent
	// profileChecked: the run acts with a profile; a name that no profile
	// has is an error before the command runs.
	profileChecked
	// profileSelfChecked: the command takes the selection itself and reports
	// a name that no profile has in its own way (auth login creates it with
	// --url; auth logout, auth status, auth set-default-profile, auth
	// set-server-ca and auth delete-profile read the entry).
	profileSelfChecked
	// profileWarned: the command opens the directory but uses no profile; a
	// name that no profile has adds one warning and the run goes on.
	profileWarned
)

// profileSilentCommands maps the commands that read no config directory to
// the reason they ignore the selection.
var profileSilentCommands = map[string]string{
	"schema":          "prints the manifest and reads no directory",
	"completion":      "prints a shell script and reads no directory",
	"skill install":   "copies the skill files and reads no config directory",
	"skill status":    "reads the skill files and no config directory",
	"skill uninstall": "removes the skill files and reads no config directory",
}

// profileSelfCheckedCommands maps the commands that check the selection in
// their own code to the reason.
var profileSelfCheckedCommands = map[string]string{
	"auth login":               "creates the profile it is given when --url is typed",
	"auth logout":              "names the profile or kubectl login to log out of by argument, --all or the selection",
	"auth status":              "takes the profile as its optional argument, else the selection, and reports an unknown name as the error of a profile",
	"auth set-default-profile": "takes the profile to set as its argument or --clear; a typed --profile must equal the argument and the environment variable is ignored",
	"auth set-server-ca":       "takes the profile as its argument; a typed --profile must equal the argument and the environment variable is ignored",
	"auth delete-profile":      "takes the profile or kubectl login to delete as its argument; a typed --profile must equal the argument and the environment variable is ignored",
}

// profileClassOf is the class of the command described by d. Every command
// of the manifest has one; the table of commands the test reads is built from
// the same function.
func profileClassOf(d runtime.Descriptor) profileClass {
	if d.Shape == runtime.ShapeExecJSON {
		return profileRefused
	}
	if _, ok := profileSilentCommands[d.Name]; ok {
		return profileSilent
	}
	if _, ok := profileSelfCheckedCommands[d.Name]; ok {
		return profileSelfChecked
	}
	if d.CommandType == runtime.ReadOnly || d.CommandType == runtime.Mutating || d.Name == "kubeconfig" {
		return profileChecked
	}
	return profileWarned
}

// profileUsageError refuses a line the command cannot take: a typed
// --profile on an exec plugin command, an empty --profile anywhere else,
// and an empty or white-space-only profile name argument on a command that takes
// one (the command would read it as no name and act on the selected or
// default profile, or on every profile). It runs before the command takes
// the config lock, reads the config a second time, opens the credential
// store or sends a request.
func profileUsageError(d runtime.Descriptor, in *Input) *clierr.Error {
	// The empty test is the one a typed --profile gets: an empty value or
	// only white space.
	if clierr.TakesProfileName(d.Name) && len(d.Args) > 0 {
		if args := in.Args(); len(args) > 0 {
			if _, blank := config.NewSelection(args[0], true); blank {
				return clierr.New(clierr.CodeValidation, fmt.Sprintf("%s: argument <%s> is empty; pass a profile name", d.Name, d.Args[0].Name)).
					WithHint(clierr.DirectoryFree(d.Name + " --help"))
			}
		}
	}
	if !in.IsSet("profile") {
		return nil
	}
	if profileClassOf(d) == profileRefused {
		cmd := clierr.DirectoryFree(d.Name + " --help")
		return clierr.New(clierr.CodeValidation, d.Name+": --profile does not apply; the exec plugin uses the profile or kubectl login its kubeconfig names").
			WithHint(cmd)
	}
	if _, empty := config.NewSelection(in.String("profile"), true); empty {
		return runtime.EmptyValueError("profile")
	}
	return nil
}

// profileNotices drains one warning once.
type profileNotices struct {
	mu    sync.Mutex
	lines []string
}

func (n *profileNotices) DrainNotices() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.lines
	n.lines = nil
	return out
}

// profileRun is what a run does with its selection once the directory is
// open, from the config the run already loaded (no read of its own).
type profileRun struct {
	// sel is the selection the command reads: the name argument's on a
	// command that takes a profile name and was given one, else --profile
	// or the variable.
	sel config.Selection
	// flagSel is the selection of --profile and the variable, which the
	// client factory resolves for every command, a name argument or not.
	flagSel config.Selection
	// remedyProfile is the name every remedy of the run carries: the
	// selection when it names a profile.
	remedyProfile string
	notices       runtime.NoticeSource
	err           error
	// conflict is set when err is a usage conflict of --profile with the
	// name argument, --all or --clear: no profile resolved.
	conflict bool
}

// buildProfileRun builds the selection of a run of the command d (never an
// exec plugin command) and checks it against cfg, the config the run loaded,
// as the class of d says. cfg is nil when no config is at hand: the command's
// own resolution reports what it finds.
func buildProfileRun(d runtime.Descriptor, in *Input, cfg *config.Config) profileRun {
	sel, _ := config.NewSelection(in.String("profile"), in.IsSet("profile"))
	if clierr.TakesProfileName(d.Name) {
		if run, ok := nameArgumentRun(d, in, cfg, sel); ok {
			return run
		}
	}
	run := profileRun{sel: sel, flagSel: sel}
	if !sel.Selected() || cfg == nil {
		return run
	}
	if cfg.HasProfile(sel.Name) {
		run.remedyProfile = sel.Name
		return run
	}
	switch profileClassOf(d) {
	case profileChecked:
		run.err = cfg.ErrUnknownProfile(sel)
	case profileWarned:
		run.notices = &profileNotices{lines: []string{fmt.Sprintf(
			"no profile named %s (given with %s); this command does not use a profile and ran anyway",
			clierr.ShellQuote(sel.Name), sel.Where())}}
	}
	return run
}

// nameArgumentRun is the run of a command that takes a profile name
// (clierr.TakesProfileName) when the line gives a name argument, or --all
// or --clear: the argument is the profile and the variable is ignored with
// no warning; a typed --profile that is not the argument, whether or not it
// names a profile, or a typed --profile beside --all or --clear, is
// VALIDATION before the command runs. The remedy profile is the argument
// when it is a profile and remedyNamesTheArgument or --profile names it,
// else none; never the variable. ok is false for a line with none of
// them, which takes the selection as every other command does. A line with
// both a name and --all or --clear is the command's own refusal.
func nameArgumentRun(d runtime.Descriptor, in *Input, cfg *config.Config, flagSel config.Selection) (profileRun, bool) {
	name := ""
	if args := in.Args(); len(d.Args) > 0 && len(args) > 0 {
		name = args[0]
	}
	flagTyped := flagSel.Source == config.SelectedByFlag
	for _, f := range []string{"all", "clear"} {
		if !declaresFlag(d, f) || !in.Bool(f) {
			continue
		}
		if name != "" {
			return profileRun{sel: flagSel, flagSel: flagSel}, true
		}
		run := profileRun{sel: flagSel, flagSel: flagSel}
		if flagTyped {
			run.err = clierr.New(clierr.CodeValidation, "--profile conflicts with --"+f+"; remove one of them")
			run.conflict = true
		}
		return run, true
	}
	if name == "" {
		return profileRun{}, false
	}
	if flagTyped && flagSel.Name != name {
		return profileRun{conflict: true, err: clierr.New(clierr.CodeValidation,
			"--profile "+clierr.ShellQuote(flagSel.Name)+" conflicts with the name argument "+clierr.ShellQuote(name)+"; remove one of them")}, true
	}
	sel := config.NewArgumentSelection(name)
	run := profileRun{sel: sel, flagSel: flagSel}
	if cfg != nil && cfg.HasProfile(name) && (flagTyped || remedyNamesTheArgument(d)) {
		run.remedyProfile = name
	}
	return run, true
}

// remedyNamesTheArgument reports whether a remedy of another command, given
// by a run of d with a name argument and no --profile, names the argument's
// profile. auth status checks the profile and leaves it as it was. The other
// commands that take a profile name log in to, log out of, delete or change
// the profile they name, and their remedies of other commands are about
// another server or a profile that is gone or holds no credential: they
// name no profile, as with no name argument.
func remedyNamesTheArgument(d runtime.Descriptor) bool {
	return d.Name == "auth status"
}

// declaresFlag reports whether the command described by d declares the
// boolean flag name.
func declaresFlag(d runtime.Descriptor, name string) bool {
	return slices.ContainsFunc(d.Flags, func(f runtime.ArgSpec) bool { return f.Name == name })
}
