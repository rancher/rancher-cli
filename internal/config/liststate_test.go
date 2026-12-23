package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listed is the fixture's records as auth list-tokens judges them, with a
// at the anchor.
func (x *readerFixture) listed(a *CacheAnchor) []ListedCachedCred {
	x.t.Helper()
	list, err := x.store.ListCachedCreds()
	require.NoError(x.t, err)
	return a.ListState(list)
}

// TestListStateJudgesEachRecordAsTheReaderDoes asserts inUse, reason and
// message of each kind of record auth list-tokens shows: a record in
// tokens-not-in-use.yaml has its stored reason; a record under a kept-token:
// key is not in use; a record a view that cannot be judged, or a config that
// ignores a config file of another version, proves nothing about is in use;
// a served record is in use; a record whose directory's stat fails with no
// permission is not in use for a reason that names no directory; a record
// of another directory, one that names a
// profile whose URL cannot be used, and one the config no longer serves,
// with or without a token reference, are not, each with its reason. Nothing
// is moved.
func TestListStateJudgesEachRecordAsTheReaderDoes(t *testing.T) {
	other := t.TempDir()
	login := func(c *Config) { s := c.Entry("prod"); s.CacheBindingID = "b2"; c.SetEntry("prod", s) }
	for _, tc := range []struct {
		name   string
		setup  func(x *readerFixture) // writes the records and changes the config
		anchor func(x *readerFixture) *CacheAnchor
		inUse  bool
		reason NotInUseReason
		msg    string
	}{
		{name: "a record in tokens-not-in-use.yaml", setup: func(x *readerFixture) {
			x.write(map[string]cachedCred{"k": x.ownRecord("t1")})
			x.edit(login)
			_, removed, err := x.read("k")
			require.ErrorIs(x.t, err, ErrNoToken)
			require.NotNil(x.t, removed)
		}, reason: NotInUseLogin, msg: "the credential of prod changed since it was cached"},
		{name: "a record under a kept-token: key", setup: func(x *readerFixture) {
			rec := x.ownRecord("t1")
			x.write(map[string]cachedCred{KeptTokenKey(rec.Server, *rec.TokenRef): rec})
		}, reason: NotInUseConfigChanged, msg: configChangedMessage},
		{name: "a view that cannot be judged", setup: func(x *readerFixture) {
			x.write(map[string]cachedCred{"k": x.ownRecord("t1")})
			x.edit(login)
		}, anchor: func(x *readerFixture) *CacheAnchor {
			a := testAnchor(x.t, x.dir)
			a.Stamp = "another stamp"
			return a
		}, inUse: true},
		{name: "a config that ignores a config file of another version", setup: func(x *readerFixture) {
			x.write(map[string]cachedCred{"k": x.ownRecord("t1")})
			x.edit(login)
		}, anchor: func(x *readerFixture) *CacheAnchor {
			a := testAnchor(x.t, x.dir)
			cfg := *a.Cfg
			cfg.ignoredFile = true
			a.Cfg = &cfg
			return a
		}, inUse: true},
		{name: "a served record", setup: func(x *readerFixture) {
			x.write(map[string]cachedCred{"k": x.ownRecord("t1")})
		}, inUse: true},
		{name: "a record of another directory", setup: func(x *readerFixture) {
			rec := x.ownRecord("t1")
			rec.Dir = other
			x.write(map[string]cachedCred{"k": rec})
		}, reason: NotInUseOtherDirectory, msg: "written in " + other + ", not this directory"},
		{name: "a record whose directory's stat fails with no permission", setup: func(x *readerFixture) {
			rec := x.ownRecord("t1")
			rec.Dir = other
			x.write(map[string]cachedCred{"k": rec})
			x.failStat(other)
		}, reason: NotInUseConfigChanged, msg: configChangedMessage},
		{name: "a record naming a profile whose URL cannot be used", setup: func(x *readerFixture) {
			x.write(map[string]cachedCred{"k": x.ownRecord("t1")})
			x.edit(func(c *Config) { s := c.Entry("prod"); s.URL = "https://r.ex/p@x"; c.SetEntry("prod", s) })
		}, reason: NotInUseEntryURLUnusable, msg: entryURLUnusableMessage},
		{name: "a record the config no longer serves", setup: func(x *readerFixture) {
			x.write(map[string]cachedCred{"k": x.ownRecord("t1")})
			x.edit(login)
		}, reason: NotInUseLogin, msg: "the credential of prod changed since it was cached"},
		{name: "a record the server refused that the config serves", setup: func(x *readerFixture) {
			rec := x.ownRecord("t1")
			rec.RefusedAt, rec.RefusedAnswer = time.Now(), AnswerUnauthorized
			x.write(map[string]cachedCred{"k": rec})
		}, reason: NotInUseRefusedByServer, msg: "the server refused it when the exec plugin checked it (HTTP 401)"},
		{name: "a record the server refused, in a view that cannot be judged", setup: func(x *readerFixture) {
			rec := x.ownRecord("t1")
			rec.RefusedAt, rec.RefusedAnswer = time.Now(), AnswerNoCluster
			x.write(map[string]cachedCred{"k": rec})
		}, anchor: func(x *readerFixture) *CacheAnchor {
			a := testAnchor(x.t, x.dir)
			a.Stamp = "another stamp"
			return a
		}, reason: NotInUseRefusedByServer, msg: "the server refused it when the exec plugin checked it (HTTP 404, no cluster available)"},
		{name: "a record the server refused with a response outside the fixed list", setup: func(x *readerFixture) {
			rec := x.ownRecord("t1")
			rec.RefusedAt, rec.RefusedAnswer = time.Now(), "\x1b[2Jtext from elsewhere"
			x.write(map[string]cachedCred{"k": rec})
		}, reason: NotInUseRefusedByServer, msg: "the server refused it when the exec plugin checked it"},
		{name: "a record with no token reference the config no longer serves", setup: func(x *readerFixture) {
			rec := x.ownRecord("t1")
			rec.TokenRef = nil
			x.write(map[string]cachedCred{"k": rec})
			x.edit(login)
		}, reason: NotInUseLogin, msg: "the credential of prod changed since it was cached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newReaderFixture(t)
			tc.setup(x)
			a := testAnchor(t, x.dir)
			if tc.anchor != nil {
				a = tc.anchor(x)
			}
			before, beforeNotInUse := x.files()
			got := x.listed(a)
			require.Len(t, got, 1)
			assert.Equal(t, tc.inUse, got[0].InUse)
			assert.Equal(t, tc.reason, got[0].Reason)
			assert.Equal(t, tc.msg, got[0].Message)
			after, afterNotInUse := x.files()
			assert.Equal(t, before, after, "listing moves nothing")
			assert.Equal(t, beforeNotInUse, afterNotInUse, "listing moves nothing")
		})
	}
}

