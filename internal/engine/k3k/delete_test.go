package k3k

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// k3kDeleteInput is delete k3k-cluster vc1 --cluster host-name --namespace vcns,
// where host-name is the name of the host cluster c-host.
func k3kDeleteInput() input {
	return input{args: []string{"vc1"}, strs: map[string]string{"cluster": "host-name", "namespace": "vcns"}}
}

func planK3kDelete(t *testing.T, clients engine.ClusterClientFactory) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	cmd, ok := NewDeleteK3kCluster(clusterKind(), clients, nil).(runtime.MutatingCommand)
	require.True(t, ok, "delete k3k-cluster is a mutating command")
	return cmd.Plan(t.Context(), k3kDeleteInput())
}

const importsThisK3kCluster = "provisioning cluster fleet-default/vc1 imports this k3k Cluster into Rancher as a virtual cluster: the Rancher cluster stays after this delete and loses its cluster agent"

// TestDeleteK3kClusterWarnsWhenARancherClusterImportsIt asserts that the delete
// of a k3k Cluster that the provisioning cluster fleet-default/<name> imports
// warns that the Rancher cluster stays, with delete virtual-cluster on Rancher
// Prime and delete provisioning-cluster on any other edition and when the edition
// cannot be read.
func TestDeleteK3kClusterWarnsWhenARancherClusterImportsIt(t *testing.T) {
	t.Parallel()
	prime := importsThisK3kCluster + "; to delete the Rancher cluster and the host objects that have the labels of that provisioning cluster, run: " + clierr.Text(clierr.NewCommand("delete virtual-cluster").Arg("vc1").Flag("--dry-run"))
	other := importsThisK3kCluster + "; to delete the Rancher cluster, run: " + clierr.Text(clierr.NewCommand("delete provisioning-cluster").Arg("vc1").Flag("--dry-run"))
	for name, tc := range map[string]struct {
		edition func(f delFactory) engine.ClusterClientFactory
		want    string
	}{
		"Rancher Prime": {func(f delFactory) engine.ClusterClientFactory {
			return editionFactory{delFactory: f, edition: engine.EditionPrime}
		}, prime},
		"community": {func(f delFactory) engine.ClusterClientFactory {
			return editionFactory{delFactory: f, edition: engine.EditionCommunity}
		}, other},
		"unknown": {func(f delFactory) engine.ClusterClientFactory {
			return editionFactory{delFactory: f, edition: engine.EditionUnknown}
		}, other},
		"a failed read": {func(f delFactory) engine.ClusterClientFactory {
			return editionFactory{delFactory: f, err: clierr.New(clierr.CodeGeneric, "down")}
		}, other},
		"no edition read": {func(f delFactory) engine.ClusterClientFactory { return f }, other},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newVirtualWorld()
			eff, exec, err := planK3kDelete(t, tc.edition(w.factory))
			require.NoError(t, err)
			require.NotNil(t, exec)
			assert.Equal(t, "c-host", eff.Cluster)
			assert.Equal(t, []string{tc.want}, eff.Warnings)
			assert.Contains(t, w.log.withOp("get"), request{op: "get", cluster: engine.LocalCluster, resource: "clusters", ns: "fleet-default", name: "vc1"},
				"the one provisioning cluster of the name is read; no list")
			assert.Empty(t, w.log.withOp("list"))
		})
	}
}

// TestDeleteK3kClusterWarnsOnlyForTheProvisioningClusterThatImportsIt asserts
// that no warning is added when no provisioning cluster of that name has the
// host cluster and the namespace of the k3k Cluster, and when the read is
// refused; the delete is planned in each case.
func TestDeleteK3kClusterWarnsOnlyForTheProvisioningClusterThatImportsIt(t *testing.T) {
	t.Parallel()
	provisioningCluster := func(name string, ann map[string]string) *unstructured.Unstructured {
		return object("provisioning.cattle.io/v1", "Cluster", "fleet-default", name, "7", ann)
	}
	for name, tc := range map[string]struct {
		set func(w *virtualWorld)
	}{
		"another host cluster": {func(w *virtualWorld) {
			w.local.put("clusters", provisioningCluster("vc1", virtualAnnotations("c-other", "vcns")))
		}},
		"another namespace": {func(w *virtualWorld) {
			w.local.put("clusters", provisioningCluster("vc1", virtualAnnotations("c-host", "other")))
		}},
		"another name": {func(w *virtualWorld) {
			delete(w.local.objects, key("clusters", "fleet-default", "vc1"))
			w.local.put("clusters", provisioningCluster("vc2", virtualAnnotations("c-host", "vcns")))
		}},
		"not a virtual cluster": {func(w *virtualWorld) {
			w.local.put("clusters", provisioningCluster("vc1", map[string]string{provisioning.AnnotationProvider: "other", provisioning.AnnotationParentCluster: "c-host", provisioning.AnnotationK3kNamespace: "vcns"}))
		}},
		"no provisioning cluster": {func(w *virtualWorld) {
			delete(w.local.objects, key("clusters", "fleet-default", "vc1"))
		}},
		"a refused read": {func(w *virtualWorld) {
			w.local.getErrs[key("clusters", "fleet-default", "vc1")] = forbiddenErr("clusters", "vc1")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newVirtualWorld()
			tc.set(w)
			eff, exec, err := planK3kDelete(t, editionFactory{delFactory: w.factory, edition: engine.EditionPrime})
			require.NoError(t, err)
			require.NotNil(t, exec)
			assert.Empty(t, eff.Warnings)
			assert.Equal(t, "13", eff.ResourceVersion)
		})
	}
}

// TestDeleteK3kClusterLeavesTheGeneratedDescriptor asserts that the command
// has the descriptor of the generated delete of the row: its flags, its
// capability requirement and its text.
func TestDeleteK3kClusterLeavesTheGeneratedDescriptor(t *testing.T) {
	t.Parallel()
	k := clusterKind()
	assert.Equal(t, resources.NewDelete(k, nil).Describe(), NewDeleteK3kCluster(k, nil, nil).Describe())
}
