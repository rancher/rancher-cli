package token

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// notInUseFixture is a fixture whose one cache record, made from prod's own
// credential with a token the CLI created, sits only in
// tokens-not-in-use.yaml, under the kept-token: key it returns.
func notInUseFixture(t *testing.T) (*revFixture, LoginCredential, string) {
	t.Helper()
	x := newRevFixture(t, testrancher.Options{})
	x.login("prod", "alice")
	ct := x.token("alice")
	x.cache("ct", ct, x.own("prod"), true)
	kept, err := config.SeedTokensNotInUseForTest(x.dir, "ct")
	require.NoError(t, err)
	require.Equal(t, []string{kept[0]}, x.cacheKeys(), "the record is only in tokens-not-in-use.yaml")
	return x, ct, kept[0]
}

// TestEveryCommandThatRevokesCacheRecordsReadsTokensNotInUse asserts that
// auth delete-token by key and by name, auth logout, auth delete-profile and
// auth logout --all each find a record that is only in
// tokens-not-in-use.yaml: its token is revoked once, with its own token as
// bearer, and the record is gone.
func TestEveryCommandThatRevokesCacheRecordsReadsTokensNotInUse(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(x *revFixture, key string)
	}{
		{"auth delete-token by key", func(x *revFixture, key string) {
			_, err := deleteTokenCmd{dir: x.dir, store: x.store}.Execute(t.Context(), tin{a: []string{key}}, ui.Discard())
			require.NoError(t, err)
		}},
		{"auth delete-token by name", func(x *revFixture, _ string) {
			_, err := deleteTokenCmd{dir: x.dir, store: x.store}.Execute(t.Context(), tin{a: []string{"ct"}}, ui.Discard())
			require.NoError(t, err)
		}},
		{"auth logout", func(x *revFixture, _ string) {
			_, _, err := x.run(x.req(DeleteForLogout, "prod"))
			require.NoError(t, err)
		}},
		{"auth delete-profile", func(x *revFixture, _ string) {
			_, _, err := x.run(x.req(DeleteForDeleteProfile, "prod"))
			require.NoError(t, err)
		}},
		{"auth logout --all", func(x *revFixture, _ string) {
			_, _, err := x.run(x.req(DeleteForLogoutAll, "prod"))
			require.NoError(t, err)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x, ct, key := notInUseFixture(t)
			mark := len(x.f.DeleteRequests())
			tc.run(x, key)
			assert.Equal(t, 1, x.sentWithOwnBearer(ct, mark), "one DELETE with the record's own token")
			assert.False(t, x.alive(ct))
			assert.Empty(t, x.cacheKeys(), "the record is gone")
		})
	}
}

// TestAMaskedKeySelectsARecordNotInUse asserts that the key auth
// list-tokens shows for a record not in use, with its server masked, selects
// that record in auth delete-token, as the stored key does.
func TestAMaskedKeySelectsARecordNotInUse(t *testing.T) {
	x := newRevFixture(t, testrancher.Options{})
	x.login("prod", "alice")
	ct := x.token("alice")
	x.cache("ct", ct, x.own("prod"), true)
	kept, err := config.SeedTokensNotInUseForTest(x.dir, "ct")
	require.NoError(t, err)
	// An entry whose URL holds an @ after the host masks the server it was
	// read as, which is the record's.
	cfg := x.load()
	identity := config.CanonicalServerIdentity(x.url)
	masked := config.MaskedCacheKey(cfg, identity, kept[0])
	require.Equal(t, kept[0], masked, "no entry masks the server yet")
	x.entry("misread", config.Server{URL: x.url + "/p@x"})
	masked = config.MaskedCacheKey(x.load(), identity, kept[0])
	require.NotEqual(t, kept[0], masked)
	mark := len(x.f.DeleteRequests())
	_, err = deleteTokenCmd{dir: x.dir, store: x.store}.Execute(t.Context(), tin{a: []string{masked}}, ui.Discard())
	require.NoError(t, err)
	assert.Empty(t, x.cacheKeys(), "the masked key selected the record not in use")
	assert.Equal(t, 1, x.sentWithOwnBearer(ct, mark))
}

