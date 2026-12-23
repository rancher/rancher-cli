package token

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	rt "github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// reviewGate wraps a test Rancher and responds to every SelfSubjectReview as a
// test decides, counting the reviews of each bearer. Every other request
// goes to the wrapped server.
type reviewGate struct {
	next http.Handler
	mu   sync.Mutex
	// answer is the status for the nth review of a bearer: 201 accepts, 401
	// refuses and 404 is Rancher's response for a missing cluster.
	answer func(bearer string, nth int) int
	// block, when set, runs before the response and may wait.
	block  func(bearer string, nth int)
	counts map[string]int
	order  []string
}

func (g *reviewGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, selfSubjectReviewPath) {
		g.next.ServeHTTP(w, r)
		return
	}
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	g.mu.Lock()
	g.counts[bearer]++
	nth := g.counts[bearer]
	g.order = append(g.order, bearer)
	answer, block := g.answer, g.block
	g.mu.Unlock()
	if block != nil {
		block(bearer, nth)
	}
	switch answer(bearer, nth) {
	case http.StatusUnauthorized:
		w.WriteHeader(http.StatusUnauthorized)
	case http.StatusNotFound:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(routerNotFound(reviewCluster(r.URL.Path))))
	default:
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(reviewAccepted))
	}
}

func (g *reviewGate) reviews(bearer string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.counts[bearer]
}

func (g *reviewGate) total() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.order)
}

func (g *reviewGate) setAnswer(f func(bearer string, nth int) int) {
	g.mu.Lock()
	g.answer = f
	g.mu.Unlock()
}

func (g *reviewGate) setBlock(f func(bearer string, nth int)) {
	g.mu.Lock()
	g.block = f
	g.mu.Unlock()
}

func acceptAll(string, int) int { return http.StatusCreated }
func refuseAll(string, int) int { return http.StatusUnauthorized }

// refuseOnly refuses the listed bearers and accepts every other.
func refuseOnly(bearers ...string) func(string, int) int {
	return func(b string, _ int) int {
		if slices.Contains(bearers, b) {
			return http.StatusUnauthorized
		}
		return http.StatusCreated
	}
}

// replaceFixture is a test Rancher with a stored login, whose reviews a
// test decides, and the cache directory of the calls made against it.
type replaceFixture struct {
	t     *testing.T
	f     *testrancher.Facade
	srv   *httptest.Server
	gate  *reviewGate
	dir   string
	store config.CredStore
	clock *clockBox
	key   string
	rf    *recordFixture
}

func newReplaceFixture(t *testing.T, opts testrancher.Options) *replaceFixture {
	t.Helper()
	keyring.MockInit()
	t.Setenv(execInfoEnv, "")
	t.Setenv(config.EnvCredentialStore, "")
	opts.Users = entryTableUsers()
	f := newFacadeWithClusters(&opts)
	gate := &reviewGate{next: f, counts: map[string]int{}, answer: acceptAll}
	srv := httptest.NewServer(gate)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	cfg := &config.Config{Profiles: map[string]config.Server{}, CredentialStore: "file"}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	rf := &recordFixture{t: t, f: f, srv: srv, dir: dir, store: config.NewFileStore(dir)}
	rf.login("prod", "", "alice", false)
	clock := &clockBox{t: time.Now().Truncate(time.Second)}
	t.Cleanup(config.SetCacheClockForTest(clock.now))
	return &replaceFixture{t: t, f: f, srv: srv, gate: gate, dir: dir, store: rf.store, clock: clock, rf: rf,
		key: config.CacheKey("prod", config.CanonicalServerIdentity(srv.URL), "c-test")}
}

// get runs the plugin once as kubectl does and returns the token it hands
// kubectl and the notices it printed.
func (x *replaceFixture) get(ctx context.Context) (token, notices string, err error) {
	return x.getWith(ctx, x.store)
}

func (x *replaceFixture) getWith(ctx context.Context, store config.CredStore) (token, notices string, err error) {
	x.t.Helper()
	var buf bytes.Buffer
	cmd := NewTokenCommand(x.dir, store, anchorFor(x.dir)).(rt.ReadCommand)
	res, err := cmd.Execute(ctx, tin{s: map[string]string{
		"server": x.srv.URL, "cluster": "c-test", "name": "prod", "auth-provider": "localProvider",
	}}, ui.New(&buf, strings.NewReader(""), false, false))
	if err != nil {
		return "", buf.String(), err
	}
	cred, ok := res.Data.(*execCredential)
	require.True(x.t, ok)
	return cred.Status.Token, buf.String(), nil
}

// seed makes the first call and returns the token it cached.
func (x *replaceFixture) seed() string {
	x.t.Helper()
	tok, _, err := x.get(x.t.Context())
	require.NoError(x.t, err)
	require.Equal(x.t, tok, x.detail().Token)
	return tok
}

func (x *replaceFixture) detail() config.CachedCredDetail {
	x.t.Helper()
	d, err := x.store.GetCachedCredDetail(x.key, anchorFor(x.dir))
	require.NoError(x.t, err)
	return d
}

