package config

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/yamlwrite"
	"sigs.k8s.io/yaml"
)

// The two exec-credential cache files of a config directory. token-cache.yaml
// holds the records the exec plugin's lookups read; tokens-not-in-use.yaml
// holds the records no lookup serves any more whose token may still work,
// under their kept-token: key, until a revoke command or their expiry ends
// them. Both are written under token-cache.lock, by writeCacheFiles only.
const (
	TokenCacheFile     = "token-cache.yaml"
	TokensNotInUseFile = "tokens-not-in-use.yaml"
)

// readCacheFile reads one cache file: a missing file is an empty map.
func readCacheFile(path string, nb *noticeBuffer) (map[string]cachedCred, error) {
	m := map[string]cachedCred{}
	b, err := readFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return m, nil
		}
		return nil, err
	}
	nb.record(warnLoosePerm(path))
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]cachedCred{}
	}
	return m, nil
}

// readNotInUse reads tokens-not-in-use.yaml. Only the revoke commands' reads,
// the listings, and a write that moves a record read it: the cache hit never
// does.
func (f *fileStore) readNotInUse() (map[string]cachedCred, error) {
	observeIdentity("notinuseread")
	return f.readCacheFileChecked(f.notInUsePath)
}

// readCacheFileChecked is readCacheFile, keeping a copy of what it read for
// the write check when a test installed it.
func (f *fileStore) readCacheFileChecked(path string) (map[string]cachedCred, error) {
	m, err := readCacheFile(path, f.notices)
	if err == nil && cacheWriteCheckOn() {
		if f.checkRead == nil {
			f.checkRead = map[string]map[string]cachedCred{}
		}
		f.checkRead[path] = maps.Clone(m)
	}
	return m, err
}

// cacheWrite is one write of the cache files under the token-cache lock: the
// new content of each file that changes, nil for a file left as it is, and
// the files removed.
type cacheWrite struct {
	inUse    map[string]cachedCred
	notInUse map[string]cachedCred
	remove   []string
	// reason is why the write removes a live record with a token reference
	// whose token it leaves in neither file: revoked or planned by a
	// revoke command, a user request, another directory's record, an
	// unreadable file removed by auth delete-token --all. Empty for a
	// write that removes no such record.
	reason string
	// oneAttempt writes token-cache.yaml with one attempt at the rename,
	// never waiting for a file another process has open.
	oneAttempt bool
}

// writeCacheFiles is the one writer of token-cache.yaml and
// tokens-not-in-use.yaml; the caller holds the token-cache lock.
// tokens-not-in-use.yaml is written first, so a write that moves a record
// and fails at the second file leaves the token in both files, never in
// neither.
func (f *fileStore) writeCacheFiles(w cacheWrite) error {
	if cacheWriteCheckOn() {
		f.checkWrite(w)
	}
	if err := f.writeCacheFile(f.notInUsePath, w.notInUse, slices.Contains(w.remove, TokensNotInUseFile), w.oneAttempt); err != nil {
		return err
	}
	if secondCacheWriteHook != nil && (w.inUse != nil || slices.Contains(w.remove, TokenCacheFile)) {
		if err := secondCacheWriteHook(); err != nil {
			return err
		}
	}
	return f.writeCacheFile(f.cachePath, w.inUse, slices.Contains(w.remove, TokenCacheFile), w.oneAttempt)
}

// secondCacheWriteHook, when set by a test, runs before token-cache.yaml is
// written and fails that write when it returns an error: the crash between
// the two files of a move. Nil in production.
var secondCacheWriteHook func() error

