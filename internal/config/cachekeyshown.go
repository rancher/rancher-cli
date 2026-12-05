package config

import "strings"

// MisreadEntryURL is the URL of the first entry (by name) that holds an @
// after the host and whose host is the identity of server, and whether there is
// one. Any entry counts, whichever entry the record belongs to: a record of an
// earlier build names the host a URL was read as, and the record's own entry
// may be another one.
func MisreadEntryURL(cfg *Config, server string) (string, bool) {
	plain := DisplayServerURL(server)
	for _, name := range cfg.EntryNames() {
		if raw := cfg.Entry(name).URL; DisplayStoredRecordServer(raw, server) != plain {
			return raw, true
		}
	}
	return "", false
}

// MaskedCacheServer is the form of the server a cache record names that
// output may show, and whether it differs from the stored one: a server that is
// the identity of the URL of an entry that holds an @ after the host shows as
// unusable, because it is the start of a user name and password. A usable
// entry at the same identity does not unmask it here: a record cannot tell
// which of the entries its server was read from, and auth list-tokens, which
// chooses no entry, keeps the mask. A delete's result shows the server of a
// token record recorded on such a usable entry (Deletion.planCacheRecord).
func MaskedCacheServer(cfg *Config, server string) (string, bool) {
	if raw, masked := MisreadEntryURL(cfg, server); masked {
		return DisplayStoredRecordServer(raw, server), true
	}
	return DisplayServerURL(server), false
}

// MaskedCacheKey is key as output may show it: the server a key holds is
// replaced by its masked form, as Deletion.shownKeys does, and a key that
// holds no such server is returned as it is.
func MaskedCacheKey(cfg *Config, server, key string) string {
	shown, masked := MaskedCacheServer(cfg, server)
	if !masked {
		return key
	}
	return strings.Replace(key, CanonicalServerIdentity(server), shown, 1)
}