func (x *replaceFixture) creates() int { return len(x.f.CreateRequests()) }

func (x *replaceFixture) notInUse() []config.TokenNotInUse {
	x.t.Helper()
	list, err := config.TokensNotInUse(x.dir)
	require.NoError(x.t, err)
	return list
}

// pastTheInterval moves the clock beyond the check interval.
func (x *replaceFixture) pastTheInterval() { x.clock.advance(3 * time.Minute) }

// TestARefusingServerGetsOneNewToken asserts that a server that refuses a
// cached token and every new one is asked for one new token, not one per
// run: the new token is checked, kept as refused, never served, and later
// runs check it only once in the interval and create nothing.
func TestARefusingServerGetsOneNewToken(t *testing.T) {
	t.Run("a server that refuses every review", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		creates := x.creates()
		x.pastTheInterval()
		x.gate.setAnswer(refuseAll)

		tok, notices, err := x.get(t.Context())
		require.ErrorContains(t, err, "the server refused the cached token for 'prod' (HTTP 401)")
		require.ErrorContains(t, err, "rancher auth delete-token")
		assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
		assert.Empty(t, tok)
		assert.Contains(t, notices, "the server refused the cached token for 'prod' (HTTP 401); requesting a new one")
		assert.Equal(t, creates+1, x.creates(), "one new token")
		kept := x.detail()
		assert.NotEqual(t, old, kept.Token)
		assert.False(t, kept.RefusedAt.IsZero(), "the new token is kept as refused")
		assert.False(t, kept.ReplacementOwed, "a refused new token is never replaced")
		assert.Equal(t, 1, x.gate.reviews(old))
		assert.Equal(t, 3, x.gate.reviews(kept.Token), "three checks of the new token")
		moved := x.notInUse()
		require.Len(t, moved, 1)
		assert.Equal(t, config.NotInUseRefusedByServer, moved[0].Reason)

		total := x.gate.total()
		_, _, err = x.get(t.Context())
		require.ErrorContains(t, err, "the server refused the cached token for 'prod'")
		assert.Equal(t, total, x.gate.total(), "the second run within the interval sends no request")
		assert.Equal(t, creates+1, x.creates())

		x.pastTheInterval()
		_, _, err = x.get(t.Context())
		require.ErrorContains(t, err, "the server refused the cached token for 'prod'")
		assert.Equal(t, total+1, x.gate.total(), "the third run sends one review")
		assert.Equal(t, 4, x.gate.reviews(kept.Token))
		assert.Equal(t, creates+1, x.creates(), "the third run creates no token")
		assert.False(t, x.detail().RefusedAt.IsZero())
		assert.Len(t, x.notInUse(), 1)
	})

	t.Run("the kept new token is accepted at a later check", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		x.pastTheInterval()
		x.gate.setAnswer(refuseAll)
		_, _, err := x.get(t.Context())
		require.Error(t, err)
		kept := x.detail().Token
		x.pastTheInterval()
		x.gate.setAnswer(refuseOnly(old))
		tok, _, err := x.get(t.Context())
		require.NoError(t, err)
		assert.Equal(t, kept, tok)
		d := x.detail()
		assert.True(t, d.RefusedAt.IsZero(), "the accepted check clears the refusal")
		assert.Equal(t, kept, d.Token)
	})

	t.Run("a new token the server does not know at first", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		x.pastTheInterval()
		x.gate.setAnswer(func(bearer string, nth int) int {
			if bearer == old || nth <= 2 {
				return http.StatusUnauthorized
			}
			return http.StatusCreated
		})
		tok, _, err := x.get(t.Context())
		require.NoError(t, err)
		assert.NotEqual(t, old, tok)
		assert.Equal(t, 3, x.gate.reviews(tok), "two refusals, then the accepted check")
		d := x.detail()
		assert.Equal(t, tok, d.Token)
		assert.True(t, d.RefusedAt.IsZero())
		assert.False(t, d.ReplacementOwed)
		assert.WithinDuration(t, x.clock.now(), d.CheckedAt, 0)
	})

	t.Run("Rancher's response for a missing cluster refuses the cached token", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		x.pastTheInterval()
		x.gate.setAnswer(func(bearer string, _ int) int {
			if bearer == old {
				return http.StatusNotFound
			}
			return http.StatusCreated
		})
		tok, notices, err := x.get(t.Context())
		require.NoError(t, err)
		assert.NotEqual(t, old, tok)
		assert.Contains(t, notices, "(HTTP 404, no cluster available); requesting a new one")
		moved := x.notInUse()
		require.Len(t, moved, 1)
		assert.Contains(t, moved[0].Message, "HTTP 404, no cluster available")
	})

	t.Run("a Rancher with no ext tokens that refuses the stored login", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{Legacy: true})
		old := x.seed()
		assert.Nil(t, cachedInfo(t, x.dir, "prod").TokenRef, "the stored login token itself is cached with no token reference")
		x.pastTheInterval()
		x.gate.setAnswer(refuseAll)
		deletes := len(x.f.DeleteRequests())
		tok, _, err := x.get(t.Context())
		require.ErrorContains(t, err, "the server refused the stored login credential for 'prod' (HTTP 401)")
		require.ErrorContains(t, err, "auth login")
		assert.NotContains(t, err.Error(), "auth delete-token")
		assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
		assert.Empty(t, tok)
		assert.Equal(t, deletes, len(x.f.DeleteRequests()), "the stored login is never revoked")
		assert.True(t, x.rf.f.ValidBearer(old), "the stored login still authenticates")
		_, derr := x.store.GetCachedCredDetail(x.key, anchorFor(x.dir))
		require.ErrorIs(t, derr, config.ErrNoToken, "nothing of the refused token stays at the key")
		assert.Empty(t, x.notInUse(), "a record with no token reference is deleted")
	})
}

