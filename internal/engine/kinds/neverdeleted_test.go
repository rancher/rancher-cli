package kinds_test

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/stretchr/testify/assert"
)

// TestNeverDeletedReasonKnowsTheLocalCluster asserts the namespaces that
// Kubernetes never deletes are kept on every cluster, and those that Rancher
// never deletes only on the cluster whose id is engine.LocalCluster.
func TestNeverDeletedReasonKnowsTheLocalCluster(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"default", "kube-system", "kube-public"} {
		assert.Equal(t, "Kubernetes never deletes it", kinds.NeverDeletedReason(name, "c-abc"), name)
		assert.Equal(t, "Kubernetes never deletes it", kinds.NeverDeletedReason(name, engine.LocalCluster), name)
	}
	for _, name := range []string{"local", "fleet-local"} {
		assert.Equal(t, "Rancher never deletes it on the local cluster", kinds.NeverDeletedReason(name, engine.LocalCluster), name)
		assert.Empty(t, kinds.NeverDeletedReason(name, "c-abc"), name)
	}
	assert.Empty(t, kinds.NeverDeletedReason("team-a", engine.LocalCluster))
}
