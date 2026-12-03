package config

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// oldConfigFile is a config.yaml an earlier version wrote: no version, the
// server entries under servers, and token reuse on.
const oldConfigFile = "currentServer: prod\ntokenReuse: true\ncredentialStore: file\nservers:\n  prod:\n    url: https://r.ex\n    cacheBindingId: b1\n    tokenUserId: u-a\n"

// newerConfigFile is a config.yaml of a higher version whose body this build
// cannot decode.
const newerConfigFile = "version: 3\ntokenReuse: [not, a, bool]\nprofiles: 7\n"

func writeRawConfig(t *testing.T, dir, body string) []byte {
	t.Helper()
	require.NoError(t, os.WriteFile(FilePath(dir), []byte(body), 0o600))
	return []byte(body)
}

// TestThePluginConfigBuilderReadsAFileByWhatItHolds asserts what
// LoadForPlugin gives for each kind of config.yaml: a file of version 2, a
// missing file and a document that decodes to null load as for every command;
// a mapping with no version or an integer version other than 2 is ignored for
// the empty config, carrying the stamp it was given; a version that is not an
// integer is the VALIDATION refusal; a file that is not YAML, or not a mapping
// or null, keeps its parse error and is never ignored.
func TestThePluginConfigBuilderReadsAFileByWhatItHolds(t *testing.T) {
	const stamp = "0123456789abcdef0123456789abcdef"
	t.Run("version 2 loads", func(t *testing.T) {
		dir := t.TempDir()
		writeRawConfig(t, dir, "version: 2\ntokenReuse: true\nprofiles:\n  prod:\n    url: https://r.ex\n")
		cfg, err := LoadForPlugin(dir, stamp)
		require.NoError(t, err)
		assert.False(t, cfg.IgnoresFile())
		assert.True(t, cfg.TokenReuse)
		assert.True(t, cfg.HasEntry("prod"))
		assert.Equal(t, FilePath(dir), cfg.Path())
	})
	t.Run("a missing file is the bare install", func(t *testing.T) {
		cfg, err := LoadForPlugin(t.TempDir(), stamp)
		require.NoError(t, err)
		assert.False(t, cfg.IgnoresFile())
		assert.Zero(t, cfg.EntryCount())
	})
	for name, body := range map[string]string{"no bytes": "", "blank lines": "\n  \n", "a comment": "# nothing\n", "null": "null\n"} {
		t.Run("a document that decodes to null, "+name, func(t *testing.T) {
			dir := t.TempDir()
			writeRawConfig(t, dir, body)
			cfg, err := LoadForPlugin(dir, stamp)
			require.NoError(t, err)
			assert.False(t, cfg.IgnoresFile(), "a null document is a missing file, not a file of another version")
			assert.Zero(t, cfg.EntryCount())
			assert.Equal(t, FilePath(dir), cfg.Path(), "its first write writes version 2")
		})
	}
	for name, body := range map[string]string{
		"an earlier version's file":            oldConfigFile,
		"a mapping with no version key":        "tokenReuse: true\n",
		"version 1":                            "version: 1\ntokenReuse: true\n",
		"a higher version whose body is wrong": newerConfigFile,
		"a higher version, CRLF":               "version: 3\r\ntokenReuse: true\r\n",
	} {
		t.Run("ignored: "+name, func(t *testing.T) {
			dir := t.TempDir()
			before := writeRawConfig(t, dir, body)
			cfg, err := LoadForPlugin(dir, stamp)
			require.NoError(t, err)
			assert.True(t, cfg.IgnoresFile())
			assert.Zero(t, cfg.EntryCount(), "no profile and no plugin login")
			assert.Empty(t, cfg.DefaultProfile)
			assert.False(t, cfg.TokenReuse, "nothing in the file is used")
			assert.Empty(t, cfg.CredentialStore)
			assert.Equal(t, stamp, cfg.BindingStamp, "the stamp read before the load")
			assert.Empty(t, cfg.Path())
			require.Error(t, cfg.Write(), "the empty config cannot be written")
			after, rerr := os.ReadFile(FilePath(dir))
			require.NoError(t, rerr)
			assert.Equal(t, before, after, "the ignored file is unchanged")
			_, serr := Load(FilePath(dir))
			ce, ok := errors.AsType[*clierr.Error](serr)
			require.True(t, ok, "%v", serr)
			assert.Equal(t, clierr.CodeConfigVersion, ce.Code, "the strict reading refuses the same file")
		})
	}
	for name, body := range map[string]string{
		"a string":         "version: abc\n",
		"a quoted 2":       "version: \"2\"\n",
		"a float":          "version: 2.0\n",
		"null":             "version:\n",
		"a list":           "version: [2]\n",
		"an old file's 2s": "version: two\nservers:\n  prod:\n    url: https://r.ex\n",
	} {
		t.Run("VALIDATION: a version that is "+name, func(t *testing.T) {
			dir := t.TempDir()
			writeRawConfig(t, dir, body)
			_, err := LoadForPlugin(dir, stamp)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.True(t, IsVersionNotInteger(err))
			require.ErrorContains(t, err, "parsing "+FilePath(dir)+": ")
		})
	}
	for name, body := range map[string]string{
		"not YAML":                      "version: 2\n\tbad: [\n",
		"a list document":               "- version: 2\n",
		"a scalar document":             "version 2\n",
		"version 2 whose body is wrong": "version: 2\nprofiles: [not, a, mapping]\n",
	} {
		t.Run("today's error: "+name, func(t *testing.T) {
			dir := t.TempDir()
			writeRawConfig(t, dir, body)
			cfg, err := LoadForPlugin(dir, stamp)
			require.ErrorContains(t, err, "parsing "+FilePath(dir)+": ")
			_, isClierr := errors.AsType[*clierr.Error](err)
			assert.False(t, isClierr, "neither CONFIG_VERSION nor VALIDATION")
			assert.False(t, cfg.IgnoresFile(), "a file that does not parse is never the empty config")
		})
	}
}

