package configcmd

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestEditRestrictionOffensesAreCompleteCommands asserts the text of each
// restriction of config edit: the explanation first and one complete command
// last.
func TestEditRestrictionOffensesAreCompleteCommands(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "credentialStore set; <new-name> stands for a name of your choice; log out the other profiles and kubectl logins first when there are any; use: "+
		clierr.RancherOwnProfile+" auth login <new-name> --credential-store 'file'", credentialStoreOffense("", "file"))
}
