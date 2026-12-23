package config

import (
	"context"
	"errors"
	"fmt"
	"github.com/rancher/rancher-cli/internal/clierr"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
	"github.com/rancher/rancher-cli/credhelper"
	"github.com/rancher/rancher-cli/internal/yamlwrite"
	"github.com/zalando/go-keyring"
)

// ErrNoToken indicates no credential is stored for the server.
var ErrNoToken = errors.New("no stored token")

// LegacyCachePrefix is the reserved exec-credential cache-slot prefix written
// by the legacy token shim (`rancher token`). The prefix is defined here so
// every site that needs it - internal/token/token.go (native rejection guard),
// internal/token/shim.go (slot construction), internal/cli/completion_token.go
// (completion's ambiguity filter) - shares one constant; a future rename or
// second reserved namespace compiles instead of silently diverging.
const LegacyCachePrefix = "legacy:"

// IsLegacyCacheSlot reports whether name was written by the legacy token shim
// (i.e. it begins with LegacyCachePrefix). Used to exclude shim slots from
// native --name validation and from the completion ambiguity count.
func IsLegacyCacheSlot(name string) bool {
	return strings.HasPrefix(name, LegacyCachePrefix)
}

// UserIDCachePrefix begins the cache key of every exec plugin call with
// --user-id. It is reserved like LegacyCachePrefix: auth get-token refuses
// a --name, and auth login a profile name, that
// starts with it, so the key of a call without --user-id, which begins
// with its --name, can never equal the key of a call with one.
const UserIDCachePrefix = "user-id:"

// IsUserIDCacheSlot reports whether name lies in the reserved namespace
// UserIDCachePrefix opens.
func IsUserIDCacheSlot(name string) bool {
	return strings.HasPrefix(name, UserIDCachePrefix)
}

const keyringService = "cli.rancher.io"

// keyringObserverFn is an optional test hook called on every keyring operation
// performed through keyringStore (Get, Set, Delete). Nil by default - no-op in
// production. Set via SetKeyringObserverForTest to count keyring calls from any
// test, including tests in other packages (e.g. internal/cli_test).
var keyringObserverFn func(op string)

// SetKeyringObserverForTest sets the keyring-operation observer for the current
// test run. Call with nil to disable. op values: "get", "set", "delete".
// This function is in non-test code so it is reachable from other packages'
// tests; it is a no-op in production (keyringObserverFn is nil by default).
func SetKeyringObserverForTest(fn func(op string)) { keyringObserverFn = fn }

// ServerRef identifies a profile or kubectl login at the credential-store
// boundary: the config-entry name (the storage key for file/keychain backends)
// plus the server URL (required by the exec helper protocol, which is keyed on
// canonical URL + name). Callers always have both in scope.
type ServerRef struct {
	Name string
	URL  string
}

// CredStore persists per-server Rancher tokens and cached exec credentials.
type CredStore interface {
	GetToken(ref ServerRef) (string, error)
	SetToken(ref ServerRef, token string) error
	// SetTokenWithOutcome persists token and reports exactly what the
	// backend did, including when it failed. prior is the state a
	// compensation restores, classified by the caller; a backend that does
	// not address credentials by account ignores it.
	SetTokenWithOutcome(ref ServerRef, token string, prior PriorCredential) (CommitOutcome, error)
	DeleteToken(ref ServerRef) error
	// GetCachedCred takes the anchor the hit is judged against: a record
	// whose directory, entry or cache binding id does not match what the
	// reader loaded is a miss. One the reader can prove is not its own to
	// serve is moved to tokens-not-in-use.yaml when it holds a token the
	// CLI created and this directory wrote it, deleted when another
	// directory wrote it or it holds no such token; a move or such a delete
	// is a *CacheRecordRemovedError, which is ErrNoToken to errors.Is. A
	// reader that cannot judge - a broken config.yaml, or a stamp that
	// disagrees with the config it loaded - misses without removing
	// anything.
	GetCachedCred(key string, anchor *CacheAnchor) (token string, expiry time.Time, err error)
	// GetCachedCredDetail is GetCachedCred with the record's readiness
	// fingerprints; the same expiry eviction, the same ErrNoToken.
	GetCachedCredDetail(key string, anchor *CacheAnchor) (CachedCredDetail, error)
	// SetCachedCred writes the record with the binding it must later be
	// judged by, taken from the same config load as the credential. A
	// binding whose load showed an entry it is bound to with its cache
	// writes paused writes nothing and returns a *CacheWritesPausedError
	// naming that entry; a binding no constructor built, and one refused
	// on purpose (CacheBinding.Refused), write nothing either.
	SetCachedCred(key, token string, expiry time.Time, name, serverHost, cluster string, binding CacheBinding) error
	// MarkCachedCredReady records fingerprint on key's record only when the
	// record still holds token, under the cache lock, and reports whether
	// it did; a record replaced or deleted by another process is left alone.
	MarkCachedCredReady(key, token, fingerprint string) (bool, error)
	// ClaimCachedCredCheck writes the check time of key's record when it
	// still has token and is due or refused and due by interval, and
	// reports whether it did. Only the process that wrote the time checks
	// the token. It never waits: a busy token-cache lock is not claimed, and
	// the write is made once.
	ClaimCachedCredCheck(key, token string, interval time.Duration) (claimed bool, err error)
	// MarkCachedCredRefused records the refusal on key's record when it
	// still has token, under the cache lock, and reports whether it did.
	// owed says that a replacement of the token is pending.
	MarkCachedCredRefused(key, token string, answer RefusedAnswer, owed bool) (bool, error)
	// ClearCachedCredRefused removes the refusal from key's record when it
	// still has token, under the cache lock, and reports whether it
	// has it.
	ClearCachedCredRefused(key, token string) (bool, error)
	// ReplaceRefusedCachedCred is the one write that ends the replacement
	// of a refused token; it serves nothing.
	ReplaceRefusedCachedCred(key string, req ReplaceRequest) (ReplaceResult, error)
	// DeleteAllCachedCreds removes the named cache files (TokenCacheFile,
	// TokensNotInUseFile) under the cache lock, both when none is named.
	DeleteAllCachedCreds(files ...string) error
	// ListCachedCreds lists the unexpired records of both cache files and
	// prunes the expired ones. When only tokens-not-in-use.yaml cannot be
	// read, it lists the records of token-cache.yaml and returns them with
	// a *CacheReadError that names that file.
	ListCachedCreds() ([]CachedCredInfo, error)
	// HoldCachedCreds runs fn under the cache lock with every record of
	// each cache file it could read, and the read error of each it could
	// not, deleting nothing; fn calls no store method.
	HoldCachedCreds(fn func(recs []CachedRecord, unread []*CacheReadError) error) error
	// DeleteCachedCredsIfUnchanged deletes each token of want (key to
	// token) wherever it now is, at its key or under another key in either
	// cache file, under the cache lock, and reports the keys whose token it
	// deleted and the keys whose record now holds another token, each list
	// in key order.
	DeleteCachedCredsIfUnchanged(want map[string]string) (deleted, changed []string, err error)
	// ResolvedBackend names the physical store login credentials are read
	// from - file, keychain or exec:<name> - and reports whether one has
	// been fixed: false only for a lazy store before its first credential
	// call. A lazy store whose resolution failed reports true with no
	// backend.
	ResolvedBackend() (backend string, fixed bool)
}