// bareRecord writes, under key, a record the exec plugin writes on a bare
// install: a call that identifies no entry, made with the empty config.
func bareRecord(t *testing.T, store CredStore, dir, key, token string, expiry time.Time, ref *clierr.TokenRef) {
	t.Helper()
	empty := newConfig()
	b := CacheBindingForServer(CanonicalDir(dir), empty, "https://r.ex", false)
	if ref != nil {
		b = b.WithCreatedToken(ref, "u-a")
	}
	require.NoError(t, store.SetCachedCred(key, token, expiry, "kube", "https://r.ex", "c-1", b))
}

// ignoredAnchor is the exec plugin's anchor in dir: the stamp read first, then
// the config built by LoadForPlugin.
func ignoredAnchor(t *testing.T, dir string) *CacheAnchor {
	t.Helper()
	anchor := NewCacheAnchor(dir)
	cfg, err := LoadForPlugin(dir, anchor.Stamp)
	require.NoError(t, err)
	return anchor.WithConfig(cfg)
}

// TestACacheRecordIsJudgedAgainstTheBareInstallWhileTheFileIsIgnored asserts
// the rules of a cache record while the exec plugin ignores a config file of
// another version: a record of the bare install is served against the stamp
// read before the load; a record bound to an entry of the other version is
// not; a stamp the other version moved reloads once through the builder and
// serves again; a damaged stamp file is a miss; a read deletes only expired
// records; and a write that replaces a live record with a token reference and
// another token keeps that record under its kept key.
func TestACacheRecordIsJudgedAgainstTheBareInstallWhileTheFileIsIgnored(t *testing.T) {
	identity := CanonicalServerIdentity("https://r.ex")
	key := CacheKeyFor("kube", identity, "c-1", "", "")
	seed := func(t *testing.T) (string, CredStore) {
		t.Helper()
		dir := t.TempDir()
		require.NoError(t, writeBindingStamp(dir, "11111111111111111111111111111111"))
		writeRawConfig(t, dir, oldConfigFile)
		return dir, NewFileStore(dir)
	}
	read := func(store CredStore, anchor *CacheAnchor) (string, bool, error) {
		return CachedHit(anchor, func(a *CacheAnchor) (string, bool, error) {
			tok, _, err := store.GetCachedCred(key, a)
			if errors.Is(err, ErrNoToken) {
				return "", false, nil
			}
			return tok, err == nil, err
		})
	}

	t.Run("a record of the bare install is served", func(t *testing.T) {
		dir, store := seed(t)
		bareRecord(t, store, dir, key, "bare-tok", time.Now().Add(time.Hour), nil)
		tok, hit, err := read(store, ignoredAnchor(t, dir))
		require.NoError(t, err)
		require.True(t, hit, "the stamp read before the load judges the empty config")
		assert.Equal(t, "bare-tok", tok)
	})

	t.Run("a record bound to an entry of the other version is not", func(t *testing.T) {
		dir, store := seed(t)
		v2 := &Config{TokenReuse: true, Profiles: map[string]Server{"prod": {URL: "https://r.ex", CacheBindingID: "b1"}}}
		b := CacheBindingForServer(CanonicalDir(dir), v2, "https://r.ex", false)
		require.NoError(t, store.SetCachedCred(key, "old-tok", time.Now().Add(time.Hour), "kube", "https://r.ex", "c-1", b))
		_, hit, err := read(store, ignoredAnchor(t, dir))
		require.NoError(t, err)
		assert.False(t, hit)
	})

	t.Run("a stamp the other version moved reloads through the builder", func(t *testing.T) {
		dir, store := seed(t)
		bareRecord(t, store, dir, key, "bare-tok", time.Now().Add(time.Hour), nil)
		anchor := ignoredAnchor(t, dir)
		// The other version's config write: the stamp first, then the file.
		require.NoError(t, writeBindingStamp(dir, "22222222222222222222222222222222"))
		writeRawConfig(t, dir, oldConfigFile+"readOnly: true\n")
		tok, hit, err := read(store, anchor)
		require.NoError(t, err)
		require.True(t, hit, "the reload builds the empty config with the new stamp")
		assert.Equal(t, "bare-tok", tok)
	})

	t.Run("a damaged stamp file is a miss", func(t *testing.T) {
		dir, store := seed(t)
		bareRecord(t, store, dir, key, "bare-tok", time.Now().Add(time.Hour), nil)
		require.NoError(t, os.WriteFile(BindingStampPath(dir), []byte("not a stamp\n"), 0o600))
		_, hit, err := read(store, ignoredAnchor(t, dir))
		require.NoError(t, err)
		assert.False(t, hit)
	})

	t.Run("a read deletes only an expired record", func(t *testing.T) {
		dir, store := seed(t)
		v2 := &Config{TokenReuse: true, Profiles: map[string]Server{"prod": {URL: "https://r.ex", CacheBindingID: "b1"}}}
		b := CacheBindingForServer(CanonicalDir(dir), v2, "https://r.ex", false)
		expiredKey := CacheKeyFor("kube", identity, "c-2", "", "")
		require.NoError(t, store.SetCachedCred(key, "live-tok", time.Now().Add(time.Hour), "kube", "https://r.ex", "c-1", b))
		require.NoError(t, store.SetCachedCred(expiredKey, "expired-tok", time.Now().Add(-time.Hour), "kube", "https://r.ex", "c-2", b))
		anchor := ignoredAnchor(t, dir)
		for _, k := range []string{key, expiredKey} {
			_, _, err := store.GetCachedCred(k, anchor)
			require.ErrorIs(t, err, ErrNoToken)
		}
		recs, err := readCacheRecords(store)
		require.NoError(t, err)
		assert.Contains(t, recs, key, "the other version may still serve its live record")
		assert.NotContains(t, recs, expiredKey, "an expired record is deleted")
	})

	t.Run("a write keeps a replaced live record with a token reference", func(t *testing.T) {
		dir, store := seed(t)
		v2 := &Config{TokenReuse: true, Profiles: map[string]Server{"prod": {URL: "https://r.ex", CacheBindingID: "b1"}}}
		ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-old01"}
		b := CacheBindingForServer(CanonicalDir(dir), v2, "https://r.ex", false).WithCreatedToken(ref, "u-a")
		require.NoError(t, store.SetCachedCred(key, "ext/token-old01:secret", time.Now().Add(time.Hour), "kube", "https://r.ex", "c-1", b))
		ignored, err := LoadForPlugin(dir, NewCacheAnchor(dir).Stamp)
		require.NoError(t, err)
		require.True(t, ignored.IgnoresFile())
		nb := CacheBindingForServer(CanonicalDir(dir), ignored, "https://r.ex", false)
		require.NoError(t, store.SetCachedCred(key, "ext/token-new01:secret", time.Now().Add(time.Hour), "kube", "https://r.ex", "c-1", nb))
		recs, err := readCacheRecords(store)
		require.NoError(t, err)
		assert.Equal(t, "ext/token-new01:secret", recs[key].Token, "the write replaces the record under its key")
		kept := KeptTokenKey("https://r.ex", *ref)
		require.Contains(t, recs, kept, "the replaced record is kept where the other version's logout revokes its token")
		assert.Equal(t, "ext/token-old01:secret", recs[kept].Token)
	})

	t.Run("a write does not keep an expired record or the same token", func(t *testing.T) {
		for name, tc := range map[string]struct {
			token  string
			expiry time.Duration
		}{"expired": {"ext/token-old01:secret", -time.Hour}, "the same token": {"ext/token-new01:secret", time.Hour}} {
			t.Run(name, func(t *testing.T) {
				dir, store := seed(t)
				ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-old01"}
				bareRecord(t, store, dir, key, tc.token, time.Now().Add(tc.expiry), ref)
				ignored, err := LoadForPlugin(dir, "")
				require.NoError(t, err)
				nb := CacheBindingForServer(CanonicalDir(dir), ignored, "https://r.ex", false)
				require.NoError(t, store.SetCachedCred(key, "ext/token-new01:secret", time.Now().Add(time.Hour), "kube", "https://r.ex", "c-1", nb))
				recs, err := readCacheRecords(store)
				require.NoError(t, err)
				assert.Len(t, recs, 1)
			})
		}
	})
}

