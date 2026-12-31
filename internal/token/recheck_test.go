package token

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	rt "github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// reviewServer is a Rancher proxy that responds to the SelfSubjectReview as its
// mode says and counts what else it is asked.
type reviewServer struct {
	srv     *httptest.Server
	mode    atomic.Value
	reviews atomic.Int32
	other   atomic.Int32
	release chan struct{}
	mu      sync.Mutex
	bearers []string
	paths   []string
	status  int
	body    string
}

// routerNotFound is the body, in the shape Rancher v2.16.0 sends it, of the
// 404 its cluster router gives for a cluster id it does not know.
func routerNotFound(cluster string) string {
	return fmt.Sprintf(`{"Code":{"Code":"NotFound","Status":404},"Message":"clusters.management.cattle.io \"%s\" not found","Cause":null,"FieldName":""}`, cluster)
}

// reviewCluster is the cluster id in the path of a request that goes through
// the Rancher proxy.
func reviewCluster(path string) string {
	_, rest, _ := strings.Cut(path, "/k8s/clusters/")
	id, _, _ := strings.Cut(rest, "/")
	return id
}

const reviewAccepted = `{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview","status":{"userInfo":{"username":"u-1"}}}`

func newReviewServer(t *testing.T, tlsServer bool) *reviewServer {
	t.Helper()
	s := &reviewServer{release: make(chan struct{})}
	s.mode.Store("accept")
	h := http.HandlerFunc(s.handle)
	if tlsServer {
		s.srv = httptest.NewTLSServer(h)
	} else {
		s.srv = httptest.NewServer(h)
	}
	t.Cleanup(func() { close(s.release); s.srv.Close() })
	return s
}

