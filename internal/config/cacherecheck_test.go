package config

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testRecheckInterval = 2 * time.Minute

// useClock sets the cache clock to a fixed time that tests move with the
// returned function, and restores it at the end of the test.
func useClock(t *testing.T) (now func() time.Time, advance func(time.Duration)) {
	t.Helper()
	var mu sync.Mutex
	cur := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	t.Cleanup(SetCacheClockForTest(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}))
	return func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return cur
		}, func(d time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			cur = cur.Add(d)
		}
}

// refusedRecord is the fixture's own record held at key k, checked at
// checkedAt, and refused at refusedAt when that is set.
func (x *readerFixture) refusedRecord(token string, checkedAt, refusedAt time.Time, owed bool) cachedCred {
	rec := x.ownRecord(token)
	rec.CheckedAt, rec.RefusedAt, rec.ReplacementOwed = checkedAt, refusedAt, owed
	if !refusedAt.IsZero() {
		rec.RefusedAnswer = AnswerUnauthorized
	}
	return rec
}

// TestCacheRecordStateOf asserts the state of a record from its two times:
// each time is judged on its own, an unset time and a time later than now
// are never within the interval, and a refusal time sets the refused states.
func TestCacheRecordStateOf(t *testing.T) {
	now, _ := useClock(t)
	at := func(d time.Duration) time.Time { return now().Add(d) }
	var none time.Time
	for _, tc := range []struct {
		name                 string
		checkedAt, refusedAt time.Time
		want                 CacheRecordState
	}{
		{"checked a moment ago", at(-time.Second), none, CacheRecordCurrent},
		{"checked just inside the interval", at(-testRecheckInterval + time.Nanosecond), none, CacheRecordCurrent},
		{"checked exactly one interval ago", at(-testRecheckInterval), none, CacheRecordDue},
		{"checked long ago", at(-time.Hour), none, CacheRecordDue},
		{"never checked", none, none, CacheRecordDue},
		{"checked in the future", at(time.Second), none, CacheRecordDue},
		{"refused a moment ago", at(-time.Hour), at(-time.Second), CacheRecordRefused},
		{"checked a moment ago and refused long ago", at(-time.Second), at(-time.Hour), CacheRecordRefused},
		{"refused and checked long ago", at(-time.Hour), at(-time.Hour), CacheRecordRefusedDue},
		{"refused and never checked", none, at(-time.Hour), CacheRecordRefusedDue},
		{"refused in the future", at(-time.Hour), at(time.Minute), CacheRecordRefusedDue},
		{"refused in the future and checked a moment ago", at(-time.Second), at(time.Minute), CacheRecordRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, CacheRecordStateOf(tc.checkedAt, tc.refusedAt, testRecheckInterval))
			assert.Equal(t, tc.want, CachedCredDetail{CheckedAt: tc.checkedAt, RefusedAt: tc.refusedAt}.State(testRecheckInterval))
		})
	}
}

// TestRefusedResponsesAreAFixedList asserts the three responses and their text,
// and that a text outside the list is not listed and never reaches a message.
func TestRefusedResponsesAreAFixedList(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []RefusedAnswer{"HTTP 401", "HTTP 401 at the Authorized Cluster Endpoint", "HTTP 404, no cluster available"}, RefusedAnswers())
	for _, a := range RefusedAnswers() {
		assert.True(t, a.Listed())
		assert.Contains(t, refusedByServerMessage(a), "("+string(a)+")")
	}
	assert.False(t, RefusedAnswer("HTTP 401 and more").Listed())
	assert.False(t, RefusedAnswer("").Listed())
	assert.Equal(t, refusedByServerText, refusedByServerMessage("anything else"))
}