// TestAnAttemptEndsOnlyThroughOneWrite asserts the ends of a replacement
// that the server's responses alone do not reach: a new token that cannot be
// cached, a new token that is the stored login itself, and a run that
// creates no token.
func TestAnAttemptEndsOnlyThroughOneWrite(t *testing.T) {
	const old = "old-tok"
	unit := func(t *testing.T, withRef bool) (tokenCmd, *replacement, string, string) {
		t.Helper()
		keyring.MockInit()
		dir := t.TempDir()
		store := config.NewFileStore(dir)
		server := "https://rancher.example.com"
		key := config.CacheKey("prod", config.CanonicalServerIdentity(server), "c-1")
		b := testBindingFor(t, dir, "prod", server, "c-1", "")
		if withRef {
			b = b.WithCreatedToken(&TokenRef{Kind: TokenKindExt, Name: "token-old", UID: "uid-old"}, "user-a")
		}
		clock := &clockBox{t: time.Now().Truncate(time.Second)}
		t.Cleanup(config.SetCacheClockForTest(clock.now))
		require.NoError(t, store.SetCachedCred(key, old, time.Now().Add(time.Hour), "prod", server, "c-1", b))
		marked, err := store.MarkCachedCredRefused(key, old, config.AnswerUnauthorized, true)
		require.NoError(t, err)
		require.True(t, marked)
		cmd := tokenCmd{dir: dir, store: store, anchor: anchorFor(dir)}
		d, err := store.GetCachedCredDetail(key, anchorFor(dir))
		require.NoError(t, err)
		return cmd, &replacement{key: key, old: d, entry: "prod"}, key, dir
	}
	freshToken := func(revoked *bool) *freshToken {
		return &freshToken{
			create: CreateResult{Outcome: CreateKnown, Ref: &TokenRef{Kind: TokenKindExt, Name: "token-new", UID: "uid-new"}},
			cleanup: func(context.Context) RevokeOutcome {
				*revoked = true
				return RevokeOutcome{Result: ResultRevoked}
			},
		}
	}
	rows := []struct {
		name      string
		withRef   bool
		answer    config.RefusedAnswer
		expiry    func() time.Time
		customize func(tok *Token, dir string)
		noFresh   bool
		// wantServed: the run serves the new token.
		wantServed bool
		notice     string
		revoked    bool
		wantKept   bool
		wantMoved  bool
		errText    string
		// errAlso is more text of the error, errAbsent text it never has.
		errAlso, errAbsent string
	}{
		{name: "accepted with no expiry", withRef: true, expiry: func() time.Time { return time.Time{} }, wantServed: true, notice: "not caching: the new token has no expiry", wantMoved: true},
		{name: "accepted and kept in memory only", withRef: true, customize: func(tok *Token, _ string) { tok.noDiskCache = true }, wantServed: true, notice: "memory only", wantMoved: true},
		{name: "accepted under a binding the lookup refuses", withRef: true, customize: func(tok *Token, _ string) { tok.binding = config.NoCacheRecord() }, wantServed: true, wantMoved: true},
		{name: "refused with no expiry", withRef: true, answer: config.AnswerUnauthorized, expiry: func() time.Time { return time.Time{} }, revoked: true, wantMoved: true,
			errText: "the server refused the new token for 'prod' (HTTP 401); nothing is cached, and the token was revoked", errAlso: "rancher auth login", errAbsent: "auth delete-token"},
		{name: "refused with no expiry and no sign-in command", withRef: true, answer: config.AnswerUnauthorized, expiry: func() time.Time { return time.Time{} }, revoked: true, wantMoved: true,
			customize: func(tok *Token, _ string) { tok.storedEntry = config.Server{Provenance: clierr.ProvenanceExecLogin} },
			errText:   "the server refused the new token for 'prod' (HTTP 401); nothing is cached, and the token was revoked", errAlso: "; run the command again to sign in", errAbsent: "rancher auth login"},
		{name: "refused with no expiry and no cluster", withRef: true, answer: config.AnswerNoCluster, expiry: func() time.Time { return time.Time{} }, revoked: true, wantMoved: true,
			errText: "the server refused the new token for 'prod' (HTTP 404, no cluster available); nothing is cached, and the token was revoked", errAlso: "; check that the cluster exists and that you can access it", errAbsent: "sign in"},
		{name: "refused and kept", withRef: true, answer: config.AnswerUnauthorized, wantKept: true, wantMoved: true, errText: "rancher auth delete-token"},
		{name: "refused and deleted with no token reference", withRef: false, answer: config.AnswerUnauthorized, wantKept: true, errText: "rancher auth delete-token"},
		{name: "refused and the stored login itself", withRef: true, answer: config.AnswerNoCluster, noFresh: true, wantMoved: true, errText: "the server refused the stored login credential for 'prod' (HTTP 404, no cluster available)",
			errAlso: "; check that the cluster exists and that you can access it", errAbsent: "rancher auth login"},
		{name: "refused and the stored login itself with a sign-in command", withRef: true, answer: config.AnswerUnauthorized, noFresh: true, wantMoved: true, errText: "the server refused the stored login credential for 'prod' (HTTP 401)",
			errAlso: "rancher auth login"},
		// A stored login that the exec plugin did not create but whose entry
		// name lies in the exec plugin's own namespace: auth login refuses the
		// name. The only next step is to remove the entry.
		{name: "refused and the stored login itself with an entry name that auth login refuses", withRef: true, answer: config.AnswerUnauthorized, noFresh: true, wantMoved: true,
			customize: func(tok *Token, _ string) {
				tok.storedName = config.ExecLoginPrefix + "rancher-example-com"
				tok.storedEntry = config.Server{Provenance: clierr.ProvenanceLegacySession}
			},
			errText: "the server refused the stored login credential for 'exec-login-rancher-example-com' (HTTP 401)",
			errAlso: "; to remove it, run: " + config.PluginLoginRemoval(config.ExecLoginPrefix+"rancher-example-com").String(), errAbsent: "rancher auth login"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			cmd, att, key, dir := unit(t, row.withRef)
			var revoked bool
			tok := Token{Token: "new-tok", binding: testBindingFor(t, dir, "prod", "https://rancher.example.com", "c-1", ""), storedName: "prod", storedEntry: config.Server{Provenance: clierr.ProvenanceDerived}}
			if !row.noFresh {
				tok.fresh = freshToken(&revoked)
				tok.binding = tok.recordBinding()
			}
			if row.customize != nil {
				row.customize(&tok, dir)
			}
			expiry := time.Now().Add(time.Hour)
			if row.expiry != nil {
				expiry = row.expiry()
			}
			var buf bytes.Buffer
			out, _, err := cmd.finishReplacement(t.Context(), att, replaceInput{
				key: key, token: tok, expiry: expiry, name: "prod", serverID: "https://rancher.example.com", clusterID: "c-1", answer: row.answer,
			}, ui.New(&buf, strings.NewReader(""), false, false))
			assert.Equal(t, replaceServeNew, out)
			if row.errText == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, row.errText)
				assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
				if row.errAlso != "" {
					require.ErrorContains(t, err, row.errAlso)
				}
				if row.errAbsent != "" {
					assert.NotContains(t, err.Error(), row.errAbsent)
				}
			}
			assert.Equal(t, row.revoked, revoked, "the new token is revoked only when it is refused and not kept")
			if row.notice != "" {
				assert.Contains(t, buf.String(), row.notice)
			}
			d, derr := cmd.store.GetCachedCredDetail(key, anchorFor(dir))
			if row.wantKept {
				require.NoError(t, derr)
				assert.Equal(t, "new-tok", d.Token)
				assert.False(t, d.RefusedAt.IsZero())
				assert.False(t, d.ReplacementOwed)
			} else {
				require.ErrorIs(t, derr, config.ErrNoToken, "the key has no record")
			}
			moved, merr := config.TokensNotInUse(dir)
			require.NoError(t, merr)
			if row.wantMoved {
				require.Len(t, moved, 1)
				assert.Equal(t, config.NotInUseRefusedByServer, moved[0].Reason)
				assert.Equal(t, "token-old", moved[0].TokenRef.Name)
			} else {
				assert.Empty(t, moved)
			}
			if row.noFresh {
				assert.NotContains(t, err.Error(), "auth delete-token")
				assert.NotContains(t, err.Error(), "run the command again", "a second run reads the same stored login and is refused again")
			}
		})
	}

	t.Run("a run that creates no token moves the record", func(t *testing.T) {
		cmd, att, key, dir := unit(t, true)
		cmd.endWithoutToken(att, ui.Discard())
		_, derr := cmd.store.GetCachedCredDetail(key, anchorFor(dir))
		require.ErrorIs(t, derr, config.ErrNoToken)
		moved, err := config.TokensNotInUse(dir)
		require.NoError(t, err)
		require.Len(t, moved, 1)
		assert.Equal(t, config.NotInUseRefusedByServer, moved[0].Reason)
	})
}

