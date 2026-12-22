package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/register"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/token"
)

type deleteProfileCmd struct {
	dir string
	// delete is the login-token delete, injectable for tests; defaults to
	// config.DeleteLoginToken, which deletes it from every backend.
	delete func(ctx context.Context, dir string, ref config.ServerRef, policy string) (from, notices []string, err error)
}

// NewDeleteProfile builds `auth delete-profile <name>` (local): removes a
// profile or a kubectl login (clearing the default profile when the default
// is that profile) after deleting its stored credentials and revoking on the
// server the tokens among them the CLI created and can prove it created.
func NewDeleteProfile(dir string) runtime.Command {
	return &deleteProfileCmd{dir: dir, delete: config.DeleteLoginToken}
}

// deleteProfileCommand is the command that removes the profile or kubectl
// login name.
func deleteProfileCommand(name string) clierr.Command {
	return clierr.NewCommand(config.DeleteProfileWords).Arg(name)
}

func (deleteProfileCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth delete-profile",
		Usage: "Delete a profile or kubectl login and its stored credentials",
		Desc: "Deletes the stored login token of a profile or a kubectl login in every backend and the exec-credential cache records made " +
			"from its login, revokes on the server the ones of those tokens that the CLI created and recorded, as auth " +
			"logout does, then removes the profile or kubectl login and clears the default profile when it was the default. A profile's server " +
			"CA goes with the last profile at that server; a kubectl login's own CA goes with it. data.revoked and data.notRevoked " +
			"report each token; a token left on the removed profile or kubectl login has retry manual, with the commands that read it and preview its delete in recovery and the sentence that says when to run the delete in afterRecovery. " +
			"A token the command could not revoke because the server's certificate failed verification is listed with code " +
			"TLS_TRUST and the certificate's details. data.remainingPluginLogins lists the kubectl logins left at the server whose URL can be used, " +
			"each with its name and userId; data.leftCache lists the cached kubectl credentials at the server that belong to no " +
			"profile or kubectl login, as auth logout does. Refuses with CONFLICT, keeping it, when a login touched it while the command ran. Exits 0 " +
			"when every local delete succeeds, whatever response the server gives. Ctrl-C or a termination signal ends the " +
			"command with INTERRUPTED (exit 130) when it stops the local delete or leaves a token unreached. Both lists are in " +
			"the error's details. The profile or kubectl login stays; run the command again to remove it. A signal after the local delete that " +
			"leaves no token unreached does not stop it. --profile, when typed, must name the argument; " +
			"RANCHER_CLI_PROFILE is ignored. Fails with NOT_FOUND, and creates nothing, when the config directory does not exist.",
		CommandType:       runtime.Local,
		RequiresConfigDir: true,
		ServerAccess:      runtime.ServerAccessWrite,
		Args:              []runtime.ArgSpec{{Name: "name", Type: "string", Required: true, Desc: "profile or kubectl login `name`"}},
		Examples:          []string{"rancher auth delete-profile prod"},
		Shape:             runtime.ShapeText,
		// The text still has certificate text with its hidden characters
		// removed: no filter note until that text is shown with escapes.
		NoFilterNote: true,
	}
}

