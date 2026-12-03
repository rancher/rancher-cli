package auth

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/token"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestDeleteProfileRefusesAKubectlLoginAndChangesNothing asserts that a name
// of a kubectl login (one of the exec plugin's own logins) is refused with
// VALIDATION, before the directory is read, with the way to remove a
// kubectl login (its logout, then config edit): no delete runs, config.yaml
// is byte for byte what it was, and the login's token stays stored.
func TestDeleteProfileRefusesAKubectlLoginAndChangesNothing(t *testing.T) {
	dir, store := cmdtest.FilePolicyDir(t)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	cmdtest.SetEntry(cfg, "exec-login-r.ex", config.Server{URL: "https://r.ex", Provenance: clierr.ProvenanceExecLogin,
		TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-live"}, User: config.UserByID("user-a"),
		SupersededTokens: []config.SupersededToken{{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-old"}, UserID: "user-b", SupersededAt: "2026-09-01T00:00:00Z"}}})
	require.NoError(t, cfg.Write())
	require.NoError(t, store.SetToken(config.ServerRef{Name: "exec-login-r.ex", URL: "https://r.ex"}, "plugin-tok"))
	before, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)

	cmd := NewDeleteProfile(dir).(*deleteProfileCmd)
	cmd.delete = func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
		t.Error("the login delete ran for a kubectl login")
		return nil, nil, nil
	}
	_, err = cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{"exec-login-r.ex"}}, ui.Discard())
	got, exit := cmdtest.RenderedError(t, err)
	assert.Equal(t, clierr.CodeValidation, got.Code)
	assert.Equal(t, 2, exit)
	assert.False(t, got.Retryable)
	assert.Contains(t, got.Message, "'exec-login-r.ex' is a kubectl login, not a profile")
	assert.Contains(t, got.Message, "auth logout 'exec-login-r.ex'")
	assert.Contains(t, got.Message, "config edit")

	after, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "nothing was written")
	tok, terr := store.GetToken(config.ServerRef{Name: "exec-login-r.ex", URL: "https://r.ex"})
	require.NoError(t, terr)
	assert.Equal(t, "plugin-tok", tok, "the login is untouched")
}

// TestDeleteProfileRefusesAKubectlLoginThatAServerWideCacheRecordNames asserts
// the refusal of a kubectl login with token reuse on and a server-wide cache
// record that names it and another kubectl login: nothing is sent to the
// server, config.yaml is unchanged, and the login token and the cache record
// stay.
func TestDeleteProfileRefusesAKubectlLoginThatAServerWideCacheRecordNames(t *testing.T) {
	r := newDeleteProfileDir(t)
	const target = config.ExecLoginPrefix + "prod"
	r.edit(t, func(cfg *config.Config) {
		cfg.TokenReuse = true
		cfg.DefaultProfile = ""
		for _, name := range []string{"prod", "dev"} {
			s := cfg.Entry(name)
			s.Provenance = clierr.ProvenanceExecLogin
			cfg.DeleteEntry(name)
			cmdtest.SetEntry(cfg, config.ExecLoginPrefix+name, s)
		}
	})
	store := config.NewFileStore(r.dir)
	require.NoError(t, store.DeleteToken(config.ServerRef{Name: "prod", URL: r.url}))
	require.NoError(t, store.SetToken(config.ServerRef{Name: target, URL: r.url}, r.login.Token))
	cfg, err := config.Load(config.FilePath(r.dir))
	require.NoError(t, err)
	wide := config.CacheBindingForServer(config.CanonicalDir(r.dir), cfg, r.url, false).WithCreatedToken(r.cache.Ref, r.cache.UserID)
	_, _, err = store.DeleteCachedCredsIfUnchanged(map[string]string{"prod-c-1": r.cache.Token})
	require.NoError(t, err)
	require.NoError(t, store.SetCachedCred("wide", r.cache.Token, time.Now().Add(time.Hour), "kube", config.CanonicalServerIdentity(r.url), "c-1", wide))
	before, err := os.ReadFile(config.FilePath(r.dir))
	require.NoError(t, err)
	deletes := len(r.f.DeleteRequests())

	_, err = r.command().Execute(t.Context(), cmdtest.Input{Pos: []string{target}}, ui.Discard())
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Len(t, r.f.DeleteRequests(), deletes, "nothing is revoked")
	after, err := os.ReadFile(config.FilePath(r.dir))
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "nothing is written")
	tok, terr := store.GetToken(config.ServerRef{Name: target, URL: r.url})
	require.NoError(t, terr)
	assert.Equal(t, r.login.Token, tok)
	creds, lerr := store.ListCachedCreds()
	require.NoError(t, lerr)
	assert.Len(t, creds, 1, "the cache record stays")
}