type cachedCred struct {
	Token   string    `json:"token"`
	Expiry  time.Time `json:"expiry"`
	Name    string    `json:"name,omitempty"`
	Server  string    `json:"server,omitempty"`
	Cluster string    `json:"cluster,omitempty"`
	// Version and the fields after it are what make this record
	// judgeable: which directory created it, and what the exec plugin's
	// lookup for its call read (CacheBinding says which record is bound to
	// what). A record written in another shape cannot be judged and is a
	// miss, which is what every record written before this one is.
	Version int    `json:"version,omitempty"`
	Dir     string `json:"dir,omitempty"`
	// Kind names the rule the record was written by, and so what a
	// hit requires: the identified entry's own credential, another record
	// of a call that identified an entry, or a call that identified none.
	Kind string `json:"kind,omitempty"`
	// Identified is the entry the call's --name identified, empty for
	// none.
	Identified string `json:"identified,omitempty"`
	// UserID is the call's --user-id, empty for a call without one. The
	// key carries it too; a record is served only to the call whose key
	// names the same user.
	UserID string `json:"userId,omitempty"`
	// AuthConfig is the call's --auth-provider with --user-id, empty for a
	// call without one. Every token the call hands kubectl was made through
	// this auth config. The key carries it too; a record is served only to
	// the call whose key names the same auth config, and the cached-credential
	// listing shows it as the token's.
	AuthConfig string `json:"authConfig,omitempty"`
	// Entry and BindingID are the identified entry and its cache binding
	// id, for a call that identified one.
	Entry     string `json:"entry,omitempty"`
	BindingID string `json:"bindingId,omitempty"`
	// Entries, when present, is a list the reader's own must equal, each
	// entry with its cache binding id: every entry answering for Server
	// for a call that identified none, the plugin login entries answering
	// for it for one that did. Present and empty is a list with no entry.
	Entries *[]cachedEntry `json:"entries,omitempty"`
	// CurrentServer and TokenReuse, when present, are the values the
	// record was written under, which the reader's load must still show.
	CurrentServer *string `json:"currentServer,omitempty"`
	TokenReuse    *bool   `json:"tokenReuse,omitempty"`
	// ReadyEndpoints are the fingerprints of the direct endpoints that
	// have accepted this token; an endpoint absent here is re-probed by
	// the exec plugin before the token is handed to kubectl for it.
	ReadyEndpoints []string `json:"readyEndpoints,omitempty"`
	// TokenRef and TokenUserID name the cached token and its owner as the
	// create response reported them, written only when the exec plugin
	// created the token in the call that cached it. A record without
	// TokenRef is never revoked: nothing proves the CLI created its token.
	TokenRef    *clierr.TokenRef `json:"tokenRef,omitempty"`
	TokenUserID string           `json:"tokenUserId,omitempty"`
	// NotInUseReason and NotInUseMessage say why a record in
	// tokens-not-in-use.yaml is not in use, set by the write that moved it
	// there; a record in token-cache.yaml has neither.
	NotInUseReason  NotInUseReason `json:"reason,omitempty"`
	NotInUseMessage string         `json:"message,omitempty"`
	// CheckedAt is when the last check of the token started, or when the
	// CLI created it or saw it accepted. RefusedAt is when the server
	// refused it, with RefusedAnswer; a record with RefusedAt is never
	// served. ReplacementOwed says that the server had accepted the refused
	// token earlier. A new token is then still to be requested for its key.
	CheckedAt       time.Time     `json:"checkedAt,omitzero"`
	RefusedAt       time.Time     `json:"refusedAt,omitzero"`
	RefusedAnswer   RefusedAnswer `json:"refusedAnswer,omitempty"`
	ReplacementOwed bool          `json:"replacementOwed,omitempty"`
}

// cachedEntry is one entry of a cache record's list: its name and the
// cache binding id it had when the record was written.
type cachedEntry struct {
	Name      string `json:"name"`
	BindingID string `json:"bindingId,omitempty"`
	// AuthConfig is the auth config the entry recorded when the record was
	// written, in a record with an auth config only; empty is an entry that
	// recorded none.
	AuthConfig string `json:"authConfig,omitempty"`
}

// CachedCredDetail is one cached exec credential with its readiness.
type CachedCredDetail struct {
	Token          string
	Expiry         time.Time
	ReadyEndpoints []string
	// CheckedAt, RefusedAt, RefusedAnswer and ReplacementOwed are the
	// record's own values; State decides what they say.
	CheckedAt       time.Time
	RefusedAt       time.Time
	RefusedAnswer   RefusedAnswer
	ReplacementOwed bool
	// PausedEntry is the first entry the record is bound to whose cache
	// writes are paused in the reader's config, or empty.
	PausedEntry string
}

// CachedCredInfo describes one cached exec-credential entry for listing. Key is
// the composite storage key; Name/Server/Cluster are the display fields (for a
// legacy bare entry Name is the raw key and Server/Cluster are empty).
type CachedCredInfo struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Server  string `json:"server,omitempty"`
	Cluster string `json:"cluster,omitempty"`
	// A zero Expiry (an entry with no expiry) is omitted from the payload
	// rather than rendered as the zero timestamp.
	Expiry time.Time `json:"expiry,omitzero"`
	// TokenRef and TokenUserID name the cached token and its owner when
	// the exec plugin created it in the call that cached it.
	TokenRef    *clierr.TokenRef `json:"tokenRef,omitempty"`
	TokenUserID string           `json:"tokenUserId,omitempty"`
	// TokenAuthConfig is the auth config the call named, which every token
	// the record serves was made through; empty for a call without one.
	TokenAuthConfig string `json:"tokenAuthConfig,omitempty"`
	// File is the cache file the record is in: TokenCacheFile or
	// TokensNotInUseFile.
	File string `json:"-"`
	// rec is the record as stored, which CacheAnchor.ListState judges; nil
	// for an info a store did not read from a cache file.
	rec *cachedCred
}

// CacheKey scopes an exec-credential cache entry by server identity and
// cluster, so the same --name used against two servers never collides.
// serverHost must be a canonical server identity (CanonicalServerIdentity
// output) so that equivalent URL spellings - including http vs https - produce
// distinct keys. The parameter is named serverHost for historical reasons.
func CacheKey(name, serverHost, cluster string) string {
	return CacheKeyFor(name, serverHost, cluster, "", "")
}

// CacheKeyFor is the exec plugin's cache key for a call with --name name,
// --user-id userID and --auth-provider authConfig, for serverHost (a
// canonical server identity) and cluster: CacheKey's form for a call
// without --user-id, user-id:<userID>/<name>@<serverHost>/<cluster> for one
// with it, and user-id:<userID>:<authConfig>/<name>@<serverHost>/<cluster>
// for one with an auth config too (an auth config applies with --user-id
// only). Every key the plugin reads or writes is built here. A user id and
// an auth config name are Kubernetes object names, which hold neither ":"
// nor "/", so the user id ends at the first of the two and the auth config
// at the next "/", and no --name makes either form.
func CacheKeyFor(name, serverHost, cluster, userID, authConfig string) string {
	key := name + "@" + serverHost + "/" + cluster
	if userID == "" {
		return key
	}
	if authConfig != "" {
		return UserIDCachePrefix + userID + ":" + authConfig + "/" + key
	}
	return UserIDCachePrefix + userID + "/" + key
}

// userIDOfKey is the user id a cache key carries: the one CacheKeyFor puts
// after UserIDCachePrefix, ended by the first ":" or "/", or "" for a key
// of a call without --user-id.
func userIDOfKey(key string) string {
	rest, ok := strings.CutPrefix(key, UserIDCachePrefix)
	if !ok {
		return ""
	}
	if i := strings.IndexAny(rest, ":/"); i >= 0 {
		return rest[:i]
	}
	return rest
}

// authConfigOfKey is the auth config a cache key carries: the one CacheKeyFor
// puts between the ":" that ends the user id and the "/" that follows, or
// "" for a key with none.
func authConfigOfKey(key string) string {
	rest, ok := strings.CutPrefix(key, UserIDCachePrefix)
	if !ok {
		return ""
	}
	i := strings.IndexAny(rest, ":/")
	if i < 0 || rest[i] != ':' {
		return ""
	}
	authConfig, _, _ := strings.Cut(rest[i+1:], "/")
	return authConfig
}

// fileStore keeps tokens in a 0600 YAML map file.
type fileStore struct {
	path          string
	cachePath     string
	notInUsePath  string
	cacheLockPath string
	mu            sync.Mutex
	// checkRead is what this store read of each cache file, by path, while
	// a test's write check is installed (CheckCacheWritesForTest).
	checkRead map[string]map[string]cachedCred
	// notices is shared with any store wrapping this one (keyringStore's
	// cache is a fileStore instance) so DrainNotices sees every notice
	// recorded by either layer in true record order, from one buffer
	// rather than merging two.
	notices *noticeBuffer
}

func NewFileStore(dir string) CredStore {
	return newFileStore(dir, &noticeBuffer{})
}

// CredentialsFilePath is the plaintext file the file backend writes tokens
// to, named in the disclosure the plugin-created login gives before the
// sign-in's first prompt under that backend.
func CredentialsFilePath(dir string) string { return filepath.Join(dir, "credentials.yaml") }

// newFileStore builds a fileStore recording onto nb - the shared-buffer
// constructor keyringStore uses for its file-backed cache; NewFileStore
// gives a standalone fileStore its own buffer.
func newFileStore(dir string, nb *noticeBuffer) *fileStore {
	return &fileStore{
		path:          CredentialsFilePath(dir),
		cachePath:     filepath.Join(dir, TokenCacheFile),
		notInUsePath:  filepath.Join(dir, TokensNotInUseFile),
		cacheLockPath: filepath.Join(dir, "token-cache.lock"),
		notices:       nb,
	}
}

// DrainNotices implements runtime.NoticeSource.
func (f *fileStore) DrainNotices() []string { return f.notices.DrainNotices() }

// ResolvedBackend implements CredStore.
func (f *fileStore) ResolvedBackend() (string, bool) { return backendFile, true }

// setTokenHook is a test-only synchronization point, invoked (when non-nil)
// between SetToken's read and write. Lets tests force the exact stale-snapshot
// interleaving of two fileStore instances (two processes' worth of state).
// Nil in production.
//
// The calling test must not use t.Parallel(): the hook is a package-level
// seam shared by every SetToken call.
var setTokenHook func()

