# Errors in detail

- `retryable: true` (timeouts, a 429, a 502/503/504, another 5xx whose body is
  not a Kubernetes Status, a 409 on an update or delete that sent a
  resourceVersion (except the two cases named below), the two CONFLICTs from a
  check in the CLI named below, a temporary 403 from Kubernetes admission (see
  the next bullet), and a 500 the API server returns for a failed admission
  webhook call that did not reach the webhook or came back with a 503 that is
  not a Kubernetes Status)
  → retry is reasonable; otherwise do not repeat the identical call. A failed
  admission webhook call did not reach the webhook when the connection was
  refused, there was no route to host, the host name did not resolve,
  connecting to the webhook's address timed out, or the webhook's service had
  no endpoints. A webhook call that timed out in any other way, or came back
  with a 504, is not retryable. A 409 on
  an update or delete that sent a resourceVersion is `CONFLICT` with the message
  "the resource changed on the server since it was last read; retry the
  command". An update here is a command that changes an existing object, such as
  `rancher patch`. An admission webhook's 409 on such a write (its message
  starts `admission webhook "<name>" denied the request:` or is `admission
  webhook "<name>" denied the request without explanation`) is `CONFLICT` with the
  webhook's message and is not retryable: running the command again gets the
  same denial. A 409 on such a write whose message says the uid sent with the
  request is different from the object's (the message has
  `UID in precondition`, `the UID in the precondition` or `uid mismatch`) is
  `CONFLICT` with the server's message and is not retryable: running the
  command again fails the same way. For a `patch` that changes
  `metadata.uid`, remove that change. If the object was deleted and created
  again after the command read it, try again to read the new object. A 409 on
  any other request is `CONFLICT` and is not retryable. Its message is the
  server's message. The one
  exception is a create whose response body is not a Kubernetes Status: its
  message ends with "the server reported a conflict". Two CONFLICTs come from a
  check in the CLI, not from a 409, and are retryable: `app install` or
  `app uninstall` with `--apply` finds that what the dry-run preview read has
  changed (the message ends "run the command again to see a new preview"), and
  the exec plugin finds that `config.yaml` changed during a call and `--name`
  now identifies another profile or kubectl login (a login the kubectl exec plugin keeps for itself, under `pluginLogins`), or none (the message starts "config.yaml changed
  while this call was running"). Any other CONFLICT from a check in the CLI
  carries its own `retryable`. A timeout, a 502 or a 504 on a write whose
  request was sent is not retryable, nor is a 500 or a 503 whose body is not a
  Kubernetes Status: see `outcomeUnknown` below.

- `outcomeUnknown: true` means a write's request was sent and the CLI does not
  know whether the server applied it (the connection was lost, the request
  timed out or was stopped, or the server responded with 502 or 504, or with
  500 or 503 and a body that is not a Kubernetes Status). The change may be on
  the server. Do not run the command again yet: run the `hint`, a `rancher get`
  command that reads the object (or lists the objects of its kind when the
  create sent no name). `auth login`, `auth get-token` and `token` are the
  exception: each keeps the code and `hint` of its failure; the `hint`, when
  there is one, is the next step (for `auth login`, to log in again), not a
  read. The message and `details.recovery` of `auth get-token` and `token`
  say to run kubectl again, and the `details.recovery` of all three says how
  to revoke a leftover token. A new sign-in creates another token and changes
  nothing else. For every other write: if the object shows the change, do not
  repeat it; if it does not, run the command
  again. For a delete, an object that is gone, or
  that has a `metadata.deletionTimestamp`, means the delete was applied. For a
  create that sent no name, look in the list for the object this command
  created. With no `hint`, the CLI cannot read the object back: check whether
  the change is on the server with a command of your own, or tell the user; a
  delete of an object you cannot get says to ask a user who can get it. `create
  user` keeps the field on an error after the user was created. `revoke` and
  `delete project` set it when the delete that stopped them has an unknown
  result: `revoke` lists that binding in `details.failed` with `outcomeUnknown:
  true`, not in `details.deleted` (`details.objects` lists every binding with
  its `role`, `""` for a binding that has none, and this one with the outcome
  `unknown`), and its `hint` lists the bindings. `delete project
  --delete-namespace` lists the object as `unknown` in `details.objects`. Read
  those objects. After a `revoke`, run the same command again for the bindings
  that remain. After a `delete project`, list the namespaces that remain with
  the plain `--dry-run` (the one without `--delete-namespace`), then preview the
  delete for them. After a lost response of `create token` or `create
  kubeconfig`, the value of a token or kubeconfig the request created was never
  shown and cannot be read later: the message names the `get --selector` list,
  on the `cli.rancher.io/request-id` label the request sent, that finds exactly
  that object; it is also the `hint`. After a lost response of `create
  oidc-client`, `oidc-client add-secret` or `oidc-client rotate-secret`, a
  client secret may exist whose value was never shown: rotate it as the message
  says. `app install`, `app upgrade`, `app uninstall`, `extension install`,
  `extension upgrade`, `extension uninstall`, `node drain`, `node stop-drain`
  and the cloud credential writes set the field too; for them a 500 is an
  unknown result, except a 500 that refuses the pod Rancher runs Helm in (`app`
  and `extension`) and a 500 from the Harvester kubeconfig check of a cloud
  credential, which wrote nothing.

- A temporary 403 from Kubernetes admission (the server could not check the
  request yet) is `GENERIC` and retryable. The message is the Status message,
  followed by " - retry later". The five are: the server is not ready to handle
  the request, LimitRanger failed to enforce limit ranges, the ResourceQuota
  status is unknown, ResourceQuota cannot get the previous usage because the
  previous version of the object was not found, and the ServiceAccount
  admission plugin could not look up the pod's ServiceAccount because of a
  timeout, a refused or reset connection, or an API server that was unavailable
  or overloaded. A ServiceAccount lookup that client-go refuses because the
  namespace or name has a slash or a percent sign, or is `.` or `..`, is
  `VALIDATION`, as is a ServiceAccount that does not exist; a lookup that fails
  for any other reason is `RBAC`.

- `TLS_TRUST` (exit `10`) means the server's certificate failed
  verification: act on the remedy the message names (a different CA, the
  server URL, or the server's administrator), or tell the user; never retry the
  same call. It is not retryable.

- `NO_DEFAULT_PROFILE` (exit `2`): the directory has profiles and no default and
  the run named none; pass `--profile <name>` or set `RANCHER_CLI_PROFILE` to
  a name from the profiles in the message. Run `auth set-default-profile` or
  `auth login --default` only when the user asks for a default.

- `HELPER_CANNOT_STORE` (exit `2`): `auth login` signed in, the directory's
  credential helper cannot store a credential, nothing was stored and the
  token the login created was revoked. Do not retry the same login; tell the
  user to run the `auth login <name> --url <url> --from-helper` command the
  message gives, which records the user of the credential the helper has.

- `HELPER_HAS_NO_CREDENTIAL` (exit `2`): `auth login --from-helper` found no
  credential in the credential helper for that profile and server; nothing was
  stored or recorded. The helper must have one, or create one, first: tell the user,
  never retry.

- `CONFIG_VERSION` (exit `15`): a file of the config directory was written by
  another release of the CLI; `details` names the file (`file`), the version
  number it has (`foundVersion`, null for none) and the version number this
  release writes (`expectedVersion`). A file from an earlier release: follow
  the steps in the message. A file from a newer release: run the newer
  release that wrote it. Never edit the file, and never remove the config
  directory because a newer release wrote the file.

- `CREDENTIAL_STORE_UNAVAILABLE` (exit `14`, retryable) means the keychain
  or credential helper this directory uses cannot be read or written right
  now: a locked keychain, a cancelled keychain prompt, no D-Bus session bus
  on Linux (rancher-cli does not start one), a helper that is missing or
  failing. The message gives the store, the cause and the remedy (on macOS:
  unlock the keychain with `security unlock-keychain`, or approve the
  prompt), and the name the credential is stored under when one credential
  failed. That remedy needs the
  person at the keyboard: tell the user, and run the command again only
  after they have acted. It is never a reason to try another profile,
  store or `--config`.
- A `NOT_FOUND` list that was cut (`candidatesTotal` is present): `candidates`
  has the first 10 for a project, cluster, cloud credential or pod (the entries
  that contain what was typed first, each part by id), and the first 10 that
  contain what was typed (or the first 10 of all when none does) for a user or
  role, and `candidatesTotal` is the size of the full list. A `--project` typed
  without `--cluster` is a `VALIDATION` error that lists the first 10 clusters
  that have the project, by id; when it tells you which clusters to pass, its
  `hint` lists every cluster you can read, not only those that have the
  project (when several projects on one cluster have that display name, it
  lists the projects on that cluster). When the error has a `hint`, run it to
  see the full list (for example `rancher access projects --cluster <id>`); a
  pod has no `hint`; ask the user for a closer name.
- `get`, `patch` and `delete` of a `user`, `project`, `roletemplate`,
  `globalrole`, `nodedriver`, `authconfig` or `management-node` take the
  object's id (the argument is `id` in the schema), not its username, display
  name or node name. When one object has the username, display name or node name
  you typed, the `NOT_FOUND` says which id it is in `data.error.message`, has
  the object in `data.error.candidates` and hints `rancher get <kind> '<id>'`. A
  project or a management node also needs `--cluster`. Take the id from the
  candidates or the hint and run the verb again. When several objects have that
  text, the code stays `NOT_FOUND` (exit 4) and `data.error.candidates` has
  every one of them, with no `candidatesTotal`. A project member who types a
  display name gets `RBAC` (exit 6) instead, with the same message and
  candidates (the id on one match, the ids on several).
