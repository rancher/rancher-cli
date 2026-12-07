package kubeconfig

import (
	"errors"
	"fmt"
	"os"

	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/token"
)

// installURL is where the rancher CLI is installed from, the default
// command's installHint.
const installURL = "https://github.com/rancher/rancher-cli"

// installHintDefault is the installHint of an exec entry that runs the
// default command.
const installHintDefault = "install the rancher CLI: " + installURL

// recordedStore is the RANCHER_CLI_CREDENTIAL_STORE value the exec entry
// sets, so kubectl's own never reaches the plugin: empty for a directory
// that declares its store, which then decides every read, and otherwise the
// value set when this command ran (empty when none was), so the plugin's
// first login stores where this command's would.
func recordedStore(cfg *config.Config) string {
	if cfg.CredentialStore != "" {
		return ""
	}
	return os.Getenv(config.EnvCredentialStore)
}

// execEnv is the exec entry's env: the config directory, always, and the
// store variable. Nothing else - the token is never read by the plugin,
// and the URL and CA are in its flags.
func execEnv(dir, store string) []clientcmdapi.ExecEnvVar {
	return []clientcmdapi.ExecEnvVar{
		{Name: config.EnvConfigDir, Value: dir},
		{Name: config.EnvCredentialStore, Value: store},
	}
}

// installHint is what kubectl prints when the exec entry's command cannot
// be run. kubectl prints it itself, so every value in it is printable. For
// a command other than the default it names the steps that write the
// kubeconfig again from the entry it was written from; with no entry (an
// environment-only session) the variables it was written with, the CA's
// included when the file carries one. A command with a value that cannot be
// printed is left out, and the text says so.
func installHint(command, entry, clusterID, dir, serverURL string, carriesCA bool) string {
	if command == defaultExecCommand {
		return installHintDefault
	}
	shown := output.Printable(command) + " was not found; restore it, or "
	_, printable := runtime.RemedyPrefix(dir)
	start := func(words clierr.CommandWord) clierr.Command { return clierr.FileCommandIn(dir, words) }
	switch {
	case !printable:
		shown += "regenerate this kubeconfig; " + runtime.UnprintableConfigDirNote
	case entry == "":
		prose := "regenerate this kubeconfig with " + config.EnvURL + " set to " + clierr.ShellQuote(serverURL)
		if carriesCA {
			prose += ", " + config.EnvCACert + " set to the CA this kubeconfig carries"
		}
		prose += " and " + config.EnvToken + " set"
		shown += clierr.Text(prose, clierr.Lead(": "), start("kubeconfig").FlagValue("--cluster", clusterID))
	default:
		steps := token.RegenerateSteps(start, entry, clusterID)
		if !steps.OK() {
			shown += clierr.WithLeftOutNote("regenerate this kubeconfig from profile " + clierr.ShellQuote(clierr.IDText(entry)))
			break
		}
		shown += clierr.Text("regenerate this kubeconfig from profile "+clierr.ShellQuote(entry), clierr.Lead(": "), steps)
	}
	return output.Printable(shown)
}

// machineNotice says what of this machine the file records: its config
// directory always, the store variable when it is not empty, and the
// command when it is a path.
func machineNotice(dir, store, command string, commandIsPath bool) clierr.Filtered {
	msg := clierr.Plain("this kubeconfig records this machine's config directory ").Append(output.FilterValue(dir))
	if output.Printable(dir) != dir {
		msg = msg.AppendString(" (its path has characters a terminal cannot show)")
	}
	if store != "" {
		msg = msg.AppendString(", credential store ").Append(output.FilterValue(store))
	}
	if commandIsPath {
		msg = msg.AppendString(" and command ").Append(output.FilterValue(command))
	}
	return msg.AppendString("; it works for this user on this machine only")
}

// effectiveRead answers the stored login of the entry Effective already
// read, from that read, and asks next for every other entry: the same
// entry, the same store, so the answer is the one a second read would
// give, and the common case costs no read.
type effectiveRead struct {
	entry, token string
	next         token.CredentialReader
}

func (e effectiveRead) GetToken(ref config.ServerRef) (string, error) {
	if ref.Name == e.entry {
		return e.token, nil
	}
	return e.next.GetToken(ref)
}

