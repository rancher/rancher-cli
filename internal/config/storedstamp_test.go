package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// storedStampURL is the server of the profile prod in storedStampDirectory.
const storedStampURL = "https://prod.example.com"

// storedStampStores are the stores a stored credential is read from, each
// opened for the directory and the config its caller loaded: the file store,
// the keychain, the lazy store a run opens (its policy is the config's), and
// a credential helper's store.
var storedStampStores = []struct {
	name   string
	policy string
	open   func(t *testing.T, dir string, cfg *Config) CredStore
}{
	{"file", "file", func(t *testing.T, dir string, _ *Config) CredStore {
		t.Helper()
		return NewFileStore(dir)
	}},
	{"keychain", "keychain", func(t *testing.T, dir string, _ *Config) CredStore {
		t.Helper()
		s, _, err := OpenResolvedStore("keychain", dir)
		require.NoError(t, err)
		return s
	}},
	{"lazy file", "file", func(t *testing.T, dir string, cfg *Config) CredStore {
		t.Helper()
		s, err := NewLazyStore(cfg, dir, false)
		require.NoError(t, err)
		return s
	}},
	{"lazy keychain", "keychain", func(t *testing.T, dir string, cfg *Config) CredStore {
		t.Helper()
		s, err := NewLazyStore(cfg, dir, false)
		require.NoError(t, err)
		return s
	}},
	{"credential helper", "exec:fake", func(t *testing.T, dir string, cfg *Config) CredStore {
		t.Helper()
		s, err := NewLazyStore(cfg, dir, false)
		require.NoError(t, err)
		return s
	}},
}

// storedStampDirectory is a directory whose config.yaml, written by
// Config.Write with its binding stamp, declares policy and holds the default
// profile prod with the user u-alice and her token in that store. It returns
// the directory, a load of its config and a store open for it.
func storedStampDirectory(t *testing.T, policy string, open func(t *testing.T, dir string, cfg *Config) CredStore) (string, *Config, CredStore) {
	t.Helper()
	keyring.MockInit()
	useFakeHelper(t, "ok")
	t.Setenv("FAKEHELPER_ON_GET", "")
	for _, name := range []string{EnvCredentialStore, EnvURL, EnvToken, EnvProfile} {
		t.Setenv(name, "")
	}
	dir := t.TempDir()
	c := &Config{CredentialStore: policy, DefaultProfile: "prod", Profiles: map[string]Server{}}
	c.SetEntry("prod", Server{URL: storedStampURL, User: UserByID("u-alice"), Provenance: clierr.ProvenanceUserSupplied, CacheBindingID: "0123456789abcdef0123456789abcdef"})
	c.SetPath(FilePath(dir))
	require.NoError(t, c.Write())
	cfg, err := Load(FilePath(dir))
	require.NoError(t, err)
	require.NotEmpty(t, cfg.BindingStamp)
	st := open(t, dir, cfg)
	require.NoError(t, st.SetToken(ServerRef{Name: "prod", URL: storedStampURL}, "alice-id:secret"))
	return dir, cfg, st
}

// recreateProd deletes the profile prod and creates it again for the user
// u-mallory with her token, as another process does with config.yaml's own
// writer: the binding stamp moves.
func recreateProd(t *testing.T, dir string, st CredStore) {
	t.Helper()
	c, err := Load(FilePath(dir))
	require.NoError(t, err)
	delete(c.Profiles, "prod")
	require.NoError(t, c.Write())
	require.NoError(t, st.DeleteToken(ServerRef{Name: "prod", URL: storedStampURL}))
	c, err = Load(FilePath(dir))
	require.NoError(t, err)
	c.SetEntry("prod", Server{URL: storedStampURL, User: UserByID("u-mallory"), Provenance: clierr.ProvenanceUserSupplied, CacheBindingID: "fedcba9876543210fedcba9876543210"})
	require.NoError(t, c.Write())
	require.NoError(t, st.SetToken(ServerRef{Name: "prod", URL: storedStampURL}, "mallory-id:secret"))
}

