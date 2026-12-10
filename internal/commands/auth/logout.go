package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/register"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output/style"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/token"
)

type logoutCmd struct {
	dir string
	// selection is the profile the run named; zero for none.
	selection config.Selection
	// runDefault is the default profile of the config the run loaded before
	// the command ran, which a logout with no name, --all or selection acts
	// on; nil for a command built without it, which takes the default of its
	// own load.
	runDefault *string
}

// NewLogout builds `auth logout` (local): delete the stored login token
// for a server and the exec-credential cache records its login made, then
// revoke on the server the tokens among them the CLI created and can prove
// it created (token.DeleteAndRecord). Keeps the profiles and kubectl logins;
// `auth delete-token` remains for clearing cache entries outside a logout.
func NewLogout(dir string) runtime.Command {
	return NewLogoutFor(dir, config.Selection{})
}

// NewLogoutFor is NewLogout for a run that may name a profile.
func NewLogoutFor(dir string, sel config.Selection) runtime.Command {
	return &logoutCmd{dir: dir, selection: sel}
}

// NewLogoutForRun is NewLogoutFor for a run whose config named defaultProfile
// as its default profile: a logout with no name, --all or selection acts on
// that profile, whatever the default is when the command takes the lock.
func NewLogoutForRun(dir string, sel config.Selection, defaultProfile string) runtime.Command {
	return &logoutCmd{dir: dir, selection: sel, runDefault: &defaultProfile}
}

func (logoutCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth logout",
		Usage: "Clear stored login credentials for a profile or kubectl login",
		Desc: "Deletes the stored login token of the profile or kubectl login in every backend and the exec-credential cache records " +
			"made from its login, then deletes on the server the tokens among them the CLI created and recorded: " +
			"the login token, its superseded tokens and the cached cluster tokens. Read-only mode set by config " +
			"or the environment does not stop those deletes. data.revoked lists the tokens the server confirmed " +
			"deleted; data.notRevoked lists the " +
			"rest with a reason and a retry: nextLogin (the next login the CLI creates for that profile or kubectl login deletes it), " +
			"manual (recovery has the commands) or none (a pasted token, not the CLI's). A token the command " +
			"could not revoke because the server's certificate failed verification is listed with code TLS_TRUST " +
			"and the certificate's details. Exits 0 when every " +
			"local delete succeeds, whatever response the server gives. Ctrl-C or a termination signal ends the " +
			"command with INTERRUPTED (exit 130) when it stops the local delete or leaves a token unreached. " +
			"Both lists are in the error's details. A signal after the local delete that leaves no token " +
			"unreached does not stop it. " +
			"The exec-credential cache records of the cluster tokens kubectl got by signing in on its own belong to no profile or kubectl login: " +
			"a logout leaves them, and data.leftCache lists the key of each, as `rancher auth " +
			"delete-token` takes it. Fails with NOT_FOUND, and creates nothing, when the config directory does not exist.",
		CommandType:       runtime.Local,
		RequiresConfigDir: true,
		ServerAccess:      runtime.ServerAccessWrite,
		Args:              []runtime.ArgSpec{{Name: "name", Type: "string"}},
		Flags:             []runtime.ArgSpec{{Name: "all", Type: "bool", Desc: "log out of all profiles and kubectl logins"}},
		Examples: []string{
			"rancher auth logout",
			"rancher auth logout prod",
			"rancher auth logout --all",
		},
		Shape: runtime.ShapeText,
		// The text still has certificate text with its hidden characters
		// removed: no filter note until that text is shown with escapes.
		NoFilterNote: true,
	}
}

