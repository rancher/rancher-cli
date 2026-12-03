package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/token"
)

type deleteProfileCmd struct {
	dir string
	// selection is the profile the run named; the argument always wins.
	selection config.Selection
	// delete is the login-token delete, injectable for tests; defaults to
	// config.DeleteLoginToken, which deletes it from every backend.
	delete func(ctx context.Context, dir string, ref config.ServerRef, policy string) (from, notices []string, err error)
}

// NewDeleteProfile builds `auth delete-profile <name>` (local): removes a
// profile (clearing the default when it names it) after deleting its stored
// credentials and revoking on the server the tokens among them the CLI
// created and can prove it created.
func NewDeleteProfile(dir string) runtime.Command {
	return NewDeleteProfileFor(dir, config.Selection{})
}

// NewDeleteProfileFor is NewDeleteProfile for a run that may name a profile.
func NewDeleteProfileFor(dir string, sel config.Selection) runtime.Command {
	return &deleteProfileCmd{dir: dir, selection: sel, delete: config.DeleteLoginToken}
}

// deleteProfileCommand is the command that removes the profile name.
func deleteProfileCommand(name string) clierr.Command {
	return clierr.NewCommand(config.DeleteProfileWords).Arg(name)
}

func (deleteProfileCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth delete-profile",
		Usage: "Delete a profile and its stored credentials",
		Desc: "Deletes the profile's stored login token in every backend and the exec-credential cache records made " +
			"from its login, revokes on the server the ones of those tokens that the CLI created and recorded, as auth " +
			"logout does, then removes the profile and clears the default profile when it named the profile. The CA of " +
			"a server goes with the last profile at it. data.revoked and data.notRevoked report each token; a token " +
			"left on the removed profile has retry manual, with the commands that revoke it in recovery. A token the command could " +
			"not revoke because the server's certificate failed verification is listed with code TLS_TRUST and the " +
			"certificate's details. Refuses with CONFLICT, keeping the profile, when a login touched the profile " +
			"while the command ran. Exits 0 when every local delete succeeds, whatever response the server gives. " +
			"Ctrl-C or a termination signal ends the command with INTERRUPTED (exit 130) when it stops the local " +
			"delete or leaves a token unreached. Both lists are in the error's details. The profile stays; run the " +
			"command again to remove it. A signal after the local delete that leaves no token unreached does not " +
			"stop it. It refuses the name of a kubectl login: log that out with `rancher auth logout <name>`, then " +
			"remove `pluginLogins.<name>` with `rancher config edit`. --profile, when typed, must name the argument; RANCHER_CLI_PROFILE is ignored.",
		CommandType:  runtime.Local,
		ServerAccess: runtime.ServerAccessWrite,
		Args:         []runtime.ArgSpec{{Name: "name", Type: "string", Required: true, Desc: "profile `name`"}},
		Examples:     []string{"rancher auth delete-profile prod"},
		Shape:        runtime.ShapeText,
		// The text still has certificate text with its hidden characters
		// removed: no filter note until that text is shown with escapes.
		NoFilterNote: true,
	}
}