// TestSetCachedCredWritesTheCheckTime asserts that a record the CLI writes is
// current at once. The first hit after a create sends no request.
func TestSetCachedCredWritesTheCheckTime(t *testing.T) {
	now, advance := useClock(t)
	x := newReaderFixture(t)
	b := CacheBindingFor(x.canon, mustLoad(t, x.dir), "prod")
	require.NoError(t, x.store.SetCachedCred("k", "tok", time.Now().Add(time.Hour), "prod", "https://r.ex", "c-1", b))
	d, _, err := x.read("k")
	require.NoError(t, err)
	assert.Equal(t, now(), d.CheckedAt)
	assert.True(t, d.RefusedAt.IsZero())
	assert.Equal(t, CacheRecordCurrent, d.State(testRecheckInterval))
	advance(testRecheckInterval)
	d, _, err = x.read("k")
	require.NoError(t, err)
	assert.Equal(t, CacheRecordDue, d.State(testRecheckInterval))
}

func mustLoad(t *testing.T, dir string) *Config {
	t.Helper()
	cfg, err := Load(FilePath(dir))
	require.NoError(t, err)
	return cfg
}

// TestReadsReturnTheValuesOfTheRecord asserts that the detail read and the
// read-only read return the check time, the refusal, its response and the
// pending replacement as the record has them, and the first paused entry.
func TestReadsReturnTheValuesOfTheRecord(t *testing.T) {
	now, _ := useClock(t)
	x := newReaderFixture(t)
	rec := x.refusedRecord("t1", now().Add(-time.Hour), now().Add(-time.Minute), true)
	rec.RefusedAnswer = AnswerNoCluster
	x.write(map[string]cachedCred{"k": rec})
	want := CachedCredDetail{Token: "t1", CheckedAt: rec.CheckedAt, RefusedAt: rec.RefusedAt, RefusedAnswer: AnswerNoCluster, ReplacementOwed: true}

	d, _, err := x.read("k")
	require.NoError(t, err)
	want.Expiry = d.Expiry
	assert.Equal(t, want, d)

	ro, _, err := ReadOnlyCachedCred(x.dir, "k", testAnchor(t, x.dir))
	require.NoError(t, err)
	assert.Equal(t, want, ro)

	x.edit(func(c *Config) { s := c.Entry("prod"); s.CacheWritesPaused = PauseNoLock; c.SetEntry("prod", s) })
	d, _, err = x.read("k")
	require.NoError(t, err)
	assert.Equal(t, "prod", d.PausedEntry, "the entry the record is bound to is paused")
	ro, _, err = ReadOnlyCachedCred(x.dir, "k", testAnchor(t, x.dir))
	require.NoError(t, err)
	assert.Equal(t, "prod", ro.PausedEntry)
}

// TestGetCachedCredNeverServesARefusedRecord asserts that the read that
// returns a token refuses a record with a refusal, and that the detail read
// still returns it.
func TestGetCachedCredNeverServesARefusedRecord(t *testing.T) {
	now, _ := useClock(t)
	x := newReaderFixture(t)
	x.write(map[string]cachedCred{"ok": x.ownRecord("t1"), "refused": x.refusedRecord("t2", now(), now(), false)})
	a := testAnchor(t, x.dir)
	tok, _, err := x.store.GetCachedCred("ok", a)
	require.NoError(t, err)
	assert.Equal(t, "t1", tok)
	tok, _, err = x.store.GetCachedCred("refused", a)
	require.ErrorIs(t, err, ErrNoToken)
	assert.Empty(t, tok, "a refused record's token is never returned")
	d, err := x.store.GetCachedCredDetail("refused", a)
	require.NoError(t, err)
	assert.Equal(t, "t2", d.Token)
}