func (l logoutCmd) Execute(cmdCtx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	all := in.Bool("all")
	name := ""
	if a := in.Args(); len(a) > 0 {
		name = a[0]
	}
	if all && name != "" {
		return runtime.Result{}, clierr.New(clierr.CodeValidation,
			clierr.Text("specify a name or --all, not both",
				clierr.Lead("; log out of one profile or kubectl login with: "), clierr.NewCommand("auth logout").Placeholder("<name>"),
				clierr.Lead("; or of all with: "), clierr.NewCommand("auth logout").Flag("--all")))
	}
	bySelection := name == "" && !all && l.selection.Selected()
	if bySelection {
		name = l.selection.Name
	}

	var (
		targets   []string
		d         *token.Deletion
		notices   []string
		localErr  error
		urlByName = map[string]string{}
	)
	if err := config.WithLock(cmdCtx, l.dir, func() error {
		cfg, err := config.Load(config.FilePath(l.dir))
		if err != nil {
			return err
		}
		if bySelection && !cfg.HasProfile(name) {
			return cfg.ErrUnknownProfile(l.selection)
		}
		targetCfg, err := withRunDefault(cfg, l.runDefault, name == "" && !all)
		if err != nil {
			return err
		}
		targets, err = logoutTargets(l.dir, targetCfg, all, name)
		if err != nil {
			return err
		}
		// A login whose identity record another version of the CLI wrote is
		// refused before any revoke or delete: that build still uses the
		// record and the credential it names. Under --all the listing of
		// every record above refuses the same way.
		if !all {
			for _, s := range targets {
				if err := config.CheckIdentityRecordVersion(l.dir, s); err != nil {
					return err
				}
			}
		}
		// So is a credentials.yaml another version wrote, or one whose version
		// is not an integer, when the store the logout reads is the file
		// store.
		if err := config.CheckCredentialsFileVersion(l.dir, cfg); err != nil {
			return err
		}
		for _, s := range targets {
			urlByName[s] = config.DisplayServerURL(cfg.Entry(s).URL)
		}
		policy, perr := config.EffectivePolicy(cfg.CredentialStore)
		if perr != nil {
			return perr
		}
		// The directory's unfinished store change goes first, after the
		// logout's own validation and before its first write.
		prelude, perr := config.PrepareCredentialDelete(cmdCtx, l.dir, cfg)
		if perr != nil {
			return perr
		}
		d, notices, localErr, err = l.deleteLocally(cmdCtx, cfg, targets, all, policy, slices.Clone(prelude))
		return err
	}); err != nil {
		return runtime.Result{}, err
	}

	// The revokes run outside every lock, from what the delete read.
	d.RevokeTokens(cmdCtx)
	notices = append(notices, d.Settle(cmdCtx)...)
	rep := d.Report()
	notices = append(notices, d.Warnings()...)
	if localErr != nil {
		return runtime.Result{}, l.localFailure(localErr, d, rep, logoutRerun(targets, all), notices)
	}
	if d.Cancelled() {
		return runtime.Result{}, clierr.New(clierr.CodeInterrupted,
			"stopped before every token was revoked; the logout itself completed, and the details list each token").
			WithDetails(LogoutAllPartialFailure{LoggedOut: d.DeletedTargets(), DeletedFrom: d.DeletedFrom, DeletedCache: d.DeletedCache,
				LeftCache: leftCacheOf(d), Revoked: rep.Revoked, NotRevoked: rep.NotRevoked}).
			WithWarnings(notices...)
	}

	slices.Sort(targets)
	deletedCache := d.DeletedCache
	leftCache := leftCacheOf(d)
	text := renderLogoutText(urlByName, d.DeletedFrom, len(deletedCache), d.TextLines())
	text += leftCacheLine(leftCache, targets, urlByName)
	return runtime.Result{Kind: "LogoutResult", Data: map[string]any{
		"loggedOut": targets, "deletedFrom": d.DeletedFrom, "deletedCache": deletedCache, "leftCache": leftCache,
		"revoked": rep.Revoked, "notRevoked": rep.NotRevoked,
	},
		Text:       text,
		StyledText: func(s style.Style) string { return styleLogoutText(text, len(d.DeletedFrom), s) },
		Warnings:   notices,
	}, nil
}