// TestDeleteProfileReportsTheTokensItLeavesThenRemoves asserts the report for
// a profile whose tokens cannot be revoked here - the current token with no
// stored login to bear it, a record of another owner - returned in the same
// invocation that removes the profile: each listed notRevoked, manual, with no
// profile and its recovery sequence, and a warning carrying the commands; no
// recovery field.
func TestDeleteProfileReportsTheTokensItLeavesThenRemoves(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{Profiles: map[string]config.Server{
		"r": {URL: "https://r.ex", Provenance: clierr.ProvenanceDerived,
			TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-live"}, User: config.UserByID("user-a"),
			SupersededTokens: []config.SupersededToken{{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-old"}, UserID: "user-b", SupersededAt: "2026-09-01T00:00:00Z"}}},
	}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	cmd := &deleteProfileCmd{dir: dir, delete: func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
		return []string{"file"}, nil, nil
	}}
	res, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{"r"}}, ui.Discard())
	require.NoError(t, err)
	data := res.Data.(map[string]any)
	assert.NotContains(t, data, "recovery")
	assert.Empty(t, data["revoked"])
	nr := data["notRevoked"].([]token.NotRevokedToken)
	require.Len(t, nr, 2)
	byName := map[string]token.NotRevokedToken{}
	for _, n := range nr {
		byName[n.Ref.Name] = n
	}
	assert.Equal(t, "noBearer", byName["token-live"].Reason)
	assert.Equal(t, "otherOwner", byName["token-old"].Reason)
	for _, n := range nr {
		assert.Empty(t, n.Entry, "the profile the tokens were recorded on is gone")
		assert.Equal(t, "manual", n.Retry)
	}
	assert.Equal(t, "rancher --profile 'recover-r.ex' delete token 'token-live' --apply --yes", clierr.ExpandRemedies(byName["token-live"].Recovery[1], ""))
	assert.Equal(t, "rancher auth login 'recover-r.ex' --url 'https://r.ex'", clierr.ExpandRemedies(byName["token-old"].Recovery[0], ""))
	assert.Equal(t, "user-b", byName["token-old"].LoginAs)
	assert.Equal(t, "user-a", byName["token-live"].LoginAs)
	assert.Contains(t, strings.Join(res.Warnings, "\n"), clierr.RecoverySequenceAssumption)
	assert.NotContains(t, res.Text, "stays live")
	cfg, _ = config.Load(config.FilePath(dir))
	_, present := cfg.LookupEntry("r")
	assert.False(t, present, "the profile is removed in the same invocation")
}

// TestDeleteProfileCommandPutsDoubleDashBeforeADashedName asserts the command
// that removes a profile, for a name that starts with a dash.
func TestDeleteProfileCommandPutsDoubleDashBeforeADashedName(t *testing.T) {
	t.Parallel()
	assert.Equal(t, clierr.RancherOwnProfile+" auth delete-profile 'prod'", deleteProfileCommand("prod").String())
	assert.Equal(t, clierr.RancherOwnProfile+" auth delete-profile -- '-h'", deleteProfileCommand("-h").String())
	assert.Equal(t, clierr.RancherOwnProfile+" auth delete-profile -- '--1-8443'", deleteProfileCommand("--1-8443").String())
}

// TestDeleteProfileCommandIsLeftOutForAProfileNameThatCannotBePrinted asserts
// the command that removes a profile is empty when the name cannot be printed
// so that every supported shell reads it as written.
func TestDeleteProfileCommandIsLeftOutForAProfileNameThatCannotBePrinted(t *testing.T) {
	t.Parallel()
	for name, value := range unprintableValues {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, "", deleteProfileCommand(value).Field())
		})
	}
}

// TestDeleteProfilePrintsNoFilterNote asserts auth delete-profile, whose text
// has the lines of a certificate failure with their hidden characters
// removed, prints no line about removed characters.
func TestDeleteProfilePrintsNoFilterNote(t *testing.T) {
	t.Parallel()
	assert.True(t, deleteProfileCmd{}.Describe().NoFilterNote)
}
