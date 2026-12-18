package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/credhelper"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/yamlwrite"
	"sigs.k8s.io/yaml"
)

const fileName = "config.yaml"

// LoginHintFor returns the `rancher auth login <name>` command for name - the
// concrete login hint every not-logged-in outcome below emits when (and only
// when) a name is known. A name in the exec plugin's own login entry
// namespace gets none (ok is false): auth login refuses it, and a hint is a
// command that runs. A name that cannot be printed gives a command that is
// left out; set it as the hint with WithHintCommand.
func LoginHintFor(name string) (cmd clierr.Command, ok bool) {
	if IsExecLoginEntryName(name) {
		return clierr.Command{}, false
	}
	return clierr.NewCommand(LoginWords).Arg(name), true
}

// RefusedLoginHint returns the command that gets a new token for entry name,
// whose stored token the server refused. A login made through an auth config
// whose name the CLI recorded gets `--auth-provider` with that name. Every
// other stored login gets `--token-stdin`, which reads a pasted API token and
// needs no terminal. A login entry of the exec plugin, or an entry the exec
// plugin created, gets no command (ok is false): auth login refuses it. When
// the name or the auth config name cannot be printed in a command, the command
// is left out.
func RefusedLoginHint(name string, s Server) (cmd clierr.Command, ok bool) {
	login, ok := LoginHintFor(name)
	if !ok || s.Provenance == clierr.ProvenanceExecLogin {
		return clierr.Command{}, false
	}
	switch s.Provenance {
	case clierr.ProvenanceDerived, clierr.ProvenanceLegacySession:
		if s.AuthConfig != "" {
			return login.FlagValue("--auth-provider", s.AuthConfig), true
		}
	}
	return login.Flag("--token-stdin"), true
}

// withLoginHint sets the login command for name as the hint of e; a name that
// gets no login hint leaves e without one.
func withLoginHint(e *clierr.Error, name string) *clierr.Error {
	if login, ok := LoginHintFor(name); ok {
		return e.WithHintCommand(login)
	}
	return e.WithHint("")
}

// The words of the remedy commands the shared credential and store-change
// code names; each goes to clierr.NewCommand, which opens the command so the
// invocation that prints it can name its config directory.
const (
	// LoginWords logs in; LoginHintFor names the entry.
	LoginWords clierr.CommandWord = "auth login"
	// DeleteProfileWords removes a profile and its credentials; the profile
	// follows.
	DeleteProfileWords clierr.CommandWord = "auth delete-profile"
	// TokenReuseOffWords turns token reuse off.
	TokenReuseOffWords clierr.CommandWord = "config set-token-reuse off"
	// StatusWords reports the directory's state, a store change's included:
	// the hint of every error about a store change that no other command
	// fixes, since its report shows the change record, what is left and why it
	// stopped.
	StatusWords clierr.CommandWord = "config status"
)

// LogoutHintFor is the command that logs out entry name.
func LogoutHintFor(name string) clierr.Command {
	return clierr.NewCommand("auth logout").Arg(name)
}

// SaveServerCA is the command that saves a CA for the profiles at the
// server of profile name, without its CA flag: the caller adds CAFileFlag
// beside the text that says what <file> is. ok is false for a kubectl login:
// no command saves its CA.
func SaveServerCA(name string) (save clierr.Command, ok bool) {
	if IsExecLoginEntryName(name) {
		return clierr.Command{}, false
	}
	return clierr.NewCommand(SetServerCAWords).Arg(name), true
}

// PluginLoginRemoval is the remedy that removes kubectl login name:
// auth delete-profile, which revokes the tokens the CLI created, deletes its
// credential and removes the entry.
func PluginLoginRemoval(name string) clierr.Command {
	return clierr.NewCommand(DeleteProfileWords).Arg(name)
}

// ErrNotLoggedIn builds the standard not-logged-in error for callers that
// HAVE the loaded config and can see stored servers: the default profile is
// empty, dangling, or (after a logout, which never touches the default)
// simply credential-less, but profiles survive either way, so the answer to
// "am I logged in" is "no - and here is the shortcut back", never a hint
// that implies a blank machine. With no profile and no plugin login it falls
// back to the blank-machine wording, which is then accurate.
func (c *Config) ErrNotLoggedIn() *clierr.Error {
	profiles, pluginLogins, withCA := c.KnownEntries()
	dangling := ""
	if _, ok := c.Profiles[c.DefaultProfile]; c.DefaultProfile != "" && !ok {
		dangling = c.DefaultProfile
	}
	return ErrNoServerFor(profiles, pluginLogins, withCA, dangling)
}

// KnownEntries is the URL of every profile and of every plugin login, by
// name, and the names of the entries that save a CA.
func (c *Config) KnownEntries() (profiles, pluginLogins map[string]string, withCA map[string]bool) {
	profiles = make(map[string]string, len(c.Profiles))
	pluginLogins = make(map[string]string, len(c.PluginLogins))
	withCA = map[string]bool{}
	for n, s := range c.Profiles {
		profiles[n] = s.URL
		if s.CA != "" {
			withCA[n] = true
		}
	}
	for n, s := range c.PluginLogins {
		pluginLogins[n] = s.URL
		if s.CA != "" {
			withCA[n] = true
		}
	}
	return profiles, pluginLogins, withCA
}