// pausedReplaceStore fails the final write of a replacement as a record
// bound to an entry with its cache writes paused does.
type pausedReplaceStore struct{ config.CredStore }

func (pausedReplaceStore) ReplaceRefusedCachedCred(string, config.ReplaceRequest) (config.ReplaceResult, error) {
	return config.ReplaceKeyChanged, &config.CacheWritesPausedError{Entry: "prod"}
}

// TestAFailedFinalWriteKeepsTheReplacementPending asserts that a replacement
// whose final write fails keeps the old record, serves an accepted new token
// without caching it, and revokes a refused one.
func TestAFailedFinalWriteKeepsTheReplacementPending(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		name := "a refused new token"
		if accepted {
			name = "an accepted new token"
		}
		t.Run(name, func(t *testing.T) {
			x := newReplaceFixture(t, testrancher.Options{})
			old := x.seed()
			x.pastTheInterval()
			if accepted {
				x.gate.setAnswer(refuseOnly(old))
			} else {
				x.gate.setAnswer(refuseAll)
			}
			creates, deletes := x.creates(), len(x.f.DeleteRequests())
			tok, _, err := x.getWith(t.Context(), pausedReplaceStore{x.store})
			d := x.detail()
			assert.Equal(t, old, d.Token, "the old record stays")
			assert.True(t, d.ReplacementOwed, "and its replacement stays pending")
			assert.Equal(t, creates+1, x.creates())
			if accepted {
				require.NoError(t, err)
				assert.NotEqual(t, old, tok)
				assert.Equal(t, deletes, len(x.f.DeleteRequests()))
				return
			}
			require.ErrorContains(t, err, "the server refused the cached token")
			assert.Equal(t, deletes+1, len(x.f.DeleteRequests()), "the refused new token is revoked")
		})
	}
}

