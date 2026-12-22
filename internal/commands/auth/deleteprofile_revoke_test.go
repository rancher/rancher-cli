package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/token"
	"github.com/rancher/rancher-cli/internal/ui"
)

// deleteProfileDir is a directory whose profile prod, the default profile,
// holds a login of e2e-user the CLI created and named on the fixture
// Rancher, with one cache record of prod's own credential naming its
// token; dev, a second profile at the same server, records the same owner.
type deleteProfileDir struct {
	// entry is the entry the command removes: prod, or a kubectl login.
	entry string
	dir   string
	url   string
	f     *testrancher.Facade
	login token.LoginCredential
	cache token.LoginCredential
	// old is a third token on the server, for a case that needs a recorded
	// token the server still has; the zero value when the fixture made none.
	old   token.LoginCredential
	armed atomic.Pointer[func()]
	// srv is the Rancher the tokens were created on; deleteStatus, when not
	// zero, is the status every DELETE it receives responds with.
	srv          *httptest.Server
	deleteStatus atomic.Int32
}

func newDeleteProfileDir(t *testing.T) *deleteProfileDir {
	t.Helper()
	return newDeleteProfileDirFor(t, "prod")
}

// pluginLoginEntry is the kubectl login the fixtures of both kinds name.
const pluginLoginEntry = config.ExecLoginPrefix + "r.example"

// newDeleteProfileDirFor is newDeleteProfileDir with the entry named entry:
// a name under the kubectl login prefix makes it a kubectl login (and the
// default profile is dev), any other name a profile.
func newDeleteProfileDirFor(t *testing.T, entry string) *deleteProfileDir {
	t.Helper()
	keyring.MockInit()
	t.Setenv(config.EnvCredentialStore, "")
	r := &deleteProfileDir{dir: t.TempDir(), entry: entry}
	r.f = testrancher.New(testrancher.Options{RequestHook: func(req *http.Request) {
		if req.Method != http.MethodDelete {
			return
		}
		if fn := r.armed.Swap(nil); fn != nil {
			(*fn)()
		}
	}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if status := int(r.deleteStatus.Load()); status != 0 && req.Method == http.MethodDelete {
			w.WriteHeader(status)
			return
		}
		r.f.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.srv, r.url = srv, srv.URL
	create := func() token.LoginCredential {
		cred, err := token.AcquireLoginCredential(t.Context(), srv.Client(),
			token.LoginRequest{CAFlag: "--cacert", Server: srv.URL, AuthProvider: "localProvider", ResponseType: "json"}, 0,
			ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true))
		require.NoError(t, err)
		return cred
	}
	r.login, r.cache = create(), create()
	prov, def := clierr.ProvenanceDerived, "prod"
	if config.IsExecLoginEntryName(entry) {
		prov, def = clierr.ProvenanceExecLogin, "dev"
	}
	cfg := &config.Config{CredentialStore: "file", DefaultProfile: def, Profiles: map[string]config.Server{
		"dev": {URL: srv.URL, User: config.UserByID(r.login.UserID), CacheBindingID: "d1"},
	}}
	cmdtest.SetEntry(cfg, entry, config.Server{URL: srv.URL, Provenance: prov, TokenRef: r.login.Ref, User: config.UserByID(r.login.UserID), CacheBindingID: "p1"})
	cfg.SetPath(config.FilePath(r.dir))
	require.NoError(t, cfg.Write())
	store := config.NewFileStore(r.dir)
	require.NoError(t, store.SetToken(config.ServerRef{Name: entry, URL: srv.URL}, r.login.Token))
	b := config.CacheBindingFor(config.CanonicalDir(r.dir), cfg, entry).WithCreatedToken(r.cache.Ref, r.cache.UserID)
	require.NoError(t, store.SetCachedCred(entry+"-c-1", r.cache.Token, time.Now().Add(time.Hour), entry, config.CanonicalServerIdentity(srv.URL), "c-1", b))
	return r
}

// createOld makes the token that old is, on the fixture's server.
func (r *deleteProfileDir) createOld(t *testing.T) {
	t.Helper()
	cred, err := token.AcquireLoginCredential(t.Context(), r.srv.Client(),
		token.LoginRequest{CAFlag: "--cacert", Server: r.srv.URL, AuthProvider: "localProvider", ResponseType: "json"}, 0,
		ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true))
	require.NoError(t, err)
	r.old = cred
}