// TestEveryWriteKeepsTheCheckAndRefusalFieldsItDoesNotOwn asserts that each
// writer that does not own a value keeps the check time, the refusal, its
// response and the pending replacement of a record, and that a moved record
// keeps them with its token reference and uid.
func TestEveryWriteKeepsTheCheckAndRefusalFieldsItDoesNotOwn(t *testing.T) {
	now, _ := useClock(t)
	checked, refused := now().Add(-time.Hour), now().Add(-time.Minute)
	keep := func(t *testing.T, got cachedCred, checkedAt, refusedAt time.Time, owed bool) {
		t.Helper()
		assert.Equal(t, checkedAt, got.CheckedAt)
		assert.Equal(t, refusedAt, got.RefusedAt)
		assert.Equal(t, AnswerUnauthorized, got.RefusedAnswer)
		assert.Equal(t, owed, got.ReplacementOwed)
	}
	for _, tc := range []struct {
		name string
		act  func(t *testing.T, x *readerFixture)
		// written is the refusal time the record is written with, and
		// checkedAt and refusedAt are the times it holds after the write.
		written, checkedAt, refusedAt time.Time
	}{
		{"the readiness mark", func(t *testing.T, x *readerFixture) {
			t.Helper()
			ok, err := x.store.MarkCachedCredReady("k", "t1", "fp")
			require.NoError(t, err)
			require.True(t, ok)
		}, refused, checked, refused},
		{"a claim of a refused and due record", func(t *testing.T, x *readerFixture) {
			t.Helper()
			ok, err := x.store.ClaimCachedCredCheck("k", "t1", testRecheckInterval)
			require.NoError(t, err)
			require.True(t, ok)
		}, checked, now(), checked},
		{"a mark of the refusal again", func(t *testing.T, x *readerFixture) {
			t.Helper()
			ok, err := x.store.MarkCachedCredRefused("k", "t1", AnswerUnauthorized, true)
			require.NoError(t, err)
			require.True(t, ok)
		}, refused, checked, now()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newReaderFixture(t)
			x.write(map[string]cachedCred{"k": x.refusedRecord("t1", checked, tc.written, true)})
			tc.act(t, x)
			inUse, _ := x.files()
			assert.Equal(t, "t1", inUse["k"].Token)
			keep(t, inUse["k"], tc.checkedAt, tc.refusedAt, true)
		})
	}
	t.Run("a move", func(t *testing.T) {
		x := newReaderFixture(t)
		rec := x.refusedRecord("t1", checked, refused, true)
		rec.TokenRef.UID = "uid-t1"
		x.write(map[string]cachedCred{"k": rec})
		res, err := x.store.ReplaceRefusedCachedCred("k", ReplaceRequest{OldToken: "t1"})
		require.NoError(t, err)
		assert.Equal(t, ReplaceMoved, res)
		_, notInUse := x.files()
		require.Len(t, notInUse, 1)
		for _, moved := range notInUse {
			keep(t, moved, checked, refused, true)
			require.NotNil(t, moved.TokenRef)
			assert.Equal(t, "uid-t1", moved.TokenRef.UID, "the moved record keeps the uid")
			assert.Equal(t, NotInUseRefusedByServer, moved.NotInUseReason)
		}
	})
}

func claimTestStore(t *testing.T, x *readerFixture) *fileStore {
	t.Helper()
	return newFileStore(x.dir, &noticeBuffer{})
}

