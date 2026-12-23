package token

import (
	"errors"
	"fmt"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// needsTerminal is why a sign-in was refused: it has to ask someone, or show
// a sign-in page, and nobody can answer or see it here. The sign-in prompts
// and the browser sign-ins (SAML and OAuth) give it, and both auth login and
// the exec plugin reach them; each says what to do about it in its own
// terms. authConfig is the name of the auth config the sign-in
// was for; noInput is set when --no-input is the reason, in a terminal or
// not.
type needsTerminal struct {
	authConfig string
	noInput    bool
}

func (e *needsTerminal) Error() string {
	return "interactive login required for auth config " + e.authConfig
}

// providerChoiceNeedsTerminal is why a sign-in was refused before any auth
// config was chosen: the server offers several, and nobody can answer the
// menu here. text is the refusal's message without the note; configs are
// the names --auth-provider can take for the offered entries, in the
// server's order; browserSignIn are those among them that sign in in a
// browser (SAML and OAuth), as candidates, listed only when a person can see
// the sign-in page (Prompter.CanShowSignInPage);
// note names the providers the server advertises that this CLI cannot use,
// "" when there are none.
type providerChoiceNeedsTerminal struct {
	text          string
	configs       []string
	browserSignIn []clierr.Candidate
	note          string
	// noInput is set when --no-input is why nobody can answer the menu.
	noInput bool
}

func (e *providerChoiceNeedsTerminal) Error() string { return e.text }

// interactiveLoginRequired is the refusal a sign-in prompt gives. It names
// no remedy: each command that shows it says what to do in its own terms
// (the exec plugin in withNoTerminalRemedies, auth login in
// AuthLoginRemedy). authConfig names the auth config the sign-in was for;
// noInput says that --no-input is why nobody can answer.
func interactiveLoginRequired(authConfig string, noInput bool) *clierr.Error {
	return clierr.New(clierr.CodeAuth, "interactive login required for auth config "+authConfig).
		WithCause(&needsTerminal{authConfig: authConfig, noInput: noInput})
}

// noTerminalCall is what the plugin's no-terminal remedies are filled in
// with: the call's --name and --cluster, the server URL, the CA the call
// resolved - its --cacert, or else RANCHER_CLI_CACERT, or else the CA of
// the entry the call means or the matching entry in config.yaml; a path
// or an inline PEM - and where it came from, whether the
// call is the legacy shim's, and whether a sign-in would store a login
// credential - token reuse on and a cluster or a user named, the
// plugin-created login's lane - which later calls reuse with a --name or
// without.
type noTerminalCall struct {
	name, clusterID, serverURL, caCert string
	caFrom                             config.CASource
	shim                               bool
	keepsLogin                         bool
	// userID is the call's --user-id: the login and the sign-in the
	// remedies name are that user's.
	userID string
	// entryUser is the user the identified user entry records, the user the
	// remedies name for a call with no --user-id.
	entryUser string
	// authConfig is the call's --auth-provider with --user-id, else the auth
	// config the identified entry records: the login and the sign-in the
	// remedies name are made through it.
	authConfig string
	// noInput is set when --no-input is why the call was refused: the
	// remedies then say to run without it. withNoTerminalRemedies sets it.
	noInput bool
}

// withNoTerminalRemedies is the exec plugin's form of that refusal. kubectl
// may run the plugin with no terminal, and from a bare install, so the
// error names the ways to a credential, the one inside kubectl or the
// kubeconfig first:
//   - kubectl run once in a terminal, only where what it makes is kept: a
//     login credential in the plugin-created login's lane, or else, with a
//     --name or a --user-id, the cluster token until it expires. With
//     neither the message asks for a --name or a --user-id in the exec
//     block;
//   - a token piped to auth login (NoTerminalLogin): the entry the call
//     means, the server and the CA the call resolved - none for an entry
//     already saved here, whose own CA auth login uses. With no
//     --name, or one auth login refuses, the message asks for a name; with
//     an inline CA, for the CA's file. Either way no hint is given, since a
//     hint is a command that runs as written;
//   - the kubeconfig written again from a profile that has a login, only
//     when the config directory has a profile at the call's server
//     (kubeconfigSteps).
//
// The message is its head, which says what was refused, then one line for each
// remedy (clierr.HeadAndSteps); with -o json the lines are one message with
// "; " between them.
//
// The refusal to choose between several auth configs with no terminal to
// answer the menu gets the same remedies. It offers, as candidates and in
// the message, the auth configs that sign in in a browser, and is
// AMBIGUOUS_SELECTION; when none does, or when no person can see a sign-in
// page (no terminal on stdin or stderr, or --no-input), it is the AUTH
// refusal of a sign-in prompt for all of them.
//
// The refusal of an auth config this CLI cannot sign in with keeps its code,
// CAPABILITY_UNSUPPORTED: a terminal would not make the auth config usable,
// so it gets only the piped login (unsupportedConfigRemedy).
//
// While a store change is unfinished the message names it too, and while
// its record cannot be read the status report is the hint. Every other
// error passes through.
func (t tokenCmd) withNoTerminalRemedies(err error, call noTerminalCall) error {
	if _, ok := errors.AsType[*unsupportedConfigRefused](err); ok {
		return t.unsupportedConfigRemedy(err, call)
	}
	if nt, ok := errors.AsType[*needsTerminal](err); ok {
		head := "interactive login required for auth config " + nt.authConfig + noTerminalReason(nt.noInput)
		call.noInput = nt.noInput
		return t.noTerminalError(err, call, clierr.CodeAuth, head, "", nil, "")
	}
	pc, ok := errors.AsType[*providerChoiceNeedsTerminal](err)
	if !ok {
		return err
	}
	if len(pc.browserSignIn) == 0 {
		head := "interactive login required for one of the auth configs " + strings.Join(pc.configs, ", ") + noTerminalReason(pc.noInput)
		call.noInput = pc.noInput
		return t.noTerminalError(err, call, clierr.CodeAuth, head, "", nil, pc.note)
	}
	names := make([]string, 0, len(pc.browserSignIn))
	for _, c := range pc.browserSignIn {
		names = append(names, c.ID)
	}
	note := pc.note
	var choice string
	if len(names) > 1 {
		choice = "or add --auth-provider with one of " + strings.Join(names, ", ") + " to the command (in a kubeconfig, to the exec block's args) and sign in through it in a browser"
	} else if fragment, ok := clierr.FlagFragmentWord("--auth-provider", names[0]); ok {
		choice = "or add " + fragment + " to the command (in a kubeconfig, to the exec block's args) to sign in through " + names[0] + " in a browser"
	} else {
		note = clierr.WithLeftOutNote(note)
	}
	head := "this server has several auth configs and this call has no terminal to choose one"
	return t.noTerminalError(err, call, clierr.CodeAmbiguousSelection, head, choice, pc.browserSignIn, note)
}

// noTerminalReason is the end of the head of a refusal that no terminal can
// answer: --no-input when that is the reason, else the missing terminal.
func noTerminalReason(noInput bool) string {
	if noInput {
		return "; this call has --no-input"
	}
	return "; this call has no terminal"
}

// unsupportedConfigRemedy is the exec plugin's form of the refusal of an
// auth config this CLI cannot sign in with. A terminal would not make that
// config usable, so the only remedy is the login that takes a piped API
// token (NoTerminalLogin). It is the hint when it runs as written; for a
// call with no --name, or an inline CA, it is in the message, since a hint
// is a command that runs as written. While a store change is unfinished the
// message names it too.
func (t tokenCmd) unsupportedConfigRemedy(err error, call noTerminalCall) error {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok {
		return err
	}
	cfg, pending, verr := t.remedyConfig()
	if verr != nil {
		return verr
	}
	login := NoTerminalLogin(cfg, call.name, call.clusterID, call.serverURL, call.caCert, call.caFrom, call.shim)
	var steps []string
	refusal, newer := cfg.IgnoredFileRefusal()
	switch {
	case refusal != nil:
		steps = ignoredFileSteps("", refusal, newer, login, "to log in with an API token, pipe it", call)
	case !login.hasHint():
		steps = login.PluginLines("to log in with an API token, pipe it")
	}
	msg := clierr.HeadAndSteps(ce.Message, steps...)
	out := clierr.New(ce.Code, clierr.NoteOnce(msg)).WithCause(err).WithCandidates(ce.Candidates)
	if refusal == nil && login.hasHint() {
		out = out.WithHintCommand(login.Hint())
	}
	return pending.Apply(out)
}

// ignoredFileSteps is the way to a credential without a sign-in in a
// directory whose config.yaml another version wrote, which the exec plugin
// ignores, one line for each step: every other command refuses that file; its
// refusal comes first, opened by opening ("" for none), and only the
// commands that work once it is followed come after it. For an earlier
// version's file that is the piped login, asked for by prose, after the
// words "after those steps:", then, for the legacy form, which names no
// profile, the kubeconfig written from the profile the login makes. A newer
// version's file is used by running the version that wrote it, and no command
// of this version follows. The text has no hint: no command in it runs as
// written while the file is there.
func ignoredFileSteps(opening string, refusal *clierr.Error, newer bool, login LoginRemedy, prose string, call noTerminalCall) []string {
	steps := []string{opening + "this directory's config file is refused by every command except the kubectl plugin: " + refusal.Message}
	if newer {
		return steps
	}
	if facts := login.Facts(); facts != "" {
		steps = append(steps, facts)
	}
	lines := login.loginLines(prose)
	lines[0] = "after those steps: " + lines[0]
	steps = append(steps, lines...)
	if call.shim && !login.regeneratesKubeconfig {
		clusterID := call.clusterID
		if _, ok := clierr.FlagFragmentWord("--cluster", clusterID); !ok {
			clusterID = ""
		}
		kubeconfig := kubeconfigRemedyForNewEntry(clusterID)
		if login.Named {
			kubeconfig = kubeconfigRemedy(login.name, clusterID)
		}
		steps = append(steps, clierr.Text("then write the kubeconfig again", clierr.Lead(" with: "), kubeconfig))
	}
	return steps
}

// remedyConfig is the config in the directory, nil when it cannot be read,
// and the store change it leaves unfinished. A config.yaml whose version is
// not an integer, or whose body no build of this version writes, is the third
// result, which the caller returns in place of
// its own refusal, as every other load of the call does; the file then
// changed during the call, since the call's first load read it.
func (t tokenCmd) remedyConfig() (*config.Config, config.UnfinishedChange, error) {
	var (
		pending config.UnfinishedChange
		cfg     *config.Config
	)
	loaded, lerr := config.LoadForPlugin(t.dir, t.anchorStamp())
	switch {
	case config.IsConfigValidationRefusal(lerr):
		return nil, pending, fromBelow(lerr)
	case lerr == nil:
		cfg = loaded
		pending = config.UnfinishedChangeOf(t.dir, cfg)
	}
	return cfg, pending, nil
}

// noTerminalError builds the remedies both refusals share: head says what
// was refused, and each line after it is a remedy, a line that explains a
// placeholder of one, or note, in this order: the sentence about a terminal
// sign-in, choice (when set) the auth config to name, the login that takes a
// piped API token, the kubeconfig the call could use, and note (when set).
// cause is kept as the new error's cause.
func (t tokenCmd) noTerminalError(cause error, call noTerminalCall, code, head, choice string, candidates []clierr.Candidate, note string) error {
	cfg, pending, verr := t.remedyConfig()
	if verr != nil {
		return verr
	}
	login := NoTerminalLogin(cfg, call.name, call.clusterID, call.serverURL, call.caCert, call.caFrom, call.shim)
	of, signIn := "", "sign in"
	user := call.userID
	if user == "" {
		user = call.entryUser
	}
	if user != "" {
		of, signIn = " of Rancher user "+clierr.ShellQuote(user), "sign in as "+clierr.ShellQuote(user)
		if call.authConfig != "" {
			through := " through auth config " + clierr.ShellQuote(call.authConfig)
			of, signIn = of+" made"+through, signIn+through
		}
	}
	// What works inside kubectl or the kubeconfig comes first; the piped login
	// and the kubeconfig written again from a profile that has a login
	// follow. Each is a line of its own.
	var steps []string
	runKubectl := "run kubectl once in a terminal and "
	if call.noInput {
		runKubectl = "remove --no-input from the args of the exec block, then " + runKubectl
	}
	switch {
	case call.keepsLogin:
		steps = append(steps, runKubectl+signIn)
	case call.name != "" || user != "":
		// Only the cluster token is kept, under this call's --name or, for
		// a call with --user-id, under its user.
		steps = append(steps, runKubectl+signIn+"; the token it keeps lasts until it expires")
	case call.noInput:
		steps = append(steps, "remove --no-input from the args of the exec block in the kubeconfig and add --name or --user-id to it, since a sign-in in a terminal would not be kept")
	default:
		steps = append(steps, "add --name or --user-id to the exec block in the kubeconfig, since a sign-in in a terminal would not be kept")
	}
	if choice != "" {
		steps = append(steps, choice)
	}
	refusal, newer := cfg.IgnoredFileRefusal()
	switch {
	case refusal != nil:
		// Every other command refuses the file: the piped login and the
		// kubeconfig written from a profile work only after its steps.
		steps = append(steps, ignoredFileSteps("or, without a terminal: ", refusal, newer, login, "to log in without a terminal, pipe an API token"+of, call)...)
	default:
		steps = append(steps, login.PluginLines("or to log in without a terminal, pipe an API token"+of)...)
		if !login.regeneratesKubeconfig {
			steps = append(steps, kubeconfigSteps(cfg, call)...)
		}
	}
	if note != "" {
		steps = append(steps, note)
	}
	msg := clierr.HeadAndSteps(head, steps...)
	out := clierr.New(code, clierr.NoteOnce(msg)).WithCause(cause).WithCandidates(candidates)
	if refusal == nil && login.hasHint() {
		out = out.WithHintCommand(login.Hint())
	}
	return pending.Apply(out)
}

// kubeconfigSteps is the line that writes the kubeconfig again from a profile
// of the plugin's config directory, for the profiles at the call's server in
// cfg (nil when config.yaml could not be read): none for a directory with no
// profile there, which could not run the command; for one profile, the command
// that names it, or the note that a command is left out when its name cannot be
// written in a command; for several, the command with the placeholder <name>,
// after the line that says which profiles it stands for. It reads the profiles of
// config.yaml and nothing else: whether a profile still has a login is in a
// credential store, which a call with no terminal does not open.
func kubeconfigSteps(cfg *config.Config, call noTerminalCall) []string {
	if cfg == nil {
		return nil
	}
	profiles := cfg.ProfilesAtServer(call.serverURL)
	if len(profiles) == 0 {
		return nil
	}
	clusterID := call.clusterID
	if _, ok := clierr.FlagFragmentWord("--cluster", clusterID); !ok {
		clusterID = ""
	}
	if len(profiles) == 1 {
		command := kubeconfigRemedy(profiles[0], clusterID)
		if !command.OK() {
			// The profile's name cannot be written in a command: no line
			// is left, and the note says a command is left out.
			return []string{clierr.LeftOutNote}
		}
		return []string{clierr.Text("or, if the profile "+clierr.ShellQuote(profiles[0])+" has a login, write the kubeconfig again from it",
			clierr.Lead(" with: "), command)}
	}
	shown := profiles[:min(len(profiles), clierr.CandidateLimit)]
	names := make([]string, len(shown))
	for i, name := range shown {
		names[i] = clierr.ShellQuote(name)
	}
	fact := "<name> stands for one of " + strings.Join(names, ", ")
	if more := len(profiles) - len(shown); more > 0 {
		fact += fmt.Sprintf(" and %d more", more)
	}
	return []string{fact, clierr.Text("or write the kubeconfig again from a profile that has a login",
		clierr.Lead(" with: "), kubeconfigRemedy("", clusterID))}
}

// The words of auth login's remedy for a refused sign-in, one per form. Each
// ends before the piped login (LoginRemedy.Instruction adds it); auth login
// always has an entry name, so the command is complete.
const (
	loginLeadTerminal    = loginFallbackTerminal + ", or to log in with an API token, pipe it"
	loginLeadNoInput     = loginFallbackNoInput + ", or to log in with an API token, pipe it"
	loginLeadUnsupported = "to log in with an API token, pipe it"

	loginFallbackTerminal = "run in a terminal"
	loginFallbackNoInput  = "run without --no-input"
)

// LoginRefusalRemedy is what auth login adds to a refusal of a sign-in: the
// piped login to run, and what to say when the entry the login would name
// changed after it was registered.
type LoginRefusalRemedy struct {
	// Instruction is the way to a credential that needs no sign-in, ending
	// with the piped login for the entry: for a refusal that a terminal, or
	// no --no-input, would answer, it opens with that.
	Instruction string
	// Hint is the piped login, valid as written.
	Hint string
	// Fallback is the part of Instruction that holds no command ("run in a
	// terminal"), for a text that cannot end with one; "" for the refusal
	// of an auth config this CLI cannot sign in with, which a terminal does
	// not answer.
	Fallback string
}

// AuthLoginRemedyOf is auth login's remedy for the refusals that say nobody
// can answer a sign-in prompt, and for the refusal of an auth config this CLI
// cannot sign in with; false for any other error, nil included. The login is
// the piped login for the entry name at serverURL (NoTerminalLogin over cfg).
// The CA is caSelector, the --cacert value or the entry's stored selector,
// never the PEM, which would leave the hint empty; an entry registered at
// serverURL uses its own CA, so the command names none.
func AuthLoginRemedyOf(err error, cfg *config.Config, name, serverURL, caSelector string) (LoginRefusalRemedy, bool) {
	var lead, fallback string
	if nt, ok := errors.AsType[*needsTerminal](err); ok {
		lead, fallback = loginLeadTerminal, loginFallbackTerminal
		if nt.noInput {
			lead, fallback = loginLeadNoInput, loginFallbackNoInput
		}
	} else if _, ok := errors.AsType[*unsupportedConfigRefused](err); ok {
		lead = loginLeadUnsupported
	} else {
		return LoginRefusalRemedy{}, false
	}
	if _, ok := errors.AsType[*clierr.Error](err); !ok {
		return LoginRefusalRemedy{}, false
	}
	login := NoTerminalLogin(cfg, name, "", serverURL, caSelector, config.CASource{Kind: config.CASourceLoginFlag}, false)
	return LoginRefusalRemedy{Instruction: login.Instruction(lead), Hint: login.Hint().Field(), Fallback: fallback}, true
}

// AuthLoginRemedy is err with auth login's remedy (AuthLoginRemedyOf) added
// at the end of its message and its hint set to the piped login. Any other
// error, and nil, is returned as it is.
func AuthLoginRemedy(err error, cfg *config.Config, name, serverURL, caSelector string) error {
	remedy, ok := AuthLoginRemedyOf(err, cfg, name, serverURL, caSelector)
	if !ok {
		return err
	}
	ce, _ := errors.AsType[*clierr.Error](err)
	return ce.WithMessage(ce.Message + "; " + remedy.Instruction).WithHint(remedy.Hint)
}

// entryOfName is the profile or kubectl login an exec block's --name stands
// for, as the plugin can tell: the entry it identifies; else, when it
// identifies none here and none at another URL (which the plugin refuses before
// anything else), the <profile> of a --name of the form <profile>-<cluster>,
// which the plugin then identifies for every cluster's kubeconfig; else the
// --name. cfg may be nil (config.yaml could not be read). The legacy shim names
// no entry.
func entryOfName(cfg *config.Config, server, name, clusterID string, shim bool) string {
	unidentified := cfg == nil
	if cfg != nil {
		id, err := identifyEntry(cfg, server, name, clusterID, shim)
		switch {
		case err == nil && id != "":
			return id
		case err == nil:
			unidentified = true
		}
	}
	if unidentified && !shim && clusterID != "" {
		if entry, ok := strings.CutSuffix(name, "-"+clusterID); ok && entry != "" {
			return entry
		}
	}
	return name
}

// CreateKubeconfigRemedy is the command that writes a kubeconfig carrying
// its own token for the cluster, with both of the gates create kubeconfig
// needs to run: it is destructive. An empty cluster names the placeholder.
func CreateKubeconfigRemedy(clusterID string) clierr.Command {
	create := clierr.NewCommand("create kubeconfig")
	if clusterID == "" {
		create = create.FlagText(" --clusters <id>")
	} else {
		create = create.FlagValue("--clusters", clusterID)
	}
	return create.Flag("--apply").Flag("--yes")
}

// LoginRemedy is the auth login that stores a login for an exec block's
// call without a terminal: an API token piped to it.
type LoginRemedy struct {
	// command is the auth login, a remedy command. With an inline CA it holds
	// --cacert <file>, which needs the clause Facts gives, so it is read only
	// through Text, Instruction and Hint.
	command clierr.Command
	// steps is the command, then, for an exec block whose --name stands for an
	// entry auth login refuses, the step that makes the exec block use it: the
	// kubeconfig written again from the new entry, which --profile names.
	steps clierr.Sequence
	// Named reports that the entry name is filled in; otherwise <new-name>
	// stands for one the operator chooses.
	Named bool
	// InlineCA reports that the call carries its CA inline, so auth login
	// needs it from a file the command cannot name; Facts says what <file>
	// stands for.
	InlineCA bool
	// CASource is where an inline CA came from: RANCHER_CLI_CACERT, or the
	// profile whose config.yaml record carries it, for a login of
	// another server than the exec block's; the --cacert of auth login, for
	// its own remedy; otherwise the exec block carries it.
	CASource config.CASource
	// regeneratesKubeconfig reports that steps already end with the kubeconfig
	// written again from the entry the login makes.
	regeneratesKubeconfig bool
	// kubeconfig is that step's command when regeneratesKubeconfig is set.
	kubeconfig clierr.Command
	// name, serverURL and caPath are what the command was built from; the
	// sign-in command is built the same way: the entry name (empty for the
	// placeholder <new-name>), the server URL and the path of the CA file the
	// command names (empty for none, or when the CA is inline).
	name, serverURL, caPath string
}

// Text is the login and the steps that follow it, as commands: the login
// first, then each step after "; then ".
func (l LoginRemedy) Text() string {
	return clierr.NoteOnce(clierr.Text(l.steps))
}

// Login is the auth login alone.
func (l LoginRemedy) Login() clierr.Command { return l.command }

// Facts says what the operator has to know before the login command: that
// <new-name> is a name of their choice, and, where an inline CA is carried, that
// --cacert needs a file and what <file> stands for. It is empty when the
// command needs neither.
func (l LoginRemedy) Facts() string {
	var facts []string
	if !l.Named {
		facts = append(facts, "<new-name> stands for a name of your choice")
	}
	if l.InlineCA {
		facts = append(facts, config.InlineCAHolder(l.CASource)+" and --cacert needs a file", config.CAFileMeaning)
	}
	return strings.Join(facts, "; ")
}

// WithFacts is prose with Facts before it, when there are any.
func (l LoginRemedy) WithFacts(prose string) string {
	if facts := l.Facts(); facts != "" {
		return facts + "; " + prose
	}
	return prose
}

// String is Facts, then the text of the login, so a print of the value (%v,
// %+v, %s) carries Facts before the command, as every message does.
func (l LoginRemedy) String() string {
	return l.WithFacts(l.Text())
}

// Instruction is the login as a sentence names it: Facts, then prose, which
// asks for the login, then the login and the steps after it. The command
// comes last in its clause.
func (l LoginRemedy) Instruction(prose string) string {
	return clierr.NoteOnce(clierr.Text(l.WithFacts(prose), clierr.Lead(" to: "), l.steps))
}

// PluginLines is the login as the exec plugin's no-terminal error prints it,
// one line for each part: Facts, when there are any, the login asked for by
// prose, and, for an exec block's entry that auth login refuses, the line
// that writes the kubeconfig again from the entry the login makes. Each line
// holds at most one command, at its end.
func (l LoginRemedy) PluginLines(prose string) []string {
	var lines []string
	if facts := l.Facts(); facts != "" {
		lines = append(lines, facts)
	}
	return append(lines, l.loginLines(prose)...)
}

// loginLines is the login asked for by prose, then, when the login makes the
// entry the exec block must use, the line that writes the kubeconfig again
// from it.
func (l LoginRemedy) loginLines(prose string) []string {
	lines := []string{clierr.Text(prose, clierr.Lead(" to: "), l.command)}
	if l.regeneratesKubeconfig {
		lines = append(lines, clierr.Text("then write the kubeconfig again", clierr.Lead(" with: "), l.kubeconfig))
	}
	return lines
}

// InstructionSignIn is Instruction for a login that can be made by signing in
// through authConfig as well: Facts, then signInProse, the sign-in, then
// pipedProse, which asks for the piped login, and the login.
func (l LoginRemedy) InstructionSignIn(signInProse, authConfig, pipedProse string) string {
	return clierr.NoteOnce(clierr.Text(l.WithFacts(signInProse), clierr.Lead(" with: "), l.signIn(authConfig),
		"; or "+pipedProse, clierr.Lead(" to: "), l.steps))
}

// signIn is the sign-in through authConfig that logs in the same entry as
// the piped login does: the command without --token-stdin and with
// --auth-provider.
func (l LoginRemedy) signIn(authConfig string) clierr.Command {
	return l.loginCommand().FlagValue("--auth-provider", authConfig)
}

// pipedLogin is the auth login that reads a token from stdin, for the entry
// l.name (the placeholder <new-name> when empty) at l.serverURL, with the CA
// the login names.
func (l LoginRemedy) pipedLogin() clierr.Command {
	return l.loginCommand().Flag("--token-stdin")
}

// loginCommand is the auth login of the entry, with the URL and the CA.
func (l LoginRemedy) loginCommand() clierr.Command {
	c := clierr.NewCommand(config.LoginWords)
	if l.name == "" {
		c = c.Placeholder("<new-name>")
	} else {
		c = c.Arg(l.name)
	}
	c = c.FlagValue("--url", l.serverURL)
	switch {
	case l.InlineCA:
		c = c.FlagText(config.CAFileFlag)
	case l.caPath != "":
		c = c.FlagValue("--cacert", l.caPath)
	}
	return c
}

// hasHint reports whether the login runs as written: a hint is a command and
// nothing else.
func (l LoginRemedy) hasHint() bool { return l.Named && !l.InlineCA }

// Hint is the login when it runs as written, the zero Command otherwise.
func (l LoginRemedy) Hint() clierr.Command {
	if l.hasHint() {
		return l.command
	}
	return clierr.Command{}
}

// NoTerminalLogin builds the login the exec plugin's no-terminal error
// names for a call with --name name, --cluster clusterID, the server URL
// and the CA the call resolved (a path or an inline PEM) with where it
// came from, over cfg (nil when config.yaml could not be read). The entry is the one
// the call's --name identifies, which may carry another name than the
// --name; else, for a --name of the form <profile>-<cluster>, <profile>,
// which the plugin then identifies for every cluster's kubeconfig; else
// the --name. A name auth login refuses, or one saved at another URL, becomes
// <new-name>. A profile saved here uses its own CA, and no --cacert is named
// for it. When the entry is one of the exec plugin's own login entries, which
// auth login refuses, the new entry the login makes is not the one the exec
// block names, so the remedy goes on to write the kubeconfig again from it
// (such a name is never Named, so the remedy is no hint).
func NoTerminalLogin(cfg *config.Config, name, clusterID, serverURL, caCert string, caFrom config.CASource, shim bool) LoginRemedy {
	loginEntry := entryOfName(cfg, serverURL, name, clusterID, shim)
	named := loginEntry != "" && config.ValidateEntryName(loginEntry) == nil
	existing := false
	if cfg != nil {
		if s, ok := cfg.LookupEntry(loginEntry); ok {
			// auth login refuses a name registered at another server, and
			// for one registered here it uses the entry's own CA and
			// refuses a --cacert that differs from it.
			existing = config.SameServerURL(s.URL, serverURL)
			named = named && existing
		}
	}
	caPath, inlineCA := "", false
	switch {
	case caCert == "" || (existing && named):
	case strings.Contains(caCert, "-----BEGIN"):
		inlineCA = true
	default:
		caPath = caCert
	}
	login := LoginRemedy{
		Named:     named,
		InlineCA:  inlineCA,
		CASource:  caFrom,
		serverURL: serverURL,
		caPath:    caPath,
	}
	if named {
		login.name = loginEntry
	}
	login.command = login.pipedLogin()
	login.steps = clierr.NewSequence().Then("", login.command)
	if config.IsExecLoginEntryName(loginEntry) {
		login.kubeconfig = kubeconfigRemedyForNewEntry(clusterID)
		login.steps = login.steps.Then("then ", login.kubeconfig)
		login.regeneratesKubeconfig = true
	}
	return login
}
