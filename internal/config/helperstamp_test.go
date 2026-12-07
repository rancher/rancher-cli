package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/credhelper"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/yamlwrite"
)

// helperProfileToken is the token the fake helper holds for profile prod.
const helperProfileToken = "prod-id:prod-secret"

// helperDirectory is a directory whose version 2 config.yaml, written by
// Config.Write with its binding stamp, declares the fake credential helper and
// holds the default profile prod, whose token the helper has, and qa. It returns the
// directory and a load of its config.
func helperDirectory(t *testing.T) (string, *Config) {
	t.Helper()
	useFakeHelper(t, "ok")
	t.Setenv(EnvCredentialStore, "")
	t.Setenv("FAKEHELPER_ON_GET", "")
	dir := t.TempDir()
	c := &Config{CredentialStore: "exec:fake", DefaultProfile: "prod", Profiles: map[string]Server{}}
	c.SetEntry("prod", Server{URL: execRef().URL, CacheBindingID: "0123456789abcdef0123456789abcdef"})
	c.SetEntry("qa", Server{URL: "https://qa.example.com", CacheBindingID: "fedcba9876543210fedcba9876543210"})
	c.SetPath(FilePath(dir))
	require.NoError(t, c.Write())
	require.NoError(t, newExecStore("fake", dir, nil).SetToken(execRef(), helperProfileToken))
	cfg, err := Load(FilePath(dir))
	require.NoError(t, err)
	require.NotEmpty(t, cfg.BindingStamp)
	return dir, cfg
}

// stampedDir is a directory with no entries whose config.yaml carries the
// binding stamp its stamp file holds: a credential helper's get there is
// judged by an unchanged stamp.
func stampedDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	stamp := newStampText(t)
	require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte(stamp), 0o600))
	writeRawConfig(t, dir, "version: 2\nbindingStamp: "+stamp)
	return dir
}

// helperWrite is one write the fake helper makes during a get: data as the
// file's content, or its removal.
type helperWrite struct {
	Path   string `json:"path"`
	Data   string `json:"data,omitempty"`
	Remove bool   `json:"remove,omitempty"`
}

// helperStep is the writes one get of the fake helper makes before it
// answers; a step that repeats is made by every get from then on.
type helperStep struct {
	Repeat bool          `json:"repeat"`
	Writes []helperWrite `json:"writes"`
}

// stepsOnGet makes the fake helper's gets, in order, make the steps, as
// another process writing the directory while this one waits for the helper.
func stepsOnGet(t *testing.T, steps ...helperStep) {
	t.Helper()
	b, err := json.Marshal(steps)
	require.NoError(t, err)
	p := filepath.Join(t.TempDir(), "on-get.json")
	require.NoError(t, os.WriteFile(p, b, 0o600))
	t.Setenv("FAKEHELPER_ON_GET", p)
}

// writesOnGet makes the fake helper's next get - every get, with repeat - make
// writes before it answers.
func writesOnGet(t *testing.T, repeat bool, writes ...helperWrite) {
	t.Helper()
	stepsOnGet(t, helperStep{Repeat: repeat, Writes: writes})
}

// newStampText is a binding stamp no write made yet, as the stamp file holds
// it.
func newStampText(t *testing.T) string {
	t.Helper()
	s, err := newBindingStamp()
	require.NoError(t, err)
	return s + "\n"
}

// earlierVersionLogin is the writes an earlier version's login under the
// profile's name makes before it stores its token in the helper: a new
// binding stamp, then config.yaml without a version.
func earlierVersionLogin(t *testing.T, dir string) []helperWrite {
	t.Helper()
	return []helperWrite{
		{Path: BindingStampPath(dir), Data: newStampText(t)},
		{Path: FilePath(dir), Data: "credentialStore: exec:fake\ncurrentServer: prod\nservers:\n  prod:\n    url: " + execRef().URL + "\n"},
	}
}

// configWrite is the writes a write of this version of config.yaml makes: a
// new binding stamp, then the file change makes of cfg, with that stamp.
func configWrite(t *testing.T, dir string, cfg *Config, change func(c *Config)) []helperWrite {
	t.Helper()
	stamp := newStampText(t)
	c, err := Load(FilePath(dir))
	require.NoError(t, err)
	change(c)
	c.BindingStamp = stamp[:len(stamp)-1]
	c.Version = ConfigVersion
	b, err := yamlwrite.Marshal(c)
	require.NoError(t, err)
	return []helperWrite{{Path: BindingStampPath(dir), Data: stamp}, {Path: FilePath(dir), Data: string(b)}}
}

