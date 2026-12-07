package token

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// identifyEntry returns the profile or kubectl login an exec block's --name
// means, or "" when it means none, as config.IdentifyEntry decides it. An
// identified entry saved at another URL is an error, never a reason to use the
// URL's other entries. The shim (ignoreCurrentContext) never identifies an
// entry.
func identifyEntry(cfg *config.Config, server, wantName, clusterID string, ignoreCurrentContext bool) (string, error) {
	id := config.IdentifyEntry(cfg, server, wantName, clusterID, ignoreCurrentContext)
	if id.OtherURL {
		return "", entryOnOtherServerError(cfg, id.Entry, server, clusterID)
	}
	if id.Entry != "" {
		// An entry whose URL cannot be used is refused whatever URL the call
		// runs for: its stored login is never read or sent for the host read
		// from the URL.
		if err := unusableEntryError(cfg, id.Entry, server, clusterID, true); err != nil {
			return "", err
		}
	}
	return id.Entry, nil
}

// usableEntry reports whether the URL of the entry passes the server URL
// check, so the entry's stored login may be read for a call.
func usableEntry(cfg *config.Config, name string) bool {
	return config.CheckServerURL(cfg.Entry(name).URL) == nil
}

// entryChoice is an identification made at one moment: the entry a call's
// --name identified ("" for none) when config.yaml was read to choose the CA,
// or unknown when the CA was not chosen from it.
type entryChoice struct {
	known bool
	name  string
}

// configChangedError is the refusal when the two reads of config.yaml in one
// call identify different entries: the file changed under the call, most
// likely a login or a profile written by another process. Nothing has
// been sent or created, so trying again is safe.
func configChangedError(was, now string) *clierr.Error {
	describe := func(name string) string {
		if name == "" {
			return "no profile or kubectl login"
		}
		return config.EntryLabel(name)
	}
	return withMarker(clierr.Retryable(clierr.CodeConflict, fmt.Sprintf(
		"config.yaml changed while this call was running: the exec block's --name identified %s when the connection was set up and identifies %s now; run the command again",
		describe(was), describe(now))), errNoFixInKubeconfig)
}

// configUnreadableError is the refusal when config.yaml cannot be read when
// the stored login is looked up for a call that names an entry with --name.
// The sign-in that would follow is checked against that entry's recorded user,
// and without the file it could not be: nothing has been sent or created, so
// trying again is safe. identified says whether an earlier read of the file
// matched name to a profile or kubectl login; when none did, name is the value
// the exec block passes, which may be no entry's name (a generated block passes
// the entry's name and the cluster id joined).
func configUnreadableError(name string, identified bool, cause error) *clierr.Error {
	subject := fmt.Sprintf("the exec block passes --name %s, and a sign-in cannot be checked against the user its profile or kubectl login records", clierr.ShellQuote(name))
	if identified {
		subject = fmt.Sprintf("the exec block's --name names %s, and a sign-in cannot be checked against the user it records", config.EntryLabel(name))
	}
	return withMarker(clierr.Retryable(clierr.CodeGeneric, fmt.Sprintf(
		"config.yaml could not be read while this call was running: %s: %v; run the command again",
		subject, cause)).WithCause(cause), errNoFixInKubeconfig)
}

// readEntryCredential reads one entry's stored login credential. A clean
// miss - nothing stored, or a blank value - is (zero, false, nil); every
// other store failure is returned as it came, except one: an entry whose
// credential sits in a file another version of the CLI wrote - its identity
// record, credentials.yaml, or the record of an unfinished credential store
// change - holds no login here. That build still uses the file and its
// credentials, nothing this build sends may carry them, and the error is not
// this call's to return: every plugin credential read passes here, and so
// does the lookup rancher kubeconfig runs for its candidates.
func readEntryCredential(cfg *config.Config, store CredentialReader, name string) (storedCredential, bool, error) {
	s := cfg.Entry(name)
	ref := config.ServerRef{Name: name, URL: s.URL}
	// A credential helper's read is judged against cfg, the load this lookup
	// resolved the entry from: when config.yaml changed during it, the error
	// says so and storedCredToken resolves the call once more.
	tok, err := config.GetTokenFor(store, cfg, ref)
	switch {
	case err == nil && strings.TrimSpace(tok) != "":
		return storedCredential{name: name, token: tok, ref: ref, entry: s}, true, nil
	case err == nil, errors.Is(err, config.ErrNoToken), config.IsCredentialFileVersionError(err):
		return storedCredential{}, false, nil
	}
	return storedCredential{}, false, fromBelow(err)
}

