package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/auth"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	itoken "github.com/rancher/rancher-cli/internal/token"
	"github.com/rancher/rancher-cli/internal/ui"
)

// boundDelete is one request a deleteServer received.
type boundDelete struct {
	method, path string
	body         map[string]any
}

// deleteServer records every request and responds to each with status and body.
type deleteServer struct {
	mu     sync.Mutex
	got    []boundDelete
	status int
	body   string
}

// newDeleteServer starts a server that responds to every request with status and
// body and records each request.
func newDeleteServer(t *testing.T, status int, body string) (*deleteServer, engine.ClusterClient) {
	t.Helper()
	s := &deleteServer{status: status, body: body}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := boundDelete{method: r.Method, path: r.URL.Path}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &req.body)
		}
		s.mu.Lock()
		s.got = append(s.got, req)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(srv.Close)
	c, err := provider.NewClusterClient(&rest.Config{Host: srv.URL, BearerToken: "t", Transport: srv.Client().Transport}, "local")
	require.NoError(t, err)
	return s, c
}

func (s *deleteServer) requests() []boundDelete {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]boundDelete(nil), s.got...)
}

// deleteCall is one way of sending a delete: its method, the precondition
// field its precondition argument fills, and the call.
type deleteCall struct {
	field string
	call  func(ctx context.Context, c engine.ClusterClient, precondition string, dryRun bool) error
}

// deleteCalls has a row for every method whose name starts with Delete on
// engine.ClusterClient and engine.UIDDeleter.
var deleteCalls = map[string]deleteCall{
	"Delete": {"resourceVersion", func(ctx context.Context, c engine.ClusterClient, precondition string, dryRun bool) error {
		return c.Delete(ctx, deleteGuardGVR, "default", "x", precondition, dryRun)
	}},
	"DeleteWithUID": {"uid", func(ctx context.Context, c engine.ClusterClient, precondition string, dryRun bool) error {
		d, ok := c.(engine.UIDDeleter)
		if !ok {
			return errors.New("the client does not delete with a uid precondition")
		}
		_, err := d.DeleteWithUID(ctx, deleteGuardGVR, "default", "x", precondition, dryRun)
		return err
	}},
}

var deleteGuardGVR = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// deleteStatus is the Status the API server returns for a delete.
const deleteStatus = `{"kind":"Status","apiVersion":"v1","status":"Success","details":{"name":"x","kind":"configmaps","uid":"u-status"}}`

// TestEveryDeleteIsBoundByAPrecondition asserts, for every method whose name
// starts with Delete on engine.ClusterClient and engine.UIDDeleter, found by
// reflection: a delete that is not a dry run with an empty precondition sends
// no request and returns an internal error; one with a precondition sends
// exactly that precondition in DeleteOptions and no dryRun; a dry run with no
// precondition sends dryRun All and no precondition. A Delete method added to
// either interface fails here until it has a row. Each family of paths that
// delete a token the CLI recorded is its own test, listed in
// tokenDeleteFamilies; a family with no test function of that name fails here.
func TestEveryDeleteIsBoundByAPrecondition(t *testing.T) {
	t.Parallel()
	var methods []string
	for _, it := range []reflect.Type{reflect.TypeFor[engine.ClusterClient](), reflect.TypeFor[engine.UIDDeleter]()} {
		for m := range it.Methods() {
			if strings.HasPrefix(m.Name, "Delete") {
				methods = append(methods, m.Name)
				require.Contains(t, deleteCalls, m.Name, "every Delete method of %s has a row", it.Name())
			}
		}
	}
	assert.ElementsMatch(t, []string{"Delete", "DeleteWithUID"}, methods)
	requireFamilyTests(t)
	for name, dc := range deleteCalls {
		t.Run(name+" with no precondition", func(t *testing.T) {
			t.Parallel()
			s, c := newDeleteServer(t, http.StatusOK, deleteStatus)
			err := dc.call(t.Context(), c, "", false)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			require.ErrorContains(t, err, "internal error: a delete that is not a dry run has no "+dc.field+" precondition; it was not sent")
			assert.Empty(t, s.requests(), "no request reaches the server")
		})
		t.Run(name+" with a precondition", func(t *testing.T) {
			t.Parallel()
			s, c := newDeleteServer(t, http.StatusOK, deleteStatus)
			require.NoError(t, dc.call(t.Context(), c, "7", false))
			reqs := s.requests()
			require.Len(t, reqs, 1)
			assert.Equal(t, http.MethodDelete, reqs[0].method)
			assert.Equal(t, "/api/v1/namespaces/default/configmaps/x", reqs[0].path)
			assert.Equal(t, map[string]any{dc.field: "7"}, reqs[0].body["preconditions"], "exactly the one precondition")
			assert.NotContains(t, reqs[0].body, "dryRun")
		})
		t.Run(name+" dry run", func(t *testing.T) {
			t.Parallel()
			s, c := newDeleteServer(t, http.StatusOK, deleteStatus)
			require.NoError(t, dc.call(t.Context(), c, "", true))
			reqs := s.requests()
			require.Len(t, reqs, 1)
			assert.Equal(t, http.MethodDelete, reqs[0].method)
			assert.Equal(t, []any{"All"}, reqs[0].body["dryRun"])
			assert.NotContains(t, reqs[0].body, "preconditions")
		})
	}
}

