# Virtual clusters

For a virtual cluster that Rancher manages, use `rancher create virtual-cluster` (Rancher Prime);
`rancher create k3k-cluster` is for the k3k Cluster alone.
`rancher create k3k-cluster <name> --cluster <c> --namespace <ns>` creates only a k3k
Cluster (`clusters.k3k.io`), a virtual cluster that k3k runs on the host cluster `<c>`.
Rancher does not import it: it has no row in `rancher get cluster` and no Rancher kubeconfig.
The result of `--apply` carries a warning that says so. Read the k3k Cluster with
`rancher get k3k-cluster`. On Rancher Prime, with the SUSE Virtual Clusters extension
installed, the Rancher UI creates a virtual cluster and imports it in one step:
Cluster Management > Create > K3K. The extension is not installed by default. To install it, run
`rancher extension add-repository rancher-ui-plugins --dry-run` (skip it when the repository
is added) and add `--apply` after reading the preview, then run
`rancher extension install virtual-clusters --dry-run` and add `--apply` after reading the
preview. On Rancher Prime, `rancher create virtual-cluster <name> --cluster <c> --namespace <ns>`
creates a virtual cluster and imports it into Rancher without the extension, and
`rancher create virtual-cluster <name> --cluster <c> --from-k3k-cluster <ns>/<name>` imports a
k3k Cluster that `create k3k-cluster` created. On Rancher Prime, `rancher delete virtual-cluster <name>`
deletes the Rancher cluster and the objects on the host cluster that have the labels that
`create virtual-cluster` writes. It lists any other object of those names, such as a k3k Cluster that
`--from-k3k-cluster` imported, as not deleted, with the command that previews its delete. On any other edition these commands are refused with PRIME_REQUIRED.

Read the VirtualClusterPolicies of a host cluster with `rancher get virtual-cluster-policy --cluster <c>`:
MODE is the only mode that a k3k Cluster may have in a namespace with the label `policy.k3k.io/policy-name=<policy>`.
Create one from a manifest with `rancher create resource -f <file> --cluster <c>`; `rancher patch virtual-cluster-policy`
and `rancher delete virtual-cluster-policy` change or delete one, and their previews say what k3k then does to the
namespaces of the policy and their k3k Clusters.