// deleteLocally is the logout's lock span after the prelude: the local
// delete (token.DeleteAndRecord) with every backend's login delete, then
// the last write, which resumes the targets' cache writes, and under --all
// the orphaned-helper sweep. err is a failure before anything was deleted;
// localErr one after, which the revokes still follow.
func (l logoutCmd) deleteLocally(ctx context.Context, cfg *config.Config, targets []string, all bool, policy string, notices []string) (d *token.Deletion, out []string, localErr, err error) {
	cmd := token.DeleteForLogout
	if all {
		cmd = token.DeleteForLogoutAll
	}
	cache := config.NewFileStore(l.dir)
	d, localErr = token.DeleteAndRecord(ctx, cfg, token.LocalDelete{
		Dir: l.dir, Command: cmd, Targets: targets, Cache: cache, Rerun: logoutRerun(targets, all),
		DeleteLogin: func(ctx context.Context, ref config.ServerRef) ([]string, []string, error) {
			return config.DeleteLoginToken(ctx, l.dir, ref, policy)
		},
	})
	if ns, ok := cache.(config.NoticeSource); ok {
		notices = append(notices, ns.DrainNotices()...)
	}
	if d == nil {
		return nil, nil, nil, config.WithNotices(localErr, notices)
	}
	notices = append(notices, d.Notices...)
	if d.LoginErr != nil {
		// The entries whose login delete failed hold their login again,
		// unless the token was gone after the failure; every target's pause
		// stays for the next exec-credential cache miss.
		return d, notices, localErr, nil
	}
	notices = l.writeLast(cfg, targets, notices)
	if all {
		// The sweep runs whatever the cache delete did: it reaches helper
		// credentials whose server name never made it into config.yaml (a
		// crash or failed config write between a successful helper store
		// and cfg.Write), which nothing above can see, and the command's
		// promise is to erase every credential it can still reach. Each
		// deleted record is merged into DeletedFrom under its server name
		// and reported unproven: nothing names its token.
		orphans, sweepErr := config.DeleteOrphanedHelperCredentials(ctx, l.dir)
		for _, e := range orphans {
			d.DeletedFrom[e.Name] = append(d.DeletedFrom[e.Name], "helper:"+e.Helper)
			d.AddUnproven(e.CanonicalURL)
		}
		if sweepErr != nil {
			localErr = &sweepFailure{cache: d.CacheErr, sweep: sweepErr}
		}
	}
	return d, notices, localErr, nil
}

// logoutRerun is the logout that finishes one whose local delete did not
// complete: the same entry, or --all.
func logoutRerun(targets []string, all bool) clierr.Command {
	if all {
		return clierr.NewCommand("auth logout").Flag("--all")
	}
	return clierr.NewCommand("auth logout").Arg(targets...)
}

// sweepFailure is a logout --all whose orphaned-helper sweep failed, with
// the cache delete's own failure when it failed too.
type sweepFailure struct{ cache, sweep error }

func (e *sweepFailure) Error() string { return e.sweep.Error() }

// Unwrap lets errors.Is reach both causes.
func (e *sweepFailure) Unwrap() []error { return []error{e.cache, e.sweep} }

// localFailure shapes a local delete that failed after it began deleting:
// the step that failed, what was already deleted, and both revocation
// lists, and the logout to run again. A signal that stopped a step is
// reported as INTERRUPTED with the same details: records may already be
// written and tokens deleted, and the bare cancellation would carry
// neither list. Every other failure reaches the helpers below, which
// therefore never see a cancellation.
func (l logoutCmd) localFailure(err error, d *token.Deletion, rep token.RevocationReport, rerun clierr.Command, notices []string) error {
	details := LogoutAllPartialFailure{LoggedOut: d.DeletedTargets(), DeletedFrom: d.DeletedFrom, DeletedCache: d.DeletedCache, LeftCache: leftCacheOf(d),
		Revoked: rep.Revoked, NotRevoked: rep.NotRevoked, Rerun: rerun.Field(), rerunLeftOut: !rerun.OK()}
	sweep, swept := errors.AsType[*sweepFailure](err)
	if errors.Is(err, context.Canceled) {
		return clierr.New(clierr.CodeInterrupted,
			"stopped before the logout completed; run it again to finish, and the details list what was logged out and each token").
			WithDetails(details).
			WithWarnings(notices...)
	}
	switch {
	case d.LoginErr != nil:
		return deleteFailure(fmt.Sprintf("failed to log out %q", d.LoginErr.Target), err, details, notices)
	case swept && sweep.cache != nil:
		return deleteBothFailure(sweep.cache, sweep.sweep, details, notices)
	case swept:
		return deleteFailure("failed to delete orphaned helper credentials", sweep.sweep, details, notices)
	}
	return deleteFailure("failed to delete exec-credential cache", d.CacheErr, details, notices)
}