// Execute's ordering is safety-critical. The input is checked before the
// directory is read. After the not-found check, and before any write, revoke
// or delete, the entry's identity record and credentials.yaml are checked:
// a record or file of another version belongs to another build, which still
// uses the credential. The directory's unfinished store change goes next,
// before any write: a change record that cannot be read refuses with the
// config untouched and nothing deleted. The local delete
// (token.DeleteAndRecord) writes first - the binding advance, the pause, the
// stamp and a record of every token it may revoke - and deletes after; a
// delete failure aborts with the entry in place, its login and stamp
// restored unless the login token was already gone from the store. The
// revokes run outside the lock. Only then does the last span remove the
// entry - and only if it still carries the stamp, which every login
// clears: a login in between makes it refuse rather than delete a credential
// it never saw. A delete failure must never leave a live token behind a
// removed entry; the benign failure direction is credentials gone and the
// entry still configured, never the reverse. A profile and a kubectl login
// are removed through the same steps.
func (d deleteProfileCmd) Execute(cmdCtx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	name := in.Args()[0]
	kind := config.EntryKind(name)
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
		srv, ok = cfg.LookupEntry(name)
		if !ok {
			return clierr.New(clierr.CodeNotFound, "no profile or kubectl login named "+clierr.ShellQuote(name)).
				WithCandidatesCut(register.ServerCandidates(cfg), clierr.CandidateLimit)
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
			// The entry has no login. Running the command again, as the message
			// below says, removes it, and its records are reported as that run
			// will report them.
			del.RemoveEntry(name)
		}
		failure := failureDetails(del)
		notices = append(notices, del.Warnings()...)
		if cancelled {
			// Records may already be written and tokens deleted: the bare
			// cancellation would carry neither list.
			return runtime.Result{}, clierr.New(clierr.CodeInterrupted, clierr.Text(fmt.Sprintf(
				"stopped while deleting the credentials of %s; the %s is left in place",
				clierr.ShellQuote(name), kind), clierr.Lead("; run it again to finish: "), deleteProfileCommand(name))).
				WithDetails(failure).
				WithWarnings(notices...)
		}
		return runtime.Result{}, clierr.Wrap(localErr,
			fmt.Sprintf("failed to delete the credentials of %s: %v; the %s is kept, its exec-credential cache writes stay paused, and it is logged out when its login token was deleted", clierr.ShellQuote(name), localErr, kind)).
			WithDetails(failure).
			WithWarnings(notices...)
	}

	if del.Cancelled() {
		// The entry stays with no login - the local delete completed - and
		// the rerun the message names removes it: its records are reported as
		// that rerun will report them.
		del.RemoveEntry(name)
		failure := failureDetails(del)
		notices = append(notices, del.Warnings()...)
		return runtime.Result{}, clierr.New(clierr.CodeInterrupted, clierr.Text(fmt.Sprintf(
			"stopped before every token was revoked; the credentials are deleted and the %s is left in place", kind),
			clierr.Lead("; run it again to remove it: "), deleteProfileCommand(name))).
			WithDetails(failure).
			WithWarnings(notices...)
	}

	// A signal after the first span that left no token unsent does not stop
	// the command: the entry is still removed, in a span the first signal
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
	failure := failureDetails(del)
	notices = append(notices, del.Warnings()...)
	if ferr != nil {
		return runtime.Result{}, clierr.WrapUnlessCanceled(ferr, func(err error) error {
			return clierr.Wrap(err, err.Error()).
				WithDetails(failure).
				WithWarnings(notices...)
		})
	}

	deletedFrom := slices.Clone(del.DeletedFrom[name])
	slices.Sort(deletedFrom)
	deletedCache := del.DeletedCache
	leftCache := leftCacheOf(del)
	remaining := remainingPluginLogins(final, srv.URL)
	data := map[string]any{
		"url":                   config.DisplayServerURL(srv.URL),
		"deletedFrom":           map[string][]string{"backend": deletedFrom},
		"deletedCache":          deletedCache,
		"leftCache":             leftCache,
		"defaultProfileCleared": defaultCleared,
		"remainingPluginLogins": remaining,
		"revoked":               rep.Revoked,
		"notRevoked":            rep.NotRevoked,
	}
	if config.IsExecLoginEntryName(name) {
		data["pluginLogin"] = name
	} else {
		data["profile"] = name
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
	if line := onlyPluginLoginLine(final, srv.URL, name, remaining); line != "" {
		lines = append(lines, line)
	}
	if left := leftCacheLine(leftCache, []string{name}, map[string]string{name: config.DisplayServerURL(srv.URL)}); left != "" {
		lines = append(lines, strings.TrimSuffix(left, "\n"))
	}
	tr := runtime.TextLines(kind+" "+name+" deleted", lines...)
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

// removeProfile is the command's last span: the entry goes only while it
// still carries a LoggedOutAt stamp - any stamp, a concurrent logout's
// included - since every login clears it; the binding id is not compared. An
// entry already gone (a concurrent delete-profile of the same name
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
		s, ok := cfg.LookupEntry(name)
		switch {
		case !ok:
			removed = true
			return nil
		case s.LoggedOutAt == "":
			return clierr.New(clierr.CodeConflict, clierr.Text(
				"the "+config.EntryLabel(name)+" changed since this command started (a login)",
				clierr.Lead("; run it again: "), deleteProfileCommand(name)))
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
// completes every profile and kubectl login name.
func (deleteProfileCmd) CompleteArgs(_ context.Context, view runtime.ConfigView, _ []string) []string {
	return view.ServerNames()
}

// remainingPluginLogin is one kubectl login left at the removed entry's
// server: its name and the user it records, null when it records none.
type remainingPluginLogin struct {
	Name   string  `json:"name"`
	UserID *string `json:"userId"`
}

// remainingPluginLogins lists the kubectl logins left at the server in cfg,
// the config after the last write, sorted by name. An entry whose URL cannot
// be used is left out: the exec plugin never reads it, and no call gets a
// credential from it. The list is never nil.
func remainingPluginLogins(cfg *config.Config, serverURL string) []remainingPluginLogin {
	out := []remainingPluginLogin{}
	if cfg == nil {
		return out
	}
	for _, n := range cfg.PluginLoginEntries(serverURL) {
		s := cfg.Entry(n)
		if config.CheckServerURL(s.URL) != nil {
			continue
		}
		login := remainingPluginLogin{Name: n}
		if id := s.User.ID; id != "" && config.RecordableServerText(id) {
			login.UserID = &id
		}
		out = append(out, login)
	}
	return out
}

// onlyPluginLoginLine says which kubectl login a call at the server of a
// removed kubectl login reads now, when the text can say so exactly: token
// reuse is on, the removed entry's URL can be used, and every kubectl login
// left at the server has a URL that can be used; remaining is then all of
// them. It is empty for a removed profile, with token reuse off, with several
// left, and with one left whose URL cannot be used.
func onlyPluginLoginLine(cfg *config.Config, serverURL, removed string, remaining []remainingPluginLogin) string {
	if cfg == nil || !config.IsExecLoginEntryName(removed) || !cfg.TokenReuse || config.CheckServerURL(serverURL) != nil {
		return ""
	}
	if len(cfg.PluginLoginEntries(serverURL)) != len(remaining) {
		return ""
	}
	shown := config.DisplayServerURL(serverURL)
	switch len(remaining) {
	case 0:
		return "no kubectl login is left at " + shown
	case 1:
		who := ""
		if id := remaining[0].UserID; id != nil {
			who = " (user " + clierr.ShellQuote(clierr.IDText(*id)) + ")"
		}
		return "kubectl login " + clierr.ShellQuote(remaining[0].Name) + who + " is now the only one at " + shown +
			"; a kubectl call there that picks no profile and gives no user uses it"
	}
	return ""
}

// DeleteProfileFailure is the details of an auth delete-profile that stops
// before it removes the entry: what the server did with each token, and the
// cached kubectl credentials at the server that belong to no profile or
// kubectl login.
type DeleteProfileFailure struct {
	Revoked    []token.RevokedToken    `json:"revoked"`
	NotRevoked []token.NotRevokedToken `json:"notRevoked"`
	LeftCache  []string                `json:"leftCache,omitempty"`
}

// failureDetails is the details of a stop after the local delete began.
func failureDetails(del *token.Deletion) DeleteProfileFailure {
	rep := del.Report()
	return DeleteProfileFailure{Revoked: rep.Revoked, NotRevoked: rep.NotRevoked, LeftCache: del.LeftCache}
}

// TextDetails lists each token that may still be live, then the cached
// kubectl credentials left.
func (p DeleteProfileFailure) TextDetails() []clierr.DetailLine {
	lines := token.RevocationReport{Revoked: p.Revoked, NotRevoked: p.NotRevoked}.TextDetails()
	if len(p.LeftCache) > 0 {
		lines = append(lines, clierr.Line(clierr.ListParts("cached kubectl credentials left: ", p.LeftCache)...))
	}
	return lines
}

// MapText maps the text of each token that may still be live: its error
// message and its recovery commands.
func (p DeleteProfileFailure) MapText(f func(string) string) clierr.TextDetails {
	p.NotRevoked = token.MapLiveTokens(p.NotRevoked, f, f)
	return p
}

// MapCommands maps the recovery commands of each token that may still be
// live, which a renderer that can offer no command empties.
func (p DeleteProfileFailure) MapCommands(f func(string) string) clierr.TextDetails {
	p.NotRevoked = token.MapLiveTokens(p.NotRevoked, nil, f)
	return p
}
