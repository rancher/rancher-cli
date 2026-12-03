package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// pausedProfileDir is a file-store directory whose profile prod carries every
// field a profile can, with its cache writes paused by a change that has not
// finished, beside a second profile at another server.
func pausedProfileDir(t *testing.T) (string, config.Server) {
	t.Helper()
	t.Setenv(config.EnvCredentialStore, "")
	keyring.MockInit()
	dir := t.TempDir()
	prod := config.Server{
		URL: "https://prod.example.com", CA: cmdtest.CAPem1, CAFingerprint: "f0",
		Provenance: clierr.ProvenanceDerived, TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t"},
		User: config.UserByID("u-1"), AuthConfig: "corp-ldap", CredentialExpiresAt: "2026-10-01T00:00:00Z", LoggedOutAt: "2026-09-01T00:00:00Z",
		SupersededTokens: []config.SupersededToken{{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "old"}, SupersededAt: "2026-09-01T00:00:00Z"}},
		CacheBindingID:   "p1", CacheWritesPaused: config.PauseLocked,
	}
	cfg := &config.Config{CredentialStore: "file", DefaultProfile: "prod", Profiles: map[string]config.Server{
		"prod": prod, "staging": {URL: "https://staging.example.com", CacheBindingID: "s1"},
	}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	return dir, prod
}

// TestSetServerCAKeepsTheWholeProfileButTheCA asserts the profile write of a
// CA change: every field of the loaded profile but the CA and its fingerprint
// is kept, the credential's fields, the auth config, the user and the cache
// pause included, and the profile at another server is untouched.
func TestSetServerCAKeepsTheWholeProfileButTheCA(t *testing.T) {
	dir, prod := pausedProfileDir(t)
	before, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)

	_, err = newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem2}, Pos: []string{"prod"}}, nil)
	require.NoError(t, err)
	cfg, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	want := prod
	want.CA, want.CAFingerprint = cmdtest.CAPem2, ""
	assert.Equal(t, want, cfg.Entry("prod"))
	assert.Equal(t, config.PauseLocked, cfg.Entry("prod").CacheWritesPaused, "the pause a change left is still there")
	assert.Equal(t, "corp-ldap", cfg.Entry("prod").AuthConfig)
	assert.Equal(t, "u-1", cfg.Entry("prod").User.ID)
	assert.Equal(t, before.Entry("staging"), cfg.Entry("staging"))
}
