package token

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/credhelper"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// helperFileWrite is one write the fake credential helper makes during a get.
type helperFileWrite struct {
	Path   string `json:"path"`
	Data   string `json:"data,omitempty"`
	Remove bool   `json:"remove,omitempty"`
}

// helperGetStep is the writes one get of the fake helper makes before it
// answers; a step that repeats is made by every get from then on.
type helperGetStep struct {
	Repeat bool              `json:"repeat"`
	Writes []helperFileWrite `json:"writes"`
}

// helperStampFixture is the plugin fixture with config.yaml declaring the fake
// credential helper and holding the profile prod at the fixture's server,
// whose login, made at the facade, the helper has.
type helperStampFixture struct {
	*pluginFixture
	log   *bearerLog
	login string
}

func newHelperStampFixture(t *testing.T) *helperStampFixture {
	t.Helper()
	useTokenFakeHelper(t, "ok")
	t.Setenv("FAKEHELPER_ON_GET", "")
	var log bearerLog
	x := &helperStampFixture{pluginFixture: newPluginFixture(t, false, testrancher.Options{RequestHook: log.hook}), log: &log}
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	cfg.CredentialStore = "exec:fake"
	setEntry(cfg, "prod", config.Server{URL: x.url, Provenance: clierr.ProvenanceDerived, User: config.UserByID("user-e2e"), CacheBindingID: "0123456789abcdef0123456789abcdef"})
	require.NoError(t, cfg.Write())
	x.login = x.signIn(t)
	st, _, err := config.OpenResolvedStore("exec:fake", x.dir)
	require.NoError(t, err)
	require.NoError(t, st.SetToken(config.ServerRef{Name: "prod", URL: x.url}, x.login))
	return x
}

// signIn makes a login at the facade and returns its token.
func (x *helperStampFixture) signIn(t *testing.T) string {
	t.Helper()
	cred, err := AcquireLoginCredential(t.Context(), x.srv.Client(),
		LoginRequest{CAFlag: "--cacert", Server: x.url, AuthProvider: "localProvider", ResponseType: "json"}, 0, localPrompter())
	require.NoError(t, err)
	return cred.Token
}

// steps makes the fake helper's gets make the steps, in order.
func (x *helperStampFixture) steps(t *testing.T, steps ...helperGetStep) {
	t.Helper()
	b, err := json.Marshal(steps)
	require.NoError(t, err)
	p := filepath.Join(t.TempDir(), "on-get.json")
	require.NoError(t, os.WriteFile(p, b, 0o600))
	t.Setenv("FAKEHELPER_ON_GET", p)
}

// stamp is a new binding stamp and its file's write.
func (x *helperStampFixture) stamp(t *testing.T) (string, helperFileWrite) {
	t.Helper()
	s := strings.Repeat("ab", 16)
	if old, _ := config.ReadBindingStamp(x.dir); old == s {
		s = strings.Repeat("cd", 16)
	}
	return s, helperFileWrite{Path: config.BindingStampPath(x.dir), Data: s + "\n"}
}

// earlierVersionLogin is the writes of an earlier version's login under
// prod's name before it stores its token: the stamp, then config.yaml without
// a version.
func (x *helperStampFixture) earlierVersionLogin(t *testing.T) []helperFileWrite {
	t.Helper()
	_, w := x.stamp(t)
	return []helperFileWrite{w, {Path: config.FilePath(x.dir),
		Data: "credentialStore: exec:fake\ncurrentServer: prod\nservers:\n  prod:\n    url: " + x.url + "\n"}}
}

// write is the writes of a write of this version: the stamp, then config.yaml
// as change makes it, carrying that stamp.
func (x *helperStampFixture) write(t *testing.T, change func(c *config.Config)) []helperFileWrite {
	t.Helper()
	stamp, w := x.stamp(t)
	other := t.TempDir()
	c, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	change(c)
	c.SetPath(config.FilePath(other))
	require.NoError(t, c.Write())
	b, err := os.ReadFile(config.FilePath(other))
	require.NoError(t, err)
	written, ok := config.ReadBindingStamp(other)
	require.True(t, ok)
	return []helperFileWrite{w, {Path: config.FilePath(x.dir), Data: strings.Replace(string(b), written, stamp, 1)}}
}

// holds is the write that makes the helper hold token for prod.
func (x *helperStampFixture) holds(t *testing.T, token string) helperFileWrite {
	t.Helper()
	u, err := credhelper.CanonicalServerURL(x.url)
	require.NoError(t, err)
	b, err := json.Marshal(map[string]any{"creds": map[string]string{u + "\nprod": token}})
	require.NoError(t, err)
	return helperFileWrite{Path: os.Getenv("FAKEHELPER_STATE"), Data: string(b)}
}