// blockedAttempt starts a run that refuses the cached token and holds it at
// the first check of the new token. A test can run other runs while the
// attempt is under way. finish lets the run end and returns its result.
type blockedAttempt struct {
	started chan struct{}
	release chan struct{}
	done    chan struct{}
	tok     string
	err     error
	once    sync.Once
	unlock  sync.Once
}

// unblock lets the held run go on; it is safe to call more than once.
func (a *blockedAttempt) unblock() { a.unlock.Do(func() { close(a.release) }) }

func (x *replaceFixture) blockedAttempt(old string, cancel context.CancelFunc) *blockedAttempt {
	x.t.Helper()
	a := &blockedAttempt{started: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	// Runs before the server of the fixture is closed. A test that fails
	// while the run is held does not wait on it.
	x.t.Cleanup(a.unblock)
	x.gate.setBlock(func(bearer string, _ int) {
		if bearer == old {
			return
		}
		a.once.Do(func() {
			close(a.started)
			if cancel != nil {
				cancel()
				return
			}
			<-a.release
		})
	})
	return a
}

func (x *replaceFixture) startRun(ctx context.Context, a *blockedAttempt) {
	go func() {
		defer close(a.done)
		a.tok, _, a.err = x.get(ctx)
	}()
	select {
	case <-a.started:
	case <-time.After(20 * time.Second):
		x.t.Fatal("the attempt never reached the check of its new token")
	}
}

func (a *blockedAttempt) finish(t *testing.T) {
	t.Helper()
	a.unblock()
	select {
	case <-a.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the attempt did not end")
	}
}

// TestParallelRunsMakeOneAttempt asserts that parallel kubectl runs that find
// a refused token create one new token between them, and that a run which
// finds the key changed under it keeps the record another run left.
func TestParallelRunsMakeOneAttempt(t *testing.T) {
	t.Run("the other runs fail at once and create nothing", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		creates := x.creates()
		x.pastTheInterval()
		x.gate.setAnswer(refuseAll)
		a := x.blockedAttempt(old, nil)
		x.startRun(t.Context(), a)
		total := x.gate.total()

		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Go(func() { _, _, errs[i] = x.get(t.Context()) })
		}
		waited := make(chan struct{})
		go func() { wg.Wait(); close(waited) }()
		select {
		case <-waited:
		case <-time.After(10 * time.Second):
			t.Fatal("a run waits for the replacement lock instead of failing")
		}
		for _, err := range errs {
			require.ErrorContains(t, err, "another kubectl run is requesting a new token for 'prod'; run the command again")
			assert.NotContains(t, err.Error(), "auth delete-token")
			assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
		}
		assert.Equal(t, total, x.gate.total(), "no request")
		assert.Equal(t, creates+1, x.creates(), "one create")
		a.finish(t)
		require.ErrorContains(t, a.err, "the server refused the cached token")
		assert.Equal(t, creates+1, x.creates())
	})

	t.Run("a hit the server accepts clears the refusal before the final write", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		x.pastTheInterval()
		x.gate.setAnswer(refuseOnly(old))
		a := x.blockedAttempt(old, nil)
		x.startRun(t.Context(), a)
		deletes := len(x.f.DeleteRequests())
		// The server accepts the old token again, and a later hit checks it.
		x.gate.setAnswer(acceptAll)
		x.pastTheInterval()
		tok, _, err := x.get(t.Context())
		require.NoError(t, err)
		assert.Equal(t, old, tok, "the accepted check serves the old token")
		a.finish(t)
		require.NoError(t, a.err)
		assert.Equal(t, old, a.tok, "the attempt serves the record the other run left")
		assert.Equal(t, deletes+1, len(x.f.DeleteRequests()), "the attempt revokes its new token")
		d := x.detail()
		assert.Equal(t, old, d.Token)
		assert.True(t, d.RefusedAt.IsZero())
		assert.Empty(t, x.notInUse())
	})

	t.Run("a record the anchor no longer accepts is not served", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		x.pastTheInterval()
		x.gate.setAnswer(refuseOnly(old))
		a := x.blockedAttempt(old, nil)
		x.startRun(t.Context(), a)
		x.gate.setAnswer(acceptAll)
		x.pastTheInterval()
		tok, _, err := x.get(t.Context())
		require.NoError(t, err)
		require.Equal(t, old, tok)
		x.rf.logout("prod")
		a.finish(t)
		require.ErrorContains(t, a.err, "changed while a new one was requested; run the command again")
		assert.Empty(t, a.tok)
	})

	t.Run("a key removed before the final write takes an accepted new token", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		x.pastTheInterval()
		x.gate.setAnswer(refuseOnly(old))
		a := x.blockedAttempt(old, nil)
		x.startRun(t.Context(), a)
		require.NoError(t, os.Remove(filepath.Join(x.dir, "token-cache.yaml")))
		a.finish(t)
		require.NoError(t, a.err)
		assert.Equal(t, a.tok, x.detail().Token, "the accepted new token is written")
	})

	t.Run("a key removed before the final write loses a refused new token", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		x.pastTheInterval()
		x.gate.setAnswer(refuseAll)
		a := x.blockedAttempt(old, nil)
		x.startRun(t.Context(), a)
		deletes := len(x.f.DeleteRequests())
		require.NoError(t, os.Remove(filepath.Join(x.dir, "token-cache.yaml")))
		a.finish(t)
		require.ErrorContains(t, a.err, "the server refused the new token for 'prod' (HTTP 401); nothing is cached, and the token was revoked")
		assert.NotContains(t, a.err.Error(), "auth delete-token", "no record is left to remove")
		assert.Equal(t, deletes+1, len(x.f.DeleteRequests()), "the refused new token is revoked")
		_, derr := x.store.GetCachedCredDetail(x.key, anchorFor(x.dir))
		require.ErrorIs(t, derr, config.ErrNoToken, "no record of the refused token is written")
	})
}