// InlineCAHolder names where a CA carried inline (a PEM, not a path) comes
// from: the login remedies of internal/token and ErrNotLoggedInFor say it
// before the login command, which needs the CA from a file its --cacert flag
// names.
func InlineCAHolder(src CASource) string {
	switch {
	case src.Kind == CASourceVariable:
		return EnvCACert + " carries the CA inline"
	case src.Kind == CASourceEntry && src.Entry != "":
		return EntryLabel(src.Entry) + " carries the CA inline in config.yaml"
	case src.Kind == CASourceLoginFlag:
		return "the --cacert of this login carries the CA inline"
	}
	return "this exec block carries the CA inline"
}

// ErrNotLoggedInFor is ErrNotLoggedIn's core over name→URL maps, usable by
// callers that carry Effective.KnownProfiles instead of a loaded Config
// (kube.RESTConfig - the shared client factory behind nearly every server
// command). Exact zero/one/many outcomes: zero known servers puts onboarding
// guidance in the message BODY with no machine hint (neither a name nor a
// URL is known, so nothing here is a real value to interpolate); exactly one
// gets a concrete quoted login hint; more than one lists every name as a
// selectable candidate plus body guidance, again with no template hint - a
// rewritten constructor cannot adopt the executable-hint contract and keep a
// placeholder form. withCA names the entries that save a CA: the login the
// message gives for the plugin login's server then adds the CA it needs, and
// drops the hint, which would not run as written.
func ErrNotLoggedInFor(profiles, pluginLogins map[string]string, withCA map[string]bool) *clierr.Error {
	return ErrNoServerFor(profiles, pluginLogins, withCA, "")
}

// ErrNoServerFor is ErrNotLoggedInFor for a directory whose default names no
// profile: dangling is the name the default has, "" for a default that is
// empty. A directory with at least one profile gets NO_DEFAULT_PROFILE (the
// CLI never picks one, even when one is left); a directory with no profile,
// with plugin logins or with nothing, gets NOT_LOGGED_IN.
func ErrNoServerFor(profiles, pluginLogins map[string]string, withCA map[string]bool, dangling string) *clierr.Error {
	if len(profiles) > 0 {
		return errNoDefaultProfile(slices.Sorted(maps.Keys(profiles)), dangling)
	}
	if len(pluginLogins) == 0 {
		return clierr.New(clierr.CodeNotLoggedIn,
			"not logged in and no "+EnvURL+" set; <url> is the address of your Rancher server; create a profile with: "+clierr.Rancher+" auth login --url <url>")
	}
	names := slices.Sorted(maps.Keys(pluginLogins))
	if len(names) == 1 {
		// auth login refuses the name; a login under the name derived
		// from the server's host and port reaches the same server. The
		// name is given, since auth login derives none from an IPv6
		// address; it is free, the plugin login being the only entry, and
		// has no leading dash, which would read as a flag ([::1]).
		url := pluginLogins[names[0]]
		name := strings.TrimLeft(clierr.HostEntryName("", url), "-")
		msg := "not logged in - the config directory has no profile; its only login, " +
			clierr.ShellQuote(names[0]) + ", is a kubectl login, and auth login does not accept its name; "
		if _, err := credhelper.CheckServerURL(url); err != nil {
			// No command can name an unusable URL: the text says how to
			// repair the entry instead.
			return clierr.New(clierr.CodeNotLoggedIn, msg+EntryOrigin(names[0]).Text(err))
		}
		if withCA[names[0]] {
			login := clierr.NewCommand(LoginWords).Arg(name).FlagValue("--url", url).FlagText(CAFileFlag)
			return clierr.New(clierr.CodeNotLoggedIn, clierr.Text(msg+InlineCAHolder(CASource{Kind: CASourceEntry, Entry: names[0]})+
				" and --cacert needs a file; "+CAFileMeaning,
				clierr.Lead("; create a profile with: "), login))
		}
		login := clierr.NewCommand(LoginWords).Arg(name).FlagValue("--url", url)
		return clierr.New(clierr.CodeNotLoggedIn, clierr.Text(msg, clierr.Lead("create a profile with: "), login)).
			WithHintCommand(login)
	}
	newLogin := clierr.NewCommand(LoginWords).Placeholder("<new-name>").FlagText(" --url <url>")
	return clierr.New(clierr.CodeNotLoggedIn, clierr.Text("not logged in - the config directory has no profile, only kubectl logins, and auth login does not accept their names; <new-name> stands for a name of your choice and <url> for the address of your Rancher server",
		clierr.Lead("; create a profile with: "), newLogin))
}