func (s *reviewServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, selfSubjectReviewPath) {
		s.other.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
		return
	}
	s.reviews.Add(1)
	s.mu.Lock()
	s.bearers = append(s.bearers, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	s.paths = append(s.paths, r.URL.Path)
	status, body := s.status, s.body
	s.mu.Unlock()
	switch s.mode.Load().(string) {
	case "accept":
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(reviewAccepted))
	case "unauthorized":
		w.WriteHeader(http.StatusUnauthorized)
	case "nocluster":
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"type":"error","code":"NotFound","message":"No cluster available"}`))
	case "router":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(routerNotFound(reviewCluster(r.URL.Path))))
	case "custom":
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	case "drop":
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	case "hang":
		<-s.release
	}
}

func (s *reviewServer) set(mode string) { s.mode.Store(mode) }
func (s *reviewServer) count() int32    { return s.reviews.Load() }
func (s *reviewServer) bearerList() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bearers...)
}

// recheckTarget is the server a check of the cached token goes to.
type recheckTarget interface {
	accept()
	refuse()
	count() int32
}

type proxyTarget struct{ *reviewServer }

func (p proxyTarget) accept() { p.set("accept") }
func (p proxyTarget) refuse() { p.set("unauthorized") }

type directTarget struct{ *directEndpoint }

func (d directTarget) accept()      { atomic.StoreInt32(&d.unauthorized, 0) }
func (d directTarget) refuse()      { atomic.StoreInt32(&d.unauthorized, 1<<30) }
func (d directTarget) count() int32 { return d.probes.Load() }

// clockBox is the clock of the cache records in a test.
type clockBox struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clockBox) now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clockBox) set(t time.Time)         { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *clockBox) advance(d time.Duration) { c.set(c.now().Add(d)) }

// recheckEnv is a config directory with one cached record, the servers it is
// checked against and the way a run reaches it.
type recheckEnv struct {
	t       *testing.T
	dir     string
	store   config.CredStore
	proxy   *reviewServer
	target  recheckTarget
	clock   *clockBox
	key     string
	name    string
	answer  config.RefusedAnswer
	run     func() (rt.Result, error)
	notices *bytes.Buffer
}

const recheckToken = "cached-tok"

// newRecheckEnv builds the environment of one hit path: the flag fast path
// with equal keys ("flag"), a resolved path whose key the flag path did not
// probe ("env"), the legacy shim ("shim"), the resolved path with a Rancher
// proxy context ("proxy") and with an Authorized Cluster Endpoint that has
// accepted the token ("direct").
func newRecheckEnv(t *testing.T, path string) *recheckEnv {
	t.Helper()
	keyring.MockInit()
	t.Setenv(execInfoEnv, "")
	t.Setenv(config.EnvCredentialStore, "")
	e := &recheckEnv{t: t, dir: t.TempDir(), proxy: newReviewServer(t, false), clock: &clockBox{t: time.Now().Truncate(time.Second)}, name: "prod", answer: config.AnswerUnauthorized, notices: &bytes.Buffer{}}
	e.store = config.NewFileStore(e.dir)
	e.target = proxyTarget{e.proxy}
	restore := config.SetCacheClockForTest(e.clock.now)
	t.Cleanup(restore)
	url := e.proxy.srv.URL
	if path == "shim" {
		e.name = config.LegacyCachePrefix + "alice"
	}
	e.key = config.CacheKey(e.name, config.CanonicalServerIdentity(url), "c-1")
	require.NoError(t, seedCache(t, e.dir, e.store, e.key, recheckToken, time.Now().Add(24*time.Hour), e.name, url, "c-1"))
	flags := tin{s: map[string]string{"server": url, "cluster": "c-1", "name": e.name}}
	var direct *directEndpoint
	switch path {
	case "env":
		t.Setenv(config.EnvURL, url)
		flags = tin{s: map[string]string{"cluster": "c-1", "name": e.name}}
	case "proxy":
		t.Setenv(execInfoEnv, execInfoFor(t, url+"/k8s/clusters/c-1", nil))
	case "direct":
		direct = newDirectEndpoint(t, 0, "review")
		t.Setenv(execInfoEnv, direct.execInfo(t))
		e.target = directTarget{direct}
		e.answer = config.AnswerUnauthorizedAtEndpoint
		marked, err := e.store.MarkCachedCredReady(e.key, recheckToken, direct.cluster(t).fingerprint)
		require.NoError(t, err)
		require.True(t, marked)
	}
	p := func() rt.Prompter { return ui.New(e.notices, strings.NewReader(""), false, false) }
	switch path {
	case "shim":
		e.run = func() (rt.Result, error) {
			cmd := NewLegacyTokenCommand(e.dir, e.store, anchorFor(e.dir)).(rt.ReadCommand)
			return cmd.Execute(t.Context(), tin{s: map[string]string{"user": "alice", "server": url, "cluster": "c-1"}}, p())
		}
	default:
		e.run = func() (rt.Result, error) {
			cmd := NewTokenCommand(e.dir, e.store, anchorFor(e.dir)).(rt.ReadCommand)
			return cmd.Execute(t.Context(), flags, p())
		}
	}
	return e
}

func (e *recheckEnv) detail() config.CachedCredDetail {
	e.t.Helper()
	d, err := e.store.GetCachedCredDetail(e.key, anchorFor(e.dir))
	require.NoError(e.t, err)
	return d
}

func (e *recheckEnv) cacheBytes() []byte {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.dir, "token-cache.yaml"))
	require.NoError(e.t, err)
	return b
}

// served runs the plugin and returns the token it hands kubectl.
func (e *recheckEnv) served() (string, error) {
	e.t.Helper()
	res, err := e.run()
	if err != nil {
		return "", err
	}
	cred, ok := res.Data.(*execCredential)
	require.True(e.t, ok)
	return cred.Status.Token, nil
}

var recheckPaths = []string{"flag", "env", "shim", "proxy", "direct"}

// TestEveryCacheHitPathChecksADueRecord asserts that each way the plugin
// hands kubectl a cached token decides on the record first: a record that is
// due is checked with the server, and a record the server refused is never
// served.
func TestEveryCacheHitPathChecksADueRecord(t *testing.T) {
	rows := []struct {
		name    string
		prepare func(e *recheckEnv)
		accept  bool
		// attempt is set for a row whose refusal of a token the server had
		// accepted starts a replacement: with no stored login and no terminal
		// the run ends with the error of the sign-in it falls back to.
		attempt bool
		check   func(t *testing.T, e *recheckEnv)
	}{
		{"a due record the server accepts", func(e *recheckEnv) { e.clock.advance(3 * time.Minute) }, true, false, func(t *testing.T, e *recheckEnv) {
			t.Helper()
			assert.Equal(t, int32(1), e.target.count(), "one request")
			d := e.detail()
			assert.True(t, d.RefusedAt.IsZero())
			assert.WithinDuration(t, e.clock.now(), d.CheckedAt, 0, "the check time is advanced")
			tok, err := e.served()
			require.NoError(t, err)
			assert.Equal(t, recheckToken, tok)
			assert.Equal(t, int32(1), e.target.count(), "the next hit sends no request")
		}},
		{"a due record the server refuses", func(e *recheckEnv) { e.clock.advance(3 * time.Minute) }, false, true, func(t *testing.T, e *recheckEnv) {
			t.Helper()
			assert.Equal(t, int32(1), e.target.count())
			assert.Contains(t, e.notices.String(), "the server refused the cached token for "+clierr.ShellQuote(e.name)+" ("+string(e.answer)+"); requesting a new one")
			_, err := e.store.GetCachedCredDetail(e.key, anchorFor(e.dir))
			require.ErrorIs(t, err, config.ErrNoToken, "the refused record is deleted when no token reference proves the CLI created it")
			_, err = e.served()
			require.Error(t, err)
			assert.Equal(t, int32(1), e.target.count(), "the next run is a plain miss and sends no check of the old token")
		}},
		{"a kept new token within the interval", func(e *recheckEnv) {
			marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, e.answer, false)
			require.NoError(e.t, err)
			require.True(e.t, marked)
		}, true, false, func(t *testing.T, e *recheckEnv) {
			t.Helper()
			assert.Equal(t, int32(0), e.target.count(), "no request")
			assert.False(t, e.detail().ReplacementOwed)
		}},
		{"a record with a pending replacement within the interval", func(e *recheckEnv) {
			marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, e.answer, true)
			require.NoError(e.t, err)
			require.True(e.t, marked)
		}, false, true, func(t *testing.T, e *recheckEnv) {
			t.Helper()
			assert.Equal(t, int32(0), e.target.count(), "no check within the interval")
			_, err := e.store.GetCachedCredDetail(e.key, anchorFor(e.dir))
			require.ErrorIs(t, err, config.ErrNoToken, "the attempt moved the record with the pending replacement")
		}},
		{"a refused and due record the server accepts", func(e *recheckEnv) {
			marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, e.answer, true)
			require.NoError(e.t, err)
			require.True(e.t, marked)
			e.clock.advance(3 * time.Minute)
		}, true, false, func(t *testing.T, e *recheckEnv) {
			t.Helper()
			assert.Equal(t, int32(1), e.target.count())
			d := e.detail()
			assert.True(t, d.RefusedAt.IsZero(), "the accepted check clears the refusal")
			assert.False(t, d.ReplacementOwed)
			_, err := e.served()
			require.NoError(t, err)
			assert.Equal(t, int32(1), e.target.count(), "the next hit sends no request")
		}},
		{"a refused and due record the server refuses again", func(e *recheckEnv) {
			marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, e.answer, true)
			require.NoError(e.t, err)
			require.True(e.t, marked)
			e.clock.advance(3 * time.Minute)
		}, false, true, func(t *testing.T, e *recheckEnv) {
			t.Helper()
			assert.Equal(t, int32(1), e.target.count())
			_, err := e.store.GetCachedCredDetail(e.key, anchorFor(e.dir))
			require.ErrorIs(t, err, config.ErrNoToken, "a record with a pending replacement is replaced, and its refused token is not served")
		}},
		{"a record with a refusal time in the future", func(e *recheckEnv) {
			e.clock.advance(10 * time.Minute)
			marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, e.answer, false)
			require.NoError(e.t, err)
			require.True(e.t, marked)
			e.clock.advance(-5 * time.Minute)
		}, true, false, func(t *testing.T, e *recheckEnv) {
			t.Helper()
			assert.Equal(t, int32(1), e.target.count(), "one check, never served without it")
			assert.True(t, e.detail().RefusedAt.IsZero())
			_, err := e.served()
			require.NoError(t, err)
			assert.Equal(t, int32(1), e.target.count())
		}},
	}
	for _, path := range recheckPaths {
		for _, row := range rows {
			t.Run(path+"/"+row.name, func(t *testing.T) {
				e := newRecheckEnv(t, path)
				row.prepare(e)
				if row.accept {
					e.target.accept()
				} else {
					e.target.refuse()
				}
				tok, err := e.served()
				wantServed := row.accept
				if row.name == "a kept new token within the interval" {
					wantServed = false
				}
				switch {
				case wantServed:
					require.NoError(t, err)
					assert.Equal(t, recheckToken, tok)
				case row.attempt:
					require.Error(t, err, "the replacement falls back to the sign-in, which fails here")
					assert.NotContains(t, err.Error(), "the server refused the cached token")
					assert.Empty(t, tok, "a refused token is never served")
				default:
					require.ErrorContains(t, err, "the server refused the cached token for "+clierr.ShellQuote(e.name))
					require.ErrorContains(t, err, "("+string(e.answer)+")")
					require.ErrorContains(t, err, "rancher auth delete-token")
					assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
					assert.Empty(t, tok, "a refused token is never served")
				}
				if ps, ok := e.target.(proxyTarget); ok {
					if !row.attempt {
						assert.Equal(t, int32(0), ps.other.Load(), "no token is created")
					}
					for _, b := range ps.bearerList() {
						assert.Equal(t, recheckToken, b, "only the record's own token is sent")
					}
					for _, p := range ps.paths {
						assert.Equal(t, "/k8s/clusters/c-1"+selfSubjectReviewPath, p)
					}
				}
				row.check(t, e)
			})
		}
	}
}

// TestACurrentRecordSendsNoRequestAndWritesNothing asserts that a record
// checked within the interval is served with no request and no write on
// each hit path.
func TestACurrentRecordSendsNoRequestAndWritesNothing(t *testing.T) {
	for _, path := range recheckPaths {
		t.Run(path, func(t *testing.T) {
			e := newRecheckEnv(t, path)
			e.clock.advance(time.Minute)
			before := e.cacheBytes()
			for range 2 {
				tok, err := e.served()
				require.NoError(t, err)
				assert.Equal(t, recheckToken, tok)
			}
			assert.Equal(t, int32(0), e.target.count(), "no request")
			assert.Equal(t, before, e.cacheBytes(), "no write")
		})
	}
}

// TestADirectRecordNotYetReadyKeepsTheReadinessWait asserts that a current
// record whose Authorized Cluster Endpoint has not accepted it is waited for
// as before and is never claimed for a check.
func TestADirectRecordNotYetReadyKeepsTheReadinessWait(t *testing.T) {
	oldSettle, oldInterval := directSettle, directProbeInterval
	directSettle, directProbeInterval = 20*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { directSettle, directProbeInterval = oldSettle, oldInterval })
	e := newRecheckEnv(t, "direct")
	require.NoError(t, os.Remove(filepath.Join(e.dir, "token-cache.yaml")))
	require.NoError(t, seedCache(t, e.dir, e.store, e.key, recheckToken, time.Now().Add(24*time.Hour), e.name, e.proxy.srv.URL, "c-1"))
	checked := e.detail().CheckedAt
	tok, err := e.served()
	require.NoError(t, err)
	assert.Equal(t, recheckToken, tok)
	assert.Greater(t, e.target.count(), int32(1), "the wait probes more than once before it returns")
	d := e.detail()
	assert.Len(t, d.ReadyEndpoints, 1)
	assert.Equal(t, checked, d.CheckedAt, "no claim")
}

// holdCacheLock takes token-cache.lock as another process would.
func holdCacheLock(t *testing.T, dir string) {
	t.Helper()
	fl := flock.New(filepath.Join(dir, "token-cache.lock"))
	locked, err := fl.TryLock()
	require.NoError(t, err)
	require.True(t, locked)
	t.Cleanup(func() { _ = fl.Unlock(); _ = fl.Close() })
}

// TestADueHitNeverWaitsForTheCacheLock asserts that a run that finds the
// token-cache lock taken sends no request and does not wait for it: a due
// record is served, and a refused and due record fails.
func TestADueHitNeverWaitsForTheCacheLock(t *testing.T) {
	for _, refusedRecord := range []bool{false, true} {
		name := "due"
		if refusedRecord {
			name = "refused and due"
		}
		t.Run(name, func(t *testing.T) {
			e := newRecheckEnv(t, "flag")
			if refusedRecord {
				marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, e.answer, true)
				require.NoError(t, err)
				require.True(t, marked)
			}
			e.clock.advance(3 * time.Minute)
			holdCacheLock(t, e.dir)
			restoreWait := config.SetCacheLockWaitForTest(5 * time.Second)
			defer restoreWait()
			var waits atomic.Int32
			restoreHook := config.SetWaitForFlockHookForTest(func() { waits.Add(1) })
			defer restoreHook()
			start := time.Now()
			tok, err := e.served()
			assert.Less(t, time.Since(start), 4*time.Second)
			assert.Equal(t, int32(0), waits.Load(), "the waiting lock is never taken")
			assert.Equal(t, int32(0), e.target.count(), "no request")
			if refusedRecord {
				require.ErrorContains(t, err, "the server refused the cached token")
				assert.Empty(t, tok)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, recheckToken, tok)
			assert.Empty(t, e.notices.String(), "no notice")
		})
	}
}

// TestADueHitInADirectoryThatCannotBeWrittenIsSilent asserts that a config
// directory the CLI cannot write costs a due hit no request and no notice.
func TestADueHitInADirectoryThatCannotBeWrittenIsSilent(t *testing.T) {
	e := newRecheckEnv(t, "flag")
	e.clock.advance(3 * time.Minute)
	testfs.RestrictAccess(t, e.dir, 0o500)
	tok, err := e.served()
	require.NoError(t, err)
	assert.Equal(t, recheckToken, tok)
	assert.Equal(t, int32(0), e.target.count(), "the check never runs")
	assert.Empty(t, e.notices.String())
}

// TestTheCheckTakesAtMostTheTimeLimit asserts that a server that never
// responds costs a run no more than directRecheckBound and the record is
// served.
func TestTheCheckTakesAtMostTheTimeLimit(t *testing.T) {
	old := directRecheckBound
	directRecheckBound = 200 * time.Millisecond
	t.Cleanup(func() { directRecheckBound = old })
	e := newRecheckEnv(t, "flag")
	e.clock.advance(3 * time.Minute)
	e.proxy.set("hang")
	done := make(chan error, 1)
	go func() { _, err := e.served(); done <- err }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the check does not stop at directRecheckBound")
	}
	assert.True(t, e.detail().RefusedAt.IsZero())
}

// TestOnlyAnHTTP401OrRanchersMissingClusterRefusesARecord asserts that
// any other response, or none, serves a due record and records no refusal.
func TestOnlyAnHTTP401OrRanchersMissingClusterRefusesARecord(t *testing.T) {
	custom := func(status int, body string) func(s *reviewServer) {
		return func(s *reviewServer) { s.mu.Lock(); s.status, s.body = status, body; s.mu.Unlock(); s.set("custom") }
	}
	rows := []struct {
		name string
		set  func(s *reviewServer)
	}{
		{"a dropped connection", func(s *reviewServer) { s.set("drop") }},
		{"429", custom(429, "")},
		{"500", custom(500, "")},
		{"503", custom(503, "")},
		{"a 404 with a text body", custom(404, "404 page not found")},
		{"a 404 with another message", custom(404, `{"code":"NotFound","message":"the page is gone"}`)},
		{"a 404 with another code", custom(404, `{"type":"error","code":"Gone","message":"No cluster available"}`)},
		{"a router 404 with another code", custom(404, `{"Code":{"Code":"Gone","Status":404},"Message":"clusters.management.cattle.io \"c-1\" not found","Cause":null,"FieldName":""}`)},
		{"a router 404 for another cluster", custom(404, routerNotFound("c-other"))},
		{"a router 404 with a status that is not 404", custom(404, `{"Code":{"Code":"NotFound","Status":500},"Message":"clusters.management.cattle.io \"c-1\" not found","Cause":null,"FieldName":""}`)},
		{"the router's 404 body in a 500 response", custom(500, routerNotFound("c-1"))},
		{"a 2xx without a user", custom(201, `{"status":{}}`)},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			e := newRecheckEnv(t, "flag")
			e.clock.advance(3 * time.Minute)
			row.set(e.proxy)
			tok, err := e.served()
			require.NoError(t, err)
			assert.Equal(t, recheckToken, tok)
			assert.True(t, e.detail().RefusedAt.IsZero(), "nothing is recorded")
		})
	}
	t.Run("a 403 Status proves the token is known", func(t *testing.T) {
		e := newRecheckEnv(t, "flag")
		e.clock.advance(3 * time.Minute)
		custom(403, `{"kind":"Status","apiVersion":"v1","reason":"Forbidden","code":403}`)(e.proxy)
		_, err := e.served()
		require.NoError(t, err)
		assert.True(t, e.detail().RefusedAt.IsZero())
	})
	for _, form := range []struct{ name, mode string }{
		{"the message No cluster available", "nocluster"},
		{"the message that names the requested cluster", "router"},
	} {
		t.Run("Rancher's 404 for a missing cluster with "+form.name+" refuses", func(t *testing.T) {
			e := newRecheckEnv(t, "flag")
			e.clock.advance(3 * time.Minute)
			e.proxy.set(form.mode)
			_, err := e.served()
			require.Error(t, err)
			assert.Contains(t, e.notices.String(), "(HTTP 404, no cluster available); requesting a new one")
			_, derr := e.store.GetCachedCredDetail(e.key, anchorFor(e.dir))
			require.ErrorIs(t, derr, config.ErrNoToken, "the refused record is replaced")
		})
	}
}

// TestARefusedDirectRecordIsCheckedByOneProbe asserts that a record with a
// refusal is checked by a single request to the Authorized Cluster Endpoint
// and never by the wait for it, whether or not the endpoint was seen to
// accept the token before.
func TestARefusedDirectRecordIsCheckedByOneProbe(t *testing.T) {
	for _, accepts := range []bool{false, true} {
		t.Run(map[bool]string{false: "refuses", true: "accepts"}[accepts], func(t *testing.T) {
			e := newRecheckEnv(t, "direct")
			require.NoError(t, os.Remove(filepath.Join(e.dir, "token-cache.yaml")))
			require.NoError(t, seedCache(t, e.dir, e.store, e.key, recheckToken, time.Now().Add(24*time.Hour), e.name, e.proxy.srv.URL, "c-1"))
			marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, e.answer, false)
			require.NoError(t, err)
			require.True(t, marked)
			e.clock.advance(3 * time.Minute)
			if accepts {
				e.target.accept()
			} else {
				e.target.refuse()
			}
			tok, err := e.served()
			assert.Equal(t, int32(1), e.target.count(), "one probe")
			assert.Equal(t, int32(0), e.proxy.other.Load(), "no token is created")
			d := e.detail()
			if !accepts {
				require.ErrorContains(t, err, "the server refused the cached token")
				assert.Empty(t, tok)
				assert.False(t, d.RefusedAt.IsZero())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, recheckToken, tok)
			assert.True(t, d.RefusedAt.IsZero())
			assert.Len(t, d.ReadyEndpoints, 1, "the endpoint is marked ready")
		})
	}
}

// TestTheCachedTokenGoesOnlyOverAVerifyingConnection asserts that a check
// never sends the cached token over a connection that does not verify the
// server, whatever --skip-verify says.
func TestTheCachedTokenGoesOnlyOverAVerifyingConnection(t *testing.T) {
	tlsServer := newReviewServer(t, true)
	url := tlsServer.srv.URL
	shimCall := func(t *testing.T, e *recheckEnv, ca string, skip bool) (rt.Result, error) {
		t.Helper()
		cmd := NewLegacyTokenCommand(e.dir, e.store, anchorFor(e.dir)).(rt.ReadCommand)
		in := tin{s: map[string]string{"user": "alice", "server": url, "cluster": "c-1", "cacerts": ca}, b: map[string]bool{"skip-verify": skip}}
		return cmd.Execute(t.Context(), in, ui.New(e.notices, strings.NewReader(""), false, false))
	}
	seed := func(t *testing.T) *recheckEnv {
		t.Helper()
		e := newRecheckEnv(t, "shim")
		e.key = config.CacheKey(e.name, config.CanonicalServerIdentity(url), "c-1")
		require.NoError(t, seedCache(t, e.dir, e.store, e.key, recheckToken, time.Now().Add(24*time.Hour), e.name, url, "c-1"))
		e.clock.advance(3 * time.Minute)
		return e
	}
	t.Run("the certificate does not verify, with --skip-verify", func(t *testing.T) {
		e := seed(t)
		res, err := shimCall(t, e, "", true)
		require.NoError(t, err)
		assert.Equal(t, recheckToken, res.Data.(*execCredential).Status.Token, "the due record is served")
		assert.Equal(t, int32(0), tlsServer.count(), "the server never sees the cached token")
	})
	t.Run("the certificate does not verify, with no CA", func(t *testing.T) {
		e := seed(t)
		res, err := shimCall(t, e, "", false)
		require.NoError(t, err)
		assert.Equal(t, recheckToken, res.Data.(*execCredential).Status.Token)
		assert.Equal(t, int32(0), tlsServer.count())
	})
	t.Run("the CA verifies", func(t *testing.T) {
		e := seed(t)
		ca := string(pemEncode(tlsServer.srv.Certificate().Raw))
		res, err := shimCall(t, e, ca, true)
		require.NoError(t, err)
		assert.Equal(t, recheckToken, res.Data.(*execCredential).Status.Token)
		assert.Equal(t, []string{recheckToken}, tlsServer.bearerList(), "one request with the cached token")
	})
}

// TestAPausedEntrySkipsTheCheck asserts that a record bound to an entry
// whose cache writes are paused is served, or refused, with no request and
// no write.
func TestAPausedEntrySkipsTheCheck(t *testing.T) {
	for _, state := range []string{"current", "due", "refused"} {
		t.Run(state, func(t *testing.T) {
			e := newRecheckEnv(t, "flag")
			cfg := &config.Config{Profiles: map[string]config.Server{"prod": {URL: e.proxy.srv.URL, Provenance: clierr.ProvenanceExecLogin, CacheBindingID: "prod-id"}}}
			cfg.SetPath(config.FilePath(e.dir))
			require.NoError(t, cfg.Write())
			require.NoError(t, os.Remove(filepath.Join(e.dir, "token-cache.yaml")))
			require.NoError(t, seedCache(t, e.dir, e.store, e.key, recheckToken, time.Now().Add(24*time.Hour), "prod", e.proxy.srv.URL, "c-1"))
			if state == "refused" {
				marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, e.answer, false)
				require.NoError(t, err)
				require.True(t, marked)
			}
			if state == "due" {
				e.clock.advance(3 * time.Minute)
			}
			cfg.Profiles["prod"] = config.Server{URL: e.proxy.srv.URL, Provenance: clierr.ProvenanceExecLogin, CacheBindingID: "prod-id", CacheWritesPaused: config.PauseLocked}
			require.NoError(t, cfg.Write())
			before := e.cacheBytes()
			tok, err := e.served()
			if state == "refused" {
				require.ErrorContains(t, err, "the server refused the cached token")
			} else {
				require.NoError(t, err)
				assert.Equal(t, recheckToken, tok)
			}
			assert.Equal(t, int32(0), e.proxy.count(), "no request")
			assert.Equal(t, before, e.cacheBytes(), "no write")
		})
	}
}

// TestAResponseOutsideTheFixedListIsNeverShown asserts that a refusal text a
// hand edit put in the record stays out of the error, and the record stays
// refused.
func TestAResponseOutsideTheFixedListIsNeverShown(t *testing.T) {
	e := newRecheckEnv(t, "flag")
	marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, config.RefusedAnswer("HTTP 418 \x1b[31mred"), false)
	require.NoError(t, err)
	require.True(t, marked)
	_, err = e.served()
	require.ErrorContains(t, err, "the server refused the cached token for 'prod' at ")
	assert.NotContains(t, err.Error(), "HTTP 418")
	// A leak of only the number, such as "(418)", has no "HTTP" before it, so
	// the message before the remedy is checked for the bare number too. It
	// holds the entry and a time, which cannot hold the number as a word.
	message, _, _ := strings.Cut(err.Error(), "; to remove it, run: ")
	assert.NotRegexp(t, `\b418\b`, message)
	assert.NotContains(t, err.Error(), "\x1b")
	assert.False(t, e.detail().RefusedAt.IsZero())
}

// TestAKeptTokenRefusedForItsClusterSaysToCheckTheCluster asserts that the
// error for a kept token that Rancher refused with its 404 for a missing cluster
// says to check the cluster before it gives the command that removes the token,
// and that the error for a 401 says nothing about the cluster.
func TestAKeptTokenRefusedForItsClusterSaysToCheckTheCluster(t *testing.T) {
	for _, tc := range []struct {
		answer config.RefusedAnswer
		want   string
	}{
		{config.AnswerNoCluster, "; check that the cluster exists and that you can access it; to remove the cached token, run: rancher auth delete-token "},
		{config.AnswerUnauthorized, "; to remove it, run: rancher auth delete-token "},
	} {
		t.Run(string(tc.answer), func(t *testing.T) {
			e := newRecheckEnv(t, "flag")
			marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, tc.answer, false)
			require.NoError(t, err)
			require.True(t, marked)
			_, err = e.served()
			require.Error(t, err)
			_, rest, ok := strings.Cut(clierr.RemedyOpenersToWord(err.Error()), "Z")
			require.True(t, ok, "the time of the refusal ends in Z: %v", err)
			assert.True(t, strings.HasPrefix(rest, tc.want), rest)
		})
	}
}

// TestAFailedMarkOfARefusalEndsTheRunWithAClassifiedError asserts that a
// store that cannot record the refusal fails the run with an error that has a
// class, and serves nothing.
func TestAFailedMarkOfARefusalEndsTheRunWithAClassifiedError(t *testing.T) {
	e := newRecheckEnv(t, "flag")
	e.clock.advance(3 * time.Minute)
	e.target.refuse()
	store := &markFailingStore{CredStore: e.store}
	e.store = store
	tok, err := e.served()
	require.ErrorContains(t, err, "recording that the server refused the cached token")
	assert.Equal(t, clierr.ClassNoFixInKubeconfig, PluginErrorClass(err))
	assert.Empty(t, tok)
	assert.Equal(t, int32(0), e.proxy.other.Load(), "no token is created")
	var _ = errors.New
}

type markFailingStore struct{ config.CredStore }

func (markFailingStore) MarkCachedCredRefused(string, string, config.RefusedAnswer, bool) (bool, error) {
	return false, errors.New("disk failure")
}

// TestTheShimRefusalCarriesTheLoosePermissionNotice asserts that the error of
// a run that finds a refused record still prints the notice about the cache
// file's loose permissions, which no later read repeats.
func TestTheShimRefusalCarriesTheLoosePermissionNotice(t *testing.T) {
	e := newRecheckEnv(t, "shim")
	marked, err := e.store.MarkCachedCredRefused(e.key, recheckToken, e.answer, false)
	require.NoError(t, err)
	require.True(t, marked)
	testfs.RestrictAccess(t, filepath.Join(e.dir, "token-cache.yaml"), 0o644)
	_, err = e.served()
	require.ErrorContains(t, err, "the server refused the cached token")
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	require.NotEmpty(t, ce.Warnings(), "the notice rides the error")
	assert.Contains(t, ce.Warnings()[0], "token-cache.yaml")
}