// tokenDeleteFamilies maps each family of paths that delete a token the CLI
// recorded to the test of this file that runs it.
var tokenDeleteFamilies = []struct{ family, test string }{
	{"retire after auth login", "TestTokenDeleteRetireAfterAuthLogin"},
	{"retire after a plugin sign-in", "TestTokenDeleteRetireAfterAPluginSignIn"},
	{"auth logout", "TestTokenDeleteAuthLogout"},
	{"auth logout --all", "TestTokenDeleteAuthLogoutAll"},
	{"auth delete-profile", "TestTokenDeleteAuthDeleteProfile"},
	{"cache retry under auth logout", "TestTokenDeleteCacheRetryUnderAuthLogout"},
	{"cache retry under auth delete-token", "TestTokenDeleteCacheRetryUnderAuthDeleteToken"},
}

// requireFamilyTests asserts every family of tokenDeleteFamilies has a test
// function of its name in this package's test files.
func requireFamilyTests(t *testing.T) {
	t.Helper()
	files, err := filepath.Glob("*_test.go")
	require.NoError(t, err)
	declared := map[string]bool{}
	for _, f := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		require.NoError(t, err)
		for _, d := range parsed.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil {
				declared[fn.Name.Name] = true
			}
		}
	}
	for _, fam := range tokenDeleteFamilies {
		assert.True(t, declared[fam.test], "the family %q has no test function %s", fam.family, fam.test)
	}
}

// tokenLines is a reader that gives one line per read.
type tokenLines struct {
	lines []string
	pos   int
}

func (r *tokenLines) Read(p []byte) (int, error) {
	if r.pos >= len(r.lines) {
		return 0, io.EOF
	}
	line := r.lines[r.pos] + "\n"
	r.pos++
	return copy(p, line), nil
}

// tokenWorld is a test Rancher and a config directory with the profile
// prod, which every family of paths that delete a recorded token starts from.
type tokenWorld struct {
	t     *testing.T
	f     *testrancher.Facade
	srv   *httptest.Server
	dir   string
	store config.CredStore
	mu    sync.Mutex
	gets  []string
}

func newTokenWorld(t *testing.T) *tokenWorld {
	t.Helper()
	keyring.MockInit()
	t.Setenv(config.EnvCredentialStore, "")
	w := &tokenWorld{t: t, dir: t.TempDir()}
	w.f = testrancher.New(testrancher.Options{
		RequestHook: func(r *http.Request) {
			if r.Method == http.MethodGet {
				w.mu.Lock()
				w.gets = append(w.gets, r.URL.Path)
				w.mu.Unlock()
			}
		},
		ClusterVisibility: func(bearer string) ([]testrancher.ClusterFixture, bool) {
			if !w.f.ValidBearer(bearer) {
				return nil, false
			}
			return []testrancher.ClusterFixture{{ID: "c-test", DisplayName: "testcluster"}}, true
		},
	})
	w.srv = httptest.NewServer(w.f)
	t.Cleanup(w.srv.Close)
	cfg := &config.Config{CredentialStore: "file", TokenReuse: true, Profiles: map[string]config.Server{}}
	cfg.SetPath(config.FilePath(w.dir))
	require.NoError(t, cfg.Write())
	w.store = config.NewFileStore(w.dir)
	return w
}