// TestEveryHelperStoreConstructorJudgesAGetByTheBindingStamp asserts, for
// each constructor of a credential helper store that can lead to a get, that
// the token a get returns is used only when the binding stamp read after the
// get is the one the config the store was opened with carries: a write by an
// earlier version's login during the get, a damaged stamp file and an absent
// one each refuse the token with the retryable CONFLICT the caller resolves
// once more; an unchanged directory and a write this process made before the
// get (Config.Write keeps the loaded config's stamp current) return it. Each
// get reads the stamp once.
func TestEveryHelperStoreConstructorJudgesAGetByTheBindingStamp(t *testing.T) {
	constructors := []struct {
		name string
		open func(t *testing.T, dir string, cfg *Config) CredStore
		// ownWrite says whether a write through cfg is this store's
		// process's own: OpenStore loads a config of its own.
		ownWrite bool
	}{
		{"NewLazyStore", func(t *testing.T, dir string, cfg *Config) CredStore {
			t.Helper()
			s, err := NewLazyStore(cfg, dir, false)
			require.NoError(t, err)
			return s
		}, true},
		{"OpenStoreFor", func(t *testing.T, dir string, cfg *Config) CredStore {
			t.Helper()
			s, err := OpenStoreFor(cfg, dir)
			require.NoError(t, err)
			return s
		}, true},
		{"OpenDeclaredStore", func(t *testing.T, dir string, cfg *Config) CredStore {
			t.Helper()
			s, err := OpenDeclaredStore(cfg, dir)
			require.NoError(t, err)
			return s
		}, true},
		{"OpenStore", func(t *testing.T, dir string, _ *Config) CredStore {
			t.Helper()
			s, err := OpenStore("exec:fake", dir)
			require.NoError(t, err)
			return s
		}, false},
	}
	cases := []struct {
		name   string
		writes func(t *testing.T, dir string) []helperWrite
		before func(t *testing.T, cfg *Config)
		used   bool
	}{
		{"an unchanged directory", nil, nil, true},
		{"an earlier version's login during the get", earlierVersionLogin, nil, false},
		{"a damaged stamp file", func(t *testing.T, dir string) []helperWrite {
			t.Helper()
			return []helperWrite{{Path: BindingStampPath(dir), Data: "not a stamp\n"}}
		}, nil, false},
		{"an absent stamp file", func(t *testing.T, dir string) []helperWrite {
			t.Helper()
			return []helperWrite{{Path: BindingStampPath(dir), Remove: true}}
		}, nil, false},
		{"a write of this process before the get", nil, func(t *testing.T, cfg *Config) {
			t.Helper()
			cfg.SetEntry("staging", Server{URL: "https://staging.example.com"})
			require.NoError(t, cfg.Write())
		}, true},
	}
	for _, c := range constructors {
		for _, tc := range cases {
			if tc.before != nil && !c.ownWrite {
				continue
			}
			t.Run(c.name+", "+tc.name, func(t *testing.T) {
				dir, cfg := helperDirectory(t)
				if tc.writes != nil {
					writesOnGet(t, false, tc.writes(t, dir)...)
				}
				st := c.open(t, dir, cfg)
				if tc.before != nil {
					tc.before(t, cfg)
				}
				var ops []string
				restore := SetIdentityObserverForTest(func(op string) { ops = append(ops, op) })
				tok, err := st.GetToken(execRef())
				restore()
				assert.Equal(t, 1, countOf(ops, "stampread"), "one stamp read follows the get")
				if tc.used {
					require.NoError(t, err)
					assert.Equal(t, helperProfileToken, tok)
					return
				}
				assert.Empty(t, tok, "the token is dropped")
				require.True(t, IsConfigChangedDuringRead(err), "%v", err)
				ce, ok := errorsAsClierr(err)
				require.True(t, ok)
				assert.Equal(t, clierr.CodeConflict, ce.Code)
				assert.True(t, ce.Retryable)
			})
		}
	}
}