// TestDeleteTokenByNameWithOneCacheFileUnreadable asserts that auth
// delete-token <name> fails, writing nothing, only when token-cache.yaml
// cannot be read, and that with tokens-not-in-use.yaml unreadable it deletes
// and revokes the matching record in use and warns once, naming that file.
func TestDeleteTokenByNameWithOneCacheFileUnreadable(t *testing.T) {
	t.Run("tokens-not-in-use.yaml", func(t *testing.T) {
		x, _, _ := notInUseFixture(t)
		in := x.token("alice")
		x.cache("ct", in, x.own("prod"), true)
		require.NoError(t, os.WriteFile(filepath.Join(x.dir, config.TokensNotInUseFile), []byte("{not yaml"), 0o600))
		mark := len(x.f.DeleteRequests())
		res, err := deleteTokenCmd{dir: x.dir, store: x.store}.Execute(t.Context(), tin{a: []string{"ct"}}, ui.Discard())
		require.NoError(t, err)
		assert.Equal(t, 1, x.sentWithOwnBearer(in, mark))
		assert.Equal(t, []string{"ct"}, res.Data.(map[string]any)["deleted"])
		var named []string
		for _, w := range res.Warnings {
			if strings.Contains(w, config.TokensNotInUseFile) {
				named = append(named, w)
			}
		}
		assert.Len(t, named, 1, "one warning names tokens-not-in-use.yaml: %v", res.Warnings)
		b, rerr := os.ReadFile(filepath.Join(x.dir, config.TokensNotInUseFile))
		require.NoError(t, rerr)
		assert.Equal(t, "{not yaml", string(b), "a delete by name never removes the file")
	})
	t.Run("token-cache.yaml", func(t *testing.T) {
		x, ct, key := notInUseFixture(t)
		require.NoError(t, os.WriteFile(filepath.Join(x.dir, config.TokenCacheFile), []byte("{not yaml"), 0o600))
		before, rerr := os.ReadFile(config.FilePath(x.dir))
		require.NoError(t, rerr)
		mark := len(x.f.DeleteRequests())
		_, err := deleteTokenCmd{dir: x.dir, store: x.store}.Execute(t.Context(), tin{a: []string{"ct"}}, ui.Discard())
		require.ErrorContains(t, err, "reading "+config.TokenCacheFile+": ")
		assert.Zero(t, x.sentWithOwnBearer(ct, mark))
		after, rerr := os.ReadFile(config.FilePath(x.dir))
		require.NoError(t, rerr)
		assert.Equal(t, string(before), string(after), "no config write")
		recs := readNotInUseKeys(t, x)
		assert.Equal(t, []string{key}, recs, "the record not in use is left")
	})
}

// TestTheLogoutCommandsWithOneCacheFileUnreadable asserts that auth logout
// and auth logout --all still plan and revoke the records of the file they
// can read, and fail naming the file they cannot.
func TestTheLogoutCommandsWithOneCacheFileUnreadable(t *testing.T) {
	for _, cmd := range []struct {
		name string
		cmd  DeleteCommand
	}{{"auth logout", DeleteForLogout}, {"auth logout --all", DeleteForLogoutAll}} {
		for _, bad := range []string{config.TokenCacheFile, config.TokensNotInUseFile} {
			t.Run(cmd.name+" "+bad, func(t *testing.T) {
				x, out, _ := notInUseFixture(t)
				in := x.token("alice")
				x.cache("in", in, x.own("prod"), true)
				good := map[string]LoginCredential{config.TokenCacheFile: in, config.TokensNotInUseFile: out}
				other := config.TokensNotInUseFile
				if bad == config.TokensNotInUseFile {
					other = config.TokenCacheFile
				}
				require.NoError(t, os.WriteFile(filepath.Join(x.dir, bad), []byte("{not yaml"), 0o600))
				mark := len(x.f.DeleteRequests())
				d, _, err := x.run(x.req(cmd.cmd, "prod"))
				require.ErrorContains(t, err, "reading "+bad+": ")
				require.NotNil(t, d)
				assert.Equal(t, []string{bad}, d.CacheUnreadable)
				assert.Equal(t, 1, x.sentWithOwnBearer(good[other], mark), "the readable file is still planned")
				assert.Zero(t, x.sentWithOwnBearer(good[bad], mark))
			})
		}
	}
}

// TestTheLogoutCommandsReportBothAnUnreadableFileAndAFailedDelete asserts
// that auth logout and auth delete-profile with tokens-not-in-use.yaml
// unreadable and the delete of the planned records failing return both
// errors: the one that names the file and the one that says the delete
// failed.
func TestTheLogoutCommandsReportBothAnUnreadableFileAndAFailedDelete(t *testing.T) {
	for _, cmd := range []struct {
		name string
		cmd  DeleteCommand
	}{{"auth logout", DeleteForLogout}, {"auth delete-profile", DeleteForDeleteProfile}} {
		t.Run(cmd.name, func(t *testing.T) {
			x, _, _ := notInUseFixture(t)
			x.cache("in", x.token("alice"), x.own("prod"), true)
			require.NoError(t, os.WriteFile(filepath.Join(x.dir, config.TokensNotInUseFile), []byte("{not yaml"), 0o600))
			req := x.req(cmd.cmd, "prod")
			req.Cache = failingSecondHold{CredStore: x.store}
			d, _, err := x.run(req)
			require.ErrorContains(t, err, "reading "+config.TokensNotInUseFile+": ")
			require.ErrorContains(t, err, "locking token-cache.yaml timed out")
			require.NotNil(t, d)
			assert.Equal(t, []string{config.TokensNotInUseFile}, d.CacheUnreadable)
		})
	}
}

