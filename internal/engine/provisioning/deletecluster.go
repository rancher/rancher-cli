// deletecluster.go implements the override for the provisioningcluster
// row: `delete provisioning-cluster` ships even though the row stays
// Deletable: false (the row's Deletable flag governs generic
// verb GENERATION, not whether a bespoke command may exist for the kind).
// The command wraps resources.NewGuardedDelete's Plan sequence (Route ->
// Get -> rv capture -> dry-run delete -> Effect) unchanged, adding exactly
// two things after it: a literal-name refusal for "local", and a cascade
// warning appended to the resulting Effect. The guard runs post-inner-Plan,
// so a refused "local" delete has already completed the harmless dry-run.
package provisioning

import (
	"context"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/rancher/rancher-cli/internal/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// cascadeWarning is the advisory note appended to every non-refused
// provisioning-cluster delete's Effect.Warnings (never a gate). It names the
// objects the delete also deletes: the provisioning controller's remove path
// deletes the linked CAPI Cluster, which per cluster-api's own ownership graph
// deletes that Cluster's Machines and (for an RKE2/K3s control plane) its
// RKEControlPlane object, and separately deletes the corresponding
// management.cattle.io Cluster (rancher provisioningv2 remove paths).
const cascadeWarning = "deleting this provisioning cluster also deletes other objects: the provisioning controller deletes the linked CAPI Cluster, which deletes its Machines and RKEControlPlane, and it separately deletes the corresponding management.cattle.io Cluster"

// CascadeWarning is the warning that every delete of a provisioning cluster
// carries, for the delete of the Rancher cluster of a virtual cluster.
const CascadeWarning = cascadeWarning

// localClusterName is the literal argument value NewDeleteProvisioningCluster
// refuses. A plain string comparison against the CLI argument; the guard runs
// after inner.Plan confirms the object's existence, so the refusal requires
// the "local" provisioning-cluster object to be present.
const localClusterName = "local"

// NewDeleteProvisioningCluster builds the delete override for the
// provisioningcluster row. clients is passed straight through to
// resources.NewGuardedDelete, which performs the entire real sequence
// (Route/Get/rv/dry-run/exec) unmodified; this command only wraps that
// Plan with the local-refusal check and the cascade warning, and for a virtual
// cluster the warning that the delete leaves the objects on its host cluster.
func NewDeleteProvisioningCluster(k kinds.Kind, clients engine.ClusterClientFactory) runtime.Command {
	guard := func(_ context.Context, in runtime.Input) error {
		if args := in.Args(); len(args) > 0 && args[0] == localClusterName {
			return clierr.New(clierr.CodeValidation,
				"refusing to delete the local cluster: it is the cluster Rancher runs on")
		}
		return nil
	}
	virtualWarning := func(ctx context.Context, obj *unstructured.Unstructured, _ string) []string {
		vc, ok := ReadVirtualCluster(obj)
		if !ok {
			return nil
		}
		return []string{leftOnHostWarning(vc, serverEdition(ctx, clients))}
	}
	return resources.NewGuardedDeleteWithObjectWarnings(k, clients, guard, virtualWarning, cascadeWarning)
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

// leftOnHostWarning is the warning of a delete of the provisioning cluster of
// a virtual cluster: the k3k Cluster and the import Job and ConfigMap on the
// host cluster stay, and so does the import Secret when there is one. On
// Rancher Prime, delete virtual-cluster deletes with the provisioning cluster
// those of them that have the labels of the provisioning cluster that
// delete virtual-cluster reads; the warning also gives the command that
// previews the delete of each of them. On any other edition the k3k Cluster is
// deleted with delete k3k-cluster.
func leftOnHostWarning(vc VirtualCluster, edition engine.Edition) string {
	if vc.Host == "" || vc.Namespace == "" {
		return fmt.Sprintf("provisioning cluster %s is a virtual cluster: this delete leaves its k3k Cluster, the Job and ConfigMap import-%s, and the Secret import-%s when there is one, on its host cluster; "+
			"this command cannot tell where, because the annotation %s or %s has no value",
			vc.Name, vc.Name, vc.Name, AnnotationParentCluster, AnnotationK3kNamespace)
	}
	leaves := fmt.Sprintf("provisioning cluster %s is a virtual cluster: this delete leaves its k3k Cluster %s/%s, the Job and ConfigMap import-%s, and the Secret import-%s when there is one, on host cluster %s",
		vc.Name, vc.Namespace, vc.Name, vc.Name, vc.Name, vc.Host)
	if edition == engine.EditionPrime {
		host := func(c clierr.Command) clierr.Command {
			return c.FlagValue("--cluster", vc.Host).FlagValue("--namespace", vc.Namespace).Flag("--dry-run")
		}
		return clierr.Text(leaves+"; the command delete virtual-cluster deletes, together with the provisioning cluster, those of them that have the labels "+
			LabelVirtualClusterID+" and "+LabelVirtualClusterUID+" with the Rancher cluster id and the uid of this provisioning cluster, and stops before any delete when it cannot read the host cluster",
			clierr.Lead("; to preview it, run: "), clierr.NewCommand("delete virtual-cluster").Arg(vc.Name).Flag("--dry-run"),
			clierr.Lead("; to preview the delete of the k3k Cluster, run: "), host(clierr.NewCommand("delete k3k-cluster").Arg(vc.Name)),
			clierr.Lead("; of the Job, run: "), host(clierr.NewCommand("delete job").Arg(vc.ImportName())),
			clierr.Lead("; of the ConfigMap, run: "), host(clierr.NewCommand("delete configmap").Arg(vc.ImportName())),
			clierr.Lead("; of the Secret, when there is one, run: "), host(clierr.NewCommand("delete secret").Arg(vc.ImportName())))
	}
	return clierr.Text(leaves, clierr.Lead("; to delete the k3k Cluster, run: "),
		clierr.NewCommand("delete k3k-cluster").Arg(vc.Name).FlagValue("--cluster", vc.Host).FlagValue("--namespace", vc.Namespace).Flag("--dry-run"))
}
