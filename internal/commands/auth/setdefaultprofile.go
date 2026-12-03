package auth

import (
	"context"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

type setDefaultProfileCmd struct {
	dir string
	// selection is the profile the run named; it never acts on its own.
	selection config.Selection
}

// NewSetDefaultProfile builds `auth set-default-profile` (local).
func NewSetDefaultProfile(dir string) runtime.Command {
	return NewSetDefaultProfileFor(dir, config.Selection{})
}

// NewSetDefaultProfileFor is NewSetDefaultProfile for a run that may name a
// profile.
func NewSetDefaultProfileFor(dir string, sel config.Selection) runtime.Command {
	return &setDefaultProfileCmd{dir: dir, selection: sel}
}

func (setDefaultProfileCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth set-default-profile",
		Usage: "Set the default profile (the profile used when a run names none)",
		Desc: "Makes the profile the default for every run that names none with --profile or RANCHER_CLI_PROFILE. " +
			"--clear removes the default. --profile and RANCHER_CLI_PROFILE " +
			"override it for one run. It changes the default for every process on the config directory.",
		CommandType: runtime.Local,
		// Required:false - a missing name is handled here with an AMBIGUOUS_SELECTION
		// candidate list (profile names), richer than the generic validateInput error.
		Args:     []runtime.ArgSpec{{Name: "name", Type: "string", Desc: "profile `name`"}},
		Flags:    []runtime.ArgSpec{{Name: "clear", Type: "bool", Desc: "remove the default profile"}},
		Examples: []string{"rancher auth set-default-profile prod", "rancher auth set-default-profile --clear"},
		Shape:    runtime.ShapeText,
	}
}

func profileCandidates(cfg *config.Config) []clierr.Candidate {
	names := cfg.ProfileNames()
	out := make([]clierr.Candidate, 0, len(names))
	for _, n := range names {
		out = append(out, clierr.Candidate{ID: n, Name: n})
	}
	return out
}

func (c setDefaultProfileCmd) Execute(cmdCtx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	clear := in.Bool("clear")
	name := ""
	if a := in.Args(); len(a) > 0 {
		name = a[0]
	}
	if name != "" && clear {
		return runtime.Result{}, clierr.New(clierr.CodeValidation, "pass a profile name or --clear, not both")
	}
	if sel := c.selection; sel.Source == config.SelectedByFlag {
		switch {
		case clear:
			return runtime.Result{}, clierr.New(clierr.CodeValidation, "--profile conflicts with --clear; remove one of them")
		case name != "" && name != sel.Name:
			return runtime.Result{}, clierr.New(clierr.CodeValidation,
				"--profile "+clierr.ShellQuote(sel.Name)+" conflicts with the name argument "+clierr.ShellQuote(name)+"; remove one of them")
		}
	}
	if err := config.WithLock(cmdCtx, c.dir, func() error {
		cfg, err := config.Load(config.FilePath(c.dir))
		if err != nil {
			return err
		}
		switch {
		case clear:
			cfg.DefaultProfile = ""
		case name == "":
			return clierr.New(clierr.CodeAmbiguousSelection, "profile name required").
				WithCandidatesCut(profileCandidates(cfg), clierr.CandidateLimit)
		case !cfg.HasProfile(name):
			return clierr.New(clierr.CodeNotFound, "profile not found: "+name).
				WithCandidatesCut(profileCandidates(cfg), clierr.CandidateLimit)
		default:
			cfg.DefaultProfile = name
		}
		return cfg.Write()
	}); err != nil {
		return runtime.Result{}, err
	}
	text := "default profile set to " + name + "\n"
	if clear {
		text = "default profile cleared\n"
	}
	return runtime.Result{Kind: "DefaultProfileSet", Data: map[string]string{"defaultProfile": name}, Text: text}, nil
}

// CompleteArgs implements runtime.ShellCompleter: `auth set-default-profile
// <TAB>` completes the profile names from the already-loaded config snapshot,
// without the exec plugin's own login entries.
func (setDefaultProfileCmd) CompleteArgs(_ context.Context, view runtime.ConfigView, _ []string) []string {
	return profileNamesOf(view)
}

// profileNamesOf is the profile names of the loaded config snapshot, without
// the exec plugin's own login entries.
func profileNamesOf(view runtime.ConfigView) []string {
	var out []string
	for _, n := range view.ServerNames() {
		if !config.IsExecLoginEntryName(n) {
			out = append(out, n)
		}
	}
	return out
}