func (w *tokenWorld) prompter() *ui.Prompter {
	return ui.New(&bytes.Buffer{}, &tokenLines{lines: []string{"e2e-user", "e2e-pass"}}, false, true)
}

// token creates a token of the one user of the test Rancher.
func (w *tokenWorld) token() itoken.LoginCredential {
	w.t.Helper()
	cred, err := itoken.AcquireLoginCredential(w.t.Context(), w.srv.Client(),
		itoken.LoginRequest{CAFlag: "--cacert", Server: w.srv.URL, AuthProvider: "localProvider", ResponseType: "json"}, 0, w.prompter())
	require.NoError(w.t, err)
	require.NotNil(w.t, cred.Ref)
	require.NotEmpty(w.t, cred.Ref.UID, "the create response carries the uid")
	return cred
}

// noUID is cred as an earlier version of the CLI recorded it.
func noUID(cred itoken.LoginCredential) itoken.LoginCredential {
	cred.Ref = &clierr.TokenRef{Kind: cred.Ref.Kind, Name: cred.Ref.Name}
	return cred
}

// profile writes the profile prod with login as its login token and records
// as its superseded tokens.
func (w *tokenWorld) profile(login itoken.LoginCredential, records ...itoken.LoginCredential) {
	w.t.Helper()
	cfg, err := config.Load(config.FilePath(w.dir))
	require.NoError(w.t, err)
	var sup []config.SupersededToken
	for _, r := range records {
		sup = append(sup, config.SupersededToken{Ref: *r.Ref, UserID: r.UserID, SupersededAt: "2026-10-01T00:00:00Z", Server: config.CanonicalServerIdentity(w.srv.URL)})
	}
	cfg.SetEntry("prod", config.Server{URL: w.srv.URL, Provenance: clierr.ProvenanceDerived, TokenRef: login.Ref,
		User: config.UserByID(login.UserID), CacheBindingID: "b1", SupersededTokens: sup})
	require.NoError(w.t, cfg.Write())
	require.NoError(w.t, w.store.SetToken(config.ServerRef{Name: "prod", URL: w.srv.URL}, login.Token))
}

// cacheRecord stores cred as the cache record key of prod's own credential.
func (w *tokenWorld) cacheRecord(key string, cred itoken.LoginCredential) {
	w.t.Helper()
	cfg, err := config.Load(config.FilePath(w.dir))
	require.NoError(w.t, err)
	b := config.CacheBindingFor(config.CanonicalDir(w.dir), cfg, "prod").WithCreatedToken(cred.Ref, cred.UserID)
	require.NoError(w.t, w.store.SetCachedCred(key, cred.Token, time.Now().Add(time.Hour), key, config.CanonicalServerIdentity(w.srv.URL), "c-1", b))
}

// getsOf counts the reads by name of the token.
func (w *tokenWorld) getsOf(name string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, p := range w.gets {
		if strings.HasSuffix(p, "/tokens/"+name) {
			n++
		}
	}
	return n
}

// deletesOf lists the DELETE requests for the token, logouts left out.
func (w *tokenWorld) deletesOf(name string) []testrancher.DeleteRecord {
	var out []testrancher.DeleteRecord
	for _, d := range w.f.DeleteRequests() {
		if d.Name == name && d.Route != testrancher.RouteLogout {
			out = append(out, d)
		}
	}
	return out
}

// alive reports whether the bearer still authenticates.
func (w *tokenWorld) alive(bearer string) bool {
	_, ok := w.f.BearerOwner(bearer)
	return ok
}

// requireBound asserts that every DELETE of a token sent with another token's
// bearer has the token's uid or its resourceVersion.
func (w *tokenWorld) requireBound() {
	w.t.Helper()
	for _, d := range w.f.DeleteRequests() {
		if d.Route == testrancher.RouteLogout || d.DryRun || strings.HasPrefix(d.Bearer, "ext/"+d.Name+":") {
			continue
		}
		assert.True(w.t, d.UID != "" || d.Precondition != "", "the delete of %s with another token's bearer has no uid", d.Name)
	}
}

