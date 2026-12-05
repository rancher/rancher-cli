package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readerFixture is a directory with one profile, prod, and a store.
type readerFixture struct {
	t     *testing.T
	dir   string
	canon string
	store *fileStore
}

func newReaderFixture(t *testing.T) *readerFixture {
	t.Helper()
	dir := t.TempDir()
	cfg := &Config{Profiles: map[string]Server{"prod": {URL: "https://r.ex", CacheBindingID: "b1"}}}
	cfg.SetPath(FilePath(dir))
	require.NoError(t, cfg.Write())
	return &readerFixture{t: t, dir: dir, canon: CanonicalDir(dir), store: NewFileStore(dir).(*fileStore)}
}

// ownRecord is a record of prod's own credential, written here, holding a
// token the CLI created.
func (x *readerFixture) ownRecord(token string) cachedCred {
	return cachedCred{Token: token, Expiry: time.Now().Add(time.Hour), Name: "prod", Server: "https://r.ex", Cluster: "c-1",
		Version: cacheRecordVersion, Dir: x.canon, Kind: recordOwnCredential, Identified: "prod", Entry: "prod", BindingID: "b1",
		TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-" + token}, TokenUserID: "u-1"}
}

func (x *readerFixture) write(inUse map[string]cachedCred) {
	x.t.Helper()
	require.NoError(x.t, x.store.withCacheLock(func() error { return x.store.writeCacheFiles(cacheWrite{inUse: inUse}) }))
}

func (x *readerFixture) edit(change func(*Config)) {
	x.t.Helper()
	cfg, err := Load(FilePath(x.dir))
	require.NoError(x.t, err)
	change(cfg)
	require.NoError(x.t, cfg.Write())
}

func (x *readerFixture) files() (inUse, notInUse map[string]cachedCred) {
	x.t.Helper()
	inUse, err := x.store.readCache()
	require.NoError(x.t, err)
	notInUse, err = x.store.readNotInUse()
	require.NoError(x.t, err)
	return inUse, notInUse
}

// read is the exec plugin's read of key, and what it removed.
func (x *readerFixture) read(key string) (CachedCredDetail, *CacheRecordRemovedError, error) {
	x.t.Helper()
	d, err := x.store.GetCachedCredDetail(key, testAnchor(x.t, x.dir))
	removed, _ := errors.AsType[*CacheRecordRemovedError](err)
	return d, removed, err
}

// TestTheReaderMovesARecordNotInUseAndStoresItsReason asserts that the
// reader moves a live record with a token reference that this directory
// wrote and the config no longer serves to tokens-not-in-use.yaml under its
// kept-token: key, with the reason of the first rule that matches, reports
// the move as a miss, and leaves no copy at the key.
func TestTheReaderMovesARecordNotInUseAndStoresItsReason(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name   string
		record func(x *readerFixture) cachedCred
		change func(*Config)
		want   NotInUseReason
	}{
		{"a record of another version", func(x *readerFixture) cachedCred {
			r := x.ownRecord("t1")
			r.Version = 1
			return r
		}, nil, NotInUseOtherVersion},
		{"a record with no directory, written before records named one", func(x *readerFixture) cachedCred {
			r := x.ownRecord("t1")
			r.Version, r.Dir = 0, ""
			return r
		}, nil, NotInUseOtherVersion},
		{"token reuse turned off", func(x *readerFixture) cachedCred {
			r := x.ownRecord("t1")
			r.Kind, r.Identified, r.Entry, r.BindingID = recordServer, "", "", ""
			none := ""
			r.Entries, r.CurrentServer, r.TokenReuse = &[]cachedEntry{}, &none, &on
			return r
		}, func(c *Config) { c.TokenReuse = false }, NotInUseTokenReuse},
		{"a login of the identified entry", func(x *readerFixture) cachedCred { return x.ownRecord("t1") },
			func(c *Config) { s := c.Entry("prod"); s.CacheBindingID = "b2"; c.SetEntry("prod", s) }, NotInUseLogin},
		{"an auth config recorded by a listed entry", func(x *readerFixture) cachedCred {
			r := x.ownRecord("t1")
			none := ""
			r.Kind, r.Identified, r.Entry, r.BindingID, r.UserID, r.AuthConfig = recordOwner, "", "", "", "u-1", "corp"
			r.Entries, r.CurrentServer, r.TokenReuse = &[]cachedEntry{{Name: "prod", BindingID: "b1"}}, &none, &off
			return r
		}, func(c *Config) { s := c.Entry("prod"); s.AuthConfig = "corp"; c.SetEntry("prod", s) }, NotInUseAuthConfigRecorded},
		{"the entry is gone", func(x *readerFixture) cachedCred { return x.ownRecord("t1") },
			func(c *Config) { c.DeleteEntry("prod") }, NotInUseConfigChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newReaderFixture(t)
			rec := tc.record(x)
			x.write(map[string]cachedCred{"k": rec})
			if tc.change != nil {
				x.edit(tc.change)
			}
			_, removed, err := x.read("k")
			require.ErrorIs(t, err, ErrNoToken, "a move is a miss")
			require.NotNil(t, removed)
			assert.True(t, removed.Moved)
			assert.Equal(t, KeptTokenKey("https://r.ex", *rec.TokenRef), removed.Key)
			assert.Equal(t, tc.want, removed.Reason)
			assert.NotEmpty(t, removed.Message)
			inUse, notInUse := x.files()
			assert.Empty(t, inUse, "the record left its key")
			require.Contains(t, notInUse, removed.Key)
			assert.Equal(t, rec.Token, notInUse[removed.Key].Token)
			assert.Equal(t, tc.want, notInUse[removed.Key].NotInUseReason)
			_, again, err := x.read("k")
			require.ErrorIs(t, err, ErrNoToken)
			assert.Nil(t, again, "a second read reports nothing")
			_, _, err = x.read(removed.Key)
			require.ErrorIs(t, err, ErrNoToken, "no reader serves a kept-token: key")
		})
	}
}

