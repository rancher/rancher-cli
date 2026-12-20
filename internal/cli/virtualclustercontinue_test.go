package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	virtualK3kClusterPath   = "/k8s/clusters/c-abc/apis/k3k.io/v1beta1/namespaces/team-a/clusters/vc1"
	virtualProvisioningPath = "/k8s/clusters/local/apis/provisioning.cattle.io/v1/namespaces/fleet-default/clusters/vc1"
)

// seedInterruptedVirtualCluster stores what a run of create virtual-cluster
// that stopped after the k3k Cluster and the provisioning cluster were created
// leaves: both objects, the provisioning cluster created by the caller and
// with its Rancher cluster c-vc1, and no import object.
func seedInterruptedVirtualCluster(f *virtualFacade) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[virtualK3kClusterPath] = map[string]any{
		"apiVersion": "k3k.io/v1beta1", "kind": "Cluster",
		"metadata": map[string]any{"name": "vc1", "namespace": "team-a", "uid": "uid-k3k", "resourceVersion": "2"},
		"spec":     map[string]any{"mode": "shared"},
	}
	f.objects[virtualProvisioningPath] = map[string]any{
		"apiVersion": "provisioning.cattle.io/v1", "kind": "Cluster",
		"metadata": map[string]any{"name": "vc1", "namespace": "fleet-default", "uid": "uid-prov", "resourceVersion": "3",
			"annotations": map[string]any{
				"ui.rancher/provider": "k3k", "ui.rancher/parent-cluster": "c-abc", "ui.rancher/k3k-namespace": "team-a",
				"field.cattle.io/creatorId": "u-owner",
			}},
		"status": map[string]any{"clusterName": "c-vc1"},
	}
}

// TestCreateVirtualClusterContinuesAnInterruptedRunAndRefusesACompleteOne
// asserts two things about runs of create virtual-cluster through the command
// line. After a run that stopped once the k3k Cluster and the provisioning
// cluster were created, with the Rancher cluster not Active, a run creates the
// import ConfigMap, Secret and Job, sends no create of the two clusters,
// dry-runs included, and ends without CONFLICT. With the Rancher cluster
// Active, a run with --apply and a run with --dry-run each end with CONFLICT
// (exit 5) and send no create, dry-runs included.
func TestCreateVirtualClusterContinuesAnInterruptedRunAndRefusesACompleteOne(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	srv, facade := newVirtualFacade(t)
	dir := grConfigDir(t, srv)
	seedInterruptedVirtualCluster(facade)
	facade.mu.Lock()
	facade.state = "pending"
	facade.mu.Unlock()

	base := []string{"create", "virtual-cluster", "vc1", "--cluster", "c-abc", "--namespace", "team-a", "--wait=false", "-o", "json"}
	stdout, stderr, runErr := grRun(t, grRoot(t), dir, append(slices.Clone(base), "--apply", "--yes")...)
	facade.mu.Lock()
	require.NoError(t, runErr, "stdout %s stderr %s unserved %v", stdout, stderr, facade.unserved)
	for _, post := range facade.posts {
		assert.False(t, strings.HasSuffix(strings.TrimSuffix(post, " (dry-run)"), "/clusters"), "no create of a cluster after the interruption: %s", post)
	}
	assert.Len(t, facade.bodies["configmaps"], 1)
	assert.Len(t, facade.bodies["secrets"], 1)
	assert.Len(t, facade.bodies["jobs"], 1)
	assert.Empty(t, facade.bodies["clusters"], "the k3k Cluster and the provisioning cluster are kept")
	writes := len(facade.posts)
	facade.state = "active"
	facade.mu.Unlock()

	for _, run := range []struct {
		name  string
		flags []string
	}{
		{"apply", []string{"--apply", "--yes"}},
		{"dry-run", []string{"--dry-run"}},
	} {
		t.Run(run.name, func(t *testing.T) {
			stdout, stderr, runErr := grRun(t, grRoot(t), dir, append(slices.Clone(base), run.flags...)...)
			require.Error(t, runErr, "stdout %s", stdout)
			start := strings.Index(string(stderr), "{")
			require.GreaterOrEqual(t, start, 0, "no JSON in %q", stderr)
			e := decodeErrorEnvelope(t, string(stderr[start:]))
			assert.Equal(t, "CONFLICT", e.Code)
			assert.Equal(t, "virtual cluster vc1 exists and is imported", e.Message)
			assert.Equal(t, 5, exitCodeOf(grRoot(t), runErr))
			facade.mu.Lock()
			defer facade.mu.Unlock()
			assert.Len(t, facade.posts, writes, "a run on a complete virtual cluster sends no create, dry-runs included")
		})
	}
}