// TestClaimSucceedsOncePerRecordPerInterval asserts that a due record and a
// refused and due record are claimed once with one clock, and that a
// current record, a refused record within the interval, another token, an
// absent key and an expired record are never claimed.
func TestClaimSucceedsOncePerRecordPerInterval(t *testing.T) {
	now, advance := useClock(t)
	for _, tc := range []struct {
		name      string
		rec       func(x *readerFixture) cachedCred
		token     string
		claimable bool
	}{
		{"a due record", func(x *readerFixture) cachedCred { return x.refusedRecord("t1", time.Time{}, time.Time{}, false) }, "t1", true},
		{"a record checked long ago", func(x *readerFixture) cachedCred {
			return x.refusedRecord("t1", now().Add(-time.Hour), time.Time{}, false)
		}, "t1", true},
		{"a refused and due record", func(x *readerFixture) cachedCred {
			return x.refusedRecord("t1", now().Add(-time.Hour), now().Add(-time.Hour), false)
		}, "t1", true},
		{"a current record", func(x *readerFixture) cachedCred {
			return x.refusedRecord("t1", now().Add(-time.Second), time.Time{}, false)
		}, "t1", false},
		{"a refused record within the interval", func(x *readerFixture) cachedCred {
			return x.refusedRecord("t1", now().Add(-time.Hour), now().Add(-time.Second), false)
		}, "t1", false},
		{"another token", func(x *readerFixture) cachedCred { return x.refusedRecord("t1", time.Time{}, time.Time{}, false) }, "t2", false},
		{"an expired record", func(x *readerFixture) cachedCred {
			rec := x.refusedRecord("t1", time.Time{}, time.Time{}, false)
			rec.Expiry = CacheNow().Add(-time.Minute)
			return rec
		}, "t1", false},
		{"a record that the cache clock says has expired", func(x *readerFixture) cachedCred {
			// Live by the wall clock and expired by the cache clock, on any date.
			target := time.Now().Add(2 * time.Hour)
			advance(target.Sub(now()))
			rec := x.refusedRecord("t1", time.Time{}, time.Time{}, false)
			rec.Expiry = target.Add(-time.Hour)
			return rec
		}, "t1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newReaderFixture(t)
			x.write(map[string]cachedCred{"k": tc.rec(x)})
			s := claimTestStore(t, x)
			got, err := s.ClaimCachedCredCheck("k", tc.token, testRecheckInterval)
			require.NoError(t, err)
			assert.Equal(t, tc.claimable, got, "the first claim")
			got, err = s.ClaimCachedCredCheck("k", tc.token, testRecheckInterval)
			require.NoError(t, err)
			assert.False(t, got, "the second claim with the same clock is never granted")
			if tc.claimable {
				inUse, _ := x.files()
				assert.Equal(t, now(), inUse["k"].CheckedAt)
				advance(testRecheckInterval)
				got, err = s.ClaimCachedCredCheck("k", tc.token, testRecheckInterval)
				require.NoError(t, err)
				assert.True(t, got, "a claim is granted again after the interval")
			}
		})
	}
	t.Run("an absent key", func(t *testing.T) {
		x := newReaderFixture(t)
		got, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
		require.NoError(t, err)
		assert.False(t, got)
	})
}

// TestConcurrentClaimsGrantOne asserts that with separate stores on one
// directory, which the file lock serializes as it does processes, one due
// record is claimed once, and that a claim held between its read and its
// write makes a second claim return not claimed instead of waiting.
func TestConcurrentClaimsGrantOne(t *testing.T) {
	useClock(t)
	t.Run("parallel claims", func(t *testing.T) {
		x := newReaderFixture(t)
		x.write(map[string]cachedCred{"k": x.refusedRecord("t1", time.Time{}, time.Time{}, false)})
		const n = 8
		var granted atomic.Int32
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				got, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
				errs[i] = err
				if got {
					granted.Add(1)
				}
			})
		}
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
		assert.Equal(t, int32(1), granted.Load(), "one claim of %d is granted", n)
	})
	t.Run("a claim held between its read and its write", func(t *testing.T) {
		x := newReaderFixture(t)
		x.write(map[string]cachedCred{"k": x.refusedRecord("t1", time.Time{}, time.Time{}, false)})
		held, release := make(chan struct{}), make(chan struct{})
		var first atomic.Bool
		cacheClaimHook = func() {
			if first.CompareAndSwap(false, true) {
				close(held)
				<-release
			}
		}
		t.Cleanup(func() { cacheClaimHook = nil })
		results := make(chan bool, 1)
		go func() {
			got, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
			assert.NoError(t, err)
			results <- got
		}()
		<-held
		second, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
		require.NoError(t, err)
		assert.False(t, second, "a claim made while another holds the lock is not granted")
		close(release)
		assert.True(t, <-results, "the claim that held the lock is granted")
		third, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
		require.NoError(t, err)
		assert.False(t, third, "the record is current after the first claim")
	})
}

