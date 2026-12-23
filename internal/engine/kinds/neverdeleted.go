package kinds

const (
	reasonKubernetesNeverDeletes     = "Kubernetes never deletes it"
	reasonRancherNeverDeletesOnLocal = "Rancher never deletes it on the local cluster"

	// localClusterID is the id of Rancher's local cluster.
	localClusterID = "local"
)

// NeverDeletedReason is why Kubernetes or Rancher never deletes the namespace
// name on the cluster clusterID, or "" when neither keeps it: Kubernetes keeps
// default, kube-system and kube-public on every cluster, and Rancher keeps
// local and fleet-local on its local cluster.
func NeverDeletedReason(name, clusterID string) string {
	switch name {
	case "default", "kube-system", "kube-public":
		return reasonKubernetesNeverDeletes
	case "local", "fleet-local":
		if clusterID == localClusterID {
			return reasonRancherNeverDeletesOnLocal
		}
	}
	return ""
}
