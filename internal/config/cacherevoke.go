package config

import (
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// CacheRecordKind names the rule a cache record was written by, which
// says whose credential made it: the identified entry's own, another
// answer of a call that identified an entry, or a call that identified
// none. A record written in another shape has none.
type CacheRecordKind string

const (
	CacheRecordOwnCredential CacheRecordKind = recordOwnCredential
	CacheRecordIdentified    CacheRecordKind = recordIdentified
	CacheRecordServer        CacheRecordKind = recordServer
	CacheRecordOwner         CacheRecordKind = recordOwner
)

// CachedRecord is one exec-credential cache record as a delete that
// revokes its token reads it: the token, what the record names about it,
// and the entries its binding names.
type CachedRecord struct {
	Key string
	// File is the cache file the record is in: TokenCacheFile or
	// TokensNotInUseFile.
	File    string
	Token   string
	Expiry  time.Time
	Name    string
	Server  string
	Cluster string
	// TokenRef and TokenUserID name the token and its owner when the exec
	// plugin created it in the call that cached it.
	TokenRef    *clierr.TokenRef
	TokenUserID string
	Kind        CacheRecordKind
	// Identified is the entry the call's --name identified, empty for
	// none.
	Identified string
	// Entries is the list the record is bound to, in the order it was
	// written; Listed reports whether the record has one (a list may be
	// present and empty).
	Entries []string
	Listed  bool

	// bound is the record as stored, whose owner RecordsOwnerOf judges.
	bound cachedCred
}

func cachedRecordOf(key, file string, c cachedCred) CachedRecord {
	r := CachedRecord{Key: key, File: file, Token: c.Token, Expiry: c.Expiry, Name: c.Name, Server: c.Server, Cluster: c.Cluster,
		TokenUserID: c.TokenUserID, Identified: c.Identified, bound: c}
	if c.TokenRef != nil {
		ref := *c.TokenRef
		r.TokenRef = &ref
	}
	if c.Version == cacheRecordVersion {
		r.Kind = CacheRecordKind(c.Kind)
	}
	if c.Entries != nil {
		r.Listed = true
		for _, e := range *c.Entries {
			r.Entries = append(r.Entries, e.Name)
		}
	}
	return r
}

// NamesEntry reports whether the record's binding names entry: as the
// entry its call identified, or in its list.
func (r CachedRecord) NamesEntry(entry string) bool {
	return r.Identified == entry || slices.Contains(r.Entries, entry)
}

// CacheReadError is a cache file that could not be read or parsed: File
// names it (TokenCacheFile or TokensNotInUseFile).
type CacheReadError struct {
	File string
	Err  error
}

func (e *CacheReadError) Error() string { return "reading " + e.File + ": " + e.Err.Error() }
func (e *CacheReadError) Unwrap() error { return e.Err }

// HoldCachedCreds runs fn under the token-cache lock with every record of
// each cache file it could read, token-cache.yaml's first, each file's in
// key order, and the read error of each file it could not read, deleting
// nothing. fn runs whenever the lock is taken, with the store's mutex held,
// so it calls no store method; a config write is allowed, since the config
// lock, which a caller holds already, is the outer one. The hold returns
// fn's error or the lock's.
func (f *fileStore) HoldCachedCreds(fn func(recs []CachedRecord, unread []*CacheReadError) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.withCacheLock(func() error {
		var recs []CachedRecord
		var unread []*CacheReadError
		for _, file := range []struct {
			name string
			read func() (map[string]cachedCred, error)
		}{{TokenCacheFile, f.readCache}, {TokensNotInUseFile, f.readNotInUse}} {
			m, err := file.read()
			if err != nil {
				unread = append(unread, cacheFileError(file.name, err))
				continue
			}
			for _, key := range sortedKeys(m) {
				recs = append(recs, cachedRecordOf(key, file.name, m[key]))
			}
		}
		return fn(recs, unread)
	})
}

// DeleteCachedCredsIfUnchanged deletes, under the token-cache lock, each
// token of want wherever it now is: at its key, or, for a record with a
// token reference, under another key in either cache file, where a reader
// moved it since the plan read it. It
// reports the keys whose token it deleted, and the keys whose record now
// holds another token, which it leaves in place. A key whose token is in
// neither file is in neither list: a reader already removed it. A cache file
// that cannot be read fails the delete when a key of want may be in it and
// was not found in the other: token-cache.yaml may hold any key, and
// tokens-not-in-use.yaml only kept-token: keys. A file that cannot be read
// holds no moved copy, since a move reads both files.
func (f *fileStore) DeleteCachedCredsIfUnchanged(want map[string]string) (deleted, changed []string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	err = f.withCacheLock(func() error {
		inUse, ierr := f.readCache()
		notInUse, nerr := f.readNotInUse()
		files := []map[string]cachedCred{inUse, notInUse}
		touched := []bool{false, false}
		for _, key := range slices.Sorted(maps.Keys(want)) {
			tok := want[key]
			found, gone, server := false, false, ""
			for _, m := range files {
				if c, ok := m[key]; ok {
					found = true
					if c.Token != tok {
						changed = append(changed, key)
					} else {
						server = c.Server
					}
				}
			}
			for i, m := range files {
				for k, c := range m {
					// Under another key only a record with a token reference,
					// of the same server when the record at the key names one:
					// the token the CLI created is that record's alone, while a
					// stored login served as it is can be cached for several
					// clusters.
					if c.Token == tok && (k == key || c.TokenRef != nil && (server == "" || c.Server == server)) {
						delete(m, k)
						touched[i], gone = true, true
					}
				}
			}
			if found || gone {
				if gone {
					deleted = append(deleted, key)
				}
				continue
			}
			if ierr != nil {
				return cacheFileError(TokenCacheFile, ierr)
			}
			if nerr != nil && strings.HasPrefix(key, KeptTokenKeyPrefix) {
				return cacheFileError(TokensNotInUseFile, nerr)
			}
		}
		w := cacheWrite{reason: "planned by a revoke command"}
		if touched[0] {
			w.inUse = inUse
		}
		if touched[1] {
			w.notInUse = notInUse
		}
		return f.writeCacheFiles(w)
	})
	if err != nil {
		return nil, nil, err
	}
	return deleted, changed, nil
}

func (k *keyringStore) HoldCachedCreds(fn func([]CachedRecord, []*CacheReadError) error) error {
	return k.cache.HoldCachedCreds(fn)
}

func (k *keyringStore) DeleteCachedCredsIfUnchanged(want map[string]string) (deleted, changed []string, err error) {
	return k.cache.DeleteCachedCredsIfUnchanged(want)
}

func (s *execStore) HoldCachedCreds(fn func([]CachedRecord, []*CacheReadError) error) error {
	return s.cache.HoldCachedCreds(fn)
}

func (s *execStore) DeleteCachedCredsIfUnchanged(want map[string]string) (deleted, changed []string, err error) {
	return s.cache.DeleteCachedCredsIfUnchanged(want)
}

func (l *lazyStore) HoldCachedCreds(fn func([]CachedRecord, []*CacheReadError) error) error {
	s, err := l.backend()
	if err != nil {
		return err
	}
	return s.HoldCachedCreds(fn)
}

func (l *lazyStore) DeleteCachedCredsIfUnchanged(want map[string]string) (deleted, changed []string, err error) {
	s, err := l.backend()
	if err != nil {
		return nil, nil, err
	}
	return s.DeleteCachedCredsIfUnchanged(want)
}

// CacheRecordForServer reports whether a record's server is serverURL's
// canonical identity, the match a server's cache delete uses: a
// record carrying a full URL compares byte for byte with the identity, so
// http and https differ; a record carrying only a host (written before
// records carried a scheme) compares by canonical host under serverURL's
// scheme. A record with no server matches no server.
func CacheRecordForServer(recordServer, serverURL string) bool {
	identity := CanonicalServerIdentity(serverURL)
	if identity == "" || recordServer == "" {
		return false
	}
	if strings.Contains(recordServer, "://") {
		return recordServer == identity
	}
	scheme := "https"
	if u, err := url.Parse(identity); err == nil && u.Scheme != "" {
		scheme = strings.ToLower(u.Scheme)
	}
	return canonicalServerHost(scheme+"://"+recordServer) == canonicalServerHost(identity)
}

// InDeleteScope reports whether deleting entry's credential deletes rec:
// a record for entry's server whose binding names entry (as the entry its
// call identified, or in its list, under any cache binding id, so a record
// a racing writer left with an older id is included), or one that names
// entries and none of them exists any more: no entry can read it. A record
// whose binding names no entry at all (an empty list, no identified entry)
// belongs to the plugin's own sign-ins and is in no entry's scope, except an
// owner record, which is in the scope of a usable entry that records its
// owner: once an entry records the owner the record no longer matches and
// is not served. c is the config before the change.
func (c *Config) InDeleteScope(rec CachedRecord, entry string) bool {
	s, ok := c.LookupEntry(entry)
	if !ok || !CacheRecordForServer(rec.Server, s.URL) {
		return false
	}
	if rec.NamesEntry(entry) {
		return true
	}
	named := slices.Clone(rec.Entries)
	if rec.Identified != "" {
		named = append(named, rec.Identified)
	}
	if len(named) > 0 {
		return !slices.ContainsFunc(named, func(n string) bool { _, ok := c.LookupEntry(n); return ok })
	}
	return rec.Kind == CacheRecordOwner && c.RecordsOwnerOf(entry, rec)
}

// RecordsOwnerOf reports whether entry is a usable entry that records the
// owner of the owner record rec: the same test the record's binding lists
// its entries by (owned). A record of another kind has no owner to record.
func (c *Config) RecordsOwnerOf(entry string, rec CachedRecord) bool {
	s, ok := c.LookupEntry(entry)
	if !ok || rec.Kind != CacheRecordOwner || rec.bound.UserID == "" || !CacheRecordForServer(rec.Server, s.URL) || CheckServerURL(s.URL) != nil {
		return false
	}
	return c.owned(entry, rec.bound.UserID, rec.bound.AuthConfig)
}
