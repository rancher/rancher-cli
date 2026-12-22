package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/token"
	"github.com/rancher/rancher-cli/internal/ui"
)

// removalKind is one kind of entry auth delete-profile removes.
type removalKind struct{ name, entry string }

var removalKinds = []removalKind{{"a profile", "prod"}, {"a kubectl login", pluginLoginEntry}}

// tokenNames is the name of each token a result reports, revoked or not.
func tokenNames(revoked []token.RevokedToken, notRevoked []token.NotRevokedToken) []string {
	var names []string
	for _, r := range revoked {
		names = append(names, r.Ref.Name)
	}
	for _, n := range notRevoked {
		if n.Ref != nil {
			names = append(names, n.Ref.Name)
		}
	}
	return names
}

// dataOf is the data of a result as the JSON envelope carries it.
func dataOf(t *testing.T, res runtime.Result) map[string]any {
	t.Helper()
	raw, err := json.Marshal(res.Data)
	require.NoError(t, err)
	var data map[string]any
	require.NoError(t, json.Unmarshal(raw, &data))
	return data
}

// TestDeleteProfileRemovesEveryKindOfEntryTheConfigHas asserts that each map
// of entries config.yaml has (found by reflection; a map added later has no
// row and fails) is removable in three states: logged in; marked logged out,
// with the token reference kept and no stored login; and as a logout leaves
// it when the server responds 500 to the revokes. In each state every token
// recorded before the command is revoked or listed as not revoked, and the
// entry, its stored login and its cache records are gone.
func TestDeleteProfileRemovesEveryKindOfEntryTheConfigHas(t *testing.T) {
	rows := map[string]string{"Profiles": "prod", "PluginLogins": pluginLoginEntry}
	var held []string
	for f := range reflect.TypeFor[config.Config]().Fields() {
		if f.Type == reflect.TypeFor[map[string]config.Server]() {
			held = append(held, f.Name)
		}
	}
	require.ElementsMatch(t, slices.Collect(maps.Keys(rows)), held, "config.Config has a map of entries with no row here")
	for _, field := range held {
		entry := rows[field]
		for _, state := range []string{"logged in", "marked logged out, token reference kept", "after a logout, the server responds 500"} {
			t.Run(field+" "+state, func(t *testing.T) {
				r := newDeleteProfileDirFor(t, entry)
				recorded := []string{r.login.Ref.Name, r.cache.Ref.Name}
				store := config.NewFileStore(r.dir)
				switch state {
				case "marked logged out, token reference kept":
					r.edit(t, func(cfg *config.Config) {
						s := cfg.Entry(entry)
						s.LoggedOutAt = "2026-09-01T00:00:00Z"
						cmdtest.SetEntry(cfg, entry, s)
					})
					require.NoError(t, store.DeleteToken(config.ServerRef{Name: entry, URL: r.url}))
				case "after a logout, the server responds 500":
					// The state a logout leaves: the token reference cleared,
					// loggedOutAt set, and both tokens kept as superseded records.
					r.deleteStatus.Store(500)
					_, err := NewLogout(r.dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{entry}}, ui.Discard())
					require.NoError(t, err)
					s, present := r.profile(t)
					require.True(t, present)
					require.Nil(t, s.TokenRef, "a logout clears the token reference")
					require.NotEmpty(t, s.LoggedOutAt)
					var kept []string
					for _, rec := range s.SupersededTokens {
						kept = append(kept, rec.Ref.Name)
					}
					require.ElementsMatch(t, recorded, kept, "the logout kept both tokens as superseded records")
				}
				res, err := r.run(t)
				require.NoError(t, err)
				data := res.Data.(map[string]any)
				got := tokenNames(data["revoked"].([]token.RevokedToken), data["notRevoked"].([]token.NotRevokedToken))
				assert.ElementsMatch(t, recorded, got, "every recorded token is revoked or listed")
				if state == "after a logout, the server responds 500" {
					assert.Empty(t, data["revoked"], "the server still responds 500")
					assert.Len(t, data["notRevoked"], len(recorded))
				}
				_, present := r.profile(t)
				assert.False(t, present, "the entry is removed")
				_, terr := store.GetToken(config.ServerRef{Name: entry, URL: r.url})
				require.ErrorIs(t, terr, config.ErrNoToken, "the stored login is deleted")
				creds, lerr := store.ListCachedCreds()
				require.NoError(t, lerr)
				assert.Empty(t, creds, "the cache records are deleted")
			})
		}
	}
}