// call runs the plugin for prod at cluster c-test; withCA passes --cacert, so
// the connection is set up without reading config.yaml.
func (x *helperStampFixture) call(t *testing.T, withCA bool, p runtime.Prompter) (runtime.Result, error) {
	t.Helper()
	cfg, err := config.LoadForPlugin(x.dir, "")
	require.NoError(t, err)
	s, err := config.NewLazyStore(cfg, x.dir, true)
	require.NoError(t, err)
	in := x.input("c-test", "prod")
	if withCA {
		in.s["cacert"] = selfSignedCAPEM(t)
	}
	return x.command(s).Execute(t.Context(), in, p)
}

// TestThePluginResolvesOnceMoreWhenConfigChangesDuringAHelperRead asserts
// what the exec plugin does when config.yaml changes between its load on a
// miss and the end of its credential helper get: it drops the token before
// any request carries it and builds its config again through the one
// builder. An earlier version's file there, also when that login wrote its
// stamp before the call's load, is the bare install - its own
// sign-in with a terminal, the bare install's refusal without one - and the
// record it writes is bound to the empty config and the new stamp, and the
// next call is served from it (for a call whose connection was set up from
// prod's entry, the call stops first with the retryable refusal of a file that
// changed under it); a renewal of prod goes on with the token the
// second get returns; a login of another profile goes on with prod's token;
// a delete of prod leaves a call that names it with nothing identified,
// which signs in; a second change during the second get is the retryable
// CONFLICT through the plugin's error function. A helper that answers with a
// short-lived token takes the same paths: a renewal goes on with the second
// get's token and an earlier version's file is the bare install.
func TestThePluginResolvesOnceMoreWhenConfigChangesDuringAHelperRead(t *testing.T) {
	t.Run("an earlier version's login, with a terminal", func(t *testing.T) {
		x := newHelperStampFixture(t)
		x.steps(t, helperGetStep{Writes: x.earlierVersionLogin(t)})
		before := x.f.LoginCount()
		res, err := x.call(t, true, localPrompter())
		require.NoError(t, err)
		assert.NotEmpty(t, res.Data.(*execCredential).Status.Token)
		assert.Equal(t, before+1, x.f.LoginCount(), "the call signed in as on a bare install")
		assert.False(t, x.log.sent(x.login), "no request carries the dropped token")
		records, err := x.store.ListCachedCreds()
		require.NoError(t, err)
		require.Len(t, records, 1)
		// The record is judged with the new stamp and the empty config: the
		// next call is served from it.
		res, err = x.call(t, true, localPrompter())
		require.NoError(t, err)
		assert.NotEmpty(t, res.Data.(*execCredential).Status.Token)
		assert.Equal(t, before+1, x.f.LoginCount(), "the next call is a hit")
		assert.False(t, x.log.sent(x.login))
	})

	t.Run("an earlier version's login, without a terminal", func(t *testing.T) {
		bare := newPluginFixture(t, false, testrancher.Options{})
		require.NoError(t, os.Remove(config.FilePath(bare.dir)))
		in := bare.input("c-test", "prod")
		in.s["cacert"] = selfSignedCAPEM(t)
		_, want := bare.command(config.NewFileStore(bare.dir)).Execute(t.Context(), in, noTerminal())
		require.Error(t, want)

		x := newHelperStampFixture(t)
		x.steps(t, helperGetStep{Writes: x.earlierVersionLogin(t)})
		_, err := x.call(t, true, noTerminal())
		require.Error(t, err)
		assert.Equal(t, clierr.From(want).Code, clierr.From(err).Code, "the bare install's refusal: %v", err)
		assert.False(t, config.IsConfigChangedDuringRead(err))
		assert.False(t, x.log.sent(x.login), "no request carries the dropped token")
	})

	t.Run("an earlier version's login whose stamp came before the load", func(t *testing.T) {
		// The earlier version wrote its stamp before the call loaded
		// config.yaml and its config.yaml and token during the get: the stamp
		// read after the get is compared with the one the loaded config
		// carries, never with the stamp the call read before its load.
		x := newHelperStampFixture(t)
		earlier := x.signIn(t)
		writes := x.earlierVersionLogin(t)
		require.NoError(t, os.WriteFile(writes[0].Path, []byte(writes[0].Data), 0o600))
		x.steps(t, helperGetStep{Writes: []helperFileWrite{writes[1], x.holds(t, earlier)}})
		before := x.f.LoginCount()
		_, err := x.call(t, true, localPrompter())
		require.NoError(t, err)
		assert.Equal(t, before+1, x.f.LoginCount(), "the call signed in as on a bare install")
		assert.False(t, x.log.sent(earlier), "no request carries the earlier version's token")
		assert.False(t, x.log.sent(x.login), "no request carries prod's token")
	})

	t.Run("an earlier version's login, for a connection set up from prod", func(t *testing.T) {
		// Without --cacert the connection was set up from prod's entry, and
		// the second resolution identifies no entry: the call stops with the
		// retryable refusal of a config.yaml that changed under it, before
		// any request, and the call run again takes the bare install's path.
		x := newHelperStampFixture(t)
		x.steps(t, helperGetStep{Writes: x.earlierVersionLogin(t)})
		before := x.f.LoginCount()
		_, err := x.call(t, false, localPrompter())
		require.Error(t, err)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeConflict, ce.Code)
		assert.True(t, ce.Retryable)
		assert.Equal(t, before, x.f.LoginCount())
		assert.False(t, x.log.sent(x.login), "no request carries the dropped token")
		_, err = x.call(t, false, localPrompter())
		require.NoError(t, err)
		assert.Equal(t, before+1, x.f.LoginCount(), "run again, the call signs in as on a bare install")
		assert.False(t, x.log.sent(x.login))
	})

	t.Run("a renewal of prod", func(t *testing.T) {
		x := newHelperStampFixture(t)
		renewed := x.signIn(t)
		x.steps(t,
			helperGetStep{Writes: x.write(t, func(c *config.Config) {
				s := c.Entry("prod")
				s.CacheBindingID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				setEntry(c, "prod", s)
			})},
			helperGetStep{Writes: []helperFileWrite{x.holds(t, renewed)}})
		before := x.f.LoginCount()
		res, err := x.call(t, false, localPrompter())
		require.NoError(t, err)
		assert.NotEmpty(t, res.Data.(*execCredential).Status.Token)
		assert.Equal(t, before, x.f.LoginCount(), "no sign-in")
		assert.True(t, x.log.sent(renewed), "the renewed token made the cluster token")
		assert.False(t, x.log.sent(x.login), "the token of the first get is never sent")
	})

	t.Run("a login of another profile", func(t *testing.T) {
		x := newHelperStampFixture(t)
		x.steps(t, helperGetStep{Writes: x.write(t, func(c *config.Config) {
			setEntry(c, "qa", config.Server{URL: "https://qa.example.com"})
		})})
		before := x.f.LoginCount()
		_, err := x.call(t, false, localPrompter())
		require.NoError(t, err)
		assert.Equal(t, before, x.f.LoginCount(), "no sign-in")
		assert.True(t, x.log.sent(x.login), "prod's token made the cluster token")
	})

	t.Run("a delete of prod", func(t *testing.T) {
		x := newHelperStampFixture(t)
		x.steps(t, helperGetStep{Writes: x.write(t, func(c *config.Config) { delete(c.Profiles, "prod") })})
		before := x.f.LoginCount()
		_, err := x.call(t, true, localPrompter())
		require.NoError(t, err)
		assert.Equal(t, before+1, x.f.LoginCount(), "a --name that identifies nothing signs in")
		assert.False(t, x.log.sent(x.login), "no request carries the dropped token")
	})

	t.Run("a second change during the second get", func(t *testing.T) {
		x := newHelperStampFixture(t)
		x.steps(t,
			helperGetStep{Writes: []helperFileWrite{{Path: config.BindingStampPath(x.dir), Data: strings.Repeat("ab", 16) + "\n"}}},
			helperGetStep{Writes: []helperFileWrite{{Path: config.BindingStampPath(x.dir), Data: strings.Repeat("cd", 16) + "\n"}}})
		before := x.f.LoginCount()
		_, err := x.call(t, false, localPrompter())
		require.Error(t, err)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeConflict, ce.Code)
		assert.True(t, ce.Retryable)
		assert.True(t, config.IsConfigChangedDuringRead(err))
		assert.Equal(t, before, x.f.LoginCount(), "no sign-in")
		assert.False(t, x.log.sent(x.login), "no request carries the token")
	})

	t.Run("a renewal of prod, with short-lived tokens", func(t *testing.T) {
		x := newHelperStampFixture(t)
		shortLivedAnswers(t)
		renewed := x.signIn(t)
		x.steps(t,
			helperGetStep{Writes: x.write(t, func(c *config.Config) {
				s := c.Entry("prod")
				s.CacheBindingID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				setEntry(c, "prod", s)
			})},
			helperGetStep{Writes: []helperFileWrite{x.holds(t, renewed)}})
		before := x.f.LoginCount()
		_, err := x.call(t, false, localPrompter())
		require.NoError(t, err)
		assert.Equal(t, before, x.f.LoginCount(), "no sign-in")
		assert.True(t, x.log.sent(renewed), "the renewed token made the cluster token")
		assert.False(t, x.log.sent(x.login), "the short-lived token of the first get is never sent")
	})

	t.Run("an earlier version's login, with short-lived tokens", func(t *testing.T) {
		x := newHelperStampFixture(t)
		shortLivedAnswers(t)
		x.steps(t, helperGetStep{Writes: x.earlierVersionLogin(t)})
		before := x.f.LoginCount()
		_, err := x.call(t, true, localPrompter())
		require.NoError(t, err)
		assert.Equal(t, before+1, x.f.LoginCount(), "the call signed in as on a bare install")
		assert.False(t, x.log.sent(x.login), "no request carries the dropped short-lived token")
	})
}