// requireUIDDelete asserts the one DELETE of the recorded token carries its
// uid and another token's bearer, that the token that took its name still
// authenticates, and that one read by name followed the refusal.
func (w *tokenWorld) requireUIDDelete(recorded itoken.LoginCredential, reusedBearer string) {
	w.t.Helper()
	deletes := w.deletesOf(recorded.Ref.Name)
	require.Len(w.t, deletes, 1)
	assert.Equal(w.t, recorded.Ref.UID, deletes[0].UID, "the delete carries the recorded uid")
	assert.NotEqual(w.t, recorded.Token, deletes[0].Bearer, "another token's bearer sends it")
	assert.Equal(w.t, 1, w.getsOf(recorded.Ref.Name), "one read decides the refusal")
	assert.True(w.t, w.alive(reusedBearer), "the token that took the name still authenticates")
	w.requireBound()
}

// requireNoDelete asserts a record with no uid was read and never deleted
// with another token's bearer.
func (w *tokenWorld) requireNoDelete(recorded itoken.LoginCredential, reusedBearer string) {
	w.t.Helper()
	assert.Empty(w.t, w.deletesOf(recorded.Ref.Name), "no DELETE for a record with no uid")
	assert.Equal(w.t, 1, w.getsOf(recorded.Ref.Name), "one read of the name")
	assert.True(w.t, w.alive(reusedBearer))
	w.requireBound()
}

// requireOwnBearerDelete asserts the token was deleted by exactly one
// request, with its own bearer and no body, and no read of it.
func (w *tokenWorld) requireOwnBearerDelete(cred itoken.LoginCredential) {
	w.t.Helper()
	deletes := w.deletesOf(cred.Ref.Name)
	require.Len(w.t, deletes, 1, "exactly one request to the token's path")
	assert.Equal(w.t, cred.Token, deletes[0].Bearer)
	assert.Empty(w.t, deletes[0].UID, "an own-bearer delete sends no body")
	assert.Zero(w.t, w.getsOf(cred.Ref.Name), "no read before an own-bearer delete")
}

// run executes the command.
func (w *tokenWorld) run(cmd runtime.Command, in runtime.Input, p runtime.Prompter) runtime.Result {
	w.t.Helper()
	ex, ok := cmd.(runtime.ReadCommand)
	require.True(w.t, ok, "the command executes without a plan")
	res, err := ex.Execute(w.t.Context(), in, p)
	require.NoError(w.t, err)
	return res
}

// reused replaces the token on the server with another of the same name, and
// returns the new bearer.
func (w *tokenWorld) reused(cred itoken.LoginCredential) string {
	w.t.Helper()
	b := w.f.ReplaceToken(cred.Ref.Name)
	require.NotEmpty(w.t, b)
	return b
}

// TestTokenDeleteRetireAfterAuthLogin asserts the retirement of the records
// that a same-user auth login supersedes: a record whose name another token
// took is sent with its uid and kept off; one with no uid is read and never
// deleted with the new login's bearer.
func TestTokenDeleteRetireAfterAuthLogin(t *testing.T) {
	login := func(w *tokenWorld) {
		w.run(auth.NewLogin(w.dir), cmdtest.Input{Str: map[string]string{"auth-provider": "localProvider"}, Pos: []string{"prod"}}, w.prompter())
	}
	t.Run("a record with a uid whose name another token took", func(t *testing.T) {
		w := newTokenWorld(t)
		prior, old := w.token(), w.token()
		w.profile(prior, old)
		reused := w.reused(old)
		login(w)
		w.requireUIDDelete(old, reused)
	})
	t.Run("a record with no uid", func(t *testing.T) {
		w := newTokenWorld(t)
		prior, old := w.token(), w.token()
		w.profile(prior, noUID(old))
		reused := w.reused(old)
		login(w)
		w.requireNoDelete(old, reused)
	})
}