// TestTheStoreChangeReadsAnOldHelperCopyOnlyWhileTheStampHolds asserts the
// one direct get of a credential helper outside the constructors: the store
// change's read of the old copy, judged against the config the change was
// planned from. A token read after the stamp moved is left where it is, with
// the notice, and no delete step is recorded for it.
func TestTheStoreChangeReadsAnOldHelperCopyOnlyWhileTheStampHolds(t *testing.T) {
	dir, cfg := helperDirectory(t)
	old, notice, err := oldCopyOf(dir, cfg, "prod", execRef().URL, "exec:fake")
	require.NoError(t, err)
	assert.Empty(t, notice)
	assert.Equal(t, helperProfileToken, old.token)

	writesOnGet(t, false, earlierVersionLogin(t, dir)...)
	old, notice, err = oldCopyOf(dir, cfg, "prod", execRef().URL, "exec:fake")
	require.NoError(t, err)
	assert.True(t, old.unread)
	assert.Empty(t, old.token)
	assert.Contains(t, notice, "could not be read and was left where it is")
}

// TestAHelperReadIsJudgedByTheConfigItsCallerResolvedFrom asserts that a
// read through GetTokenFor compares the stamp with the config the caller
// passes, not the one the store was opened with: a store opened before a
// write of this version still returns the token to a caller that loaded the
// file after it, and refuses it to one that resolved the read from the load
// before the write.
func TestAHelperReadIsJudgedByTheConfigItsCallerResolvedFrom(t *testing.T) {
	dir, before := helperDirectory(t)
	st, err := NewLazyStore(before, dir, false)
	require.NoError(t, err)
	other, err := Load(FilePath(dir))
	require.NoError(t, err)
	other.SetEntry("staging", Server{URL: "https://staging.example.com"})
	require.NoError(t, other.Write())
	after, err := Load(FilePath(dir))
	require.NoError(t, err)

	tok, err := GetTokenFor(st, after, execRef())
	require.NoError(t, err)
	assert.Equal(t, helperProfileToken, tok)

	_, err = GetTokenFor(st, before, execRef())
	assert.True(t, IsConfigChangedDuringRead(err), "%v", err)
	_, err = st.GetToken(execRef())
	assert.True(t, IsConfigChangedDuringRead(err), "a plain read is judged against the config the store was opened with: %v", err)
}