// errNoDefaultProfile is the NO_DEFAULT_PROFILE error for a directory whose
// profiles are profiles, sorted, and whose default is empty or names no
// profile. Its remedies come in the order that writes nothing first:
// --profile or RANCHER_CLI_PROFILE, then the two commands that set the
// default.
func errNoDefaultProfile(profiles []string, dangling string) *clierr.Error {
	msg := "no default profile"
	if dangling != "" {
		msg = "no default profile: the default is " + clierr.ShellQuote(dangling) + ", and no profile has that name"
	}
	shown := profiles[:min(len(profiles), clierr.CandidateLimit)]
	cands := make([]clierr.Candidate, 0, len(profiles))
	for _, n := range profiles {
		cands = append(cands, clierr.Candidate{ID: n, Name: n})
	}
	list := strings.Join(shown, ", ")
	if len(profiles) > len(shown) {
		list += fmt.Sprintf(" and %d more", len(profiles)-len(shown))
	}
	var set, login clierr.Command
	var use string
	if len(profiles) == 1 {
		msg += "; the only profile is " + clierr.ShellQuote(profiles[0])
		use = ""
		if frag, ok := clierr.ProfileFragment(profiles[0]); ok {
			use = "; name it with " + frag + " or set " + EnvProfile + " to " + clierr.ShellQuote(profiles[0])
		} else if clierr.ProfileNameIsFlagSpelling(profiles[0]) {
			use = "; --profile cannot name it, because its name is also a flag of the CLI"
		}
		set = clierr.NewCommand("auth set-default-profile").Arg(profiles[0])
		login = clierr.NewCommand(LoginWords).Arg(profiles[0]).Flag("--default")
	} else {
		msg += "; the profiles are " + list
		use = "; name one with --profile <name> or set " + EnvProfile + " to <name>"
		set = clierr.NewCommand("auth set-default-profile").Placeholder("<name>")
		login = clierr.NewCommand(LoginWords).Placeholder("<name>").Flag("--default")
	}
	return clierr.New(clierr.CodeNoDefaultProfile, clierr.Text(msg+use,
		clierr.Lead("; or make it the default with: "), set, clierr.Lead("; or: "), login)).
		WithCandidatesCut(cands, clierr.CandidateLimit)
}

// CompletionConfig holds the shell-completion preferences written by
// `config set-completion`.
type CompletionConfig struct {
	// Network enables live resource-name completion over the Rancher API.
	// Default false; set via `config set-completion --network true`.
	Network bool `json:"network,omitempty"`
	// Timeout is the whole-request budget per TAB invocation stored as a
	// plain-text duration string (e.g. "500ms", "1s"). Using string avoids
	// time.Duration's YAML marshal as integer nanoseconds.
	// Parsed and clamped by EffectiveCompletionTimeout; hand-edited values
	// outside [1ms, 2s] are clamped at use, not at write.
	Timeout string `json:"timeout,omitempty"`
}

const (
	// CompletionTimeoutDefault is the effective timeout when Timeout is empty
	// or unparseable.
	CompletionTimeoutDefault = 500 * time.Millisecond
	// CompletionTimeoutMax is the hard cap for per-TAB HTTP budgets.
	CompletionTimeoutMax = 2 * time.Second
)

// EffectiveCompletionTimeout returns the per-TAB HTTP budget from cfg,
// applying default/floor/cap semantics:
//   - empty or unparseable → CompletionTimeoutDefault (500ms)
//   - ≤ 0 → CompletionTimeoutDefault (floor non-positive)
//   - > CompletionTimeoutMax → CompletionTimeoutMax (2s cap)
//
// Called by both the set-completion command and TAB dispatch so hand-edited
// values in config.yaml are always clamped at use.
func EffectiveCompletionTimeout(cfg *Config) time.Duration {
	d, _, _ := CompletionTimeoutWithRaw(cfg)
	return d
}

// CompletionTimeoutWithRaw returns the effective timeout, the raw configured
// string, and whether the raw value diverges from the effective (clamped,
// defaulted, or unparseable). Computed in one resolution so the effective and
// divergence sides can never disagree. `config status` reports this triple;
// EffectiveCompletionTimeout is the value-only form every other path uses.
func CompletionTimeoutWithRaw(cfg *Config) (effective time.Duration, raw string, diverges bool) {
	if cfg == nil || cfg.Completion.Timeout == "" {
		return CompletionTimeoutDefault, "", false
	}
	raw = cfg.Completion.Timeout
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return CompletionTimeoutDefault, raw, true
	}
	if d > CompletionTimeoutMax {
		return CompletionTimeoutMax, raw, true
	}
	return d, raw, false
}

// SupersededToken is a CLI-created token an entry no longer holds the
// credential for; see clierr.SupersededToken.
type SupersededToken = clierr.SupersededToken