// Execute's ordering is safety-critical. The input is checked before the
// directory is read. After the not-found check, and before any write, revoke
// or delete, the profile's identity record and credentials.yaml are checked:
// a record or file of another version belongs to another build, which still
// uses the credential. The directory's unfinished store change goes next,
// before any write: a change record that cannot be read refuses with the
// config untouched and nothing deleted. The local delete
// (token.DeleteAndRecord) writes first - the binding advance, the pause, the
// stamp and a record of every token it may revoke - and deletes after; a
// delete failure aborts with the profile in place, its login and stamp
// restored unless the login token was already gone from the store. The
// revokes run outside the lock. Only then does the last span remove the
// profile - and only if it still carries the stamp, which every login
// clears: a login in between makes it refuse rather than delete a credential
// it never saw. A delete failure must never leave a live token behind a
// removed profile; the benign failure direction is credentials gone and the
// profile still configured, never the reverse.
func (d deleteProfileCmd) Execute(cmdCtx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	name := in.Args()[0]
	// The argument wins over RANCHER_CLI_PROFILE with no warning; a typed
	// --profile is refused unless it names the argument.
	if sel := d.selection; sel.Source == config.SelectedByFlag && sel.Name != name {
		return runtime.Result{}, clierr.New(clierr.CodeValidation,
			"--profile "+clierr.ShellQuote(sel.Name)+" conflicts with the name argument "+clierr.ShellQuote(name)+"; remove one of them")
	}
	if config.IsExecLoginEntryName(name) {
		return runtime.Result{}, clierr.New(clierr.CodeValidation, clierr.Text(
			clierr.ShellQuote(name)+" is a kubectl login, not a profile; remove it",
			clierr.Lead(" with: "), config.PluginLoginRemoval(name)))
	}

	var (
		srv      config.Server
		del      *token.Deletion
		notices  []string
		localErr error
	)
	if err := config.WithLock(cmdCtx, d.dir, func() error {
		cfg, err := config.Load(config.FilePath(d.dir))
		if err != nil {
			return err
		}
		var ok bool
		srv, ok = cfg.Profiles[name]
		if !ok {
			return clierr.New(clierr.CodeNotFound, "no profile named "+clierr.ShellQuote(name)).
				WithCandidatesCut(profileCandidates(cfg), clierr.CandidateLimit)
		}
		if err := config.CheckIdentityRecordVersion(d.dir, name); err != nil {
			return err
		}
		if err := config.CheckCredentialsFileVersion(d.dir, cfg); err != nil {
			return err
		}
		policy, perr := config.EffectivePolicy(cfg.CredentialStore)
		if perr != nil {
			return perr
		}
		prelude, perr := config.PrepareCredentialDelete(cmdCtx, d.dir, cfg)
		if perr != nil {
			return perr
		}
		cache := config.NewFileStore(d.dir)
		del, localErr = token.DeleteAndRecord(cmdCtx, cfg, token.LocalDelete{
			Dir: d.dir, Command: token.DeleteForDeleteProfile, Targets: []string{name}, Cache: cache,
			Rerun: deleteProfileCommand(name),
			DeleteLogin: func(ctx context.Context, ref config.ServerRef) ([]string, []string, error) {
				return d.delete(ctx, d.dir, ref, policy)
			},
		})
		notices = slices.Clone(prelude)
		if ns, ok := cache.(config.NoticeSource); ok {
			notices = append(notices, ns.DrainNotices()...)
		}
		if del == nil {
			return config.WithNotices(localErr, notices)
		}
		notices = append(notices, del.Notices...)
		return nil
	}); err != nil {
		return runtime.Result{}, err
	}

	del.RevokeTokens(cmdCtx)
	notices = append(notices, del.Settle(cmdCtx)...)
	if localErr != nil {
		cancelled := errors.Is(localErr, context.Canceled)
		if cancelled && del.LoginDeleted(name) {
			// The profile holds no login, and the rerun the message below
			// names removes it: its records are reported as that rerun will
			// report them.
			del.RemoveEntry(name)
		}
		rep := del.Report()
		notices = append(notices, del.Warnings()...)
		if cancelled {
			// Records may already be written and tokens deleted: the bare
			// cancellation would carry neither list.
			return runtime.Result{}, clierr.New(clierr.CodeInterrupted, clierr.Text(fmt.Sprintf(
				"stopped while deleting the credentials of %s; the profile is left in place",
				clierr.ShellQuote(name)), clierr.Lead("; run it again to finish: "), deleteProfileCommand(name))).
				WithDetails(rep).
				WithWarnings(notices...)
		}
		return runtime.Result{}, clierr.Wrap(localErr,
			fmt.Sprintf("failed to delete the credentials of %s: %v; the profile is kept, its exec-credential cache writes stay paused, and it is logged out when its login token was deleted", clierr.ShellQuote(name), localErr)).
			WithDetails(rep).
			WithWarnings(notices...)
	}

	if del.Cancelled() {
		// The profile stays with no login - the local delete completed - and
		// the rerun the message names removes it: its records are reported as
		// that rerun will report them.
		del.RemoveEntry(name)
		rep := del.Report()
		notices = append(notices, del.Warnings()...)
		return runtime.Result{}, clierr.New(clierr.CodeInterrupted, clierr.Text(
			"stopped before every token was revoked; the credentials are deleted and the profile is left in place",
			clierr.Lead("; run it again to remove it: "), deleteProfileCommand(name))).
			WithDetails(rep).
			WithWarnings(notices...)
	}

	// A signal after the first span that left no token unsent does not stop
	// the command: the profile is still removed, in a span the first signal
	// does not cancel (bounded by the config lock's wait; a second signal ends
	// the process).
	removed, defaultCleared, final, ferr := d.removeProfile(context.WithoutCancel(cmdCtx), name)
	if final != nil {
		del.Refresh(final)
	}
	if removed {
		del.RemoveEntry(name)
	}
	rep := del.Report()
	notices = append(notices, del.Warnings()...)
	if ferr != nil {
		return runtime.Result{}, clierr.WrapUnlessCanceled(ferr, func(err error) error {
			return clierr.Wrap(err, err.Error()).
				WithDetails(rep).
				WithWarnings(notices...)
		})
	}

	deletedFrom := slices.Clone(del.DeletedFrom[name])
	slices.Sort(deletedFrom)
	deletedCache := del.DeletedCache
	data := map[string]any{
		"profile":               name,
		"url":                   config.DisplayServerURL(srv.URL),
		"deletedFrom":           map[string][]string{"backend": deletedFrom},
		"deletedCache":          deletedCache,
		"defaultProfileCleared": defaultCleared,
		"revoked":               rep.Revoked,
		"notRevoked":            rep.NotRevoked,
	}
	res := runtime.Result{Kind: "DeletedProfile", Data: data, Warnings: notices}
	const defaultClearedLine = "was the default profile - the default is cleared"
	var lines []string
	if defaultCleared {
		lines = append(lines, defaultClearedLine)
	}
	if len(deletedFrom) > 0 {
		lines = append(lines, "credentials removed ("+strings.Join(deletedFrom, ", ")+")")
	}
	if len(deletedCache) > 0 {
		lines = append(lines, cachedCredsRemovedLine(len(deletedCache)))
	}
	lines = append(lines, del.TextLines()...)
	tr := runtime.TextLines("profile "+name+" deleted", lines...)
	if defaultCleared {
		tr = runtime.AccentLine(tr, defaultClearedLine)
	}
	res.Text, res.StyledText = tr.Text, tr.StyledText
	return res, nil
}