// setCachedLock is a test-only synchronization point, invoked (when non-nil)
// while the token-cache.yaml flock is HELD, after the read and before the
// write. Lets tests force an exact interleaving of concurrent SetCachedCred
// calls against different fileStore instances (as kubectl would produce).
// Nil in production.
var setCachedLock func()

// getCachedPruneHook is a test-only synchronization point, invoked (when
// non-nil) inside GetCachedCred's expiry-prune branch, after the lock-free
// read confirms expiry and before withCacheLock is acquired. Lets tests pin
// the exact GetCachedCred-prune vs SetCachedCred interleaving. Nil in
// production.
var getCachedPruneHook func()

// cacheLockWait bounds how long withCacheLock waits for another process to
// release the token-cache lock. A var so tests shorten it.
var cacheLockWait = 30 * time.Second

// SetCacheLockWaitForTest shortens the token-cache lock wait for the
// current test run; call the returned restore in cleanup. Exported for the
// command packages' tests, which assert what a contended cache lock does
// to a delete. Not for production.
func SetCacheLockWaitForTest(d time.Duration) (restore func()) {
	old := cacheLockWait
	cacheLockWait = d
	return func() { cacheLockWait = old }
}

// withCacheLock acquires the cross-process lock for token-cache.yaml, runs fn
// holding it, then releases. The caller must hold f.mu over the entire call so
// that same-process goroutines never contend on the flock; the flock then
// serializes across different fileStore instances (separate processes).
// Plain reads stay lock-free - atomic-rename writes keep them consistent. The
// lock is required for every read-modify-write, which covers SetCachedCred,
// MarkCachedCredReady, DeleteCachedCredsIfUnchanged, DeleteAllCachedCreds,
// the prune branches of GetCachedCred and ListCachedCreds, and the local
// delete's read hold (HoldCachedCreds).
func (f *fileStore) withCacheLock(fn func() error) error {
	if err := EnsureDir(filepath.Dir(f.cacheLockPath)); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), cacheLockWait)
	defer cancel()
	release, err := waitForFlock(ctx, f.cacheLockPath, 50*time.Millisecond)
	if err != nil {
		return clierr.Retryable(clierr.CodeLockTimeout,
			"locking token-cache.yaml (another rancher process may be writing): "+err.Error()).
			WithCause(err)
	}
	defer release()
	return fn()
}

// tryWithCacheLock is withCacheLock that never waits: f.mu and the flock of
// token-cache.lock are each tried once, and fn runs only when both were
// taken. A busy lock reports false and no error. Like withCacheLock it takes
// the flock whatever RANCHER_CLI_CONFIG_NO_LOCK says.
func (f *fileStore) tryWithCacheLock(fn func() error) (bool, error) {
	if !f.mu.TryLock() {
		return false, nil
	}
	defer f.mu.Unlock()
	if err := EnsureDir(filepath.Dir(f.cacheLockPath)); err != nil {
		return false, err
	}
	fl := flock.New(f.cacheLockPath)
	locked, err := fl.TryLock()
	if err != nil || !locked {
		return false, err
	}
	defer func() { _ = fl.Unlock() }()
	return true, fn()
}

// warnedLoosePerm dedupes the loose-permission warning: read paths run on every
// credential access, so without this the same warning would repeat all run.
var warnedLoosePerm sync.Map // path -> struct{}

// warnLoosePerm reports a non-empty notice when a credential file is
// group/world readable, so a plaintext token in a 0644 file does not sit
// unremarked. It notices at most once per path per process; every
// later call for the same path returns "". On Windows this Unix-perm check
// is SKIPPED via permCheckApplicable (NTFS ignores mode bits; Mode().Perm()
// is synthetic there and would false-positive on every file) - the
// owner-only security descriptor a file is created with (fsacl.CreateFile
// and fsacl.CreateTemp) is the guarantee on that platform. The caller
// decides where the notice goes: a fileStore method records it on its own
// buffer, while ReadOnlyCachedCred (no store receiver, a standalone read on
// the token shim's fast path) returns it to its own caller instead.
func warnLoosePerm(path string) string {
	if fi, err := os.Stat(path); err == nil {
		return warnLoosePermFI(path, fi)
	}
	return ""
}

// warnLoosePermFI is warnLoosePerm's core: checks fi's permissions and
// notices at most once per path. Split out so callers that already hold an
// os.FileInfo (e.g. after os.Open + handle.Stat()) avoid a second syscall.
func warnLoosePermFI(path string, fi os.FileInfo) string {
	if !permCheckApplicable() {
		return ""
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if _, seen := warnedLoosePerm.LoadOrStore(path, struct{}{}); !seen {
			return fmt.Sprintf("%s is group/world-readable (%o); run: chmod 600 %s", path, fi.Mode().Perm(), path)
		}
	}
	return ""
}

// read is every token in credentials.yaml a reader may be served, by name:
// each name from the section of its kind. A file of another version is its
// CONFIG_VERSION refusal.
func (f *fileStore) read() (map[string]string, error) {
	c, err := f.readFile()
	if err != nil {
		return nil, err
	}
	return c.tokens(), nil
}

// readFile is credentials.yaml whole, for a write that keeps every section;
// an absent file is the empty file.
func (f *fileStore) readFile() (*credentialsFile, error) {
	observeIdentity("credentialsread")
	b, err := readFile(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return &credentialsFile{Version: CredentialsVersion}, nil
		}
		return nil, err
	}
	f.notices.record(warnLoosePerm(f.path))
	return parseCredentialsFile(f.path, b)
}

func (f *fileStore) write(c *credentialsFile) error {
	c.Version = CredentialsVersion
	b, err := yamlwrite.Marshal(c)
	if err != nil {
		return err
	}
	return atomicWriteFile(f.path, b, 0600)
}

func (f *fileStore) GetToken(ref ServerRef) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.readFile()
	if err != nil {
		return "", err
	}
	tok, ok := c.get(ref.Name)
	if !ok {
		return "", ErrNoToken
	}
	return tok, nil
}

// SetToken is a lock-free read-modify-write of credentials.yaml: any
// COMMAND that reaches it must run inside config.WithLock (the command
// sites' lock boundary tests are the enforcement point) - a direct call
// from a new command reintroduces the concurrent lost-update this file's
// tests pin.
func (f *fileStore) SetToken(ref ServerRef, token string) error {
	_, err := f.SetTokenWithOutcome(ref, token, PriorCredential{})
	return err
}

// SetTokenWithOutcome is SetToken reporting what the write did. A read or
// decode failure refuses the write outright: without the parsed map the
// write would drop every other stored token, so the file is left as it
// was and the prior token is unknown. The caller's prior classification is
// ignored: this store's prior is the entry in the file it just read, and
// the file is the only place it can restore.
func (f *fileStore) SetTokenWithOutcome(ref ServerRef, token string, _ PriorCredential) (CommitOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := CommitOutcome{Backend: clierr.BackendFile, State: CommitNotWritten}
	c, err := f.readFile()
	if err != nil {
		out.PriorSource = clierr.PriorUnknown
		return out, err
	}
	prior, had := c.get(ref.Name)
	out.PriorSource = clierr.PriorNone
	if had {
		out.PriorSource = clierr.PriorFile
	}
	c.set(ref.Name, token)
	if setTokenHook != nil {
		setTokenHook()
	}
	if werr := f.write(c); werr != nil {
		// The write renames a fully written temp file into place, so a
		// failure before the rename leaves credentials.yaml unchanged.
		return out, werr
	}
	out.State = CommitCommitted
	if had {
		out.Compensate = func() error { return f.SetToken(ref, prior) }
	} else {
		out.Compensate = func() error { return f.DeleteToken(ref) }
	}
	return out, nil
}

func (f *fileStore) DeleteToken(ref ServerRef) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.readFile()
	if err != nil {
		return err
	}
	c.remove(ref.Name)
	return f.write(c)
}

// readCache reads token-cache.yaml, the one file the cache hit, the
// readiness mark and the cache write read.
func (f *fileStore) readCache() (map[string]cachedCred, error) {
	observeIdentity("tokencacheread")
	return f.readCacheFileChecked(f.cachePath)
}

func (f *fileStore) GetCachedCred(key string, anchor *CacheAnchor) (string, time.Time, error) {
	d, err := f.GetCachedCredDetail(key, anchor)
	if err == nil && !d.RefusedAt.IsZero() {
		// A refused record is never served.
		return "", time.Time{}, ErrNoToken
	}
	return d.Token, d.Expiry, err
}