// GetTokenFor implements config.ConfigBoundReader: a read of another entry
// is judged against cfg, the config the lookup resolved it from.
func (e effectiveRead) GetTokenFor(ref config.ServerRef, cfg *config.Config) (string, error) {
	if ref.Name == e.entry {
		return e.token, nil
	}
	return config.GetTokenFor(e.next, cfg, ref)
}

// lookupCall is what the lookup notice is decided from: the exec entry's
// call as the plugin will make it, and what the session used.
type lookupCall struct {
	cfg                   *config.Config
	dir, server, serverID string
	name, clusterID       string
	// caSource is the session's CA as config.yaml or the environment names
	// it, a path or an inline PEM, for a remedy that names a new entry;
	// eff.CASource says which of the two it is.
	caSource string
	eff      config.Effective
	envToken bool
	store    config.CredStore
	// userID is the --user-id the call carries: the profile's user, or ""
	// for a session with no profile.
	userID string
}

// lookupStore is the store the plugin will open: the declared one when
// the directory declares a store, since the exec entry sets the variable
// empty there, else the one this command opened, which the variable this
// command ran with chose, as it will the plugin's.
func (l lookupCall) lookupStore() (token.CredentialReader, error) {
	if _, _, err := config.EffectivePolicyWithSource(l.cfg.CredentialStore); errors.Is(err, config.ErrCredentialStoreConflict) {
		return config.OpenDeclaredStore(l.cfg, l.dir)
	}
	if !l.envToken && l.eff.ServerName != "" && l.eff.Token != "" {
		return effectiveRead{entry: l.eff.ServerName, token: l.eff.Token, next: l.store}, nil
	}
	return l.store, nil
}

// lookup is the exec plugin's own lookup for the call, over the store it
// will open; a store that cannot be opened is a read failure.
func (l lookupCall) lookup() token.StoredLogin {
	reader, err := l.lookupStore()
	if err != nil {
		return token.StoredLogin{Outcome: token.LookupReadFailed, Err: err}
	}
	lk := token.LookupStoredLogin(l.cfg, reader, l.server, l.name, l.clusterID, l.userID)
	if lk.Outcome == token.LookupReadFailed {
		// A read refused while the binding stamp file and config.yaml
		// disagree and stay so, of a credential helper or of a stored
		// credential, is the refusal whose remedy is a login, as the exec
		// plugin gives it.
		lk.Err = config.OnePassReadError(l.dir, lk.Err)
	}
	return lk
}

// recordedAuthConfig is the --auth-provider the exec entry of a run with no
// profile carries beside --user-id owner: the auth config the stored login
// the exec plugin will use recorded, when that login records owner and the auth config is a
// name. Any other answer gets none, and no notice: a call without
// --auth-provider checks no auth config, and an auth config another user's
// login recorded says nothing of owner's tokens.
func (l lookupCall) recordedAuthConfig(lk token.StoredLogin, owner string) string {
	if lk.Outcome != token.LookupAnswered {
		return ""
	}
	entry := l.cfg.Entry(lk.Entry)
	if entry.User.ID != owner || !token.ValidAuthConfigName(entry.AuthConfig) {
		return ""
	}
	return entry.AuthConfig
}

// unknownUserRefusal refuses a kubeconfig for profile when the user it
// records is not a Rancher user id --user-id accepts; nil when it is. A
// profile that records no user gains one from a login whose owner is known,
// which the refusal names; a recorded user never changes, and one --user-id
// does not accept gets no command.
func unknownUserRefusal(profile, userID, clusterID string) error {
	if token.ValidUserID(userID) {
		return nil
	}
	const why = "; a kubeconfig names the profile's user with --user-id, and the exec plugin then uses no other user's login"
	if userID != "" {
		return clierr.New(clierr.CodeValidation, "profile "+clierr.ShellQuote(profile)+" records the user "+clierr.ShellQuote(clierr.IDText(userID))+
			", which --user-id does not accept"+why+"; no kubeconfig can be written for this user")
	}
	head := "profile " + clierr.ShellQuote(profile) + " records no Rancher user" + why + "; pipe an API token"
	if clusterID == "" {
		return clierr.New(clierr.CodeValidation, clierr.Text(head, clierr.Lead(" to: "),
			clierr.NewCommand(config.LoginWords).Arg(profile).Flag("--token-stdin")))
	}
	return clierr.New(clierr.CodeValidation, clierr.Text(head, clierr.Lead(" to: "), pipeThenWrite(profile, clusterID)))
}

