package cli

import (
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/runtime"
)

// commandAcceptsGlobalFlag reports whether the command, or a command group,
// accepts the global flag name (its long name without the dashes). The
// schema manifest's appliesTo for the flag decides, with the command type
// and, for --project, whether the command takes it. A command group accepts
// a flag when any command under it does, hidden commands included. Only the
// root accepts --version. The help flag, which the manifest does not list,
// is accepted everywhere, and a command with no descriptor accepts every flag:
// a command that cannot be classified loses nothing from its offer.
func commandAcceptsGlobalFlag(cmd *Command, name string) bool {
	if name == "version" {
		return cmd == cmd.Root()
	}
	i := slices.IndexFunc(runtime.GlobalFlags(), func(gf runtime.GlobalFlag) bool {
		_, long, found := strings.CutLast(gf.Name, "--")
		return found && long == name
	})
	if i < 0 {
		return true
	}
	return commandAcceptsAppliesTo(cmd, runtime.GlobalFlags()[i].AppliesTo)
}

func commandAcceptsAppliesTo(cmd *Command, appliesTo string) bool {
	if len(cmd.Commands) > 0 {
		return slices.ContainsFunc(cmd.Commands, func(sub *Command) bool {
			return commandAcceptsAppliesTo(sub, appliesTo)
		})
	}
	d, ok := commandDescriptor(cmd)
	if !ok {
		return true
	}
	return appliesToAccepts(appliesTo, d.CommandType, runtime.TakesProject(d), d.Shape)
}

// appliesToAccepts reports whether a command of type t accepts a global flag
// with the manifest's appliesTo value: "mutating" is the mutating commands,
// "server" the commands that read or change server resources (the pipeline
// refuses the flag on local commands), "declared" the commands that take the
// flag themselves, "notPlugin" every command but the exec plugin commands
// (the ones of shape ShapeExecJSON) and "all" every command. A value it does
// not know is accepted.
func appliesToAccepts(appliesTo string, t runtime.CommandType, takesProject bool, shape runtime.OutputShape) bool {
	switch appliesTo {
	case "mutating":
		return t == runtime.Mutating
	case "server":
		return t == runtime.ReadOnly || t == runtime.Mutating
	case "declared":
		return takesProject
	case "notPlugin":
		return shape != runtime.ShapeExecJSON
	}
	return true
}
