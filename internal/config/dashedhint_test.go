package config

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestLoginAndLogoutHintsPutDoubleDashBeforeADashedName asserts the login and
// logout hints for a name that starts with a dash, and that an ordinary name
// keeps its text.
func TestLoginAndLogoutHintsPutDoubleDashBeforeADashedName(t *testing.T) {
	t.Parallel()
	login := func(name string) string {
		c, ok := LoginHintFor(name)
		require.True(t, ok)
		return c.String()
	}
	assert.Equal(t, clierr.RancherOwnProfile+" auth login -- '-x'", login("-x"))
	assert.Equal(t, clierr.RancherOwnProfile+" auth logout -- '-x'", LogoutHintFor("-x").String())
	assert.Equal(t, clierr.RancherOwnProfile+" auth login 'prod'", login("prod"))
	assert.Equal(t, clierr.RancherOwnProfile+" auth logout 'prod'", LogoutHintFor("prod").String())
}

// TestRemedyTextsPutDoubleDashBeforeADashedName asserts every command with
// a name or token in the texts of this package: the flags come first and the
// name follows "--".
func TestRemedyTextsPutDoubleDashBeforeADashedName(t *testing.T) {
	t.Parallel()
	ref := clierr.TokenRef{Name: "-x"}
	assert.Contains(t, noServerText(ref, "", ""), "no server is recorded for token '-x'; read it as its owner or an administrator, signed in to the server that issued it: "+
		clierr.Rancher+" get token -o yaml -- '-x'; then preview its delete with: "+clierr.Rancher+" delete token --dry-run -- '-x'; ")
	assert.Contains(t, recordServerText(ref, errors.New("bad"), "", ""), "read it there as its owner or an administrator while signed in to that server: "+
		clierr.Rancher+" get token -o yaml -- '-x'; then preview its delete with: "+clierr.Rancher+" delete token --dry-run -- '-x'; ")
	assert.Contains(t, EntryOrigin("-x").Text(ErrServerURLScheme), "<url> is the server's address; move the profile to it with: "+
		clierr.RancherOwnProfile+" "+string(DeleteProfileWords)+" -- '-x'; then "+
		clierr.RancherOwnProfile+" auth login --url <url> -- '-x'")
	assert.Equal(t, ", or keep its credential in a plaintext file on purpose with: "+clierr.RancherOwnProfile+" auth login --credential-store file -- '-x'",
		fileStoreAlternative(&Config{Profiles: map[string]Server{"-x": {URL: "https://x.example.com"}}}, "-x"))
	cfg := &Config{DefaultProfile: "-x", Profiles: map[string]Server{"-x": {URL: "https://x.example.com"}}}
	assert.Equal(t, "; <file> is a file that has the server's CA certificate; save it for the profiles at this server with: "+
		clierr.RancherOwnProfile+" "+string(SetServerCAWords)+" --cacert <file> -- '-x'", cfg.EffectiveConnection().TLSRemedy.CA)
}