// TestTwoEmptyBindingIDsAreNotTheSame asserts that a cache record whose entry
// carries no cache binding id is never served, for the entry's own credential
// and for a record bound to a list of entries: an earlier version's record
// under a profile's name, both ids empty, is a miss.
func TestTwoEmptyBindingIDsAreNotTheSame(t *testing.T) {
	identity := CanonicalServerIdentity("https://r.ex")
	for _, tc := range []struct {
		name string
		key  string
		bind func(dir string, cfg *Config) CacheBinding
	}{
		{"the entry's own credential", CacheKeyFor("prod", identity, "c-1", "", ""),
			func(dir string, cfg *Config) CacheBinding { return CacheBindingFor(dir, cfg, "prod") }},
		{"a list of plugin logins", CacheKeyFor("kube", identity, "c-1", "", ""),
			func(dir string, cfg *Config) CacheBinding {
				return CacheBindingForServer(dir, cfg, "https://r.ex", false)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := &Config{TokenReuse: true, Profiles: map[string]Server{"prod": {URL: "https://r.ex"}},
				PluginLogins: map[string]Server{"exec-login-r": {URL: "https://r.ex", Provenance: clierr.ProvenanceExecLogin}}}
			cfg.SetPath(FilePath(dir))
			require.NoError(t, cfg.Write())
			loaded, err := Load(FilePath(dir))
			require.NoError(t, err)
			require.Empty(t, loaded.Entry("prod").CacheBindingID)
			store := NewFileStore(dir)
			require.NoError(t, store.SetCachedCred(tc.key, "tok", time.Now().Add(time.Hour), "prod", "https://r.ex", "c-1", tc.bind(CanonicalDir(dir), loaded)))
			_, _, err = store.GetCachedCred(tc.key, testAnchor(t, dir))
			require.ErrorIs(t, err, ErrNoToken, "an empty id matches no other empty id")
		})
	}
}