// TestDeleteProfileRecordsEveryTokenOnTheEntryBeforeItRevokesAny asserts that
// a command stopped during the revokes leaves, on the entry that stays, a
// record of the login token it had not revoked yet, for each kind of entry.
func TestDeleteProfileRecordsEveryTokenOnTheEntryBeforeItRevokesAny(t *testing.T) {
	for _, kind := range removalKinds {
		t.Run(kind.name, func(t *testing.T) {
			r := newDeleteProfileDirFor(t, kind.entry)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.during(cancel)
			_, err := r.command().Execute(ctx, cmdtest.Input{Pos: []string{kind.entry}}, ui.Discard())
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeInterrupted, ce.Code)
			s, present := r.profile(t)
			require.True(t, present, "the entry stays until the command runs again")
			var recorded []string
			for _, st := range s.SupersededTokens {
				recorded = append(recorded, st.Ref.Name)
			}
			assert.Contains(t, recorded, r.login.Ref.Name, "the login token is recorded on the entry")
		})
	}
}

// TestDeleteProfileOfAKubectlLoginCarriesItsOwnKeys asserts the result of the
// removal of a kubectl login and of a profile: the data has the name
// under pluginLogin or profile, never both, the default profile is cleared
// only for the profile, and the headline says which kind went.
func TestDeleteProfileOfAKubectlLoginCarriesItsOwnKeys(t *testing.T) {
	for _, tc := range []struct {
		removalKind
		key, other, headline string
		cleared              bool
	}{
		{removalKinds[0], "profile", "pluginLogin", "profile prod deleted", true},
		{removalKinds[1], "pluginLogin", "profile", "kubectl login " + pluginLoginEntry + " deleted", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDeleteProfileDirFor(t, tc.entry)
			res, err := r.run(t)
			require.NoError(t, err)
			assert.Equal(t, "DeletedProfile", res.Kind)
			data := dataOf(t, res)
			assert.Equal(t, tc.entry, data[tc.key])
			assert.NotContains(t, data, tc.other)
			assert.Equal(t, tc.cleared, data["defaultProfileCleared"])
			assert.Contains(t, data, "remainingPluginLogins")
			assert.Contains(t, data, "leftCache")
			assert.Regexp(t, "^"+tc.headline+"\n", res.Text)
			cfg, lerr := config.Load(config.FilePath(r.dir))
			require.NoError(t, lerr)
			assert.False(t, cfg.HasEntry(tc.entry))
			assert.True(t, cfg.HasEntry("dev") || tc.entry == "dev", "an unrelated profile stays")
		})
	}
}

// TestDeleteProfileRemovesAKubectlLoginThatAServerWideCacheRecordLists
// asserts the removal of a kubectl login with token reuse on and a
// server-wide cache record that lists it and another kubectl login: the
// record and the login token are deleted and the tokens revoked, the other
// kubectl login stays, and the result says it is the only one left.
func TestDeleteProfileRemovesAKubectlLoginThatAServerWideCacheRecordLists(t *testing.T) {
	r := newDeleteProfileDir(t)
	const target = config.ExecLoginPrefix + "prod"
	r.edit(t, func(cfg *config.Config) {
		cfg.TokenReuse = true
		cfg.DefaultProfile = ""
		for _, name := range []string{"prod", "dev"} {
			s := cfg.Entry(name)
			s.Provenance = clierr.ProvenanceExecLogin
			cfg.DeleteEntry(name)
			cmdtest.SetEntry(cfg, config.ExecLoginPrefix+name, s)
		}
	})
	store := config.NewFileStore(r.dir)
	require.NoError(t, store.DeleteToken(config.ServerRef{Name: "prod", URL: r.url}))
	require.NoError(t, store.SetToken(config.ServerRef{Name: target, URL: r.url}, r.login.Token))
	cfg, err := config.Load(config.FilePath(r.dir))
	require.NoError(t, err)
	wide := config.CacheBindingForServer(config.CanonicalDir(r.dir), cfg, r.url, false).WithCreatedToken(r.cache.Ref, r.cache.UserID)
	_, _, err = store.DeleteCachedCredsIfUnchanged(map[string]string{"prod-c-1": r.cache.Token})
	require.NoError(t, err)
	require.NoError(t, store.SetCachedCred("wide", r.cache.Token, time.Now().Add(time.Hour), "kube", config.CanonicalServerIdentity(r.url), "c-1", wide))

	res, err := r.command().Execute(t.Context(), cmdtest.Input{Pos: []string{target}}, ui.Discard())
	require.NoError(t, err)
	data := res.Data.(map[string]any)
	assert.Equal(t, []string{"wide"}, data["deletedCache"])
	assert.Len(t, data["revoked"], 2)
	creds, lerr := store.ListCachedCreds()
	require.NoError(t, lerr)
	assert.Empty(t, creds, "the server-wide record is deleted")
	after, err := config.Load(config.FilePath(r.dir))
	require.NoError(t, err)
	assert.False(t, after.HasEntry(target))
	assert.True(t, after.HasEntry(config.ExecLoginPrefix+"dev"), "the other kubectl login stays")
	assert.Equal(t, []remainingPluginLogin{{Name: config.ExecLoginPrefix + "dev", UserID: new(r.login.UserID)}}, data["remainingPluginLogins"])
}

