# Command reference

Part of the [Rancher CLI docs](README.md) · [operational reference](REFERENCE.md)

Every fixed command of the `rancher` CLI, by group. For the live catalog -
which also lists the generated `get`/`patch`/`delete` commands for every
kind - run `rancher schema`; `rancher schema <command>` shows one command
in detail.

[Authentication](#authentication) ·
[Configuration](#configuration) ·
[Create](#create) ·
[Projects & access](#projects--access) ·
[OIDC client](#oidc-client) ·
[Cluster scaling & autoscaling](#cluster-scaling--autoscaling) ·
[Nodes](#nodes) ·
[Read & inspect](#read--inspect) ·
[Apps](#apps) ·
[Extensions](#extensions) ·
[Access](#access) ·
[Logs & support](#logs--support) ·
[kubectl integration](#kubectl-integration) ·
[Telemetry](#telemetry) ·
[Discovery & tooling](#discovery--tooling)

<!-- conformance:commands-table -->
## Authentication

| Command | Purpose |
|---|---|
| `auth login [<name>] [--url <url>] [--default]` | Log in with a token (interactive prompt or `--token-stdin`, secrets never on the command line); `--url` creates the profile when `<name>` is new, once the sign-in succeeds (a failed login writes no profile), and refuses when `<name>` is a profile at a different URL. Omitting `<name>` with `--url` derives it from the URL's hostname, with the same refuse-on-collision rule. Verifies a pasted/piped token against the server before storing it, with one `SelfSubjectReview` that also names the token's owner, which the login records (`--no-verify` skips this and records no owner; not available with the provider sign-in flow, which is already authenticated). Never sets the default profile: only `--default` does, and only after the credential is stored. A profile's user and auth config never change: a login as another user or through another auth config is refused after the sign-in and the token it created is revoked. `--credential-store` changes where the directory keeps its credentials, after the new credential is stored: a change takes only this profile's credential, and refuses before the sign-in while another profile or kubectl login (a login the kubectl exec plugin keeps for itself, under `pluginLogins`) still has one in the store being left. `--from-helper`, for a credential helper that cannot store, records the user of the credential the helper has for the profile, and stores nothing. |
| `auth set-default-profile [<name>] [--clear]` | Set the default profile (the profile a run uses when it names none with `--profile` or `RANCHER_CLI_PROFILE`) or remove it with `--clear`; it changes the default for every process on the config directory; when the directory has profiles and no default, a command that names no profile fails `NO_DEFAULT_PROFILE` (exit 2) |
| `auth logout [<name>]` | Clear the stored login token for the default profile, `<name>`, or every profile and kubectl login with `--all`; keeps the profile; deletes the exec-credential cache records its login made, then revokes on the server the tokens the CLI created and recorded (`revoked`, `notRevoked`); records the logout on the profile or kubectl login |
| `auth set-server-ca <name> [--cacert <file>] [--clear-cacert]` | Set or clear the CA of the server of a profile: every profile at that server takes it, in one write; the server is checked with the new CA first (a certificate that fails is `TLS_TRUST` and nothing is written); stored logins and cached kubectl credentials are kept; a kubectl login keeps its own CA |
| `auth delete-profile <name>` | Delete a profile or a kubectl login: delete its stored credential and exec-credential cache records, revoke on the server the tokens the CLI created and recorded, remove it and clear the default profile when it was the default; `revoked` and `notRevoked` report each token, with a `recovery` for one left on the removed profile or kubectl login; `remainingPluginLogins` lists the kubectl logins left at the server whose URL can be used and `leftCache` the cached credentials there that belong to no profile or kubectl login |
| `auth list-profiles` | List every profile and kubectl login from `config.yaml` alone: server, user (login name and id), auth config, credential; no credential read, no request |
| `auth status [<name>]` | Check the connection and credential of one profile (the default when none is named): connectivity, the credential, the user the profile records (AUTH when the server reports another user); an unfinished credential store change and what it has left |
| `auth get-token` | exec-credential plugin (invoked by kubeconfigs, not by hand); with `--user-id` it hands kubectl only tokens Rancher reports as that user's |
| `auth list-tokens` | List cached exec-credential records (name, server, cluster, token, expiry); the TOKEN column names the token of each record |
| `auth delete-token [<name>]` | Clear cached exec-credential token(s), then revoke on the server the cluster tokens the CLI created and recorded; idempotent (no match = success, in a config directory that exists; a config directory that does not exist is `NOT_FOUND` and nothing is created) |

## Configuration

| Command | Purpose |
|---|---|
| `config path` | Print the resolved config file path (whether or not the file exists yet) |
| `config status` | Print config diagnostics: file path, default profile, effective credential store and its source, completion settings; token reuse, every profile, and every kubectl login whose CLI-created tokens are still live, with the commands that revoke those tokens; every profile or kubectl login whose exec-credential cache writes are paused while a change of its credential finishes, with the reason; an unfinished credential store change and what it has left; first stop when tab completion shows no candidates |
| `config edit` | Edit the config in `$VISUAL`/`$EDITOR` on a validated temp copy - never in place; refuses a `version` other than 2, adding, removing or changing a profile or a kubectl login, and a change to `defaultProfile`, `credentialStore` (a login with `--credential-store` changes it), `tokenReuse`, whether usage recording is on (`telemetry`), `bindingStamp` or `credentialTransitionId`, naming the command that makes the change where there is one (`auth delete-profile` removes a kubectl login) |
| `config set-completion` | Persist live-completion preferences: enable/disable network completion and set the per-TAB HTTP budget (max 2s) |
| `config set-token-reuse` | Let the kubectl exec plugin (`auth get-token`) reuse one login credential per server: on, the first cache miss runs one login and stores an unscoped credential under `exec-login-<host>`; off (default) restores the per-cluster login and lists the dormant kubectl logins and the command that removes each (`auth delete-profile`) |

The default profile is the config's only session state - cluster and project
scope are explicit flags per invocation. `auth set-default-profile` is the
migrating target for the legacy `server switch` command; `--profile` or
`RANCHER_CLI_PROFILE` picks a profile for one run and writes nothing.

## Create

| Command | Purpose |
|---|---|
| `create project [id]` | Create a project with an id you give, or with an id Rancher generates when you pass `--display-name` and no id; optionally with a resource quota and default container resource limits; Rancher gives the creator the project's creator default roles - dry-run/apply |
| `create namespace <name>` | Create a namespace, optionally inside a project from birth - dry-run/apply |
| `create secret <name>` | Create a secret: bare namespaced, or project-scoped into the project's backing namespace; values from `--from-literal` pairs, or from files and stdin with `--from-file [key=]path`, or from `KEY=value` lines of a file or stdin with `--from-env-file path` - dry-run/apply |
| `create resource -f <file\|->` | Create/apply a resource from a YAML manifest (file or stdin; every byte order mark at the start of the file or stdin is dropped); dry-run/apply |
| `create token` | Create a server-side derived token (`ext.Token`), shown once - sensitive; dry-run/apply --yes |
| `create kubeconfig` | Create a server-side, embedded, revocable kubeconfig (`ext.Kubeconfig`) to stdout, shown once - sensitive; dry-run/apply --yes |
| `create oidc-client <name>` | Create an OIDC client for Rancher's embedded OIDC provider; waits for provisioning, prints the initial client secret once with live discovery endpoints - sensitive; dry-run/apply --yes. A Rancher Prime feature; the connected server decides whether it is available. |
| `create user <username> --password-stdin [--global-role <id>]` | Create a local user (`v3 User`), its password secret (`cattle-local-user-passwords`) and a `v3 GlobalRoleBinding` for each global role Rancher gives new users by default (`newUserDefault`), or for each `--global-role`; password never on the command line - sensitive; a newline inside the password is refused; a username that a user already has is refused with CONFLICT; dry-run/apply --yes. Requires a server that supports local user passwords. |
| `create password-change-request <user> --password-stdin [--current-password-stdin]` | Change a local user's password (`ext.cattle.io PasswordChangeRequest`); completes synchronously; password never on the command line - sensitive; with `--current-password-stdin`, stdin holds two lines: line 1 the current password (`currentPassword`), line 2 the new password; Rancher requires the current password when you change your own password without permission to change every user's password; a newline inside the password is refused; exit 2 when Rancher refuses the current password, exit 6 when you change another user's password without permission to change every user's password; in PowerShell 7.1 or later, pipe the current password and then the new password, `$current, $new \| rancher create password-change-request <user> --current-password-stdin --password-stdin`; you can pipe an ASCII password from Windows PowerShell 5.1 (rancher drops the byte order mark it sends before piped text), and a non-ASCII password after `$OutputEncoding = [System.Text.Encoding]::UTF8`; by default Windows PowerShell 5.1 sends `?` for a non-ASCII character; dry-run/apply --yes. Requires a server that supports local user passwords. |
| `create cluster <name>` | Create a provisioning cluster: imported, custom, or node-driver with one machine pool; the settings the Rancher UI form fills in are left unset unless a full manifest sets them, see [REFERENCE.md](REFERENCE.md#cluster-provisioning) - dry-run/apply |
| `create cloud-credential <driver> <display-name>` | Create a cloud credential through Rancher's Norman API, which runs Rancher's credential checks; secret values come only from `--from-file`, never the command line; waits until the credential is readable; dry-run/apply; details in [REFERENCE.md](REFERENCE.md#cloud-credentials) |
| `patch cloud-credential <credential>` | Change a cloud credential's fields, display name or description through Rancher's Norman API; secret values come only from `--from-file`; reads the credential again before the write; dry-run/apply (`--yes` when it replaces a secret value); details in [REFERENCE.md](REFERENCE.md#cloud-credentials) |
| `delete cloud-credential <credential>` | Delete a cloud credential through Rancher's Norman API; refused while a provisioning cluster uses it, with a warning for each hosted cluster that uses it and each provisioning cluster that uses it only for etcd snapshots in S3; dry-run/apply --yes; details in [REFERENCE.md](REFERENCE.md#cloud-credentials) |
| `create machine-config <kind> <name>` | Create a standalone machine config for `create cluster --machine-config` - dry-run/apply; flag details in [REFERENCE.md](REFERENCE.md#cluster-provisioning) |
| `create k3k-cluster <name> --cluster <c> --namespace <ns>` | Create a k3k Cluster, a virtual cluster, in an existing namespace of a host cluster; fields that are not set by a flag keep k3k's defaults; in a namespace under a VirtualClusterPolicy it refuses the flags that the policy replaces and, when it can read the policy, writes the policy's mode and defaults as the Rancher UI does; waits until the k3k Cluster is ready; it creates only the k3k Cluster, which Rancher does not import; on Rancher Prime, `create virtual-cluster` creates a k3k Cluster and imports it, and, with the SUSE Virtual Clusters extension installed, the Rancher UI creates a virtual cluster and imports it in one step (Cluster Management > Create > K3K), and `extension add-repository rancher-ui-plugins` then `extension install virtual-clusters` install the extension - dry-run/apply; details in [REFERENCE.md](REFERENCE.md#k3k-clusters) |
| `create virtual-cluster <name> --cluster <c> --namespace <ns>` | Create a virtual cluster: the provisioning cluster that imports it into Rancher first, then a k3k Cluster on a host cluster and the import ConfigMap, Secret and Job on the host; each object on the host gets the labels `cli.rancher.io/virtual-cluster-id` and `cli.rancher.io/virtual-cluster-uid`; `--from-k3k-cluster <ns>/<name>` imports an existing k3k Cluster instead, without labeling it; waits until the Rancher cluster is Active; a run that writes the Secret or replaces an import object requires `--yes` - dry-run/apply; details in [REFERENCE.md](REFERENCE.md#virtual-clusters). A Rancher Prime feature; the connected server decides whether it is available. |
| `delete virtual-cluster <name>` | Delete a virtual cluster: its provisioning cluster, then the import Job, the ConfigMap, the import Secret and the k3k Cluster on the host cluster, each only when it has the labels that `create virtual-cluster` writes; an object of those names without them is listed as not deleted, with the command that previews its delete; the namespace stays - destructive; dry-run/apply --yes. A Rancher Prime feature; the connected server decides whether it is available. |

## Projects & access

| Command | Purpose |
|---|---|
| `project add-namespace <ns>` | Add a namespace to a project - dry-run/apply |
| `project move-namespace <ns>` | Move a namespace to another project in one write - dry-run/apply |
| `project remove-namespace <ns>` | Remove a namespace from its project and remove its project label - dry-run/apply |
| `grant <subject>` | Grant a role at project, cluster, or global scope - dry-run/apply --yes |
| `revoke <subject>` | Revoke role binding(s) at a scope; omitting `--role` revokes every role there - destructive; dry-run/apply --yes |

## OIDC client

| Command | Purpose |
|---|---|
| `oidc-client add-secret <client>` | Add a new client secret; waits for the controller, shown once - sensitive; dry-run/apply --yes. A Rancher Prime feature; the connected server decides whether it is available. |
| `oidc-client rotate-secret <client> [secret-name]` | Regenerate a client secret (name required with more than one secret); shown once - sensitive; dry-run/apply --yes. A Rancher Prime feature; the connected server decides whether it is available. |
| `oidc-client remove-secret <client> <secret-name>` | Remove a client secret - destructive; dry-run/apply --yes. A Rancher Prime feature; the connected server decides whether it is available. |

See also `create oidc-client` in [Create](#create), which creates the client itself.

## Cluster scaling & autoscaling

| Command | Purpose |
|---|---|
| `cluster scale <cluster> --pool <name> --nodes <n>` | Change the number of nodes in a machine pool; refuses when the machine pool has autoscaling turned on and autoscaling is not paused, or when the cluster has no machine pools - destructive; dry-run/apply --yes |
| `cluster set-autoscaling <cluster> --pool <name> --min <n> --max <m>` | Turn on autoscaling for a machine pool - destructive; dry-run/apply --yes. A Rancher Prime feature; the connected server decides whether it is available. |
| `cluster clear-autoscaling <cluster> --pool <name>` | Turn off autoscaling for a machine pool; succeeds and changes nothing when the machine pool has no autoscaling - destructive; dry-run/apply --yes. A Rancher Prime feature; the connected server decides whether it is available. |
| `cluster pause-autoscaling <cluster>` | Pause the cluster autoscaler cluster-wide - destructive; dry-run/apply --yes. A Rancher Prime feature; the connected server decides whether it is available. |
| `cluster resume-autoscaling <cluster>` | Resume the cluster autoscaler cluster-wide - destructive; dry-run/apply --yes. A Rancher Prime feature; the connected server decides whether it is available. |
| `cluster upgrade <cluster> --k8s-version <version>` | Upgrade the Kubernetes version of a provisioned or imported RKE2 or K3s cluster with the version checks of the Rancher UI, and wait until Rancher reports the upgrade done; the preview names the newest etcd snapshot, because the upgrade cannot be reversed with this command - destructive; dry-run/apply --yes |
| `cluster set-upgrade-strategy <cluster>` | Set how Rancher upgrades the nodes of a provisioned or imported RKE2 or K3s cluster: the concurrency of control plane and worker nodes and whether Rancher drains them first, with the drain options for a provisioned cluster; the preview is a server dry-run, the command writes the Rancher UI's defaults for the drain options a cluster does not have when it turns drain on, and does not wait for an upgrade - destructive for a provisioned cluster; dry-run/apply --yes, an imported cluster needs --apply only |
| `cluster save-etcd-snapshot <cluster>` | Take an etcd snapshot of a provisioned RKE2 or K3s cluster as the Rancher UI does, wait until Rancher reports it taken and list the cluster's snapshots; the command refuses while another operation is in progress on the cluster and while the cluster is not ready - destructive; dry-run/apply --yes |
| `cluster restore-etcd-snapshot <cluster> --snapshot <name>` | Restore a provisioned RKE2 or K3s cluster from one of its etcd snapshots as the Rancher UI does: Rancher stops Kubernetes on every node and replaces the cluster's etcd data with the snapshot; the command checks the snapshot and `--restore-mode` (`none`, `kubernetesVersion`, `all`; default: the Rancher UI's default for the snapshot), refuses while another operation is in progress on the cluster and while the cluster is not ready, and waits until Rancher reports the restore finished - destructive; dry-run/apply --yes |
| `cluster rotate-certificates <cluster>` | Rotate the certificates of a provisioned RKE2 or K3s cluster as the Rancher UI does: every service, or the services given with `--service` (repeat the flag; the services of the cluster's distribution); Rancher rotates one node at a time and pauses changes to the cluster's machines until the last node is done; the command refuses a service the distribution does not have, refuses while another operation is in progress on the cluster and while the cluster is not ready, and waits until Rancher reports the rotation done - destructive; dry-run/apply --yes |
| `cluster rotate-encryption-keys <cluster>` | Rotate the secrets encryption key of a provisioned RKE2 or K3s cluster as the Rancher UI does: Rancher creates a new key and re-encrypts every Secret with it, restarting the Kubernetes server on each etcd and control plane node; the command refuses a cluster with no etcd snapshot and warns when the newest is a day old or more, refuses while another operation is in progress on the cluster and while the cluster is not ready, and waits until Rancher reports the rotation done - destructive; dry-run/apply --yes |

See also `create cluster` in [Create](#create) and `delete provisioning-cluster`
for lifecycle; `get provisioning-cluster` for reads.

## Nodes

| Command | Purpose |
|---|---|
| `node drain <node> --cluster <cluster>` | Ask Rancher to drain a node: Rancher cordons it and evicts its pods through the Eviction API; the preview lists the pods and what the drain does to each; waits until Rancher reports the drain done or failed (`--wait=false` returns once the server accepts the request) - destructive; dry-run/apply --yes |
| `node stop-drain <node> --cluster <cluster>` | Ask Rancher to stop a running drain of a node; the node stays cordoned and evicted pods are not put back; waits until Rancher reports the drain stopped - dry-run/apply |

Read nodes with `get node --cluster <cluster>` and the drain state with
`get management-node --cluster <cluster>`; see
[REFERENCE.md](REFERENCE.md#draining-a-node).

## Read & inspect

| Command | Purpose |
|---|---|
| `get cloud-credential [name...]` | List cloud credentials or show the named ones - secret values never shown |
| `get kubernetes-versions` | List available Kubernetes versions (RKE2/K3s), merged with the server's default and supported-range settings |
| `inspect cluster <name-or-id>` | Composite cluster read: identity, connectivity, provisioning, machine pools, members, machines, registration commands (node command and import command; gated behind `--registration`) |
| `inspect pod <name>` | Composite pod read: describe + recent logs |
| `inspect deployment <name>` | Composite deployment read |
| `inspect project <name-or-id> [--cluster]` | Composite project read: project, namespaces, members, resource quota, usage |
| `inspect user <id\|username\|principal>` | Composite user read: id and names, groups, role bindings at global, cluster and project level (bindings that exist only, never permissions), and tokens |
| `charts --cluster <c> [--repo <name>] [--all-versions] [--include-deprecated]` | List the charts of a cluster's ClusterRepos from the Helm repository index Rancher serves for each: one line per chart with its newest version that is not a prerelease, or every version in the order Rancher serves them with `--all-versions`; deprecated versions are left out unless `--include-deprecated`; disabled ClusterRepos are skipped, and one whose index cannot be read is named in a warning |
| `images` | Active-pod container images, grouped by image or owning workload, fleet-wide |
| `usage` | Resource usage composite (grouped by `--by`, filtered by scope flags) |

## Apps

| Command | Purpose |
|---|---|
| `app install <release> --cluster <c> --namespace <ns> --repo <name> --chart <name> [--version <v>] [--values <file>]` | Ask Rancher to install a chart from a ClusterRepo as a Helm release; Rancher fetches the chart and runs Helm in its own pod, and the CLI runs no `helm`. The preview comes from server reads (`previewSource: serverReads`) and carries no resourceVersion precondition; values come only from files or stdin and show as paths, never values, except the values the CLI adds and the registry host (for a chart that declares a registry path), which show the value sent; `--system-default-registry` and `--no-system-default-registry` set or leave out the registry values. Returns once Rancher accepts the request, with the operation to follow, or with `--wait` when Helm's run finishes; dry-run/apply. Details in [REFERENCE.md](REFERENCE.md#installing-upgrading-and-uninstalling-apps) |
| `app upgrade <release> --cluster <c> --namespace <ns> [--version <v>] [--values <file>] [--reset-values]` | Ask Rancher to upgrade, downgrade or change the values of an installed Helm release shown as an App, through the upgrade action of its ClusterRepo; Rancher runs Helm in its own pod, and there is no rollback. The preview comes from server reads (`previewSource: serverReads`) and carries no resourceVersion precondition; it lists the path of every value added, removed or changed, never the value (except the values the CLI adds and the registry host), and counts the release's values it sends unchanged; the release's values are read from the release Secret, which needs permission to get Secrets in the release's namespace, and `--reset-values` sends only your files. The chart is the release's chart; a request that changes nothing is refused. `--wait` returns when Helm's run finishes, with the revision and status - destructive; dry-run/apply --yes. Details in [REFERENCE.md](REFERENCE.md#installing-upgrading-and-uninstalling-apps) |
| `app uninstall <release> --cluster <c> --namespace <ns> [--keep-history]` | Ask Rancher to uninstall a Helm release shown as an App, which removes the release's resources; the preview comes from server reads, with no resourceVersion precondition; `--wait` waits for Helm's run to finish - destructive; dry-run/apply --yes |

## Extensions

| Command | Purpose |
|---|---|
| `extension add-repository <name>` | Add one of the two Rancher extension repositories as a ClusterRepo on the local cluster: `partner-extensions` on every server, `rancher-ui-plugins` on Rancher Prime. It sends the name, git URL and branch the Rancher UI's Extensions page sends, and nothing else; the command is refused with `CONFLICT` when a ClusterRepo already reads the same URL. Rancher downloads the repository from github.com after the command; dry-run/apply. Details in [REFERENCE.md](REFERENCE.md#extensions) |
| `extension list` | List the extensions the Rancher UI's Extensions page shows: what the ClusterRepos offer and what is installed, with the version each can be upgraded to and, in `-o json`, why a version is not compatible with the server (`--show all\|installed\|available`). Read-only. Details in [REFERENCE.md](REFERENCE.md#listing-extensions) |
| `extension install <chart> [--repo <name>] [--version <v>]` | Install a Rancher UI extension as the Rancher UI's Extensions page does: through the install action of the ClusterRepo that offers it, into the namespace `cattle-ui-plugin-system` with the chart's name as the release name. Only a version that passes the Rancher UI's checks is installed. The preview comes from server reads (`previewSource: serverReads`) and carries no resourceVersion precondition; `--wait` waits for Helm's run to finish; dry-run/apply. Details in [REFERENCE.md](REFERENCE.md#installing-an-extension) |
| `extension upgrade <chart> [--repo <name>] [--version <v>]` | Upgrade an installed Rancher UI extension as the Rancher UI's Extensions page does: through the upgrade action of the ClusterRepo the App came from, for the release with the chart's name in the namespace `cattle-ui-plugin-system`. Only a version that passes the Rancher UI's checks is accepted, and the version that is already installed is refused. The preview comes from server reads (`previewSource: serverReads`) and carries no resourceVersion precondition; `--wait` waits for Helm's run to finish - destructive; dry-run/apply --yes. Details in [REFERENCE.md](REFERENCE.md#upgrading-an-extension) |
| `extension uninstall <chart>` | Uninstall a Rancher UI extension as the Rancher UI's Extensions page does: through the uninstall action of the App with the chart's name in the namespace `cattle-ui-plugin-system`, with the empty request the Rancher UI sends. An extension loaded from a URL, which has a UIPlugin and no App, is refused: the Rancher UI uninstalls it. The preview comes from server reads (`previewSource: serverReads`) and carries no resourceVersion precondition; `--wait` waits for Helm's run to finish - destructive; dry-run/apply --yes. Details in [REFERENCE.md](REFERENCE.md#uninstalling-an-extension) |

## Access

| Command | Purpose |
|---|---|
| `access can <verb> [<resource>[/<name>]]` | Ask the cluster's authorizer whether you (or `--as` a subject) can perform a verb on a resource; exit 0 allowed, 12 denied, 13 unknown; a question about a namespaced resource with no namespace selector is asked cluster-wide and counts only RBAC grants made through a ClusterRoleBinding (apart from the system:masters group, which the apiserver allows before RBAC is consulted) |
| `access list` | List the rules you (or `--as` a subject) hold in a namespace as the authorizer reports them; exit 13 when any namespace is incomplete |
| `access who-can <verb> [<resource>[/<name>]]` | List the subjects the cluster's bindings name that the authorizer allows to perform a verb on a resource, one SubjectAccessReview each; denied rows, in the JSON as in the text, with `--show-denied`; rows are the cluster's own RBAC answer, apart from the fixed system:masters row, and to reach the cluster through Rancher a user also needs a Rancher binding; a question about a namespaced resource with no namespace selector is asked cluster-wide and counts only RBAC grants made through a ClusterRoleBinding (apart from the system:masters group, which the apiserver allows before RBAC is consulted), `--all-namespaces` asks each subject cluster-wide and in each namespace where a RoleBinding names it; exit 13 when a row has a request issue or is unknown because the authorizer returned an evaluation error |
| `access explain <verb> [<resource>[/<name>]]` | Explain the authorizer's decision for one subject, verb, and resource in one namespace: the binding and role the server's reason names, the rules covering the request, and the Rancher chain behind the binding (ClusterRoleTemplateBinding or ProjectRoleTemplateBinding, GlobalRoleBinding and GlobalRole, RoleTemplate inheritance); on deny, the bindings naming the subject or its groups; exit 0 allowed, 12 denied, 13 unknown, never changed by a partial chain; a question about a namespaced resource with no namespace is asked cluster-wide and counts only RBAC grants made through a ClusterRoleBinding (apart from the system:masters group, which the apiserver allows before RBAC is consulted) |
| `access clusters` | List the clusters Rancher lets you (or `--as` a user) into, as its proxy answers per cluster, beside the management bindings that grant it; exit 13 when any cluster is unknown |
| `access projects [--cluster]` | List the projects you (or `--as` a user) can see into, grouped by cluster: the authorizer's answer to getting each namespace of the project, summarized per project (all, partial, none, unknown), beside the ProjectRoleTemplateBindings that make the subject a member and the cluster or global bindings that reach it without membership; exit 13 when any cluster, project or namespace is unknown |

## Logs & support

| Command | Purpose |
|---|---|
| `logs <target>` | Verified-location logs of Rancher components for `server`/`agent`/`fleet-agent`/`kube-api-auth`/`webhook`/`api-extension` |
| `support-bundle` | Pack what Rancher's Kubernetes API can reach (logs, cluster/node state, events, settings/features/schema) into one tar.gz for support |

## kubectl integration

| Command | Purpose |
|---|---|
| `token` | Legacy exec-credential shim for Rancher-generated kubeconfigs (deprecated; new kubeconfigs use `auth get-token`) |
| `kubeconfig` | Emit a LOCAL exec-credential kubeconfig for a cluster (no embedded secret), with the direct endpoint contexts when the cluster has the Authorized Cluster Endpoint; the `exec` block records its config directory and, with `--user-id`, the owner its login records, and `--exec-command` names the binary kubectl runs - see `create kubeconfig` for the server-created, embedded alternative |

## Telemetry

| Command | Purpose |
|---|---|
| `telemetry status` | Show whether usage recording is on, what decided it (the `RANCHER_CLI_TELEMETRY` variable, the `telemetry` key of `config.yaml`, or the default), the counts of recorded and dropped events, the contract version and the config directory id; whether this build sends the events that later recorded runs store (a release build sends none, and a development build sends only with an upload endpoint and recording on; a release build prints `sending: none - this build sends no event; recorded events stay on this machine`, a development build with no endpoint prints `sending: none - no upload endpoint is set; recorded events stay on this machine`, and `-o json` has `sendsEvents`); in a development build with `RANCHER_CLI_EXPERIMENT` set, also the active experiments and the upload endpoint; a development build sends the stored events of finished hours to that endpoint at most once an hour, after a recorded run, never from the kubectl exec plugin, and with an endpoint status shows the last attempt, the next attempt, the events waiting and the events of the current hour; creates nothing and works while recording is off |
| `telemetry on` | Set the `telemetry` key to `true`; creates the config directory when it is missing and deletes nothing |
| `telemetry off` | Set the `telemetry` key to `false`, then delete the recorded events, the server facts, the config directory id and the upload state (the upload lock and the state file in `telemetry/upload`); creates the config directory when it is missing |
| `telemetry reset` | Delete the recorded events, the server facts, the config directory id and the upload state (the upload lock and the state file in `telemetry/upload`); keeps the `telemetry` key |
| `telemetry show` | List the recorded events, oldest hour first; the order inside one hour is not recorded; the HOUR column is the hour in UTC, the only time an event stores; `-o json` carries every stored field of each event; in a development build with the `telemetryupload` experiment, a sent event is listed until the file that holds it is deleted |
| `telemetry upload` | Send the stored events of finished hours and of the current hour to the `telemetryupload` experiment endpoint now, without waiting for the hourly limit; development builds only, at most 30 seconds, never from the kubectl exec plugin; exits 0 whatever the endpoint answered; `sent` counts every event in a request the endpoint answered with a 2xx, including the ones it refused |

## Discovery & tooling

| Command | Purpose |
|---|---|
| `schema [command\|kind\|group]` | Schema manifest: bare = grouped table of contents; `<command>`/`<kind>`/`<group>` = one card; filter flags search all commands; `--common` = error codes, global flags, environment variables, telemetry, experiments and the shells that completion supports |
| `completion <bash\|zsh\|fish\|pwsh>` | Print a shell completion script; `-o` is ignored, output is always the raw script |
| `skill install` | Install the rancher-cli agent skill into coding-agent harnesses (a target that already holds the same files is left untouched and reported `unchanged`); the command stops with an error when the skill directory is a symbolic link or a Windows directory link (NTFS junction), and with --scope project also when an entry between the working directory and the skill directory is a symbolic link, a Windows directory link (NTFS junction) or anything else that is not a directory; --force does not prevent this error |
| `skill uninstall` | Remove the agent skills that rancher-cli installed (a skill directory that rancher-cli did not install is never removed: the command stops with an error and changes no target); a `skills` directory it leaves empty is removed too; the command stops with an error when the skill directory is a symbolic link or a Windows directory link (NTFS junction), and with --scope project also when an entry between the working directory and the skill directory is a symbolic link, a Windows directory link (NTFS junction) or anything else that is not a directory |
| `skill status` | Report, for each harness, the installed skill version and whether its files are unchanged; exits 7 when a selected target is not in the expected state (another version, changed files, content rancher-cli did not install, or missing under --require-installed); the command stops with an error when the skill directory is a symbolic link or a Windows directory link (NTFS junction), and with --scope project also when an entry between the working directory and the skill directory is a symbolic link, a Windows directory link (NTFS junction) or anything else that is not a directory; that error exits 1, not 7 |
<!-- /conformance:commands-table -->

Nouns accept singular, plural, and short aliases (`get pod` = `get pods` =
`get po`). Addressing a namespaced kind by name needs `--cluster`
(management) or `--namespace`/`-n` (downstream); bare lists may omit them.
Every generated `get <kind>` list takes `--selector` (`-l`), a Kubernetes
label selector applied by the server (`get pods --selector app=web,tier!=cache`);
it cannot be combined with a name.

Every `get <kind>`, and `get cloud-credential`, takes one or more names of
that kind: `get namespace team-a ci --cluster <cluster>` returns a list of
the two namespaces, in the order typed. When a name is not found, the command
fails with `NOT_FOUND` and prints no object. `patch` and `delete` take one
name.

`get`, `patch` and `delete` of a `user`, `project`, `roletemplate`,
`globalrole`, `nodedriver`, `authconfig` or `management-node` take the object's
id, not its username, display name or node name. A `NOT_FOUND` says which id the
object has only when the typed text is exactly the username, display name or
node name of one object.

Per-kind verb rules and kind notes:
[REFERENCE.md](REFERENCE.md#kinds--verbs). Composite commands:
[REFERENCE.md](REFERENCE.md#composite-commands). Project scoping:
[REFERENCE.md](REFERENCE.md#project-scope---project).

<!-- conformance:surface-counts -->
Generated per kind from the 74-kind table: `get <kind>` (74), `patch <kind>`
(74), `delete <kind>` (44 - 43 deletable kinds, including the Rancher role binding
kinds, `token`, `kubeconfig`, `management-token`, `user`, and `oidcclient`, plus a `provisioning-cluster` override) -
192 generated commands, 284 total together with the fixed commands above. The authoritative, always-current list is
`rancher schema --all -o json`.
<!-- /conformance:surface-counts -->
