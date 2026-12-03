package auth

import (
	"context"
	"fmt"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/register"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

type setServerCACmd struct {
	dir string
	// selection is the profile the run named; the argument always wins.
	selection    config.Selection
	tlsPreflight register.TLSPreflightFunc
}

// NewSetServerCA builds `auth set-server-ca <name> --cacert <file> |
// --clear-cacert` (local).
func NewSetServerCA(dir string) runtime.Command {
	return NewSetServerCAFor(dir, config.Selection{})
}

// NewSetServerCAFor is NewSetServerCA for a run that may name a profile.
func NewSetServerCAFor(dir string, sel config.Selection) runtime.Command {
	return &setServerCACmd{dir: dir, selection: sel, tlsPreflight: register.TLSPreflight}
}

func (setServerCACmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth set-server-ca",
		Usage: "Set the CA of a profile's server; every profile at that server uses it",
		Desc: "Writes the CA of every profile at the profile's server in one write, and lists each profile whose " +
			"CA changed. --cacert takes a file or the PEM text itself; --clear-cacert returns the profiles to the " +
			"system roots. The server is checked with the new CA first; a certificate that fails is TLS_TRUST and " +
			"nothing is written, and a server that cannot be reached is a warning. The CA saved before need not be " +
			"readable. Stored logins and cached kubectl credentials are kept. A kubectl login keeps its own CA. " +
			"--profile, when typed, must name the argument; RANCHER_CLI_PROFILE is ignored.",
		CommandType:  runtime.Local,
		ServerAccess: runtime.ServerAccessRead,
		SecretInput:  true,
		Args:         []runtime.ArgSpec{{Name: "name", Type: "string", Required: true, Desc: "a profile at the server"}},
		Flags: []runtime.ArgSpec{
			{Name: "cacert", Type: "string", Desc: "PEM CA bundle, a `path` or the PEM text itself"},
			{Name: "clear-cacert", Type: "bool", Desc: "return the profiles at the server to the system roots"},
		},
		Examples: []string{
			"rancher auth set-server-ca prod --cacert /etc/rancher/ca.pem",
			"rancher auth set-server-ca prod --clear-cacert",
		},
		Shape: runtime.ShapeText,
		// A TLS_TRUST refusal still has certificate text with its hidden
		// characters removed: no filter note until that text is shown with
		// escapes.
		NoFilterNote: true,
	}
}

// Execute checks the input before it reads the directory, then checks the
// server with the new CA outside the lock, and writes under the lock only if
// the profile is still at the server the check used and the CA still holds
// the bytes it used. The saved CA is never read.
func (c setServerCACmd) Execute(ctx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	name := in.Args()[0]
	cacert := in.String("cacert")
	clearCA := in.Bool("clear-cacert")
	// The argument wins over RANCHER_CLI_PROFILE with no warning; a typed
	// --profile is refused unless it names the argument.
	if sel := c.selection; sel.Source == config.SelectedByFlag && sel.Name != name {
		return runtime.Result{}, clierr.New(clierr.CodeValidation,
			"--profile "+clierr.ShellQuote(sel.Name)+" conflicts with the profile argument "+clierr.ShellQuote(name)+"; remove one of them")
	}
	switch {
	case cacert != "" && clearCA:
		return runtime.Result{}, clierr.New(clierr.CodeValidation, "--cacert and --clear-cacert are mutually exclusive")
	case cacert == "" && !clearCA:
		return runtime.Result{}, clierr.New(clierr.CodeValidation,
			clierr.Text("pass the CA with --cacert, or --clear-cacert for the system roots",
				clierr.Lead(": "), clierr.NewCommand(config.SetServerCAWords).Arg(name).FlagText(config.CAFileFlag),
				"; "+config.CAFileMeaning))
	}
	if config.IsExecLoginEntryName(name) {
		return runtime.Result{}, clierr.New(clierr.CodeValidation, fmt.Sprintf(
			"%s is a kubectl login, which keeps the CA it was created with; name a profile at its server instead",
			clierr.ShellQuote(name)))
	}

	cfg, err := config.Load(config.FilePath(c.dir))
	if err != nil {
		return runtime.Result{}, err
	}
	p, ok := cfg.Profiles[name]
	if !ok {
		return runtime.Result{}, clierr.New(clierr.CodeNotFound, "no profile named "+clierr.ShellQuote(name)).
			WithCandidatesCut(profileCandidates(cfg), clierr.CandidateLimit)
	}
	canonical, err := register.CanonicalizeServerURL(p.URL, name)
	if err != nil {
		return runtime.Result{}, err
	}
	probe, err := register.Prepare(ctx, c.tlsPreflight, canonical, cacert)
	if err != nil {
		return runtime.Result{}, err
	}

	var changed []string
	if err := config.WithLock(ctx, c.dir, func() error {
		cfg, err := config.Load(config.FilePath(c.dir))
		if err != nil {
			return err
		}
		again, meaning := setServerCACommand(name, cacert)
		if now, ok := cfg.Profiles[name]; !ok || now.URL != p.URL {
			return clierr.New(clierr.CodeConflict, clierr.Text(fmt.Sprintf(
				"the profile %s changed while the command ran; nothing was written", clierr.ShellQuote(name)),
				clierr.Lead("; run it again: "), again, meaning))
		}
		if same, rerr := register.RecheckCA(probe); !same {
			text := "the CA changed while the command ran"
			if rerr != nil {
				text += " (" + config.CAFileProblem(rerr) + ")"
			}
			return clierr.New(clierr.CodeConflict, clierr.Text(text+"; nothing was written",
				clierr.Lead("; run it again: "), again, meaning))
		}
		changed = cfg.SetEntryTrust(name, config.ServerTrust{CA: probe.CASelector})
		if len(changed) == 0 {
			return nil
		}
		return cfg.Write()
	}); err != nil {
		return runtime.Result{}, err
	}

	if changed == nil {
		changed = []string{}
	}
	res := runtime.Result{Kind: "ServerCASet", Data: map[string]any{
		"profile": name, "url": config.DisplayServerURL(p.URL), "ca": register.CAPresence(probe.CASelector),
		"changed": changed,
	}}
	if probe.VersionWarning != "" {
		res.Warnings = append(res.Warnings, probe.VersionWarning)
	}
	head := "the CA of " + config.DisplayServerURL(p.URL) + " is unchanged"
	var lines []string
	if len(changed) > 0 {
		head = "the CA of " + config.DisplayServerURL(p.URL) + " is set"
		if probe.CASelector == "" {
			head = "the CA of " + config.DisplayServerURL(p.URL) + " is cleared; the system roots are used"
		}
		lines = append(lines, "profiles whose CA changed: "+strings.Join(changed, ", "))
	}
	tr := runtime.TextLines(head, lines...)
	res.Text, res.StyledText = tr.Text, tr.StyledText
	return res, nil
}

// setServerCACommand is the command that runs this one again, with the CA
// file or with --clear-cacert, and the text that follows it: what the <file>
// of the CA file stands for.
func setServerCACommand(name, cacert string) (clierr.Command, string) {
	cmd := clierr.NewCommand(config.SetServerCAWords).Arg(name)
	if cacert == "" {
		return cmd.Flag("--clear-cacert"), ""
	}
	return cmd.FlagText(config.CAFileFlag), "; " + config.CAFileMeaning
}

// CompleteArgs implements runtime.ShellCompleter: `auth set-server-ca <TAB>`
// completes the profile names, without the kubectl logins.
func (setServerCACmd) CompleteArgs(_ context.Context, view runtime.ConfigView, _ []string) []string {
	return profileNamesOf(view)
}
