# kubeconfigs and the kubectl exec plugin

The kubeconfig uses an exec-credential plugin that calls `rancher auth
get-token` - the `rancher` binary must stay on PATH for kubectl to
authenticate, or pass `--exec-command <path>` for one that is not. The
`exec` block records the config directory (absolute) and `RANCHER_CLI_CREDENTIAL_STORE`
(empty when the directory declares its store), so kubectl authenticates through
the directory the file was written from, whatever its own environment names;
the file works for this user on this machine only, and moving the directory
means writing its kubeconfigs again. Every command the plugin and `rancher
kubeconfig` print as a remedy that reads a config directory names that
directory with `--config` (`rancher schema` reads none). When the cluster has the Authorized Cluster Endpoint
enabled, the file also carries direct contexts (`<profile>-fqdn`, or one
`<profile>-<node>` per control-plane node) and makes one current; the proxy
context `<profile>` is always present, so `--context <profile>` is the
fallback when the direct endpoint is unreachable from where you run.
The exec block's `--name <profile>-<cluster>` picks the profile or kubectl
login (a login the kubectl exec plugin keeps for itself, under `pluginLogins`) whose login is used; profiles and kubectl logins for one URL as
different users stay apart. A login stored
with `rancher auth login` answers the plugin only when the exec block names it,
with `--name` for its profile or `--user-id` for its user. A kubeconfig that
names neither (Rancher's default `rancher token` form, or a hand-written one)
reads no stored login, whatever the default profile is: with token reuse on and
one kubectl login for the URL it uses that kubectl login, whatever its user; with
token reuse on and none it signs in and saves one; otherwise it signs in and
keeps only the cluster token - with several kubectl logins and a
terminal, at every kubectl call. To use a stored login,
add `--name <profile>-<cluster>` to the exec block (changes nothing else), or
regenerate the kubeconfig with
`rancher --profile <name> kubeconfig --cluster <id>` (`--profile` picks the
profile for that one run and changes nothing for other processes). The plugin
never takes the server from a profile or kubectl login: `--server` or
`RANCHER_CLI_URL` is required (`VALIDATION`).
The `exec` block also carries `--user-id <id>` with the user the profile
records: the plugin then hands kubectl only that user's tokens. `rancher
kubeconfig` refuses (`VALIDATION`) a profile that records no user, and the
message gives the login that records one. A run with no profile (only
`RANCHER_CLI_URL` and `RANCHER_CLI_TOKEN`, or a `RANCHER_CLI_URL` other than
the server of the profile the run would use) names the user the server reports
for the token; a failed read writes nothing. Rancher writes
the form `auth get-token --server <url> [--cluster <id>] --user-id <id>
[--auth-provider <auth config>]` with no `--name`; `--cluster` may be left out
for a token for Rancher itself. With `--auth-provider` beside `--user-id` the
value must be an auth config's exact name (`VALIDATION` for a provider type,
`NOT_FOUND` before any prompt for a sign-in when none is named so), the plugin
reads the profiles and kubectl logins that record that auth config first and
then the ones that record none, never one that records another, and hands
kubectl only tokens made through it: a profile or kubectl login whose login
was made through another is refused before
any request (`AUTH`) when its `--name` identifies it, and a token created
through another auth config, or one whose response names none, is revoked
(`AUTH`). The first token created from a profile or kubectl login that recorded none records the
auth config; `rancher kubeconfig` writes `--auth-provider` when the profile
records one (for a run with no profile, when the stored login the exec plugin
will use records that user and an auth config).
With no `--name` (or one that identifies no profile or kubectl login) the
plugin reads the profiles and kubectl logins for the URL that record that
user - profiles first, then by name, the kubectl logins only with token
reuse on - and the first with a login answers; with a `--name` whose profile
or kubectl login has no login, only a kubectl login that records its user
answers, else the call signs in as that user (another user is refused,
`AUTH`); a profile or kubectl login that records no owner or another user is
never read. It refuses (`AUTH`) the profile or kubectl login its `--name`
identifies when that login records another user, revokes a created
token whose owner is not the user (`AUTH`; `GENERIC` when the response
names none), fails closed on a Rancher without `ext.cattle.io`
(`CAPABILITY_UNSUPPORTED`), and after an interactive sign-in checks the
user from the sign-in's token create, with one `SelfSubjectReview` only when it
names no owner. When the exec plugin's sign-in creates a kubectl login (only with token
reuse on), it writes `exec-login-<host>-<user id>` (`-<auth config>` after it with an auth
config), never over a kubectl login of another user or auth config. The
refusal of a profile or kubectl login whose login records another user or
auth config names a login of the profile with `--token-stdin` (a sign-in
through the auth config with `auth login <name> --auth-provider <auth
config>` too, for another auth config), or, for a kubectl login, its removal
with `auth delete-profile`. Without a terminal the error
prints what failed on its first line, then one remedy to a line: to run kubectl once in a terminal and sign in (for an exec block with
neither `--name` nor `--user-id`, to add one of them), then a token of that
user, made through the call's auth config, piped to `auth login`, then, when
the config directory has a profile at the server, `rancher kubeconfig`. With no `--name` no remedy names `--config`. No refusal names `create kubeconfig`: for a kubeconfig that
carries no token, a person with a working profile can run
`rancher --profile <name> create kubeconfig`. `--name` values starting with `user-id:` are
reserved.
Cached credentials: `rancher auth list-tokens` (a TOKEN column names each
record's token; STATE says `not in use`, and JSON `inUse` is false with
`reason` and `message`, for a record the exec plugin no longer serves to
kubectl in this config directory; the next kubectl call that meets it moves
it to `tokens-not-in-use.yaml`, where it stays while its token may still
work; the exec plugin's stderr notice gives the key `rancher auth delete-token`
takes) / `rancher auth delete-token` (deletes the cache records,
then revokes the cluster tokens the plugin created and recorded; one that
could not be revoked stays valid until `rancher delete token <name>`, or
expiry; the plugin's default interactive sign-in (`--cluster` or `--user-id`,
token reuse off) creates an ext token its user can delete; on a server without ext
tokens its cluster token is a cluster-scoped v3 token the CLI cannot delete,
an administrator can: `rancher delete management-token <name> --apply --yes
--allow-deprecated`; a sign-in token that cannot be deleted (forced single
logout) is reported in a warning). An unscoped v3
cache token and a v3 login are deleted through Rancher's logout endpoint with
the token itself.
`rancher auth logout`, `auth logout --all` and `auth delete-profile` revoke
the tokens the CLI created and recorded the same way. `auth logout <name>`
and `auth delete-profile <name>` leave the cluster tokens kubectl got by signing
in on its own, which belong to no profile or kubectl login, and list their keys in
`leftCache`, with the `rancher auth delete-token` command for each. Their data carries
`revoked` and `notRevoked`; the exit code is 0 whenever the local deletes
succeed. Read `notRevoked`: a token with reason `unknown` may already be
gone, because the result of its delete is unknown. A
Ctrl-C or termination signal that stops
the local delete, or leaves a token unreached, ends the command with
`INTERRUPTED` (exit 130) and both lists in the error's details
(`auth delete-profile` keeps the profile or kubectl login; run it again to
remove it); a
signal after the local delete that leaves no token unreached does not stop
it. A failed login-token delete fails the command with both lists in the
details, even when the login token was already gone from the store the CLI
reads (it is then revoked like any deleted login): another backend may
still hold a copy, so fix the step the error names and run the command
again. Each entry has a `reason` and a `retry`:
`nextLogin` needs nothing beyond the next login of the profile or kubectl
login its `entry` names (`rancher auth login <name>` for a profile, or the
exec plugin's sign-in for a kubectl login); `manual` means run
its `recovery`, logging in as the user in `loginAs` when it is present (or the
reason's remedy, as `unproven` says: find the token with `rancher get tokens`);
`none` is a pasted token, nothing to do. An
entry with `code` `TLS_TRUST` failed because the server's certificate did not
verify: read its `error` for the fix - a CA to save, a server URL to correct,
or a certificate only the server's administrator can fix (`certificate` holds
the certificate's facts) - then follow `retry`. Revokes
run under config or environment read-only mode too.

- **`kubeconfig` vs. `create kubeconfig`:** `kubeconfig` renders a LOCAL
  exec-credential kubeconfig (no embedded secret) - the interactive default.
  A run with no profile first
  reads the token's Rancher user from the server (one request), which the
  file names with `--user-id`; a token whose user cannot read itself is
  refused (`RBAC`, exit `6`) and nothing is written. `create kubeconfig` generates a
  SERVER-SIDE, embedded, revocable kubeconfig via the ext Kubeconfig store -
  for handing the kubeconfig to CI or another party where an exec plugin
  isn't usable. Every ext.cattle.io operation here is also plain Kubernetes
  API - `kubectl get/create tokens.ext.cattle.io` and
  `kubeconfigs.ext.cattle.io` work too - the CLI adds the auth bootstrap, the
  ms-vs-seconds TTL conversion, and shown-once handling on top.
  On Rancher before 2.15, `create kubeconfig` refuses with
  `CAPABILITY_UNSUPPORTED` (exit `11`) when the token it sends is one the CLI
  created for a login or an ext token in `RANCHER_CLI_TOKEN`; use an API
  token (`rancher auth login <name> --token-stdin`, or `RANCHER_CLI_TOKEN`);
  the error has no `hint`, and its message names the login command only when
  the stored login is a profile's (`auth login` does not accept the name of
  a kubectl login).
