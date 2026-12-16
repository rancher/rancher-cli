package kinds

import (
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
)

// TestTheK3kInstallRemedyGivesBothCommandsWithTheClusterPlaceholder asserts
// the remedy of a cluster without the k3k.io API, as the renderer writes its
// commands: the namespace command and the app install command, each with the
// <cluster> the refusal replaces by the cluster's id, and no other
// placeholder for the cluster.
func TestTheK3kInstallRemedyGivesBothCommandsWithTheClusterPlaceholder(t *testing.T) {
	t.Parallel()
	text := clierr.ExpandRemedies(K3kInstallRemedy, "")
	assert.Contains(t, text, "rancher create namespace k3k-system --cluster <cluster> --dry-run")
	assert.Contains(t, text, "rancher app install k3k --cluster <cluster> --namespace k3k-system --repo <repo> --chart k3k --dry-run")
	assert.Contains(t, text, "skip it when the namespace k3k-system exists")
	assert.Equal(t, 2, strings.Count(text, "add --apply after reading the preview"))
	assert.Equal(t, 2, strings.Count(text, "<cluster>"), "each command takes the cluster: %s", text)
}