func (f *fileStore) GetCachedCredDetail(key string, anchor *CacheAnchor) (CachedCredDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Lock-free read: no flock needed for a pure read - atomic-rename writes
	// keep reads consistent.
	m, err := f.readCache()
	if err != nil {
		return CachedCredDetail{}, err
	}
	cred, ok := m[key]
	if !ok {
		return CachedCredDetail{}, ErrNoToken
	}
	live := cred.Expiry.IsZero() || !time.Now().After(cred.Expiry)
	if live && anchor.validFor(key, cred) {
		return anchor.detailOf(cred), nil
	}
	if live && !anchor.staleRecord(key, cred) {
		// A reader that cannot judge the record serves nothing and
		// deletes nothing: the record may be another process's perfectly
		// good one.
		return CachedCredDetail{}, ErrNoToken
	}
	// Expired, or bound to a login this directory no longer has: move or
	// delete under the flock. Re-read under the lock so the written
	// snapshot includes any concurrent SetCachedCred writes that landed since
	// the lock-free read above - without the re-read, pruning without the lock
	// is a read-modify-write that clobbers concurrent writes (lost-update).
	// Re-check the entry itself in the re-read (mirroring ListCachedCreds's
	// prune): the key that was expired at the lock-free read may have been
	// refreshed by a concurrent SetCachedCred for the same slot and must not
	// be deleted - serve the fresh credential instead.
	if getCachedPruneHook != nil {
		getCachedPruneHook()
	}
	var refreshed *cachedCred
	var removed *CacheRecordRemovedError
	if werr := f.withCacheLock(func() error {
		m2, rerr := f.readCache()
		if rerr != nil {
			return rerr
		}
		c, ok := m2[key]
		if !ok {
			return nil
		}
		live := c.Expiry.IsZero() || !time.Now().After(c.Expiry)
		if live && anchor.validFor(key, c) {
			refreshed = &c
			return nil
		}
		if live && !anchor.staleRecord(key, c) {
			// Served to nobody and not removed by a read: a record that names
			// an entry whose URL cannot be used, where only the revoke plan
			// reaches the token it caches, and any live record while the
			// reader ignores a config file of another version, which that
			// version may still serve.
			return nil
		}
		act, unknown := anchor.readerActionFor(c, live)
		switch act {
		case readerLeave:
			return nil
		case readerDelete:
			delete(m2, key)
			return f.writeCacheFiles(cacheWrite{inUse: m2})
		case readerDeleteOtherDirectory:
			// A copied or moved directory may still serve the token: a copy
			// here would let this directory's logout --all revoke it.
			delete(m2, key)
			removed = &CacheRecordRemovedError{Key: key, Name: c.Name, Server: c.Server, Cluster: c.Cluster, TokenRef: *c.TokenRef, Dir: c.Dir}
			return f.writeCacheFiles(cacheWrite{inUse: m2, reason: "another directory"})
		}
		notInUse, nerr := f.readNotInUse()
		if nerr != nil {
			return cacheFileError(TokensNotInUseFile, nerr)
		}
		reason, message := anchor.Cfg.notInUseReason(c)
		if unknown {
			reason, message = NotInUseConfigChanged, configChangedMessage
		}
		kept := anchor.moveNotInUse(m2, notInUse, key, reason, message)
		// No reason: a move leaves the token in tokens-not-in-use.yaml, and
		// the settle removes only a copy of a token the other file holds.
		if err := f.writeCacheFiles(cacheWrite{inUse: m2, notInUse: notInUse}); err != nil {
			return err
		}
		stored := notInUse[kept]
		removed = &CacheRecordRemovedError{Moved: true, Key: kept, Name: c.Name, Server: c.Server, Cluster: c.Cluster, TokenRef: *c.TokenRef,
			Dir: c.Dir, Reason: stored.NotInUseReason, Message: stored.NotInUseMessage}
		return nil
	}); werr != nil {
		return CachedCredDetail{}, werr
	}
	if refreshed != nil {
		return anchor.detailOf(*refreshed), nil
	}
	if removed != nil {
		return CachedCredDetail{}, removed
	}
	return CachedCredDetail{}, ErrNoToken
}

func (f *fileStore) MarkCachedCredReady(key, token, fingerprint string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	marked := false
	err := f.withCacheLock(func() error {
		m, err := f.readCache()
		if err != nil {
			return err
		}
		c, ok := m[key]
		if !ok || c.Token != token || (!c.Expiry.IsZero() && time.Now().After(c.Expiry)) {
			return nil
		}
		if slices.Contains(c.ReadyEndpoints, fingerprint) {
			marked = true
			return nil
		}
		c.ReadyEndpoints = append(c.ReadyEndpoints, fingerprint)
		m[key] = c
		marked = true
		return f.writeCacheFiles(cacheWrite{inUse: m})
	})
	return marked, err
}

// KeptTokenKeyPrefix starts the key of a record kept apart from the call that
// made it. No lookup builds such a key, so nothing serves or replaces it, and
// the revoke plan still reads it.
const KeptTokenKeyPrefix = "kept-token:"

// KeptTokenKey is the key a record of the token ref at the server is kept
// under. Token names are made per server, so the server's identity is part of
// the key: the same kind and name at two servers are two tokens.
func KeptTokenKey(server string, ref clierr.TokenRef) string {
	identity := CanonicalServerIdentity(server)
	if identity == "" {
		identity = server
	}
	return KeptTokenKeyPrefix + identity + "/" + string(ref.Kind) + "/" + ref.Name
}

// keepCachedRecord stores the record, which has a token reference (the
// caller checks), under its kept key in m and returns that key. A key that
// holds another token in m or in any of others (the other cache file) is
// never taken: the record takes the next free key with a numeric suffix, so
// one key names one token across both files. The same token again takes its
// own key.
func keepCachedRecord(m map[string]cachedCred, rec cachedCred, others ...map[string]cachedCred) string {
	base := KeptTokenKey(rec.Server, *rec.TokenRef)
	kept := base
	free := func(key string) bool {
		for _, mm := range append([]map[string]cachedCred{m}, others...) {
			if prev, taken := mm[key]; taken && prev.Token != rec.Token {
				return false
			}
		}
		return true
	}
	for i := 2; !free(kept); i++ {
		kept = base + "-" + strconv.Itoa(i)
	}
	m[kept] = rec
	return kept
}

