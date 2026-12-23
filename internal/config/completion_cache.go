package config

import (
	"io"
	"os"
	"path/filepath"
	"time"

	"sigs.k8s.io/yaml"
)

// ReadOnlyCachedCreds returns all unexpired exec-credential cache entries of
// both cache files without pruning expired ones from disk: the names auth
// delete-token completion offers, which include the records not in use. A
// tokens-not-in-use.yaml that cannot be read adds nothing, so the records of
// token-cache.yaml are still offered. The existing ListCachedCreds prunes on
// read; this function is the strictly-read-only counterpart.
func ReadOnlyCachedCreds(dir string) ([]CachedCredInfo, error) {
	out, err := readCacheROFromFile(filepath.Join(dir, TokenCacheFile))
	if err != nil {
		return nil, err
	}
	notInUse, err := readCacheROFromFile(filepath.Join(dir, TokensNotInUseFile))
	if err != nil {
		return out, nil
	}
	return append(out, notInUse...), nil
}

// loadCacheMap reads and unmarshals token-cache.yaml at path. A missing
// file is an empty cache, not an error. Never writes to disk. Deliberately
// SILENT on loose permissions: completion paths read through here, and any
// stderr output would appear as a TAB candidate (the same rationale as
// ReadFileTokenSilent) - the shim's fast-path reader warns instead. The
// remaining readCache parity is intentional: no in-process mu (read-only),
// no expiry pruning (documented on ReadOnlyCachedCred), no cross-process
// flock (read-only; atomic-rename writes keep reads consistent).
func loadCacheMap(path string) (map[string]cachedCred, error) {
	b, err := readFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var m map[string]cachedCred
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// collectCacheEntries reads token-cache.yaml at path and returns conv's
// result for every unexpired entry, applying the shared per-entry rules
// (expiry skip, legacy name-from-key fallback) in the single, preallocated
// iteration both readers share. The bearer token is passed alongside the
// metadata inside the raw record; a conv that does not want the token
// simply ignores it, so tokens never propagate past the unmarshal on that
// path. The owner the server reported for a token the exec plugin created is
// copied beside the metadata, and CreatedForProfileUser compares it with the
// profile's user.
func collectCacheEntries[T any](path string, conv func(info CachedCredInfo, rec cachedCred) T) ([]T, error) {
	m, err := loadCacheMap(path)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]T, 0, len(m))
	for key, cred := range m {
		if !cred.Expiry.IsZero() && now.After(cred.Expiry) {
			continue
		}
		name := cred.Name
		if name == "" {
			name = key
		}
		out = append(out, conv(CachedCredInfo{
			Key:     key,
			Name:    name,
			Server:  cred.Server,
			Cluster: cred.Cluster,
			Expiry:  cred.Expiry,
			// Never the call's --user-id: it is no proof of who owns the token.
			TokenUserID: cred.TokenUserID,
		}, cred))
	}
	return out, nil
}

// readCacheROFromFile reads token-cache.yaml at path and returns unexpired
// entries. Bearer tokens never propagate past the unmarshal on this path.
func readCacheROFromFile(path string) ([]CachedCredInfo, error) {
	return collectCacheEntries(path, func(info CachedCredInfo, _ cachedCred) CachedCredInfo {
		return info
	})
}

// ReadOnlyCachedCred returns the detail of a single cache entry by key (its
// token and expiry, and the values that decide its state), reading
// token-cache.yaml directly without loading config.yaml and
// without pruning expired entries. Returns ErrNoToken when the entry is absent
// or expired. Used by the legacy token shim's fast-path probe so that a broken
// config.yaml can never block a warm cache hit.
//
// Expired shim slots are pruned only by store-backed readers (ListCachedCreds
// and the list-tokens/completion path) - a deliberate bounded-growth tradeoff
// for the config-free fast path: the shim's dominant invocation is a warm
// cache hit, and pruning requires a config.yaml read (for the store policy)
// that the fast path exists specifically to avoid.
//
// The returned notice (a loose-permission finding, at most once per path per
// process) is a standalone function's return value, not a buffered
// NoticeSource write - there is no store receiver here to buffer it on. The
// shim's caller appends a non-empty notice to Result.Warnings; it is fired
// regardless of hit or miss, since the permission check runs before the key
// lookup.
// anchor is what the record is judged against; a nil one, or one whose
// config could not be read, makes every record a miss. This path never
// deletes: it is read-only by contract, and the resolved path that
// follows a miss is where a record the reader can prove is not its own is
// cleaned up.
func ReadOnlyCachedCred(dir, key string, anchor *CacheAnchor) (detail CachedCredDetail, notice string, err error) {
	path := filepath.Join(dir, "token-cache.yaml")
	// Open once and use handle.Stat() for the permission warning so this
	// fast path - a fresh OS process on every kubectl exec-credential
	// refresh - pays a single syscall instead of two (os.ReadFile + os.Stat).
	f, err := openFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return CachedCredDetail{}, "", ErrNoToken
		}
		return CachedCredDetail{}, "", err
	}
	defer func() { _ = f.Close() }()

	// Notice on loose permissions like fileStore.readCache does - this is
	// the shim's dominant read path, and unlike the completion readers
	// sharing loadCacheMap, its stdout is not a TAB-completion candidate
	// list, so a notice here is safe to surface.
	if fi, serr := f.Stat(); serr == nil {
		notice = warnLoosePermFI(path, fi)
	}

	b, rerr := io.ReadAll(f)
	if rerr != nil {
		return CachedCredDetail{}, notice, rerr
	}
	var m map[string]cachedCred
	if uerr := yaml.Unmarshal(b, &m); uerr != nil {
		return CachedCredDetail{}, notice, uerr
	}
	cred, ok := m[key]
	if !ok {
		return CachedCredDetail{}, notice, ErrNoToken
	}
	if !cred.Expiry.IsZero() && time.Now().After(cred.Expiry) {
		return CachedCredDetail{}, notice, ErrNoToken
	}
	if !anchor.validFor(key, cred) {
		return CachedCredDetail{}, notice, ErrNoToken
	}
	return anchor.detailOf(cred), notice, nil
}