// TestAServerThatIsGoneNeverBlocksARemoval asserts, for each kind of entry
// and each way the server can fail (it refuses the connection, responds with
// 500, its certificate fails verification, or the entry's URL cannot be
// used), that the command exits 0, removes the entry, and lists every token it
// recorded, the superseded one included, as not revoked with retry manual and
// its recovery.
func TestAServerThatIsGoneNeverBlocksARemoval(t *testing.T) {
	type fixture func(t *testing.T, entry string) *deleteProfileDir
	for _, kind := range removalKinds {
		for _, tc := range []struct {
			name  string
			setup fixture
			// cached is false when the cache record is at another server than the
			// entry's; the command does not touch it.
			cached bool
		}{
			{"the connection is refused", func(t *testing.T, entry string) *deleteProfileDir {
				t.Helper()
				r := newDeleteProfileDirFor(t, entry)
				r.srv.Close()
				return r
			}, true},
			{"the server responds with 500", func(t *testing.T, entry string) *deleteProfileDir {
				t.Helper()
				r := newDeleteProfileDirFor(t, entry)
				r.createOld(t)
				r.deleteStatus.Store(500)
				return r
			}, true},
			{"the certificate fails verification", func(t *testing.T, entry string) *deleteProfileDir {
				t.Helper()
				return newTLSDeleteProfileDirFor(t, entry, false)
			}, true},
			{"the URL cannot be used", func(t *testing.T, entry string) *deleteProfileDir {
				t.Helper()
				r := newDeleteProfileDirFor(t, entry)
				r.edit(t, func(cfg *config.Config) {
					s := cfg.Entry(entry)
					s.URL = "https://user:secret@r.example"
					cmdtest.SetEntry(cfg, entry, s)
				})
				return r
			}, false},
		} {
			t.Run(kind.name+": "+tc.name, func(t *testing.T) {
				r := tc.setup(t, kind.entry)
				old := clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-old", UID: "uid-token-old"}
				if r.old.Ref != nil {
					old = *r.old.Ref
				}
				r.edit(t, func(cfg *config.Config) {
					s := cfg.Entry(kind.entry)
					s.SupersededTokens = append(s.SupersededTokens, config.SupersededToken{Ref: old, UserID: r.login.UserID,
						SupersededAt: "2026-09-01T00:00:00Z", Server: config.CanonicalServerIdentity(s.URL)})
					cmdtest.SetEntry(cfg, kind.entry, s)
				})
				recorded := []string{r.login.Ref.Name, old.Name}
				if tc.cached {
					recorded = append(recorded, r.cache.Ref.Name)
				}
				res, err := r.run(t)
				require.NoError(t, err, "a server that is gone is not a failure")
				_, present := r.profile(t)
				assert.False(t, present, "the entry is removed")
				data := res.Data.(map[string]any)
				notRevoked := data["notRevoked"].([]token.NotRevokedToken)
				assert.Empty(t, data["revoked"])
				assert.ElementsMatch(t, recorded, tokenNames(nil, notRevoked))
				store := config.NewFileStore(r.dir)
				_, terr := store.GetToken(config.ServerRef{Name: kind.entry, URL: r.url})
				require.ErrorIs(t, terr, config.ErrNoToken, "the stored login is deleted")
				creds, lerr := store.ListCachedCreds()
				require.NoError(t, lerr)
				if tc.cached {
					assert.Empty(t, creds, "the cache records are deleted")
				}
				for _, n := range notRevoked {
					assert.Equal(t, "manual", n.Retry, n.Ref.Name)
					assert.NotEmpty(t, n.Recovery, n.Ref.Name)
					assert.Empty(t, n.Entry, "the entry the token was recorded on is gone")
				}
			})
		}
	}
}