// TestEveryStoreJudgesAStoredReadByTheBindingStamp asserts, for every store
// a credential is read from, that GetTokenFor uses the token only when the
// binding stamp read after the read is the one the caller's config carries:
// a token read after the profile was deleted and created again for another
// user is refused with the retryable CONFLICT the caller resolves once more,
// and so is a miss after the profile was deleted; an unchanged directory
// returns the token, and a directory with no binding stamp at all returns the
// token of the keychain or the file store.
func TestEveryStoreJudgesAStoredReadByTheBindingStamp(t *testing.T) {
	ref := ServerRef{Name: "prod", URL: storedStampURL}
	for _, s := range storedStampStores {
		t.Run(s.name+", an unchanged directory", func(t *testing.T) {
			_, cfg, st := storedStampDirectory(t, s.policy, s.open)
			tok, err := GetTokenFor(st, cfg, ref)
			require.NoError(t, err)
			assert.Equal(t, "alice-id:secret", tok)
		})
		t.Run(s.name+", the profile created again for another user", func(t *testing.T) {
			dir, cfg, st := storedStampDirectory(t, s.policy, s.open)
			recreateProd(t, dir, st)
			tok, err := GetTokenFor(st, cfg, ref)
			assert.Empty(t, tok, "the token is dropped")
			require.True(t, IsConfigChangedDuringRead(err), "%v", err)
			ce, ok := errorsAsClierr(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeConflict, ce.Code)
			assert.True(t, ce.Retryable)
		})
		t.Run(s.name+", the profile deleted", func(t *testing.T) {
			dir, cfg, st := storedStampDirectory(t, s.policy, s.open)
			c, err := Load(FilePath(dir))
			require.NoError(t, err)
			delete(c.Profiles, "prod")
			require.NoError(t, c.Write())
			require.NoError(t, st.DeleteToken(ref))
			_, err = GetTokenFor(st, cfg, ref)
			require.NotErrorIs(t, err, ErrNoToken, "a miss after the stamp moved is not a plain miss")
			assert.True(t, IsConfigChangedDuringRead(err), "%v", err)
		})
		if s.policy == "exec:fake" {
			continue
		}
		t.Run(s.name+", a directory with no binding stamp", func(t *testing.T) {
			dir, _, st := storedStampDirectory(t, s.policy, s.open)
			require.NoError(t, os.Remove(BindingStampPath(dir)))
			removeBindingStampLine(t, dir)
			cfg, err := Load(FilePath(dir))
			require.NoError(t, err)
			require.Empty(t, cfg.BindingStamp)
			tok, err := GetTokenFor(st, cfg, ref)
			require.NoError(t, err)
			assert.Equal(t, "alice-id:secret", tok)
		})
	}
}

// TestARunReadsTheStoredLoginOfTheConfigAsItIsNow asserts, for the keychain
// and the file store, what EffectiveFor does when the profile is deleted and
// created again for another user after the caller loaded config.yaml: it
// loads config.yaml again, the caller's config becomes the file as it is
// now, and the run reads the new login's token for the user that config
// records. When the stamp file and config.yaml disagree and stay so, the
// read is refused, not retryable, with the login of the profile as its
// remedy.
func TestARunReadsTheStoredLoginOfTheConfigAsItIsNow(t *testing.T) {
	for _, s := range storedStampStores[:4] {
		t.Run(s.name+", the profile created again", func(t *testing.T) {
			dir, cfg, st := storedStampDirectory(t, s.policy, s.open)
			recreateProd(t, dir, st)
			eff, err := cfg.EffectiveFor(st, Selection{})
			require.NoError(t, err)
			assert.Equal(t, "mallory-id:secret", eff.Token)
			assert.Equal(t, "prod", eff.ServerName)
			assert.Equal(t, "u-mallory", cfg.Profiles["prod"].User.ID, "the caller's config is the file as it is now")
		})
		t.Run(s.name+", a stamp file removed while config.yaml keeps its bindingStamp", func(t *testing.T) {
			dir, cfg, st := storedStampDirectory(t, s.policy, s.open)
			require.NoError(t, os.Remove(BindingStampPath(dir)))
			eff, err := cfg.EffectiveFor(st, Selection{})
			assert.Empty(t, eff.Token)
			require.ErrorIs(t, err, ErrBindingStampMismatch)
			ce, ok := errorsAsClierr(err)
			require.True(t, ok, "%v", err)
			assertStampMismatch(t, ce, dir, "prod")
		})
		t.Run(s.name+", a stamp file that disagrees with config.yaml", func(t *testing.T) {
			dir, cfg, st := storedStampDirectory(t, s.policy, s.open)
			require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte(newStampText(t)), 0o600))
			eff, err := cfg.EffectiveFor(st, Selection{})
			assert.Empty(t, eff.Token)
			require.ErrorIs(t, err, ErrBindingStampMismatch)
			ce, ok := errorsAsClierr(err)
			require.True(t, ok, "%v", err)
			assertStampMismatch(t, ce, dir, "prod")
			assert.Contains(t, clierr.ExpandRemedies(ce.Message, ""), "a stored credential is not used until they match")
		})
	}
}