// TestClaimNeverWaitsForTheCacheLock asserts that a claim under a token-cache
// lock that another store holds returns not claimed at once, with the wait
// for the lock never called, whatever the lock wait is.
func TestClaimNeverWaitsForTheCacheLock(t *testing.T) {
	useClock(t)
	x := newReaderFixture(t)
	x.write(map[string]cachedCred{"k": x.refusedRecord("t1", time.Time{}, time.Time{}, false)})
	t.Cleanup(SetCacheLockWaitForTest(5 * time.Second))
	var waits atomic.Int32
	t.Cleanup(SetWaitForFlockHookForTest(func() { waits.Add(1) }))

	holder := claimTestStore(t, x)
	holding, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		holder.mu.Lock()
		defer holder.mu.Unlock()
		done <- holder.withCacheLock(func() error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	waits.Store(0)
	start := time.Now()
	got, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
	elapsed := time.Since(start)
	close(release)
	require.NoError(t, <-done)
	require.NoError(t, err)
	assert.False(t, got)
	assert.Zero(t, waits.Load(), "the claim never calls the waiting lock")
	assert.Less(t, elapsed, 4*time.Second)

	got, err = claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
	require.NoError(t, err)
	assert.True(t, got, "the claim succeeds once the lock is free")
}

// TestAClaimLostToAnOpenFileIsNotAnError asserts that a claim whose rename
// fails because another process holds the file open is not granted and is no
// error: a lost claim is the expected result of parallel runs, and an error
// is reported to the user.
func TestAClaimLostToAnOpenFileIsNotAnError(t *testing.T) {
	useClock(t)
	errInUse := errors.New("the file is open in another process")
	onceRenameHook = func(string, string) error { return errInUse }
	fileInUseHook = func(err error) bool { return errors.Is(err, errInUse) }
	t.Cleanup(func() { onceRenameHook, fileInUseHook = nil, nil })
	x := newReaderFixture(t)
	x.write(map[string]cachedCred{"k": x.refusedRecord("t1", time.Time{}, time.Time{}, false)})
	got, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
	require.NoError(t, err)
	assert.False(t, got)
	inUse, _ := x.files()
	assert.True(t, inUse["k"].CheckedAt.IsZero(), "the record is as it was")
	entries, err := os.ReadDir(x.dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasPrefix(e.Name(), "."), "no temporary file stays: %s", e.Name())
	}
}

// TestAClaimWritesWithOneAttempt asserts that the claim writes through the
// one-attempt write: its rename is made once, a rename that fails is not
// retried and leaves the record as it was, and no temporary file stays.
func TestAClaimWritesWithOneAttempt(t *testing.T) {
	now, _ := useClock(t)
	var renames atomic.Int32
	setHook := func(fail bool) {
		renames.Store(0)
		onceRenameHook = func(oldpath, newpath string) error {
			renames.Add(1)
			if fail {
				return errors.New("the rename is refused")
			}
			return renameFileOnce(oldpath, newpath)
		}
		t.Cleanup(func() { onceRenameHook = nil })
	}
	t.Run("a rename that fails", func(t *testing.T) {
		x := newReaderFixture(t)
		x.write(map[string]cachedCred{"k": x.refusedRecord("t1", time.Time{}, time.Time{}, false)})
		setHook(true)
		start := time.Now()
		got, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
		require.ErrorContains(t, err, "the rename is refused")
		assert.False(t, got)
		assert.Equal(t, int32(1), renames.Load(), "one rename attempt, no retry")
		assert.Less(t, time.Since(start), 4*time.Second)
		inUse, _ := x.files()
		assert.True(t, inUse["k"].CheckedAt.IsZero(), "the record is as it was")
		entries, err := os.ReadDir(x.dir)
		require.NoError(t, err)
		for _, e := range entries {
			assert.False(t, strings.HasPrefix(e.Name(), "."), "no temporary file stays: %s", e.Name())
		}
	})
	t.Run("a rename that succeeds", func(t *testing.T) {
		x := newReaderFixture(t)
		x.write(map[string]cachedCred{"k": x.refusedRecord("t1", time.Time{}, time.Time{}, false)})
		setHook(false)
		got, err := claimTestStore(t, x).ClaimCachedCredCheck("k", "t1", testRecheckInterval)
		require.NoError(t, err)
		assert.True(t, got)
		assert.Equal(t, int32(1), renames.Load(), "the claim writes through the one-attempt write")
		inUse, _ := x.files()
		assert.Equal(t, now(), inUse["k"].CheckedAt)
	})
}