// ReadFileTokenSilent reads the login token of profile serverName from
// credentials.yaml WITHOUT calling warnLoosePerm. Used only on completion
// paths where any stderr output would appear as a TAB candidate. Only the
// profiles of a file of this version are read; anything else is no token.
// The token is used only while the binding stamp read after the read is the
// one cfg, the config the caller resolved serverName from, carries, as
// GetTokenFor judges a read of the file store: after the stamp moved the
// token may be a later login's under the same name. A nil cfg gives no
// token.
func ReadFileTokenSilent(dir string, cfg *Config, serverName string) string {
	path := CredentialsFilePath(dir)
	b, err := readFile(path)
	if err != nil || IsExecLoginEntryName(serverName) {
		return ""
	}
	c, err := parseCredentialsFile(path, b)
	if err != nil {
		return ""
	}
	tok := c.Profiles[serverName]
	if tok == "" || cfg == nil || checkBindingStampAfterGet(dir, cfg, serverName, true) != nil {
		return ""
	}
	return tok
}

// CachedCredEntry is CachedCredInfo with the bearer token included.
// Used on the completion path so the token is propagated through
// the first file read, avoiding a second parse of token-cache.yaml.
// CachedCredInfo is kept unchanged for its other callers.
type CachedCredEntry struct {
	CachedCredInfo
	Token string
	// record is the raw record this entry came from, kept so the binding
	// can be judged without a second parse.
	record cachedCred
}

// IsOwnCredentialOf reports whether the record was made from the named
// profile's own credential by a call whose --name identified that entry; such
// a record is bound to that entry alone.
func (e CachedCredEntry) IsOwnCredentialOf(profile string) bool {
	return e.record.Kind == recordOwnCredential && e.record.Identified == profile
}

// CreatedForProfileUser reports whether the exec plugin created the record's
// token (the record has a token reference) for the user the profile records,
// through the auth config the profile records. The owner is the user the
// server reported for the token. The record's auth config is the call's
// --auth-provider, and a call without --user-id records none. For a call with
// --user-id and --auth-provider the plugin checks the created token against
// that auth config before it writes the record. A record with no auth config
// says nothing about the auth config of its token. It is false for a profile
// with no recorded user or no recorded auth config.
func (e CachedCredEntry) CreatedForProfileUser(profileUserID, profileAuthConfig string) bool {
	return profileUserID != "" && e.record.TokenRef != nil && e.TokenUserID == profileUserID &&
		e.record.AuthConfig != "" && e.record.AuthConfig == profileAuthConfig
}

// ReadOnlyCachedCredsForClusterWithTokens returns unexpired entries matching
// serverHost and cluster, each including its bearer token. This allows a single
// token-cache.yaml read to supply both entry metadata and the token.
// Every entry is judged against the anchor, so a completion request never
// authenticates with a record made in another directory or for a login
// that has been replaced since. A nil anchor yields nothing.
func ReadOnlyCachedCredsForClusterWithTokens(dir, serverHost, cluster string, anchor *CacheAnchor) ([]CachedCredEntry, error) {
	all, err := readCacheROWithTokensFromFile(filepath.Join(dir, "token-cache.yaml"))
	if err != nil {
		return nil, err
	}
	var out []CachedCredEntry
	for _, e := range all {
		if e.Server == serverHost && e.Cluster == cluster && anchor.validFor(e.Key, e.record) {
			out = append(out, e)
		}
	}
	return out, nil
}

// readCacheROWithTokensFromFile reads token-cache.yaml and returns unexpired
// entries including their bearer tokens. Never writes to disk.
func readCacheROWithTokensFromFile(path string) ([]CachedCredEntry, error) {
	return collectCacheEntries(path, func(info CachedCredInfo, rec cachedCred) CachedCredEntry {
		return CachedCredEntry{CachedCredInfo: info, Token: rec.Token, record: rec}
	})
}