// TestAnInterruptedRemovalGivesNoRemedyWithTheNameOfTheEntryItIsRemoving
// asserts, for each of the two places a removal can stop with the entry still in
// config.yaml (right after the local delete, and before every token is
// revoked), with a certificate failure on the tokens recorded on a kubectl
// login or a profile, that every token not revoked has retry manual and that
// no error text and no recovery command has the name of the entry: running
// the command again, as the message says, removes it, and no later login of
// it can revoke the token.
func TestAnInterruptedRemovalGivesNoRemedyWithTheNameOfTheEntryItIsRemoving(t *testing.T) {
	stops := map[string]func(t *testing.T, r *deleteProfileDir) (*clierr.Error, bool){
		"after the local delete": func(t *testing.T, r *deleteProfileDir) (*clierr.Error, bool) {
			t.Helper()
			cmd := r.command()
			cmd.delete = func(_ context.Context, dir string, ref config.ServerRef, _ string) ([]string, []string, error) {
				require.NoError(t, config.NewFileStore(dir).DeleteToken(ref))
				return []string{"file"}, nil, fmt.Errorf("cache lock: %w", context.Canceled)
			}
			_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{r.entry}}, ui.Discard())
			ce, ok := errors.AsType[*clierr.Error](err)
			return ce, ok
		},
		"before every token is revoked": func(t *testing.T, r *deleteProfileDir) (*clierr.Error, bool) {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			r.during(cancel)
			_, err := r.command().Execute(ctx, cmdtest.Input{Pos: []string{r.entry}}, ui.Discard())
			ce, ok := errors.AsType[*clierr.Error](err)
			return ce, ok
		},
	}
	for _, kind := range removalKinds {
		for stop, run := range stops {
			t.Run(kind.name+" "+stop, func(t *testing.T) {
				r := newTLSDeleteProfileDirFor(t, kind.entry, false)
				ce, ok := run(t, r)
				require.True(t, ok)
				assert.Equal(t, clierr.CodeInterrupted, ce.Code)
				_, present := r.profile(t)
				assert.True(t, present, "the entry stays")
				details := decodeDeletionDetails(t, ce.Details)
				require.NotEmpty(t, details.NotRevoked)
				for _, n := range details.NotRevoked {
					assert.Equal(t, "manual", n.Retry, n.Ref.Name)
					assert.Empty(t, n.Entry)
					assert.NotContains(t, clierr.ExpandRemedies(n.Error, ""), kind.entry)
					for _, rec := range n.Recovery {
						assert.NotContains(t, clierr.ExpandRemedies(rec, ""), kind.entry)
					}
				}
			})
		}
	}
}