// TestEffectiveResolvesOnceMoreWhenConfigChangesDuringAHelperRead asserts
// what a command's resolution does when config.yaml changed while the
// credential helper was read: it drops the token and loads config.yaml
// again; a file an earlier version wrote is refused with CONFIG_VERSION, also
// when that login wrote its binding stamp before the load and its config.yaml
// after it (the stamp read after the get is compared with the one the loaded
// config carries, never with the stamp the directory held at the load), and
// a file of this version is resolved once more - another profile written
// beside it, or the same profile renewed, goes on with the credential the
// second read returns; a profile that is gone is not found with the
// profiles as candidates; a second change during the second read is the
// retryable CONFLICT, after one more load. A damaged stamp that stays damaged
// and an absent stamp that stays absent are the refusal of a stamp file that
// does not match config.yaml, not retryable, with the login of the profile as
// its remedy, after one more load each. A write of this process before the
// read does not reload.
func TestEffectiveResolvesOnceMoreWhenConfigChangesDuringAHelperRead(t *testing.T) {
	const renewed = "prod-id:renewed-secret"
	rows := []struct {
		name    string
		repeat  bool
		writes  func(t *testing.T, dir string, cfg *Config) []helperWrite
		profile string
		// code is the refusal's code, "" for a run that goes on; token is the
		// credential it goes on with.
		// second is the writes of the second get: the renewal's token lands
		// in the helper only after the first get answered.
		second func(t *testing.T, dir string) []helperWrite
		// stampBeforeLoad writes the first of the writes, the earlier
		// version's binding stamp, before config.yaml is loaded, and the rest
		// during the get: the load reads the file as it was before that
		// login's config write.
		stampBeforeLoad bool
		code            string
		token           string
		loads           int
		retryable       bool
		// mismatch is the refusal of a stamp file that does not match
		// config.yaml.
		mismatch bool
		// shortLived makes the helper answer with an expiresAt an hour ahead.
		shortLived bool
	}{
		{name: "an earlier version's login", writes: func(t *testing.T, dir string, _ *Config) []helperWrite {
			t.Helper()
			return earlierVersionLogin(t, dir)
		},
			code: clierr.CodeConfigVersion, loads: 1},
		{name: "an earlier version's login whose stamp came before the load", stampBeforeLoad: true, writes: func(t *testing.T, dir string, _ *Config) []helperWrite {
			t.Helper()
			return append(earlierVersionLogin(t, dir), helperHolds(t, "earlier-id:earlier-secret")...)
		}, code: clierr.CodeConfigVersion, loads: 1},
		{name: "a newer version's file", writes: func(t *testing.T, dir string, _ *Config) []helperWrite {
			t.Helper()
			return []helperWrite{{Path: BindingStampPath(dir), Data: newStampText(t)}, {Path: FilePath(dir), Data: "version: 3\nprofiles: {}\n"}}
		}, code: clierr.CodeConfigVersion, loads: 1},
		{name: "a login of another profile", writes: func(t *testing.T, dir string, cfg *Config) []helperWrite {
			t.Helper()
			return configWrite(t, dir, cfg, func(c *Config) { c.SetEntry("staging", Server{URL: "https://staging.example.com"}) })
		}, token: helperProfileToken, loads: 1},
		{name: "a renewal of the profile", writes: func(t *testing.T, dir string, cfg *Config) []helperWrite {
			t.Helper()
			return configWrite(t, dir, cfg, func(c *Config) {
				s := c.Entry("prod")
				s.CacheBindingID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				c.SetEntry("prod", s)
			})
		}, second: func(t *testing.T, _ string) []helperWrite { t.Helper(); return helperHolds(t, renewed) }, token: renewed, loads: 1},
		{name: "a renewal of the profile, with short-lived tokens", shortLived: true, writes: func(t *testing.T, dir string, cfg *Config) []helperWrite {
			t.Helper()
			return configWrite(t, dir, cfg, func(c *Config) {
				s := c.Entry("prod")
				s.CacheBindingID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				c.SetEntry("prod", s)
			})
		}, second: func(t *testing.T, _ string) []helperWrite { t.Helper(); return helperHolds(t, renewed) }, token: renewed, loads: 1},
		{name: "an earlier version's login, with a short-lived token", shortLived: true, writes: func(t *testing.T, dir string, _ *Config) []helperWrite {
			t.Helper()
			return earlierVersionLogin(t, dir)
		}, code: clierr.CodeConfigVersion, loads: 1},
		{name: "a delete of the profile", profile: "prod", writes: func(t *testing.T, dir string, cfg *Config) []helperWrite {
			t.Helper()
			return configWrite(t, dir, cfg, func(c *Config) { delete(c.Profiles, "prod"); c.DefaultProfile = "" })
		}, code: clierr.CodeNotFound, loads: 1},
		{name: "a second change during the second read", writes: func(t *testing.T, dir string, _ *Config) []helperWrite {
			t.Helper()
			return []helperWrite{{Path: BindingStampPath(dir), Data: newStampText(t)}}
		}, second: func(t *testing.T, dir string) []helperWrite {
			t.Helper()
			return []helperWrite{{Path: BindingStampPath(dir), Data: newStampText(t)}}
		}, code: clierr.CodeConflict, retryable: true, loads: 1},
		{name: "a damaged stamp that stays damaged", repeat: true, writes: func(t *testing.T, dir string, _ *Config) []helperWrite {
			t.Helper()
			return []helperWrite{{Path: BindingStampPath(dir), Data: "not a stamp\n"}}
		}, code: clierr.CodeConflict, mismatch: true, loads: 1},
		{name: "an absent stamp that stays absent", repeat: true, writes: func(t *testing.T, dir string, _ *Config) []helperWrite {
			t.Helper()
			return []helperWrite{{Path: BindingStampPath(dir), Remove: true}}
		}, code: clierr.CodeConflict, mismatch: true, loads: 1},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			dir, cfg := helperDirectory(t)
			if tc.shortLived {
				t.Setenv("FAKEHELPER_STATE_EXPIRESAT", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			}
			if tc.stampBeforeLoad {
				writes := tc.writes(t, dir, cfg)
				require.NoError(t, os.WriteFile(writes[0].Path, []byte(writes[0].Data), 0o600))
				var err error
				cfg, err = Load(FilePath(dir))
				require.NoError(t, err)
				writesOnGet(t, false, writes[1:]...)
				tc.writes = nil
			}
			// A write that repeats leaves config.yaml with the first load's
			// stamp: the stamp has moved again at the second get too.
			if tc.second != nil {
				stepsOnGet(t, helperStep{Writes: tc.writes(t, dir, cfg)}, helperStep{Writes: tc.second(t, dir)})
			} else if tc.writes != nil {
				writesOnGet(t, tc.repeat, tc.writes(t, dir, cfg)...)
			}
			store, err := NewLazyStore(cfg, dir, false)
			require.NoError(t, err)
			sel := Selection{}
			if tc.profile != "" {
				sel, _ = NewSelection(tc.profile, true)
			}
			var ops []string
			restore := SetIdentityObserverForTest(func(op string) { ops = append(ops, op) })
			eff, err := cfg.EffectiveFor(store, sel)
			restore()
			assert.Equal(t, tc.loads, countOf(ops, "configload"), "config.yaml is loaded once more")
			if tc.code == "" {
				require.NoError(t, err)
				assert.Equal(t, tc.token, eff.Token)
				assert.Equal(t, 2, countOf(ops, "stampread"), "each of the two gets is followed by a stamp read")
				return
			}
			ce, ok := errorsAsClierr(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.code, ce.Code)
			assert.Equal(t, tc.retryable, ce.Retryable)
			assert.Empty(t, eff.Token)
			assert.Equal(t, tc.mismatch, errors.Is(err, ErrBindingStampMismatch), "%v", err)
			if tc.mismatch {
				assertStampMismatch(t, ce, dir, "prod")
			}
			if tc.code == clierr.CodeNotFound {
				assert.True(t, slices.ContainsFunc(ce.Candidates, func(c clierr.Candidate) bool { return c.ID == "qa" }), "the profiles are the candidates")
			}
		})
	}

	t.Run("a write of this process before the read", func(t *testing.T) {
		dir, cfg := helperDirectory(t)
		store, err := NewLazyStore(cfg, dir, false)
		require.NoError(t, err)
		cfg.SetEntry("staging", Server{URL: "https://staging.example.com"})
		require.NoError(t, cfg.Write())
		sel, _ := NewSelection("prod", true)
		var ops []string
		restore := SetIdentityObserverForTest(func(op string) { ops = append(ops, op) })
		eff, err := cfg.EffectiveFor(store, sel)
		restore()
		require.NoError(t, err)
		assert.Equal(t, helperProfileToken, eff.Token)
		assert.Zero(t, countOf(ops, "configload"), "nothing is loaded again")
	})
}

