package k3k

// VirtualClustersFeature is the key that the PRIME_REQUIRED details of create
// virtual-cluster and delete virtual-cluster carry as feature. The server has
// no Feature of this name: the CLI never reads it.
const VirtualClustersFeature = "virtual-clusters"

// importName is the name of the import ConfigMap, Secret and Job of the
// virtual cluster name, with the names that the Rancher UI gives the
// ConfigMap and the Job.
func importName(name string) string { return "import-" + name }

// kubeconfigSecretName is the Secret in which the k3k controller writes the
// kubeconfig of the k3k Cluster name, in its namespace.
func kubeconfigSecretName(name string) string { return "k3k-" + name + "-kubeconfig" }
