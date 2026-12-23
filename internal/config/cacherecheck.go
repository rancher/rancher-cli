package config

import (
	"slices"
	"time"
)

// RefusedAnswer is the server's response when it refused a cached token, as
// the cache record keeps it. The values are a fixed list written by the CLI,
// never text from the server. A record read back can be shown without
// escaping.
type RefusedAnswer string

const (
	// AnswerUnauthorized is a 401 from the Rancher proxy.
	AnswerUnauthorized RefusedAnswer = "HTTP 401"
	// AnswerUnauthorizedAtEndpoint is a 401 from an Authorized Cluster
	// Endpoint.
	AnswerUnauthorizedAtEndpoint RefusedAnswer = "HTTP 401 at the Authorized Cluster Endpoint"
	// AnswerNoCluster is the 404 Rancher's proxy gives for a cluster that
	// does not exist.
	AnswerNoCluster RefusedAnswer = "HTTP 404, no cluster available"
)

// RefusedAnswers is every value of RefusedAnswer.
func RefusedAnswers() []RefusedAnswer {
	return []RefusedAnswer{AnswerUnauthorized, AnswerUnauthorizedAtEndpoint, AnswerNoCluster}
}

// Listed reports whether a is one of RefusedAnswers. A record that a hand
// edit or a newer build wrote can have another text, which is never shown.
func (a RefusedAnswer) Listed() bool { return slices.Contains(RefusedAnswers(), a) }

// cacheClock is the time source of the cache records' check times. A var
// so tests move it.
var cacheClock = time.Now

// CacheNow is the time that the cache records' check times and the decision
// on them use.
func CacheNow() time.Time { return cacheClock() }

// SetCacheClockForTest replaces the time source of the check times for the
// current test run; call the returned restore in cleanup. Not for
// production.
func SetCacheClockForTest(now func() time.Time) (restore func()) {
	old := cacheClock
	cacheClock = now
	return func() { cacheClock = old }
}

// CacheRecordState is what a cache record's two times say about it.
type CacheRecordState int

const (
	// CacheRecordCurrent: no refusal, and checked within the interval.
	CacheRecordCurrent CacheRecordState = iota
	// CacheRecordDue: no refusal, and not checked within the interval.
	CacheRecordDue
	// CacheRecordRefused: the server refused it within the interval.
	CacheRecordRefused
	// CacheRecordRefusedDue: the server refused it, and neither time is
	// within the interval.
	CacheRecordRefusedDue
)

func (s CacheRecordState) String() string {
	switch s {
	case CacheRecordCurrent:
		return "current"
	case CacheRecordDue:
		return "due"
	case CacheRecordRefused:
		return "refused"
	case CacheRecordRefusedDue:
		return "refused and due"
	}
	return "unknown"
}

// timeWithin reports whether t is not later than now and less than interval
// before it. An unset time, and a time later than now (the clock moved
// back), are never within the interval.
func timeWithin(t, now time.Time, interval time.Duration) bool {
	return !t.IsZero() && !t.After(now) && now.Sub(t) < interval
}

// CacheRecordStateOf is the one decision of a record's state from its check
// time and its refusal time (zero for none), the clock of CacheNow and the
// interval; each time is judged on its own.
func CacheRecordStateOf(checkedAt, refusedAt time.Time, interval time.Duration) CacheRecordState {
	now := CacheNow()
	if refusedAt.IsZero() {
		if timeWithin(checkedAt, now, interval) {
			return CacheRecordCurrent
		}
		return CacheRecordDue
	}
	if timeWithin(refusedAt, now, interval) || timeWithin(checkedAt, now, interval) {
		return CacheRecordRefused
	}
	return CacheRecordRefusedDue
}

// State is CacheRecordStateOf for the times of d.
func (d CachedCredDetail) State(interval time.Duration) CacheRecordState {
	return CacheRecordStateOf(d.CheckedAt, d.RefusedAt, interval)
}

// refusedByServerText is why a record the server refused is not in use.
const refusedByServerText = "the server refused it when the exec plugin checked it"

// refusedByServerMessage is refusedByServerText with the response, when the
// response is on the fixed list.
func refusedByServerMessage(answer RefusedAnswer) string {
	if !answer.Listed() {
		return refusedByServerText
	}
	return refusedByServerText + " (" + string(answer) + ")"
}