func countOf(ops []string, op string) int {
	n := 0
	for _, o := range ops {
		if o == op {
			n++
		}
	}
	return n
}

// assertStampMismatch asserts ce is the refusal of a binding stamp file that
// does not match config.yaml: CONFLICT, not retryable, naming the stamp file
// and the login of name as its remedy and hint.
func assertStampMismatch(t *testing.T, ce *clierr.Error, dir, name string) {
	t.Helper()
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.False(t, ce.Retryable, "running the command again gives the same refusal")
	msg := clierr.ExpandRemedies(ce.Message, "")
	assert.Contains(t, msg, "the file "+BindingStampPath(dir)+" does not match config.yaml")
	assert.Contains(t, msg, "log in again to write both: rancher auth login '"+name+"'")
	assert.NotContains(t, msg, "run the command again")
	assert.NotContains(t, msg, "try again")
	assert.Equal(t, "rancher auth login '"+name+"'", clierr.ExpandRemedies(ce.Hint, ""))
}

// TestStampMismatchOfAKubectlLoginSaysWhatTheNewNameStandsFor asserts the
// refusal of a kubectl login's read, whose remedy is the login of a profile
// under a name of the caller's choice, says what <new-name> stands for and has
// no hint command, which would run with the placeholder as written.
func TestStampMismatchOfAKubectlLoginSaysWhatTheNewNameStandsFor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, ce := range []*clierr.Error{
		bindingStampMismatchError(dir, ExecLoginPrefix+"r.ex"),
		storedStampMismatchError(dir, ExecLoginPrefix+"r.ex"),
	} {
		msg := clierr.ExpandRemedies(ce.Message, "")
		assert.Contains(t, msg, "log in again to write both; <new-name> stands for a name of your choice; run: rancher auth login <new-name>")
		assert.Empty(t, ce.Hint)
	}
}

// removeBindingStampLine rewrites config.yaml without its bindingStamp line,
// as a file written by hand or copied without the stamp file.
func removeBindingStampLine(t *testing.T, dir string) {
	t.Helper()
	b, err := os.ReadFile(FilePath(dir))
	require.NoError(t, err)
	var kept []string
	for line := range strings.SplitSeq(string(b), "\n") {
		if !strings.HasPrefix(line, "bindingStamp:") {
			kept = append(kept, line)
		}
	}
	require.Less(t, len(kept), strings.Count(string(b), "\n")+1, "config.yaml had a bindingStamp")
	require.NoError(t, os.WriteFile(FilePath(dir), []byte(strings.Join(kept, "\n")), 0o600))
}