// TestDeleteTokenAllReportsAFailedDeleteWithOneCacheFileUnreadable asserts
// that auth delete-token --all with tokens-not-in-use.yaml unreadable fails
// when the records of token-cache.yaml could not be deleted, though the
// unreadable file was removed: the records stay and their tokens are not
// revoked.
func TestDeleteTokenAllReportsAFailedDeleteWithOneCacheFileUnreadable(t *testing.T) {
	x := newRevFixture(t, testrancher.Options{})
	x.login("prod", "alice")
	ct := x.token("alice")
	x.cache("ct", ct, x.own("prod"), true)
	require.NoError(t, os.WriteFile(filepath.Join(x.dir, config.TokensNotInUseFile), []byte("{not yaml"), 0o600))
	req := x.req(DeleteForDeleteToken)
	req.Cache = failingSecondHold{CredStore: x.store}
	mark := len(x.f.DeleteRequests())
	d, _, err := x.run(req)
	require.ErrorContains(t, err, "locking token-cache.yaml timed out")
	require.NotNil(t, d)
	assert.Equal(t, []string{config.TokensNotInUseFile}, d.CacheUnreadable)
	_, serr := os.Stat(filepath.Join(x.dir, config.TokensNotInUseFile))
	assert.True(t, os.IsNotExist(serr), "the unreadable file is removed")
	assert.Equal(t, []string{"ct"}, x.cacheKeys(), "the record that could not be deleted stays")
	assert.Zero(t, x.sentWithOwnBearer(ct, mark))
	assert.True(t, x.alive(ct))
}

// TestDeleteTokenCompletionOffersANameNotInUse asserts that auth
// delete-token completion offers the name of a record that is only in
// tokens-not-in-use.yaml.
func TestDeleteTokenCompletionOffersANameNotInUse(t *testing.T) {
	x, _, _ := notInUseFixture(t)
	got := deleteTokenCmd{}.CompleteArgs(t.Context(), dirView{dir: x.dir}, nil)
	assert.Equal(t, []string{"ct"}, got)
}

// TestTheListingsWithTokensNotInUseUnreadable asserts that with
// tokens-not-in-use.yaml unreadable, auth list-tokens lists the records of
// token-cache.yaml with one warning that names the file and the command that
// removes it, and auth delete-token completion offers their names.
func TestTheListingsWithTokensNotInUseUnreadable(t *testing.T) {
	x, _, _ := notInUseFixture(t)
	x.cache("in", x.token("alice"), x.own("prod"), true)
	require.NoError(t, os.WriteFile(filepath.Join(x.dir, config.TokensNotInUseFile), []byte("{not yaml"), 0o600))
	res, err := NewListTokensCommand(x.dir, x.store).(runtime.ReadCommand).Execute(t.Context(), tin{}, ui.Discard())
	require.NoError(t, err)
	var names []string
	for _, item := range res.Data.(credList) {
		names = append(names, item.Name)
	}
	assert.Equal(t, []string{"in"}, names)
	require.Len(t, res.Warnings, 1)
	w := clierr.ExpandRemedies(res.Warnings[0], "")
	assert.Contains(t, w, config.TokensNotInUseFile+" could not be read")
	assert.Contains(t, w, "their tokens are not revoked; to remove it and delete every cached kubectl credential, run: rancher auth delete-token --all")
	assert.Equal(t, []string{"in"}, deleteTokenCmd{}.CompleteArgs(t.Context(), dirView{dir: x.dir}, nil))
}

// dirView is a config view that names only its directory.
type dirView struct {
	runtime.ConfigView
	dir string
}

func (v dirView) ConfigDir() string { return v.dir }

func readNotInUseKeys(t *testing.T, x *revFixture) []string {
	t.Helper()
	var keys []string
	require.NoError(t, x.store.HoldCachedCreds(func(recs []config.CachedRecord, _ []*config.CacheReadError) error {
		for _, r := range recs {
			if r.File == config.TokensNotInUseFile {
				keys = append(keys, r.Key)
			}
		}
		return nil
	}))
	return keys
}