// cachedCredsRemovedLine renders the "<n> cached kubectl credentials removed"
// summary line.
func cachedCredsRemovedLine(n int) string {
	return fmt.Sprintf("%d cached kubectl credentials removed", n)
}

// removeProfile is the command's last span: the profile goes only while it
// still carries a LoggedOutAt stamp - any stamp, a concurrent logout's
// included - since every login clears it; the binding id is not compared. A
// profile already gone (a concurrent delete-profile of the same name
// finished first) is a success. Removing it clears the default when it names
// it and resumes the other entries' cache writes where they may. It returns
// the config as it stands on disk when the span ends, nil when the span
// could not load it.
func (d deleteProfileCmd) removeProfile(ctx context.Context, name string) (removed, defaultCleared bool, final *config.Config, err error) {
	err = config.WithLock(ctx, d.dir, func() error {
		cfg, err := config.Load(config.FilePath(d.dir))
		if err != nil {
			return err
		}
		final = cfg
		s, ok := cfg.Profiles[name]
		switch {
		case !ok:
			removed = true
			return nil
		case s.LoggedOutAt == "":
			return clierr.New(clierr.CodeConflict, clierr.Text(fmt.Sprintf(
				"the profile %s changed since this command started (a login)",
				clierr.ShellQuote(name)), clierr.Lead("; run it again: "), deleteProfileCommand(name)))
		}
		cfg.DeleteEntry(name)
		if cfg.DefaultProfile == name {
			cfg.DefaultProfile = ""
			defaultCleared = true
		}
		config.ResumeCacheWrites(d.dir, cfg, name)
		if werr := config.WriteStep("remove", cfg); werr != nil {
			cfg.SetEntry(name, s)
			return werr
		}
		removed = true
		return nil
	})
	return removed, defaultCleared, final, err
}

// CompleteArgs implements runtime.ShellCompleter: `auth delete-profile <TAB>`
// completes the profile names, without the kubectl logins.
func (deleteProfileCmd) CompleteArgs(_ context.Context, view runtime.ConfigView, _ []string) []string {
	return profileNamesOf(view)
}
