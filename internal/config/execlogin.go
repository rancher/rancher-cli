package config

import (
	"fmt"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// ExecLoginPrefix is the reserved entry-name prefix of a plugin login entry.
// auth login refuses profile names under it, the same way it refuses
// LegacyCachePrefix, so provenance cannot be spoofed by a hand-picked
// name; the persisted provenance field, not the name, is authoritative.
const ExecLoginPrefix = "exec-login-"

// IsExecLoginEntryName reports whether name lies in the reserved namespace.
func IsExecLoginEntryName(name string) bool { return strings.HasPrefix(name, ExecLoginPrefix) }

// EntryLabel names a stored entry the way messages do: "profile 'name'", or
// "kubectl login 'name'" for a name under ExecLoginPrefix.
func EntryLabel(name string) string {
	return EntryKind(name) + " " + clierr.ShellQuote(name)
}

// EntryKind is the noun messages use for the stored entry name: "profile",
// or "kubectl login" for a name under ExecLoginPrefix.
func EntryKind(name string) string {
	if IsExecLoginEntryName(name) {
		return "kubectl login"
	}
	return "profile"
}

// ExecLoginEntryName derives the plugin login entry's name from the
// canonical server URL: the prefix, the host, and -<port> when the URL
// names one, with colons replaced by dashes so an IPv6 literal yields a
// plain label. A collision with a different-URL entry is resolved by the
// persistence primitive with a numeric suffix.
func ExecLoginEntryName(canonicalURL string) string {
	return clierr.HostEntryName(ExecLoginPrefix, canonicalURL)
}

// ExecLoginEntryNameFor is the name of the plugin login entry the plugin
// creates for a call with --user-id userID and --auth-provider authConfig:
// ExecLoginEntryName, a dash and the user id, and a dash and the auth
// config, so one server holds one such entry per user and auth config. A
// call with --user-id and no auth config gets the name with the user id
// alone, and a call without --user-id ExecLoginEntryName itself.
func ExecLoginEntryNameFor(canonicalURL, userID, authConfig string) string {
	name := ExecLoginEntryName(canonicalURL)
	if userID == "" {
		return name
	}
	name += "-" + userID
	if authConfig == "" {
		return name
	}
	return name + "-" + authConfig
}

// ValidateEntryName rejects a server name reserved for the legacy token
// shim's cache slots, the exec plugin's cache slots of calls with
// --user-id, or the exec plugin's own login entries, and a profile name
// longer than the credential store can hold (auth login calls this before
// any probe or write). The exec plugin asks it too: a login it names as a
// remedy is one auth login accepts.
func ValidateEntryName(name string) *clierr.Error {
	switch {
	case IsLegacyCacheSlot(name):
		return clierr.New(clierr.CodeValidation,
			fmt.Sprintf("profile names starting with %q are reserved for the legacy token shim's cache slots; use a different name", LegacyCachePrefix))
	case IsUserIDCacheSlot(name):
		return clierr.New(clierr.CodeValidation,
			fmt.Sprintf("profile names starting with %q are reserved for the exec plugin's cache slots of calls with --user-id; use a different name", UserIDCachePrefix))
	case IsExecLoginEntryName(name):
		return clierr.New(clierr.CodeValidation,
			fmt.Sprintf("profile names starting with %q are reserved for kubectl logins; use a different name", ExecLoginPrefix))
	case len(name) > MaxProfileNameLength:
		return clierr.New(clierr.CodeValidation,
			fmt.Sprintf("the profile name has %d characters, and the credential store accepts at most %d; use a shorter name", len(name), MaxProfileNameLength))
	}
	return nil
}