// TestMarkCachedCredRefusedMarksTheRecordAtItsKey asserts the first write of
// a refusal: the record stays at its key with the time, the response and the
// pending replacement, moves nowhere, and only a record that still has the
// token and has not expired is marked.
func TestMarkCachedCredRefusedMarksTheRecordAtItsKey(t *testing.T) {
	now, advance := useClock(t)
	x := newReaderFixture(t)
	x.write(map[string]cachedCred{"k": x.ownRecord("t1")})

	ok, err := x.store.MarkCachedCredRefused("k", "t1", AnswerUnauthorizedAtEndpoint, true)
	require.NoError(t, err)
	require.True(t, ok)
	inUse, notInUse := x.files()
	require.Contains(t, inUse, "k", "a marked record stays at its key")
	assert.Empty(t, notInUse, "nothing moves at the refusal")
	assert.Equal(t, now(), inUse["k"].RefusedAt)
	assert.Equal(t, AnswerUnauthorizedAtEndpoint, inUse["k"].RefusedAnswer)
	assert.True(t, inUse["k"].ReplacementOwed)

	advance(time.Minute)
	ok, err = x.store.MarkCachedCredRefused("k", "t1", AnswerNoCluster, false)
	require.NoError(t, err)
	require.True(t, ok)
	inUse, _ = x.files()
	assert.Equal(t, now(), inUse["k"].RefusedAt, "a record refused again is marked again")
	assert.Equal(t, AnswerNoCluster, inUse["k"].RefusedAnswer)
	assert.False(t, inUse["k"].ReplacementOwed, "the pending value is the caller's")

	for name, tc := range map[string]struct{ key, token string }{"another token": {"k", "t2"}, "an absent key": {"other", "t1"}} {
		ok, err = x.store.MarkCachedCredRefused(tc.key, tc.token, AnswerUnauthorized, true)
		require.NoError(t, err, name)
		assert.False(t, ok, name)
	}
	rec := x.ownRecord("t3")
	rec.Expiry = time.Now().Add(-time.Minute)
	inUse, _ = x.files()
	x.write(map[string]cachedCred{"k": inUse["k"], "gone": rec})
	ok, err = x.store.MarkCachedCredRefused("gone", "t3", AnswerUnauthorized, true)
	require.NoError(t, err)
	assert.False(t, ok, "an expired record is not marked")
}

// TestClearCachedCredRefusedRemovesTheRefusal asserts that a record that
// still has the token loses its refusal, its response and its pending
// replacement, and that another token's record is left alone.
func TestClearCachedCredRefusedRemovesTheRefusal(t *testing.T) {
	now, _ := useClock(t)
	x := newReaderFixture(t)
	x.write(map[string]cachedCred{"k": x.refusedRecord("t1", now(), now(), true)})
	ok, err := x.store.ClearCachedCredRefused("k", "t2")
	require.NoError(t, err)
	assert.False(t, ok)
	inUse, _ := x.files()
	assert.False(t, inUse["k"].RefusedAt.IsZero(), "another token's clear changes nothing")

	ok, err = x.store.ClearCachedCredRefused("k", "t1")
	require.NoError(t, err)
	assert.True(t, ok)
	inUse, _ = x.files()
	assert.True(t, inUse["k"].RefusedAt.IsZero())
	assert.Empty(t, inUse["k"].RefusedAnswer)
	assert.False(t, inUse["k"].ReplacementOwed)
	assert.Equal(t, now(), inUse["k"].CheckedAt, "the check time stays")
}

// replaceFixture is a record the server refused once and marked for
// replacement, with a binding that writes a new record for a new token.
func replaceFixture(t *testing.T, withRef bool) (*readerFixture, ReplaceRequest) {
	t.Helper()
	x := newReaderFixture(t)
	rec := x.ownRecord("old")
	rec.TokenRef.UID = "uid-old"
	if !withRef {
		rec.TokenRef = nil
	}
	rec.RefusedAt, rec.RefusedAnswer, rec.ReplacementOwed = CacheNow(), AnswerUnauthorized, true
	x.write(map[string]cachedCred{"k": rec})
	ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-new", UID: "uid-new"}
	b := CacheBindingFor(x.canon, mustLoad(t, x.dir), "prod").WithCreatedToken(ref, "u-1")
	return x, ReplaceRequest{OldToken: "old", NewToken: "new", Expiry: time.Now().Add(time.Hour), Name: "prod",
		ServerHost: "https://r.ex", Cluster: "c-1", Binding: b}
}

