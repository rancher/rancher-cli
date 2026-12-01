package token

import (
	"errors"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// CredentialReader reads one entry's stored login credential: the one
// store call the exec plugin's lookup makes. config.CredStore is one.
type CredentialReader interface {
	GetToken(ref config.ServerRef) (string, error)
}

// LookupOutcome is what the exec plugin's lookup gives a call.
type LookupOutcome int

const (
	// LookupNone: no stored login answers for the call, so the plugin
	// signs in (or, with no terminal, names the ways to).
	LookupNone LookupOutcome = iota
	// LookupAnswered: the stored login of StoredLogin.Entry answers.
	LookupAnswered
	// LookupRefused: the plugin refuses the call - the entry its --name
	// identifies is registered at another URL or holds another user's
	// login, or several plugin login entries answer for the entry's user.
	// StoredLogin.Err is the refusal.
	LookupRefused
	// LookupReadFailed: a store read failed, so the plugin fails with it
	// until it can read. StoredLogin.Err is the failure.
	LookupReadFailed
)

// StoredLogin is the exec plugin's lookup for one call, as the plugin
// makes it: the entry the call's --name identifies, and the entry whose
// stored login credential answers for it, or why none does.
type StoredLogin struct {
	Outcome LookupOutcome
	// Identified is the entry --name identifies; "" for none, or when the
	// identification itself refused the call.
	Identified string
	// Entry is the entry whose stored login answers: the identified
	// entry's own, the exec plugin's own login entry, or the winner among
	// the entries for the URL. Set only for LookupAnswered.
	Entry string
	// PluginEntry reports that Entry is a login entry the exec plugin
	// created.
	PluginEntry bool
	// Err is the refusal or the read failure.
	Err error

	cred storedCredential
	// identifiedErr: the identification refused the call, before any
	// credential was read.
	identifiedErr bool
	// entryUser and entryAuthConfig are the user and the auth config the
	// identified entry records, "" for none, when the call identifies no
	// entry, and for a plugin login entry while token reuse is off: the call's
	// tokens are checked against them.
	entryUser, entryAuthConfig string
	// noPluginLogin says the call is signed in without keeping a plugin
	// login: it names no user and reaches several plugin logins, or its user
	// entry records no user, so a login saved for it would answer every call
	// that names none.
	noPluginLogin bool
}

// errLookupRefused marks the lookup's own refusals, so the outcome can
// tell them from a store failure that passes through.
var errLookupRefused = errors.New("the exec plugin's lookup refuses this call")

// LookupStoredLogin is the exec plugin's lookup for a call from a
// kubeconfig exec entry with --server server, --cluster clusterID,
// --name name and --user-id userID (empty for a call without one), over
// cfg and the store the plugin opens. It reads only what the plugin
// reads, and no network.
func LookupStoredLogin(cfg *config.Config, store CredentialReader, server, name, clusterID, userID string) StoredLogin {
	return lookupStoredLogin(cfg, store, server, name, clusterID, false, entryChoice{}, userCheck{userID: userID, clusterID: clusterID, serverID: server})
}

// lookupStoredLogin is the lookup the plugin's credential read and
// LookupStoredLogin share. resolved is the identification the plugin's
// connection was set up under, when it read config.yaml for it: an
// identification that differs now means the file changed under the call,
// which is refused before any credential is read. user is the call's
// --user-id: the entry the call's --name identifies refuses the call
// before any request when it records another owner, and a call that
// identifies no entry chooses among the entries that record the user. A
// call that names no user reads no stored login of a user entry: only the
// plugin's own login entries, and only while token reuse is on.
func lookupStoredLogin(cfg *config.Config, store CredentialReader, server, name, clusterID string, shim bool, resolved entryChoice, user userCheck) StoredLogin {
	identified, err := identifyEntry(cfg, server, name, clusterID, shim)
	if err != nil {
		return StoredLogin{Outcome: LookupRefused, Err: err, identifiedErr: true}
	}
	if resolved.known && resolved.name != identified {
		return StoredLogin{Outcome: LookupRefused, Err: configChangedError(resolved.name, identified), identifiedErr: true}
	}
	// A plugin login entry records the user it holds the login of, like any
	// named entry, but is read only while token reuse is on.
	if s, found := cfg.Servers[identified]; found && identified != "" && (s.Provenance != clierr.ProvenanceExecLogin || cfg.TokenReuse) {
		user.entry, user.entryUser, user.entryAuthConfig = identified, s.TokenUserID, s.TokenAuthConfig
	}
	sc, ok, noPlugin, err := storedTokenForServer(cfg, store, server, identified, user)
	switch {
	case errors.Is(err, errLookupRefused):
		return StoredLogin{Outcome: LookupRefused, Identified: identified, Err: err, entryUser: user.entryUser, entryAuthConfig: user.entryAuthConfig}
	case err != nil:
		return StoredLogin{Outcome: LookupReadFailed, Identified: identified, Err: err, entryUser: user.entryUser, entryAuthConfig: user.entryAuthConfig}
	case !ok:
		// A plugin login entry the --name identifies has no fallback, and
		// the plugin-created login would write it: one that records
		// another owner is refused rather than written over.
		if s := cfg.Servers[identified]; identified != "" && cfg.TokenReuse && s.Provenance == clierr.ProvenanceExecLogin {
			switch {
			case user.otherOwner(s.TokenUserID):
				return StoredLogin{Outcome: LookupRefused, Identified: identified, Err: user.entryOwnerRefused(cfg, identified, s.TokenUserID, true, false)}
			case user.otherAuthConfig(s.TokenAuthConfig):
				return StoredLogin{Outcome: LookupRefused, Identified: identified, Err: user.entryAuthConfigRefused(cfg, identified, s.TokenAuthConfig, true, false)}
			}
		}
		if n := unusableEntryAtServer(cfg, server); n != "" && !usableEntryAtServer(cfg, server) {
			// The server the call names is only the host read from the URL of an
			// entry that cannot be used: the call is refused, and never signs in
			// at that host. With a usable entry registered at the server, the
			// call goes on to that entry's sign-in.
			return StoredLogin{Outcome: LookupRefused, Identified: identified, Err: unusableEntryError(cfg, n, server, clusterID, false)}
		}
		return StoredLogin{Outcome: LookupNone, Identified: identified, entryUser: user.entryUser, entryAuthConfig: user.entryAuthConfig, noPluginLogin: noPlugin}
	}
	plugin := sc.entry.Provenance == clierr.ProvenanceExecLogin
	// Only the identified entry's own credential can come with another
	// owner or auth config: the entries chosen by owner and the fallback
	// record the user, and the auth config or none. The owner is checked
	// first.
	if owner := sc.entry.TokenUserID; user.otherOwner(owner) {
		return StoredLogin{Outcome: LookupRefused, Identified: identified, Err: user.entryOwnerRefused(cfg, sc.name, owner, plugin, true)}
	}
	if recorded := sc.entry.TokenAuthConfig; user.otherAuthConfig(recorded) {
		return StoredLogin{Outcome: LookupRefused, Identified: identified, Err: user.entryAuthConfigRefused(cfg, sc.name, recorded, plugin, true)}
	}
	return StoredLogin{Outcome: LookupAnswered, Identified: identified, Entry: sc.name, PluginEntry: plugin, cred: sc, entryUser: user.entryUser, entryAuthConfig: user.entryAuthConfig}
}
