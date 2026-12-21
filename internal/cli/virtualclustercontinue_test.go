package cli

import (
	"encoding/json"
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
// that stopped after the provisioning cluster and the k3k Cluster were created
// leaves: both objects, the provisioning cluster created by the caller and
// with its Rancher cluster c-vc1, the k3k Cluster with two labels whose values
// are that id and the uid of the provisioning cluster, and no import object.
func seedInterruptedVirtualCluster(f *virtualFacade) {
	seedProvisioningCluster(f)
	seedK3kCluster(f, map[string]any{"cli.rancher.io/virtual-cluster-id": "c-vc1", "cli.rancher.io/virtual-cluster-uid": "uid-prov"})
}

// seedK3kCluster stores the k3k Cluster vc1 with labels.
func seedK3kCluster(f *virtualFacade, labels map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	meta := map[string]any{"name": "vc1", "namespace": "team-a", "uid": "uid-k3k", "resourceVersion": "2"}
	if labels != nil {
		meta["labels"] = labels
	}
	f.objects[virtualK3kClusterPath] = map[string]any{
		"apiVersion": "k3k.io/v1beta1", "kind": "Cluster", "metadata": meta,
		"spec": map[string]any{"mode": "shared"},
	}
}

// seedProvisioningCluster stores the provisioning cluster vc1 that the caller
// created, with its Rancher cluster c-vc1.
func seedProvisioningCluster(f *virtualFacade) {
	f.mu.Lock()
	defer f.mu.Unlock()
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
// line. After a run that stopped once the provisioning cluster and the k3k
// Cluster, with the labels of that provisioning cluster, were created, with the
// Rancher cluster not Active, a run creates the import ConfigMap, Secret and
// Job, sends no create of the two clusters, dry-runs included, and ends without
// CONFLICT. With the Rancher cluster Active, a run with --apply and a run with
// --dry-run each end with CONFLICT (exit 5) and send no create, dry-runs
// included.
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

// TestCreateVirtualClusterRunAgainAfterTheProvisioningClusterWasCreated asserts
// that a run after the provisioning cluster was created, with no k3k Cluster,
// creates the k3k Cluster, the ConfigMap, the Secret and the Job each with the
// labels cli.rancher.io/virtual-cluster-id: c-vc1 and
// cli.rancher.io/virtual-cluster-uid: uid-prov, and creates no provisioning
// cluster.
func TestCreateVirtualClusterRunAgainAfterTheProvisioningClusterWasCreated(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	srv, facade := newVirtualFacade(t)
	dir := grConfigDir(t, srv)
	seedProvisioningCluster(facade)
	facade.mu.Lock()
	facade.state = "pending"
	facade.mu.Unlock()

	stdout, stderr, runErr := grRun(t, grRoot(t), dir, "create", "virtual-cluster", "vc1", "--cluster", "c-abc", "--namespace", "team-a", "--wait=false", "-o", "json", "--apply", "--yes")
	facade.mu.Lock()
	defer facade.mu.Unlock()
	require.NoError(t, runErr, "stdout %s stderr %s unserved %v", stdout, stderr, facade.unserved)
	for _, post := range facade.posts {
		assert.NotContains(t, post, "provisioning.cattle.io", "no create of the provisioning cluster")
	}
	for _, kind := range []string{"clusters", "configmaps", "secrets", "jobs"} {
		require.Len(t, facade.bodies[kind], 1, kind)
		var created struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		}
		require.NoError(t, json.Unmarshal([]byte(facade.bodies[kind][0]), &created), kind)
		assert.Equal(t, map[string]string{"cli.rancher.io/virtual-cluster-id": "c-vc1", "cli.rancher.io/virtual-cluster-uid": "uid-prov"}, created.Metadata.Labels, kind)
	}
}

// TestCreateVirtualClusterRunAgainRefusesAK3kClusterWithoutTheLabels asserts that
// a run, with --apply and with --dry-run, after the provisioning cluster and a
// k3k Cluster without the labels of that provisioning cluster were created
// ends with CONFLICT (exit 5) and sends no create, dry-runs included.
func TestCreateVirtualClusterRunAgainRefusesAK3kClusterWithoutTheLabels(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	srv, facade := newVirtualFacade(t)
	dir := grConfigDir(t, srv)
	seedProvisioningCluster(facade)
	seedK3kCluster(facade, nil)
	facade.mu.Lock()
	facade.state = "pending"
	facade.mu.Unlock()

	for _, flags := range [][]string{{"--apply", "--yes"}, {"--dry-run"}} {
		stdout, stderr, runErr := grRun(t, grRoot(t), dir, append([]string{"create", "virtual-cluster", "vc1", "--cluster", "c-abc", "--namespace", "team-a", "--wait=false", "-o", "json"}, flags...)...)
		require.Error(t, runErr, "stdout %s", stdout)
		start := strings.Index(string(stderr), "{")
		require.GreaterOrEqual(t, start, 0, "no JSON in %q", stderr)
		e := decodeErrorEnvelope(t, string(stderr[start:]))
		assert.Equal(t, "CONFLICT", e.Code, flags)
		assert.Contains(t, e.Message, "k3k Cluster team-a/vc1 exists on host cluster c-abc and does not have the labels", flags)
		assert.Equal(t, 5, exitCodeOf(grRoot(t), runErr), flags)
	}
	facade.mu.Lock()
	defer facade.mu.Unlock()
	assert.Empty(t, facade.posts, "no create, dry-runs included")
}