// TestReplaceRefusedCachedCredEndsTheAttemptWithOneWrite asserts each case of
// the final write: the old record moves with its reason and uid, or is deleted
// when it has no token reference, and the new record, accepted or refused, is
// written in the same write; a record another writer left wins; and a key
// that no record holds takes only an accepted new token.
func TestReplaceRefusedCachedCredEndsTheAttemptWithOneWrite(t *testing.T) {
	now, _ := useClock(t)
	t.Run("an accepted new token replaces an old record with a token reference", func(t *testing.T) {
		x, req := replaceFixture(t, true)
		res, err := x.store.ReplaceRefusedCachedCred("k", req)
		require.NoError(t, err)
		assert.Equal(t, ReplaceWritten, res)
		inUse, notInUse := x.files()
		assert.Equal(t, "new", inUse["k"].Token)
		assert.Equal(t, now(), inUse["k"].CheckedAt)
		assert.True(t, inUse["k"].RefusedAt.IsZero())
		assert.Equal(t, "uid-new", inUse["k"].TokenRef.UID)
		require.Len(t, notInUse, 1)
		for _, moved := range notInUse {
			assert.Equal(t, "old", moved.Token)
			assert.Equal(t, NotInUseRefusedByServer, moved.NotInUseReason)
			assert.Equal(t, "the server refused it when the exec plugin checked it (HTTP 401)", moved.NotInUseMessage)
			assert.Equal(t, "uid-old", moved.TokenRef.UID, "the moved record keeps the uid")
		}
	})
	t.Run("an old record with no token reference is deleted", func(t *testing.T) {
		x, req := replaceFixture(t, false)
		res, err := x.store.ReplaceRefusedCachedCred("k", req)
		require.NoError(t, err)
		assert.Equal(t, ReplaceWritten, res)
		inUse, notInUse := x.files()
		assert.Equal(t, "new", inUse["k"].Token)
		assert.Empty(t, notInUse, "nothing proves the CLI created the old token")
	})
	t.Run("a refused new token is written and never marked for replacement again", func(t *testing.T) {
		x, req := replaceFixture(t, true)
		req.RefusedAnswer = AnswerNoCluster
		res, err := x.store.ReplaceRefusedCachedCred("k", req)
		require.NoError(t, err)
		assert.Equal(t, ReplaceWritten, res)
		inUse, notInUse := x.files()
		assert.Equal(t, "new", inUse["k"].Token)
		assert.Equal(t, now(), inUse["k"].RefusedAt)
		assert.Equal(t, AnswerNoCluster, inUse["k"].RefusedAnswer)
		assert.False(t, inUse["k"].ReplacementOwed)
		require.NotNil(t, inUse["k"].TokenRef, "the new token stays revocable")
		assert.Len(t, notInUse, 1)
	})
	t.Run("a request with no new token moves the old record", func(t *testing.T) {
		x, req := replaceFixture(t, true)
		req.NewToken = ""
		res, err := x.store.ReplaceRefusedCachedCred("k", req)
		require.NoError(t, err)
		assert.Equal(t, ReplaceMoved, res)
		inUse, notInUse := x.files()
		assert.Empty(t, inUse)
		assert.Len(t, notInUse, 1)
	})
	t.Run("a record another writer left wins", func(t *testing.T) {
		for name, change := range map[string]func(x *readerFixture){
			"another token": func(x *readerFixture) { x.write(map[string]cachedCred{"k": x.ownRecord("other")}) },
			"a cleared refusal": func(x *readerFixture) {
				ok, err := x.store.ClearCachedCredRefused("k", "old")
				require.NoError(t, err)
				require.True(t, ok)
			},
			"a kept new token": func(x *readerFixture) {
				rec := x.refusedRecord("old", now(), now(), false)
				x.write(map[string]cachedCred{"k": rec})
			},
		} {
			for _, noToken := range []bool{false, true} {
				t.Run(name, func(t *testing.T) {
					x, req := replaceFixture(t, true)
					change(x)
					if noToken {
						req.NewToken = ""
					}
					before, beforeNotInUse := x.files()
					res, err := x.store.ReplaceRefusedCachedCred("k", req)
					require.NoError(t, err)
					assert.Equal(t, ReplaceKeyChanged, res)
					after, afterNotInUse := x.files()
					assert.Equal(t, before, after, "nothing is written")
					assert.Equal(t, beforeNotInUse, afterNotInUse)
				})
			}
		}
	})
	t.Run("a key that has no record", func(t *testing.T) {
		for name, tc := range map[string]struct {
			change func(req *ReplaceRequest)
			want   ReplaceResult
			token  string
		}{
			"an accepted new token is written":   {func(*ReplaceRequest) {}, ReplaceWritten, "new"},
			"a refused new token is not written": {func(r *ReplaceRequest) { r.RefusedAnswer = AnswerUnauthorized }, ReplaceNoRecord, ""},
			"no new token":                       {func(r *ReplaceRequest) { r.NewToken = "" }, ReplaceNoRecord, ""},
		} {
			t.Run(name, func(t *testing.T) {
				x, req := replaceFixture(t, true)
				_, _, derr := x.store.DeleteCachedCredsIfUnchanged(map[string]string{"k": "old"})
				require.NoError(t, derr)
				tc.change(&req)
				res, err := x.store.ReplaceRefusedCachedCred("k", req)
				require.NoError(t, err)
				assert.Equal(t, tc.want, res)
				inUse, _ := x.files()
				if tc.token == "" {
					assert.Empty(t, inUse)
					return
				}
				assert.Equal(t, tc.token, inUse["k"].Token)
			})
		}
	})
	t.Run("a paused binding writes nothing and the old record keeps its pending replacement", func(t *testing.T) {
		x, req := replaceFixture(t, true)
		x.edit(func(c *Config) { s := c.Entry("prod"); s.CacheWritesPaused = PauseNoLock; c.SetEntry("prod", s) })
		req.Binding = CacheBindingFor(x.canon, mustLoad(t, x.dir), "prod").WithCreatedToken(req.Binding.tokenRef, "u-1")
		res, err := x.store.ReplaceRefusedCachedCred("k", req)
		require.ErrorIs(t, err, ErrCacheWritesPaused)
		assert.Equal(t, ReplaceKeyChanged, res)
		inUse, notInUse := x.files()
		assert.Equal(t, "old", inUse["k"].Token)
		assert.True(t, inUse["k"].ReplacementOwed)
		assert.Empty(t, notInUse)
	})
}