// TestTheEntryWriteReachesTheDiskBeforeTheCredentialCommits asserts the order
// of a login's change: when the credential is committed, config.yaml already
// holds the entry with its advanced cache binding id and its cache writes
// paused.
func TestTheEntryWriteReachesTheDiskBeforeTheCredentialCommits(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{Profiles: map[string]Server{"prod": {URL: "https://r.ex", CacheBindingID: "b1", User: UserByID("u-a")}}, CredentialStore: "file"}
	cfg.SetPath(FilePath(dir))
	require.NoError(t, cfg.Write())
	var seen Server
	var read bool
	failing := &commitProbeStore{CredStore: NewFileStore(dir), onSet: func() {
		loaded, err := Load(FilePath(dir))
		if err == nil {
			seen, read = loaded.Entry("prod"), true
		}
	}}
	_, err := PersistLoginCredential(t.Context(), dir, PersistLoginInput{
		Name: "prod", CanonicalURL: "https://r.ex", TokenUserID: "u-a", Bearer: "id:new",
		OpenStore: func(string, string) (CredStore, string, error) { return failing, "", nil },
	})
	require.Error(t, err, "the commit fails")
	require.True(t, read, "the commit was reached")
	assert.NotEqual(t, "b1", seen.CacheBindingID, "the advanced cache binding id is on disk before the commit")
	assert.NotEmpty(t, seen.CacheBindingID)
	assert.NotEmpty(t, seen.CacheWritesPaused, "the pause is on disk before the commit")
}