// TestARemovalThatLeavesTheEntryServesNoCredentialCachedBeforeIt asserts that
// where the command stops with the entry still in config.yaml (the delete of
// the credentials failed, a stop after the local delete, a stop during the
// revokes, a last write that fails, and a login that landed meanwhile) a
// cache record written afterwards by a call that read its binding before the
// command is not served: the command advanced the binding id of the entry
// first. The entry is still there in each case.
func TestARemovalThatLeavesTheEntryServesNoCredentialCachedBeforeIt(t *testing.T) {
	ends := map[string]func(t *testing.T, r *deleteProfileDir) error{
		"the delete of the credentials fails": func(t *testing.T, r *deleteProfileDir) error {
			t.Helper()
			cmd := r.command()
			cmd.delete = func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
				return nil, nil, fmt.Errorf("the keychain refused")
			}
			_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{r.entry}}, ui.Discard())
			return err
		},
		"a stop after the local delete": func(t *testing.T, r *deleteProfileDir) error {
			t.Helper()
			cmd := r.command()
			cmd.delete = func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
				return nil, nil, fmt.Errorf("cache lock: %w", context.Canceled)
			}
			_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{r.entry}}, ui.Discard())
			return err
		},
		"a stop during the revokes": func(t *testing.T, r *deleteProfileDir) error {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			r.during(cancel)
			_, err := r.command().Execute(ctx, cmdtest.Input{Pos: []string{r.entry}}, ui.Discard())
			return err
		},
		"a last write that fails": func(t *testing.T, r *deleteProfileDir) error {
			t.Helper()
			var restore func()
			r.during(func() { restore = swapFile(t, config.FilePath(r.dir)) })
			_, err := r.run(t)
			require.NotNil(t, restore, "the revoke ran")
			restore()
			return err
		},
		"a login that landed meanwhile": func(t *testing.T, r *deleteProfileDir) error {
			t.Helper()
			r.during(func() {
				r.edit(t, func(cfg *config.Config) {
					s := cfg.Entry(r.entry)
					s.LoggedOutAt, s.TokenRef = "", &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-new"}
					cmdtest.SetEntry(cfg, r.entry, s)
				})
			})
			_, err := r.run(t)
			return err
		},
	}
	for _, kind := range removalKinds {
		for end, run := range ends {
			t.Run(kind.name+": "+end, func(t *testing.T) {
				r := newDeleteProfileDirFor(t, kind.entry)
				r.edit(t, func(cfg *config.Config) { cfg.TokenReuse = true })
				before, err := config.Load(config.FilePath(r.dir))
				require.NoError(t, err)
				dir := config.CanonicalDir(r.dir)
				bindings := map[string]config.CacheBinding{
					"own": config.CacheBindingFor(dir, before, kind.entry).WithCreatedToken(r.cache.Ref, r.cache.UserID),
				}
				if config.IsExecLoginEntryName(kind.entry) {
					// The list of kubectl logins a call that names none reads; a
					// profile is not in it.
					bindings["all"] = config.CacheBindingForServer(dir, before, r.url, false)
				}

				require.Error(t, run(t, r))
				_, present := r.profile(t)
				require.True(t, present, "the entry stays")
				store := config.NewFileStore(r.dir)
				for name, b := range bindings {
					key := "late-" + name
					require.NoError(t, store.SetCachedCred(key, "tok-"+name, time.Now().Add(time.Hour), "kube", config.CanonicalServerIdentity(r.url), "c-7", b))
					_, _, gerr := store.GetCachedCred(key, cmdtest.CacheAnchor(t, r.dir))
					require.ErrorIs(t, gerr, config.ErrNoToken, "the record of the %s binding is not served", name)
				}
			})
		}
	}
}

// TestASignInDuringARemovalKeepsTheEntryAndRunningTheCommandAgainRevokesItsToken
// asserts that a sign-in into a kubectl login between the writes of the
// command ends it with CONFLICT and the entry in place, and that running the
// command again, as the error says, revokes the token of that sign-in and
// removes the entry.
func TestASignInDuringARemovalKeepsTheEntryAndRunningTheCommandAgainRevokesItsToken(t *testing.T) {
	r := newDeleteProfileDirFor(t, pluginLoginEntry)
	signin, err := token.AcquireLoginCredential(t.Context(), r.srv.Client(),
		token.LoginRequest{CAFlag: "--cacert", Server: r.srv.URL, AuthProvider: "localProvider", ResponseType: "json"}, 0,
		ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true))
	require.NoError(t, err)
	r.during(func() {
		r.edit(t, func(cfg *config.Config) {
			s := cfg.Entry(pluginLoginEntry)
			s.LoggedOutAt, s.TokenRef = "", signin.Ref
			cmdtest.SetEntry(cfg, pluginLoginEntry, s)
		})
		require.NoError(t, config.NewFileStore(r.dir).SetToken(config.ServerRef{Name: pluginLoginEntry, URL: r.url}, signin.Token))
	})
	_, err = r.run(t)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	_, present := r.profile(t)
	require.True(t, present, "the entry stays")

	res, err := r.run(t)
	require.NoError(t, err)
	data := res.Data.(map[string]any)
	names := tokenNames(data["revoked"].([]token.RevokedToken), data["notRevoked"].([]token.NotRevokedToken))
	assert.Contains(t, names, signin.Ref.Name, "the second run reports the token of the sign-in")
	_, alive := r.f.TokenOwner(signin.Ref.Name)
	assert.False(t, alive, "and revokes it")
	_, present = r.profile(t)
	assert.False(t, present)
}