// Server is a Rancher endpoint (secrets live in the credential store, not here).
type Server struct {
	URL string `json:"url"`
	CA  string `json:"ca,omitempty"`
	// CAFingerprint is the SHA-256 fingerprint (lowercase hex, see
	// tlstrust.Fingerprint) of the certificate a guided-trust consent
	// accepted for CA. It exists only while CA is exactly that single
	// certificate: the trust-prompt write and its rollback set it to the
	// accepted certificate's fingerprint, and the CA-only update and the URL
	// change clear it.
	CAFingerprint string `json:"caFingerprint,omitempty"`
	// CAFromEnvironment records, for an entry with no CA, that the last
	// auth login connected with RANCHER_CLI_CACERT: the server needs that CA
	// and the entry does not save it. It is never set while CA is set, is
	// cleared by a login that connected without the variable and by every
	// write that replaces or clears CA, and records only that fact, never
	// the variable's value. Revokes use the variable for such an entry.
	CAFromEnvironment bool `json:"caFromEnvironment,omitempty"`
	// SignedInWithSkipVerify is true on an exec plugin login entry whose
	// current login was signed in with rancher token --skip-verify and that
	// saves no CA. The plugin reuses that login without verifying the
	// server, and only for a call that passes --skip-verify. It describes
	// the entry's current login: every login write sets or clears it. A CA
	// write does not change it; while the entry has a CA the field is not
	// read.
	SignedInWithSkipVerify bool `json:"signedInWithSkipVerify,omitempty"`
	// Provenance says who created the stored login credential and therefore
	// who may revoke it. Absent on entries written before provenance was
	// persisted; those read as user entries.
	Provenance clierr.Provenance `json:"provenance,omitempty"`
	// TokenRef names the stored credential's server-side token, read only by
	// revocation. Missing or malformed means "cannot revoke by name".
	TokenRef *clierr.TokenRef `json:"tokenRef,omitempty"`
	// User is the token's owner as the create response reported it, or, for
	// a pasted token, as auth login's SelfSubjectReview reported it; the zero
	// value when no response carried one (a SAML legacy credential, or a
	// pasted token stored with --no-verify).
	User User `json:"user,omitzero"`
	// AuthConfig is the name of the auth config the token was made
	// through, as the principal of a token create response named it: the
	// prefix of the principal's name. Empty when no response carried one (a
	// pasted token, a v3 token, a login made before it was recorded); the
	// first token the exec plugin creates from the login for a call that
	// names an auth config records it.
	AuthConfig string `json:"authConfig,omitempty"`
	// CredentialExpiresAt is the server-reported expiry, for display only:
	// serving a token is decided by the server's answer, never by this.
	CredentialExpiresAt string `json:"credentialExpiresAt,omitempty"`
	// SupersededTokens are the CLI-created tokens earlier logins to this
	// entry left live; each is retired when a same-owner login replaces the
	// credential, or listed until then.
	SupersededTokens []SupersededToken `json:"supersededTokens,omitempty"`
	// LoggedOutAt is stamped by auth logout and auth delete-profile, which
	// clear TokenRef in the same write: the entry then holds no login, and
	// the token the logout deleted, when the CLI created and named it, is
	// one of SupersededTokens until it is revoked. Every login clears the
	// stamp. An entry an earlier version logged
	// out keeps its TokenRef beside the stamp: that names a live token with
	// no local credential, which config status lists like a superseded
	// record without reading the store.
	LoggedOutAt string `json:"loggedOutAt,omitempty"`
	// CacheBindingID says which exec-credential cache records belong to
	// this entry's current credential. It is a random value, advanced by
	// the first config write of every change of the entry's credential,
	// before any of it is written or deleted, so a record made from the
	// previous credential is a miss rather than a credential served for a
	// user this entry no longer holds.
	CacheBindingID string `json:"cacheBindingId,omitempty"`
	// CacheWritesPaused is set by that same first write and says the
	// change has not finished: no exec-credential cache record is written
	// for the entry until it is cleared. PauseLocked is a change made under
	// the config lock, PauseNoLock one made with RANCHER_CLI_CONFIG_NO_LOCK;
	// any other value reads as paused too.
	CacheWritesPaused string `json:"cacheWritesPaused,omitempty"`
}

// UserKindUser is the kind of a Rancher user: a user id of the form u-...
const UserKindUser = "user"

