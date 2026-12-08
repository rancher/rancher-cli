package cli

import (
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

const (
	ownerTestServer  = "https://rancher.example.com"
	ownerTestCluster = "c-abc"
)

// seedRecord is a cached kubectl credential the exec plugin created a token
// for: the record of a call with --user-id user, through authConfig when it
// is not empty. The owner is the user the server reported for the token.
type seedRecord struct {
	name       string
	user       string
	authConfig string
	owner      string
	// identified is a record of a call whose --name is the name of an entry,
	// when the call did not use that entry's own credential. Without it, the
	// name of the record decides which entry it belongs to: a name that is
	// not the name of an entry, such as ctx-a, belongs to no entry; an
	// entry's name, or that name with the cluster appended (alice or
	// alice-c-abc), belongs to that entry, and the record is then that
	// entry's own credential.
	identified bool
	noRef      bool
	emptyToken bool
	expired    bool
}

func (r seedRecord) key() string {
	return config.CacheKeyFor(r.name, ownerTestServer, ownerTestCluster, r.user, r.authConfig)
}

func (r seedRecord) token() string {
	if r.emptyToken {
		return ""
	}
	return "tok-" + r.name
}

// ownerCacheFixture is a directory with the entries alice (the default
// profile, user user-alice) and bob (user user-bob) at one server, each
// recording the auth config okta unless the row says otherwise. The records
// are seeded first, then the config is written and handed to the completion.
type ownerCacheFixture struct {
	t   *testing.T
	dir string
	cfg *config.Config
}

func newOwnerCacheFixture(t *testing.T, aliceAuthConfig string, aliceHasNoUser bool) *ownerCacheFixture {
	t.Helper()
	keyring.MockInit()
	storedProfileUnset(t)
	t.Setenv(config.EnvToken, "")
	t.Setenv(config.EnvURL, "")
	t.Setenv(config.EnvProfile, "")
	alice := config.Server{URL: ownerTestServer, User: config.UserByID("user-alice"), AuthConfig: aliceAuthConfig, CacheBindingID: "b-alice"}
	if aliceHasNoUser {
		alice.User = config.User{}
	}
	return &ownerCacheFixture{t: t, dir: t.TempDir(), cfg: &config.Config{
		DefaultProfile: "alice",
		Profiles: map[string]config.Server{
			"alice": alice,
			"bob":   {URL: ownerTestServer, User: config.UserByID("user-bob"), AuthConfig: "okta", CacheBindingID: "b-bob"},
		},
	}}
}

func (f *ownerCacheFixture) seed(r seedRecord) {
	f.t.Helper()
	var binding config.CacheBinding
	if r.identified {
		binding = config.CacheBindingForLookup(f.dir, f.cfg, ownerTestServer, r.name, "", r.user, r.authConfig, false)
	} else {
		binding = config.CacheBindingForSeedOf(f.dir, f.cfg, r.name, ownerTestServer, ownerTestCluster, r.user, r.authConfig)
	}
	var ref *clierr.TokenRef
	if !r.noRef {
		ref = &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-" + r.name}
	}
	expiry := time.Now().Add(time.Hour)
	if r.expired {
		expiry = time.Now().Add(-time.Hour)
	}
	require.NoError(f.t, config.NewFileStore(f.dir).SetCachedCred(r.key(), r.token(), expiry, r.name, ownerTestServer, ownerTestCluster,
		binding.WithCreatedToken(ref, r.owner)))
}

// finish writes the config and makes it the one the completion reads.
func (f *ownerCacheFixture) finish() {
	f.t.Helper()
	f.cfg.SetPath(config.FilePath(f.dir))
	require.NoError(f.t, f.cfg.Write())
	setStoredConfigForTest(f.t, f.cfg, f.dir)
}

// readerKeys are the keys of the records the cluster reader returns under an
// anchor of the config written to the directory.
func (f *ownerCacheFixture) readerKeys() []string {
	f.t.Helper()
	loaded, err := config.Load(config.FilePath(f.dir))
	require.NoError(f.t, err)
	entries, err := config.ReadOnlyCachedCredsForClusterWithTokens(f.dir, ownerTestServer, ownerTestCluster, config.NewCacheAnchor(f.dir).WithConfig(loaded))
	require.NoError(f.t, err)
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		keys = append(keys, e.Key)
	}
	return keys
}