// noticeFixture is a directory with profile prod and one cache record of
// prod's own credential holding a token the CLI created, written in this
// directory before a login of prod, or in another directory; writtenIn is
// the directory the record names.
func noticeFixture(t *testing.T, otherDirectory bool) (dir string, store config.CredStore, key string, ref clierr.TokenRef, writtenIn string) {
	t.Helper()
	keyring.MockInit()
	dir = t.TempDir()
	cfg := &config.Config{Profiles: map[string]config.Server{"prod": {URL: "https://r.ex", CacheBindingID: "b1"}}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	store = config.NewFileStore(dir)
	key = config.CacheKey("prod", config.CanonicalServerIdentity("https://r.ex"), "c-1")
	ref = clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-nt01", UID: "uid-token-nt01"}
	writtenIn = config.CanonicalDir(dir)
	if otherDirectory {
		writtenIn = config.CanonicalDir(t.TempDir())
	}
	loaded, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	require.NoError(t, store.SetCachedCred(key, "ext/token-nt01:secret", time.Now().Add(time.Hour), "prod", "https://r.ex", "c-1",
		config.CacheBindingFor(writtenIn, loaded, "prod").WithCreatedToken(&ref, "u-1")))
	if !otherDirectory {
		// A login of prod since the record was written.
		setEntry(loaded, "prod", config.Server{URL: "https://r.ex", CacheBindingID: "b2"})
		require.NoError(t, loaded.Write())
	}
	return dir, store, key, ref, writtenIn
}

// TestTheReaderNoticesArePrintedOnce asserts that the exec plugin's two
// readers each print one notice for a record they moved to
// tokens-not-in-use.yaml, and one for another directory's record they
// deleted, with the key and the commands that revoke the token, also when
// told to be quiet, and nothing on a second call. The command that revokes
// another directory's token from there names that directory, whichever
// directory the run's remedies name.
func TestTheReaderNoticesArePrintedOnce(t *testing.T) {
	readers := map[string]func(t *testing.T, dir string, store config.CredStore, key string, p runtime.Prompter){
		"cachedResultOnce": func(t *testing.T, dir string, store config.CredStore, key string, p runtime.Prompter) {
			t.Helper()
			_, hit, err := tokenCmd{dir: dir, store: store}.cachedResultOnce(t.Context(), key, true, p, nil, "", anchorFor(dir))
			require.NoError(t, err)
			assert.False(t, hit)
		},
		"probeFlagCache": func(t *testing.T, dir string, store config.CredStore, _ string, p runtime.Prompter) {
			t.Helper()
			_, _, _, hit, _, _ := tokenCmd{dir: dir, store: store, anchor: anchorFor(dir)}.probeFlagCache("prod", "https://r.ex", "c-1", "", "", p)
			assert.False(t, hit)
		},
	}
	for name, read := range readers {
		for _, other := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, another directory %v", name, other), func(t *testing.T) {
				dir, store, key, ref, writtenIn := noticeFixture(t, other)
				var buf bytes.Buffer
				p := ui.New(&buf, nil, true, false)
				read(t, dir, store, key, p)
				prefix, ok := runtime.RemedyPrefix(dir)
				require.True(t, ok)
				lines := strings.Split(strings.TrimSpace(clierr.ExpandRemedies(buf.String(), prefix)), "\n")
				require.Len(t, lines, 1, "one notice: %q", buf.String())
				assert.Contains(t, lines[0], "token ext/token-nt01 may still work")
				if other {
					assert.Contains(t, lines[0], "not this directory, and was removed here")
					there, ok := runtime.RemedyPrefix(writtenIn)
					require.True(t, ok)
					assert.Contains(t, lines[0], "to revoke it in that directory, run: rancher"+there+" auth delete-token '"+key+"'")
					assert.Contains(t, lines[0], "if that directory no longer exists, read it with: "+clierr.ExpandRemedies(clierr.CheckToken(ref).String(), prefix)+"; then preview its delete with: "+clierr.ExpandRemedies(clierr.PreviewRevoke(ref).String(), prefix))
				} else {
					assert.Contains(t, lines[0], "is not in use (the credential of prod changed since it was cached)")
					assert.Contains(t, lines[0], "revoke it with: rancher"+prefix+" auth delete-token '"+config.KeptTokenKey("https://r.ex", ref)+"'")
				}
				buf.Reset()
				read(t, dir, store, key, p)
				assert.Empty(t, buf.String(), "the record left its key: nothing to report again")
			})
		}
	}
}