// TestARecordThatChangesTwiceDuringACheckEndsTheRunWithNoCreate asserts that
// a run whose check finds the record changed by another run, and then finds
// the next record changed again, fails with a retryable error: it creates no
// token, because it holds no replacement lock.
func TestARecordThatChangesTwiceDuringACheckEndsTheRunWithNoCreate(t *testing.T) {
	x := newReplaceFixture(t, testrancher.Options{})
	old := x.seed()
	x.pastTheInterval()
	x.gate.setAnswer(refuseAll)
	creates := x.creates()
	// Each token the run checks is replaced, by another process, by the
	// next one while the server is asked about it.
	next := map[string]string{old: "mid-tok", "mid-tok": "late-tok"}
	seeded := make(chan error, len(next))
	x.gate.setBlock(func(bearer string, _ int) {
		if token, ok := next[bearer]; ok {
			seeded <- seedCache(t, x.dir, x.store, x.key, token, time.Now().Add(time.Hour), "prod", x.srv.URL, "c-test")
			// A record written now counts as checked: move past the interval so
			// the run finds it due.
			x.pastTheInterval()
		}
	})
	tok, notices, err := x.get(t.Context())
	close(seeded)
	for serr := range seeded {
		require.NoError(t, serr)
	}
	require.ErrorContains(t, err, "the cached token for 'prod' changed while it was checked; run the command again", "token %q notices %q", tok, notices)
	assert.NotContains(t, err.Error(), "a new one was requested", "this run requested no new token")
	assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
	assert.Empty(t, tok)
	assert.Equal(t, creates, x.creates(), "no token is created without the replacement lock")
	assert.Equal(t, 1, x.gate.reviews("mid-tok"), "the second record was checked once")
	assert.Equal(t, 0, x.gate.reviews("late-tok"), "and the third was not")
}

// readThenReplacedStore runs another run's whole attempt right after the
// second read of the record, the read of the resolved path that follows the
// probe of the fast path. The run that read the record with a pending
// replacement takes the replacement lock only afterwards.
type readThenReplacedStore struct {
	config.CredStore
	reads atomic.Int32
	then  func()
}

func (s *readThenReplacedStore) GetCachedCredDetail(key string, a *config.CacheAnchor) (config.CachedCredDetail, error) {
	d, err := s.CredStore.GetCachedCredDetail(key, a)
	if s.reads.Add(1) == 2 {
		s.then()
	}
	return d, err
}

// TestAnAttemptThatFollowsAnotherCreatesNothing asserts that a run that read
// the record with a pending replacement before another run's attempt ended
// serves what that attempt wrote and creates no token.
func TestAnAttemptThatFollowsAnotherCreatesNothing(t *testing.T) {
	x := newReplaceFixture(t, testrancher.Options{})
	old := x.seed()
	x.pastTheInterval()
	x.gate.setAnswer(refuseOnly(old))
	marked, err := x.store.MarkCachedCredRefused(x.key, old, config.AnswerUnauthorized, true)
	require.NoError(t, err)
	require.True(t, marked)
	creates := x.creates()
	var other string
	store := &readThenReplacedStore{CredStore: x.store, then: func() {
		var oerr error
		other, _, oerr = x.get(t.Context())
		require.NoError(t, oerr)
	}}
	tok, _, err := x.getWith(t.Context(), store)
	require.NoError(t, err)
	assert.Equal(t, other, tok, "the second run serves the new record")
	assert.NotEqual(t, old, tok)
	assert.Equal(t, creates+1, x.creates(), "one create in all")
}

