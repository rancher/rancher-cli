package k3k

import (
	"context"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// readProvisioningCluster reads the provisioning cluster fleet-default/name
// through the Kubernetes API of the local cluster and, after a 403, through
// Steve as the caller: Rancher gives a cluster's owner and members get by name
// on its provisioning cluster through Steve only, as the provisioningcluster
// row's SteveReadOnForbidden says. When Steve refuses or does not find it, the
// Kubernetes API's 403 is returned. roots may be nil, which skips the Steve
// read.
func readProvisioningCluster(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory, name string) (*unstructured.Unstructured, error) {
	obj, err := local.Get(ctx, kindRow("provisioningcluster").GVR, provisioning.ClusterNamespace, name)
	if err == nil || !forbidden(err) || roots == nil {
		return obj, err
	}
	return resources.ProvisioningClusterAfterForbidden(ctx, roots, provisioning.ClusterNamespace, name, err)
}

// listProvisioningClusters lists the provisioning clusters through the
// Kubernetes API of the local cluster, in fleet-default only, and, after a
// 403, through Steve as the caller. The Steve read covers every namespace,
// because the provisioning cluster of a host can be in another Fleet
// workspace; Steve lists only the clusters that the caller can get, and the
// Kubernetes API refuses the list to a cluster's owner and members. refused
// is the Kubernetes API's error when the items are the ones of Steve, and nil
// when they are the ones of the Kubernetes API. roots may be nil, which skips
// the Steve read.
func listProvisioningClusters(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory) (items []unstructured.Unstructured, refused, err error) {
	list, err := local.List(ctx, kindRow("provisioningcluster").GVR, provisioning.ClusterNamespace, "")
	if err == nil {
		return list.Items, nil, nil
	}
	if roots == nil {
		return nil, nil, err
	}
	steveItems, serr := resources.ProvisioningClustersAfterForbidden(ctx, roots, err)
	if serr != nil {
		return nil, nil, serr
	}
	return steveItems, err, nil
}

// checkProvisioningClusterOfHost reports whether the provisioning cluster of
// the host cluster is a virtual cluster. The list that Steve returns has only
// the provisioning clusters that the caller can get, in every namespace; an
// item of any namespace whose status.clusterName is the host is the
// provisioning cluster of the host. When the items are the ones of Steve
// (refused is set) and none is the provisioning cluster of the host, the
// check cannot tell and returns hostNotListedError; with the list of the
// Kubernetes API, a host that is not listed is not a virtual cluster.
func checkProvisioningClusterOfHost(items []unstructured.Unstructured, refused error, host, typed, done string) (virtual *unstructured.Unstructured, err error) {
	found := false
	for i := range items {
		item := &items[i]
		if id, _, _ := unstructured.NestedString(item.Object, "status", "clusterName"); id != host {
			continue
		}
		found = true
		if provisioning.IsVirtualCluster(item) {
			return item, nil
		}
	}
	if !found && refused != nil {
		return nil, hostNotListedError(typed, refused, done)
	}
	return nil, nil
}

// hostListError is the refusal of a host check whose list of the provisioning
// clusters failed through the Kubernetes API of the local cluster and, after a
// 403, through Steve too: the check cannot tell whether the host cluster is a
// virtual cluster, and the command stops. It keeps the code of the list's
// error and says which list was refused and why; done says what the command
// did not do.
func hostListError(host string, err error, done string) error {
	ce := clierr.From(err)
	return clierr.Wrap(ce, fmt.Sprintf("cannot check whether cluster %s is a virtual cluster: the list of the provisioning clusters "+
		"(list on clusters.provisioning.cattle.io, in %s through the Kubernetes API of the local cluster and, after a 403, in every namespace through the Steve API) failed: %s; %s",
		host, provisioning.ClusterNamespace, ce.Message, done))
}

// hostNotListedError is the refusal of a host check when the Kubernetes API
// refused the list with a 403 and the list that Steve returned has no
// provisioning cluster of the host. Steve lists only the ones that the caller
// can get: the check cannot tell whether the host is a virtual cluster. It
// keeps the code of the Kubernetes API's error; done says what the command did
// not do.
func hostNotListedError(host string, refused error, done string) error {
	ce := clierr.From(refused)
	return clierr.Wrap(ce, fmt.Sprintf("cannot check whether cluster %s is a virtual cluster: the Kubernetes API refused the list of the provisioning clusters in %s (%s), "+
		"and the list that the Steve API returns has no provisioning cluster for it that you can get; %s",
		host, provisioning.ClusterNamespace, ce.Message, done))
}