// during runs fn once, when the first revoke reaches the server: after the
// local delete's lock span, before the span that removes the profile. The
// fixture decides what "reaches" means: newDeleteProfileDir fires on the
// first DELETE request, newTLSDeleteProfileDir on the first connection,
// since a revoke that fails its handshake sends no request.
func (r *deleteProfileDir) during(fn func()) { r.armed.Store(&fn) }

func (r *deleteProfileDir) edit(t *testing.T, change func(cfg *config.Config)) {
	t.Helper()
	cfg, err := config.Load(config.FilePath(r.dir))
	require.NoError(t, err)
	change(cfg)
	require.NoError(t, cfg.Write())
}

func (r *deleteProfileDir) command() *deleteProfileCmd {
	return NewDeleteProfile(r.dir).(*deleteProfileCmd)
}

// run is the command on the fixture's entry, whole.
func (r *deleteProfileDir) run(t *testing.T) (runtime.Result, error) {
	t.Helper()
	return r.command().Execute(t.Context(), cmdtest.Input{Pos: []string{r.entry}}, ui.Discard())
}

func (r *deleteProfileDir) deleteProfile(t *testing.T) (map[string]any, error) {
	t.Helper()
	res, err := r.command().Execute(t.Context(), cmdtest.Input{Pos: []string{r.entry}}, ui.Discard())
	if err != nil {
		return nil, err
	}
	return res.Data.(map[string]any), nil
}

func (r *deleteProfileDir) profile(t *testing.T) (config.Server, bool) {
	t.Helper()
	cfg, err := config.Load(config.FilePath(r.dir))
	require.NoError(t, err)
	s, ok := cfg.LookupEntry(r.entry)
	return s, ok
}

// decodeDeletionDetails decodes the details of a delete-profile error as the
// JSON envelope carries them.
func decodeDeletionDetails(t *testing.T, details any) DeleteProfileFailure {
	t.Helper()
	raw, err := json.Marshal(details)
	require.NoError(t, err)
	var rep DeleteProfileFailure
	require.NoError(t, json.Unmarshal(raw, &rep))
	return rep
}

// TestDeleteProfileRevokesThenRemovesTheProfile asserts the main path: the
// cache token and the login are revoked, then the profile is removed and the
// default profile cleared.
func TestDeleteProfileRevokesThenRemovesTheProfile(t *testing.T) {
	r := newDeleteProfileDir(t)
	data, err := r.deleteProfile(t)
	require.NoError(t, err)
	revoked := data["revoked"].([]token.RevokedToken)
	require.Len(t, revoked, 2)
	assert.Equal(t, r.cache.Ref.Name, revoked[0].Ref.Name)
	assert.Equal(t, r.login.Ref.Name, revoked[1].Ref.Name)
	assert.Equal(t, []token.NotRevokedToken{}, data["notRevoked"])
	assert.Equal(t, true, data["defaultProfileCleared"])
	_, ok := r.profile(t)
	assert.False(t, ok)
	_, alive := r.f.TokenOwner(r.login.Ref.Name)
	assert.False(t, alive)
}