// renderLogoutText is the TTY view of a logout: which servers, which
// credential backends were touched, how many cached exec credentials
// went, and what the server did with each token. Silent success is for
// scripts (exit code + JSON envelope); a person deserves the
// confirmation. It renders every deletedFrom entry, not just the requested
// targets: logout --all's orphaned-helper sweep reports records whose
// server name never made it into config (no URL known) - the text must not
// diverge from the JSON envelope for exactly the crash-recovery case that
// sweep exists to catch. Logout never clears the current-server pointer
// (including --all): the entry survives, credential-less, and the pointer
// keeps naming it.
func renderLogoutText(urlByName map[string]string, deletedFrom map[string][]string, cacheCount int, revocation []string) string {
	names := make([]string, 0, len(deletedFrom))
	for s := range deletedFrom {
		names = append(names, s)
	}
	sort.Strings(names)

	var b strings.Builder
	for _, s := range names {
		if url := urlByName[s]; url != "" {
			fmt.Fprintf(&b, "logged out of %s (%s)\n", s, url)
		} else {
			fmt.Fprintf(&b, "logged out of %s\n", s)
		}
		if from := deletedFrom[s]; len(from) > 0 {
			fmt.Fprintf(&b, "  token removed from: %s\n", strings.Join(from, ", "))
		} else {
			b.WriteString("  no stored token found\n")
		}
	}
	if cacheCount > 0 {
		fmt.Fprintf(&b, "exec-credential cache entries removed: %d\n", cacheCount)
	}
	for _, line := range revocation {
		b.WriteString(line + "\n")
	}
	if b.Len() == 0 {
		// The only way names and cacheCount are both empty is --all against a
		// config with zero servers and no cache: ShapeText requires non-empty
		// Text on every default-format success, so this case needs its own
		// line too.
		b.WriteString("no profiles or kubectl logins to log out of\n")
	}
	return b.String()
}

// styleLogoutText applies auth logout's bold spans to text, the plain
// rendering renderLogoutText already produced: each server's opener line
// ("logged out of <name> (<url>)"), bold, whole line - its detail line
// stays plain. openers is renderLogoutText's own per-server block count
// (len(deletedFrom), the same map it iterates), so the opener lines are the
// even-indexed lines up to openers*2 - a structural position, not a scan
// for the "logged out of" text - leaving the cache-count line and the
// revocation lines after that range untouched.
func styleLogoutText(text string, openers int, s style.Style) string {
	return runtime.StyleLines(text, s, func(i int, body string) (string, bool) {
		if i%2 != 0 || i >= openers*2 {
			return "", false
		}
		return s.Bold(body), true
	})
}

// CompleteArgs implements runtime.ShellCompleter: `auth logout <server> <TAB>`
// completes server names from the already-loaded config snapshot.
func (logoutCmd) CompleteArgs(_ context.Context, view runtime.ConfigView, _ []string) []string {
	return view.ServerNames()
}

// logoutTargets resolves which servers a logout request applies to. --all
// adds every entry the directory holds a credential identity for on top of
// the configured ones: an entry removed from config.yaml by hand leaves its
// keychain credential behind, and the identity record is the only thing
// that still names it.
func logoutTargets(dir string, cfg *config.Config, all bool, name string) ([]string, error) {
	switch {
	case all:
		targets := make([]string, 0, cfg.EntryCount())
		for s := range cfg.Entries() {
			targets = append(targets, s)
		}
		stored, err := config.IdentityEntries(dir)
		if err != nil {
			return nil, err
		}
		for _, s := range stored {
			if _, configured := cfg.LookupEntry(s); !configured {
				targets = append(targets, s)
			}
		}
		return targets, nil
	case name != "":
		if _, ok := cfg.LookupEntry(name); !ok {
			return nil, register.ServerNotFound(cfg, name)
		}
		return []string{name}, nil
	default:
		// No arg: the current server. CurrentServerEntry guards an empty or
		// dangling pointer; re-wrap its login-specific hint.
		cur, _, cerr := cfg.DefaultProfileEntry()
		if cerr != nil {
			// With entries and no default the answer is the one every command
			// that acts with a profile gives.
			if len(cfg.ProfileNames()) > 0 {
				return nil, cerr
			}
			return nil, clierr.New(clierr.CodeNotLoggedIn,
				clierr.Text("no default profile; name a profile or use --all",
					clierr.Lead("; log out of one profile with: "), clierr.NewCommand("auth logout").Placeholder("<name>"),
					clierr.Lead("; or of all with: "), clierr.NewCommand("auth logout").Flag("--all")))
		}
		return []string{cur}, nil
	}
}