// pipeThenWrite is the login of entry that takes a piped API token, then the
// step that writes the kubeconfig again.
func pipeThenWrite(entry, clusterID string) clierr.Sequence {
	return clierr.NewSequence().
		Then("", clierr.NewCommand(config.LoginWords).Arg(entry).Flag("--token-stdin")).
		Then(kubeconfigAgainLead, kubeconfigAgain(clusterID).Profile(entry))
}

// lookupNotice is what the kubeconfig says about the login kubectl's exec
// plugin will use, decided by the plugin's own lookup lk over the store it
// will open: nothing when it is the session's own; which login otherwise;
// how to get one when none answers; the plugin's refusal with its
// remedies; or that the store could not be read. A store failure is a
// notice, so RANCHER_CLI_TOKEN still writes the file.
func lookupNotice(l lookupCall, lk token.StoredLogin) clierr.Filtered {
	switch lk.Outcome {
	case token.LookupAnswered:
		if !l.envToken && lk.Entry == l.eff.ServerName {
			return clierr.Filtered{}
		}
		through := "the stored login of " + clierr.ShellQuote(lk.Entry)
		if lk.PluginEntry {
			through = "the kubectl login " + clierr.ShellQuote(lk.Entry)
		}
		not := config.EnvToken
		if !l.envToken {
			not = "the login of " + clierr.ShellQuote(l.eff.ServerName)
		}
		return runtime.FilterRemedies("this kubeconfig authenticates through " + through + ", not through " + not)
	case token.LookupNone:
		login := token.NoTerminalLogin(l.cfg, l.name, l.clusterID, l.serverID, l.caSource, l.eff.CASource, false)
		unattended := fmt.Sprintf("no stored login in %s answers for this kubeconfig: kubectl will sign in on first use when it has a terminal; %s",
			l.dir, login.Instruction("for unattended use, pipe an API token"))
		return runtime.FilterRemedies(clierr.NoteOnce(clierr.Text(unattended,
			clierr.Lead("; or, for a kubeconfig that carries its own token, run: "), token.CreateKubeconfigRemedy(l.clusterID))))
	case token.LookupRefused:
		// The lookup's refusals carry their remedies in the message; none
		// has a hint.
		msg := lk.Err.Error()
		if ce, ok := errors.AsType[*clierr.Error](lk.Err); ok {
			msg = ce.Message
		}
		return runtime.FilterRemedies("kubectl's exec plugin will refuse this kubeconfig: " + msg)
	}
	entry := lk.Identified
	if entry == "" {
		entry = l.name
	}
	return runtime.FilterRemedies(fmt.Sprintf("could not check the stored login for %s (%v); kubectl's exec plugin fails the same way until it can",
		clierr.ShellQuote(entry), lk.Err))
}

// reservedName refuses a --name auth get-token refuses: one in the
// namespace of the legacy token shim's cache slots or of the exec plugin's
// --user-id cache slots, which an environment-only session's host can
// begin with. The remedy is a login under an entry of another name, with
// the session's CA, then the kubeconfig written again from it.
func reservedName(name, clusterID, serverURL, ca string, from config.CASource) error {
	prefix := ""
	switch {
	case config.IsLegacyCacheSlot(name):
		prefix = config.LegacyCachePrefix
	case config.IsUserIDCacheSlot(name):
		prefix = config.UserIDCachePrefix
	default:
		return nil
	}
	login := token.NoTerminalLogin(nil, "", clusterID, serverURL, ca, from, false)
	steps := clierr.NewSequence().
		Then("", login.Login()).
		Then(kubeconfigAgainLead, kubeconfigAgain(clusterID).ProfilePlaceholder("<new-name>"))
	return clierr.New(clierr.CodeValidation, clierr.Text("the kubeconfig's --name "+clierr.ShellQuote(name)+" would start with "+clierr.ShellQuote(prefix)+
		", which auth get-token refuses; "+login.WithFacts("to log in under a profile of another name, pipe an API token"), clierr.Lead(" to: "), steps))
}

// kubeconfigAgainLead introduces the step that writes the kubeconfig for a
// cluster again, after the steps before it in the same sentence.
const kubeconfigAgainLead clierr.CommandWord = "then write this kubeconfig again with: "

// kubeconfigAgain is that step.
func kubeconfigAgain(clusterID string) clierr.Command {
	return clierr.NewCommand("kubeconfig").FlagValue("--cluster", clusterID)
}
