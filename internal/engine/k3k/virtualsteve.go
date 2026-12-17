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

// listProvisioningClusters lists the provisioning clusters in fleet-default
// through the Kubernetes API of the local cluster and, after a 403, through
// Steve as the caller, which lists what the caller can get: the Kubernetes
// API refuses the list to a cluster's owner and members. roots may be nil,
// which skips the Steve read.
func listProvisioningClusters(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory) ([]unstructured.Unstructured, error) {
	list, err := local.List(ctx, kindRow("provisioningcluster").GVR, provisioning.ClusterNamespace, "")
	if err == nil {
		return list.Items, nil
	}
	if roots == nil {
		return nil, err
	}
	items, err := resources.ProvisioningClustersAfterForbidden(ctx, roots, err)
	if err != nil {
		return nil, err
	}
	var out []unstructured.Unstructured
	for _, item := range items {
		if item.GetNamespace() == provisioning.ClusterNamespace {
			out = append(out, item)
		}
	}
	return out, nil
}

// hostListError is the refusal of a host check whose list of the provisioning
// clusters failed through the Kubernetes API and through Steve: the check
// cannot tell whether the host cluster is a virtual cluster, and the command
// stops. It keeps the code of the list's error and says which list was
// refused and why; done says what the command did not do.
func hostListError(host string, err error, done string) error {
	ce := clierr.From(err)
	return clierr.Wrap(ce, fmt.Sprintf("cannot check whether cluster %s is a virtual cluster: the list of the provisioning clusters in %s "+
		"(list on clusters.provisioning.cattle.io, through the Kubernetes API of the local cluster and through Steve) failed: %s; %s",
		host, provisioning.ClusterNamespace, ce.Message, done))
}
