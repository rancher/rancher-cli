package config

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// stamped is c carrying the binding stamp s, as a load after the stamp was
// read does.
func stamped(c *Config, s string) *Config {
	c.BindingStamp = s
	return c
}

// ownerConfig is a directory with entries of two users for one URL: alice's
// prod and staging, with prod current, her plugin login entry, bob's
// entry and an entry that records no owner, and an entry at another URL.
func ownerConfig() *Config {
	return &Config{DefaultProfile: "prod", TokenReuse: true, Profiles: map[string]Server{
		"prod":      {URL: "https://r.ex", CacheBindingID: "b-prod", User: UserByID("u-alice")},
		"staging":   {URL: "https://r.ex", CacheBindingID: "b-staging", User: UserByID("u-alice")},
		"bobs":      {URL: "https://r.ex", CacheBindingID: "b-bob", User: UserByID("u-bob")},
		"unowned":   {URL: "https://r.ex", CacheBindingID: "b-unowned"},
		"elsewhere": {URL: "https://other.ex", CacheBindingID: "b-else", User: UserByID("u-alice")},
	},
		PluginLogins: map[string]Server{
			"exec-login-r.ex":   {URL: "https://r.ex", CacheBindingID: "b-plugin", User: UserByID("u-alice"), Provenance: clierr.ProvenanceExecLogin},
			"exec-login-r.ex-b": {URL: "https://r.ex", CacheBindingID: "b-plugin-bob", User: UserByID("u-bob"), Provenance: clierr.ProvenanceExecLogin},
		}}
}

// TestExecLoginEntryNameForNamesTheServerAndTheUser asserts a plugin login
// entry's name is the server's with the user id after it, the name of the
// server alone for a call without one, and that the longest name the
// credential store takes is the 500-character account less the plugin login
// prefix, the 32-character id and the colon.
func TestExecLoginEntryNameForNamesTheServerAndTheUser(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "exec-login-r.example.com-u-abc12", ExecLoginEntryNameFor("https://r.example.com", "u-abc12", ""))
	assert.Equal(t, "exec-login-r.example.com-8443-u-abc12", ExecLoginEntryNameFor("https://r.example.com:8443", "u-abc12", ""))
	assert.Equal(t, ExecLoginEntryName("https://r.example.com"), ExecLoginEntryNameFor("https://r.example.com", "", ""))
	assert.Nil(t, ValidateEntryName("x"))
	assert.NotNil(t, ValidateEntryName(ExecLoginEntryNameFor("https://r.example.com", "u-abc12", "")), "the reserved prefix keeps it out of auth login")
	assert.Equal(t, 454, MaxEntryNameLength)
	longest := ExecLoginPrefix + strings.Repeat("x", MaxEntryNameLength-len(ExecLoginPrefix))
	assert.Equal(t, 500, len(keychainAccount(yamlHex(identityIDLen), longest)))
	assert.Less(t, len(keychainAccount(yamlHex(identityIDLen), strings.Repeat("x", MaxEntryNameLength))), 500, "a profile's prefix is the shorter one")
}