// TestTheReaderDeletesAnotherDirectorysRecordAndKeepsOnAFailedStat asserts
// the directory rule of the reader's decision: a live record with a token
// reference of another directory, existing or missing, is deleted and
// reported, also when its path runs below a plain file; a stat that fails
// in another way (this directory's own, or the recorded directory's with no
// permission) moves a record with a token reference and leaves one without
// at its key; a record with no token reference of another directory is
// deleted with no report.
func TestTheReaderDeletesAnotherDirectorysRecordAndKeepsOnAFailedStat(t *testing.T) {
	other := t.TempDir()
	for _, tc := range []struct {
		name     string
		dir      func(x *readerFixture) string
		noRef    bool
		anchor   func(x *readerFixture) *CacheAnchor
		failStat bool // the recorded directory's stat fails with no permission
		wantKept bool
		wantMove bool
		reported bool
	}{
		{name: "another existing directory", dir: func(*readerFixture) string { return other }, reported: true},
		{name: "a missing directory", dir: func(*readerFixture) string { return filepath.Join(other, "gone") }, reported: true},
		{name: "another directory, no token reference", dir: func(*readerFixture) string { return other }, noRef: true},
		{name: "this directory's stat fails, no token reference", dir: func(*readerFixture) string { return other }, noRef: true,
			anchor: missingAnchor, wantKept: true},
		{name: "this directory's stat fails", dir: func(*readerFixture) string { return other },
			anchor: missingAnchor, wantMove: true, reported: true},
		{name: "the recorded directory's stat fails with no permission", dir: func(*readerFixture) string { return other },
			failStat: true, wantMove: true, reported: true},
		{name: "the recorded directory's stat fails with no permission, no token reference", dir: func(*readerFixture) string { return other },
			noRef: true, failStat: true, wantKept: true},
		{name: "a recorded directory below a plain file", dir: belowPlainFile, reported: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newReaderFixture(t)
			rec := x.ownRecord("t1")
			rec.Dir = tc.dir(x)
			if tc.noRef {
				rec.TokenRef = nil
			}
			x.write(map[string]cachedCred{"k": rec})
			a := testAnchor(t, x.dir)
			if tc.anchor != nil {
				a = tc.anchor(x)
			}
			if tc.failStat {
				x.failStat(rec.Dir)
			}
			_, err := x.store.GetCachedCredDetail("k", a)
			require.ErrorIs(t, err, ErrNoToken)
			removed, _ := errors.AsType[*CacheRecordRemovedError](err)
			assert.Equal(t, tc.reported, removed != nil)
			inUse, notInUse := x.files()
			assert.Equal(t, tc.wantKept, len(inUse) == 1, "at its key: %v", inUse)
			assert.Equal(t, tc.wantMove, len(notInUse) == 1, "moved: %v", notInUse)
			if tc.reported && !tc.wantMove {
				assert.False(t, removed.Moved)
				assert.Equal(t, rec.Dir, removed.Dir)
			}
			if tc.wantMove {
				assert.Equal(t, NotInUseConfigChanged, removed.Reason, "a failed stat proves nothing more")
			}
		})
	}
}