// User is the Rancher user a stored login belongs to: its kind, its id and
// its login name. Kind is UserKindUser for every user this build records; a
// new kind comes with a new config.yaml version, never under version 2. Name
// is the login name auth login recorded as the server reported it: display
// text that never selects or checks anything.
type User struct {
	Kind string `json:"kind,omitempty"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// UserByID is the user with the id id, of kind UserKindUser; the zero User
// for an empty id, which is a user that is not known.
func UserByID(id string) User {
	if id == "" {
		return User{}
	}
	return User{Kind: UserKindUser, ID: id}
}

// WithID is the user with the id id: u itself when it already has that id,
// so a login name another build recorded stays, else UserByID(id).
func (u User) WithID(id string) User {
	if id != "" && u.ID == id {
		return u
	}
	return UserByID(id)
}

// The values of CacheWritesPaused a change writes.
const (
	PauseLocked = "locked"
	PauseNoLock = "noLock"
)

// Paused reports whether the entry's exec-credential cache writes are
// paused.
func (s Server) Paused() bool { return s.CacheWritesPaused != "" }

// CLICreated reports whether a CLI login created the entry's current
// token: the provenance is derived, legacySession, or execLogin. A token
// the user pasted (userSupplied, or no provenance at all) is not ours to
// revoke, however the entry came to hold superseded records.
func (s Server) CLICreated() bool {
	switch s.Provenance {
	case clierr.ProvenanceDerived, clierr.ProvenanceLegacySession, clierr.ProvenanceExecLogin:
		return true
	}
	return false
}

// CLIOwned reports whether the entry's current token was created by the
// CLI and is named: a TokenRef is present to revoke it by.
func (s Server) CLIOwned() bool { return s.CLICreated() && s.TokenRef != nil }

// HoldsCLITokens reports whether the durable surfaces list this entry: it
// names a CLI-created token (an earlier version's logout leaves one beside
// its LoggedOutAt stamp), it holds a login the CLI created without naming
// its token (reported as "cannot revoke by name", never hidden), or it
// carries superseded records. An entry logged out with its TokenRef
// cleared is listed for its records only; a SAML legacy entry, whose token
// was never named, is not listed once logged out - the logout reported
// that token once.
func (s Server) HoldsCLITokens() bool {
	return s.CLIOwned() || (s.CLICreated() && s.LoggedOutAt == "") || len(s.SupersededTokens) > 0
}

// Clone returns a copy sharing no storage with s, for snapshots.
func (s Server) Clone() Server {
	c := s
	if s.TokenRef != nil {
		ref := *s.TokenRef
		c.TokenRef = &ref
	}
	c.SupersededTokens = slices.Clone(s.SupersededTokens)
	for i, r := range c.SupersededTokens {
		if r.LastAttempt != nil {
			la := *r.LastAttempt
			c.SupersededTokens[i].LastAttempt = &la
		}
	}
	return c
}

// OwnerState is how a superseded record's owner compares with the entry's
// current owner. Derived at display time, never persisted.
type OwnerState string

const (
	OwnerSame      OwnerState = "sameOwner"
	OwnerDifferent OwnerState = "differentOwner"
	OwnerUnknown   OwnerState = "unknownOwner"
)

// RecordOwnerState compares a record's owner with the current credential's:
// same only when both are known and equal; an empty owner on either side is
// unknown, because a delete with the wrong bearer answers NotFound for a
// live token and must never be attempted on a guess.
func RecordOwnerState(rec SupersededToken, currentUserID string) OwnerState {
	switch {
	case rec.UserID == "" || currentUserID == "":
		return OwnerUnknown
	case rec.UserID == currentUserID:
		return OwnerSame
	default:
		return OwnerDifferent
	}
}

// Config is the on-disk CLI configuration. Beyond profiles, plugin logins
// and per-machine preferences it holds exactly one piece of session state:
// the default profile. Scope (cluster, project) is never persisted - every
// command takes it per invocation.
type Config struct {
	// Version is the version of the file: ConfigVersion, set by Write. Load
	// reads the version before anything else and refuses a file of another
	// version.
	Version FileVersion `json:"version"`
	// DefaultProfile names the profile a run uses when it names none.
	DefaultProfile string `json:"defaultProfile,omitempty"`
	// Profiles are the logins auth login creates, one user on one server
	// each, by name.
	Profiles map[string]Server `json:"profiles,omitempty"`
	// PluginLogins are the logins the exec plugin keeps with token reuse on,
	// by name; every name starts with ExecLoginPrefix.
	PluginLogins    map[string]Server `json:"pluginLogins,omitempty"`
	CredentialStore string            `json:"credentialStore,omitempty"`
	// ReadOnly is one of the three OR'd sources (config/env/flag) that put a
	// session into read-only mode - see runtime.IO.ReadOnly. One-way: there
	// is no per-invocation override to turn this back off from here. Unlike
	// the --read-only flag, which local commands refuse, this source leaves
	// local commands usable.
	ReadOnly bool `json:"readOnly,omitempty"`
	// TokenReuse lets auth get-token create and use one plugin-created login
	// credential per server instead of a per-cluster interactive login.
	// Default off; set via `config set-token-reuse`. Governs only entries
	// whose provenance is execLogin.
	TokenReuse bool `json:"tokenReuse,omitempty"`
	// Telemetry is the text of the telemetry key: only "true" and "false"
	// count, and YAML's own boolean forms arrive as those texts. Any other
	// text is kept as written (nothing here rewrites it) and leaves recording
	// at its default. Nil means the key is absent. Set by `telemetry on` and
	// `telemetry off`.
	Telemetry *string `json:"telemetry,omitempty"`
	// Completion holds per-machine completion preferences (not user config -
	// live completion is inherently machine-dependent). Stored inline in
	// config.yaml for discoverability; see `config set-completion`.
	// No omit tag: the block is written even when empty so it stays visible.
	Completion CompletionConfig `json:"completion"`
	// BindingStamp is the value cachebinding-stamp held when this file was
	// written. A cache reader compares it with the file before and after
	// its own work, so a load that was overtaken by a login cannot judge a
	// record against entries that have since moved. A stored credential
	// read (a credential helper's, the keychain's or the file store's)
	// compares it with the file after the read, so a token of a login that
	// replaced the profile is never used for the profile this file records.
	// Written by the config write itself, never by hand.
	BindingStamp string `json:"bindingStamp,omitempty"`
	// CredentialTransitionID names the credential store change this
	// directory has in flight. It is what activates the manifest file:
	// the file is written before the new credential commits and is inert
	// until a config write names its id, so a login that fails before
	// that write leaves nothing to finish. Written by the login, cleared
	// by the first config write after the last step completes.
	CredentialTransitionID string `json:"credentialTransitionId,omitempty"`

	path string
	// reading is how this config was read: ReadForPlugin when LoadForPlugin
	// built it, else ReadStrict. A function that reloads the file for a
	// caller holding this config reloads it the same way.
	reading Reading
	// ignoredFile marks the empty config LoadForPlugin gives the exec plugin in
	// place of a config.yaml of another version. It has no path and cannot be
	// written.
	ignoredFile bool
	// ignored is the version refusal every command gives that file, and
	// ignoredPath its path; both are unset unless ignoredFile is.
	ignored     *VersionError
	ignoredPath string
	// loadedInputs is what this config was read with of the inputs a cache
	// record is judged against, or nil for one built in memory. Write
	// compares against it to decide whether the directory needs a fresh
	// binding stamp; a nil baseline is treated as changed, because nothing
	// is known about what was there before.
	loadedInputs *recordInputs
	// unknownKeys are the top-level keys of the file this config was read
	// from that this build has no field for and keeps (see keptTopLevelKeys),
	// with their values as JSON. Write writes them back. Nil when there are
	// none.
	unknownKeys map[string]json.RawMessage
}

// FilePath returns the config-file path inside a config directory.
func FilePath(dir string) string { return filepath.Join(dir, fileName) }

// newConfig is an empty Config with both maps made.
func newConfig() *Config {
	return &Config{Profiles: map[string]Server{}, PluginLogins: map[string]Server{}}
}

// ParseConfig reads raw config.yaml bytes into a Config. The version comes
// first and alone, read as YAML with no decoding of the rest: a document
// that decodes to null is the empty config, as a missing file is; a mapping
// with no version key or an integer version other than ConfigVersion, or a
// version that is not an integer, is a *VersionError, whatever the rest
// holds; only a file of ConfigVersion has its body decoded. A file of
// ConfigVersion that still has a key only an earlier version writes (servers,
// currentServer), or a name in the map of the other kind, is a *BodyError. A
// file that is not YAML, or not a mapping, gets the error of the body decode.
// It also keeps the top-level keys of the file that Config has no field for
// and that a write can keep (keptTopLevelKeys), which Write writes back.
// Exported
// for callers that already hold the bytes (config edit's before/after
// restriction diff) and would otherwise have to round-trip through a temp
// file just to reuse Load.
func ParseConfig(b []byte) (*Config, error) {
	c := newConfig()
	dv, err := ReadDocumentVersion(b)
	if err != nil || dv.NotMapping {
		// The decode every earlier version made gives the error text a
		// file that is not YAML, or not a mapping, has always had.
		if derr := yaml.Unmarshal(b, &Config{}); derr != nil {
			return c, derr
		}
		if err != nil {
			return c, err
		}
		return c, errors.New("the file is not a YAML mapping")
	}
	if dv.Null {
		return c, nil
	}
	if !dv.Present || dv.NotInteger || dv.Version != ConfigVersion {
		ve := &VersionError{NotInteger: dv.NotInteger, ListsServers: slices.Contains(dv.Keys, "servers")}
		if dv.Present && !dv.NotInteger {
			ve.Found = &dv.Version
		}
		return c, ve
	}
	if i := slices.IndexFunc(dv.Keys, func(k string) bool { return k == "servers" || k == "currentServer" }); i >= 0 {
		return c, &BodyError{bodyText: dv.Keys[i] + ": only an earlier release of the CLI writes this key, and version 2 keeps profiles under the key profiles " +
			"and the default profile under the key defaultProfile; follow the upgrade steps in the release notes of this release"}
	}
	// The version is judged above; the body decode leaves it alone
	// (FileVersion).
	if err := yaml.Unmarshal(b, c); err != nil {
		return c, err
	}
	if text := misplacedEntryText(slices.Collect(maps.Keys(c.Profiles)), slices.Collect(maps.Keys(c.PluginLogins))); text != "" {
		return newConfig(), &BodyError{bodyText: text}
	}
	c.unknownKeys = keptTopLevelKeys(dv.entries)
	c.Version = ConfigVersion
	if c.Profiles == nil {
		c.Profiles = map[string]Server{}
	}
	if c.PluginLogins == nil {
		c.PluginLogins = map[string]Server{}
	}
	return c, nil
}

// BodyError is ParseConfig's refusal of a config.yaml of ConfigVersion whose
// body holds what no build of that version writes: a key only an earlier
// version writes, or a name in the map of the other kind. Only a hand edit
// makes such a file. Like VersionError it carries no path: In gives the
// refusal with the path of the file.
type BodyError struct{ bodyText string }

// Error names the key and what is wrong with it.
func (e *BodyError) Error() string { return e.bodyText }

// In is the VALIDATION refusal of the config.yaml at path, in the form of a
// parse error.
func (e *BodyError) In(path string) *clierr.Error {
	return clierr.New(clierr.CodeValidation, "parsing "+path+": "+e.bodyText).WithCause(e)
}

// misplacedEntryText names the first name, in sorted order, that sits in the
// section of the other kind: a name under ExecLoginPrefix in profiles, or one
// without it in pluginLogins. It is empty when every name is in the section
// of its kind. A name in both sections is in the wrong one in one of them.
// config.yaml and credentials.yaml share the two keys and this refusal.
func misplacedEntryText(profiles, pluginLogins []string) string {
	slices.Sort(profiles)
	for _, n := range profiles {
		if IsExecLoginEntryName(n) {
			return fmt.Sprintf("profiles: %q is a kubectl login's name (it starts with %s), and a kubectl login is kept under pluginLogins; move it there",
				n, ExecLoginPrefix)
		}
	}
	slices.Sort(pluginLogins)
	for _, n := range pluginLogins {
		if !IsExecLoginEntryName(n) {
			return fmt.Sprintf("pluginLogins: %q is not a kubectl login's name (every one starts with %s), and a profile is kept under profiles; move it there",
				n, ExecLoginPrefix)
		}
	}
	return ""
}

// Load reads a config file; a missing file yields an empty, usable Config,
// and so does a file whose YAML document decodes to null. A file of another
// version is refused (ParseConfig): CONFIG_VERSION for no version or
// another integer version, VALIDATION for a version that is not an integer.
//
// Every load reports itself to the operation observer, so the hot-path
// budget - no reader adds a config load, and the one reload a stale view
// costs adds exactly one - is asserted rather than assumed.
func Load(path string) (*Config, error) {
	if strictLoadHook != nil {
		strictLoadHook(path)
	}
	c, ve, err := loadFile(path)
	if ve != nil {
		return c, ve.In(path)
	}
	return c, err
}

// loadFile is the load both readings share: the config at path, or the
// *VersionError of a file of another version for the caller to judge, or
// the error of a file that cannot be read or parsed.
func loadFile(path string) (*Config, *VersionError, error) {
	observeIdentity("configload")
	c := newConfig()
	c.path = path
	b, err := readFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// A missing file has a known prior lookup - the empty one -
			// so the first write in a fresh directory stamps only if it
			// actually adds an entry.
			in := c.recordInputs()
			c.loadedInputs = &in
			return c, nil, nil
		}
		return c, nil, err
	}
	parsed, err := ParseConfig(b)
	if ve, ok := errors.AsType[*VersionError](err); ok {
		return c, ve, nil
	}
	if be, ok := errors.AsType[*BodyError](err); ok {
		return c, nil, be.In(path)
	}
	if err != nil {
		return c, nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	parsed.path = path
	in := parsed.recordInputs()
	parsed.loadedInputs = &in
	return parsed, nil, nil
}

// strictLoadHook is called by every Load, the strict reading, and by no load
// of the exec plugin's reading. Nil in production; a test of a plugin command
// sets it through SetStrictLoadHookForTest to fail on a strict load under that
// command.
var strictLoadHook func(path string)

// SetStrictLoadHookForTest installs the hook every Load calls. The calling test
// must not use t.Parallel(): the hook is a package-level seam.
func SetStrictLoadHookForTest(fn func(path string)) (restore func()) {
	prev := strictLoadHook
	strictLoadHook = fn
	return func() { strictLoadHook = prev }
}

// LoadAndStore parses config.yaml at dir and returns the loaded Config and
// a lazy credential store for it, with the strict reading of every command.
// takesSecrets is whether the command that opens the store takes secrets (its
// descriptor's SecretInput): such a command's store errors name where a value
// came from and never the value.
func LoadAndStore(dir string, takesSecrets bool) (*Config, CredStore, error) {
	return LoadAndStoreWith(ReadStrict, dir, "", takesSecrets)
}

// LoadAndStoreWith is LoadAndStore with the reading of the command that opens
// the directory: the CLI adapter's resolveDeps and the legacy token shim's
// cache miss load and open the store through it: a change to either step
// applies to both. stamp is the binding stamp read before this load, which the
// exec plugin's empty config carries (LoadForPlugin).
func LoadAndStoreWith(r Reading, dir, stamp string, takesSecrets bool) (*Config, CredStore, error) {
	cfg, err := r.Load(dir, stamp)
	if err != nil {
		return nil, nil, err
	}
	store, err := NewLazyStore(cfg, dir, takesSecrets)
	if err != nil {
		return nil, nil, err
	}
	return cfg, store, nil
}

// Write persists the config as 0600 YAML, creating the dir at 0700. It writes
// every top-level key of the file this config was read from that Config has no
// field for and that keptTopLevelKeys keeps, with its value, so a setting that
// a later version added survives; comments, unknown keys inside a profile or a
// kubectl login, and the spelling of values are not kept (Config.MarshalJSON).
// Write itself is lock-free: any COMMAND doing load-modify-write must run
// the whole span inside config.WithLock (the command sites' lock boundary
// tests are the enforcement point) - a direct load→Write from a new command
// reintroduces the concurrent lost-update the lock exists to prevent.
// A write that changes which profiles and plugin logins exist, which URL
// one answers for, which cache binding id, user or auth config one carries,
// or the token-reuse setting also advances the directory's binding stamp: the
// stamp file first, then this file carrying the same value, so a reader
// that saw the old stamp and then loaded the new config never judges a
// cache record against entries that have moved - it re-anchors on the
// newer stamp and judges once more instead. A failure between the two
// leaves them permanently disagreeing, so every reader in the directory
// pays that second look and still misses, on every invocation, until the
// next such write; the old value is never put back.
func (c *Config) Write() error {
	if c.path == "" {
		return fmt.Errorf("config path is empty")
	}
	c.keepKinds()
	c.Version = ConfigVersion
	inputs := c.recordInputs()
	stamped := c.loadedInputs == nil || !c.loadedInputs.equal(inputs)
	if stamped {
		stamp, serr := newBindingStamp()
		if serr != nil {
			return serr
		}
		if werr := writeBindingStamp(filepath.Dir(c.path), stamp); werr != nil {
			return werr
		}
		c.BindingStamp = stamp
	}
	b, err := yamlwrite.Marshal(c)
	if err != nil {
		return err
	}
	if err := atomicWriteFile(c.path, b, 0600); err != nil {
		return err
	}
	c.loadedInputs = &inputs
	return nil
}

// Path returns the file path this config was loaded from / writes to.
func (c *Config) Path() string { return c.path }

// dir is the directory this config was loaded from, or empty for one that
// names no file.
func (c *Config) dir() string {
	if c.path == "" {
		return ""
	}
	return filepath.Dir(c.path)
}

// SetPath overrides the write target.
func (c *Config) SetPath(p string) { c.path = p }

// DefaultProfileEntry resolves the profile the default names. A dangling
// default errors here, at use time - Load stays lenient so repair commands
// (auth set-default-profile, auth logout --all) can load and fix the file.
func (c *Config) DefaultProfileEntry() (string, Server, error) {
	if c.DefaultProfile == "" {
		return "", Server{}, c.ErrNotLoggedIn()
	}
	s, ok := c.Profiles[c.DefaultProfile]
	if !ok {
		return "", Server{}, c.ErrNotLoggedIn()
	}
	return c.DefaultProfile, s, nil
}

// kindOf is the map an entry of name belongs in: PluginLogins for a name
// under ExecLoginPrefix, Profiles for any other.
func (c *Config) kindOf(name string) *map[string]Server {
	if IsExecLoginEntryName(name) {
		return &c.PluginLogins
	}
	return &c.Profiles
}

// holder is the map of name's kind when it holds the entry name, else nil. A
// file with a name in the map of the other kind is refused when it is read
// (ParseConfig).
func (c *Config) holder(name string) *map[string]Server {
	own := c.kindOf(name)
	if _, ok := (*own)[name]; ok {
		return own
	}
	return nil
}

// LookupEntry is the profile or plugin login named name, and whether one
// exists.
func (c *Config) LookupEntry(name string) (Server, bool) {
	m := c.holder(name)
	if m == nil {
		return Server{}, false
	}
	return (*m)[name], true
}

// Entry is the profile or plugin login named name, or the zero Server when
// none exists.
func (c *Config) Entry(name string) Server {
	s, _ := c.LookupEntry(name)
	return s
}

// HasEntry reports whether a profile or plugin login is named name.
func (c *Config) HasEntry(name string) bool { return c.holder(name) != nil }

// SetEntry writes the entry name into the map of its kind (PluginLogins for
// a name under ExecLoginPrefix).
func (c *Config) SetEntry(name string, s Server) {
	m := c.kindOf(name)
	if *m == nil {
		*m = map[string]Server{}
	}
	(*m)[name] = s
}

// DeleteEntry removes the entry name from the map that holds it.
func (c *Config) DeleteEntry(name string) {
	if m := c.holder(name); m != nil {
		delete(*m, name)
	}
}

// Entries yields every profile and every plugin login with its name: the
// profiles first, then the plugin logins, each map in no set order.
func (c *Config) Entries() iter.Seq2[string, Server] {
	return func(yield func(string, Server) bool) {
		for n, s := range c.Profiles {
			if !yield(n, s) {
				return
			}
		}
		for n, s := range c.PluginLogins {
			if !yield(n, s) {
				return
			}
		}
	}
}

// EntryNames is the names of every profile and plugin login, sorted.
func (c *Config) EntryNames() []string {
	names := make([]string, 0, len(c.Profiles)+len(c.PluginLogins))
	for n := range c.Entries() {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// EntryCount is the number of profiles and plugin logins.
func (c *Config) EntryCount() int {
	n := 0
	for range c.Entries() {
		n++
	}
	return n
}

// keepKinds clears, before a write, the values a profile may not carry, so
// no write puts them on one: signedInWithSkipVerify describes a sign-in of
// the exec plugin, and the provenance execLogin names a credential the exec
// plugin created; both belong to a plugin login alone. No writer sets them
// on a profile; only a hand edit of the file does, and a profile read with
// the provenance execLogin would otherwise be listed among the exec plugin's
// own logins. A profile whose provenance is cleared here reads as holding a
// credential the CLI did not create, which no logout revokes.
func (c *Config) keepKinds() {
	for n, s := range c.Profiles {
		if !s.SignedInWithSkipVerify && s.Provenance != clierr.ProvenanceExecLogin {
			continue
		}
		s.SignedInWithSkipVerify = false
		if s.Provenance == clierr.ProvenanceExecLogin {
			s.Provenance = ""
		}
		c.Profiles[n] = s
	}
}
