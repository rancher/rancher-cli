package kinds

import (
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
)

// TestTheK3kInstallRemedyGivesEveryCommandWithTheClusterPlaceholder asserts
// the remedy of a cluster without the k3k.io API, as the renderer writes its
// commands: the condition of the Install K3K button (the SUSE Virtual Clusters
// extension), the two commands that install the extension, the namespace
// command and the app install command (four commands), the last two each with
// the <cluster> that the refusal replaces by the cluster's id, and no other
// placeholder for the cluster.
func TestTheK3kInstallRemedyGivesEveryCommandWithTheClusterPlaceholder(t *testing.T) {
	t.Parallel()
	text := clierr.ExpandRemedies(K3kInstallRemedy, "")
	assert.Contains(t, text, "On Rancher Prime, with the SUSE Virtual Clusters extension installed, use the Install K3K button on the Virtual Clusters page of the cluster.")
	assert.Contains(t, text, "rancher extension add-repository rancher-ui-plugins --dry-run")
	assert.Contains(t, text, "skip it when the repository is added")
	assert.Contains(t, text, "rancher extension install virtual-clusters --dry-run")
	assert.Contains(t, text, "rancher create namespace k3k-system --cluster <cluster> --dry-run")
	assert.Contains(t, text, "rancher app install k3k --cluster <cluster> --namespace k3k-system --repo <repo> --chart k3k --dry-run")
	assert.Contains(t, text, "skip it when the namespace k3k-system exists")
	assert.Equal(t, 4, strings.Count(text, "add --apply after reading the preview"))
	assert.Equal(t, 2, strings.Count(text, "<cluster>"), "each command takes the cluster: %s", text)
}