// commitProbeStore fails every credential write after it calls onSet.
type commitProbeStore struct {
	CredStore
	onSet func()
}

func (s *commitProbeStore) SetTokenWithOutcome(ServerRef, string, PriorCredential) (CommitOutcome, error) {
	s.onSet()
	return CommitOutcome{State: CommitNotWritten}, errors.New("the credential store refused the write")
}

// TestTheWritesOfALoginReadTheFileTheWayTheirCallerSays asserts that the
// config loads of a login's writes take the caller's reading: with the strict
// reading of auth login a config.yaml another version wrote during the login
// is refused with CONFIG_VERSION, and with the exec plugin's reading it is the
// empty config, which aborts the plugin login's save and holds no entry to
// update; the file is unchanged either way.
func TestTheWritesOfALoginReadTheFileTheWayTheirCallerSays(t *testing.T) {
	input := func(r Reading) PersistLoginInput {
		return PersistLoginInput{Name: "exec-login-r.ex", CanonicalURL: "https://r.ex", TokenUserID: "u-a", Bearer: "id:new",
			Provenance: clierr.ProvenanceExecLogin, Reading: r,
			OpenStore: func(string, string) (CredStore, string, error) { return nil, "", errors.New("no store is opened") }}
	}
	t.Run("the strict reading", func(t *testing.T) {
		dir := t.TempDir()
		before := writeRawConfig(t, dir, oldConfigFile)
		_, err := PersistLoginCredential(t.Context(), dir, input(ReadStrict))
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
		err = UpdateServerEntry(t.Context(), ReadStrict, dir, "prod", func(*Server) bool { return true })
		ce, ok = errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
		assert.Equal(t, before, mustRead(t, FilePath(dir)))
	})
	t.Run("the exec plugin's reading", func(t *testing.T) {
		dir := t.TempDir()
		before := writeRawConfig(t, dir, oldConfigFile)
		out, err := PersistLoginCredential(t.Context(), dir, input(ReadForPlugin))
		require.ErrorIs(t, err, ErrPersistAborted)
		assert.Contains(t, out.Aborted, "another release of the CLI wrote the config file")
		err = UpdateServerEntry(t.Context(), ReadForPlugin, dir, "prod", func(*Server) bool { return true })
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeNotFound, ce.Code, "the empty config holds no entry")
		assert.Equal(t, before, mustRead(t, FilePath(dir)))
	})
}
