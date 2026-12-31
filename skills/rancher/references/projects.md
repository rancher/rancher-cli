# Projects and their namespaces

`create project --cluster <c> --display-name <name>` lets Rancher generate the id (`p-xxxxx`); read it from `data.metadata.name` of the `--apply` result before `get`, `patch` or `delete project`.

- `delete project <id> --cluster <c>` lists the project's namespaces in the
  dry-run Effect and in the result: `data.objects`, one item per namespace with
  `kind`, `name`, `outcome` (and `code`, `message` for a failure). Rancher
  deletes the namespaces with the `field.cattle.io/creatorId` annotation
  (`rancher deletes`) and keeps the rest (`rancher keeps`); relay the lists and
  the warnings before applying. To delete namespaces too, give
  `--delete-namespace <name>` once per namespace, and list every namespace that
  the command deletes. Take the list from the plain `--dry-run -o json`, the one
  without `--delete-namespace`. The list is every item whose outcome is `rancher
  deletes` or `rancher keeps`, except `default`, `kube-system` and
  `kube-public`. On the local cluster, leave out `local` and `fleet-local` too.
  Items `being deleted` may be added. An `unknown` item means that every run
  with the flag is refused: you cannot read that namespace in full. A list that
  differs is refused with `CONFLICT` before any write. Read
  `data.error.details.notGiven` and `givenNotDeleted`. Then run the `hint`, the
  `--dry-run` with the namespaces of the project then. The command deletes the
  namespaces one at a time and waits until each is gone. A namespace that it
  deleted and saw gone is `deleted` in `data.objects`; one that was already
  being deleted stays `being deleted`. Before the project delete it reads the
  namespaces again. It stops, keeping the project, if it finds one that is not
  being deleted. The error is `CONFLICT`. It does not stop for one that it
  deleted or waited for, or one that Kubernetes or Rancher never deletes. A
  failure, or a namespace not gone within `--timeout`, stops the run, and the
  project is not deleted. The error carries every item in
  `data.error.details.objects` (the project `not attempted`) and
  `data.error.details.recovery`, `rancher get project`. Follow the message and
  the `hint`. For `AUTH` and `TLS_TRUST` the `hint` is their own: `rancher auth
  login`, or the read of the project. For `TLS_TRUST` the message says how to
  trust the certificate. Their message also says that, once that is fixed, the
  plain `--dry-run` lists the namespaces that remain. `delete project` also
  waits for the project's backing namespace when you can read it, with or
  without `--delete-namespace`.

- `project remove-namespace <ns>` also accepts a namespace with the project
  label and no project annotation, and makes sure its project label is
  removed.

- `project move-namespace <ns> --project <target> --cluster <c>` moves a
  namespace from its project to the target in one write; `project add-namespace`
  refuses a namespace in another project and hints this command's `--dry-run`,
  except a Fleet namespace, which gets no hint. Relay the preview warnings
  before applying: Rancher then replaces the role bindings of the old project's
  members and the copies of the old project's project-scoped secrets with the
  target project's, and can create, change or delete the namespace's
  ResourceQuota and create or change its LimitRange. A namespace in no project
  is added; one already in the target is not changed (exit 0). The command
  refuses a Fleet namespace (`fleet-local`, `fleet-default`,
  `cattle-fleet-clusters-system`, or a namespace with the label
  `fleet.cattle.io/managed` set to `"true"`).

- `project add-namespace` refuses a Fleet namespace as the move does, also when
  the namespace is in another project or already in the target project, and
  `create namespace --project` refuses the names `fleet-local`, `fleet-default`
  and `cattle-fleet-clusters-system`.

- `patch namespace` and `create resource -f` submit the
  `field.cattle.io/projectId` label and annotation as given. They do not refuse
  a Fleet namespace, as `project add-namespace` and `project move-namespace` do.
  `patch namespace` can move a namespace from one project to another, which
  `project add-namespace` refuses. When the write changes either field of a
  Fleet namespace, the preview shows a warning. For a patch, the command decides
  from the namespace as the patch would leave it. For `create resource -f`, it
  decides from the manifest. Tell the user about that warning before you apply.

- `project add-namespace` gives the same ResourceQuota and LimitRange preview
  warning as `project move-namespace`, and `create namespace --project` a
  shorter one about what Rancher creates, when the target project sets a
  resource quota or default container resource limits, or the namespace has its
  own annotation for either: relay it before applying.

`create project` and `create resource -f` with a Project manifest give a
`creatorId annotation not set` warning when the CLI could not get your user
ID from the SelfUser request. The project is still created, without the
annotation, and Rancher then adds no owner binding for you on it: you may not
be able to see or manage the project afterwards. The warning shows on the
dry-run: log in again, or check that the account may create
`selfusers.ext.cattle.io`, and re-run the dry-run before `--apply`. A project
already created keeps no owner binding: a cluster owner or an administrator
grants the role. A Project manifest that sets `field.cattle.io/creatorId` to
another user is refused, and so is one that sets it when the SelfUser request
fails.

- **Project scope (`--project`):** `--project <id-or-name>` names a project on
  the cluster `--cluster` names; pass both. Only the commands whose `rancher
  schema` entry lists a `project` flag take it (generated `get`/`delete`/`patch`
  of Downstream namespaced kinds, namespaces and `projectroletemplatebinding`,
  `create resource|namespace|secret`, `project add-namespace|move-namespace`, `grant`, `revoke`,
  `usage`, `access can|list|who-can`); every other command refuses it with
  `VALIDATION` before any request. A list filters to the project's namespaces, a
  named op or mutation must be in one. A `projectroletemplatebinding` is the
  exception: it is in the project's backing namespace on the local cluster (the
  project's `status.backingNamespace`, or the project id when that is empty).
  `get|patch|delete projectroletemplatebinding --project <p> --cluster <c>`
  reads that namespace from the project. A `--namespace` typed together with
  `--project` and `--cluster` must be that backing namespace. `--cluster`
  without `--project` is refused with `VALIDATION`.
  `get namespaces --project <p>` is the membership listing: the server narrows
  the list by the project label and the CLI keeps the namespaces whose
  `field.cattle.io/projectId` annotation (`<cluster>:<project>`) names the
  project. An id wins over another project's display name, with a warning in
  `warnings`; duplicate display names are `AMBIGUOUS_SELECTION` - pass the id.
  Without `--cluster` the refusal names the clusters the project is on.