// TestTheOwnerRecordIsBoundToTheEntriesRecordingTheUser asserts the record
// of a call with --user-id and no --name: bound exactly to the entries for
// the URL that record the user, each with its id, and to the setting, and
// carrying the user id and an empty current server field; an entry of another
// user or with no owner is not in it.
func TestTheOwnerRecordIsBoundToTheEntriesRecordingTheUser(t *testing.T) {
	t.Parallel()
	cfg := ownerConfig()
	on := true
	got := CacheBindingForOwner("/d", cfg, "https://r.ex", "u-alice", "").record("tok", time.Time{}, "", "https://r.ex", "c-1")
	current := ""
	assert.Equal(t, cachedCred{
		Token: "tok", Server: "https://r.ex", Cluster: "c-1", Version: cacheRecordVersion, Dir: "/d", Kind: recordOwner, UserID: "u-alice",
		Entries:       &[]cachedEntry{{Name: "exec-login-r.ex", BindingID: "b-plugin"}, {Name: "prod", BindingID: "b-prod"}, {Name: "staging", BindingID: "b-staging"}},
		CurrentServer: &current, TokenReuse: &on,
	}, got)

	for _, name := range []string{"prod", "staging", "bobs"} {
		moved := ownerConfig()
		moved.DefaultProfile = name
		got = CacheBindingForOwner("/d", moved, "https://r.ex", "u-alice", "").record("tok", time.Time{}, "", "https://r.ex", "c-1")
		require.NotNil(t, got.CurrentServer)
		assert.Empty(t, *got.CurrentServer, "the current server is no input, whichever entry it is: %s", name)
	}

	assert.False(t, CacheBindingForOwner("/d", nil, "https://r.ex", "u-alice", "").built, "no config gives no binding")
	assert.False(t, CacheBindingForOwner("/d", cfg, "https://r.ex", "", "").built, "and no user")
	empty := CacheBindingForOwner("/d", cfg, "https://r.ex", "u-nobody", "").record("tok", time.Time{}, "", "https://r.ex", "c-1")
	require.NotNil(t, empty.Entries)
	assert.Empty(t, *empty.Entries, "a user with no entry has the empty list, which stays true until one appears")
}

// TestAnOwnerRecordIsServedOnlyWhileTheUsersEntriesAreAsTheyWere asserts
// each part of the owner record's binding is needed: the list of names,
// each entry's id, the exactness of the list (an entry that records the
// user appears, becomes the user's, or goes), the setting and the user id;
// and that a change of another
// user's entry, or of the current server, leaves the record served.
func TestAnOwnerRecordIsServedOnlyWhileTheUsersEntriesAreAsTheyWere(t *testing.T) {
	t.Parallel()
	const server = "https://r.ex"
	dir := "/d"
	anchorFor := func(c *Config) *CacheAnchor { return &CacheAnchor{Dir: dir, Stamp: "s", Cfg: stamped(c, "s")} }
	record := func() cachedCred {
		return CacheBindingForOwner(dir, ownerConfig(), server, "u-alice", "").record("tok", time.Time{}, "", server, "c-1")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Config)
		served bool
	}{
		{"nothing changes", func(*Config) {}, true},
		{"another user's entry is added", func(c *Config) {
			c.SetEntry("more-bob", Server{URL: server, User: UserByID("u-bob"), CacheBindingID: "b-more"})
		}, true},
		{"another user's entry changes", func(c *Config) { s := c.Entry("bobs"); s.CacheBindingID = "b-bob2"; c.SetEntry("bobs", s) }, true},
		{"another user's entry goes", func(c *Config) { c.DeleteEntry("bobs") }, true},
		{"an entry at another URL changes", func(c *Config) { s := c.Entry("elsewhere"); s.CacheBindingID = "x"; c.SetEntry("elsewhere", s) }, true},
		{"an entry of the user's changes id", func(c *Config) { s := c.Entry("staging"); s.CacheBindingID = "b-staging2"; c.SetEntry("staging", s) }, false},
		{"the plugin login entry changes id", func(c *Config) {
			s := c.Entry("exec-login-r.ex")
			s.CacheBindingID = "x"
			c.SetEntry("exec-login-r.ex", s)
		}, false},
		{"an entry of the user's goes", func(c *Config) { c.DeleteEntry("staging") }, false},
		{"a new entry of the user's appears", func(c *Config) {
			c.SetEntry("more", Server{URL: server, User: UserByID("u-alice"), CacheBindingID: "b-more"})
		}, false},
		{"an entry with no owner becomes the user's", func(c *Config) { s := c.Entry("unowned"); s.User = UserByID("u-alice"); c.SetEntry("unowned", s) }, false},
		{"another user's entry becomes the user's", func(c *Config) { s := c.Entry("bobs"); s.User = UserByID("u-alice"); c.SetEntry("bobs", s) }, false},
		{"an entry of the user's becomes another user's", func(c *Config) { s := c.Entry("staging"); s.User = UserByID("u-bob"); c.SetEntry("staging", s) }, false},
		{"the current server moves to another of the user's", func(c *Config) { c.DefaultProfile = "staging" }, true},
		{"the current server moves off the user's entries", func(c *Config) { c.DefaultProfile = "bobs" }, true},
		{"token reuse is turned off", func(c *Config) { c.TokenReuse = false }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ownerConfig()
			tc.mutate(cfg)
			assert.Equal(t, tc.served, anchorFor(cfg).valid(record()))
		})
	}
	t.Run("the record is judged by its own user id", func(t *testing.T) {
		rec := record()
		rec.UserID = "u-bob"
		assert.False(t, anchorFor(ownerConfig()).valid(rec), "bob's entries are not the list it carries")
		rec.UserID = ""
		assert.False(t, anchorFor(ownerConfig()).valid(rec), "an owner record with no user is never served")
	})
	t.Run("the shape of the kind", func(t *testing.T) {
		for name, mutate := range map[string]func(*cachedCred){
			"an entry bound by id":        func(r *cachedCred) { r.Entry, r.BindingID = "prod", "b-prod" },
			"an identified entry":         func(r *cachedCred) { r.Identified = "prod" },
			"no list":                     func(r *cachedCred) { r.Entries = nil },
			"no setting":                  func(r *cachedCred) { r.TokenReuse = nil },
			"no current server":           func(r *cachedCred) { r.CurrentServer = nil },
			"a name the lookup would use": func(r *cachedCred) { r.Name = "prod" },
		} {
			rec := record()
			mutate(&rec)
			assert.False(t, anchorFor(ownerConfig()).valid(rec), name)
		}
	})
}