// identifiedCredential is the lookup for a call that names an entry. The
// entry's own credential is the only one read; a store failure on it, of
// any kind, is returned rather than answered by another entry. The one
// fallback, while token reuse is on and the entry is a user entry, is a
// plugin login entry of one user: the call's --user-id, else the user the
// entry records; with neither user there is no fallback, and the third
// result says the call keeps no plugin login. A --user-id that is not the user
// the entry records, or an --auth-provider that is not the auth config it
// records, refuses the call. A plugin login entry is never read with
// the setting off.
func identifiedCredential(cfg *config.Config, store CredentialReader, server, identified string, user userCheck) (storedCredential, bool, bool, error) {
	isPluginEntry := cfg.Entry(identified).Provenance == clierr.ProvenanceExecLogin
	if isPluginEntry && !cfg.TokenReuse {
		return storedCredential{}, false, false, nil
	}
	if cred, ok, err := readEntryCredential(cfg, store, identified); ok || err != nil {
		return cred, ok, false, err
	}
	if isPluginEntry {
		return storedCredential{}, false, false, nil
	}
	if user.differsFromEntry() {
		return storedCredential{}, false, false, user.entryUserMismatch(cfg)
	}
	if user.differsFromEntryAuthConfig() {
		return storedCredential{}, false, false, user.entryAuthConfigMismatch(cfg)
	}
	if !cfg.TokenReuse {
		return storedCredential{}, false, false, nil
	}
	if user.want() == "" {
		return storedCredential{}, false, true, nil
	}
	plugin, err := pluginEntryFor(cfg, server, identified, user)
	if err != nil || plugin == "" {
		return storedCredential{}, false, false, err
	}
	cred, ok, err := readEntryCredential(cfg, store, plugin)
	return cred, ok, false, err
}

// pluginEntryFor returns the plugin's own login entry for server, the
// fallback of a call whose identified user entry holds no credential: the
// one entry with the execLogin provenance that records the user the call
// names (--user-id, else the user the entry records) and, for a call with an
// auth config, answers for it: the entries that recorded that auth config,
// else the ones that recorded none. "" when there is none. A plugin login
// entry has no fallback, so its caller never asks. The refusal of several
// (config.PluginFallbackRefused for a user entry) is an error.
func pluginEntryFor(cfg *config.Config, server, identified string, user userCheck) (string, error) {
	found := cfg.AnsweringFallbackPluginEntries(server, identified, user.userID, user.authConfig)
	// An entry whose URL cannot be used answers no call, and does not make one
	// ambiguous: its login is never read for the host read from that URL.
	found = slices.DeleteFunc(found, func(n string) bool { return !usableEntry(cfg, n) })
	switch {
	case config.PluginFallbackRefused(false, len(found)):
		return "", pluginEntriesError(server, found, cfg, identified, user)
	case len(found) == 0:
		return "", nil
	}
	return found[0], nil
}

// pluginEntriesError is the refusal when more than one login entry the exec
// plugin created answers for one URL (for a call with --user-id, records
// that user): the plugin's own login is one entry, so the extras go before
// anything can be chosen. The first remedy is a login that makes the call
// answer without them: for identified, the user entry the call's --name
// identifies, a login of that entry, which is the hint; otherwise a login
// of a new entry. Removing all but one entry comes last, since removing
// another user's login breaks that user's calls.
func pluginEntriesError(server string, names []string, cfg *config.Config, identified string, user userCheck) *clierr.Error {
	cands := make([]clierr.Candidate, len(names))
	for i, n := range names {
		cands[i] = clierr.Candidate{ID: n, Name: config.DisplayServerURL(cfg.Entry(n).URL)}
	}
	msg := fmt.Sprintf("more than one kubectl login answers for %s (%s)", server, quotedList(names))
	piped := "pipe an API token"
	if want := user.want(); want != "" {
		piped += " of " + clierr.ShellQuote(want)
		if user.authConfig != "" {
			piped += " made through auth config " + clierr.ShellQuote(user.authConfig)
		}
	} else {
		msg += ", and this exec block names no Rancher user"
	}
	var hint clierr.Command
	if identified != "" && config.ValidateEntryName(identified) == nil {
		hint = clierr.NewCommand(config.LoginWords).Arg(identified).Flag("--token-stdin")
		msg = clierr.Text(msg+"; to log in to "+clierr.ShellQuote(identified)+", "+piped, clierr.Lead(" to: "), hint)
	} else {
		url := user.serverID
		if url == "" {
			url = server
		}
		login := NoTerminalLogin(cfg, "", user.clusterID, url, user.caSource, user.caFrom, false)
		msg += "; " + login.Instruction("to log in to a new profile for "+clierr.ShellQuote(url)+", "+piped)
	}
	removal := clierr.NewSequence().
		Then("", clierr.NewCommand("auth logout").Placeholder("<name>")).
		Then("then remove that kubectl login under pluginLogins with: ", clierr.NewCommand(config.EditWords))
	msg = clierr.Text(msg+"; or keep one: for each other kubectl login", clierr.Lead(" run "), removal)
	return withMarker(clierr.New(clierr.CodeAmbiguousSelection, clierr.NoteOnce(msg)).WithCandidates(cands).WithCause(errLookupRefused).WithHintCommand(hint), errNoFixInKubeconfig)
}

