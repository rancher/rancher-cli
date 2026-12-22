package configcmd

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	yamlv3 "gopkg.in/yaml.v3"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestSetTokenReuseOnOff asserts the two states persist under the config
// lock and the result reports the new value. Any other word never reaches
// Execute: the pipeline rejects an argument outside the ArgSpec enum.
func TestSetTokenReuseOnOff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cmd := NewSetTokenReuse(dir)
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"on"}}, ui.Discard())
	require.NoError(t, err)
	assert.Equal(t, true, res.Data.(map[string]any)["tokenReuse"])
	cfg, _ := config.Load(config.FilePath(dir))
	assert.True(t, cfg.TokenReuse)

	res, err = cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"off"}}, ui.Discard())
	require.NoError(t, err)
	assert.Equal(t, false, res.Data.(map[string]any)["tokenReuse"])
	cfg, _ = config.Load(config.FilePath(dir))
	assert.False(t, cfg.TokenReuse)
	assert.Contains(t, res.Text, "token reuse off")
}

// TestSetTokenReuseKeepsAKeyThisVersionDoesNotKnow asserts that turning token
// reuse off writes config.yaml without the setting and with the top-level key
// of a later version, value and all.
func TestSetTokenReuseKeepsAKeyThisVersionDoesNotKnow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := "version: 2\ntokenReuse: true\nlaterSetting: kept\n"
	require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(body), 0o600))
	_, err := NewSetTokenReuse(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"off"}}, ui.Discard())
	require.NoError(t, err)
	raw, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, yamlv3.Unmarshal(raw, &got))
	assert.Equal(t, "kept", got["laterSetting"])
	assert.NotContains(t, got, "tokenReuse")
}

// TestSetTokenReuseOffListsDormantPluginLogins asserts the off path names
// every plugin login entry that still holds a credential, its records,
// both removal commands in order, and the recovery sequences; a logged-out
// plugin entry is listed for its records only.
func TestSetTokenReuseOffListsDormantPluginLogins(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{TokenReuse: true, Profiles: map[string]config.Server{
		"prod": {URL: "https://r.ex", Provenance: clierr.ProvenanceDerived, TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-user", UID: "uid-token-user"}},
	},
		PluginLogins: map[string]config.Server{
			"exec-login-r.ex": {URL: "https://r.ex", Provenance: clierr.ProvenanceExecLogin,
				TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-live", UID: "uid-token-live"}, User: config.UserByID("user-a"), CredentialExpiresAt: "2026-10-01T00:00:00Z",
				SupersededTokens: []config.SupersededToken{{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-old", UID: "uid-token-old"}, UserID: "user-b", SupersededAt: "2026-09-01T00:00:00Z"}}},
		}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	res, err := NewSetTokenReuse(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"off"}}, ui.Discard())
	require.NoError(t, err)
	dormant := res.Data.(map[string]any)["dormantLogins"].([]map[string]any)
	require.Len(t, dormant, 1, "only plugin login entries; the user entry is not governed by the setting")
	assert.Equal(t, "exec-login-r.ex", dormant[0]["name"])
	assert.NotContains(t, dormant[0], "server", "the kubectl login's name is under name")
	assert.Equal(t, "user-a", dormant[0]["tokenUserId"])
	recs := dormant[0]["supersededTokens"].([]map[string]any)
	require.Len(t, recs, 1)
	assert.Equal(t, "differentOwner", recs[0]["state"])
	seq := recs[0]["recovery"].([]string)
	assert.Equal(t, "rancher --profile 'recover-r.ex' get token 'token-old' -o yaml", clierr.RemedyOpenersToWord(seq[1]), "the read runs with the recovery profile")
	assert.Equal(t, "rancher --profile 'recover-r.ex' delete token 'token-old' --dry-run", clierr.RemedyOpenersToWord(seq[2]), "the preview runs with the recovery profile")
	after, ok := recs[0]["afterRecovery"].(string)
	require.True(t, ok)
	assert.Contains(t, clierr.RemedyOpenersToWord(after), "run the same delete without --dry-run, with the gate flags its preview lists and --profile 'recover-r.ex'; whether or not you run it, log out of that profile afterwards with: rancher auth logout 'recover-r.ex'")
	text := res.Text
	expanded := clierr.ExpandRemedies(text, "")
	assert.Contains(t, expanded, "remove it with: rancher auth delete-profile 'exec-login-r.ex'", "the one command that removes the kubectl login")
	assert.NotContains(t, expanded, "auth logout 'exec-login-r.ex'")
	assert.NotContains(t, expanded, "config edit")
	assert.Contains(t, text, "token-old")
}

// TestSetTokenReuseCompletesOnOff asserts the positional enum is declared
// so the static completion layer owns it.
func TestSetTokenReuseCompletesOnOff(t *testing.T) {
	t.Parallel()
	d := NewSetTokenReuse("").Describe()
	require.Len(t, d.Args, 1)
	assert.Equal(t, []string{"on", "off"}, d.Args[0].Enum)
	assert.True(t, d.Args[0].Required)
	assert.Equal(t, "config set-token-reuse", d.Name)
	assert.Equal(t, runtime.Local, d.CommandType)
}

// TestTheTokenRecordsShowTheRecordedAuthConfig asserts the records that list
// an entry's tokens - here the dormant plugin logins set-token-reuse off
// names - carry the auth config the entry's login recorded as
// tokenAuthConfig beside tokenUserId.
func TestTheTokenRecordsShowTheRecordedAuthConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{TokenReuse: true, PluginLogins: map[string]config.Server{
		"exec-login-r.ex": {URL: "https://r.ex", Provenance: clierr.ProvenanceExecLogin, User: config.UserByID("user-a"), AuthConfig: "corp-ldap",
			TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-live", UID: "uid-token-live"}},
		"exec-login-r.ex-2": {URL: "https://r.ex", Provenance: clierr.ProvenanceExecLogin, User: config.UserByID("user-a"),
			TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-live-2", UID: "uid-token-live-2"}},
	}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	res, err := NewSetTokenReuse(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"off"}}, ui.Discard())
	require.NoError(t, err)
	dormant := res.Data.(map[string]any)["dormantLogins"].([]map[string]any)
	require.Len(t, dormant, 2)
	byName := map[string]map[string]any{}
	for _, d := range dormant {
		byName[d["name"].(string)] = d
	}
	assert.Equal(t, "corp-ldap", byName["exec-login-r.ex"]["tokenAuthConfig"])
	assert.NotContains(t, byName["exec-login-r.ex-2"], "tokenAuthConfig")
}