// TestAStoredReadIsRefusedUntilALoginWhileTheStampFileDisagrees asserts, for
// the keychain and the file store, that while the binding stamp file and
// config.yaml disagree with nothing moving - a config write that failed
// after its stamp write, a damaged stamp file, an absent one, a config.yaml
// with no bindingStamp - every resolution drops the stored token after one
// more load, with the refusal whose remedy is the login of the profile, and
// a second run gives the same; once a login rewrites both files and stores
// its token, the resolution reads that token.
func TestAStoredReadIsRefusedUntilALoginWhileTheStampFileDisagrees(t *testing.T) {
	states := []struct {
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
	}
	for _, s := range storedStampStores[:4] {
		for _, tc := range states {
			t.Run(s.name+", "+tc.name, func(t *testing.T) {
				dir, _, _ := storedStampDirectory(t, s.policy, s.open)
				tc.state(t, dir)
				for range 2 {
					cfg, err := Load(FilePath(dir))
					require.NoError(t, err)
					eff, err := cfg.EffectiveFor(s.open(t, dir, cfg), Selection{})
					require.ErrorIs(t, err, ErrBindingStampMismatch)
					assert.Empty(t, eff.Token)
					ce, ok := errorsAsClierr(err)
					require.True(t, ok, "%v", err)
					assertStampMismatch(t, ce, dir, "prod")
				}

				// A login of the profile writes the stamp file and
				// config.yaml, then its token.
				cfg, err := Load(FilePath(dir))
				require.NoError(t, err)
				p := cfg.Entry("prod")
				p.CacheBindingID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
				cfg.SetEntry("prod", p)
				require.NoError(t, cfg.Write())
				cfg, err = Load(FilePath(dir))
				require.NoError(t, err)
				st := s.open(t, dir, cfg)
				require.NoError(t, st.SetToken(ServerRef{Name: "prod", URL: storedStampURL}, "alice-id:fresh"))
				eff, err := cfg.EffectiveFor(st, Selection{})
				require.NoError(t, err)
				assert.Equal(t, "alice-id:fresh", eff.Token)
			})
		}
	}
}

// TestCompletionUsesAFileStoreTokenOnlyWhileTheStampHolds asserts that
// completion's read of the file store (ReadFileTokenSilent) gives the token
// only while the binding stamp is the one the caller's config carries: after
// the profile was deleted and created again for another user, with a stamp
// file that disagrees with config.yaml, and for a nil config it gives none; a
// directory with no binding stamp at all gives the token.
func TestCompletionUsesAFileStoreTokenOnlyWhileTheStampHolds(t *testing.T) {
	t.Run("an unchanged directory", func(t *testing.T) {
		dir, cfg, _ := storedStampDirectory(t, "file", storedStampStores[0].open)
		assert.Equal(t, "alice-id:secret", ReadFileTokenSilent(dir, cfg, "prod"))
	})
	t.Run("the profile created again for another user", func(t *testing.T) {
		dir, cfg, st := storedStampDirectory(t, "file", storedStampStores[0].open)
		recreateProd(t, dir, st)
		assert.Empty(t, ReadFileTokenSilent(dir, cfg, "prod"), "the token of the later login is dropped")
	})
	t.Run("a stamp file that disagrees with config.yaml", func(t *testing.T) {
		dir, cfg, _ := storedStampDirectory(t, "file", storedStampStores[0].open)
		require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte(newStampText(t)), 0o600))
		assert.Empty(t, ReadFileTokenSilent(dir, cfg, "prod"))
	})
	t.Run("no config", func(t *testing.T) {
		dir, _, _ := storedStampDirectory(t, "file", storedStampStores[0].open)
		assert.Empty(t, ReadFileTokenSilent(dir, nil, "prod"))
	})
	t.Run("a directory with no binding stamp", func(t *testing.T) {
		dir, _, _ := storedStampDirectory(t, "file", storedStampStores[0].open)
		require.NoError(t, os.Remove(BindingStampPath(dir)))
		removeBindingStampLine(t, dir)
		cfg, err := Load(FilePath(dir))
		require.NoError(t, err)
		assert.Equal(t, "alice-id:secret", ReadFileTokenSilent(dir, cfg, "prod"))
	})
}