// kubeconfigRemedy is the command that writes the kubeconfig for a cluster
// from the profile whose name is entry, which --profile names for that one run;
// an empty entry gives the placeholder <name> and an empty clusterID the
// placeholder <id>.
func kubeconfigRemedy(entry, clusterID string) clierr.Command {
	kubeconfig := clierr.NewCommand("kubeconfig")
	if entry == "" {
		kubeconfig = kubeconfig.ProfilePlaceholder("<name>")
	} else {
		kubeconfig = kubeconfig.Profile(entry)
	}
	if clusterID == "" {
		return kubeconfig.FlagText(" --cluster <id>")
	}
	return kubeconfig.FlagValue("--cluster", clusterID)
}

// kubeconfigRemedyForNewEntry is kubeconfigRemedy for a profile the login in
// the same text creates under a name of the reader's choice: --profile
// <new-name>, the placeholder that login uses for it. <name> stays the
// placeholder of a profile that already exists.
func kubeconfigRemedyForNewEntry(clusterID string) clierr.Command {
	kubeconfig := clierr.NewCommand("kubeconfig")
	kubeconfig = kubeconfig.ProfilePlaceholder("<new-name>")
	if clusterID == "" {
		return kubeconfig.FlagText(" --cluster <id>")
	}
	return kubeconfig.FlagValue("--cluster", clusterID)
}

// entryOnOtherServerError is the refusal when the entry name a call names
// is registered in cfg at a different URL than server, the one the call
// runs for. The named entry is the first route to offer: its kubeconfig
// regenerated from where it is now. Regenerating from an entry registered
// at the call's URL is the other route, offered only when one exists.
func entryOnOtherServerError(cfg *config.Config, name, server, clusterID string) *clierr.Error {
	entry := clierr.ShellQuote(name)
	if err := unusableEntryError(cfg, name, server, clusterID, true); err != nil {
		return err
	}
	entryURL := config.DisplayServerURL(cfg.Entry(name).URL)
	// auth login refuses a plugin login entry's name, so its route logs in
	// a new entry at its URL, with its CA, and regenerates from that one.
	plugin := config.IsExecLoginEntryName(name)
	ownEntry := ""
	if plugin {
		s := cfg.Entry(name)
		serverID := config.DisplayServerURL(s.URL)
		if serverID == config.UnusableURLDisplay {
			// Not a URL the login can name: the command is left out.
			serverID = ""
		}
		ownEntry = "create a profile there, since auth login does not accept the names of kubectl logins; " +
			userCheck{clusterID: clusterID, serverID: serverID, caSource: s.CA, caFrom: config.CASource{Kind: config.CASourceEntry, Entry: name}}.loginOfNewEntry(cfg)
	}
	steps, _ := namedEntryRoute(name, clusterID)
	if len(cfg.MatchingServerNames(server)) == 0 {
		route := ownEntry
		if !plugin {
			route = clierr.Text("regenerate the kubeconfig from "+entry, clierr.Lead(": "), steps)
		}
		return withMarker(clierr.New(clierr.CodeConflict, clierr.NoteOnce(fmt.Sprintf(
			"the exec block names %s, which is at %s, but this call runs for %s and no profile or kubectl login is at that server; correct --name or --server in the exec block, or %s",
			config.EntryLabel(name), entryURL, server, route))), errFixInKubeconfig)
	}
	route := ownEntry
	if !plugin {
		route = clierr.Text("regenerate the kubeconfig from it", clierr.Lead(": "), steps)
	}
	regenerate := kubeconfigRemedy("", clusterID)
	msg := clierr.Text(fmt.Sprintf(
		"the exec block names %s, which is at %s, but this call runs for %s; correct --name or --server in the exec block; or to use %s, %s; to use %s, regenerate it from a profile or kubectl login at that server",
		config.EntryLabel(name), entryURL, server, entry, route, server), clierr.Lead(" with: "), regenerate)
	return withMarker(clierr.New(clierr.CodeConflict, clierr.NoteOnce(msg)), errFixInKubeconfig)
}