// TestDeleteProfileLastSpanChecksTheStamp asserts the span that removes the
// profile after the revokes: a login meanwhile (pasted or not) and a URL
// change clear the stamp and make it refuse with CONFLICT, keeping the
// profile, with both lists in the details; a concurrent logout's new stamp
// still lets it remove the profile; a profile already removed is a success.
func TestDeleteProfileLastSpanChecksTheStamp(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(s *config.Server, cfg *config.Config)
		conflict bool
		gone     bool
	}{
		{"a login meanwhile", func(s *config.Server, _ *config.Config) {
			s.LoggedOutAt, s.TokenRef = "", &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-new"}
		}, true, false},
		{"a pasted login meanwhile", func(s *config.Server, _ *config.Config) {
			s.LoggedOutAt, s.Provenance = "", clierr.ProvenanceUserSupplied
		}, true, false},
		{"a URL change meanwhile", func(s *config.Server, _ *config.Config) {
			*s = config.Server{URL: "https://moved.ex", CacheBindingID: s.CacheBindingID}
		}, true, false},
		{"a concurrent logout's stamp", func(s *config.Server, _ *config.Config) { s.LoggedOutAt = "2030-01-01T00:00:00Z" }, false, true},
		{"the profile already removed", func(_ *config.Server, cfg *config.Config) { cfg.DeleteEntry("prod") }, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDeleteProfileDir(t)
			r.during(func() {
				r.edit(t, func(cfg *config.Config) {
					s := cfg.Entry("prod")
					tc.change(&s, cfg)
					if _, ok := cfg.LookupEntry("prod"); ok {
						cmdtest.SetEntry(cfg, "prod", s)
					}
				})
			})
			data, err := r.deleteProfile(t)
			_, present := r.profile(t)
			if tc.conflict {
				var ce *clierr.Error
				require.ErrorAs(t, err, &ce)
				assert.Equal(t, clierr.CodeConflict, ce.Code)
				require.ErrorContains(t, err, "changed since this command started")
				details, ok := ce.Details.(DeleteProfileFailure)
				require.True(t, ok)
				assert.Len(t, details.Revoked, 2)
				assert.True(t, present, "the profile is kept")
				return
			}
			require.NoError(t, err)
			assert.Len(t, data["revoked"], 2)
			assert.False(t, present)
		})
	}
}

// TestDeleteProfileRevokesNothingUnderTheConfigLock asserts no request runs
// while the config lock is held.
func TestDeleteProfileRevokesNothingUnderTheConfigLock(t *testing.T) {
	r := newDeleteProfileDir(t)
	var violations atomic.Int32
	var check func()
	check = func() {
		fl := flock.New(config.LockPath(r.dir))
		if ok, err := fl.TryLock(); err != nil || !ok {
			violations.Add(1)
		} else {
			_ = fl.Unlock()
		}
		r.during(check)
	}
	r.during(check)
	_, err := r.deleteProfile(t)
	require.NoError(t, err)
	assert.Equal(t, int32(0), violations.Load())
}

// TestDeleteProfileThatCannotTakeTheCacheLockDeletesNothing asserts that a
// token-cache lock delete-profile cannot take fails it with the lock's own
// error before anything is written, deleted or revoked.
func TestDeleteProfileThatCannotTakeTheCacheLockDeletesNothing(t *testing.T) {
	r := newDeleteProfileDir(t)
	before, err := config.Load(config.FilePath(r.dir))
	require.NoError(t, err)
	deletes := len(r.f.DeleteRequests())
	t.Cleanup(config.SetCacheLockWaitForTest(200 * time.Millisecond))
	fl := flock.New(filepath.Join(r.dir, "token-cache.lock"))
	require.NoError(t, fl.Lock())
	t.Cleanup(func() { _ = fl.Unlock() })

	_, err = r.deleteProfile(t)
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeLockTimeout, ce.Code)
	assert.Len(t, r.f.DeleteRequests(), deletes, "nothing is revoked")
	after, err := config.Load(config.FilePath(r.dir))
	require.NoError(t, err)
	assert.Equal(t, before.Profiles, after.Profiles, "nothing is written")
	tok, terr := config.NewFileStore(r.dir).GetToken(config.ServerRef{Name: "prod", URL: r.url})
	require.NoError(t, terr)
	assert.Equal(t, r.login.Token, tok)
	creds, lerr := config.NewFileStore(r.dir).ListCachedCreds()
	require.NoError(t, lerr)
	assert.Len(t, creds, 1, "the cache record stays")
}