func (f *fileStore) SetCachedCred(key, token string, expiry time.Time, name, serverHost, cluster string, binding CacheBinding) error {
	// Refused before the cache lock: the refusal needs nothing but the
	// binding, and a paused entry's writer goes on to try the config lock,
	// which is never taken while this one is held.
	if err := binding.writable(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.withCacheLock(func() error {
		m, err := f.readCache()
		if err != nil {
			return err
		}
		if setCachedLock != nil {
			setCachedLock()
		}
		if old, ok := m[key]; ok && binding.load != nil && old.TokenRef != nil && old.Token != token &&
			(old.Expiry.IsZero() || !time.Now().After(old.Expiry)) && (binding.load.recordNamesUnusableEntry(old) || binding.load.IgnoresFile()) {
			// The record names an entry whose URL cannot be used, so no lookup
			// serves it, or the write ignores a config file of another version,
			// whose logout still revokes the token the record caches. Either
			// way the token is revoked only through the record: the write that
			// replaces it moves it, in this same write, to a key no lookup
			// reads, where the revoke plan still finds it. The kept key is
			// free in tokens-not-in-use.yaml too, which only this rule reads
			// here.
			notInUse, nerr := f.readNotInUse()
			if nerr != nil {
				return cacheFileError(TokensNotInUseFile, nerr)
			}
			keepCachedRecord(m, old, notInUse)
		}
		rec := binding.record(token, expiry, name, serverHost, cluster)
		rec.CheckedAt = CacheNow()
		m[key] = rec
		return f.writeCacheFiles(cacheWrite{inUse: m})
	})
}

func (f *fileStore) DeleteAllCachedCreds(files ...string) error {
	reason := "unreadable file removed by auth delete-token --all"
	if len(files) == 0 {
		files, reason = []string{TokenCacheFile, TokensNotInUseFile}, "user request"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// The wipe honors the same cross-process lock as every other cache
	// file write: an unlocked Remove can interleave with a concurrent
	// flock-held read-modify-write, whose write-back then silently
	// resurrects the "deleted" entries - the lost-update class the flock
	// exists to close. The lock file is separate from the data files, so
	// removing a data file under the lock is safe.
	return f.withCacheLock(func() error {
		return f.writeCacheFiles(cacheWrite{remove: files, reason: reason})
	})
}

func (f *fileStore) ListCachedCreds() ([]CachedCredInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Lock-free read: no flock needed for a pure read - atomic-rename writes
	// keep reads consistent.
	files := []struct {
		name string
		m    map[string]cachedCred
	}{{name: TokenCacheFile}, {name: TokensNotInUseFile}}
	var err, notInUseErr error
	if files[0].m, err = f.readCache(); err != nil {
		return nil, err
	}
	if files[1].m, err = f.readNotInUse(); err != nil {
		notInUseErr = cacheFileError(TokensNotInUseFile, err)
	}
	var out []CachedCredInfo
	expired := false
	for _, file := range files {
		for key, cred := range file.m {
			if !cred.Expiry.IsZero() && time.Now().After(cred.Expiry) {
				expired = true
				continue
			}
			info := CachedCredInfo{
				Key:             key,
				Name:            cred.Name,
				Server:          cred.Server,
				Cluster:         cred.Cluster,
				Expiry:          cred.Expiry,
				TokenRef:        cred.TokenRef,
				TokenUserID:     cred.TokenUserID,
				TokenAuthConfig: cred.AuthConfig,
				File:            file.name,
				rec:             &cred,
			}
			if info.Name == "" {
				// Legacy bare entry: no record fields - surface the raw key as the name.
				info.Name = key
			}
			out = append(out, info)
		}
	}
	if expired {
		// Prune under the flock. Re-read under the lock so the written snapshot
		// includes any entries from concurrent writes that landed since the
		// lock-free read above. Re-check expiry in the re-read: a key that was
		// expired at scan time may have been refreshed by a concurrent write
		// and must not be deleted. Best-effort: a failed write leaves expired
		// entries on disk for the next pass; never fail the list for it.
		_ = f.withCacheLock(func() error {
			inUse, rerr := f.readCache()
			if rerr != nil {
				return rerr
			}
			notInUse, rerr := f.readNotInUse()
			if rerr != nil {
				return rerr
			}
			return f.writeCacheFiles(cacheWrite{inUse: pruneExpired(inUse), notInUse: pruneExpired(notInUse)})
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Key < out[j].Key
	})
	if out == nil {
		out = []CachedCredInfo{}
	}
	return out, notInUseErr
}

// pruneExpired deletes m's expired records and returns m when it deleted
// one, nil (nothing to write) when it did not.
func pruneExpired(m map[string]cachedCred) map[string]cachedCred {
	now := time.Now()
	n := len(m)
	maps.DeleteFunc(m, func(_ string, c cachedCred) bool { return !c.Expiry.IsZero() && now.After(c.Expiry) })
	if len(m) == n {
		return nil
	}
	return m
}

// keyringStore keeps long-lived login tokens in the OS keychain, but forwards
// the ephemeral exec-cred cache to a file store - the keychain has no list API,
// and a single file is an enumerable single source of truth.
type keyringStore struct {
	cache CredStore
	// dir is the config directory whose identity records name the keychain
	// accounts this store may read and write. Without it a store could only
	// address an entry by its name, which every directory on the machine
	// spells the same way.
	dir     string
	pinHint string // non-empty when `auto`, not a declaration, chose the keychain
	// notices is the SAME buffer as cache's (both constructed from one
	// newNoticeBuffer() call below) - one buffer, not two merged on drain,
	// so DrainNotices sees a loose-permission notice from the wrapped file
	// cache and a keychain-unreachable notice from this store in true
	// record order.
	notices *noticeBuffer
}

// newPinnedKeyringStore builds a keyring-backed store. When pinned is
// true - `auto` chose the keychain, by the pin or by what an unpinned
// directory has stored - the store carries a remediation hint appended to
// every keyring error, so an unusable keychain fails loudly with a way
// out instead of silently. A policy that names the keychain outright has
// nothing to add.
func newPinnedKeyringStore(dir string, pinned bool) CredStore {
	hint := ""
	if pinned {
		hint = readerKeychainHint()
	}
	nb := &noticeBuffer{}
	return &keyringStore{cache: newFileStore(dir, nb), dir: dir, pinHint: hint, notices: nb}
}

// DrainNotices implements runtime.NoticeSource.
func (k *keyringStore) DrainNotices() []string { return k.notices.DrainNotices() }

// ResolvedBackend implements CredStore.
func (k *keyringStore) ResolvedBackend() (string, bool) { return backendKeychain, true }

// keyringUnreachable reports whether err is a backend-unreachable keyring
// failure - a transport/connection-class error (Linux: godbus "no session
// bus" on headless; macOS: locked/unavailable Keychain; Windows:
// Credential Manager transport) - as opposed to a clean miss
// (keyring.ErrNotFound, which is NOT unreachable) or an oversized-value
// failure (keyring.ErrSetDataTooBig - wincred rejects a Set over 2560
// bytes, macOS's security CLI over 4096 - a data-size problem, not a
// connectivity one). go-keyring exposes no typed transport errors, so any
// other non-miss failure is treated as unreachable. keychainError reports
// such a failure as CREDENTIAL_STORE_UNAVAILABLE.
func keyringUnreachable(err error) bool {
	return err != nil && !errors.Is(err, keyring.ErrNotFound) && !errors.Is(err, keyring.ErrSetDataTooBig)
}

// keyringGet reads one account, counting the operation.
func keyringGet(account string) (string, error) {
	if keyringObserverFn != nil {
		keyringObserverFn("get")
	}
	return keyringBackend.Get(keyringService, account)
}

// keyringSet writes one account, counting the operation.
func keyringSet(account, token string) error {
	if keyringObserverFn != nil {
		keyringObserverFn("set")
	}
	if err := keyringBackend.Set(keyringService, account, token); err != nil {
		return err
	}
	afterWrite("keychain set")
	return nil
}

// keyringDelete removes one account, counting the operation.
func keyringDelete(account string) error {
	if keyringObserverFn != nil {
		keyringObserverFn("delete")
	}
	if err := keyringBackend.Delete(keyringService, account); err != nil {
		return err
	}
	afterWrite("keychain delete")
	return nil
}

// credentialReplacedError says the keychain slot holds a credential this
// directory never stored: another config directory that shares this one's
// identity wrote it, or a login is finishing right now.
func credentialReplacedError(entry string) error {
	err := clierr.New(clierr.CodeCredentialReplaced, fmt.Sprintf(
		"the stored credential for %s was replaced by another config directory that shares this one's identity, or by a login in progress; retry, then log in again",
		clierr.ShellQuote(entry)))
	return withLoginHint(err, entry).WithCause(ErrCredentialIdentity)
}

// loginIncompleteError says a login for the entry wrote its identity ahead
// of the credential and has not settled it: either it is still running, or
// it ended before it could.
func loginIncompleteError(entry string) error {
	err := clierr.Retryable(clierr.CodeLoginIncomplete, fmt.Sprintf(
		"a login for %s is in progress or did not complete; retry, then log in again",
		clierr.ShellQuote(entry)))
	return withLoginHint(err, entry).WithCause(ErrCredentialIdentity)
}

// getError renders a failed keychain read. A declared keychain that cannot
// be reached is an error with the way out, never a quiet read of some other
// store: a second source is exactly how a directory ends up serving a
// credential it did not store.
func (k *keyringStore) getError(entry string, err error) error {
	return keychainError("get", entry, err, k.pinHint)
}

// GetToken reads the entry's identity record first: with no record nothing
// was ever stored for the entry under this directory's identity, so there
// is no account to read and no keychain call to make. With a record, the
// account it names is read once and the credential's keyed fingerprint
// decides whether this directory may use it.
func (k *keyringStore) GetToken(ref ServerRef) (string, error) {
	rec, err := readIdentityRecord(k.dir, ref.Name)
	if err != nil {
		return "", err
	}
	if rec == nil {
		return "", ErrNoToken
	}
	if rec.State == identityPending {
		return "", loginIncompleteError(ref.Name)
	}
	tok, err := keyringGet(rec.Account())
	switch {
	case errors.Is(err, keyring.ErrNotFound):
		return "", ErrNoToken
	case err != nil:
		return "", k.getError(ref.Name, err)
	case credentialFingerprint(rec.ID, tok) != rec.Fingerprint:
		return "", credentialReplacedError(ref.Name)
	}
	return tok, nil
}

// SetToken writes a credential with the full identity transaction around
// it. Production logins reach the keychain through CommitToken, which runs
// that transaction itself with the command's context and its own
// classification of the prior; this path exists for a caller that has only
// the store interface, and takes the identity lock with a background
// context, still bounded by the lock's own deadline.
func (k *keyringStore) SetToken(ref ServerRef, token string) error {
	write, err := beginKeychainWrite(context.Background(), k, ref, token)
	if err != nil {
		return err
	}
	out, err := k.SetTokenWithOutcome(ref, token, write.Prior)
	// A write that committed and then reported an error carries its
	// advisory here instead of in a return value this signature has no
	// room for; the invocation's drain surfaces it. Recorded before the
	// record is settled, so a failure to settle cannot swallow the one
	// line saying the credential did land.
	k.notices.record(out.Notice)
	if ferr := write.finish(context.Background(), out.State); ferr != nil {
		return errors.Join(err, ferr)
	}
	return err
}

// SetTokenWithOutcome writes the token to the account the caller's prior
// names and normalizes what the keychain did. It reads no prior itself: the
// caller classified one, and a second read here could disagree with the
// identity record the login already wrote. A keyring Set can commit and
// still report an error, so a failed Set is followed by exactly one
// read-back: the value that came back is what decides between not written,
// written, and unknown.
func (k *keyringStore) SetTokenWithOutcome(ref ServerRef, token string, prior PriorCredential) (CommitOutcome, error) {
	out := CommitOutcome{Backend: clierr.BackendKeyring, State: CommitNotWritten, PriorSource: prior.Source}
	if prior.Account == "" {
		return out, fmt.Errorf("keyring set %q: no identity record for the profile or kubectl login", ref.Name)
	}
	hasKeyringPrior := prior.Source == clierr.PriorKeyring
	// Compensation restores THIS backend's prior physical state: the
	// account's own prior value, or the removal of an item that was not
	// there before. A file entry belongs to the file store and is never
	// touched here, so a keychain undo can never erase it.
	compensate := func() error {
		if hasKeyringPrior {
			return keyringSet(prior.Account, prior.Raw)
		}
		return keyringDelete(prior.Account)
	}
	commit := func() CommitOutcome {
		if prior.Source == clierr.PriorUnknown {
			// No prior snapshot: the write landed and cannot be undone.
			out.State = CommitCommittedUncompensatable
			return out
		}
		out.State = CommitCommitted
		out.Compensate = compensate
		return out
	}

	err := keyringSet(prior.Account, token)
	if err == nil {
		return commit(), nil
	}
	back, berr := keyringGet(prior.Account)
	switch {
	case berr == nil && back == token:
		out = commit()
		out.Notice = "keyring reported an error after storing the token: " + err.Error()
		return out, nil
	case berr == nil && hasKeyringPrior && back == prior.Raw,
		errors.Is(berr, keyring.ErrNotFound) && !hasKeyringPrior && prior.Source != clierr.PriorUnknown:
		// The keychain holds exactly what it held before the write.
		return out, k.setError(ref, err)
	default:
		out.State = CommitPossiblyCommitted
		return out, k.setError(ref, err)
	}
}

// setError renders a failed keychain write. NEVER silently
// degrade a login write to the plaintext file - the pin's guarantee is that
// a transient keychain failure cannot downgrade the machine's storage.
// Refuse with the keychain's own remedy instead.
func (k *keyringStore) setError(ref ServerRef, err error) error {
	return keychainError("set", ref.Name, err, k.pinHint)
}

// DeleteToken removes the entry's credential from the keychain and then its
// identity record. It touches the file store never: the two stores hold
// separate credentials, and on a directory whose store is moving, deleting
// the file entry here would remove the credential a login just committed.
// The identity lock is taken with a background context for the reason
// SetToken documents.
func (k *keyringStore) DeleteToken(ref ServerRef) error {
	_, notices, err := deleteKeychainCredential(context.Background(), k.dir, ref, true, k.pinHint)
	for _, n := range notices {
		k.notices.record(n)
	}
	return err
}

func (k *keyringStore) GetCachedCred(key string, anchor *CacheAnchor) (string, time.Time, error) {
	return k.cache.GetCachedCred(key, anchor)
}
func (k *keyringStore) GetCachedCredDetail(key string, anchor *CacheAnchor) (CachedCredDetail, error) {
	return k.cache.GetCachedCredDetail(key, anchor)
}
func (k *keyringStore) SetCachedCred(key, token string, expiry time.Time, name, serverHost, cluster string, binding CacheBinding) error {
	return k.cache.SetCachedCred(key, token, expiry, name, serverHost, cluster, binding)
}
func (k *keyringStore) MarkCachedCredReady(key, token, fingerprint string) (bool, error) {
	return k.cache.MarkCachedCredReady(key, token, fingerprint)
}
func (k *keyringStore) ClaimCachedCredCheck(key, token string, interval time.Duration) (bool, error) {
	return k.cache.ClaimCachedCredCheck(key, token, interval)
}
func (k *keyringStore) MarkCachedCredRefused(key, token string, answer RefusedAnswer, owed bool) (bool, error) {
	return k.cache.MarkCachedCredRefused(key, token, answer, owed)
}
func (k *keyringStore) ClearCachedCredRefused(key, token string) (bool, error) {
	return k.cache.ClearCachedCredRefused(key, token)
}
func (k *keyringStore) ReplaceRefusedCachedCred(key string, req ReplaceRequest) (ReplaceResult, error) {
	return k.cache.ReplaceRefusedCachedCred(key, req)
}
func (k *keyringStore) DeleteAllCachedCreds(files ...string) error {
	return k.cache.DeleteAllCachedCreds(files...)
}
func (k *keyringStore) ListCachedCreds() ([]CachedCredInfo, error) { return k.cache.ListCachedCreds() }

// DeleteLoginToken deletes a server's login token from the keychain, file
// store, and every helper the records file says was asked to store a
// credential for the server. The exec union covers: the current policy's
// helper (with the current identity) and every older record - so a policy
// change between login and logout never strands a helper credential. It is
// the login delete of auth logout and auth delete-profile, through
// DeleteAndRecord in internal/token. The keychain and
// file store are deleted unconditionally and independently of policy: the two
// stores hold separate credentials and a directory's store may have changed
// between the login and the logout. No backend's failure short-circuits
// another; per-backend errors are joined so a live token is never left behind
// unreported.
func DeleteLoginToken(ctx context.Context, dir string, ref ServerRef, policy string) (from, notices []string, err error) {
	var errs []error
	// The keychain step runs when this directory has an identity record for
	// the entry: the record is the only thing that names the account, so
	// without one nothing was ever stored there under this directory's
	// identity and there is nothing to reach. Whether the directory keeps
	// its credentials in the keychain decides only how a keychain it cannot
	// reach is reported: loudly for the store the directory uses, as a
	// warning that keeps the record for one it merely has a leftover record
	// in.
	usesKeychain, hint, perr := keychainIsTheStore(dir, policy)
	if perr != nil {
		return nil, nil, perr
	}
	deletedFromKeychain, keychainNotices, kerr := deleteKeychainCredential(ctx, dir, ref, usesKeychain, hint)
	notices = append(notices, keychainNotices...)
	if kerr != nil {
		errs = append(errs, kerr)
	}
	if deletedFromKeychain {
		from = append(from, "keychain")
	}
	fs := newFileStore(dir, &noticeBuffer{})
	switch _, terr := fs.GetToken(ref); {
	case terr == nil:
		if derr := fs.DeleteToken(ref); derr != nil {
			errs = append(errs, fmt.Errorf("file credential store: %w", derr))
		} else {
			from = append(from, "file")
		}
	case errors.Is(terr, ErrNoToken):
		// nothing stored in the file backend - fine
	default:
		// NEVER report a successful delete when the file store is
		// unreadable/corrupt: a live plaintext token may remain.
		errs = append(errs, fmt.Errorf("file credential store: %w", terr))
	}

	// Exec helpers: erase through the union of the current policy's helper
	// (with the current identity) and every recorded entry for this server -
	// a policy change between login and logout must not strand a helper
	// credential. The records lock spans erase + unrecord.
	// One deduplicated target list, in a stable order: the policy's helper
	// (when any) first, then the recorded entries as stored. Dedup is
	// helperRecords.add - the same append-if-absent every record write
	// uses - on a throwaway in-memory list (its dirty flag is never read
	// here), so the package has exactly one dedup implementation.
	var targets helperRecords
	if name, ok := execHelperName(policy); ok {
		if !credhelper.ValidHelperName(name) {
			errs = append(errs, errors.New("invalid credential helper name in effective policy; refusing to execute it"))
		} else if cu, cerr := credhelper.CanonicalServerURL(ref.URL); cerr == nil {
			targets.add(HelperRecord{Helper: name, Name: ref.Name, CanonicalURL: cu})
		} else if ref.URL != "" {
			errs = append(errs, fmt.Errorf("credential helper delete: the server URL is not usable: %w", cerr))
		}
	}
	lerr := withHelperRecordsLock(ctx, dir, func(st *helperRecords) error {
		for _, e := range st.forServer(ref.Name) {
			targets.add(e)
		}
		return deleteHelperRecords(dir, targets.Entries, st, func(e HelperRecord) {
			from = append(from, "helper:"+e.Helper)
		})
	})
	if lerr != nil {
		errs = append(errs, lerr)
	}
	// fs is a throwaway *fileStore never exposed to any caller as a
	// NoticeSource - its own buffer (a loose-permission notice on
	// credentials.yaml, say) would otherwise be drained by no one.
	notices = append(notices, fs.DrainNotices()...)
	return from, notices, errors.Join(errs...)
}

// keychainIsTheStore reports whether this directory keeps its credentials
// in the keychain, and the hint its keychain errors carry. Under `auto`
// the pin answers, and without a pin what the directory has stored does:
// any identity record means the keychain, whether or not file tokens sit
// beside it, and the both-stores error is never raised here - a logout is
// its remedy and has to be able to run. The config is loaded only in that
// last case, for the entries it names.
func keychainIsTheStore(dir, policy string) (bool, string, error) {
	p, err := EffectivePolicy(policy)
	if err != nil {
		return false, "", err
	}
	switch p {
	case backendKeychain:
		return true, "", nil
	case "auto":
	default:
		return false, "", nil
	}
	switch ReadPin(dir) {
	case backendKeychain:
		return true, readerKeychainHint(), nil
	case backendFile:
		return false, "", nil
	}
	cfg, err := Load(FilePath(dir))
	if err != nil {
		return false, "", err
	}
	u, err := UnpinnedStoreOf(dir, cfg)
	if err != nil || !u.UsesKeychain() {
		return false, "", err
	}
	return true, readerKeychainHint(), nil
}

// deleteHelperRecords erases every record through eraseHelperCredential:
// a successfully erased record is removed from st (a failed one stays for
// retry, its error joined), and deleted is called for each record whose
// credential actually existed. The one loop behind DeleteLoginToken's
// per-server delete and DeleteOrphanedHelperCredentials' sweep, so a fix to
// either path cannot land on only one copy.
func deleteHelperRecords(dir string, records []HelperRecord, st *helperRecords, deleted func(HelperRecord)) error {
	var errs []error
	for _, e := range records {
		wasDeleted, err := eraseHelperCredential(dir, e)
		if err != nil {
			errs = append(errs, fmt.Errorf("credential helper %q erase: %w", e.Helper, err))
			continue // record stays for retry
		}
		st.remove(e)
		if wasDeleted {
			deleted(e)
		}
	}
	return errors.Join(errs...)
}

// eraseHelperCredential asks e.Helper to erase the recorded credential and
// reports whether a stored credential was actually deleted. Used by the
// delete paths, which span records for potentially different helpers and so
// construct a store per record; a caller that already holds the right
// execStore (DeleteToken) uses eraseCredential on it directly.
func eraseHelperCredential(dir string, e HelperRecord) (deleted bool, err error) {
	return newExecStore(e.Helper, dir, nil).eraseCredential(credhelper.Request{ServerURL: e.CanonicalURL, Name: e.Name})
}

// CanonicalServerIdentity derives the full canonical cache identity from a
// server URL: the canonical URL output of credhelper.CanonicalServerURL
// (scheme://host with the scheme lowercased and the default port for that
// scheme stripped). A URL that does not canonicalize gets an identity that
// starts with "unusable:" and holds no user information; an empty input gives
// an empty identity.
// Use at every exec-credential cache-identity generation site so that
// http://host and https://host produce distinct keys; use ServerHost for
// non-identity needs (e.g. kubeconfig entry names).
func CanonicalServerIdentity(rawURL string) string {
	if cu, err := credhelper.CanonicalServerURL(rawURL); err == nil && cu != "" {
		return cu
	}
	return unusableIdentity(rawURL)
}

// canonicalServerHost derives the canonical cache-identity host from a full
// server URL: the host lowercased and stripped of its scheme's default port
// (443 for https, 80 for http). Falls back to a lowercased ServerHost when
// the URL cannot be canonicalized, so callers always get a non-empty string
// for a non-empty URL. Used by CacheRecordForServer for legacy record
// normalization; use ServerHost for non-cache identity (e.g. kubeconfig
// entry names).
func canonicalServerHost(rawURL string) string {
	if cu, err := credhelper.CanonicalServerURL(rawURL); err == nil {
		if u, err := url.Parse(cu); err == nil && u.Host != "" {
			return u.Host
		}
	}
	return strings.ToLower(ServerHost(rawURL))
}

// ServerHost reduces a server URL to its host; falls back to the raw string
// when it does not parse to a host. Use for non-cache-identity needs (e.g.
// kubeconfig env-entry naming). For exec-credential cache key generation, use
// CanonicalServerIdentity so that equivalent URL spellings produce the same
// key and http/https are kept distinct.
func ServerHost(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// OpenStore selects a store the way a reader of the directory does.
// policy is the config-file-level declaration;
// RANCHER_CLI_CREDENTIAL_STORE, when set, outranks it - same precedence as
// everywhere else env beats config - so an explicit "keychain" argument
// here can still resolve to the file backend under that env var. Explicit
// policies ("keychain"/"file") are honored directly and never consult the
// pin. "auto" reads the pin, and with none, what the directory's entries
// have stored (UnpinnedStoreOf), for which it loads config.yaml. Nothing
// is probed and nothing is written. Unknown policies are hard errors.
// A command that already holds its config uses OpenStoreFor.
func OpenStore(policy, dir string) (CredStore, error) {
	resolved, err := EffectivePolicy(policy)
	if err != nil {
		return nil, err
	}
	return openStoreResolved(resolved, dir, func() (*Config, error) { return Load(FilePath(dir)) })
}

// OpenStoreFor is OpenStore for a caller that has loaded the directory's
// config already: the policy is its declaration, and the entries an
// unpinned `auto` directory is judged by are its entries.
func OpenStoreFor(cfg *Config, dir string) (CredStore, error) {
	resolved, err := EffectivePolicy(cfg.CredentialStore)
	if err != nil {
		return nil, err
	}
	return openStoreResolved(resolved, dir, func() (*Config, error) { return cfg, nil })
}

// OpenDeclaredStore opens the store cfg's declaration names, whatever
// RANCHER_CLI_CREDENTIAL_STORE says: the store an exec entry that sets the
// variable to the empty value reads. cfg must declare one.
func OpenDeclaredStore(cfg *Config, dir string) (CredStore, error) {
	if cfg.CredentialStore == "" {
		return nil, errors.New("the config directory declares no credential store")
	}
	return openStoreResolved(cfg.CredentialStore, dir, func() (*Config, error) { return cfg, nil })
}

// execHelperName extracts the helper name from an "exec:<name>" policy value.
func execHelperName(policy string) (string, bool) {
	name, ok := strings.CutPrefix(policy, "exec:")
	if !ok {
		return "", false
	}
	return name, true
}

// CheckStorePolicy reports whether p is a credential-store value this
// release understands. It is the one allowlist - adding a backend means
// updating it and nothing else - and a login validates the store it is
// asked for through it rather than carrying a second copy.
func CheckStorePolicy(p string) error { return checkPolicy(p) }

// OpenResolvedStore opens the store for an ALREADY-PHYSICAL backend:
// file, keychain or exec:<name>. It applies neither the variable nor the
// pin, and writes no pin, which is what the login path needs - the login
// resolves the backend itself and the pin it ends with is written by its
// own last step, after the credential commits. The notice it returns is
// always empty; the login's decision owns every disclosure. A login only
// stores through it: a credential helper's get through it is always refused
// (the empty config carries no binding stamp).
func OpenResolvedStore(backend, dir string) (CredStore, string, error) {
	store, err := openStoreResolved(backend, dir, func() (*Config, error) { return &Config{}, nil })
	return store, "", err
}

// checkPolicy returns the error for an unknown effective policy value p.
// Both openStoreResolved and NewLazyStore call this so the valid-policy
// allowlist is defined exactly once - adding a new backend means updating
// this one allowlist - both paths share it, so they cannot silently diverge.
// The text quotes p: a command that takes secrets uses checkPolicyFrom, whose
// text does not.
func checkPolicy(p string) error { return policyError(p, true) }

// policyError is the error for an unknown policy value p; showValue says
// whether its text quotes p.
func policyError(p string, showValue bool) error {
	if name, ok := execHelperName(p); ok {
		if credhelper.ValidHelperName(name) {
			return nil
		}
		if showValue {
			return fmt.Errorf("invalid credential helper name %q in %q (must match ^[a-z0-9][a-z0-9-]*$)", name, p)
		}
		return errors.New("invalid credential helper name (must match ^[a-z0-9][a-z0-9-]*$)")
	}
	switch p {
	case "file", "keychain", "auto":
		return nil
	}
	if showValue {
		return fmt.Errorf("unknown credential store %q (valid: keychain, file, auto, exec:<name>)", p)
	}
	return errors.New("unknown credential store (valid: keychain, file, auto, exec:<name>)")
}

// policySourceText names where an effective credential-store policy came
// from, as EffectivePolicyWithSource reports it.
func policySourceText(source string) string {
	switch source {
	case "env":
		return EnvCredentialStore
	case "config":
		return "config.yaml credentialStore"
	case PolicySourceFlag:
		return "--credential-store"
	}
	return "the credential store setting"
}

// checkPolicyFrom is checkPolicy for a value whose source is known: the
// error names the source, and quotes the value unless the command takes
// secrets, where the value may be a typed word that is not a store name.
func checkPolicyFrom(p, source string, takesSecrets bool) error {
	if err := policyError(p, !takesSecrets); err != nil {
		return fmt.Errorf("%s: %w", policySourceText(source), err)
	}
	return nil
}

// storeValueText shows a credential-store value in a message when it is one
// this release knows, and otherwise only says it is unrecognized: a value
// that is not a store name may be anything a user typed.
func storeValueText(v string) string {
	if checkPolicy(v) == nil {
		return fmt.Sprintf("%q", v)
	}
	return "an unrecognized value"
}

// openStoreResolved is OpenStore's body operating on an ALREADY-EFFECTIVE
// policy value: the lazy store validates and captures the effective policy
// at construction, and deferring through this function guarantees the
// policy opened is the policy validated even if the environment changes
// between construction and first use.
//
// It never probes the keychain and never writes the pin: only a login
// decides where a directory keeps its credentials. An `auto` directory
// with no pin is answered from what its entries have stored, and entries
// is called only then, and for a credential helper, whose reads are judged
// against the config it returns. Nothing stored opens the file store, whose
// read answers "not logged in"; credentials in both stores are an error.
func openStoreResolved(p, dir string, entries func() (*Config, error)) (CredStore, error) {
	backend, byAuto, err := resolveBackend(p, dir, entries)
	if err != nil {
		return nil, err
	}
	if name, ok := execHelperName(backend); ok {
		// The helper's reads are judged against the config the caller loaded,
		// the one entries returns.
		cfg, err := entries()
		if err != nil {
			return nil, err
		}
		return newExecStore(name, dir, cfg), nil
	}
	if backend == backendKeychain {
		return newPinnedKeyringStore(dir, byAuto), nil
	}
	return NewFileStore(dir), nil
}

// resolveBackend is the store a reader of the directory resolves for an
// ALREADY-EFFECTIVE policy, named rather than opened: the policy itself
// when it names a store, else the pin, else what the entries have stored.
// byAuto says `auto` chose it rather than a declaration. It reads the pin
// and, with none, the unpinned decision's files, and nothing else.
func resolveBackend(p, dir string, entries func() (*Config, error)) (backend string, byAuto bool, err error) {
	if err := checkPolicy(p); err != nil {
		return "", false, err
	}
	if _, ok := execHelperName(p); ok || p == backendFile || p == backendKeychain {
		return p, false, nil
	}
	switch pin := ReadPin(dir); pin {
	case backendKeychain, backendFile:
		return pin, true, nil
	}
	cfg, err := entries()
	if err != nil {
		return "", false, err
	}
	u, err := UnpinnedStoreOf(dir, cfg)
	if err != nil {
		return "", false, err
	}
	switch u.Row {
	case UnpinnedKeychain:
		return backendKeychain, true, nil
	case UnpinnedBoth:
		return "", false, u.Err()
	}
	return backendFile, true, nil
}

// readerBackend is the store a reader of cfg resolves now in this
// process: cfg's declaration and the variable as every command applies
// them, then the pin or the unpinned decision read now. The conflict of
// a declaration and the variable is its error, as it is every reader's.
func readerBackend(dir string, cfg *Config) (string, error) {
	p, err := EffectivePolicy(cfg.CredentialStore)
	if err != nil {
		return "", err
	}
	backend, _, err := resolveBackend(p, dir, func() (*Config, error) { return cfg, nil })
	return backend, err
}

// CheckCredentialsFileVersion is the refusal of the version of dir's
// credentials.yaml when a reader of cfg reads it (the store it resolves is the
// file store, or resolving the store read the file): CONFIG_VERSION when
// another version of the CLI wrote it, and the VALIDATION refusal in the form
// of a parse error when its version is not an integer or it keeps a name in
// the section of the other kind. It is nil for any other store, an absent
// file, a file of this version, or a file this build cannot read for another
// reason, which the read that needs it refuses. A command that must refuse
// such a file before it revokes, deletes or signs in calls it first.
func CheckCredentialsFileVersion(dir string, cfg *Config) error {
	backend, err := readerBackend(dir, cfg)
	switch {
	case isCredentialsFileRefusal(err):
		return err
	case err != nil || backend != backendFile:
		return nil
	}
	if _, err := newFileStore(dir, &noticeBuffer{}).readFile(); isCredentialsFileRefusal(err) {
		return err
	}
	return nil
}

// isCredentialsFileRefusal reports whether err refuses a credential file as
// a whole: CONFIG_VERSION (IsCredentialFileVersionError), a credentials.yaml
// version that is not an integer, or a credentials.yaml that keeps a name in
// the section of the other kind.
func isCredentialsFileRefusal(err error) bool {
	return IsCredentialFileVersionError(err) || errors.Is(err, errCredentialsVersionNotInteger) ||
		errors.Is(err, errCredentialsMisplacedEntry)
}

// CheckCredentialFilesVersion is the CONFIG_VERSION refusal of the credential
// files a login in dir reads and writes under cfg when another version of the
// CLI wrote one of them: credentials.yaml as CheckCredentialsFileVersion
// judges it, then the record of an unfinished credential store change. It is
// nil when neither is of another version. The exec plugin asks it when token
// reuse is on. When it returns an error the plugin turns token reuse off for
// that call: the call keeps no login and writes no cache record. It does not
// refuse the call.
func CheckCredentialFilesVersion(dir string, cfg *Config) error {
	// A version that is not an integer is not another version's file: the
	// exec plugin's read of the file refuses it.
	if err := CheckCredentialsFileVersion(dir, cfg); IsCredentialFileVersionError(err) {
		return err
	}
	if _, _, err := LoadTransition(dir, cfg); IsCredentialFileVersionError(err) {
		return err
	}
	return nil
}

// keyringProbeTimeout bounds keyringUsable: on macOS the underlying `security`
// exec can block indefinitely without a usable keychain session (headless/SSH/
// sandbox), and a hung probe must degrade to the file store, not hang login.
// Package var so tests can shrink it.
var keyringProbeTimeout = 5 * time.Second

// keyringProbe does the harmless set/delete of a marker key and returns the
// set's error, nil when the keychain took the write. Package var so tests
// can stub it with a never-returning body to exercise the timeout.
var keyringProbe = func() error {
	const probe = "__rancher_cli_probe__"
	if err := keyringBackend.Set(keyringService, probe, "1"); err != nil {
		return err
	}
	_ = keyringBackend.Delete(keyringService, probe)
	return nil
}

// errKeyringProbeTimedOut is keyringUsable's answer for a probe that did
// not return within keyringProbeTimeout: the keychain is unusable, as it
// is for any failure that is not a locked keychain.
var errKeyringProbeTimedOut = errors.New("the keychain did not answer within the probe's time limit")

// keyringUsable runs keyringProbe bounded to keyringProbeTimeout and returns
// nil when the keychain is usable, the probe's own error when it failed, or
// errKeyringProbeTimedOut. The probe goroutine may outlive the timeout (the
// exec is not cancellable) - acceptable for a once-per-login probe.
// probe/timeout are snapshotted before the goroutine starts so a test
// restoring the package vars right after the timeout fires never races with
// the leaked goroutine's read of them. Package var so tests can count/stub
// probes.
var keyringUsable = func() error {
	probe, timeout := keyringProbe, keyringProbeTimeout
	done := make(chan error, 1)
	go func() { done <- probe() }()
	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		return errKeyringProbeTimedOut
	}
}

var keyringUsableOnceFn = sync.OnceValue(func() error { return keyringUsable() })

// keyringUsableOnce runs keyringUsable at most once per process and caches
// the result. A CLI invocation is one process: a login's check before its
// sign-in and the same login's backend resolution under the lock would
// otherwise pay the (bounded, keyringProbeTimeout-worst-case) cost twice
// sequentially on an unusable keychain. keyringUsable itself stays the
// swappable seam for tests that exercise it directly (the timeout test);
// every other caller observes the memoized result.
func keyringUsableOnce() error {
	return keyringUsableOnceFn()
}

// resetKeyringUsableCache clears keyringUsableOnce's memoized result.
// Tests that stub keyringUsable and exercise the probe through a store
// open or a login's own backend resolution must call this first, so their
// own stub is actually invoked rather than a cached result left over from
// an earlier test in the same process.
func resetKeyringUsableCache() {
	keyringUsableOnceFn = sync.OnceValue(func() error { return keyringUsable() })
}

// ResetKeyringUsableCacheForTest resets the memoized keyring-usability probe
// so the next call to keyringUsableOnce re-runs the probe. It registers a
// t.Cleanup that resets the cache again at test teardown, so later tests in
// the same process get a fresh probe too. Call this from any package whose
// tests need a clean probe - the unexported resetKeyringUsableCache is not
// reachable outside this package.
//
// The calling test MUST NOT use t.Parallel(): keyringUsable and the cache are
// process-global variables, and a parallel reset races with any other test
// that probes the keychain.
func ResetKeyringUsableCacheForTest(t interface {
	Helper()
	Cleanup(func())
}) {
	t.Helper()
	resetKeyringUsableCache()
	t.Cleanup(resetKeyringUsableCache)
}