// TestTokenDeleteRetireAfterAPluginSignIn asserts the retirement of the login
// token that a plugin re-login supersedes, after the stored login got a 401:
// the same two cases, and the new login's bearer sends every delete.
func TestTokenDeleteRetireAfterAPluginSignIn(t *testing.T) {
	signIn := func(w *tokenWorld, cluster string) {
		anchor := config.NewCacheAnchor(w.dir)
		if cfg, err := config.LoadForPlugin(w.dir, anchor.Stamp); err == nil {
			anchor = anchor.WithConfig(cfg)
		}
		w.run(itoken.NewTokenCommand(w.dir, w.store, anchor), cmdtest.Input{Str: map[string]string{
			"server": w.srv.URL, "cluster": cluster, "name": cluster, "auth-provider": "localProvider"}}, w.prompter())
	}
	firstLogin := func(w *tokenWorld) itoken.LoginCredential {
		signIn(w, "c-test")
		cfg, err := config.Load(config.FilePath(w.dir))
		require.NoError(w.t, err)
		s := cfg.Entry(config.ExecLoginEntryName(w.srv.URL))
		require.NotNil(w.t, s.TokenRef)
		bearer, err := w.store.GetToken(config.ServerRef{Name: config.ExecLoginEntryName(w.srv.URL), URL: w.srv.URL})
		require.NoError(w.t, err)
		return itoken.LoginCredential{Token: bearer, Ref: s.TokenRef, UserID: s.User.ID}
	}
	t.Run("a record with a uid whose name another token took", func(t *testing.T) {
		w := newTokenWorld(t)
		first := firstLogin(w)
		reused := w.reused(first)
		signIn(w, "testcluster")
		w.requireUIDDelete(first, reused)
	})
	t.Run("a record with no uid", func(t *testing.T) {
		w := newTokenWorld(t)
		first := firstLogin(w)
		cfg, err := config.Load(config.FilePath(w.dir))
		require.NoError(t, err)
		name := config.ExecLoginEntryName(w.srv.URL)
		s := cfg.Entry(name)
		s.TokenRef = &clierr.TokenRef{Kind: first.Ref.Kind, Name: first.Ref.Name}
		cfg.SetEntry(name, s)
		require.NoError(t, cfg.Write())
		reused := w.reused(first)
		signIn(w, "testcluster")
		w.requireNoDelete(first, reused)
	})
}

// supersededFamily runs the cases shared by the paths that delete the records
// of a profile: logout, logout --all and delete-profile.
func supersededFamily(t *testing.T, cmd func(w *tokenWorld) runtime.Command, in runtime.Input) {
	t.Helper()
	t.Run("a record with a uid whose name another token took", func(t *testing.T) {
		w := newTokenWorld(t)
		login, old := w.token(), w.token()
		w.profile(login, old)
		reused := w.reused(old)
		w.run(cmd(w), in, w.prompter())
		w.requireUIDDelete(old, reused)
	})
	t.Run("a record with no uid", func(t *testing.T) {
		w := newTokenWorld(t)
		login, old := w.token(), w.token()
		w.profile(login, noUID(old))
		reused := w.reused(old)
		w.run(cmd(w), in, w.prompter())
		w.requireNoDelete(old, reused)
	})
	t.Run("the login token with its own bearer", func(t *testing.T) {
		w := newTokenWorld(t)
		login := w.token()
		w.profile(login)
		w.run(cmd(w), in, w.prompter())
		w.requireOwnBearerDelete(login)
	})
	t.Run("a superseded record that is the login token", func(t *testing.T) {
		w := newTokenWorld(t)
		login, stored := w.token(), w.token()
		w.profile(login, stored)
		require.NoError(t, w.store.SetToken(config.ServerRef{Name: "prod", URL: w.srv.URL}, stored.Token))
		w.run(cmd(w), in, w.prompter())
		w.requireOwnBearerDelete(stored)
	})
}

// TestTokenDeleteAuthLogout asserts the paths of auth logout.
func TestTokenDeleteAuthLogout(t *testing.T) {
	supersededFamily(t, func(w *tokenWorld) runtime.Command { return auth.NewLogout(w.dir) }, cmdtest.Input{Pos: []string{"prod"}})
}

// TestTokenDeleteAuthLogoutAll asserts the paths of auth logout --all.
func TestTokenDeleteAuthLogoutAll(t *testing.T) {
	supersededFamily(t, func(w *tokenWorld) runtime.Command { return auth.NewLogout(w.dir) }, cmdtest.Input{Flag: map[string]bool{"all": true}})
}