// TestAStampFileThatDisagreesWithConfigRefusesUntilALogin asserts that while
// the binding stamp file and config.yaml disagree with nothing moving - a
// config write that failed after its stamp write, a damaged stamp file, an
// absent one, a config.yaml with no bindingStamp - every resolution drops the
// helper's token after one more load, with the refusal of its own (not
// retryable, the login of the profile as its remedy), and a second run gives
// the same; once a login rewrites both files, the resolution reads the
// token.
func TestAStampFileThatDisagreesWithConfigRefusesUntilALogin(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state func(t *testing.T, dir string)
	}{
		{"a config write that failed after its stamp write", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte(newStampText(t)), 0o600))
		}},
		{"a damaged stamp file", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte("not a stamp\n"), 0o600))
		}},
		{"an absent stamp file", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Remove(BindingStampPath(dir)))
		}},
		{"a config.yaml with no bindingStamp", removeBindingStampLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := helperDirectory(t)
			tc.state(t, dir)
			sel, _ := NewSelection("prod", true)
			for range 2 {
				cfg, err := Load(FilePath(dir))
				require.NoError(t, err)
				store, err := NewLazyStore(cfg, dir, false)
				require.NoError(t, err)
				eff, err := cfg.EffectiveFor(store, sel)
				require.ErrorIs(t, err, ErrBindingStampMismatch)
				assert.Empty(t, eff.Token)
				ce, ok := errorsAsClierr(err)
				require.True(t, ok)
				assertStampMismatch(t, ce, dir, "prod")
			}

			// A login of the profile writes the stamp file and config.yaml.
			cfg, err := Load(FilePath(dir))
			require.NoError(t, err)
			s := cfg.Entry("prod")
			s.CacheBindingID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			cfg.SetEntry("prod", s)
			require.NoError(t, cfg.Write())
			cfg, err = Load(FilePath(dir))
			require.NoError(t, err)
			store, err := NewLazyStore(cfg, dir, false)
			require.NoError(t, err)
			eff, err := cfg.EffectiveFor(store, sel)
			require.NoError(t, err)
			assert.Equal(t, helperProfileToken, eff.Token)
		})
	}
}

// TestAGetWithNoBindingStampToJudgeByIsRefused asserts that a credential
// helper's token is refused when the config the read is judged against
// carries no bindingStamp: through OpenResolvedStore, whose config is empty,
// and through a store opened with a loaded config.yaml that has none.
func TestAGetWithNoBindingStampToJudgeByIsRefused(t *testing.T) {
	t.Run("OpenResolvedStore", func(t *testing.T) {
		dir, _ := helperDirectory(t)
		st, _, err := OpenResolvedStore("exec:fake", dir)
		require.NoError(t, err)
		tok, err := st.GetToken(execRef())
		assert.Empty(t, tok)
		assert.True(t, IsConfigChangedDuringRead(err), "%v", err)
	})
	t.Run("a loaded config.yaml with no bindingStamp", func(t *testing.T) {
		dir, _ := helperDirectory(t)
		removeBindingStampLine(t, dir)
		cfg, err := Load(FilePath(dir))
		require.NoError(t, err)
		require.Empty(t, cfg.BindingStamp)
		st, err := NewLazyStore(cfg, dir, false)
		require.NoError(t, err)
		tok, err := st.GetToken(execRef())
		assert.Empty(t, tok)
		assert.True(t, IsConfigChangedDuringRead(err), "%v", err)
	})
}

// helperHolds is the write that makes the fake helper hold token for prod in
// place of what it held.
func helperHolds(t *testing.T, token string) []helperWrite {
	t.Helper()
	u, err := credhelper.CanonicalServerURL(execRef().URL)
	require.NoError(t, err)
	b, err := json.Marshal(map[string]any{"creds": map[string]string{u + "\n" + execRef().Name: token}})
	require.NoError(t, err)
	return []helperWrite{{Path: os.Getenv("FAKEHELPER_STATE"), Data: string(b)}}
}