// TestAnAttemptThatEndedWithoutAResultIsMadeByALaterRun asserts that a run
// stopped after it recorded the refusal leaves the replacement pending, and
// the next run within the interval makes the attempt.
func TestAnAttemptThatEndedWithoutAResultIsMadeByALaterRun(t *testing.T) {
	x := newReplaceFixture(t, testrancher.Options{})
	old := x.seed()
	x.pastTheInterval()
	x.gate.setAnswer(refuseOnly(old))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	deletesBefore := len(x.f.DeleteRequests())
	a := x.blockedAttempt(old, cancel)
	go func() {
		defer close(a.done)
		a.tok, _, a.err = x.get(ctx)
	}()
	select {
	case <-a.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the stopped run did not end")
	}
	require.Error(t, a.err)
	d := x.detail()
	assert.Equal(t, old, d.Token, "the old record stays")
	assert.True(t, d.ReplacementOwed)
	creates, deletes := x.creates(), len(x.f.DeleteRequests())
	assert.Equal(t, deletesBefore+1, deletes, "the token the stopped run created is revoked")

	x.gate.setBlock(nil)
	tok, _, err := x.get(t.Context())
	require.NoError(t, err)
	assert.NotEqual(t, old, tok)
	assert.Equal(t, creates+1, x.creates())
	require.Len(t, x.notInUse(), 1)
}

// TestARunThatCannotTakeTheReplacementLockFails asserts the errors of the
// lock of an attempt: another holder, and a lock that cannot be taken.
func TestARunThatCannotTakeTheReplacementLockFails(t *testing.T) {
	setup := func(t *testing.T) (*replaceFixture, string) {
		t.Helper()
		x := newReplaceFixture(t, testrancher.Options{})
		old := x.seed()
		marked, err := x.store.MarkCachedCredRefused(x.key, old, config.AnswerUnauthorized, true)
		require.NoError(t, err)
		require.True(t, marked)
		return x, old
	}
	t.Run("another holder", func(t *testing.T) {
		x, _ := setup(t)
		release, ok, err := config.TryAcquireReplaceLock(x.dir, x.key)
		require.NoError(t, err)
		require.True(t, ok)
		t.Cleanup(release)
		creates := x.creates()
		done := make(chan error, 1)
		go func() {
			_, _, gerr := x.get(t.Context())
			done <- gerr
		}()
		select {
		case err = <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("a run waits for the replacement lock instead of failing")
		}
		require.ErrorContains(t, err, "another kubectl run is requesting a new token")
		assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
		assert.Equal(t, creates, x.creates())
		assert.Zero(t, x.gate.total(), "no request")
	})
	t.Run("a directory that cannot hold the lock file", func(t *testing.T) {
		x, _ := setup(t)
		testfs.RestrictAccess(t, x.dir, 0o500)
		creates := x.creates()
		_, _, err := x.get(t.Context())
		require.Error(t, err)
		assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
		assert.Equal(t, creates, x.creates(), "no token is created")
	})
}

// TestAnAuthorizedClusterEndpointThatRefusesTheNewTokenGetsOneToken asserts
// the same bound in a run whose kubeconfig has an Authorized Cluster
// Endpoint: the wait for the endpoint decides, and an endpoint that cannot be
// reached keeps the warning and the cache record of a token that is returned.
func TestAnAuthorizedClusterEndpointThatRefusesTheNewTokenGetsOneToken(t *testing.T) {
	oldBound, oldInterval, oldSettle := directWaitBound, directProbeInterval, directSettle
	directWaitBound, directProbeInterval, directSettle = 300*time.Millisecond, 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { directWaitBound, directProbeInterval, directSettle = oldBound, oldInterval, oldSettle })
	t.Run("a downstream that refuses every token", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		endpoint := newDirectEndpoint(t, 0, "review")
		t.Setenv(execInfoEnv, endpoint.execInfo(t))
		old := x.seed()
		d := x.detail()
		require.Len(t, d.ReadyEndpoints, 1, "the first token was waited for and marked ready")
		x.pastTheInterval()
		directTarget{endpoint}.refuse()
		creates := x.creates()
		tok, _, err := x.get(t.Context())
		require.ErrorContains(t, err, "(HTTP 401 at the Authorized Cluster Endpoint)")
		assert.Empty(t, tok)
		assert.Equal(t, creates+1, x.creates())
		kept := x.detail()
		assert.NotEqual(t, old, kept.Token)
		assert.False(t, kept.RefusedAt.IsZero())
		assert.False(t, kept.ReplacementOwed)
		assert.Equal(t, 0, x.gate.total(), "the proxy is never asked")
	})
	t.Run("an endpoint that cannot be reached", func(t *testing.T) {
		x := newReplaceFixture(t, testrancher.Options{})
		endpoint := newDirectEndpoint(t, 0, "review")
		t.Setenv(execInfoEnv, endpoint.execInfo(t))
		old := x.seed()
		marked, err := x.store.MarkCachedCredRefused(x.key, old, config.AnswerUnauthorizedAtEndpoint, true)
		require.NoError(t, err)
		require.True(t, marked)
		endpoint.srv.Close()
		tok, _, err := x.get(t.Context())
		require.NoError(t, err)
		assert.NotEqual(t, old, tok)
		assert.Equal(t, tok, x.detail().Token, "the token is cached")
	})
}