// unusableEntryError is the refusal when the entry a call names holds a URL
// that cannot be used, nil when it can; named is set when the call named the
// entry, and the text then says so, else it says the call runs for the server
// the entry is registered at. No command can name the entry's URL:
// its refusal and repair come first, and no login or regeneration is suggested
// from it. The repair of a plugin login entry removes the entry, so that form
// gives the reason alone and leaves the entry as it is. The route that
// regenerates the kubeconfig from an entry at the call's URL is kept when a
// usable entry is registered there.
func unusableEntryError(cfg *config.Config, name, server, clusterID string, named bool) *clierr.Error {
	err := config.CheckServerURL(cfg.Entry(name).URL)
	if err == nil {
		return nil
	}
	text := config.EntryOrigin(name).Text(err)
	if config.IsExecLoginEntryName(name) {
		text = config.EntryOrigin(name).RefusalWithoutRepair(err)
	}
	vouched := usableEntryAtServer(cfg, server)
	shown := server
	if masked, hidden := config.MaskedCacheServer(cfg, server); hidden && !vouched {
		// The call's server is the host read from the entry's URL: the start of
		// a user name and password, shown as the list of cached tokens shows it.
		shown = masked
	}
	msg := fmt.Sprintf("the call names %s and runs for %s; %s", config.EntryLabel(name), shown, text)
	if !named {
		msg = fmt.Sprintf("the call runs for %s, the server of %s; %s", shown, config.EntryLabel(name), text)
	}
	if vouched {
		regenerate := kubeconfigRemedy("", clusterID)
		msg = clierr.NoteOnce(clierr.Text(msg+"; to use "+server+", regenerate it from a profile or kubectl login at that server", clierr.Lead(" with: "), regenerate))
	}
	return withMarker(clierr.New(clierr.CodeConflict, msg), errNoFixInKubeconfig)
}

// usableEntryAtServer reports whether a usable entry is registered at the
// identity of server: the server is then a host its own entry's URL names.
func usableEntryAtServer(cfg *config.Config, server string) bool {
	return slices.ContainsFunc(cfg.MatchingServerNames(server), func(n string) bool { return usableEntry(cfg, n) })
}

// unusableEntryAtServer is the first entry (by name) at the identity of
// server whose URL cannot be used, "" when there is none. The lookups leave
// such an entry out of their candidates; a call none of the others answers
// is refused with this entry's refusal, never sent on to a sign-in at the
// host read from its URL.
func unusableEntryAtServer(cfg *config.Config, server string) string {
	for _, n := range cfg.MatchingServerNames(server) {
		if !usableEntry(cfg, n) {
			return n
		}
	}
	return ""
}

// namedEntryRoute is the steps that regenerate the kubeconfig from the named
// user entry where it is registered now: log in to it if it holds no
// login, then write the kubeconfig, with --profile naming the entry for
// that one run. A plugin login entry's name gets none (ok is false): auth
// login refuses it, and the route for one is a login of a new entry.
func namedEntryRoute(name, clusterID string) (steps clierr.Sequence, ok bool) {
	if config.IsExecLoginEntryName(name) {
		return clierr.Sequence{}, false
	}
	login := clierr.NewCommand(config.LoginWords).Arg(name)
	return clierr.NewSequence().Then("if it has no login, run: ", login).Then("then ", kubeconfigRemedy(name, clusterID)), true
}

// quotedList renders entry names as shell-quoted words for a message.
func quotedList(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = clierr.ShellQuote(n)
	}
	return strings.Join(q, ", ")
}