// TestTheIdentifiedRecordListsOnlyThePluginLoginEntriesRecordingTheUser
// asserts the exact list of an identified call's record, for a call with
// --user-id, holds the plugin login entries that record that user, so
// another user's plugin login entry changing leaves it served and the
// user's own ends it; without --user-id it holds the ones that record the
// user the identified entry records, and none for an entry that records none.
func TestTheIdentifiedRecordListsOnlyThePluginLoginEntriesRecordingTheUser(t *testing.T) {
	t.Parallel()
	const server = "https://r.ex"
	anchorFor := func(c *Config) *CacheAnchor { return &CacheAnchor{Dir: "/d", Stamp: "s", Cfg: stamped(c, "s")} }
	rec := func(user string) cachedCred {
		return CacheBindingForIdentified("/d", ownerConfig(), server, "prod", user, "").record("tok", time.Time{}, "prod", server, "c-1")
	}
	alice := rec("u-alice")
	assert.Equal(t, "u-alice", alice.UserID)
	require.NotNil(t, alice.Entries)
	assert.Equal(t, []cachedEntry{{Name: "exec-login-r.ex", BindingID: "b-plugin"}}, *alice.Entries)
	fromEntry := CacheBindingForIdentified("/d", ownerConfig(), server, "prod", "", "")
	assert.False(t, fromEntry.Refused(), "without --user-id the user prod records picks one plugin login entry")
	entryAlice := fromEntry.record("tok", time.Time{}, "prod", server, "c-1")
	assert.Empty(t, entryAlice.UserID, "the recorded user is no typed --user-id")
	require.NotNil(t, entryAlice.Entries)
	assert.Equal(t, []cachedEntry{{Name: "exec-login-r.ex", BindingID: "b-plugin"}}, *entryAlice.Entries)
	bobs := CacheBindingForIdentified("/d", ownerConfig(), server, "bobs", "", "").record("tok", time.Time{}, "bobs", server, "c-1")
	require.NotNil(t, bobs.Entries)
	assert.Equal(t, []cachedEntry{{Name: "exec-login-r.ex-b", BindingID: "b-plugin-bob"}}, *bobs.Entries)
	unowned := CacheBindingForIdentified("/d", ownerConfig(), server, "unowned", "", "").record("tok", time.Time{}, "unowned", server, "c-1")
	require.NotNil(t, unowned.Entries)
	assert.Empty(t, *unowned.Entries, "an entry that records no user falls back to no plugin login")
	withUser := CacheBindingForIdentified("/d", ownerConfig(), server, "unowned", "u-bob", "").record("tok", time.Time{}, "unowned", server, "c-1")
	require.NotNil(t, withUser.Entries)
	assert.Equal(t, []cachedEntry{{Name: "exec-login-r.ex-b", BindingID: "b-plugin-bob"}}, *withUser.Entries, "a typed --user-id picks the plugin login of that user")

	assert.True(t, anchorFor(ownerConfig()).valid(alice))
	other := ownerConfig()
	s := other.Entry("exec-login-r.ex-b")
	s.CacheBindingID = "x"
	other.SetEntry("exec-login-r.ex-b", s)
	assert.True(t, anchorFor(other).valid(alice), "another user's plugin login entry changing leaves the record served")
	own := ownerConfig()
	s = own.Entry("exec-login-r.ex")
	s.CacheBindingID = "x"
	own.SetEntry("exec-login-r.ex", s)
	assert.False(t, anchorFor(own).valid(alice))
	second := ownerConfig()
	second.SetEntry("exec-login-two", Server{URL: server, User: UserByID("u-alice"), CacheBindingID: "b2", Provenance: clierr.ProvenanceExecLogin})
	assert.False(t, anchorFor(second).valid(alice), "a second entry of the user's refuses the fallback")
}