// TestCompletionUsesOnlyACachedTokenCreatedForTheProfilesUser asserts which
// cached kubectl credentials a completion uses for its token when
// RANCHER_CLI_TOKEN is not set and the file credential store has none. It uses
// the profile's own credential when the profile has exactly one. When the
// profile has no own credential, it uses a token the exec plugin created for
// the user and auth config the profile records, if there is exactly one. Two
// own credentials of the profile give no token, whatever else is cached. Only
// a call with --user-id and --auth-provider records an auth config, which the
// plugin checks against the token it created. These give no token: a record
// whose token the server reported for another user, a record with no token
// reference that is not the profile's own credential, a record made through
// another auth config or with none, a record for a profile that records no
// auth config, an expired record, a record made under an earlier login, a
// record with an empty token, and two records that both qualify. Before each
// of these rows the test asserts what the reader the cluster completion uses
// returns: the seeded records, or none for an earlier login and an expired
// record. For the rows where it returns the records, the profile check is then
// the reason the row gives no token.
func TestCompletionUsesOnlyACachedTokenCreatedForTheProfilesUser(t *testing.T) {
	alice := seedRecord{name: "ctx-a", user: "user-alice", authConfig: "okta", owner: "user-alice"}
	aliceIdentified := seedRecord{name: "alice", user: "user-alice", authConfig: "okta", owner: "user-alice", identified: true}
	aliceOwn := seedRecord{name: "alice-c-abc", user: "user-alice", authConfig: "okta", owner: "user-alice"}
	alice2Own := seedRecord{name: "alice2-c-abc", user: "user-alice", authConfig: "okta", owner: "user-alice"}
	aliceOwnByName := seedRecord{name: "alice", user: "user-alice", authConfig: "okta", owner: "user-alice"}
	bobs := seedRecord{name: "ctx-b", user: "user-bob", authConfig: "okta", owner: "user-bob"}
	with := func(r seedRecord, edit func(*seedRecord)) seedRecord {
		edit(&r)
		return r
	}
	// noToken makes the record have no token reference. Such a record
	// qualifies only as the profile's own credential, never as a token created
	// for its user. A real own credential can have a reference: on a server
	// with ext tokens the plugin creates a token on every call.
	noToken := func(r *seedRecord) { r.noRef = true }
	for _, tc := range []struct {
		name string
		// profileNoAuthConfig is a default profile that records no auth config,
		// as a pasted token or an older login does.
		profileNoAuthConfig bool
		profileAuthConfig   string
		profileHasNoUser    bool
		secondProfile       bool
		flagProfile         string
		advanceAlice        bool
		records             []seedRecord
		// refused is a row whose records the cluster reader does not return.
		refused bool
		want    string
	}{
		{name: "a token created for the default profile's user", records: []seedRecord{alice}, want: "tok-ctx-a"},
		{name: "a token of a call whose --name is the profile's entry", records: []seedRecord{aliceIdentified}, want: "tok-alice"},
		{name: "a token created for another user", records: []seedRecord{bobs}},
		{name: "a token whose reported owner is empty", records: []seedRecord{with(alice, func(r *seedRecord) { r.owner = "" })}},
		{name: "two tokens created for the user", records: []seedRecord{alice, with(alice, func(r *seedRecord) { r.name = "ctx-c" })}},
		{name: "a profile with no recorded user", profileHasNoUser: true, records: []seedRecord{bobs}},
		{name: "a profile with no recorded user and a token with no owner", profileHasNoUser: true, records: []seedRecord{with(alice, func(r *seedRecord) { r.owner = "" })}},
		{name: "a profile selected with --profile and a token of its user", flagProfile: "bob", records: []seedRecord{bobs}, want: "tok-ctx-b"},
		{name: "a profile selected with --profile and a token of the default's user", flagProfile: "bob", records: []seedRecord{alice}},
		{name: "a record made under an earlier login of the entry", advanceAlice: true, refused: true, records: []seedRecord{alice}},
		{name: "an expired record", refused: true, records: []seedRecord{with(alice, func(r *seedRecord) { r.expired = true })}},
		{name: "a record with an empty token", records: []seedRecord{with(alice, func(r *seedRecord) { r.emptyToken = true })}},
		{name: "a record with no token reference", records: []seedRecord{with(alice, func(r *seedRecord) { r.noRef = true })}},
		{name: "another auth config than the profile records", profileAuthConfig: "keycloak", records: []seedRecord{alice}},
		{name: "an auth config when the profile records none", profileNoAuthConfig: true, records: []seedRecord{alice}},
		{name: "no auth config when the profile records one", records: []seedRecord{with(alice, func(r *seedRecord) { r.authConfig = "" })}},
		{name: "no auth config on either side", profileNoAuthConfig: true, records: []seedRecord{with(alice, func(r *seedRecord) { r.authConfig = "" })}},
		{name: "no auth config on either side, a token of a call whose --name is the profile's entry", profileNoAuthConfig: true, records: []seedRecord{with(aliceIdentified, func(r *seedRecord) { r.authConfig = "" })}},
		{name: "the profile's own credential beside a token created for its user", records: []seedRecord{aliceOwn, alice}, want: "tok-alice-c-abc"},
		{name: "two own credentials of the profile beside a token created for its user", records: []seedRecord{with(aliceOwn, noToken), with(aliceOwnByName, noToken), alice}},
		{name: "the profile's own credential beside a second profile of the same user", secondProfile: true, records: []seedRecord{aliceOwn, alice2Own}, want: "tok-alice-c-abc"},
		{name: "a token created for the user beside the own credential of a second profile of the same user", secondProfile: true, records: []seedRecord{alice, alice2Own}},
		{name: "the profile's own credential, a profile that records no auth config", profileNoAuthConfig: true, records: []seedRecord{with(aliceOwn, func(r *seedRecord) { r.authConfig = "" })}, want: "tok-alice-c-abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authConfig := tc.profileAuthConfig
			if authConfig == "" && !tc.profileNoAuthConfig {
				authConfig = "okta"
			}
			f := newOwnerCacheFixture(t, authConfig, tc.profileHasNoUser)
			if tc.secondProfile {
				f.cfg.Profiles["alice2"] = config.Server{URL: ownerTestServer, User: config.UserByID("user-alice"), AuthConfig: "okta", CacheBindingID: "b-alice2"}
			}
			for _, r := range tc.records {
				f.seed(r)
			}
			if tc.advanceAlice {
				entry := f.cfg.Entry("alice")
				require.NoError(t, config.AdvanceCacheBinding(&entry))
				f.cfg.Profiles["alice"] = entry
			}
			f.finish()
			if tc.flagProfile != "" {
				completionProfile(t, tc.flagProfile)
			}

			var seeded []string
			for _, r := range tc.records {
				seeded = append(seeded, r.key())
			}
			if tc.refused {
				assert.Empty(t, f.readerKeys(), "the cluster reader does not return the records")
			} else {
				assert.ElementsMatch(t, seeded, f.readerKeys(), "the cluster reader returns every seeded record")
			}

			got := resolveCompletionToken(ownerTestCluster)
			assert.Equal(t, tc.want, got.Token)
			assert.Equal(t, tc.want != "", got.IDOnly)
		})
	}
}
