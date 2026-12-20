package provisioning

import (
	"context"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// editionFactory is a fakeFactory that reports the edition of the server, or
// the error of a failed read.
type editionFactory struct {
	fakeFactory
	edition engine.Edition
	err     error
}

func (f editionFactory) ServerEdition(context.Context) (engine.Edition, error) {
	return f.edition, f.err
}

func virtualClusterObj(name, rv string, annotations map[string]string) *unstructured.Unstructured {
	o := clusterObjWithRV(name, rv)
	o.SetAnnotations(annotations)
	return o
}

const leavesHostObjects = "provisioning cluster vc1 is a virtual cluster: this delete leaves its k3k Cluster vcns/vc1, the Job and ConfigMap import-vc1, and the Secret import-vc1 when there is one, on host cluster c-host"

var virtualAnnotations = map[string]string{
	AnnotationProvider:      ProviderK3k,
	AnnotationParentCluster: "c-host",
	AnnotationK3kNamespace:  "vcns",
}

// TestDeleteProvisioningClusterOfAVirtualClusterWarnsThatTheHostObjectsStay
// asserts that the delete of the provisioning cluster of a virtual cluster
// warns that the k3k Cluster and the import Job, ConfigMap and Secret stay on
// the host cluster, after the cascade warning, with delete virtual-cluster on Rancher
// Prime and delete k3k-cluster on any other edition and when the edition cannot
// be read.
func TestDeleteProvisioningClusterOfAVirtualClusterWarnsThatTheHostObjectsStay(t *testing.T) {
	t.Parallel()
	prime := leavesHostObjects + "; to delete them together with the provisioning cluster, run: " + clierr.Text(clierr.NewCommand("delete virtual-cluster").Arg("vc1").Flag("--dry-run"))
	other := leavesHostObjects + "; to delete the k3k Cluster, run: " +
		clierr.Text(clierr.NewCommand("delete k3k-cluster").Arg("vc1").FlagValue("--cluster", "c-host").FlagValue("--namespace", "vcns").Flag("--dry-run"))
	for name, tc := range map[string]struct {
		clients func(c engine.ClusterClient) engine.ClusterClientFactory
		want    string
	}{
		"Rancher Prime": {func(c engine.ClusterClient) engine.ClusterClientFactory {
			return editionFactory{c: c, edition: engine.EditionPrime}
		}, prime},
		"community": {func(c engine.ClusterClient) engine.ClusterClientFactory {
			return editionFactory{c: c, edition: engine.EditionCommunity}
		}, other},
		"unknown": {func(c engine.ClusterClient) engine.ClusterClientFactory {
			return editionFactory{c: c, edition: engine.EditionUnknown}
		}, other},
		"a failed read": {func(c engine.ClusterClient) engine.ClusterClientFactory {
			return editionFactory{c: c, err: clierr.New(clierr.CodeGeneric, "down")}
		}, other},
		"no edition read": {func(c engine.ClusterClient) engine.ClusterClientFactory { return fakeFactory{c: c} }, other},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &delRecClient{obj: virtualClusterObj("vc1", "5", virtualAnnotations)}
			eff, exec, err := planDeleteCluster(t, NewDeleteProvisioningCluster(mustProvisioningClusterKind(t), tc.clients(client)), ccInput{a: []string{"vc1"}})
			require.NoError(t, err)
			require.NotNil(t, exec)
			assert.Equal(t, []string{cascadeWarning, tc.want}, eff.Warnings)
		})
	}
}

// TestDeleteProvisioningClusterOfAVirtualClusterWithoutHostAnnotationsSaysWhy
// asserts that a virtual cluster with an annotation that has no value gets
// the warning with no command, which says why.
func TestDeleteProvisioningClusterOfAVirtualClusterWithoutHostAnnotationsSaysWhy(t *testing.T) {
	t.Parallel()
	for name, annotations := range map[string]map[string]string{
		"no host":      {AnnotationProvider: ProviderK3k, AnnotationK3kNamespace: "vcns"},
		"no namespace": {AnnotationProvider: ProviderK3k, AnnotationParentCluster: "c-host"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &delRecClient{obj: virtualClusterObj("vc1", "5", annotations)}
			eff, _, err := planDeleteCluster(t, NewDeleteProvisioningCluster(mustProvisioningClusterKind(t),
				editionFactory{c: client, edition: engine.EditionPrime}), ccInput{a: []string{"vc1"}})
			require.NoError(t, err)
			assert.Equal(t, []string{cascadeWarning,
				"provisioning cluster vc1 is a virtual cluster: this delete leaves its k3k Cluster, the Job and ConfigMap import-vc1, and the Secret import-vc1 when there is one, on its host cluster; " +
					"this command cannot tell where, because the annotation ui.rancher/parent-cluster or ui.rancher/k3k-namespace has no value"}, eff.Warnings)
		})
	}
}

// TestDeleteProvisioningClusterWithoutTheVirtualClusterAnnotationGetsNoHostWarning
// asserts that a provisioning cluster that has no annotation
// ui.rancher/provider: k3k, whatever other annotations it has, gets the
// cascade warning only.
func TestDeleteProvisioningClusterWithoutTheVirtualClusterAnnotationGetsNoHostWarning(t *testing.T) {
	t.Parallel()
	for name, annotations := range map[string]map[string]string{
		"no annotations":   nil,
		"another provider": {AnnotationProvider: "other", AnnotationParentCluster: "c-host", AnnotationK3kNamespace: "vcns"},
		"host without k3k": {AnnotationParentCluster: "c-host", AnnotationK3kNamespace: "vcns"},
		"unrelated":        {"example.com/x": "y"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &delRecClient{obj: virtualClusterObj("vc1", "5", annotations)}
			eff, _, err := planDeleteCluster(t, NewDeleteProvisioningCluster(mustProvisioningClusterKind(t),
				editionFactory{c: client, edition: engine.EditionPrime}), ccInput{a: []string{"vc1"}})
			require.NoError(t, err)
			assert.Equal(t, []string{cascadeWarning}, eff.Warnings)
		})
	}
}