// failStat makes the stat of dir fail with no permission until the test
// ends.
func (x *readerFixture) failStat(dir string) {
	x.t.Helper()
	prev := cacheDirStat
	cacheDirStat = func(d string) (os.FileInfo, error) {
		if d == dir {
			return nil, &fs.PathError{Op: "stat", Path: d, Err: fs.ErrPermission}
		}
		return prev(d)
	}
	x.t.Cleanup(func() { cacheDirStat = prev })
}

// belowPlainFile is a directory path that runs below a plain file: a stat
// of it fails with not-a-directory on Unix and not-exist on Windows.
func belowPlainFile(x *readerFixture) string {
	x.t.Helper()
	file := filepath.Join(x.t.TempDir(), "file")
	require.NoError(x.t, os.WriteFile(file, nil, 0o600))
	return filepath.Join(file, "sub")
}

// missingAnchor is the fixture's judgeable view under a directory spelling
// whose stat fails.
func missingAnchor(x *readerFixture) *CacheAnchor {
	a := testAnchor(x.t, x.dir)
	a.Dir = filepath.Join(x.canon, "missing-here")
	a.dirStat = nil
	return a
}

// TestARecordOfThisDirectoryUnderAnotherSpellingIsServed asserts that a
// record whose directory names this directory another way (a symlink, a
// junction, a drive letter of another case) is served when the rest matches.
func TestARecordOfThisDirectoryUnderAnotherSpellingIsServed(t *testing.T) {
	spell := map[string]func(t *testing.T, real string) string{
		"a symlinked directory": func(t *testing.T, real string) string {
			t.Helper()
			link := filepath.Join(t.TempDir(), "link")
			testfs.Symlink(t, real, link)
			return link
		},
		"a junction": func(t *testing.T, real string) string {
			t.Helper()
			if !testfs.OnWindows() {
				t.Skip("junctions exist on Windows only")
			}
			link := filepath.Join(t.TempDir(), "junction")
			testfs.Junction(t, real, link)
			return link
		},
		"a drive letter of another case": func(t *testing.T, real string) string {
			t.Helper()
			if !testfs.OnWindows() || len(real) < 2 || real[1] != ':' {
				t.Skip("drive letters exist on Windows only")
			}
			if c := real[:1]; c == strings.ToUpper(c) {
				return strings.ToLower(c) + real[1:]
			}
			return strings.ToUpper(real[:1]) + real[1:]
		},
	}
	for name, alias := range spell {
		t.Run(name, func(t *testing.T) {
			x := newReaderFixture(t)
			rec := x.ownRecord("t1")
			rec.Dir = alias(t, x.canon)
			require.NotEqual(t, x.canon, rec.Dir)
			x.write(map[string]cachedCred{"k": rec})
			d, removed, err := x.read("k")
			require.NoError(t, err)
			assert.Nil(t, removed)
			assert.Equal(t, "t1", d.Token)
		})
	}
}

// TestNoReaderServesAKeptTokenKey asserts that a record under a kept-token:
// key that the config would serve under its own key is served by none of
// the readers that serve.
func TestNoReaderServesAKeptTokenKey(t *testing.T) {
	x := newReaderFixture(t)
	rec := x.ownRecord("t1")
	kept := KeptTokenKey(rec.Server, *rec.TokenRef)
	x.write(map[string]cachedCred{"k": rec, kept: rec})
	a := testAnchor(t, x.dir)
	require.True(t, a.validFor("k", rec), "the config serves the record at its own key")
	list, err := x.store.ListCachedCreds()
	require.NoError(t, err)
	found := false
	for _, item := range a.ListState(list) {
		if item.Key == kept {
			found = true
			assert.False(t, item.InUse, "auth list-tokens shows the kept-token: record as not in use")
		}
	}
	assert.True(t, found, "auth list-tokens lists the kept-token: record")
	for name, read := range map[string]func() bool{
		"GetCachedCredDetail": func() bool {
			_, err := x.store.GetCachedCredDetail(kept, a)
			return err == nil
		},
		"ReadOnlyCachedCred": func() bool {
			_, _, _, err := ReadOnlyCachedCred(x.dir, kept, a)
			return err == nil
		},
		"ReadOnlyCachedCredsForClusterWithTokens": func() bool {
			got, err := ReadOnlyCachedCredsForClusterWithTokens(x.dir, rec.Server, rec.Cluster, a)
			require.NoError(t, err)
			for _, e := range got {
				if e.Key == kept {
					return true
				}
			}
			return false
		},
	} {
		assert.False(t, read(), name)
	}
}