// TestListStateShowsATokenInBothFilesOnce asserts that a token found in
// both cache files (a move whose second write failed) is one item: the
// record at its key when the config serves it there, the copy in
// tokens-not-in-use.yaml otherwise.
func TestListStateShowsATokenInBothFilesOnce(t *testing.T) {
	for _, served := range []bool{true, false} {
		t.Run("served "+strconv.FormatBool(served), func(t *testing.T) {
			x := newReaderFixture(t)
			rec := x.ownRecord("t1")
			x.write(map[string]cachedCred{"k": rec})
			_, err := SeedTokensNotInUseForTest(x.dir, "k")
			require.NoError(t, err)
			x.write(map[string]cachedCred{"k": rec})
			if !served {
				x.edit(func(c *Config) { s := c.Entry("prod"); s.CacheBindingID = "b2"; c.SetEntry("prod", s) })
			}
			inUse, notInUse := x.files()
			require.Len(t, inUse, 1)
			require.Len(t, notInUse, 1, "the token is in both files")
			got := x.listed(testAnchor(t, x.dir))
			require.Len(t, got, 1, "one item per token")
			assert.Equal(t, served, got[0].InUse)
			want := TokenCacheFile
			if !served {
				want = TokensNotInUseFile
			}
			assert.Equal(t, want, got[0].File)
		})
	}
}

// TestNotInUseReasonsListsEveryValue asserts that NotInUseReasons, which the
// descriptions of auth list-tokens and config status are built from, holds
// every constant of type NotInUseReason declared in this package, once, each
// with a meaning.
func TestNotInUseReasonsListsEveryValue(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	var declared []NotInUseReason
	fset := token.NewFileSet()
	for _, path := range files {
		f, err := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, err)
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok || len(spec.Values) != 1 {
				return true
			}
			if id, ok := spec.Type.(*ast.Ident); ok && id.Name == "NotInUseReason" {
				if lit, ok := spec.Values[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					v, err := strconv.Unquote(lit.Value)
					require.NoError(t, err)
					declared = append(declared, NotInUseReason(v))
				}
			}
			return true
		})
	}
	require.NotEmpty(t, declared)
	var listed []NotInUseReason
	for _, r := range NotInUseReasons() {
		assert.NotEmpty(t, r.Meaning, "%s has a meaning", r.Reason)
		listed = append(listed, r.Reason)
	}
	slices.Sort(declared)
	slices.Sort(listed)
	assert.Equal(t, declared, listed)
}