// detailOf is the detail of rec as the reader of anchor sees it.
func (a *CacheAnchor) detailOf(rec cachedCred) CachedCredDetail {
	return CachedCredDetail{
		Token:           rec.Token,
		Expiry:          rec.Expiry,
		ReadyEndpoints:  rec.ReadyEndpoints,
		CheckedAt:       rec.CheckedAt,
		RefusedAt:       rec.RefusedAt,
		RefusedAnswer:   rec.RefusedAnswer,
		ReplacementOwed: rec.ReplacementOwed,
		PausedEntry:     a.pausedEntryOf(rec),
	}
}

// pausedEntryOf is the first entry among rec's Entry and Entries whose cache
// writes are paused in the anchor's config, or empty for none.
func (a *CacheAnchor) pausedEntryOf(rec cachedCred) string {
	if a == nil || a.Cfg == nil {
		return ""
	}
	names := []string{rec.Entry}
	if rec.Entries != nil {
		for _, e := range *rec.Entries {
			names = append(names, e.Name)
		}
	}
	for _, name := range names {
		if name != "" && a.Cfg.Entry(name).Paused() {
			return name
		}
	}
	return ""
}

// cacheClaimHook, when set by a test, runs after ClaimCachedCredCheck read
// the record and before it writes the check time. Nil in production.
var cacheClaimHook func()

// liveRecord reports whether rec has not expired.
func liveRecord(rec cachedCred) bool {
	return rec.Expiry.IsZero() || !CacheNow().After(rec.Expiry)
}

// ClaimCachedCredCheck is the store's claim of the check of key's record
// when it still has token and is due or refused and due: it writes the
// check time, once, and reports true. At most one claim succeeds per
// record per interval, across processes. It never waits: a busy
// token-cache lock, a record that is not due and a write that cannot be
// made in one attempt all report false. An error shows a lock or a write
// that failed for another cause than the lock being busy.
func (f *fileStore) ClaimCachedCredCheck(key, token string, interval time.Duration) (bool, error) {
	claimed := false
	ran, err := f.tryWithCacheLock(func() error {
		m, err := f.readCache()
		if err != nil {
			return err
		}
		c, ok := m[key]
		if !ok || c.Token != token || !liveRecord(c) {
			return nil
		}
		if st := CacheRecordStateOf(c.CheckedAt, c.RefusedAt, interval); st != CacheRecordDue && st != CacheRecordRefusedDue {
			return nil
		}
		if cacheClaimHook != nil {
			cacheClaimHook()
		}
		c.CheckedAt = CacheNow()
		m[key] = c
		if err := f.writeCacheFiles(cacheWrite{inUse: m, oneAttempt: true}); err != nil {
			if fileInUse(err) {
				// Another process holds the file open: the claim is lost,
				// as it is to a process that wrote first.
				return nil
			}
			return err
		}
		claimed = true
		return nil
	})
	if err != nil || !ran {
		return false, err
	}
	return claimed, nil
}

// MarkCachedCredRefused records on key's record, only when it still has
// token, that the server refused it: the time, the response, and whether a
// replacement is pending for it. It reports whether it did.
func (f *fileStore) MarkCachedCredRefused(key, token string, answer RefusedAnswer, owed bool) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	marked := false
	err := f.withCacheLock(func() error {
		m, err := f.readCache()
		if err != nil {
			return err
		}
		c, ok := m[key]
		if !ok || c.Token != token || !liveRecord(c) {
			return nil
		}
		c.RefusedAt, c.RefusedAnswer, c.ReplacementOwed = CacheNow(), answer, owed
		m[key] = c
		if err := f.writeCacheFiles(cacheWrite{inUse: m}); err != nil {
			return err
		}
		marked = true
		return nil
	})
	return marked && err == nil, err
}

// ClearCachedCredRefused removes the refusal from key's record, only when
// it still has token, and reports whether it had it.
func (f *fileStore) ClearCachedCredRefused(key, token string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cleared := false
	err := f.withCacheLock(func() error {
		m, err := f.readCache()
		if err != nil {
			return err
		}
		c, ok := m[key]
		if !ok || c.Token != token || !liveRecord(c) {
			return nil
		}
		cleared = true
		if c.RefusedAt.IsZero() && c.RefusedAnswer == "" && !c.ReplacementOwed {
			return nil
		}
		c.RefusedAt, c.RefusedAnswer, c.ReplacementOwed = time.Time{}, "", false
		m[key] = c
		return f.writeCacheFiles(cacheWrite{inUse: m})
	})
	return cleared && err == nil, err
}