// TestAMoveWhoseSecondWriteFailsLeavesTheTokenInBothFiles asserts the order
// of a move's two writes: when token-cache.yaml cannot be written, the token
// is in both files, no reader serves it, and the next read leaves one record
// per token, in tokens-not-in-use.yaml.
func TestAMoveWhoseSecondWriteFailsLeavesTheTokenInBothFiles(t *testing.T) {
	x := newReaderFixture(t)
	x.write(map[string]cachedCred{"k": x.ownRecord("t1")})
	x.edit(func(c *Config) { s := c.Entry("prod"); s.CacheBindingID = "b2"; c.SetEntry("prod", s) })
	secondCacheWriteHook = func() error { return errors.New("the second write failed") }
	_, _, err := x.read("k")
	secondCacheWriteHook = nil
	require.ErrorContains(t, err, "the second write failed")
	inUse, notInUse := x.files()
	require.Len(t, inUse, 1)
	require.Len(t, notInUse, 1)
	for _, c := range notInUse {
		assert.Equal(t, "t1", c.Token, "the token is in both files, never in neither")
	}
	_, removed, err := x.read("k")
	require.ErrorIs(t, err, ErrNoToken, "not served")
	require.NotNil(t, removed)
	inUse, notInUse = x.files()
	assert.Empty(t, inUse)
	assert.Len(t, notInUse, 1, "one record per token")
}

// TestAMoveSettlesATokenTheConfigServesAgain asserts the settle: a record
// whose move failed at the second write after token reuse was turned off is
// served again once it is turned back on, and the next move, of another
// record, removes its copy from tokens-not-in-use.yaml and leaves it at its
// key.
func TestAMoveSettlesATokenTheConfigServesAgain(t *testing.T) {
	x := newReaderFixture(t)
	on, none := true, ""
	srv := x.ownRecord("t-server")
	srv.Name, srv.Kind, srv.Identified, srv.Entry, srv.BindingID = "kube", recordServer, "", "", ""
	srv.Entries, srv.CurrentServer, srv.TokenReuse = &[]cachedEntry{}, &none, &on
	x.edit(func(c *Config) { c.TokenReuse = true })
	x.write(map[string]cachedCred{"srv": srv})
	x.edit(func(c *Config) { c.TokenReuse = false })
	secondCacheWriteHook = func() error { return errors.New("the second write failed") }
	_, _, err := x.read("srv")
	secondCacheWriteHook = nil
	require.Error(t, err)
	x.edit(func(c *Config) { c.TokenReuse = true })
	list, err := x.store.ListCachedCreds()
	require.NoError(t, err)
	listed := testAnchor(t, x.dir).ListState(list)
	require.Len(t, listed, 1, "auth list-tokens shows the token once: %v", listed)
	assert.True(t, listed[0].InUse, "as the record at its key, which the config serves")
	assert.Equal(t, TokenCacheFile, listed[0].File)
	d, _, err := x.read("srv")
	require.NoError(t, err, "served again at its key")
	assert.Equal(t, "t-server", d.Token)

	inUse, _ := x.files()
	inUse["own"] = x.ownRecord("t-own")
	x.write(inUse)
	x.edit(func(c *Config) { s := c.Entry("prod"); s.CacheBindingID = "b2"; c.SetEntry("prod", s) })
	_, removed, err := x.read("own")
	require.ErrorIs(t, err, ErrNoToken)
	require.NotNil(t, removed)
	inUse, notInUse := x.files()
	assert.Equal(t, []string{"srv"}, sortedKeys(inUse), "the served record stays at its key")
	require.Len(t, notInUse, 1, "its copy is gone")
	assert.Equal(t, "t-own", notInUse[removed.Key].Token)
}

// TestAMoveTakesTheNextFreeKeyAfterAnEarlierKeptRecord asserts that a
// reader's move does not give its token the kept-token: key of a record an
// earlier build kept in token-cache.yaml: it takes the next free key, so each
// key names one record across both files.
func TestAMoveTakesTheNextFreeKeyAfterAnEarlierKeptRecord(t *testing.T) {
	x := newReaderFixture(t)
	earlier := x.ownRecord("t-earlier")
	moving := x.ownRecord("t-moving")
	moving.TokenRef = earlier.TokenRef
	base := KeptTokenKey(earlier.Server, *earlier.TokenRef)
	x.write(map[string]cachedCred{base: earlier, "k": moving})
	x.edit(func(c *Config) { s := c.Entry("prod"); s.CacheBindingID = "b2"; c.SetEntry("prod", s) })
	_, removed, err := x.read("k")
	require.ErrorIs(t, err, ErrNoToken)
	require.NotNil(t, removed)
	assert.Equal(t, base+"-2", removed.Key)
	inUse, notInUse := x.files()
	assert.Equal(t, "t-earlier", inUse[base].Token, "the earlier kept record stays at its key")
	assert.Equal(t, "t-moving", notInUse[base+"-2"].Token)
	assert.NotContains(t, notInUse, base)
}