// TestTokenDeleteAuthDeleteProfile asserts the paths of auth delete-profile.
func TestTokenDeleteAuthDeleteProfile(t *testing.T) {
	supersededFamily(t, func(w *tokenWorld) runtime.Command { return auth.NewDeleteProfile(w.dir) }, cmdtest.Input{Pos: []string{"prod"}})
}

// TestTokenDeleteCacheRetryUnderAuthLogout asserts the retry of a cache token
// whose own bearer is refused: the stored login sends the record's uid, a
// token that took the name stays, and a record with no uid is read only; a
// cache token with a good bearer is deleted with it, in one request.
func TestTokenDeleteCacheRetryUnderAuthLogout(t *testing.T) {
	logout := func(w *tokenWorld) {
		w.run(auth.NewLogout(w.dir), cmdtest.Input{Pos: []string{"prod"}}, w.prompter())
	}
	t.Run("a record with a uid whose name another token took", func(t *testing.T) {
		w := newTokenWorld(t)
		login, ct := w.token(), w.token()
		w.profile(login)
		w.cacheRecord("k", ct)
		reused := w.reused(ct)
		logout(w)
		deletes := w.deletesOf(ct.Ref.Name)
		require.Len(t, deletes, 2, "the refused own bearer, then the login")
		assert.Equal(t, ct.Token, deletes[0].Bearer)
		assert.Empty(t, deletes[0].UID)
		assert.Equal(t, login.Token, deletes[1].Bearer)
		assert.Equal(t, ct.Ref.UID, deletes[1].UID)
		assert.Equal(t, 1, w.getsOf(ct.Ref.Name))
		assert.True(t, w.alive(reused))
		w.requireBound()
	})
	t.Run("a record with no uid", func(t *testing.T) {
		w := newTokenWorld(t)
		login, ct := w.token(), w.token()
		w.profile(login)
		w.cacheRecord("k", noUID(ct))
		reused := w.reused(ct)
		logout(w)
		for _, d := range w.deletesOf(ct.Ref.Name) {
			assert.NotEqual(t, login.Token, d.Bearer, "the login deletes nothing for a record with no uid")
		}
		assert.Equal(t, 1, w.getsOf(ct.Ref.Name))
		assert.True(t, w.alive(reused))
		w.requireBound()
	})
	t.Run("a cache token with its own bearer", func(t *testing.T) {
		w := newTokenWorld(t)
		login, ct := w.token(), w.token()
		w.profile(login)
		w.cacheRecord("k", ct)
		logout(w)
		w.requireOwnBearerDelete(ct)
	})
}

// TestTokenDeleteCacheRetryUnderAuthDeleteToken asserts auth delete-token
// sends a cache token with its own bearer only: one request and no read, and
// for a token whose bearer is refused no other bearer is tried, with or
// without a recorded uid.
func TestTokenDeleteCacheRetryUnderAuthDeleteToken(t *testing.T) {
	deleteToken := func(w *tokenWorld) {
		w.run(itoken.NewDeleteTokenCommand(w.dir, w.store), cmdtest.Input{Pos: []string{"k"}}, w.prompter())
	}
	t.Run("a cache token with its own bearer", func(t *testing.T) {
		w := newTokenWorld(t)
		login, ct := w.token(), w.token()
		w.profile(login)
		w.cacheRecord("k", ct)
		deleteToken(w)
		w.requireOwnBearerDelete(ct)
	})
	for _, tc := range []struct {
		name   string
		record func(itoken.LoginCredential) itoken.LoginCredential
	}{
		{"a record with a uid whose bearer is refused", func(c itoken.LoginCredential) itoken.LoginCredential { return c }},
		{"a record with no uid whose bearer is refused", noUID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newTokenWorld(t)
			login, ct := w.token(), w.token()
			w.profile(login)
			w.cacheRecord("k", tc.record(ct))
			reused := w.reused(ct)
			deleteToken(w)
			deletes := w.deletesOf(ct.Ref.Name)
			require.Len(t, deletes, 1, "only the record's own bearer is sent")
			assert.Equal(t, ct.Token, deletes[0].Bearer)
			assert.Empty(t, deletes[0].UID)
			assert.Zero(t, w.getsOf(ct.Ref.Name))
			assert.True(t, w.alive(reused))
			w.requireBound()
		})
	}
}
