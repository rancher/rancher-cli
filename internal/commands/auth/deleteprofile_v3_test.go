package auth

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/token"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestDeleteProfileDeletesAnUnscopedV3TokenAndTheV3Login asserts auth
// delete-profile deletes an unscoped v3 cache token and a v3 login with their
// own bearers, removes the profile, and reports a cluster-scoped v3 cache
// token as not revoked, manual, with the administrator's delete.
func TestDeleteProfileDeletesAnUnscopedV3TokenAndTheV3Login(t *testing.T) {
	d := newV3Dir(t)

	res, err := NewDeleteProfile(d.dir).(*deleteProfileCmd).Execute(t.Context(), cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
	require.NoError(t, err)
	data := res.Data.(map[string]any)
	revoked := data["revoked"].([]token.RevokedToken)
	require.Len(t, revoked, 2)
	assert.Equal(t, d.unscoped.Ref.Name, revoked[0].Ref.Name)
	assert.Equal(t, d.login.Ref.Name, revoked[1].Ref.Name)
	notRevoked := data["notRevoked"].([]token.NotRevokedToken)
	require.Len(t, notRevoked, 1)
	assert.Equal(t, d.scoped.Ref.Name, notRevoked[0].Ref.Name)
	assert.Equal(t, "v3", notRevoked[0].Reason)
	assert.Equal(t, "manual", notRevoked[0].Retry)
	assert.Equal(t, []string{clierr.MarkRemedy("rancher delete management-token '" + d.scoped.Ref.Name + "' --apply --yes --allow-deprecated")}, notRevoked[0].Recovery)
	require.NotEmpty(t, res.Warnings)
	assert.True(t, strings.HasPrefix(res.Warnings[0], "the cluster token "+d.scoped.Ref.String()+" was not revoked: the CLI cannot delete this v3 token; "), res.Warnings[0])
	after, err := config.Load(config.FilePath(d.dir))
	require.NoError(t, err)
	_, ok := after.LookupEntry("prod")
	assert.False(t, ok, "the profile is removed")
	for _, c := range []token.LoginCredential{d.login, d.unscoped} {
		_, alive := d.f.TokenOwner(c.Ref.Name)
		assert.False(t, alive, c.Ref.Name)
	}
	_, alive := d.f.TokenOwner(d.scoped.Ref.Name)
	assert.True(t, alive)
}
