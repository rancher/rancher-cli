package configcmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/token"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// notInUseSection is the tokensNotInUse section of config status as JSON
// carries it.
type notInUseSection struct {
	Count      *int   `json:"count"`
	Unreadable bool   `json:"unreadable"`
	More       string `json:"more"`
	Items      []struct {
		Key      string          `json:"key"`
		TokenRef clierr.TokenRef `json:"tokenRef"`
		Server   string          `json:"server"`
		Cluster  string          `json:"cluster"`
		Owner    string          `json:"owner"`
		Expiry   time.Time       `json:"expiry"`
		Reason   string          `json:"reason"`
		Message  string          `json:"message"`
	} `json:"items"`
}

// seedNotInUse writes n cached records holding tokens the CLI created, the
// i-th expiring in n-i hours, and moves them to tokens-not-in-use.yaml.
func seedNotInUse(t *testing.T, dir string, n int) {
	t.Helper()
	cfg := &config.Config{Profiles: map[string]config.Server{"prod": {URL: "https://r.ex", CacheBindingID: "b1"}}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	loaded, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	store := config.NewFileStore(dir)
	keys := make([]string, 0, n)
	for i := range n {
		name := fmt.Sprintf("kube-%03d", i)
		ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-" + name}
		b := config.CacheBindingForSeedOf(config.CanonicalDir(dir), loaded, name, "https://r.ex", "c-1", "", "").WithCreatedToken(ref, "u-1")
		key := config.CacheKey(name, "https://r.ex", "c-1")
		require.NoError(t, store.SetCachedCred(key, "ext/"+ref.Name+":s", time.Now().Add(time.Duration(n-i)*time.Hour), name, "https://r.ex", "c-1", b))
		keys = append(keys, key)
	}
	if n > 0 {
		_, err = config.SeedTokensNotInUseForTest(dir, keys...)
		require.NoError(t, err)
	}
}

func notInUseOf(t *testing.T, data any) notInUseSection {
	t.Helper()
	raw, err := json.Marshal(data)
	require.NoError(t, err)
	var decoded struct {
		TokensNotInUse notInUseSection `json:"tokensNotInUse"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	return decoded.TokensNotInUse
}

// TestConfigStatusCountsTheTokensNotInUse asserts the tokensNotInUse section:
// its count, at most 100 items soonest expiry first, each with its key,
// token, owner, reason and message, the command that lists them all when
// there are more, and the text line.
func TestConfigStatusCountsTheTokensNotInUse(t *testing.T) {
	t.Setenv(config.EnvCredentialStore, "")
	for _, tc := range []struct {
		n, items int
		text     string
	}{
		{0, 0, "tokensNotInUse: 0\n"},
		{3, 3, "tokensNotInUse: 3; list them with: " + clierr.MarkRemedy("rancher auth list-tokens") + "\n"},
		{101, 100, "tokensNotInUse: 101; list them with: " + clierr.MarkRemedy("rancher auth list-tokens") + "\n"},
	} {
		t.Run(fmt.Sprint(tc.n), func(t *testing.T) {
			dir := t.TempDir()
			seedNotInUse(t, dir, tc.n)
			res := execConfigInfoResult(t, dir)
			got := notInUseOf(t, res.Data)
			require.NotNil(t, got.Count)
			assert.Equal(t, tc.n, *got.Count)
			assert.False(t, got.Unreadable)
			require.Len(t, got.Items, tc.items)
			assert.Contains(t, res.Text, tc.text)
			assert.Empty(t, res.Warnings)
			for i, it := range got.Items {
				name := fmt.Sprintf("kube-%03d", tc.n-1-i)
				assert.Equal(t, "token-"+name, it.TokenRef.Name, "soonest expiry first")
				assert.Equal(t, config.KeptTokenKey("https://r.ex", it.TokenRef), it.Key)
				assert.Equal(t, "u-1", it.Owner)
				assert.Equal(t, "https://r.ex", it.Server)
				assert.Equal(t, "c-1", it.Cluster)
				assert.Equal(t, string(config.NotInUseConfigChanged), it.Reason)
				assert.NotEmpty(t, it.Message)
			}
			if tc.n > tc.items {
				assert.Equal(t, clierr.MarkRemedy("rancher auth list-tokens -o json"), got.More)
			} else {
				assert.Empty(t, got.More)
			}
		})
	}
}

// TestConfigStatusWithTokensNotInUseUnreadable asserts that a
// tokens-not-in-use.yaml that cannot be read leaves the count unknown: the
// section says unreadable with no count and no items, the text says so, and
// one warning names the file and the read error.
func TestConfigStatusWithTokensNotInUseUnreadable(t *testing.T) {
	t.Setenv(config.EnvCredentialStore, "")
	dir := t.TempDir()
	seedNotInUse(t, dir, 1)
	require.NoError(t, os.WriteFile(filepath.Join(dir, config.TokensNotInUseFile), []byte("{not yaml"), 0o600))
	res := execConfigInfoResult(t, dir)
	got := notInUseOf(t, res.Data)
	assert.True(t, got.Unreadable)
	assert.Nil(t, got.Count, "no count")
	assert.Empty(t, got.Items)
	assert.NotEmpty(t, res.Text)
	assert.Contains(t, res.Text, "tokensNotInUse: unknown ("+config.TokensNotInUseFile+" could not be read)\n")
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "reading "+config.TokensNotInUseFile+": ")
}

// TestConfigStatusMasksTheServerOfATokenNotInUse asserts that an item of
// tokensNotInUse whose server is the host read from the URL of an entry that
// holds an @ after the host shows that server, and its key, masked, as auth
// list-tokens shows them, and that the stored server shows nowhere in the
// output.
func TestConfigStatusMasksTheServerOfATokenNotInUse(t *testing.T) {
	t.Setenv(config.EnvCredentialStore, "")
	dir := t.TempDir()
	seedNotInUse(t, dir, 1)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	cfg.SetEntry("misread", config.Server{URL: "https://r.ex/p@x"})
	require.NoError(t, cfg.Write())
	res := execConfigInfoResult(t, dir)
	got := notInUseOf(t, res.Data)
	require.Len(t, got.Items, 1)
	it := got.Items[0]
	assert.Equal(t, config.UnusableURLDisplay, it.Server)
	stored := config.KeptTokenKey("https://r.ex", it.TokenRef)
	assert.Equal(t, strings.Replace(stored, config.CanonicalServerIdentity("https://r.ex"), config.UnusableURLDisplay, 1), it.Key)
	raw, err := json.Marshal(res.Data.(map[string]any)["tokensNotInUse"])
	require.NoError(t, err)
	var section map[string]any
	require.NoError(t, json.Unmarshal(raw, &section))
	for _, item := range section["items"].([]any) {
		for field, v := range item.(map[string]any) {
			if s, ok := v.(string); ok {
				assert.NotContains(t, s, "r.ex", "field %s shows the stored server", field)
			}
		}
	}
}

// TestConfigStatusAndListTokensShowOneServerAndKey asserts that for one token
// not in use, config status and auth list-tokens show the same server and the
// same key, whichever entries the config holds: the first entry by name whose
// URL holds an @ after the host masks the server, a usable entry at the same
// identity does not unmask it, no such entry leaves it as stored, and a record
// with no server stays empty.
func TestConfigStatusAndListTokensShowOneServerAndKey(t *testing.T) {
	t.Setenv(config.EnvCredentialStore, "")
	for _, tc := range []struct {
		name    string
		server  string
		entries map[string]string
		masked  bool
	}{
		{"first entry by name", "https://admin:1234", map[string]string{"b": "https://admin:1234/b@x", "a": "https://admin:1234/a@x"}, true},
		{"a usable entry at the same identity", "https://admin:1234", map[string]string{"y": "https://admin:1234", "z": "https://admin:1234/p@x"}, true},
		{"no entry", "https://r.ex", map[string]string{"prod": "https://r.ex"}, false},
		{"an entry with another host", "https://r.ex", map[string]string{"other": "https://other.example/p@x"}, false},
		{"empty server", "", map[string]string{"prod": "https://r.ex", "z": "https://admin:1234/p@x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := &config.Config{Profiles: map[string]config.Server{}}
			for name, u := range tc.entries {
				cfg.Profiles[name] = config.Server{URL: u, CacheBindingID: "b-" + name}
			}
			cfg.SetPath(config.FilePath(dir))
			require.NoError(t, cfg.Write())
			loaded, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-kube", UID: "uid-token-kube"}
			b := config.CacheBindingForSeedOf(config.CanonicalDir(dir), loaded, "kube", tc.server, "c-1", "", "").WithCreatedToken(ref, "u-1")
			key := config.CacheKey("kube", tc.server, "c-1")
			store := config.NewFileStore(dir)
			require.NoError(t, store.SetCachedCred(key, "ext/"+ref.Name+":s", time.Now().Add(time.Hour), "kube", tc.server, "c-1", b))
			_, err = config.SeedTokensNotInUseForTest(dir, key)
			require.NoError(t, err)

			status := notInUseOf(t, execConfigInfoResult(t, dir).Data)
			require.Len(t, status.Items, 1)
			res, err := token.NewListTokensCommand(dir, store).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{}, ui.Discard())
			require.NoError(t, err)
			raw, err := json.Marshal(res.Data)
			require.NoError(t, err)
			var listed []struct {
				Key    string `json:"key"`
				Server string `json:"server"`
			}
			require.NoError(t, json.Unmarshal(raw, &listed))
			require.Len(t, listed, 1)

			assert.Equal(t, listed[0].Server, status.Items[0].Server)
			assert.Equal(t, listed[0].Key, status.Items[0].Key)
			assert.Equal(t, tc.masked, status.Items[0].Server == config.UnusableURLDisplay)
			assert.NotEqual(t, tc.masked, status.Items[0].Key == config.KeptTokenKey(tc.server, *ref), "the key is masked exactly when the server is")
		})
	}
}