// TestDeleteProfileInterruptedDuringTheRevokesKeepsTheProfile asserts that a
// Ctrl-C during the revokes ends auth delete-profile with INTERRUPTED and
// both lists in the details, without its last span: the profile stays for a
// rerun to remove. The tokens left on the profile are manual with their
// recovery, as the rerun the message names reports them when it removes
// the profile, and the warnings carry that recovery.
func TestDeleteProfileInterruptedDuringTheRevokesKeepsTheProfile(t *testing.T) {
	r := newDeleteProfileDir(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.during(cancel)
	_, err := r.command().Execute(ctx, cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeInterrupted, ce.Code)
	require.ErrorContains(t, err, "run it again to remove it: "+clierr.RancherOwnProfile+" auth delete-profile 'prod'")
	details := decodeDeletionDetails(t, ce.Details)
	assert.Len(t, details.Revoked, 1)
	require.Len(t, details.NotRevoked, 1)
	left := details.NotRevoked[0]
	assert.Equal(t, "cancelled", left.Reason)
	assert.Equal(t, "manual", left.Retry)
	assert.Empty(t, left.Entry)
	require.NotEmpty(t, left.Recovery)
	assert.Contains(t, strings.Join(ce.Warnings(), "\n"), "(cancelled); the sequence assumes RANCHER_CLI_URL")
	_, present := r.profile(t)
	assert.True(t, present, "the profile is left in place")

	data, err := r.deleteProfile(t)
	require.NoError(t, err)
	_, present = r.profile(t)
	assert.False(t, present, "the rerun removes the profile")
	raw, err := json.Marshal(data["notRevoked"])
	require.NoError(t, err)
	var again []token.NotRevokedToken
	require.NoError(t, json.Unmarshal(raw, &again))
	require.Len(t, again, 1)
	assert.Equal(t, left.Ref.Name, again[0].Ref.Name, "the rerun reports the same token")
	assert.Equal(t, "manual", again[0].Retry)
	assert.NotEmpty(t, again[0].Recovery)
}

// TestDeleteProfileWhoseSignalCameAfterTheLastRevokeRemovesTheProfile
// asserts that a Ctrl-C landing during the last revoke, which completes,
// leaves no token unreached: auth delete-profile removes the profile and
// returns its result.
func TestDeleteProfileWhoseSignalCameAfterTheLastRevokeRemovesTheProfile(t *testing.T) {
	r := newDeleteProfileDir(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.during(func() { r.during(cancel) })
	res, err := r.command().Execute(ctx, cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
	require.NoError(t, err)
	assert.Len(t, res.Data.(map[string]any)["revoked"], 2)
	_, present := r.profile(t)
	assert.False(t, present)
}

// TestDeleteProfileSurfacesTheCacheLoosePermissionNotice asserts that the
// cache store's notice about a group- or world-readable token-cache.yaml
// reaches the command's warnings.
func TestDeleteProfileSurfacesTheCacheLoosePermissionNotice(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("loose-permission notice is intentionally disabled on Windows; ACL enforcement is the guarantee there")
	}
	r := newDeleteProfileDir(t)
	require.NoError(t, os.Chmod(filepath.Join(r.dir, "token-cache.yaml"), 0o644))
	res, err := r.command().Execute(t.Context(), cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
	require.NoError(t, err)
	assert.Contains(t, strings.Join(res.Warnings, "\n"), "group/world-readable")
}

// TestDeleteProfileReportsEntryAndRetryOnEachPath asserts where delete-profile
// reports a token recorded on its profile, decoded from the envelope: with no
// profile and a manual retry when the profile is removed or already gone, and
// when an interrupt leaves it with no login for the named rerun to remove;
// with the profile and the owner rule's retry when a failed login delete
// restores the login, a login in between makes the last span refuse, or
// the removal could not be written.
func TestDeleteProfileReportsEntryAndRetryOnEachPath(t *testing.T) {
	for _, tc := range []struct {
		name       string
		setup      func(t *testing.T, r *deleteProfileDir, cmd *deleteProfileCmd, cancel context.CancelFunc)
		code       string
		token      func(r *deleteProfileDir) string
		wantEntry  string
		wantRetry  string
		wantReason string
		// oldServer asks that the recovery log in to the URL the profile had
		// when the command started.
		oldServer bool
	}{
		{name: "the profile removed", code: "",
			setup: func(t *testing.T, r *deleteProfileDir, _ *deleteProfileCmd, _ context.CancelFunc) {
				t.Helper()
				r.f.SetDeleteMode(r.cache.Ref.Name, "fail")
			},
			token: func(r *deleteProfileDir) string { return r.cache.Ref.Name }, wantEntry: "", wantRetry: "manual", wantReason: "failed"},
		{name: "interrupted", code: clierr.CodeInterrupted,
			setup: func(t *testing.T, r *deleteProfileDir, _ *deleteProfileCmd, cancel context.CancelFunc) {
				t.Helper()
				r.during(cancel)
			},
			token: func(r *deleteProfileDir) string { return r.login.Ref.Name }, wantEntry: "", wantRetry: "manual", wantReason: "cancelled"},
		{name: "a failed login delete", code: clierr.CodeGeneric,
			setup: func(t *testing.T, r *deleteProfileDir, cmd *deleteProfileCmd, _ context.CancelFunc) {
				t.Helper()
				r.f.SetDeleteMode(r.cache.Ref.Name, "fail")
				cmd.delete = func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
					return nil, nil, errors.New("the keychain refused")
				}
			},
			token: func(r *deleteProfileDir) string { return r.cache.Ref.Name }, wantEntry: "prod", wantRetry: "nextLogin", wantReason: "failed"},
		{name: "interrupted in the login delete, the token still stored", code: clierr.CodeInterrupted,
			setup: func(t *testing.T, _ *deleteProfileDir, cmd *deleteProfileCmd, cancel context.CancelFunc) {
				t.Helper()
				cmd.delete = func(ctx context.Context, _ string, _ config.ServerRef, _ string) ([]string, []string, error) {
					cancel()
					return nil, nil, ctx.Err()
				}
			},
			token: func(r *deleteProfileDir) string { return r.cache.Ref.Name }, wantEntry: "prod", wantRetry: "nextLogin", wantReason: "cancelled"},
		{name: "a failed delete after the login token went", code: clierr.CodeGeneric,
			setup: func(t *testing.T, r *deleteProfileDir, cmd *deleteProfileCmd, _ context.CancelFunc) {
				t.Helper()
				r.f.SetDeleteMode(r.cache.Ref.Name, "fail")
				cmd.delete = func(ctx context.Context, dir string, ref config.ServerRef, policy string) ([]string, []string, error) {
					from, ns, err := config.DeleteLoginToken(ctx, dir, ref, policy)
					require.NoError(t, err)
					return from, ns, errors.New("removing the identity record: lock wait timed out")
				}
			},
			token: func(r *deleteProfileDir) string { return r.cache.Ref.Name }, wantEntry: "prod", wantRetry: "nextLogin", wantReason: "failed"},
		{name: "the profile already gone", code: "",
			setup: func(t *testing.T, r *deleteProfileDir, _ *deleteProfileCmd, _ context.CancelFunc) {
				t.Helper()
				r.f.SetDeleteMode(r.cache.Ref.Name, "fail")
				r.during(func() { r.edit(t, func(cfg *config.Config) { cfg.DeleteEntry("prod") }) })
			},
			token: func(r *deleteProfileDir) string { return r.cache.Ref.Name }, wantEntry: "", wantRetry: "manual", wantReason: "failed"},
		{name: "the removal not written", code: clierr.CodeGeneric,
			setup: func(t *testing.T, r *deleteProfileDir, _ *deleteProfileCmd, _ context.CancelFunc) {
				t.Helper()
				if goruntime.GOOS == "windows" {
					t.Skip("a read-only directory mode does not stop a write on Windows")
				}
				r.f.SetDeleteMode(r.cache.Ref.Name, "fail")
				t.Cleanup(func() { _ = os.Chmod(r.dir, 0o700) })
				r.during(func() { require.NoError(t, os.Chmod(r.dir, 0o500)) })
			},
			token: func(r *deleteProfileDir) string { return r.cache.Ref.Name }, wantEntry: "prod", wantRetry: "nextLogin", wantReason: "failed"},
		{name: "a login in between", code: clierr.CodeConflict,
			setup: func(t *testing.T, r *deleteProfileDir, _ *deleteProfileCmd, _ context.CancelFunc) {
				t.Helper()
				r.f.SetDeleteMode(r.cache.Ref.Name, "fail")
				r.during(func() {
					r.edit(t, func(cfg *config.Config) {
						s := cfg.Entry("prod")
						s.LoggedOutAt, s.TokenRef = "", &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-new"}
						cmdtest.SetEntry(cfg, "prod", s)
					})
				})
			},
			token: func(r *deleteProfileDir) string { return r.cache.Ref.Name }, wantEntry: "prod", wantRetry: "nextLogin", wantReason: "failed"},
		{name: "a URL change in between", code: clierr.CodeConflict,
			setup: func(t *testing.T, r *deleteProfileDir, _ *deleteProfileCmd, _ context.CancelFunc) {
				t.Helper()
				r.f.SetDeleteMode(r.cache.Ref.Name, "fail")
				r.during(func() {
					r.edit(t, func(cfg *config.Config) {
						s := cfg.Entry("prod")
						s.URL, s.LoggedOutAt, s.User = "https://prod2.ex", "", config.UserByID("")
						cmdtest.SetEntry(cfg, "prod", s)
					})
				})
			},
			token: func(r *deleteProfileDir) string { return r.cache.Ref.Name }, wantEntry: "prod", wantRetry: "manual", wantReason: "failed", oldServer: true},
		{name: "a URL change after the record write", code: clierr.CodeConflict,
			setup: func(t *testing.T, r *deleteProfileDir, _ *deleteProfileCmd, _ context.CancelFunc) {
				t.Helper()
				r.f.SetDeleteMode(r.cache.Ref.Name, "fail")
				var armed atomic.Bool
				r.during(func() { armed.Store(true) })
				// The first config write after the revokes is the one that
				// records their results; the change lands right after it,
				// so only the span that removes the profile sees it.
				t.Cleanup(config.SetAfterWriteHookForTest(func(what string) {
					if what != "config.yaml" || !armed.CompareAndSwap(true, false) {
						return
					}
					r.edit(t, func(cfg *config.Config) {
						s := cfg.Entry("prod")
						s.URL, s.LoggedOutAt, s.User = "https://prod2.ex", "", config.UserByID("")
						cmdtest.SetEntry(cfg, "prod", s)
					})
				}))
			},
			token: func(r *deleteProfileDir) string { return r.cache.Ref.Name }, wantEntry: "prod", wantRetry: "manual", wantReason: "failed", oldServer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDeleteProfileDir(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cmd := r.command()
			tc.setup(t, r, cmd, cancel)
			res, err := cmd.Execute(ctx, cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
			var items []token.NotRevokedToken
			if tc.code == "" {
				require.NoError(t, err)
				raw, merr := json.Marshal(res.Data.(map[string]any)["notRevoked"])
				require.NoError(t, merr)
				require.NoError(t, json.Unmarshal(raw, &items))
			} else {
				var ce *clierr.Error
				require.ErrorAs(t, err, &ce)
				assert.Equal(t, tc.code, ce.Code)
				items = decodeDeletionDetails(t, ce.Details).NotRevoked
			}
			want := tc.token(r)
			var got *token.NotRevokedToken
			for i := range items {
				if items[i].Ref != nil && items[i].Ref.Name == want {
					got = &items[i]
				}
			}
			require.NotNil(t, got, "%s is listed: %+v", want, items)
			assert.Equal(t, tc.wantReason, got.Reason)
			assert.Equal(t, tc.wantEntry, got.Entry)
			assert.Equal(t, tc.wantRetry, got.Retry)
			if tc.wantRetry == "manual" {
				assert.NotEmpty(t, got.Recovery)
			}
			if tc.oldServer {
				require.NotEmpty(t, got.Recovery)
				assert.Contains(t, got.Recovery[0], "--url "+clierr.ShellQuote(r.url))
				assert.Equal(t, config.CanonicalServerIdentity(r.url), got.Server)
			}
		})
	}
}

// TestDeleteProfileWhoseLoginDeleteFailedAfterTheTokenWentCountsItDeleted
// asserts that a keychain login delete that failed after the item was
// gone - a Ctrl-C or an identity-lock timeout while the identity record
// is removed - counts the login as deleted while the failure stays the
// command's, the profile kept with no TokenRef, and the rerun agrees with
// the report. After a Ctrl-C the command ends INTERRUPTED with both tokens
// cancelled, reported with no profile and a manual retry since the rerun the
// message names removes the profile, and the rerun does so and reports them
// the same way. After a timeout it ends LOCK_TIMEOUT with both revoked,
// and the rerun removes the profile with nothing left to report.
func TestDeleteProfileWhoseLoginDeleteFailedAfterTheTokenWentCountsItDeleted(t *testing.T) {
	for _, tc := range []struct {
		name      string
		interrupt bool
		code      string
	}{{"a Ctrl-C", true, clierr.CodeInterrupted}, {"an identity-lock timeout", false, clierr.CodeLockTimeout}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDeleteProfileDir(t)
			r.edit(t, func(cfg *config.Config) { cfg.CredentialStore = "keychain" })
			keychain, err := config.OpenStore("keychain", r.dir)
			require.NoError(t, err)
			require.NoError(t, keychain.SetToken(config.ServerRef{Name: "prod", URL: r.url}, r.login.Token))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			t.Cleanup(config.SetLockWaitTimeoutForTest(300 * time.Millisecond))
			fl := flock.New(filepath.Join(r.dir, "credstore-id.lock"))
			config.SetKeyringObserverForTest(func(op string) {
				switch {
				case op != "delete":
				case tc.interrupt:
					cancel()
				default:
					_ = fl.Lock()
				}
			})
			release := func() {
				config.SetKeyringObserverForTest(nil)
				_ = fl.Unlock()
			}
			t.Cleanup(release)

			_, err = r.command().Execute(ctx, cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
			release()
			names := []string{r.cache.Ref.Name, r.login.Ref.Name}
			var ce *clierr.Error
			require.ErrorAs(t, err, &ce)
			assert.Equal(t, tc.code, ce.Code)
			assert.NotContains(t, strings.Join(ce.Warnings(), "\n"), "stays in use")
			first := decodeDeletionDetails(t, ce.Details)
			e, ok := r.profile(t)
			require.True(t, ok, "the profile stays")
			assert.Nil(t, e.TokenRef, "the TokenRef is not put back")
			if !tc.interrupt {
				assert.Contains(t, ce.Message, `failed to delete the credentials of 'prod'`)
				var got []string
				for _, rv := range first.Revoked {
					got = append(got, rv.Ref.Name)
				}
				assert.ElementsMatch(t, names, got)
				assert.Empty(t, first.NotRevoked)
				data, err := r.deleteProfile(t)
				require.NoError(t, err, "the rerun removes the profile")
				assert.Empty(t, data["revoked"])
				assert.Empty(t, data["notRevoked"])
				_, ok = r.profile(t)
				assert.False(t, ok)
				return
			}
			assert.Contains(t, ce.Message, "stopped while deleting the credentials of 'prod'")
			assert.Empty(t, first.Revoked)
			check := func(items []token.NotRevokedToken, reason string) {
				t.Helper()
				byName := map[string]token.NotRevokedToken{}
				for _, n := range items {
					byName[n.Ref.Name] = n
				}
				require.Len(t, byName, 2)
				for _, name := range names {
					assert.Equal(t, reason, byName[name].Reason, name)
					assert.Empty(t, byName[name].Entry, name)
					assert.Equal(t, "manual", byName[name].Retry, name)
					assert.NotEmpty(t, byName[name].Recovery, name)
				}
			}
			check(first.NotRevoked, "cancelled")

			data, err := r.deleteProfile(t)
			require.NoError(t, err)
			assert.Empty(t, data["revoked"])
			check(data["notRevoked"].([]token.NotRevokedToken), "noBearer")
			_, ok = r.profile(t)
			assert.False(t, ok, "the rerun removes the profile")
		})
	}
}

// TestDeleteProfileListsTheBackendsInNameOrder asserts that the backends a
// login was deleted from are listed sorted by name, whatever order the
// delete reported them in.
func TestDeleteProfileListsTheBackendsInNameOrder(t *testing.T) {
	r := newDeleteProfileDir(t)
	r.edit(t, func(cfg *config.Config) { cfg.CredentialStore = "keychain" })
	keychain, err := config.OpenStore("keychain", r.dir)
	require.NoError(t, err)
	require.NoError(t, keychain.SetToken(config.ServerRef{Name: "prod", URL: r.url}, r.login.Token))
	data, err := r.deleteProfile(t)
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{"backend": {"file", "keychain"}}, data["deletedFrom"])
}