// TestTheFallbackFiltersByTheAuthConfigTheEntryRecords asserts a call that
// names an entry recording a user and an auth config, and gives neither,
// falls back to the plugin logins of that user, the ones that recorded the
// entry's auth config before the ones that recorded none; a typed auth config
// takes the place of the entry's; and the record of that call is bound to the
// auth config of each listed entry, so a listed entry recording one later
// ends it.
func TestTheFallbackFiltersByTheAuthConfigTheEntryRecords(t *testing.T) {
	t.Parallel()
	const server = "https://r.ex"
	build := func() *Config {
		return &Config{TokenReuse: true, Profiles: map[string]Server{
			"prod":  {URL: server, CacheBindingID: "b-prod", User: UserByID("u-alice"), AuthConfig: "ldap"},
			"plain": {URL: server, CacheBindingID: "b-plain", User: UserByID("u-alice")},
		},
			PluginLogins: map[string]Server{
				"exec-login-a":  {URL: server, CacheBindingID: "b-a", User: UserByID("u-alice"), AuthConfig: "ldap", Provenance: clierr.ProvenanceExecLogin},
				"exec-login-b":  {URL: server, CacheBindingID: "b-b", User: UserByID("u-alice"), AuthConfig: "github", Provenance: clierr.ProvenanceExecLogin},
				"exec-login-c":  {URL: server, CacheBindingID: "b-c", User: UserByID("u-alice"), Provenance: clierr.ProvenanceExecLogin},
				"exec-login-bo": {URL: server, CacheBindingID: "b-bo", User: UserByID("u-bob"), AuthConfig: "ldap", Provenance: clierr.ProvenanceExecLogin},
			}}
	}
	cfg := build()
	assert.Equal(t, []string{"exec-login-a"}, cfg.AnsweringFallbackPluginEntries(server, "prod", "", ""), "the entry's auth config, then the user's logins that recorded it")
	assert.Equal(t, []string{"exec-login-b"}, cfg.AnsweringFallbackPluginEntries(server, "prod", "", "github"), "a typed auth config takes its place")
	assert.Equal(t, []string{"exec-login-a", "exec-login-b", "exec-login-c"}, cfg.AnsweringFallbackPluginEntries(server, "plain", "", ""), "an entry that records no auth config filters by the user alone")
	assert.Equal(t, []string{"exec-login-a", "exec-login-c"}, cfg.fallbackPluginEntries(server, "prod", "", ""), "the list holds the entries that recorded it and those that recorded none")

	rec := CacheBindingForIdentified("/d", cfg, server, "prod", "", "").record("tok", time.Time{}, "prod", server, "c-1")
	require.NotNil(t, rec.Entries)
	assert.Equal(t, []cachedEntry{{Name: "exec-login-a", BindingID: "b-a", AuthConfig: "ldap"}, {Name: "exec-login-c", BindingID: "b-c"}}, *rec.Entries)
	assert.Empty(t, rec.AuthConfig, "the entry's auth config is no typed --auth-provider")
	anchorFor := func(c *Config) *CacheAnchor { return &CacheAnchor{Dir: "/d", Stamp: "s", Cfg: stamped(c, "s")} }
	assert.True(t, anchorFor(build()).valid(rec))
	later := build()
	c := later.Entry("exec-login-c")
	c.AuthConfig = "ldap"
	later.SetEntry("exec-login-c", c)
	assert.False(t, anchorFor(later).valid(rec), "a listed entry that recorded an auth config since ends the record")
}

