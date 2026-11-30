package cli

import (
	"fmt"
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
	// profileChecked: the run acts with a profile; a name that no server
	// entry has is an error before the command runs.
	profileChecked
	// profileSelfChecked: the command takes the selection itself and reports
	// a name that no server entry has in its own way (auth login creates it with
	// --url; auth logout, auth status and auth set-default-profile read
	// the entry).
	profileSelfChecked
	// profileWarned: the command opens the directory but uses no profile; a
	// name that no server entry has adds one warning and the run goes on.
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
	"auth logout":              "names the entry to log out of by argument, --all or the selection",
	"auth status":              "reads the entry of the selection and reports an unknown name as the error of a profile",
	"auth set-default-profile": "takes the profile to set as its argument or --clear; a typed --profile must equal the argument and the environment variable is ignored",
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

// profileUsageError is the refusal of a --profile the command cannot take: a
// typed --profile on an exec plugin command, a typed empty one anywhere else.
// It runs before any directory is read.
func profileUsageError(d runtime.Descriptor, in *Input) *clierr.Error {
	if !in.IsSet("profile") {
		return nil
	}
	if profileClassOf(d) == profileRefused {
		cmd := clierr.DirectoryFree(d.Name + " --help")
		return clierr.New(clierr.CodeValidation, d.Name+": --profile does not apply; the exec plugin uses the server entry its kubeconfig names").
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
	sel config.Selection
	// remedyProfile is the name every remedy of the run carries: the
	// selection when it names an entry.
	remedyProfile string
	notices       runtime.NoticeSource
	err           error
}

// buildProfileRun builds the selection of a run of the command d (never an
// exec plugin command) and checks it against cfg, the config the run loaded,
// as the class of d says. cfg is nil when no config is at hand: the command's
// own resolution reports what it finds.
func buildProfileRun(d runtime.Descriptor, in *Input, cfg *config.Config) profileRun {
	sel, _ := config.NewSelection(in.String("profile"), in.IsSet("profile"))
	run := profileRun{sel: sel}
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
