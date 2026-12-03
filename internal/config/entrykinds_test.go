package config

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// entryKind is which kinds of entry may write a key of Server.
type entryKind struct {
	profile, pluginLogin bool
}

var (
	bothKinds       = entryKind{profile: true, pluginLogin: true}
	pluginLoginOnly = entryKind{pluginLogin: true}
)

// serverKeyKinds is, for every key of Server, the kinds that may write it.
// provenance is written by both kinds, but its value execLogin by a plugin
// login only: the profile below carries that value, and its row says a
// profile writes no provenance then.
var serverKeyKinds = map[string]entryKind{
	"url":                    bothKinds,
	"ca":                     bothKinds,
	"caFingerprint":          bothKinds,
	"caFromEnvironment":      bothKinds,
	"signedInWithSkipVerify": pluginLoginOnly,
	"provenance":             pluginLoginOnly,
	"tokenRef":               bothKinds,
	"user":                   bothKinds,
	"authConfig":             bothKinds,
	"credentialExpiresAt":    bothKinds,
	"supersededTokens":       bothKinds,
	"loggedOutAt":            bothKinds,
	"cacheBindingId":         bothKinds,
	"cacheWritesPaused":      bothKinds,
}

// everyKeySet is a Server with every field set to a value that is written.
func everyKeySet() Server {
	return Server{
		URL: "https://r.ex", CA: "CA", CAFingerprint: "f0", CAFromEnvironment: true,
		SignedInWithSkipVerify: true, Provenance: clierr.ProvenanceExecLogin,
		TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-1"},
		User:     User{Kind: UserKindUser, ID: "u-1", Name: "alice"}, AuthConfig: "openldap",
		CredentialExpiresAt: "2026-12-03T10:00:00Z",
		SupersededTokens:    []SupersededToken{{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-0"}}},
		LoggedOutAt:         "2026-12-01T00:00:00Z", CacheBindingID: "b-1", CacheWritesPaused: PauseLocked,
	}
}

// TestEveryKeyOfAnEntryIsWrittenOnlyByTheKindsItsRowAllows asserts, for a
// config holding a profile and a plugin login with every field set, that
// the file Config.Write produces carries each key of Server only on the
// kinds its row in serverKeyKinds allows: signedInWithSkipVerify and the
// provenance execLogin on the plugin login alone, every other key on both.
// A key added to Server with no row fails it, and so does a row that names
// no key.
func TestEveryKeyOfAnEntryIsWrittenOnlyByTheKindsItsRowAllows(t *testing.T) {
	t.Parallel()
	var keys []string
	st := reflect.TypeFor[Server]()
	for f := range st.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		keys = append(keys, name)
		_, ok := serverKeyKinds[name]
		assert.True(t, ok, "the key %q of Server has no row in serverKeyKinds: say which kinds may write it", name)
	}
	for name := range serverKeyKinds {
		assert.True(t, slices.Contains(keys, name), "serverKeyKinds row %q names no key of Server; remove it", name)
	}

	dir := t.TempDir()
	cfg := &Config{
		Profiles:     map[string]Server{"prod": everyKeySet()},
		PluginLogins: map[string]Server{"exec-login-r.ex": everyKeySet()},
	}
	cfg.SetPath(FilePath(dir))
	require.NoError(t, cfg.Write())
	raw, err := os.ReadFile(FilePath(dir))
	require.NoError(t, err)
	var doc struct {
		Version      int                       `json:"version"`
		Profiles     map[string]map[string]any `json:"profiles"`
		PluginLogins map[string]map[string]any `json:"pluginLogins"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	assert.EqualValues(t, ConfigVersion, doc.Version)
	profile, plugin := doc.Profiles["prod"], doc.PluginLogins["exec-login-r.ex"]
	require.NotNil(t, profile)
	require.NotNil(t, plugin)
	for _, name := range keys {
		kinds := serverKeyKinds[name]
		_, onProfile := profile[name]
		_, onPlugin := plugin[name]
		assert.Equal(t, kinds.profile, onProfile, "a profile writes %q: %v", name, kinds.profile)
		assert.Equal(t, kinds.pluginLogin, onPlugin, "a plugin login writes %q: %v", name, kinds.pluginLogin)
	}

	derived := everyKeySet()
	derived.SignedInWithSkipVerify, derived.Provenance = false, clierr.ProvenanceDerived
	cfg.Profiles["prod"] = derived
	require.NoError(t, cfg.Write())
	back, err := Load(FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, derived, back.Profiles["prod"], "a profile writes every other provenance, and every key its row allows")
}

// TestTheEntryHelpersReadAndWriteTheMapOfTheEntrysKind asserts that an
// entry goes to the map of its kind by name (PluginLogins for a name under
// ExecLoginPrefix, Profiles for any other) and is looked up and removed
// there only. A file with a name in the other map is refused when it is read
// (TestAVersion2FileWithWhatNoVersion2BuildWritesIsRefused).
func TestTheEntryHelpersReadAndWriteTheMapOfTheEntrysKind(t *testing.T) {
	t.Parallel()
	c := &Config{}
	c.SetEntry("prod", Server{URL: "https://p.ex"})
	c.SetEntry("exec-login-r.ex", Server{URL: "https://r.ex"})
	assert.Equal(t, map[string]Server{"prod": {URL: "https://p.ex"}}, c.Profiles)
	assert.Equal(t, map[string]Server{"exec-login-r.ex": {URL: "https://r.ex"}}, c.PluginLogins)
	assert.Equal(t, []string{"exec-login-r.ex", "prod"}, c.EntryNames())
	assert.Equal(t, 2, c.EntryCount())

	s, ok := c.LookupEntry("exec-login-r.ex")
	require.True(t, ok)
	assert.Equal(t, "https://r.ex", s.URL)
	c.DeleteEntry("exec-login-r.ex")
	assert.Empty(t, c.PluginLogins)
	assert.False(t, c.HasEntry("exec-login-r.ex"))

	other := &Config{Profiles: map[string]Server{"exec-login-hand": {URL: "https://h.ex"}}}
	assert.False(t, other.HasEntry("exec-login-hand"), "a name is looked up in the map of its kind only")
	other.DeleteEntry("exec-login-hand")
	assert.Contains(t, other.Profiles, "exec-login-hand", "and removed from it only")
}

// TestAUserKeepsItsRecordedNameOnlyWhileItsIDStays asserts UserByID and
// WithID: an empty id is a user that is not known, a new id is a user of
// kind user with no name, and the same id keeps the kind and the login name
// already recorded.
func TestAUserKeepsItsRecordedNameOnlyWhileItsIDStays(t *testing.T) {
	t.Parallel()
	assert.Equal(t, User{}, UserByID(""))
	assert.Equal(t, User{Kind: UserKindUser, ID: "u-1"}, UserByID("u-1"))
	alice := User{Kind: UserKindUser, ID: "u-1", Name: "alice"}
	assert.Equal(t, alice, alice.WithID("u-1"))
	assert.Equal(t, User{Kind: UserKindUser, ID: "u-2"}, alice.WithID("u-2"))
	assert.Equal(t, User{}, alice.WithID(""))
}