// TestAFailedRevokeOfANewTokenIsReported asserts that a refused new token the
// CLI cannot revoke is reported with who can delete it and the command.
func TestAFailedRevokeOfANewTokenIsReported(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	cmd := tokenCmd{dir: dir, store: config.NewFileStore(dir), anchor: anchorFor(dir)}
	fresh := &freshToken{
		create: CreateResult{Outcome: CreateKnown, Ref: &TokenRef{Kind: TokenKindExt, Name: "token-new", UID: "uid-new"}},
		cleanup: func(context.Context) RevokeOutcome {
			return RevokeOutcome{Ref: &TokenRef{Kind: TokenKindExt, Name: "token-new", UID: "uid-new"}, Result: ResultUnknown, Error: "502 Bad Gateway"}
		},
	}
	var buf bytes.Buffer
	out := cmd.revokeNewToken(t.Context(), Token{Token: "new-tok", fresh: fresh}, ui.New(&buf, strings.NewReader(""), false, false))
	require.NotNil(t, out)
	assert.Contains(t, buf.String(), "the token it created could not be revoked")
	assert.Contains(t, buf.String(), "token-new")
}

// lyingStore reports a credential store other than the one the directory
// declares. A binding that was read from it fails the store check.
type lyingStore struct{ config.CredStore }

func (lyingStore) ResolvedBackend() (string, bool) { return "keychain", true }

// TestAChangedStoreEndsTheAttemptWithNoWrite asserts that a replacement
// whose credential store changed during the call writes nothing: the old
// record keeps its pending replacement, an accepted new token is served
// without being cached, and a refused one is revoked.
func TestAChangedStoreEndsTheAttemptWithNoWrite(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		name := "a refused new token"
		if accepted {
			name = "an accepted new token"
		}
		t.Run(name, func(t *testing.T) {
			x := newReplaceFixture(t, testrancher.Options{})
			old := x.seed()
			x.pastTheInterval()
			if accepted {
				x.gate.setAnswer(refuseOnly(old))
			} else {
				x.gate.setAnswer(refuseAll)
			}
			deletes := len(x.f.DeleteRequests())
			tok, notices, err := x.getWith(t.Context(), lyingStore{x.store})
			assert.Contains(t, notices, "not caching: the credential store for prod changed during this call")
			d := x.detail()
			assert.Equal(t, old, d.Token, "the old record stays")
			assert.True(t, d.ReplacementOwed, "and its replacement stays pending")
			assert.Empty(t, x.notInUse())
			if accepted {
				require.NoError(t, err)
				assert.NotEqual(t, old, tok)
				assert.Equal(t, deletes, len(x.f.DeleteRequests()))
				return
			}
			require.ErrorContains(t, err, "the server refused the cached token")
			assert.Equal(t, deletes+1, len(x.f.DeleteRequests()), "the refused new token is revoked")
		})
	}
}

// TestACancelledWaitForAnUncreatedTokenRevokesNothing asserts that a run
// whose new token is the stored login itself, and that is cancelled while
// it waits for an Authorized Cluster Endpoint, ends with the cancellation,
// revokes nothing and leaves the replacement of the old record pending.
func TestACancelledWaitForAnUncreatedTokenRevokesNothing(t *testing.T) {
	oldBound, oldInterval := directWaitBound, directProbeInterval
	directWaitBound, directProbeInterval = 300*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { directWaitBound, directProbeInterval = oldBound, oldInterval })
	x := newReplaceFixture(t, testrancher.Options{Legacy: true})
	endpoint := newDirectEndpoint(t, 0, "review")
	t.Setenv(execInfoEnv, endpoint.execInfo(t))
	old := x.seed()
	marked, err := x.store.MarkCachedCredRefused(x.key, old, config.AnswerUnauthorizedAtEndpoint, true)
	require.NoError(t, err)
	require.True(t, marked)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	directWaitStarted = cancel
	t.Cleanup(func() { directWaitStarted = nil })
	deletes := len(x.f.DeleteRequests())
	_, _, err = x.get(ctx)
	require.ErrorContains(t, err, "cancelled while waiting for the Authorized Cluster Endpoint")
	assert.Equal(t, deletes, len(x.f.DeleteRequests()), "the stored login is never revoked")
	assert.True(t, x.detail().ReplacementOwed, "a cancelled run leaves the replacement pending")
}
