package provisioning

import (
	"context"

	"github.com/rancher/rancher-cli/internal/client/selfuser"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ClusterNamespace is the namespace of the provisioning clusters that
// create cluster and create virtual-cluster write, as the Rancher UI writes
// them.
const ClusterNamespace = clusterNamespace

// The annotations of a provisioning cluster that the Rancher UI's create of
// a virtual cluster writes: the provisioning cluster imports a k3k Cluster
// that runs on a host cluster.
const (
	// AnnotationProvider is k3k on a virtual cluster.
	AnnotationProvider = "ui.rancher/provider"
	// ProviderK3k is the value of AnnotationProvider on a virtual cluster.
	ProviderK3k = "k3k"
	// AnnotationParentCluster is the id of the host cluster.
	AnnotationParentCluster = "ui.rancher/parent-cluster"
	// AnnotationParentClusterDisplay is the display name of the host
	// cluster, which the Rancher UI groups the cluster list by.
	AnnotationParentClusterDisplay = "ui.rancher/parent-cluster-display"
	// AnnotationK3kNamespace is the namespace of the k3k Cluster on the
	// host cluster; the k3k Cluster has the provisioning cluster's name.
	AnnotationK3kNamespace = "ui.rancher/k3k-namespace"
	// AnnotationK3kMode is the spec.mode of the k3k Cluster.
	AnnotationK3kMode = "ui.rancher/k3k-mode"
	// AnnotationImportedVersionManagement is "false" on a virtual cluster:
	// Rancher does not manage the version of the imported cluster.
	AnnotationImportedVersionManagement = "rancher.io/imported-cluster-version-management"
)

// The labels that create virtual-cluster writes on each object that it creates
// on the host cluster of a virtual cluster, and the values that a preview shows
// in their place while the run has not read them.
const (
	// LabelVirtualClusterID is the key of the label whose value is the Rancher
	// cluster id of the virtual cluster: the status.clusterName of its
	// provisioning cluster.
	LabelVirtualClusterID = "cli.rancher.io/virtual-cluster-id"
	// LabelVirtualClusterUID is the key of the label whose value is the
	// metadata.uid of the provisioning cluster.
	LabelVirtualClusterUID = "cli.rancher.io/virtual-cluster-uid"
	// PlaceholderRancherClusterID is the value of LabelVirtualClusterID in a
	// preview of a run that has not read the Rancher cluster id.
	PlaceholderRancherClusterID = "the-rancher-cluster-id"
	// PlaceholderProvisioningClusterUID is the value of
	// LabelVirtualClusterUID in a preview of a run that creates the
	// provisioning cluster.
	PlaceholderProvisioningClusterUID = "the-provisioning-cluster-uid"
)

// VirtualCluster is what the annotations of a provisioning cluster say about
// the k3k Cluster that it imports.
type VirtualCluster struct {
	// Name is the name of the provisioning cluster and of the k3k Cluster.
	Name string
	// Host is the id of the host cluster, and HostDisplay its display name.
	Host, HostDisplay string
	// Namespace is the namespace of the k3k Cluster on the host cluster.
	Namespace string
	// Mode is the spec.mode of the k3k Cluster when it was written.
	Mode string
}

// ImportName is the name of the import Job, ConfigMap and Secret of the
// virtual cluster on its host cluster.
func (vc VirtualCluster) ImportName() string { return "import-" + vc.Name }

// ReadVirtualCluster reads the virtual cluster annotations of a provisioning
// cluster. It reports false for a provisioning cluster whose
// AnnotationProvider is not ProviderK3k.
func ReadVirtualCluster(obj *unstructured.Unstructured) (VirtualCluster, bool) {
	if obj == nil {
		return VirtualCluster{}, false
	}
	ann := obj.GetAnnotations()
	if ann[AnnotationProvider] != ProviderK3k {
		return VirtualCluster{}, false
	}
	return VirtualCluster{
		Name:        obj.GetName(),
		Host:        ann[AnnotationParentCluster],
		HostDisplay: ann[AnnotationParentClusterDisplay],
		Namespace:   ann[AnnotationK3kNamespace],
		Mode:        ann[AnnotationK3kMode],
	}, true
}

// IsVirtualCluster reports whether a provisioning cluster is a virtual
// cluster: its AnnotationProvider is ProviderK3k, or it has an
// AnnotationParentCluster, which the Rancher UI reads to leave a virtual
// cluster out of its list of host clusters.
func IsVirtualCluster(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	ann := obj.GetAnnotations()
	return ann[AnnotationProvider] == ProviderK3k || ann[AnnotationParentCluster] != ""
}

// CallerID is the user ID of the caller, from the SelfUser request that
// SetCreatorID sends.
func CallerID(ctx context.Context, client engine.ClusterClient) (string, error) {
	probe, err := client.Create(ctx, selfuser.GVR, "", selfuser.New(), false)
	if err != nil {
		return "", err
	}
	id := selfuser.UserID(probe)
	if id == "" || !validUserIDRe.MatchString(id) {
		return "", clierr.New(clierr.CodeGeneric, "the SelfUser response has no valid user ID")
	}
	return id, nil
}

// CreatorID is the value of the creatorId annotation of a provisioning
// cluster, "" when it has none.
func CreatorID(obj *unstructured.Unstructured) string {
	return obj.GetAnnotations()[creatorIDAnnotation]
}

// SetCreatorID sets the creatorId annotation that create cluster sets on
// obj, from a SelfUser request: the request is a create of a virtual
// object that only reads who the caller is. It returns "" on success, or the
// warning of create cluster for an annotation that could not be set.
func SetCreatorID(ctx context.Context, client engine.ClusterClient, obj *unstructured.Unstructured) string {
	return stampCreatorID(ctx, client, obj)
}