// TestTryAcquireReplaceLockTakesOneHolder asserts that the replacement lock
// of a key is taken once and never waited for, is free after its release,
// is a flat file named from the key, and is separate for another key.
func TestTryAcquireReplaceLockTakesOneHolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	release, ok, err := TryAcquireReplaceLock(dir, "key-1")
	require.NoError(t, err)
	require.True(t, ok)
	_, ok, err = TryAcquireReplaceLock(dir, "key-1")
	require.NoError(t, err)
	assert.False(t, ok, "a second holder of the same key is refused")
	other, ok, err := TryAcquireReplaceLock(dir, "key-2")
	require.NoError(t, err)
	assert.True(t, ok, "another key has its own lock")
	other()
	release()
	release, ok, err = TryAcquireReplaceLock(dir, "key-1")
	require.NoError(t, err)
	assert.True(t, ok, "the lock is free after its release")
	release()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		assert.False(t, e.IsDir(), "the lock file sits flat in the directory")
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{replaceLockName("key-1"), replaceLockName("key-2")}, names, "the name is made from the key")
	for _, name := range names {
		assert.Regexp(t, regexp.MustCompile(`^replace-[0-9a-f]{16}\.lock$`), name)
	}
}

// TestTryAcquireReplaceLockFailsWhenTheDirectoryCannotHoldIt asserts that a
// lock that cannot be created is an error, not a refusal.
func TestTryAcquireReplaceLockFailsWhenTheDirectoryCannotHoldIt(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "plain")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, ok, err := TryAcquireReplaceLock(filepath.Join(file, "dir"), "key")
	require.Error(t, err)
	assert.False(t, ok)
}