// leftCacheOf is the keys of the cache records the logout left that belong to
// no profile, never nil so the result data always carries the list.
func leftCacheOf(d *token.Deletion) []string {
	if d.LeftCache == nil {
		return []string{}
	}
	return d.LeftCache
}

// leftCacheLine says which exec-credential cache records of the server the
// logout left, and how to delete them: with one, the whole command; with
// more, the count, the command that lists them and the one that deletes each.
func leftCacheLine(left []string, targets []string, urlByName map[string]string) string {
	if len(left) == 0 {
		return ""
	}
	server := ""
	if len(targets) > 0 {
		server = urlByName[targets[0]]
	}
	if len(left) == 1 {
		return clierr.Text(fmt.Sprintf("left 1 exec-credential cache record for %s that belongs to no profile or kubectl login (made when kubectl signed in on its own)", server),
			clierr.Lead("; delete it with: "), clierr.NewCommand("auth delete-token").Arg(left[0])) + "\n"
	}
	return clierr.Text(fmt.Sprintf("left %d exec-credential cache records for %s that belong to no profile or kubectl login (made when kubectl signed in on its own)", len(left), server),
		clierr.Lead("; see them with: "), clierr.NewCommand("auth list-tokens"),
		clierr.Lead("; delete each with: "), clierr.NewCommand("auth delete-token").Placeholder("<name>")) + "\n"
}

// writeLast is the logout's last write: every pause a resumer may clear,
// the targets' own included. A failed write is a notice, never a failure:
// the tokens are already deleted, and the pause stays for the next
// exec-credential cache miss or credential change.
func (l logoutCmd) writeLast(cfg *config.Config, targets []string, notices []string) []string {
	if !config.ResumeCacheWrites(l.dir, cfg, targets...) {
		return notices
	}
	if err := config.WriteStep("resume", cfg); err != nil {
		return append(notices, fmt.Sprintf("cache writes for %s stay paused (%v); the next exec-credential cache miss or credential change resumes them", strings.Join(targets, ", "), err))
	}
	return notices
}

// LogoutAllPartialFailure is a logout's structured payload for a
// mid-sequence failure: everything already deleted before the failing step,
// so a caller decoding the error sees exactly what succeeded rather than a
// bare failure that looks like nothing happened - the credentials for
// LoggedOut/DeletedFrom/DeletedCache are already gone regardless of which
// later step failed - and what the server did with each token.
type LogoutAllPartialFailure struct {
	LoggedOut    []string                `json:"loggedOut"`
	DeletedFrom  map[string][]string     `json:"deletedFrom,omitempty"`
	DeletedCache []string                `json:"deletedCache,omitempty"`
	LeftCache    []string                `json:"leftCache,omitempty"`
	Revoked      []token.RevokedToken    `json:"revoked"`
	NotRevoked   []token.NotRevokedToken `json:"notRevoked"`
	// Rerun is the logout to run again when the local delete did not
	// complete, empty when it did. It is a remedy command, printed in the
	// text details and not part of the structured output.
	Rerun string `json:"-"`
	// rerunOmitted is set when a renderer that can offer no command emptied
	// Rerun: the closing line then keeps its fact without the command.
	rerunOmitted bool
	// rerunLeftOut is set when the logout to run again has a target name
	// that cannot be printed: the closing line then keeps its fact and says
	// the command is left out.
	rerunLeftOut bool
}

