package token

import (
	"errors"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// RegenerateSteps is the command that writes the kubeconfig for cluster
// again from entry, the server entry it was written from, with --profile
// naming the entry for that one run. start opens the command: clierr.NewCommand
// for text an invocation prints, or a closure over clierr.FileCommandIn for
// text kept in a file. An empty entry or cluster names the placeholder. The
// command is left out when a value in it cannot be printed.
func RegenerateSteps(start func(clierr.CommandWord) clierr.Command, entry, cluster string) clierr.Sequence {
	kubeconfig := start("kubeconfig")
	if entry == "" {
		kubeconfig = kubeconfig.ProfilePlaceholder("<entry>")
	} else {
		kubeconfig = kubeconfig.Profile(entry)
	}
	if cluster == "" {
		kubeconfig = kubeconfig.FlagText(" --cluster <id>")
	} else {
		kubeconfig = kubeconfig.FlagValue("--cluster", cluster)
	}
	return clierr.NewSequence().Then("", kubeconfig)
}

// withStoreConflictSteps adds to the refusal of a directory whose declared
// store the variable contradicts what to do when the variable comes from
// the exec entry: a kubeconfig written while the directory declared
// nothing records the variable, and the operator cannot unset it there.
// The hint (unset the variable) stays, for the shell's own.
func (t tokenCmd) withStoreConflictSteps(err error, server, name, clusterID string) error {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok || !errors.Is(err, config.ErrCredentialStoreConflict) {
		return err
	}
	cfg, lerr := config.LoadForPlugin(t.dir, t.anchorStamp())
	if config.IsConfigValidationRefusal(lerr) {
		return fromBelow(lerr)
	}
	if lerr != nil {
		cfg = nil
	}
	steps := RegenerateSteps(clierr.NewCommand, entryOfName(cfg, ApplyDefaultScheme(server), name, clusterID, false), clusterID)
	return ce.WithMessage(clierr.Text(ce.Message+"; if the exec block of a kubeconfig sets it, regenerate the kubeconfig with "+config.EnvCredentialStore+" unset",
		clierr.Lead(": "), steps))
}
