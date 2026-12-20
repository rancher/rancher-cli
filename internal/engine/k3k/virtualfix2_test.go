package k3k

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// moveHostProvisioningCluster moves the provisioning cluster of the host
// cluster c-host to the namespace ns, and makes it a virtual cluster when
// virtual is true.
func moveHostProvisioningCluster(w *vcWorld, ns string, virtual bool) {
	host := w.get("local", "clusters", "fleet-default", "prod")
	delete(w.objects, vcKey("local", "clusters", "fleet-default", "prod"))
	host.SetNamespace(ns)
	if virtual {
		host.SetAnnotations(map[string]string{"ui.rancher/provider": "k3k"})
	}
	w.put("local", "clusters", ns, host)
}

// refuseKubernetesList makes the Kubernetes API refuse the list of the
// provisioning clusters in fleet-default, as it does for a cluster's owner and
// members; the check then reads the list through Steve.
func refuseKubernetesList(w *vcWorld) {
	w.errs["list "+vcKey("local", "clusters", "fleet-default", "")] = forbiddenErr("clusters", "")
}

// TestCreateVirtualClusterReadsTheHostFromTheListOfSteveInAnyNamespace
// asserts that, when the Kubernetes API refuses the list of the provisioning
// clusters and the list of Steve has the provisioning cluster of the host,
// create reads that cluster in fleet-default and in another namespace (the
// host can be in another Fleet workspace). A host that is not a virtual
// cluster goes on, with no write but the dry-runs. A host that is a virtual
// cluster is refused with the message of a virtual host, not the message of a
// host that is not listed.
func TestCreateVirtualClusterReadsTheHostFromTheListOfSteveInAnyNamespace(t *testing.T) {
	t.Parallel()
	for _, ns := range []string{"fleet-default", "fleet-other"} {
		t.Run(ns+" and not virtual", func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			moveHostProvisioningCluster(w, ns, false)
			refuseKubernetesList(w)
			eff, _, err := planVC(t, w, vcInput())
			require.NoError(t, err)
			assert.NotEmpty(t, eff.Objects)
			assert.Empty(t, w.realWrites(), "a preview writes nothing but dry-runs")
		})
		t.Run(ns+" and virtual", func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			moveHostProvisioningCluster(w, ns, true)
			refuseKubernetesList(w)
			_, _, err := planVC(t, w, vcInput())
			require.ErrorContains(t, err, "cluster c-host is a virtual cluster (provisioning cluster "+ns+"/prod has the annotation")
			require.ErrorContains(t, err, "a virtual cluster cannot be the host of another")
			assert.Equal(t, clierr.CodeValidation, clierr.From(err).Code)
			assert.Empty(t, w.writes(), "no create, update or delete, dry-runs included")
		})
	}
}

// TestDeleteVirtualClusterReadsTheHostFromTheListOfSteveInAnyNamespace
// asserts the same for delete: a host that is not a virtual cluster goes on to
// the preview with no write but the dry-runs, and a host that is a virtual
// cluster is refused with the message of a virtual host.
func TestDeleteVirtualClusterReadsTheHostFromTheListOfSteveInAnyNamespace(t *testing.T) {
	t.Parallel()
	vc1 := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	plan := func(w *vcWorld) error {
		cmd, ok := NewDeleteVirtualCluster(vcFactory{w: w}, vcFactory{w: w}).(runtime.MutatingCommand)
		require.True(t, ok)
		_, _, err := cmd.Plan(t.Context(), input{args: []string{"vc1"}, strs: map[string]string{}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}})
		return err
	}
	for _, ns := range []string{"fleet-default", "fleet-other"} {
		t.Run(ns+" and not virtual", func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			moveHostProvisioningCluster(w, ns, false)
			w.put("local", "clusters", "fleet-default", vc1.DeepCopy())
			refuseKubernetesList(w)
			require.NoError(t, plan(w))
			assert.Empty(t, w.realWrites(), "a preview writes nothing but dry-runs")
		})
		t.Run(ns+" and virtual", func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			moveHostProvisioningCluster(w, ns, true)
			w.put("local", "clusters", "fleet-default", vc1.DeepCopy())
			refuseKubernetesList(w)
			err := plan(w)
			require.ErrorContains(t, err, "has the annotation ui.rancher/parent-cluster c-host, which is a virtual cluster, and a virtual cluster cannot host another")
			assert.Empty(t, w.writes(), "no delete, dry-runs included")
		})
	}
}