// TextDetails projects which servers were already logged out, which
// credential backends were already removed per server, how many cached
// kubectl credentials went and what the server did with each token,
// closing, when the local delete did not complete, with the logout to run
// again: a failed run never undoes what it already deleted.
func (p LogoutAllPartialFailure) TextDetails() []clierr.DetailLine {
	lines := []clierr.DetailLine{clierr.Line(clierr.ListParts("already logged out: ", p.LoggedOut)...)}
	servers := make([]string, 0, len(p.DeletedFrom))
	for s := range p.DeletedFrom {
		servers = append(servers, s)
	}
	sort.Strings(servers)
	for _, s := range servers {
		parts := []clierr.DetailPart{clierr.ValuePart("credentials removed: ", s)}
		lines = append(lines, clierr.Line(append(parts, clierr.ListParts(": ", p.DeletedFrom[s])...)...))
	}
	if len(p.DeletedCache) > 0 {
		lines = append(lines, clierr.Line(clierr.ListParts("cached kubectl credentials removed: ", p.DeletedCache)...))
	}
	if len(p.LeftCache) > 0 {
		lines = append(lines, clierr.Line(clierr.ListParts("cached kubectl credentials left: ", p.LeftCache)...))
	}
	for _, r := range p.Revoked {
		parts := clierr.TokenRefParts("revoked: ", r.Ref)
		lines = append(lines, clierr.Line(append(parts, clierr.ValuePart(" on ", r.Server))...))
	}
	for _, n := range p.NotRevoked {
		lines = append(lines, n.DetailLines()...)
	}
	switch {
	case p.Rerun != "":
		lines = append(lines, clierr.Line(clierr.ValuePart("those credentials are gone regardless of this failure; to finish, run: ", p.Rerun)))
	case p.rerunOmitted:
		lines = append(lines, clierr.Line(clierr.LabelPart("those credentials are gone regardless of this failure")))
	case p.rerunLeftOut:
		lines = append(lines, clierr.Line(clierr.LabelPart("those credentials are gone regardless of this failure; "+clierr.LeftOutNote)))
	}
	return lines
}

// MapText maps the logout to run again and the text of each token that may
// still be live: its error message and its recovery commands.
func (p LogoutAllPartialFailure) MapText(f func(string) string) clierr.TextDetails {
	p.Rerun = f(p.Rerun)
	p.NotRevoked = token.MapLiveTokens(p.NotRevoked, f, f)
	return p
}

// MapCommands maps the logout to run again and the recovery commands of each
// token that may still be live, which a renderer that can offer no command
// empties.
func (p LogoutAllPartialFailure) MapCommands(f func(string) string) clierr.TextDetails {
	if rerun := f(p.Rerun); rerun == "" && p.Rerun != "" {
		p.rerunOmitted = true
		p.Rerun = ""
	} else {
		p.Rerun = rerun
	}
	p.NotRevoked = token.MapLiveTokens(p.NotRevoked, nil, f)
	return p
}

// deleteFailure shapes a delete-step failure other than a cancellation,
// which localFailure reports as INTERRUPTED. The failure keeps its
// classification (a lock timeout stays LOCK_TIMEOUT and retryable) under
// the step-prefixed message, plus the
// LogoutAllPartialFailure details so nothing already deleted is vaporized
// just because a later step in the same --all run failed - its TextDetails
// projection's first line already names what was already logged out, so no
// separate hint repeats the same fact. notices carries every notice
// (keychain-unreachable degrades, say) already recorded by a step that ran
// successfully before this one failed - the pipeline discards Result on an
// error return, so this is their only ride back to the operator.
func deleteFailure(step string, err error, details LogoutAllPartialFailure, notices []string) error {
	return clierr.Wrap(err, fmt.Sprintf("%s: %v", step, err)).
		WithDetails(details).
		WithWarnings(notices...)
}

// deleteBothFailure reports a run where both final cleanups failed. The
// two causes ride one error so a caller can still match either, but the
// error is built here rather than wrapped: clierr.Wrap adopts whichever
// cause is already classified, which would take that cause's code and
// retry flag and drop the other from the chain, and a joined error
// spells itself with a newline between its causes, which the text
// renderer strips and which would run the two messages together. A
// cancelled step never reaches it: localFailure reports it as INTERRUPTED.
func deleteBothFailure(cacheErr, sweepErr error, details LogoutAllPartialFailure, notices []string) error {
	return clierr.New(clierr.CodeGeneric, fmt.Sprintf(
		"failed to delete exec-credential cache (%v) and orphaned helper credentials (%v)", cacheErr, sweepErr)).
		WithCause(errors.Join(cacheErr, sweepErr)).
		WithDetails(details).
		WithWarnings(notices...)
}
