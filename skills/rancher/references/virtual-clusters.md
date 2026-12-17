# Virtual clusters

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
preview. The CLI has no k3k-specific import command; tell the user the Rancher UI route and
the two commands that install the extension.