// TestTheFromHelperReadAcceptsADirectoryWithNoBindingStamp asserts the read
// of auth login --from-helper (ReadHelperCredential), with
// RANCHER_CLI_CREDENTIAL_STORE choosing the fake helper: it returns the
// helper's token in a directory with no config.yaml and no stamp file, and in
// one whose config.yaml carries no bindingStamp and has no stamp file; it
// refuses the token with the stamp mismatch when only the stamp file exists,
// when only config.yaml's bindingStamp exists, and when both exist and
// differ; it returns it when both exist and match. Another read of the
// helper in a directory with no stamp at all still refuses the token.
// Mutation: accept a config.yaml with no bindingStamp whatever the stamp file
// (the row with the stamp file alone then returns the token).
func TestTheFromHelperReadAcceptsADirectoryWithNoBindingStamp(t *testing.T) {
	setUp := func(t *testing.T) string {
		t.Helper()
		useFakeHelper(t, "ok")
		t.Setenv(EnvCredentialStore, "exec:fake")
		t.Setenv("FAKEHELPER_ON_GET", "")
		for _, w := range helperHolds(t, helperProfileToken) {
			require.NoError(t, os.WriteFile(w.Path, []byte(w.Data), 0o600))
		}
		return t.TempDir()
	}
	stamp := func(t *testing.T) string {
		t.Helper()
		s := newStampText(t)
		return s[:len(s)-1]
	}
	for _, tc := range []struct {
		name string
		// state writes the directory's files before the read.
		state    func(t *testing.T, dir string)
		accepted bool
	}{
		{"no config.yaml and no stamp file", func(*testing.T, string) {}, true},
		{"a config.yaml with no bindingStamp and no stamp file", func(t *testing.T, dir string) {
			t.Helper()
			writeRawConfig(t, dir, "version: 2\n")
		}, true},
		{"a stamp file alone", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte(newStampText(t)), 0o600))
		}, false},
		{"a stamp file and a config.yaml with no bindingStamp", func(t *testing.T, dir string) {
			t.Helper()
			writeRawConfig(t, dir, "version: 2\n")
			require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte(newStampText(t)), 0o600))
		}, false},
		{"config.yaml's bindingStamp alone", func(t *testing.T, dir string) {
			t.Helper()
			writeRawConfig(t, dir, "version: 2\nbindingStamp: "+stamp(t)+"\n")
		}, false},
		{"both, different", func(t *testing.T, dir string) {
			t.Helper()
			writeRawConfig(t, dir, "version: 2\nbindingStamp: "+stamp(t)+"\n")
			require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte(newStampText(t)), 0o600))
		}, false},
		{"both, the same", func(t *testing.T, dir string) {
			t.Helper()
			s := stamp(t)
			writeRawConfig(t, dir, "version: 2\nbindingStamp: "+s+"\n")
			require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte(s+"\n"), 0o600))
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setUp(t)
			tc.state(t, dir)
			cfg, err := Load(FilePath(dir))
			require.NoError(t, err)
			tok, err := ReadHelperCredential(cfg, dir, execRef())
			if tc.accepted {
				require.NoError(t, err)
				assert.Equal(t, helperProfileToken, tok)
				return
			}
			assert.Empty(t, tok)
			require.ErrorIs(t, err, ErrBindingStampMismatch)
		})
	}

	t.Run("another read in a directory with no stamp at all", func(t *testing.T) {
		dir := setUp(t)
		cfg, err := Load(FilePath(dir))
		require.NoError(t, err)
		store, err := NewLazyStore(cfg, dir, false)
		require.NoError(t, err)
		tok, err := store.GetToken(execRef())
		assert.Empty(t, tok)
		assert.True(t, IsConfigChangedDuringRead(err), "%v", err)
	})
}

// TestAStampPathBelowAPlainFileCountsAsAbsent asserts the check after a
// credential helper's get for a directory that lies below a plain file, the
// path Windows reads as not existing and Linux and macOS as not a directory:
// on every OS the read of auth login --from-helper accepts it with a config
// that carries no bindingStamp, and every other read refuses it.
func TestAStampPathBelowAPlainFileCountsAsAbsent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	dir := filepath.Join(file, "cfg")
	assert.True(t, bindingStampAbsent(dir))
	require.NoError(t, checkBindingStampAfterGet(dir, &Config{}, "prod", true))
	assert.True(t, IsConfigChangedDuringRead(checkBindingStampAfterGet(dir, &Config{}, "prod", false)))
}