// ReplaceRequest is the result of an attempt to replace a cached token
// that the server refused.
type ReplaceRequest struct {
	// OldToken is the refused token the attempt replaces.
	OldToken string
	// NewToken is the token the attempt created, empty when no record is
	// to be written for it: none was created, or the new token cannot be
	// cached.
	NewToken string
	// RefusedAnswer is the response the server gave for NewToken, empty when
	// the server accepted it. A refused new token is written as a record
	// that is never served.
	RefusedAnswer RefusedAnswer
	// Expiry, Name, ServerHost, Cluster and Binding are what NewToken's
	// record is written with, as SetCachedCred takes them.
	Expiry                    time.Time
	Name, ServerHost, Cluster string
	Binding                   CacheBinding
}

// ReplaceResult is what ReplaceRefusedCachedCred did.
type ReplaceResult int

const (
	// ReplaceWritten: the key now has the new record, and the old record
	// was moved or deleted when it was still there.
	ReplaceWritten ReplaceResult = iota
	// ReplaceKeyChanged: another writer changed the key since the refusal
	// was recorded. Nothing was written.
	ReplaceKeyChanged
	// ReplaceMoved: the request has no record to write, and the old
	// record was moved or deleted.
	ReplaceMoved
	// ReplaceNoRecord: the key had no record and nothing was written.
	ReplaceNoRecord
)

func (r ReplaceResult) String() string {
	switch r {
	case ReplaceWritten:
		return "written"
	case ReplaceKeyChanged:
		return "key changed"
	case ReplaceMoved:
		return "moved"
	case ReplaceNoRecord:
		return "no record"
	}
	return "unknown"
}

// ReplaceRefusedCachedCred is the one write that ends the replacement of a
// refused token, under the waiting cache lock. It reads the key again first:
// a record that still has req.OldToken with its refusal and its pending
// replacement is moved to tokens-not-in-use.yaml, or deleted when it has no
// token reference, and the new record is written in the same write; a record
// of any other state was left by another writer and wins; an empty key takes
// the new record only when it is accepted. It serves nothing and returns no
// token.
func (f *fileStore) ReplaceRefusedCachedCred(key string, req ReplaceRequest) (ReplaceResult, error) {
	if req.NewToken != "" {
		if err := req.Binding.writable(); err != nil {
			return ReplaceKeyChanged, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	result := ReplaceKeyChanged
	err := f.withCacheLock(func() error {
		m, err := f.readCache()
		if err != nil {
			return err
		}
		old, has := m[key]
		owedHere := has && old.Token == req.OldToken && !old.RefusedAt.IsZero() && old.ReplacementOwed
		accepted := req.RefusedAnswer == ""
		w := cacheWrite{inUse: m}
		switch {
		case owedHere:
			if old.TokenRef != nil {
				notInUse, nerr := f.readNotInUse()
				if nerr != nil {
					return cacheFileError(TokensNotInUseFile, nerr)
				}
				old.NotInUseReason, old.NotInUseMessage = NotInUseRefusedByServer, refusedByServerMessage(old.RefusedAnswer)
				delete(m, key)
				keepCachedRecord(notInUse, old, m)
				w.notInUse = notInUse
			} else {
				delete(m, key)
			}
			result = ReplaceMoved
		case !has && req.NewToken != "" && accepted:
			result = ReplaceNoRecord
		case !has:
			result = ReplaceNoRecord
			return nil
		default:
			return nil
		}
		if req.NewToken != "" && (owedHere || accepted) {
			rec := req.Binding.record(req.NewToken, req.Expiry, req.Name, req.ServerHost, req.Cluster)
			rec.CheckedAt = CacheNow()
			if !accepted {
				rec.RefusedAt, rec.RefusedAnswer = rec.CheckedAt, req.RefusedAnswer
			}
			m[key] = rec
			result = ReplaceWritten
		}
		return f.writeCacheFiles(w)
	})
	if err != nil {
		return ReplaceKeyChanged, err
	}
	return result, nil
}
