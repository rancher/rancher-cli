package k3k

import (
	"context"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/rancher/rancher-cli/internal/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// NewDeleteK3kCluster builds `delete k3k-cluster`: the generated delete of
// the k3k-cluster row, with a warning when a provisioning cluster of the
// Rancher server imports the k3k Cluster as a virtual cluster, whose Rancher
// cluster the delete leaves behind.
func NewDeleteK3kCluster(k kinds.Kind, clients engine.ClusterClientFactory, roots engine.RootClientFactory) runtime.Command {
	warn := func(ctx context.Context, obj *unstructured.Unstructured, hostCluster string) []string {
		if !importedByRancher(ctx, clients, roots, obj, hostCluster) {
			return nil
		}
		return []string{leavesRancherClusterWarning(obj.GetName(), serverEdition(ctx, clients))}
	}
	return resources.NewGuardedDeleteWithObjectWarnings(k, clients, nil, warn)
}

// importedByRancher reports whether the provisioning cluster fleet-default/<name>
// of the k3k Cluster obj is a virtual cluster whose host cluster is hostCluster
// and whose k3k Cluster namespace is the namespace of obj. It reads that one
// provisioning cluster as readProvisioningCluster does; a read that fails
// reads as no.
func importedByRancher(ctx context.Context, clients engine.ClusterClientFactory, roots engine.RootClientFactory, obj *unstructured.Unstructured, hostCluster string) bool {
	local, err := clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return false
	}
	item, err := readProvisioningCluster(ctx, local, roots, obj.GetName())
	if err != nil {
		return false
	}
	vc, ok := provisioning.ReadVirtualCluster(item)
	return ok && vc.Host == hostCluster && vc.Namespace == obj.GetNamespace()
}

// leavesRancherClusterWarning is the warning of a delete of a k3k Cluster that
// the provisioning cluster fleet-default/<name> imports. On Rancher Prime,
// delete virtual-cluster deletes the Rancher cluster and the host objects that
// have the labels of that provisioning cluster. On any other edition the
// command that deletes the Rancher cluster is delete provisioning-cluster.
func leavesRancherClusterWarning(name string, edition engine.Edition) string {
	imports := fmt.Sprintf("provisioning cluster %s/%s imports this k3k Cluster into Rancher as a virtual cluster: the Rancher cluster stays after this delete and loses its cluster agent",
		provisioning.ClusterNamespace, name)
	if edition == engine.EditionPrime {
		return clierr.Text(imports, clierr.Lead("; to delete the Rancher cluster and the host objects that have the labels of that provisioning cluster, run: "),
			clierr.NewCommand("delete virtual-cluster").Arg(name).Flag("--dry-run"))
	}
	return clierr.Text(imports, clierr.Lead("; to delete the Rancher cluster, run: "),
		clierr.NewCommand("delete provisioning-cluster").Arg(name).Flag("--dry-run"))
}

// serverEdition reads the edition of the server, which is unknown when the
// factory cannot report it or the read fails.
func serverEdition(ctx context.Context, clients engine.ClusterClientFactory) engine.Edition {
	if provider, ok := clients.(engine.ServerEditionProvider); ok {
		if edition, err := provider.ServerEdition(ctx); err == nil {
			return edition
		}
	}
	return engine.EditionUnknown
}