// shortLivedAnswers makes the fake helper answer every get from its state
// with an expiresAt an hour ahead, as a helper that issues short-lived tokens
// does.
func shortLivedAnswers(t *testing.T) {
	t.Helper()
	t.Setenv("FAKEHELPER_STATE_EXPIRESAT", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
}

// TestThePluginRefusesAHelperTokenWhileTheStampFileDisagreesWithConfig
// asserts that while the binding stamp file and config.yaml disagree with
// nothing moving - a config write that failed between the two, a stamp file
// that is damaged or removed, a config.yaml with no bindingStamp - the plugin
// drops the helper's token on every call with its own refusal, not
// retryable, naming the login of the profile as the remedy, makes no request
// with the token and signs in nowhere; once a login rewrites both files, a
// call goes on with the helper's token.
func TestThePluginRefusesAHelperTokenWhileTheStampFileDisagreesWithConfig(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state func(t *testing.T, x *helperStampFixture)
	}{
		{"a config write that failed after its stamp write", func(t *testing.T, x *helperStampFixture) {
			t.Helper()
			require.NoError(t, os.WriteFile(config.BindingStampPath(x.dir), []byte(strings.Repeat("ab", 16)+"\n"), 0o600))
		}},
		{"a damaged stamp file", func(t *testing.T, x *helperStampFixture) {
			t.Helper()
			require.NoError(t, os.WriteFile(config.BindingStampPath(x.dir), []byte("not a stamp\n"), 0o600))
		}},
		{"an absent stamp file", func(t *testing.T, x *helperStampFixture) {
			t.Helper()
			require.NoError(t, os.Remove(config.BindingStampPath(x.dir)))
		}},
		{"a config.yaml with no bindingStamp", func(t *testing.T, x *helperStampFixture) {
			t.Helper()
			b := readFile(t, config.FilePath(x.dir))
			var kept []string
			for line := range strings.SplitSeq(string(b), "\n") {
				if !strings.HasPrefix(line, "bindingStamp:") {
					kept = append(kept, line)
				}
			}
			require.Less(t, len(kept), len(strings.Split(string(b), "\n")), "config.yaml had a bindingStamp")
			require.NoError(t, os.WriteFile(config.FilePath(x.dir), []byte(strings.Join(kept, "\n")), 0o600))
		}},
	} {
		for _, withCA := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, --cacert %v", tc.name, withCA), func(t *testing.T) {
				x := newHelperStampFixture(t)
				tc.state(t, x)
				before := x.f.LoginCount()
				for range 2 {
					_, err := x.call(t, withCA, noTerminal())
					require.Error(t, err)
					ce, ok := errors.AsType[*clierr.Error](err)
					require.True(t, ok, "%v", err)
					assert.Equal(t, clierr.CodeConflict, ce.Code)
					assert.False(t, ce.Retryable, "running the call again gives the same refusal")
					require.ErrorIs(t, err, config.ErrBindingStampMismatch)
					assert.Contains(t, clierr.ExpandRemedies(ce.Message, ""), "rancher auth login 'prod'")
					assert.Equal(t, before, x.f.LoginCount(), "no sign-in")
					assert.False(t, x.log.sent(x.login), "no request carries the helper's token")
				}

				// A login of the profile writes config.yaml and the stamp file.
				cfg, err := config.Load(config.FilePath(x.dir))
				require.NoError(t, err)
				s := cfg.Entry("prod")
				s.CacheBindingID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
				setEntry(cfg, "prod", s)
				require.NoError(t, cfg.Write())
				_, err = x.call(t, withCA, noTerminal())
				require.NoError(t, err)
				assert.True(t, x.log.sent(x.login), "the helper's token made the cluster token")
			})
		}
	}
}