func (f *fileStore) writeCacheFile(path string, m map[string]cachedCred, remove, once bool) error {
	if remove {
		if err := removeFile(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if m == nil {
		return nil
	}
	b, err := yamlwrite.Marshal(m)
	if err != nil {
		return err
	}
	if once {
		return atomicWriteFileOnce(path, b, 0600)
	}
	return atomicWriteFile(path, b, 0600)
}

// cacheFileError is the read error of one cache file.
func cacheFileError(file string, err error) *CacheReadError {
	return &CacheReadError{File: file, Err: err}
}

// SeedTokensNotInUseForTest moves each record of token-cache.yaml in dir
// named by cacheKeys to tokens-not-in-use.yaml under its kept-token: key,
// through the cache files' one writer, and returns those keys in order. A
// record must exist and carry a token reference. Not for production: tests
// seed tokens-not-in-use.yaml through it only.
func SeedTokensNotInUseForTest(dir string, cacheKeys ...string) ([]string, error) {
	f := newFileStore(dir, &noticeBuffer{})
	f.mu.Lock()
	defer f.mu.Unlock()
	var kept []string
	err := f.withCacheLock(func() error {
		inUse, err := f.readCache()
		if err != nil {
			return err
		}
		notInUse, err := f.readNotInUse()
		if err != nil {
			return err
		}
		for _, key := range cacheKeys {
			rec, ok := inUse[key]
			if !ok || rec.TokenRef == nil {
				return fmt.Errorf("no cache record with a token reference at %s", key)
			}
			delete(inUse, key)
			kept = append(kept, keepCachedRecord(notInUse, rec, inUse))
		}
		return f.writeCacheFiles(cacheWrite{inUse: inUse, notInUse: notInUse})
	})
	return kept, err
}

// sortedKeys is m's keys in order.
func sortedKeys(m map[string]cachedCred) []string { return slices.Sorted(maps.Keys(m)) }

// NotInUseReason is why a cache record no lookup in this directory serves
// is not in use. The set is closed: auth list-tokens and config status name
// every value in their descriptions.
type NotInUseReason string

const (
	// NotInUseLogin: an entry the record is bound to by its cache binding
	// id has another id now (a login, a sign-in or a logout of it).
	NotInUseLogin NotInUseReason = "login"
	// NotInUseTokenReuse: the token-reuse setting changed.
	NotInUseTokenReuse NotInUseReason = "tokenReuse"
	// NotInUseAuthConfigRecorded: an entry the record lists recorded an
	// auth config the record did not record.
	NotInUseAuthConfigRecorded NotInUseReason = "authConfigRecorded"
	// NotInUseOtherVersion: another version of the CLI wrote the record.
	NotInUseOtherVersion NotInUseReason = "otherVersion"
	// NotInUseConfigChanged: the profiles and kubectl logins changed in
	// another way, or the reader cannot tell more.
	NotInUseConfigChanged NotInUseReason = "configChanged"
	// NotInUseOtherDirectory: another config directory, existing or
	// missing, wrote the record. Only auth list-tokens gives it: a reader
	// deletes such a record with a notice.
	NotInUseOtherDirectory NotInUseReason = "otherDirectory"
	// NotInUseEntryURLUnusable: the record names a profile or kubectl login
	// whose URL cannot be used. Only auth list-tokens gives it: a reader
	// leaves such a record, which only a revoke command reaches.
	NotInUseEntryURLUnusable NotInUseReason = "entryURLUnusable"
	// NotInUseRefusedByServer: the server refused the token when the exec
	// plugin checked it.
	NotInUseRefusedByServer NotInUseReason = "refusedByServer"
)

// NotInUseReasonMeaning is a value of NotInUseReason with what it means, as
// the descriptions of auth list-tokens and config status say it.
type NotInUseReasonMeaning struct {
	Reason  NotInUseReason
	Meaning string
}

// notInUseReasons is every value of NotInUseReason, in the order the
// descriptions list them.
var notInUseReasons = []NotInUseReasonMeaning{
	{NotInUseLogin, "an `auth login`, the exec plugin's own sign-in or an `auth logout` changed a profile or kubectl login it is bound to"},
	{NotInUseTokenReuse, "the token-reuse setting changed"},
	{NotInUseAuthConfigRecorded, "a profile or kubectl login it lists recorded an auth config since it was cached"},
	{NotInUseOtherVersion, "another version of the CLI wrote it"},
	{NotInUseConfigChanged, "the profiles and kubectl logins changed in another way"},
	{NotInUseOtherDirectory, "another config directory wrote it"},
	{NotInUseEntryURLUnusable, "it names a profile or kubectl login whose URL cannot be used"},
	{NotInUseRefusedByServer, refusedByServerText},
}

// NotInUseReasons is every value of NotInUseReason with its meaning.
func NotInUseReasons() []NotInUseReasonMeaning { return slices.Clone(notInUseReasons) }

// NotInUseReasonsText lists every value of NotInUseReason with its meaning,
// for the descriptions of the commands that report the reason.
func NotInUseReasonsText() string {
	parts := make([]string, 0, len(notInUseReasons))
	for _, r := range notInUseReasons {
		parts = append(parts, string(r.Reason)+" ("+r.Meaning+")")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " or " + parts[len(parts)-1]
}

// entryURLUnusableMessage is the message of a record that names a profile
// or kubectl login whose URL cannot be used.
const entryURLUnusableMessage = "it names a profile or kubectl login whose URL cannot be used"

// ListedCachedCred is a cache record as auth list-tokens shows it: the
// record, and whether a lookup in this directory serves it, with the
// reason and its message when it does not.
type ListedCachedCred struct {
	CachedCredInfo
	InUse   bool           `json:"inUse"`
	Reason  NotInUseReason `json:"reason,omitempty"`
	Message string         `json:"message,omitempty"`
}

// ListState judges each record of list, as ListCachedCreds returns it, the
// way the exec plugin's reader judges it, moving nothing, and returns one
// item per token, in list's order: a token found in both cache files is the
// record at its key when the anchor serves it there, the copy in
// tokens-not-in-use.yaml otherwise. The anchor's stamp is read before the
// config it carries is loaded. A record no cache file gave (rec nil) is in
// use unless it is in tokens-not-in-use.yaml.
func (a *CacheAnchor) ListState(list []CachedCredInfo) []ListedCachedCred {
	out := make([]ListedCachedCred, 0, len(list))
	for _, info := range list {
		item := ListedCachedCred{CachedCredInfo: info}
		item.InUse, item.Reason, item.Message = a.listState(info)
		out = append(out, item)
	}
	drop := map[int]bool{}
	for i, kept := range out {
		if kept.File != TokenCacheFile || kept.rec == nil || kept.rec.TokenRef == nil {
			continue
		}
		for j, moved := range out {
			if moved.File != TokensNotInUseFile || moved.rec == nil || moved.rec.Token != kept.rec.Token || moved.rec.Server != kept.rec.Server {
				continue
			}
			if a.validFor(kept.Key, *kept.rec) {
				drop[j] = true
			} else {
				drop[i] = true
			}
		}
	}
	var listed []ListedCachedCred
	for i, item := range out {
		if !drop[i] {
			listed = append(listed, item)
		}
	}
	if listed == nil {
		listed = []ListedCachedCred{}
	}
	return listed
}

// listState is whether a lookup in this directory serves the record, and
// when it does not, why. A view that cannot be judged, or a config that
// ignores a config file of another version, proves nothing about a record
// of token-cache.yaml: the reader neither serves nor removes it then, and
// it counts as in use.
func (a *CacheAnchor) listState(info CachedCredInfo) (bool, NotInUseReason, string) {
	rec := info.rec
	if info.File == TokensNotInUseFile {
		if rec == nil || rec.NotInUseReason == "" {
			return false, NotInUseConfigChanged, configChangedMessage
		}
		return false, rec.NotInUseReason, cmp.Or(rec.NotInUseMessage, configChangedMessage)
	}
	if strings.HasPrefix(info.Key, KeptTokenKeyPrefix) {
		return false, NotInUseConfigChanged, configChangedMessage
	}
	// A refusal is a local fact: it holds whether or not the view can be
	// judged.
	if rec != nil && !rec.RefusedAt.IsZero() {
		return false, NotInUseRefusedByServer, refusedByServerMessage(rec.RefusedAnswer)
	}
	if rec == nil || !a.judgeable() || a.Cfg.IgnoresFile() {
		return true, "", ""
	}
	if a.validFor(info.Key, *rec) {
		return true, "", ""
	}
	if a.Cfg.recordNamesUnusableEntry(*rec) {
		return false, NotInUseEntryURLUnusable, entryURLUnusableMessage
	}
	if rec.Dir != "" && a.Dir != "" {
		switch a.recordDirectory(rec.Dir) {
		case dirOther, dirMissing:
			return false, NotInUseOtherDirectory, "written in " + rec.Dir + ", not this directory"
		case dirUnknown:
			return false, NotInUseConfigChanged, configChangedMessage
		}
	}
	reason, message := a.Cfg.notInUseReason(*rec)
	return false, reason, message
}

// TokenNotInUse is a record of tokens-not-in-use.yaml as config status
// lists it.
type TokenNotInUse struct {
	Key      string          `json:"key"`
	TokenRef clierr.TokenRef `json:"tokenRef"`
	Server   string          `json:"server,omitempty"`
	Cluster  string          `json:"cluster,omitempty"`
	// Owner is the user the token was created for, when recorded.
	Owner   string         `json:"owner,omitempty"`
	Expiry  time.Time      `json:"expiry,omitzero"`
	Reason  NotInUseReason `json:"reason"`
	Message string         `json:"message"`
}

// TokensNotInUse reads tokens-not-in-use.yaml in dir, without the
// token-cache lock and writing nothing, and returns its live records with a
// token reference, soonest expiry first (a record with no expiry last, then
// by key). A file that cannot be read is a *CacheReadError that names it.
func TokensNotInUse(dir string) ([]TokenNotInUse, error) {
	m, err := newFileStore(dir, &noticeBuffer{}).readNotInUse()
	if err != nil {
		return nil, cacheFileError(TokensNotInUseFile, err)
	}
	now := time.Now()
	out := []TokenNotInUse{}
	for _, key := range sortedKeys(m) {
		c := m[key]
		if c.TokenRef == nil || (!c.Expiry.IsZero() && now.After(c.Expiry)) {
			continue
		}
		reason, message := c.NotInUseReason, c.NotInUseMessage
		if reason == "" {
			reason, message = NotInUseConfigChanged, configChangedMessage
		}
		out = append(out, TokenNotInUse{Key: key, TokenRef: *c.TokenRef, Server: c.Server, Cluster: c.Cluster, Owner: c.TokenUserID,
			Expiry: c.Expiry, Reason: reason, Message: cmp.Or(message, configChangedMessage)})
	}
	slices.SortStableFunc(out, func(x, y TokenNotInUse) int {
		switch {
		case x.Expiry.IsZero() && y.Expiry.IsZero():
			return 0
		case x.Expiry.IsZero():
			return 1
		case y.Expiry.IsZero():
			return -1
		}
		return x.Expiry.Compare(y.Expiry)
	})
	return out, nil
}

// notInUseReason is the reason a reader stores for a record the config does
// not serve, the first that matches, with its plain message.
func (c *Config) notInUseReason(rec cachedCred) (NotInUseReason, string) {
	if rec.Version != cacheRecordVersion {
		return NotInUseOtherVersion, "written by another version of the CLI"
	}
	if rec.TokenReuse != nil && *rec.TokenReuse != c.TokenReuse {
		if c.TokenReuse {
			return NotInUseTokenReuse, "token reuse was turned on"
		}
		return NotInUseTokenReuse, "token reuse was turned off"
	}
	moved := func(name, id string) bool {
		s, ok := c.LookupEntry(name)
		return name != "" && id != "" && ok && s.CacheBindingID != id
	}
	if moved(rec.Entry, rec.BindingID) {
		return NotInUseLogin, "the credential of " + rec.Entry + " changed since it was cached"
	}
	if rec.Entries != nil {
		for _, e := range *rec.Entries {
			if moved(e.Name, e.BindingID) {
				return NotInUseLogin, "the credential of " + e.Name + " changed since it was cached"
			}
		}
		for _, e := range *rec.Entries {
			if s, ok := c.LookupEntry(e.Name); rec.AuthConfig != "" && ok && s.AuthConfig != "" && e.AuthConfig == "" {
				return NotInUseAuthConfigRecorded, e.Name + " recorded an auth config since it was cached"
			}
		}
	}
	return NotInUseConfigChanged, configChangedMessage
}

const configChangedMessage = "the profiles and kubectl logins changed since it was cached"

// CacheRecordRemovedError is the miss of a reader that moved the record at
// its key to tokens-not-in-use.yaml (Moved), or deleted a live record with
// a token reference that another directory wrote. It is ErrNoToken to
// errors.Is, so a caller that does not report it still sees a miss; one
// that does tells the user once, since the record has left its key.
type CacheRecordRemovedError struct {
	Moved bool
	// Key is the key the record is under now when moved (a kept-token:
	// key), the key it was deleted from otherwise.
	Key      string
	Name     string
	Server   string
	Cluster  string
	TokenRef clierr.TokenRef
	// Dir is the directory the record names.
	Dir string
	// Reason and Message say why a moved record is not in use.
	Reason  NotInUseReason
	Message string
}

func (e *CacheRecordRemovedError) Error() string {
	if e.Moved {
		return "the cache record is not in use; moved to " + e.Key
	}
	return "the cache record of another directory was removed: " + e.Key
}

func (e *CacheRecordRemovedError) Is(target error) bool { return target == ErrNoToken }

// readerAction is what a reader does with a record at its key that it does
// not serve and that its view proves is not this directory's to serve.
type readerAction int

const (
	readerDelete readerAction = iota
	readerMove
	readerDeleteOtherDirectory
	readerLeave
)

// readerActionFor decides the record's fate. An expired record, and a live
// record with no token reference, are deleted; a live record with a token
// reference moves when it is this directory's (an empty directory counts:
// such a record was written here before records named one) and is deleted
// when another directory, existing or missing, wrote it. A stat that fails
// in any other way deletes nothing: a record with a token reference moves
// (unknown reports that, for the reason), any other stays at its key.
func (a *CacheAnchor) readerActionFor(rec cachedCred, live bool) (act readerAction, unknown bool) {
	if !live {
		return readerDelete, false
	}
	v := dirThis
	if rec.Dir != "" && a.Dir != "" {
		v = a.recordDirectory(rec.Dir)
	}
	switch {
	case rec.TokenRef == nil && v == dirUnknown:
		return readerLeave, false
	case rec.TokenRef == nil:
		return readerDelete, false
	case v == dirThis:
		return readerMove, false
	case v == dirUnknown:
		return readerMove, true
	}
	return readerDeleteOtherDirectory, false
}

// moveNotInUse moves the record at key of inUse to notInUse with its reason,
// under its kept-token: key, and returns that key. When notInUse already
// holds the token (an earlier move whose second write failed), only the
// record at key goes. Then every token found in both files is settled to
// one record: the one at its key when the anchor serves it there, the copy
// otherwise.
func (a *CacheAnchor) moveNotInUse(inUse, notInUse map[string]cachedCred, key string, reason NotInUseReason, message string) string {
	rec := inUse[key]
	delete(inUse, key)
	kept := ""
	for k, c := range notInUse {
		if c.Token == rec.Token && c.Server == rec.Server && c.TokenRef != nil {
			kept = k
		}
	}
	if kept == "" {
		rec.NotInUseReason, rec.NotInUseMessage = reason, message
		kept = keepCachedRecord(notInUse, rec, inUse)
	}
	now := time.Now()
	for kk, nc := range notInUse {
		if nc.TokenRef == nil {
			continue
		}
		for k, c := range inUse {
			if c.Token != nc.Token || c.Server != nc.Server {
				continue
			}
			if (c.Expiry.IsZero() || !now.After(c.Expiry)) && a.validFor(k, c) {
				delete(notInUse, kk)
			} else {
				delete(inUse, k)
			}
		}
	}
	return kept
}

// cacheWriteChecks holds the write check a test installed and what it
// found.
var cacheWriteChecks struct {
	mu         sync.Mutex
	on         bool
	violations []string
}

func cacheWriteCheckOn() bool {
	cacheWriteChecks.mu.Lock()
	defer cacheWriteChecks.mu.Unlock()
	return cacheWriteChecks.on
}

// CheckCacheWritesForTest installs, for the rest of the test binary, a check
// of every write of the two cache files: a live record with a token
// reference removed from its key, whose token is in neither file after the
// write, must come with a reason. The check never fails the write; it
// records each violation with the stack of the write. A TestMain calls it
// before m.Run and passes the code m.Run returned to the function it
// returns, which lists the violations on w and returns 1 when there is one.
// Not for production.
func CheckCacheWritesForTest() func(code int, w io.Writer) int {
	cacheWriteChecks.mu.Lock()
	cacheWriteChecks.on = true
	cacheWriteChecks.mu.Unlock()
	return func(code int, w io.Writer) int {
		cacheWriteChecks.mu.Lock()
		defer cacheWriteChecks.mu.Unlock()
		if len(cacheWriteChecks.violations) == 0 {
			return code
		}
		text := fmt.Sprintf("%d cache file write(s) removed a live cache record with a token reference and gave no reason:\n%s\n",
			len(cacheWriteChecks.violations), strings.Join(cacheWriteChecks.violations, "\n"))
		if _, err := io.WriteString(w, text); err != nil {
			return 1
		}
		return 1
	}
}

// checkWrite compares what this store read under the lock with what w
// writes and records each removal without a reason.
func (f *fileStore) checkWrite(w cacheWrite) {
	defer func() { f.checkRead = nil }()
	type file struct {
		name, path string
		next       map[string]cachedCred
	}
	files := []file{{TokensNotInUseFile, f.notInUsePath, w.notInUse}, {TokenCacheFile, f.cachePath, w.inUse}}
	after := map[string]bool{}
	before := make([]map[string]cachedCred, len(files))
	for i, fl := range files {
		before[i] = f.checkRead[fl.path]
		if before[i] == nil && slices.Contains(w.remove, fl.name) {
			before[i], _ = readCacheFile(fl.path, &noticeBuffer{})
		}
		switch {
		case slices.Contains(w.remove, fl.name):
			files[i].next = map[string]cachedCred{}
		case fl.next == nil:
			files[i].next = before[i]
		}
		for _, c := range files[i].next {
			after[c.Token] = true
		}
	}
	if w.reason != "" {
		return
	}
	now := time.Now()
	var found []string
	for i, fl := range files {
		for _, key := range sortedKeys(before[i]) {
			c := before[i][key]
			if _, still := fl.next[key]; still || c.TokenRef == nil || after[c.Token] || (!c.Expiry.IsZero() && now.After(c.Expiry)) {
				continue
			}
			found = append(found, fmt.Sprintf("  %s: %s (token %s/%s)\n%s", fl.name, key, c.TokenRef.Kind, c.TokenRef.Name,
				indent(string(debug.Stack()))))
		}
	}
	if len(found) > 0 {
		cacheWriteChecks.mu.Lock()
		cacheWriteChecks.violations = append(cacheWriteChecks.violations, found...)
		cacheWriteChecks.mu.Unlock()
	}
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n    ")
}