// TestARecordIsServedOnlyUnderTheKeyOfItsUser asserts a record carries the
// user id its key carries: a record of a call with --user-id is not served
// under the key of a call without one, nor under another user's key, and a
// record with no user id is not served under a key that carries one.
func TestARecordIsServedOnlyUnderTheKeyOfItsUser(t *testing.T) {
	t.Parallel()
	cfg := ownerConfig()
	a := &CacheAnchor{Dir: "/d", Stamp: "s", Cfg: stamped(cfg, "s")}
	owned := CacheBindingForOwner("/d", cfg, "https://r.ex", "u-alice", "").record("tok", time.Time{}, "", "https://r.ex", "c-1")
	plain := CacheBindingForServer("/d", &Config{}, "https://none.ex", false).record("tok", time.Time{}, "kube", "https://none.ex", "c-1")
	for _, tc := range []struct {
		name   string
		key    string
		rec    cachedCred
		served bool
	}{
		{"its own key", CacheKeyFor("", "r.ex", "c-1", "u-alice", ""), owned, true},
		{"another user's key", CacheKeyFor("", "r.ex", "c-1", "u-bob", ""), owned, false},
		{"the key of a call without a user", CacheKeyFor("", "r.ex", "c-1", "", ""), owned, false},
		{"a user's key, the record carrying none", CacheKeyFor("kube", "none.ex", "c-1", "u-alice", ""), plain, false},
		{"a record with no user under its own key", CacheKeyFor("kube", "none.ex", "c-1", "", ""), plain, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.served {
				assert.True(t, userIDOfKey(tc.key) == tc.rec.UserID)
			}
			if tc.rec.Kind == recordOwner {
				assert.Equal(t, tc.served, a.validFor(tc.key, tc.rec))
				return
			}
			bare := &CacheAnchor{Dir: "/d", Stamp: "s", Cfg: stamped(&Config{}, "s")}
			assert.Equal(t, tc.served, bare.validFor(tc.key, tc.rec))
		})
	}
	assert.Equal(t, "u-abc12", userIDOfKey(CacheKeyFor("n", "r.ex", "c", "u-abc12", "")))
	assert.Empty(t, userIDOfKey(CacheKeyFor("n", "r.ex", "c", "", "")))
}

// TestAnOwnerRecordIsStoredAndReadBack asserts an owner record written
// through the store is read back for the same user and slot, and not for
// another.
func TestAnOwnerRecordIsStoredAndReadBack(t *testing.T) {
	dir := t.TempDir()
	cfg := ownerConfig()
	cfg.SetPath(FilePath(dir))
	require.NoError(t, cfg.Write())
	store := NewFileStore(dir)
	canon := CanonicalDir(dir)
	loaded, err := Load(FilePath(dir))
	require.NoError(t, err)
	key := CacheKeyFor("", "https://r.ex", "c-1", "u-alice", "")
	require.NoError(t, store.SetCachedCred(key, "tok", time.Now().Add(time.Hour), "", "https://r.ex", "c-1", CacheBindingForOwner(canon, loaded, "https://r.ex", "u-alice", "")))
	anchor := NewCacheAnchor(dir).WithConfig(loaded)
	got, _, err := store.GetCachedCred(key, anchor)
	require.NoError(t, err)
	assert.Equal(t, "tok", got)
	_, _, err = store.GetCachedCred(CacheKeyFor("", "https://r.ex", "c-1", "u-bob", ""), anchor)
	assert.ErrorIs(t, err, ErrNoToken)
}
