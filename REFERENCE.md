# Operational reference

Part of the [Rancher CLI docs](README.md) · [command reference](COMMANDS.md)

This reference expands [README.md](README.md) with the full operational detail.

- [Platforms & credential stores](#platforms--credential-stores)
- [Profiles](#profiles)
- [Environment variables](#environment-variables)
- [Install internals](#install-internals)
- [Shell completion](#shell-completion)
- [Cluster scope (--cluster)](#cluster-scope---cluster)
- [Project scope (--project)](#project-scope---project)
- [Kinds & verbs](#kinds--verbs)
- [Cluster provisioning](#cluster-provisioning)
- [Upgrading a cluster's Kubernetes version](#upgrading-a-clusters-kubernetes-version)
- [Day-2 operations on imported clusters](#day-2-operations-on-imported-clusters)
- [k3k clusters](#k3k-clusters)
- [Virtual clusters](#virtual-clusters)
- [Installing, upgrading and uninstalling apps](#installing-upgrading-and-uninstalling-apps)
- [Extensions](#extensions)
- [Draining a node](#draining-a-node)
- [Composite commands](#composite-commands)
- [Access management](#access-management)
- [Diagnostics & support](#diagnostics--support)
- [Output formats](#output-formats)
- [Color](#color)
- [Error codes](#error-codes)
- [Machine hints](#machine-hints)
- [Read-only mode](#read-only-mode)
- [Supported server version](#supported-server-version)
- [When login fails after a token was created](#when-login-fails-after-a-token-was-created)
- [Revoking the CLI's tokens](#revoking-the-clis-tokens)
- [Auth configs (`--auth-provider`)](#auth-configs---auth-provider)
- [kubectl integration](#kubectl-integration)
- [Token reuse for kubectl (opt-in)](#token-reuse-for-kubectl-opt-in)
- [Usage recording](#usage-recording)
- [Experiments](#experiments)
- [TLS & proxy](#tls--proxy)
- [What the CLI sends to the server](#what-the-cli-sends-to-the-server)

## Platforms & credential stores

macOS, Linux, and Windows (CGO-free static binary; the Linux build runs on
any distro including musl/distroless).

| | Config dir (default) | Credential store (default) | File fallback |
|---|---|---|---|
| macOS | `~/.config/rancher` | Keychain | `0600` file |
| Linux | `~/.config/rancher` | Secret Service (needs a D-Bus session bus; without one, a first login uses the file store) | `0600` file |
| Windows | `%APPDATA%\rancher` | Credential Manager | owner-only-ACL file |

The CLI creates a missing config directory readable by your account only:
mode `0700` on Linux and macOS, and on Windows an access list that grants
only your account, which files and folders created in it inherit. A
directory that already exists keeps its permissions. Data files are
owner-only on every system.

The commands that save a login, a cached credential or a setting create a
missing config directory: `auth login`, the kubectl exec plugin after a
sign-in, `config set-completion`, `config set-token-reuse`, `telemetry on` and
`telemetry off`. `auth logout`, `auth delete-profile`, `auth delete-token` and
`auth set-default-profile` only remove or change what the config directory
has: when it does not exist they fail with `NOT_FOUND` (exit 4), show the
directory in the message and create nothing. Check `--config`,
`RANCHER_CLI_CONFIG_DIR` and `XDG_CONFIG_HOME` when this happens.

A command that writes `config.yaml` keeps the top-level keys of the file that
this version does not know, with their values, so a setting that a later version
adds survives a write by this one. A key this version knows is written in its
own spelling: `TokenReuse: true` is written as `tokenReuse: true`, and
`tokenReuse` and `readOnly` are not written when they are off. These are also
not kept: comments, a key inside a profile or a kubectl login that this version
does not know, a top-level key that is not a string (`1`, `true`, `1.5`), a
top-level key given twice (also when the two differ only in capital letters), a
merge key (`<<` without quotes) at the top level of the file, with the keys it
merges, and a top-level key that is named `"<<"` in quotes or has a mapping key
named `"<<"` in quotes anywhere in its value. A write changes how some values
are written: an alias is written as its value, a merge key (`<<` without quotes)
in a value as the keys it merges, a timestamp (a value or a mapping key) as a
quoted RFC 3339 string, an integer mapping key as text (`{1: x}` as `{"1": x}`),
and a number in its plain form (`1.0` as `1`, `0x1F` as `31`, `-0.0` as `0`). A
key is also not kept when its value holds an integer that does not fit in 64
bits or a `!!binary` value. A key is also not kept when its value has a mapping
with a key that is a boolean or a float (`1.5`, `1.0`, `1e3`), a key given
twice, or two keys that are the same text once written (`1` and `"1"`).
v0.1.0-beta.2 keeps no key that it does not know: its write replaces
`config.yaml` with the earlier format, and this version then refuses the file
with `CONFIG_VERSION`. `config edit` writes the edited text as it is.

Precedence above the default everywhere: `--config` flag (`-c`) >
`RANCHER_CLI_CONFIG_DIR` > `$XDG_CONFIG_HOME/rancher`.

The credential backend belongs to the directory, not to the process. The
first login records the store it used in `config.yaml`'s `credentialStore`
field, and from then on that is the only store any process on the
directory reads. `RANCHER_CLI_CREDENTIAL_STORE` still chooses the store
for a directory that has not declared one - a fresh directory, a CI run -
and setting it to the same value the directory declares is fine, but
setting it to a different one is a VALIDATION error naming both, not a
silent override: two processes on one directory reading different
backends is how a command ends up serving a credential nobody asked for.
Unset the variable, or use a different `--config`. An undeclared
directory defaults to `auto`: its first login probes the keychain and
pins the answer. On macOS, a keychain that is locked - its prompt was
cancelled, or not answered within the probe's 5 seconds - refuses the
login with `CREDENTIAL_STORE_UNAVAILABLE`; the login stores no
credential and pins nothing: unlock the keychain with `security
unlock-keychain` or approve the prompt and run the command again, or run
`rancher auth login <name> --credential-store file` to choose the file
store on purpose (for a kubectl login - a login the kubectl exec plugin
keeps for itself, under `pluginLogins` - the remedy names only the first,
since neither the exec plugin nor `auth login` with that login's name takes
that flag). On other
systems, and for any other failure such as no keychain session on a
headless machine or in CI, the first login pins the file store. A
directory that already holds credentials is not decided by the probe:
one whose credentials are in the file store keeps it, and one whose
credentials are in the keychain or a helper is refused with
`CREDENTIAL_STORE_UNAVAILABLE` while the keychain cannot be used.

Changing a directory's store is `rancher auth login <name>
--credential-store keychain|file|auto|exec:<name>`. The flag names the
store outright, so it is not weighed against the declaration - changing
that is the point - but it must agree with
`RANCHER_CLI_CREDENTIAL_STORE` when that is set, or it is the same
VALIDATION error. The new store is recorded only after this profile's new
credential has been stored in it, so no process resolves the profile to a
store that does not hold its credential yet. A change takes only this
profile's credential, in every direction: while another profile or kubectl
login still has one in the store being left - a credential, a login that
never finished, a keychain slot another directory now owns - the change is
refused before the sign-in, naming those profiles and kubectl logins and the
`rancher auth logout` to run first, so the store of a profile or kubectl
login changes only when it was logged in there itself.
A credential another profile or kubectl login has left in the store being
moved to counts too - a keychain copy kept by a logout that could not reach
the keychain, say - since every reader moves there with the change and would
be served it: log that profile or kubectl login out, with the keychain
reachable for a keychain copy. A change into a credential helper is refused
while the directory has any other profile or kubectl login, since the helper
may answer for any of them with a credential it created: keep the directory
where it is and use a different `--config` for the helper, or remove those
profiles and kubectl logins with `rancher auth delete-profile`.
A store that cannot be read at that moment refuses too - a keychain that
cannot be read fails as `CREDENTIAL_STORE_UNAVAILABLE` - and its remedy
is to make it reachable or use a different `--config`, since a logout
would have to reach the same store. A credential helper can answer for any
profile or kubectl login, so leaving a helper is refused while the directory
has any other profile or kubectl login: keep the directory on the helper and
use a different `--config` for the new store, or remove those profiles and
kubectl logins with `rancher auth delete-profile`. A variable naming a store other than the one the
credentials are in is a change asked for by name, like the flag.
`--credential-store auto` never moves a keychain or helper directory into
plaintext either: when the keychain cannot be used at that moment, the
login is refused, and naming `file` is the way to choose plaintext on
purpose. An `auto` login that could use the keychain on a directory whose
other profiles and kubectl logins are in the file store, or have a
credential left in the keychain, stays on the file store and says so: log
those profiles and kubectl logins out, then log in again, and the next
login moves the directory to the
keychain. An unfinished change is `CREDENTIAL_TRANSITION_INCOMPLETE`:
its message names the step that could not finish and why; resolve that,
then run the command again. Every `auth login`, `auth logout` and `auth
delete-profile` retries what the change
left before its own work, and only a second store change is refused while
some of it remains. With work left from an earlier change, a login that
changes the store is not refused before its sign-in on that work or on
the store rules; the retry under the lock decides first. `rancher config
status` shows the change as `credentialStoreChange`, with each piece of
work left and why it stopped.
A change record that cannot be read refuses all of those commands, logout
included, until it is restored or moved aside: it is the only record of
the old copies left to delete. While a change is unfinished, an error
whose remedy is a login or logout - "not logged in", credentials in both
stores, the kubectl plugin with no terminal - names the change in its
message; while the record config.yaml names cannot be read, its hint is
`rancher config status` instead, and the remedy stays in the message.
`config edit` refuses to set, change or remove
`credentialStore`: any of the three would send every reader to a store
the edit put nothing in. Change it with the login above; no command
removes a declaration, and a different `--config` starts a fresh
directory. It also refuses a change of `tokenReuse`, which a cached
kubectl credential is judged against: use `rancher config set-token-reuse
on` or `off`. An edit that changes whether usage recording is on is refused
too, because only `rancher telemetry off` deletes what is recorded: use
`rancher telemetry on` or `off`.

On Linux the keychain is the Secret Service, which needs a D-Bus session bus:
`DBUS_SESSION_BUS_ADDRESS` is set to an address, `/run/user/<uid>/bus` exists,
or `/run/user/<uid>/dbus-session` starts with `DBUS_SESSION_BUS_ADDRESS=` and
an address. When none of these holds, rancher-cli does not start a session bus
(so no `dbus-daemon` or `gnome-keyring-daemon` is left running) and the
keychain is unavailable. A first login on an `auto` directory then pins the
file store. rancher-cli then sets `DBUS_SESSION_BUS_ADDRESS=disabled:` in its
own environment when it first uses the keychain, and programs it starts after
that, such as a credential helper or an editor, see that value. A directory
whose backend is the keychain fails as described next, and a login that asks
for `auto` on a directory whose credentials are in a credential helper fails
too.

A directory whose backend is the keychain reads only the keychain: on a
headless machine (no D-Bus session bus, locked keychain) every command fails with the
way out rather than falling back to a file-stored token, so a headless
machine wants `RANCHER_CLI_CREDENTIAL_STORE=file` from the start, before
the first login records it.

The exec-credential cache follows the same rule. Every record names the
directory that created it and the profiles and kubectl logins its lookup
read, each with
its cache binding id, so a copied config directory never serves the
credentials its source cached, and a login, a logout or an
`auth delete-profile` makes every record of the previous credential a
miss at once (which records each change ends is under "kubectl
integration" below). While such a change runs, the cache writes of that
profile or kubectl login are paused and each kubectl call for it makes a
fresh token rather than
caching one. A pause that nothing still holds - a change that died or
failed before its last write - is cleared by the next cache miss that can
take the config lock. One held by a store change's pin step waits for the
next `auth login`, `auth logout` or `auth delete-profile`, each of
which finishes the change; one made with
`RANCHER_CLI_CONFIG_NO_LOCK` waits for the next login or logout of that
profile or kubectl login; and an unreadable change record keeps every pause in place
until it is restored or moved aside. `rancher config status` lists every
profile or kubectl login whose cache writes are paused, with the reason, as
`cacheWritesPaused`. A
`config.yaml` the CLI cannot read makes every cached credential a miss as
well - the record's owner is named in that file - so a broken config
shows its own error rather than a stale token. A directory with no
`config.yaml` at all is not that case: it is the state a freshly
installed exec plugin runs in, and it caches and serves normally.

A keychain credential belongs to the config directory that stored it. Each
directory keeps an identity for each profile and kubectl login in
`credstore-id/`, and the keychain
account carries it, so two directories never share a stored credential for
a profile or kubectl login name they both use. A copied directory inherits its original's
identity and reads the same credential until one side stores a new one:
the other side's next read then fails with `CREDENTIAL_REPLACED`, and its
next `rancher auth login` for that profile separates it - one profile, not
the whole directory. A login that did not finish leaves `LOGIN_INCOMPLETE`,
which means run the command again. Deleting a file under `credstore-id/`
is indistinguishable from never having logged in: the profile or kubectl
login reads as not logged in and needs a fresh login. The keychain account of a profile is
`profile:<id>:<name>` and that of a kubectl login `plugin-login:<id>:<name>`;
an earlier version's account, `<id>:<name>`, is never read.

`credentials.yaml`, the file store, is version 2: a profile's token sits
under `profiles` and a kubectl login's under `pluginLogins`. A file with no
version (an earlier release writes a flat list of names and tokens) or of
another version is refused with `CONFIG_VERSION` by every command that
reads it, and never written; the exec plugin reads no login from it. The
record of an unfinished credential store change,
`credential-transition.yaml`, is version 2 too, and each of its steps names
whether it is for a profile or a kubectl login. With token reuse on, a
`credentials.yaml` or a change record of another version makes the exec
plugin act as it does in a directory with no `config.yaml`: it keeps no
kubectl login and writes no cache record.

A stored credential is a credential helper's response or a token in the
keychain or the file store. The CLI uses it only when `config.yaml` did not
change after the command loaded it. The keychain and the file store keep a
profile's token under the profile's name, and a profile can be deleted and
created again under that name for another user or with another URL; the
token under the name can then belong to a later login than the one the
loaded `config.yaml` records. After each read the CLI reads `cachebinding-stamp` and
compares it with the `bindingStamp` of the `config.yaml` it loaded. When
they differ, the token is dropped before anything is sent with it,
`config.yaml` is loaded again and the credential is read once more; a
change during that second read is a retryable `CONFLICT`. Sometimes nothing
changed during the second read and the two files still disagree. Causes are
a config write that failed between writing the two files, a
`cachebinding-stamp` file that was damaged or removed, or a `config.yaml`
with no `bindingStamp`. The token is then refused with a `CONFLICT` that is
not retryable. Until a login, every command that resolves a profile's stored
credential in that directory, and the exec plugin, is refused the same way.
The message names `rancher auth login <name>` with the profile's own name,
or `rancher auth login <new-name>` when the read was a kubectl login's, where
`<new-name>` stands for a name of your choice. Either login rewrites both
files. `auth logout` and `auth delete-profile` read the keychain and the
file store without that check and still run; a credential helper's read for
them is refused the same way. A directory with neither a
`cachebinding-stamp` file nor a `bindingStamp` has no stamp to compare, and
the keychain and the file store are read with no check. Live completion does
not use a file store token when `cachebinding-stamp` no longer matches the
`bindingStamp` of the `config.yaml` it loaded, and then offers no
candidates.

Credential-store resolution: `credentialStore:
keychain|file|auto|exec:<name>` in config is the directory's own choice,
recorded by its first login; `RANCHER_CLI_CREDENTIAL_STORE` chooses the
store a command on a directory that has not made one reads and a login
writes, and disagreeing with one that has is an error rather than an
override. Under `auto` the value resolves through a machine-local
`credstore-pin` file, and only a login writes it: the directory's first
login probes the keychain and pins the answer - the file store when the
probe fails, except that on macOS a locked keychain (its prompt cancelled
or not answered within the probe's 5 seconds) refuses the login with
`CREDENTIAL_STORE_UNAVAILABLE`, which stores no credential and pins
nothing - and a later login
re-probes only to upgrade file to keychain - and only while no other
profile's or kubectl login's credential is in the file store. No other
command probes or pins.
With no pin, a command reads where the stored credentials of the profiles
and kubectl logins are: the keychain when a profile or kubectl login has an
identity record (a file in `credstore-id/` that names the keychain account
of a profile or kubectl login), the
file store when only `credentials.yaml` holds them, and nothing when
neither does. Credentials in both with no pin are a VALIDATION error for
every credential command, a login included, because nothing says which
copy is current: log out the profiles and kubectl logins whose credentials
are in whichever of the keychain and the plaintext file you do not want to
keep - to keep the keychain, which has no plaintext, log out the ones the
error lists in the file - or use a different `--config`; logging out a
profile or kubectl login whose credential is in the keychain needs the
keychain reachable. Only credentials of the profiles and kubectl logins in
`config.yaml` count. A command that creates a profile or kubectl login -
the exec plugin's sign-in when it creates a kubectl login (only with token
reuse on) and `auth login --url` for a new name -
first removes any credential still stored under that name in the
keychain, the file store, or any credential helper this directory's
records (`credhelper-provenance.yaml`) name for that name, with a
warning naming each removal: from the moment the profile or kubectl login
exists it would count as its credential, perhaps a bearer another server
issued.
A credential still stored under that name in a keychain that cannot be
reached, or under a recorded helper that is not on `PATH`, refuses the
command (a login before its sign-in), and one that a recorded helper
cannot erase refuses it too, with nothing more written; make the helper
available or working and run the command again, use a different `--config`,
or remove the helper's record for that name from
`credhelper-provenance.yaml` when the helper is gone for good. A keychain
that `auto` chose and the process cannot use is a
hard error (never a silent downgrade to plaintext) whose way out is making
the keychain reachable or a different `--config`. A login writes the pin as
the last step of the change it records, after its credential is stored, so
a login that fails or is cancelled leaves the pin and the credential of
every other profile and kubectl login exactly as they were. The
exceptions are written before the credential is stored, and state what
readers already use: a directory with no pin that a login leaves gets the
store readers find now, and a pin left behind under an explicit
declaration of a store the directory does not use is rewritten while no
command reads it.

Custom backends plug in as credential helpers: `credentialStore: exec:<name>`
runs the `rancher-credential-<name>` binary from `PATH` (the shipped
`rancher-credential-vault` covers HashiCorp Vault and OpenBao). Protocol and
examples: [CREDENTIAL_HELPERS.md](CREDENTIAL_HELPERS.md).

## Profiles

A profile is a name for one user on one Rancher server, with that user's
stored credential. The profiles of a directory are in `config.yaml` under
`profiles`, in a file with `version: 2`; several profiles may name the same
server URL with different users. Kubectl logins are stored apart, under
`pluginLogins`, and are not profiles.

- A profile is created, and logged in to again, by `rancher auth login
  <name> --url <url>`; there is no command that creates a profile without a
  login. No profile is
  written before its sign-in succeeds: a failed first login leaves no
  profile. A failure after the sign-in puts the same login command in
  `details.recovery`, with the `--url` and the `--cacert` it was given; a rejected sign-in,
  such as a wrong password, is the plain `AUTH` error, with no recovery. A
  failure while the credential is being saved may leave the profile, logged
  out. A profile's URL does not change: delete the profile with `rancher auth
  delete-profile <name>`, then run `rancher auth login <name> --url <url>`.
- A profile's Rancher user and auth config never change. A login as another
  user, or through another auth config, is refused with `AUTH` after its
  sign-in. Nothing is stored and the token it created is revoked. The
  message gives a login under another name, which keeps both profiles. When
  nothing is left behind, `details.recovery` is empty, because the same
  login would be refused again. When the token could not be revoked,
  `details.recovery` has only the command that deletes that token, to be
  run by its owner or an administrator. A profile that
  records no user (a token stored with `--no-verify`) records the user of the
  next login that knows it, and one that records no auth config records the
  auth config the same way. A login whose user is not known is refused when
  the profile it would log in to again already records a user. A credential
  of another kind (a derived token or a pasted API token) replaces the
  stored one only when the name is
  the command's argument; a name from `--profile`, `RANCHER_CLI_PROFILE`, the
  default profile or the host of `--url` is refused with `VALIDATION`. A
  refusal of a login whose name is not its argument says where the name came
  from. Without the name as its
  argument, an interactive login first prints the profile it logs in to and
  that profile's user.
- A login records the user as `user: {kind, id, name}`, where `name` is the
  login name as the server reports it: `spec.userPrincipal.loginName` of the
  token it creates, or for a pasted token the first `extra.username` of the
  SelfSubjectReview that checks it. A login records no login name when it
  uses a v3 token or `--no-verify`, or when the server reports none. A login
  of the profile's user replaces the recorded login name, and clears it when
  the server reports none; `--from-helper` never clears it. A kubectl login
  records none. The login name is display text: no command compares it or
  uses it to find a profile.
- The user id, the auth config, the login name, the name of the login's token
  and its expiry are recorded only when each is at most 256 bytes and has no
  character that cannot be shown (a control or format character, a line or
  paragraph separator, invalid UTF-8). A token with no expiry records none.
  A login name that fails this is not recorded. The login is refused with
  `VALIDATION` when the user id, auth config, token name or token expiry
  fails this: nothing is stored, the message shows the start of the value and
  its length, and the token the login created is revoked. A kubectl login is
  refused the same way: it revokes the tokens it created, and its message tells
  you to turn token reuse off with `rancher config set-token-reuse off`. A
  kubectl call with `--user-id` and `--auth-provider` is also refused with
  `VALIDATION` when it uses a profile or kubectl login that records a user and
  no auth config, and the token the call creates names an auth config that fails
  this. The token is revoked, nothing is recorded, and the message says to leave
  `--auth-provider` out of the exec block. An error shows no token expiry that
  fails this. A token name that fails it is shown escaped, with its length, and
  cut to at most its first 64 bytes when it is longer. When such a token could
  not be revoked, the message gives its name as shown and the command that lists
  tokens, or the marker in its description.
- `rancher auth login <name> --url <url> --from-helper` is for a credential
  helper that cannot store (it responds to `store` with `unsupported`): it
  reads the credential the helper has for the profile at that URL, asks the
  server whose it is, records that user and stores nothing. It needs the name
  as its argument and a credential helper as the directory's store (declared,
  or chosen by `RANCHER_CLI_CREDENTIAL_STORE`, which the login then records
  in `config.yaml`), and takes no sign-in flag (`--token-stdin`,
  `--auth-provider`, `--auth-flow`, `--ttl`, `--no-verify`) and no
  `--credential-store`; each refusal comes before any request or write. A
  helper that has no credential for the profile gives
  `HELPER_HAS_NO_CREDENTIAL` (exit 2); nothing is stored or recorded. A plain
  `auth login` on such a helper signs in, then fails with
  `HELPER_CANNOT_STORE` (exit 2). The helper says `unsupported` only in
  response to `store`, which comes after the sign-in; that login costs one
  sign-in, and its token is revoked.
  Nothing is stored, a `--credential-store` it was given is not recorded, and
  the message gives the `--from-helper` login, with the `--cacert` it was
  given. When `--credential-store` named that helper and the directory
  declares no store, the message says to set `RANCHER_CLI_CREDENTIAL_STORE`
  to the helper for one login, which records it in `config.yaml`, before the
  `--from-helper` login. When the directory declares another store, no
  command changes that declaration to the helper. The message tells you to
  use a `--config` directory that is new or declares no store, to set
  `RANCHER_CLI_CREDENTIAL_STORE` there for its first login, and to log in
  there with `--from-helper`.
- `rancher auth set-server-ca <name> --cacert <file>` (or
  `--clear-cacert`) sets the CA of every profile at that profile's server
  URL in one write; stored credentials and cache records are kept. See
  [Which CA a command trusts](#which-ca-a-command-trusts).
- `rancher auth delete-profile <name>` takes a profile or a kubectl login. It
  revokes the tokens the CLI created for it, deletes its stored credential and
  cache records, removes it and clears the default profile when it was the
  default. Its result has the name under `profile`, or under `pluginLogin` for a
  kubectl login. `remainingPluginLogins` lists the kubectl logins left at the
  server whose URL can be used, each with its `name` and `userId` (null when it
  records none). `leftCache` lists the cached credentials at the server that
  belong to no profile or kubectl login, as `auth logout` does. With token reuse
  on, a kubectl call that picks no profile or kubectl login and gives no user
  uses the only kubectl login left at the server; the text printed for the
  removal of a kubectl login says so, and says when none is left.
- The default profile (`defaultProfile`) is the profile a run uses when it
  names none. Only `rancher auth login --default` and `rancher auth
  set-default-profile` set it. The JSON result of `rancher auth login` has
  `defaultProfile`, the default profile after the login (empty when none is
  set), and `madeDefault`, true when this login set it. With profiles and no
  default, a command that acts with a profile fails with
  `NO_DEFAULT_PROFILE`. One run can use another profile with `--profile` or
  `RANCHER_CLI_PROFILE`, see
  [The profile of a run](#the-profile-of-a-run---profile).
- `rancher auth list-profiles` lists every profile and every kubectl login,
  from `config.yaml` alone (no credential is read and no request is sent):
  the server, the user (login name and user id, "none recorded" when the
  profile records none), the auth config ("none recorded" when there is
  none) and the credential (the recorded expiry: `expires <time>`, or
  `expired <time>` when it is before now; `none`; or the credential helper);
  the DEFAULT column marks the default profile with `*`.
  `-o json` gives `{defaultProfile, profiles, pluginLogins}`, each list in
  name order, each object `{name, url, user, credential}`: `user` is
  `{kind, id, name}` or `null`, with `name` the login name as the server
  reported it at login and `null` when no login name is recorded (a v3
  token, `--no-verify`, a server that reported none, or a kubectl login); `credential` is `{source, helper, provenance, authConfig, tokenRef,
  expiresAt}` with every key present, `source` one of `stored`, `helper`
  and `none` (a logged-out profile is `none`, under a helper too). `tokenRef`
  is `{kind, name, uid}`, with `uid` omitted when none is recorded.
  `defaultProfile` is the file's value, the empty string for none; a
  default that names no profile is a warning. To check a profile against
  its server, run `rancher auth status <name>`.
- `rancher config status` shows the default profile and every profile under
  `profiles`, and under `pluginLogins` each kubectl login that has tokens
  the CLI created. Each profile or kubectl login that has such tokens lists
  them.

## Environment variables

The Flag column names the flag for the same setting, on the commands that
take it; `-` means no flag. A variable and its flag relate in different ways:

- Config directory: `--config` > `RANCHER_CLI_CONFIG_DIR` >
  `$XDG_CONFIG_HOME/rancher` > the platform's default, see
  [Platforms & credential stores](#platforms--credential-stores).
- `--profile` > `RANCHER_CLI_PROFILE` > the default (`auth set-default-profile`).
  See [The profile of a run](#the-profile-of-a-run---profile).
- `--server`, `--cacert` and `--auth-flow` take precedence over their
  variables on the commands that read both. `auth set-server-ca` takes
  `--cacert` and never reads `RANCHER_CLI_CACERT`;
  see [Which CA a command trusts](#which-ca-a-command-trusts).
- `--credential-store` (on `auth login`) must agree with
  `RANCHER_CLI_CREDENTIAL_STORE`; a difference is refused. The variable never
  overrides the store a directory has declared.
- Any one of `RANCHER_CLI_READONLY` (any non-empty value, `0` and `false`
  included), `--read-only` and the `readOnly` config key turns read-only mode
  on; none of them turns it off. Local commands refuse a typed `--read-only`.
- `--color=always` and `--color=never` take precedence over the color
  variables; under `--color=auto` the variables decide.
- `RANCHER_CLI_TELEMETRY` set to `true` or `false` takes precedence over the
  `telemetry` config key; any other value is ignored. It has no flag.
- `RANCHER_CLI_EXPERIMENT` lists experimental settings. Only a development
  build reads it; a release build ignores it. It has no flag. See
  [Experiments](#experiments).
- `--debug` has no variable. In a development build, a run that attempts a
  telemetry upload prints the lines about its requests on stderr; see
  [Experiments](#experiments).

| Var | Flag | Effect |
|---|---|---|
| `RANCHER_CLI_URL` | - | Rancher server URL; for normal commands it replaces the server of the profile the run uses (a profile named by `--profile` or `RANCHER_CLI_PROFILE` at another URL is refused); for `auth get-token`, used when `--server` is not given |
| `RANCHER_CLI_PROFILE` | `--profile` | the profile a run uses when `--profile` is not given; empty counts as unset; never read by `auth get-token` and `rancher token`; see [The profile of a run](#the-profile-of-a-run---profile) |
| `RANCHER_CLI_TOKEN` | - | token, used directly and never persisted |
| `RANCHER_CLI_CACERT` | `--cacert` | CA bundle (PEM), a path or the PEM text; which commands apply it is in [Which CA a command trusts](#which-ca-a-command-trusts) |
| `RANCHER_CLI_CREDENTIAL_STORE` | `--credential-store` | `keychain` \| `file` \| `auto` \| `exec:<name>`; chooses the store for a directory that has not declared one, and must not disagree with one that has (a different value is a VALIDATION error, not an override); a keychain directory reads the keychain only, so set `file` where no keychain is reachable. `rancher kubeconfig` sets it in the `exec` block: empty for a directory that declares its store, else the value set when it ran |
| `RANCHER_CLI_CONFIG_DIR` | `-c/--config` | config directory; `rancher kubeconfig` sets it, absolute, in every `exec` block it writes |
| `XDG_CONFIG_HOME` | - | base of the default config directory, `$XDG_CONFIG_HOME/rancher`, used when neither `--config` nor `RANCHER_CLI_CONFIG_DIR` is set |
| `RANCHER_CLI_OAUTH_AUTH_FLOW` | `--auth-flow` | OAuth flow: `devicecode` \| `authcode` |
| `RANCHER_CLI_OAUTH_CALLBACK_PORT` | - | local callback port for the `authcode` flow |
| `CATTLE_OAUTH_AUTH_FLOW` | `--auth-flow` | older name of `RANCHER_CLI_OAUTH_AUTH_FLOW`, read when that one is empty |
| `CATTLE_OAUTH_CALLBACK_PORT` | - | older name of `RANCHER_CLI_OAUTH_CALLBACK_PORT`, read when that one is empty |
| `RANCHER_CLI_TELEMETRY` | - | `true` or `false`; turns usage recording on or off and overrides the `telemetry` key of config.yaml, see [Usage recording](#usage-recording); empty counts as unset and any other value is ignored |
| `RANCHER_CLI_EXPERIMENT` | - | experimental, development builds only: a comma-separated list of `name` or `name=value` items, see [Experiments](#experiments); `telemetryupload=<url>` makes the build send the stored events of finished hours to that endpoint at most once an hour, after a recorded run, never from the kubectl exec plugin |
| `RANCHER_CLI_READONLY` | `--read-only` | when non-empty, every run refuses commands that make changes; local commands stay usable; see [Read-only mode](#read-only-mode) |
| `NO_COLOR` | `--color` | when non-empty, turns off styling under `--color=auto`; see [Color](#color) |
| `CLICOLOR_FORCE` | `--color` | when non-empty and not `0`, turns on styling under `--color=auto` unless `NO_COLOR` is set; see [Color](#color) |
| `FORCE_COLOR` | `--color` | same as `CLICOLOR_FORCE`; see [Color](#color) |
| `RANCHER_CLI_CONFIG_NO_LOCK` | - | does not take the locks that stop two CLI processes from writing the config directory at the same time; use it only on a filesystem with broken file locking |
| `RANCHER_CLI_COMPLETION_DEBUG` | - | when non-empty, traces each phase of a shell completion request to stderr; stdout is unchanged |
| `VISUAL` | - | editor that `config edit` runs, read before `EDITOR` |
| `EDITOR` | - | editor that `config edit` runs when `VISUAL` is empty |

Scope is per-invocation: `--cluster` routes to a downstream cluster; `--project`
names a project on it, for the commands that take it. No scope is persisted
or implied - see [Project scope](#project-scope---project).

### The profile of a run (`--profile`)

A profile is a name in the `profiles` of the config directory's `config.yaml`
(see [Profiles](#profiles)).
`--profile <name>` or `RANCHER_CLI_PROFILE` makes one run use that profile in
place of the default profile, the one `config status` shows as
`defaultProfile`. The profile a run uses is never written: no other terminal, script or agent on
the directory sees it, and it takes no lock.

- Order: `--profile`, then `RANCHER_CLI_PROFILE`, then the default. A name that
  no profile has is a NOT_FOUND error listing the profiles (at most 10),
  never a fallback to the default. Kubectl logins (`pluginLogins`, named
  `exec-login-*`) are not profiles.
- `--profile` is accepted before or after the command name on every command
  except `auth get-token` and `rancher token`, where it is a usage error and the
  variable is never read: a stale `RANCHER_CLI_PROFILE` cannot break kubectl.
  `--profile ""` is refused.
- Commands that connect to a server or read a credential (and `kubeconfig`,
  `auth login`, `auth logout`, `auth status`) fail for a name that no profile has.
  Commands that only read the config directory (`config`, `telemetry`,
  `auth list-tokens`, `auth delete-token`) run and add one warning. Commands that
  read no directory (`schema`, `completion`, `skill`) ignore it.
- `RANCHER_CLI_TOKEN` with a profile from the flag or the variable is a
  VALIDATION error (the token may belong to another user). `RANCHER_CLI_URL`
  for another server than the profile's is a VALIDATION error too.
- `auth login`, `auth logout`, `auth status`, `auth set-default-profile`,
  `auth set-server-ca` and `auth delete-profile` take a profile as their
  `<name>` argument (the name argument), or `--all` on `auth logout` and
  `--clear` on `auth set-default-profile`; either takes precedence over the
  variable with no warning. `auth logout` and `auth delete-profile` also take
  the name of a kubectl login, with the same rules for `--profile`. A
  `--profile` that differs from the argument, whether or not it is the name of
  a profile, is a VALIDATION error (`--profile 'x' conflicts with the name
  argument 'y'; remove one of them`), and so is `--profile` with `--all` or
  `--clear`. With no argument `auth login`, `auth logout` and `auth status` act
  on the profile.
- `auth status <name>` checks that profile: a name that no profile has is
  NOT_FOUND listing the profiles (the message says when the name is a
  kubectl login and gives the `auth logout <name>` command that clears its
  stored credential), and `RANCHER_CLI_TOKEN`, or `RANCHER_CLI_URL` for
  another server, set with a name argument is a VALIDATION error. `auth login --url <url>` with `--profile
  <name>` creates the profile `<name>` when none has it.
- A login onto the profile as another user, or one whose user is not known
  when the profile records one, is refused (AUTH) and stores nothing, as for a
  name given as the argument (see [Profiles](#profiles)); the refusal says the name was given
  with `--profile` or the variable. For another user, log in under another
  name to keep both. For a login whose user is not known (a pasted token with
  `--no-verify`), log in without `--no-verify` so the check against the
  server records the user.
- Remedies in messages carry ` --profile '<name>'` right after `rancher` when
  the run named a profile, except a remedy of `auth login`, `auth logout`, `auth
  set-default-profile`, `auth set-server-ca` or `auth delete-profile` that names
  a profile, and the remedies `auth logout
  --all` and `auth set-default-profile --clear`: those carry none, since the
  command refuses `--profile` beside its own name. A profile name that is also a
  flag of the CLI (`-o`, `--read-only`) cannot follow `--profile`, which does
  not take a flag as its value. The remedies that carry `--profile` are then
  left out, with the text after them, and the message says why; the remedies
  listed above that come before them stay.
- `rancher kubeconfig` writes the kubeconfig for the run's profile: `rancher
  --profile bob kubeconfig --cluster <id>`.
- Shell completion: `--profile <TAB>` offers the profile names; a line that names
  no profile, or sets `RANCHER_CLI_TOKEN`, or sets `RANCHER_CLI_URL` for another
  server, offers nothing that needs the server. `auth login --auth-provider`
  completion asks the server the login would connect to: the one at `--url`,
  else the one of the profile that the name argument, `--profile` or
  `RANCHER_CLI_PROFILE` selects, else the default profile's. `auth get-token`
  and `token` have no profile; their `--auth-provider` completion offers no
  candidates for a line with `--profile`.

### Which CA a command trusts

A flag beats `RANCHER_CLI_CACERT`, which beats the CA saved on the profiles
at a server; with none of them the system roots verify the server. Every
profile at one server URL has the same CA, and `auth set-server-ca` changes it
for all of them in one write. Profiles at one URL that have two different CAs
(only by a hand edit of `config.yaml`) are refused, with a remedy that names
`auth set-server-ca`.

| Command | Connects with | Saves |
|---|---|---|
| `auth get-token`, `rancher token` | `--cacert` (`--cacerts`), then `RANCHER_CLI_CACERT`, then the CA of the profile or kubectl login the call identifies; with none identified, the CA of the profiles at the call's server URL, else of a kubectl login there; then system roots. `rancher token --skip-verify` sends a stored login only over a connection that verifies the server with the first of them that applies. The exception is a kubectl login with `signedInWithSkipVerify` and no saved CA (below): for that login the command sends it without verifying the server. A new sign-in does not verify the server, except the sign-in that follows when the server rejects (HTTP 401) a stored login sent over a connection that verifies the server. | nothing |
| ordinary commands | `RANCHER_CLI_CACERT`, then the CA of the profiles at the server the run uses (the profile's, or the one `RANCHER_CLI_URL` names), then system roots; a `RANCHER_CLI_TOKEN` run with no profile selected finds a known server's CA by its URL | nothing |
| `auth login` (with or without `--url`) | `--cacert` (with `--url` only), then `RANCHER_CLI_CACERT`, then the CA of the profiles at the URL (a later login at a known URL with no `--cacert` uses it), then system roots | `--cacert` (with `--url`, unless the saved CA of the profiles at that URL already holds the same certificates), or a certificate accepted at the trust prompt for a URL no profile has; never the variable (a profile left without a CA after a login that used it carries `caFromEnvironment: true`) |
| `auth logout`, `auth delete-token`, `auth delete-profile` (revokes) | the saved CA of the profile or kubectl login; `RANCHER_CLI_CACERT` only for a profile `auth login` saved without a CA because that variable supplied it; otherwise system roots | nothing |
| `auth set-server-ca` | `--cacert`, or the system roots under `--clear-cacert`; the variable is not read, and the CA saved before need not be readable | `--cacert` or no CA (`--clear-cacert`), on every profile at the server, only after the server verifies with it; a kubectl login keeps its own CA |
| the exec plugin's own sign-in (token reuse on) | the same order as `auth get-token`, the system roots when no CA applies; under `rancher token --skip-verify` it does not verify the server, except after the server rejects (HTTP 401) a stored login sent over a connection that verifies the server (see the first row of this table) | the CA it connected with, the variable's included, in its kubectl login (`exec-login-*`); under `--skip-verify` none, and the kubectl login records `signedInWithSkipVerify: true`, except after that rejection, when it saves the CA as usual and clears `signedInWithSkipVerify` |

`auth login --url` of an existing profile whose server's profiles have a CA
accepts a `--cacert` whose certificates are the same as the saved CA's (a copy
on another path, or with other line endings): the profiles keep their saved CA
and a warning says so. Any other CA is refused with CONFLICT and a message that
lists the SHA-256 fingerprints of the certificates that differ; for a CA file
that cannot be read, the message gives `cannot be read: <reason>` in place of
its fingerprints. A login that
creates a profile with `--cacert` at a server other profiles use sets that CA
on every profile there once its login is stored, and a warning names them; a
login that fails changes no profile's CA. A login of a new name at a server a
profile uses, with no `--cacert`, whose saved CA does not verify the server is
refused with the `auth set-server-ca` remedy; the trust prompt is offered only
for a URL no profile has. `auth set-server-ca <name> --cacert <file>` changes
the saved CA of every profile at that profile's server.

A command that reads a CA file and cannot read it is refused with `VALIDATION`
and one text: where the CA came from, `cannot be read` and the reason the
operating system gives, never the path, which may be a pasted secret. Where the
CA came from is `RANCHER_CLI_CACERT`, `--cacert` (`--cacerts` for `rancher
token`), `the CA of profile '<name>'` or `the CA of kubectl login '<name>'`. For
`RANCHER_CLI_CACERT` the text goes on with `unset it, or set it to the path of a
file with the server's CA certificate`. For the CA a profile saves it goes on
with `restore the file, or replace the CA saved for the profiles at its server`,
what `<file>` is (a file with the server's CA certificate), and `run: rancher
auth set-server-ca '<name>' --cacert <file>`. For the CA a kubectl login saves
it goes on with `restore the file`. A CA from a flag adds nothing: the flag says
where the CA came from. These commands refuse this way: the commands of the
`ordinary commands` row of the table above, `rancher kubeconfig`, `rancher auth
status`, `auth login`, `auth set-server-ca`, `auth get-token` and `rancher
token`. Two `auth` cases are refused with `CONFLICT` instead. A login with
`--url` and `--cacert` to a profile whose saved CA file cannot be read says
`saved: cannot be read: <reason>` where the fingerprints of the saved CA would
be. `auth set-server-ca` says `the CA changed while the command ran (--cacert
cannot be read: <reason>); nothing was written` when it reads the file again
before the write and cannot. The revoke note of `auth logout`, `auth
delete-token` and `auth delete-profile` is where the CA came from, `cannot be
read` and the reason, with nothing added. Shell completion shows no text: it
goes on without the CA.

`RANCHER_CLI_CACERT` is not applied to a command that names a server other
than the one `RANCHER_CLI_URL` names: a variable exported with
`RANCHER_CLI_URL` is for that server. A variable exported alone applies to
every command that connects to a server, so a call that names another
server with its own private CA fails TLS verification; pass `--cacert` there.

`auth login` never saves the variable's CA, so a later command run without
the variable connects with the saved CA of the profiles at that server, or with
none. It warns when the profile it leaves has no saved CA, or one that differs
from the variable, and the warning gives the `auth set-server-ca <name>
--cacert <file>` that saves the CA. A login that connected with the variable never offers the
trust prompt, and its unknown-authority error names the variable.

`caFromEnvironment` is a field of a profile in `config.yaml`. It is
`true` on a profile with no `ca` whose last `auth login` connected with
`RANCHER_CLI_CACERT`; the field records that fact, never the variable's
value. It is never set on a profile that has a `ca`. A login that connects
without the variable clears it, and so does every write of a server's CA, on
every profile at that URL (`auth set-server-ca --cacert`, `--clear-cacert`, an
accepted trust prompt).

The exec plugin's own sign-in saves the CA it connected with because later
`kubectl` calls may run without the variable. Revokes use the variable only
for a profile with `caFromEnvironment: true`: a variable set for one server must
not stop revokes on others, and a stored login with no saved CA and no
`caFromEnvironment` is for a server the system roots verify, unless it is a
kubectl login with `signedInWithSkipVerify`.

`signedInWithSkipVerify` is a field of a kubectl login in `config.yaml` (under
`pluginLogins`); a profile never has it. It is `true` on a kubectl login
(`exec-login-*`) whose current login came from a
sign-in by `rancher token --skip-verify` that did not verify the server; that
sign-in saves no CA. Only the login of such a kubectl login, with no saved CA, is sent
without verifying the server, and only by a call that passes `--skip-verify`.
Each time a login is written to the kubectl login, the field is set or cleared.
`auth set-server-ca` does not change a kubectl login's CA or this field.
Revokes do not use the field: `auth logout` and the retirement of superseded
tokens verify such a kubectl login's server with the system roots and fail on a
self-signed server.
Any other stored login is sent only over a connection that verifies the server.
That connection uses the CA from `--cacert` (`--cacerts`), then from
`RANCHER_CLI_CACERT`, then the saved CA of the profile or kubectl login that
has the login. When no CA applies, it uses
the system roots. When the server's certificate does not verify, the call fails
with `TLS_TRUST`. Under `--skip-verify` the `TLS_TRUST` message starts by
naming the profile or kubectl login of the stored login. When the server's certificate is
signed by an unknown authority, the message also gives these remedies. The
message gives `rancher auth set-server-ca <name> --cacert <file>`, which
saves the CA of every profile at the server the call reads. When `--cacerts` gave
the CA, the message says to remove `--cacerts` from the command, and to unset
`RANCHER_CLI_CACERT` as well when that variable is set. When
`RANCHER_CLI_CACERT` gave the CA, the message says that the variable overrides
a CA saved on a profile while the variable is set. For a kubectl login
without `signedInWithSkipVerify` the message also gives `rancher auth
delete-profile <name>`, then says to run kubectl again to sign in with
`--skip-verify`.

## Install internals

`install.sh` unpacks each release into its own versioned directory under
`~/.local/share/rancher-cli` and activates it by atomically switching one
`current` symlink. The `rancher` and `rancher-credential-vault` links in the bin
directory point through `current`, so an upgrade updates both binaries in a
single switch - the two binaries can never end up on different versions. On a
fresh install the installer creates the two links in the bin directory one after
the other; if it is stopped between them, the `rancher-credential-vault` link
can be missing, and running the installer again creates it.
An install receipt at `~/.config/rancher-cli/install-receipt.json` records what
is installed; running the installer again replaces the links it created without
a message, and prints a notice when it replaces an existing file or link it did
not create. The installer adds the group and other write bits to the umask it
runs under. A directory or regular file it creates is therefore never writable
by the group or others. A stricter umask is kept. An existing directory is not
changed.

`install.ps1` keeps the same layout under `%LOCALAPPDATA%\rancher-cli`: each
release is unpacked into `versions\<tag>\` as `rancher.exe` and
`rancher-credential-vault.exe`, and the `bin` directory (the one to put on
`PATH`) is a Windows directory link (NTFS junction) to the current version.
Unlike a symbolic link, this directory link needs no admin rights and no
developer mode. To switch versions, the installer creates a new directory link
next to the old one and renames it over the old one in one step: both binaries
change together, and if the installer is stopped at any point, either the old or
the new version of both binaries is in place. The receipt lives at
`%APPDATA%\rancher-cli\install-receipt.json`. `-BinDir` sets where the directory
link goes; the directory it names must be new, be empty, be a Windows directory
link (NTFS junction), or hold only a `rancher.exe` and
`rancher-credential-vault.exe` installed by hand; the installer replaces those
files, or a directory link it did not create, with a notice. Unlike
`install.sh`, which links each binary into a shared directory such as
`~/.local/bin`, `-BinDir` on Windows must name a dedicated directory: the whole
directory becomes the Windows directory link to the current version.

Checksums (`SHA256SUMS`) are always verified. Build provenance is
verified when a `gh` CLI 2.68.0 or newer that is logged in is available, and
`--verify-attestation` makes that verification mandatory instead of
best-effort.

GitHub token lookup order: `GH_TOKEN` > `GITHUB_TOKEN` > `gh auth token` (when
`gh` is on PATH and logged in) > anonymous.

On Linux with no D-Bus session bus, `install.sh` does not let `gh` start one:
no `dbus-daemon` or `gnome-keyring-daemon` is left running. A `gh` token kept
only in a keyring is then not used for the download or the attestation check;
a token in the `gh` configuration file is. Set `GH_TOKEN` to use a keyring
token.

No GitHub token is needed: the release downloads are public. When the installer
has a GitHub token, it downloads assets through the GitHub API asset endpoint,
and fetches any signed storage redirect with a second request that carries no
token: the token is sent only to the API host. If the GitHub token cannot read
the release metadata, the installer uses the plain release download URLs
instead; if a download then fails, the error also says the release metadata was
unreadable and gives its HTTP status. The installer retries a failed asset
download once; the error gives the HTTP status of the last request, or why no
response came back, and, when a GitHub token was used, where it came from
(`GH_TOKEN`, `GITHUB_TOKEN` or `gh auth token`). On Windows, `install.ps1` also
sends the request for the signed download link again when it gets HTTP 403, up
to three times, after waits of 1, 2 and 4 seconds. If the download link still
gets HTTP 403, the error says to wait and try again; in Windows PowerShell 5.1
it also says to run the installer in PowerShell 7 (`pwsh`). Anonymous `--pre`
lookups use the GitHub API, which limits requests to 60 per hour per address; a
GitHub token raises the limit.

After creating the links, the installer warns about any other `rancher` or
`rancher-credential-vault` elsewhere on `PATH` (your shell can keep running the
old one from its cached command locations until you run `hash -r` or `rehash`),
and gives no warning for symlinks that resolve to the installed binary. When the
installer changes the version it says so: a note for an upgrade, a warning for a
downgrade, and a note when the name of the previous version directory is not a
release tag. Going back to an earlier version is one command: rerun the
installer with `--version <tag>` (`-Version <tag>` on Windows).

Each release includes its own copy of `install.sh` and `install.ps1` as they
were at that release, as release assets with checksums and attestations like
every other asset; the raw `https://raw.githubusercontent.com/…/main/install.sh`
and `…/install.ps1` URLs always return the current copy from `main`.

### Downloading and running the installer safely

The one-line install command in the README is safe if the download is cut off:
every statement in `install.sh` is inside a function and only the last line,
`main "$@"`, runs it; a cut download either stops on a syntax error or runs
nothing. Piping the download into `sh` has one drawback: when the *download
itself* fails, `sh` reads empty input and exits `0`; curl's message on stderr is
the only sign of the failure. For scripts that must check the download's exit
code, download the installer to a file first and then run it:

    (
      t="$(mktemp)" || exit 1
      trap 'rc=$?; rm -f "$t"; exit "$rc"' 0
      trap 'exit 129' HUP; trap 'exit 130' INT; trap 'exit 143' TERM
      curl --proto '=https' --tlsv1.2 -fsSL \
        -o "$t" \
        https://raw.githubusercontent.com/rancher/rancher-cli/main/install.sh \
        && sh "$t"
    )

It passes on curl's exit code, removes its temp file on any exit, and never runs
a partial download.

Pass installer flags after `sh "$t"` (for example `sh "$t" --version <tag>`).
A GitHub token is optional: the installer reads `GH_TOKEN` or `GITHUB_TOKEN`
from the environment when one is set.

### Manual download & verification

1. Open the [latest release](https://github.com/rancher/rancher-cli/releases/latest)
   and download, for your operating system and architecture,
   `rancher-<os>-<arch>`, `rancher-credential-vault-<os>-<arch>` (both with
   `.exe` on Windows) and `SHA256SUMS`.
2. Check each binary against its line in `SHA256SUMS`. On Linux:

   ```
   grep '  rancher-linux-amd64$' SHA256SUMS | sha256sum -c -
   grep '  rancher-credential-vault-linux-amd64$' SHA256SUMS | sha256sum -c -
   ```

   On macOS use `shasum -a 256 -c -` in place of `sha256sum -c -`. Each command
   prints `<name>: OK`. On Windows see [By hand](#by-hand).
3. Optional: verify the build provenance with the GitHub CLI (2.68.0 or
   newer; it needs `gh auth login`), for each of the two binaries:

   ```
   gh attestation verify rancher-linux-amd64 --repo rancher/rancher-cli \
     --cert-identity https://github.com/rancher/rancher-cli/.github/workflows/release.yaml@refs/tags/<tag> \
     --source-ref refs/tags/<tag>
   ```

   Use the tag you downloaded (for example `v0.1.0-beta.1`).

   The attestations cover the binaries, their software bill of materials
   (SBOM) files, `rancher-schema.json`, `install.sh` and `install.ps1`.
   `SHA256SUMS` has no attestation and does not list the SBOMs or the Sigstore
   bundles. It protects only against a damaged download.

   Each binary also has an SPDX 2.3 SBOM, `<binary>.spdx.json` (for example
   `rancher-linux-amd64.spdx.json`), which Syft writes from the Go modules
   built into the binary. Its digest is in the build provenance and in its own
   attestation. To verify that the release workflow (`release.yaml`) attested
   an SBOM for a binary:

   ```
   gh attestation verify rancher-linux-amd64 --repo rancher/rancher-cli \
     --cert-identity https://github.com/rancher/rancher-cli/.github/workflows/release.yaml@refs/tags/<tag> \
     --source-ref refs/tags/<tag> \
     --predicate-type https://spdx.dev/Document/v2.3
   ```

   To verify without a GitHub login, also download the Sigstore bundle files.
   Each holds one attestation and its signature: `provenance.sigstore.json` for
   the build provenance and `<binary>.sbom.sigstore.json` for the SBOM of each
   binary. With `cosign` (flags as of cosign v3.1.4):

   ```
   cosign verify-blob-attestation \
     --bundle rancher-linux-amd64.sbom.sigstore.json \
     --type https://spdx.dev/Document/v2.3 \
     --certificate-identity https://github.com/rancher/rancher-cli/.github/workflows/release.yaml@refs/tags/<tag> \
     --certificate-oidc-issuer https://token.actions.githubusercontent.com \
     rancher-linux-amd64
   ```

   For the build provenance use `--bundle provenance.sigstore.json` and
   `--type https://slsa.dev/provenance/v1`. That bundle names every file the
   provenance covers; the last argument can be any of them. Give the whole URL
   as the type. The short names `spdx` and `spdxjson` stand for a type without a
   version, and the type of these SBOM attestations has one (`v2.3`).
4. Rename the two downloads to `rancher` and `rancher-credential-vault`
   (`rancher.exe` and `rancher-credential-vault.exe` on Windows), make both
   binaries runnable (`chmod +x` on Linux and macOS) and put them in one
   directory on `PATH`. Both names matter: the CLI runs a credential helper as
   `rancher-credential-<name>`, and kubectl runs a kubeconfig's exec plugin as
   `rancher`.

#### Windows

`install.sh` covers Linux and macOS only; on Windows, run the PowerShell
installer (PowerShell 7 or Windows PowerShell 5.1):

    irm https://raw.githubusercontent.com/rancher/rancher-cli/main/install.ps1 | iex

It verifies both binaries against `SHA256SUMS`, verifies build provenance
when gh 2.68.0 or newer is installed and logged in (`-VerifyAttestation` makes
that mandatory), installs under `%LOCALAPPDATA%\rancher-cli`, and prints
the `PATH` line to add - it never edits `PATH` itself. Its atomic switch
to a new version relies on a directory rename that requires Windows 10
version 1607 or Windows Server 2016 or later. To pass parameters
(`-Version <tag>`, `-Pre`, `-BinDir <dir>`, `-VerifyAttestation`, `-DryRun`,
`-Quiet`), run the downloaded script as a script block:

    iex "& { $(irm https://raw.githubusercontent.com/rancher/rancher-cli/main/install.ps1) } -Version v1.2.3"

Like `install.sh`, the whole script lives inside a function invoked on its
last line, so a truncated download either fails to parse or runs nothing.

##### By hand

If the installer cannot be used, install by hand:

1. Download the `windows` release assets: the CLI binary and
   `rancher-credential-vault`.
2. Rename them to `rancher.exe` and `rancher-credential-vault.exe`. Both names
   matter: kubectl runs the kubeconfig's exec plugin as the command `rancher`
   (unless `rancher kubeconfig --exec-command` set another), and the CLI runs a
   credential helper as `rancher-credential-<name>`; on Windows, a program
   started by name is found only on `PATH` and only with an extension listed in
   `PATHEXT` (`.exe`).
3. Verify both binaries against `SHA256SUMS` (PowerShell);
   `rancher-credential-vault.exe` matters as much as `rancher.exe`: it is the
   process that stores your Rancher credentials and holds your Vault token;
   never install it unverified:

       Get-FileHash rancher.exe -Algorithm SHA256
       Get-FileHash rancher-credential-vault.exe -Algorithm SHA256

   Compare each output against its matching line in `SHA256SUMS`.
4. Optionally verify build provenance for both:
   `gh attestation verify rancher.exe --repo rancher/rancher-cli --cert-identity https://github.com/rancher/rancher-cli/.github/workflows/release.yaml@refs/tags/<tag> --source-ref refs/tags/<tag>`
   with the tag you downloaded (for example `v0.1.0-beta.1`), then the same
   command with `rancher-credential-vault.exe`. The SBOMs and the Sigstore
   bundles, and the commands that verify them, are in
   [Manual download & verification](#manual-download--verification).
5. Only after both binaries verify, place them in a directory on `PATH`.

##### Notepad on Windows 11

On Windows 11, the Store version of Notepad opens `config edit`'s temp file as a new tab in an already-running Notepad window rather than a new window; close the tab, not the window, to return control to the CLI.

## Shell completion

PowerShell (Windows PowerShell 5.1 or PowerShell 7) - pipe into the session so
no script file is written and PowerShell's ExecutionPolicy does not apply:

    rancher completion pwsh | Out-String | Invoke-Expression

To persist it, add that line to your `$PROFILE`. Loading `$PROFILE` itself needs
an ExecutionPolicy that allows local scripts (`RemoteSigned` or looser); the
per-session command above works regardless.

Minimum shell versions: bash 3.2 (the version macOS ships) with the
`bash-completion` package installed - on bash 3 a second TAB shows no
descriptions, but completion works; zsh 5.0 with `compinit` loaded; fish 3.0;
Windows PowerShell 5.1 or pwsh 7. Each generated script states the minimum shell
version it needs in its header comment.

Completion works offline by default: every command, group and flag name
completes; `get`/`patch`/`delete` also complete each kind's plural, singular and
short names (`po<TAB>` → `po`/`pod`/`pods`); `auth set-default-profile`, `auth set-server-ca` and
`auth delete-profile` complete from the local config file. It never uses the
network, never prompts and never writes anything; a missing or unreadable config
gives no candidates and no error.
That holds on a line with a `--` too, where every word is an argument:
completion offers the values the command accepts at that position, never a
flag, and never runs the command.

### Live completion (opt-in)

After installing the script, enable live resource-name completion:

    rancher config set-completion --network=true

This completes cluster names (including `inspect cluster` and `inspect project`
positional names), project names, namespaces, pods, deployments, and nodes from
the Rancher API. `rancher config set-completion --network=true` prints a note on
which completions work with your credential store or `RANCHER_CLI_TOKEN`.

Ids of these kinds complete as the argument of `get`, and of `patch` and
`delete` where the kind allows them: `user`, `project`, `roletemplate`,
`globalrole`, `nodedriver`, `authconfig` and `management-node`. `project` and
`management-node` ids need `--cluster` typed first. An id of one of these kinds,
or of a cluster, is offered with a description when the object has a display
name, a username (for a user) or a node name (for a management node). Where the
shell shows descriptions, it shows one beside the id: a user's username and
display name (`u-abc12`, `alice (Alice Smith)`), the node name of a management
node, the display name for the others. The value inserted is always the id. A
username or display name that completion offers as a value carries no
description. A description is cut to 56 characters; control and invisible
characters in it are dropped or shown as a space.

`grant --role` completion leaves out role templates whose `locked` field is true
and, at global scope, global roles that inherit a locked role template or one
that does not exist, since Rancher does not allow a new binding to such a role.
It also leaves out role templates whose `hidden` field is true; Rancher tells
its UI not to display them. `grant --role` typed in full accepts one (see
Access management). `revoke --role` still offers every one of them. The
candidates in a NOT_FOUND error of `grant` follow the same rule, and
`create user --global-role` completion and its NOT_FOUND candidates leave out
the same global roles (a global role has no `hidden` field).

- zsh and fish show the description in the completion list; PowerShell shows it
  as the tooltip of the candidate.
- bash lists descriptions on the second TAB (`token  -- description`) on bash
  4 and later. Bash 3 (the version macOS ships) lists the values only. The first
  TAB inserts the value on every bash.
- Windows PowerShell 5.1 decodes the CLI's output with the console encoding,
  so a description with non-ASCII characters may show garbled there.

`create cloud-credential` completes `<driver>` with the drivers the command
accepts on the server: each node driver that is active or has
`addCloudCredential` and names credential fields, `s3`, and `alibaba` while its
operator is active. After a driver, `--set` completes the names of its public
fields and `--from-file` the names of its secret and multi-line fields, each
followed by `=`; a field you already typed is left out, and nothing is offered
after the `=`. `get cloud-credential` completes `<credential>` with the ids and
the display names that name one credential. `patch cloud-credential` and
`delete cloud-credential` (and `create cluster --cloud-credential`) complete
the id of each credential, with its display name as the description, and leave
out an id that is also another credential's display name, because those
commands refuse it. After a credential, `patch cloud-credential` completes
`--set` and `--from-file` as `create cloud-credential` does, with the fields of
the driver the credential stores; it offers no fields when the value is a
display name, is an id that is also another credential's display name, or
names no credential; given as `cattle-global-data:<id>`, that id offers the
fields. `delete cloud-credential` completes `--timeout` as every `delete` does.

`--auth-provider` on `auth login`, `auth get-token` and `token` completes the
names of the auth configs this CLI can sign in with, from the list of auth
configs the server publishes, which needs no credential: the request carries
none. The server and CA are the ones the command would connect with for what you
have typed so far: for `auth login`, `--url`, else the profile you name,
else the default profile; for `auth get-token`, `--server`, else
`RANCHER_CLI_URL` (`--name` chooses only the CA, and a `--name` that
identifies a profile or kubectl login at another URL gives no suggestions);
for `token`, the `--server` it
requires and `--cacerts`. Nothing is offered with `--skip-verify`, when the
command would refuse the line, or when the server cannot be reached or trusted.

By default, each TAB waits at most 500 ms for the server's HTTP responses;
change the limit with `--timeout`:

    rancher config set-completion --timeout=1s

On any failure (an expired token, a slow server, a URL that no stored credential
matches), live completion offers no candidates and prints no message.
To see why, run the command the shell script runs, with tracing on: each step
prints one line on stderr with the time since the process started, and stdout
holds exactly what the shell would receive:

    RANCHER_CLI_COMPLETION_DEBUG=1 rancher --rancher-completion-proto=2 get cluster --rancher-completion-cur= --generate-shell-completion

PowerShell: `$env:RANCHER_CLI_COMPLETION_DEBUG = "1"` first, then the same
command.

## Cluster scope (--cluster)

`--cluster <id-or-name>` is looked up once per command with your permissions:
among the clusters Rancher lists for you (`rancher access clusters` shows them),
by id or display name; a cluster owner or project member who cannot read the
local cluster can use it the same way an administrator does. An id takes
precedence over another cluster's display name, with a warning naming that
cluster; two clusters with the same display name give `AMBIGUOUS_SELECTION`
(pass the id). If a cluster was created moments ago and the list does not show
it yet, the CLI gets it by its id. If Rancher refuses that request (HTTP 403),
the command fails with `RBAC` (exit 6), the hint `rancher access clusters` and
the clusters you can read as candidates, the first 10, those that contain the
typed value first (if you can read no cluster, neither the hint nor candidates);
a value that cannot be a cluster id,
or that Rancher responds to with 404, is `NOT_FOUND`. Every command that takes
`--cluster` works this way except `rancher access projects --cluster`, which
only matches the clusters it lists and reports `NOT_FOUND` for any other value.
`local` is always the local cluster, and where a command allows it, leaving out
`--cluster` means the local cluster. kubectl's exec plugin resolves its
`--cluster` the same way when it has no cached credential and creates one, with
the warning on stderr. The message of its `NOT_FOUND` error, and of its `RBAC`
error when Rancher refuses the get by id, names up to 10 clusters you can read,
in the order Rancher lists them. The `candidates` of either error list up to
10 clusters: those whose id or name contains the typed value, then the others,
each part by id. Neither error has a hint. A cluster that was deleted and
imported again has a new id, and a kubeconfig written before has the old one.
When the value can be a cluster id and you can read other clusters, both
messages therefore say to download the kubeconfig from Rancher again or to write
it from a profile with `rancher --profile <name> kubeconfig --cluster <id>`,
where `<id>` is the new id. The plugin adds the same text when Rancher answers
its request for a cluster token with HTTP 400, which means that the cluster does
not exist.

`get` of the `cluster` kind and `get projects` read through the local
cluster's Kubernetes API. When Rancher refuses that read (a cluster or project
member has permission to get a cluster or project by name but not to list them), `get`
reads the same list or object through the Steve API (`/v1`, the API the Rancher
UI uses), which returns the clusters and projects you can read. A user with no
cluster or project role gets an empty list. `--selector` is applied by the CLI
on that read, and `--wait` polls the object every 5 seconds. When the Steve API also
refuses, the error names the request and a command to use instead that works
with your permissions (`rancher access clusters`, `rancher inspect cluster
<id>`, `rancher access projects --cluster <id>`). `patch` of the `cluster` kind
is unchanged: it goes through the local cluster's Kubernetes API.

`get` of provisioning clusters, etcd snapshots and management nodes also reads
through the Steve API when the local cluster's Kubernetes API responds with 403:
it reads the same list or object as the caller. Rancher gives a member or owner
permission to get some objects by name but not to list them (a cluster, a
project, a provisioning cluster and the objects that belong to it, such as
its etcd snapshots), and the Steve API lists what the caller has permission to
get. A Cluster Owner with no other role lists the provisioning clusters they
own. Management nodes are read this way for a different reason: Rancher's RBAC
allows a Cluster Owner or Manage Nodes user to list and get them, but Rancher's
proxy to the local cluster refuses them to a caller who cannot get the local
cluster. `rancher kubeconfig` lists management nodes through the Kubernetes API
first, and through the Steve API after a 403. Name completion of a provisioning
cluster, an etcd snapshot or a management node lists the objects through the
Steve API.

Rancher settings are read through the local cluster's Kubernetes API and, when
that responds with 403, through the Steve API as the caller. These commands read
them this way:

- `get setting` and `get settings`
- `support-bundle`
- `create virtual-cluster` and `get kubernetes-versions`
- `create cluster`
- `cluster upgrade` and `cluster set-upgrade-strategy`
- `create resource` of a day-2 object of an imported cluster
- `create cloud-credential` and `patch cloud-credential` (the setting
  `kev2-operators`)

Rancher's RBAC lets the User global role get and list settings. Rancher's proxy
to the local cluster refuses settings to a caller who cannot get the local
cluster. When the Steve API also responds with 403 or 404, the command acts on
the error of the Kubernetes API. Any other failure of the Steve API is the error
that the command acts on. The completion of `create cloud-credential`, `patch
cloud-credential` and `cluster upgrade` reads the settings it needs through the
Steve API only.

`get feature`, `get features` and `support-bundle` read Rancher features the
same way. Rancher's RBAC lets the User global role get and list features.
Rancher's proxy to the local cluster refuses them to a caller who cannot get the
local cluster. The Steve API lists only the features that the caller may get.
The check before the create of a day-2 object of an imported cluster reads its
features the same way. The check before a command that requires a Rancher Prime
feature does too. `rancher kubeconfig` reads the multi-cluster-management
feature the same way. `patch feature` and the extension commands read features
through the Kubernetes API only.

`get roletemplate`, `get roletemplates`, `grant`, `create user --global-role`
and `access explain` read Rancher role templates the same way. Rancher's RBAC
lets the User global role get and list role templates. Rancher's proxy to the
local cluster refuses them to a caller who cannot get the local cluster. `grant`
reads a role template to check its context and its hidden field. `grant` lists
role templates for the candidates of a NOT_FOUND error. `grant` at global scope
and `create user --global-role` list them too. Their candidates leave out the
global roles that inherit a locked role template or one that does not exist.
`access explain` reads each role template of the chain.

When the Steve API responds with 403 or 404 too, the command acts on the error
of the Kubernetes API. Without `--wait`, a missing id of `get roletemplate <id>`
then ends with the RBAC error of the Kubernetes API. With `--wait`, a Steve 404
is NOT_FOUND and ends the wait. A Steve 404 is never NOT_FOUND for `grant`,
because Steve can respond with 404 for a role template that the caller may not
get. `grant` then skips its check of the role, and the server's dry-run decides.
The Steve API lists only the role templates that the caller may get. The
candidates of `grant` and `create user --global-role` leave out a global role
that inherits a role template that is not in that list.

`patch roletemplate` reads through the Kubernetes API only. Completion of
`get roletemplate`, `patch roletemplate`, `grant --role`, `revoke --role` and
`create user --global-role` lists role templates through the Steve API only.

For a driver other than s3 and alibaba, `create cloud-credential` and `patch
cloud-credential` list the node drivers through the local cluster's Kubernetes
API. When that responds with 403, they list them through the Steve API as the
caller. Rancher's RBAC lets the User global role, and any global role with a
rule for node drivers, get and list them. Rancher's proxy to the local cluster
refuses them to a caller who cannot get the local cluster. When the Steve API
also responds with 403 or 404, the command ends with the error of the Kubernetes
API. The Steve API lists only the node drivers that the caller may get. A driver
that is not in that list ends the command with the error of the Kubernetes API.
Any other failure of the Steve API ends the command with that error. The
completion of `create cloud-credential` and `patch cloud-credential` reads the
node drivers through the Steve API only. `get nodedrivers`, `get nodedriver` and
the completion of the `get nodedriver` argument read them through the Kubernetes
API only.

`get namespaces` also reads through the Steve API when the Kubernetes API
responds with 403 to the list of every namespace, as it does to a project owner
or member: Rancher gives them permission to get the namespaces of their projects
by name but not to list the namespaces of the cluster. `get namespace <name>`
reads one namespace the same way when the Kubernetes API refuses the get. The
output is the namespaces the Steve API lists for you, not every namespace of the
cluster. Without `--project`, a warning says so and names `rancher access
projects --cluster <id>`, which lists the projects you can see; with
`--project`, the list is the project's namespaces. If Rancher lists no namespace
for you, such as a cluster member with no project, you get an empty list and
exit 0, where the Kubernetes API's refusal was `RBAC` (exit 6). For a namespace
you have no permission to get but have a role in, the Steve API returns only its
name, its phase and a few labels and annotations. `get` shows it with those
fields and counts such namespaces in a warning. `get namespace <name>` of such a
namespace fails with the Kubernetes API's error, because the Steve API refuses
the get too. With `--selector`, `get` leaves them out and counts them in a
warning, because their labels cannot be read. The text table has the columns the
API server prints, NAME, STATUS and AGE, and the AGE of a namespace with no
creation time is blank. Name completion of a namespace and of every
`--namespace` value lists the namespaces through the Kubernetes API and reads
the Steve API of the cluster only after the Kubernetes API responds with 403.
Name completion of the namespace name of `get`, `patch` and `delete` offers
only the namespaces you have permission to get; a `--namespace` value also
offers the namespaces the Steve API lists with a few fields.

## Project scope (--project)

`--project <id-or-name>` selects a project on the cluster that `--cluster`
selects. Only these commands accept `--project`: `get`, `delete` and `patch` for
namespaced kinds on downstream clusters, for namespaces and for
`projectroletemplatebinding`, `create resource`, `create namespace`,
`create secret`, `project add-namespace`, `project move-namespace`, `grant`,
`revoke`, `usage`, and
`access can`/`list`/`who-can`; `rancher schema` shows `project` among the flags
of each of them. Every other command refuses a typed `--project`
with `VALIDATION` before it sends a request, whether the flag is typed before or
after the command name.

`rancher project remove-namespace` also accepts a namespace that has the project
label and no project annotation, and removes its project label.

`rancher project move-namespace <namespace> --project <target> --cluster <c>`
moves a namespace to another project in one update of the namespace's
`field.cattle.io/projectId` project fields, the fields the Rancher UI's Move
writes. Rancher then creates the role bindings of the target project's members
in the namespace, deletes those of the old project's members, and replaces the
copies of the old project's project-scoped secrets with the target project's. It
can create, change or delete the namespace's ResourceQuota and create or change
its LimitRange. Each is built from the target project's defaults (the default
resource quota for namespaces and the default container resource limits), and a
value in the namespace's `field.cattle.io/resourceQuota` or
`field.cattle.io/containerDefaultResourceLimit` annotation, which can still
contain the defaults of a project the namespace was in, takes precedence. The
ResourceQuota keeps only the resources listed in the default resource quota for
namespaces. When the target project's resource quota has no room left for a
resource, a new ResourceQuota gets 0 for it and an existing one is not changed.
Rancher deletes the ResourceQuota unless the target project sets a resource
quota and a default resource quota for namespaces. The preview of a move from
another project warns of the role bindings and the secrets. A preview warns of
the ResourceQuota and LimitRange when the target project sets `resourceQuota` or
`containerDefaultResourceLimit`, or the namespace has its own
`field.cattle.io/resourceQuota` or
`field.cattle.io/containerDefaultResourceLimit` annotation; it warns of nothing
for a namespace already in the target project. You need `manage-namespaces` on
the target project. A namespace in no project is added to the target project,
as `project add-namespace` adds it; a namespace already in the target project
is not changed, and the command exits 0. The command refuses a Fleet namespace:
`fleet-local`, `fleet-default`, `cattle-fleet-clusters-system`, or a namespace
with the label `fleet.cattle.io/managed` set to `"true"`. `project
add-namespace` refuses a namespace in another project and hints the move's
`--dry-run`, except a Fleet namespace, which gets no hint. To take a namespace
out of its project, use `project remove-namespace`.

`project add-namespace` refuses a Fleet namespace as the move does, also when
the namespace is in another project or already in the target project. `create
namespace --project` refuses the names `fleet-local`, `fleet-default` and
`cattle-fleet-clusters-system`. Both refuse with `VALIDATION` before any request
that writes. `create namespace` without `--project` has no such check.
`patch namespace` and `create resource -f` submit the
`field.cattle.io/projectId` label and annotation as given. They do not refuse a
Fleet namespace, as `project add-namespace` and `project move-namespace` do.
`patch namespace` can move a namespace from one project to another, which
`project add-namespace` refuses. `patch namespace` and `create resource -f` show
a warning in the preview and in the result. The warning appears when the write
changes the `field.cattle.io/projectId` label or annotation of a Fleet
namespace. For `patch namespace`, the command decides whether the namespace is a
Fleet namespace from the namespace as the patch would leave it. For `create
resource -f`, the command decides whether the namespace is a Fleet namespace
from the manifest.

The preview of `project add-namespace` warns of the ResourceQuota and
LimitRange under the same conditions as the preview of a move, and warns of
nothing for a namespace already in the target project. The preview of `create
namespace --project` warns when the target project sets `resourceQuota` or
`containerDefaultResourceLimit`; the namespace it creates has no annotation of
its own.

The project is looked up once per command with your permissions: among the
projects Rancher lists for you on that cluster, by id or display name. An id
takes precedence over another project's display name, with a warning naming that
project; two projects with the same display name give `AMBIGUOUS_SELECTION`
(pass the id). If a project was created moments ago and the list does not show
it yet, the CLI gets it by its id. If Rancher refuses that request (HTTP 403),
the command fails with `RBAC` (exit 6), the hint `rancher access projects
--cluster <id>` and the projects you can read on that cluster as candidates, the
first 10, those that contain the typed value first; a value that cannot be a
project id, or that Rancher responds to with 404, is `NOT_FOUND`. Without
`--cluster` the command refuses and names the clusters a project with that id or
display name is on: in the message when there are 10 or fewer, and with more,
the message gives the number and `candidates` lists the first 10 by id; it never
picks one.

A project can also be typed as `<cluster id>:<project id>`, the form `inspect
user` and the PROJECT column of `get projectroletemplatebindings` print. For
`--project` and `inspect project` the typed value is matched as a whole first,
as an id and then as a display name; a value that matches neither and has this
form is read as the project with the id after the colon. `get`, `patch` and
`delete` of a project take a project id, which can be written in this form;
they do not match a display name, and when the value is the display name of a
project, the error names that project. `--cluster` is still required, and the
cluster it names must be the cluster id in the value, or the command fails with
`VALIDATION`. With `--project` and no `--cluster` the command also fails with
`VALIDATION`; when you can read the project, the message names the cluster id
in the value.

What `--project` does: a list shows only objects in the project's namespaces,
and an object you name or change must be in one of them. A namespace belongs to
the project its `field.cattle.io/projectId` annotation (`<cluster>:<project>`)
names, on the cluster the namespace is in; the label of the same name does not
decide which project a namespace belongs to. `get namespaces --project <p>` asks
the server for the namespaces with the project label and keeps the ones whose
annotation names the project; when the server refuses that list, it keeps the
namespaces the Steve API lists whose annotation names the project. `create
resource` refuses `--project` for a Namespace manifest (use `create namespace
--project`). `create secret --project
<p>` writes a project-scoped secret into the project's backing namespace and
cannot be combined with `--namespace`. `usage` refuses `--project` with `--by
node` (a node row mixing project-scoped requests with whole-node metrics would
be misleading). When a `--namespace` or `--node` matches no pods, `usage` gets
that namespace or node; a name that does not exist gives NOT_FOUND instead of an
empty result. If you can list pods there but cannot read the namespace or node,
you get the result with a warning that it could not be read; if you cannot
list pods there, you get the RBAC error from the pod list.

`get <kind> --project <p>` without `--namespace`, for a kind that lives in a
namespace, lists the kind across all namespaces and keeps the objects in the
project's namespaces. When the Kubernetes API refuses that list (a 403 whose
body is a Kubernetes Status), `get` lists the kind in each namespace of the
project instead, at most 5 requests at a time, and prints the rows in the order
of the namespace names. A text table needs the same columns in every namespace;
otherwise `get` fails. When the list of a namespace fails, the error is that of
the first failing namespace in alphabetical order. `usage --project` (with or
without `--by pod` or `--by project`) lists pods and pod metrics the same way.
`usage --by project` and `access list --all-namespaces` list the namespaces of
the cluster; when the Kubernetes API refuses that list, they use the namespaces
the Steve API lists for you. In that case `usage --by project` without
`--project` adds a warning that the Kubernetes API refused the list. When the
Kubernetes API also refuses the list of pods across all namespaces, it lists
pods in each of those namespaces and fails with the error of the first
namespace, in alphabetical order, whose list fails. `usage` with neither
`--namespace` nor `--project` still returns the Kubernetes API's refusal.

A `projectroletemplatebinding` lives on the local cluster in the project's
backing namespace: the project's `status.backingNamespace`, or the project id
when that is empty. `get`, `patch` and `delete` of the kind with `--project <p>
--cluster <c>` read that namespace from the project. A `--namespace` typed
together with `--project` and `--cluster` must be that backing namespace.
`--cluster` without `--project` is refused with `VALIDATION`.

A flag typed with an empty or blank value (`--project ''`, `--namespace=`,
`-o ' '`) is refused with `VALIDATION` before any request instead of acting
as if it were omitted; in a script, pass `--flag "$VAR"` only when `VAR` is
set. A bool flag typed with `=` and an empty or blank value
(`--apply="$APPLY"` with `APPLY` unset) is refused the same way; write
`--apply` or `--apply=true|false`. Positional arguments beyond the ones a
command takes (`rancher schema <command>` lists them) are refused the same way,
and so is a separate argument after a bool flag that the flag could take as its
value: give a bool flag its value with `=` (`--dry-run=false`), and put a
positional argument such as `true` or `false` before the flags or after `--`.
The words after a `-` on its own are not used: a line with any argument after it
(`rancher get pods - --cluster c1`) is refused the same way, whether the `-`
comes before or after the command name. A `-` as a flag's value (`-f -`) or
after `--` is accepted, and `--help` after a command's name, or `--version` at
the root, still shows the help or the version when it comes before the `-`.
A command name the CLI does not know is reported as `unknown command` whatever
you typed after it; a wrong name never shows up as a flag error. An empty name
(`rancher get ""`, an unset variable) is also reported as `unknown command`.

A name argument that is empty or only white space (`rancher auth logout ""`,
an unset variable in quotes) is refused with `VALIDATION` by `auth login`,
`auth logout`, `auth status`, `auth set-default-profile`, `auth set-server-ca`
and `auth delete-profile`.

## Kinds & verbs

Every command that takes `--namespace` also takes `-n`, as kubectl does. For a
kind whose objects are on the Rancher server, the value is not a namespace of a
downstream cluster. For most Fleet kinds, for provisioning clusters and for
machine configs it is the Fleet workspace (default `fleet-default`); the
exceptions follow. `bundledeployment` is in the cluster namespace of a Fleet
cluster (the Fleet cluster's `status.namespace`). For a cluster Rancher
provisions, `etcd-snapshot` and the CAPI kinds (`capi-cluster`, `machine`,
`machineset`, `machinedeployment`) are in the namespace of its provisioning
cluster (default `fleet-default`). For a cluster Rancher does not provision,
`etcd-snapshot` is in the namespace named by the cluster's id (`c-...`) and the
CAPI kinds are in the namespace the CAPI cluster was created in.
`clusterregistrationtoken` is in the namespace named by the cluster's id
(`c-...`). `projectroletemplatebinding` is in the project's backing namespace,
described above.

Every kind that `rancher schema` lists gets its generated verbs by these rules:

- `get` and `patch` exist for every kind that `rancher schema` lists. One
  exception: `patch clusterregistrationtoken` is refused - the kind is
  read-only. A `get` that lists objects accepts `--selector` (`-l`), a
  Kubernetes label selector the server applies (the same grammar as kubectl's
  `-l`: `app=web`, `tier!=cache`, `env in (a,b)`, `!legacy`); it is checked
  before the request and refused on a `get` of one object. With `--project` and
  `--selector` together, `get namespaces` sends the project's label selector and
  your selector as one selector that requires both, and keeps the namespaces
  whose annotation names the project; for every other kind the server filters by
  `--selector` and the CLI keeps only the objects in the project's namespaces.
  `get clusterregistrationtoken` reads through the Steve API and applies the
  selector itself to the list it gets back, as do `get` of clusters, projects,
  provisioning clusters, etcd snapshots, management nodes and namespaces when
  they read through the Steve API.
- `get` takes one or more names of the kind (`get <kind> [name...]`), and so
  does `get cloud-credential`. With two or more names it reads each name once,
  in the order typed, and returns a list of the objects in that order (the
  kind `<Kind>List`; with `-o json` the data is an array). A name given twice
  and an empty name are refused with `VALIDATION`, and so are `--wait`,
  `--for`, `--timeout`, `--selector`, `--include-system` and `--user` with two
  or more names. Two names of one object (a project as
  `<cluster id>:<project id>` and as the project id, a cluster by its display
  name and by its id) are refused the same way, after the first of them is
  read. When a name is not found, the command prints no object and fails with
  `NOT_FOUND` (exit 4): for one missing name, with the error a `get` of that
  name alone gives; for two or more, with one error that names them in the
  order typed (the first five, then a count). Any other failure, such as a
  refused read (`RBAC`, exit 6), stops the command, and its error is the only
  one shown; the names after it are not read. Under `--project`, each name
  given to `get namespaces` must be one of the project's namespaces. `patch`
  and `delete` take one name.
- The catalog kinds `clusterrepo`, `app` and `operation` (catalog.cattle.io)
  are read with `get`; a chart is installed, upgraded and uninstalled with
  `app install`, `app upgrade` and `app uninstall` (see "Installing, upgrading
  and uninstalling apps"). Each cluster
  has its own repositories, apps and operations,
  so they take `--cluster` (`local` for the local cluster); `app` and
  `operation` take `--namespace`; a `clusterrepo` is not namespaced and takes
  no `--namespace`. `patch` of each is refused with `VALIDATION` and the
  reason, before any request; `create resource` refuses a manifest of each
  (for an app, the reason names `rancher app install`); `delete` does not
  exist for them, and `rancher delete app` (or `apps`) fails with the reason,
  which names `rancher app uninstall`. The
  CLI hides an app's `spec.values`, `spec.chart.values` and `spec.info.notes`
  and an operation's `status.token` from every output. The columns follow the
  table the Rancher server returns. For `operation`, COMMAND shows the
  command's arguments joined with commas, and TARGET-NAMESPACE is the namespace
  of the pod that ran the command, where the Rancher UI's "Tgt Namespace" is
  the release's namespace.
- `management-node` is read-only: Rancher keeps one management node for each node of
  a cluster, in the cluster's namespace on the local cluster, and the drain
  commands write it (see "Draining a node"). `get management-node` takes
  `--cluster` and shows the columns NODE (the name of the node), DRAINED (the
  `Drained` condition), REQUEST (`spec.desiredNodeUnschedulable`) and WORKER.
  A Cluster Owner or Manage Nodes user without access to the local cluster reads
  the same list or object through the Steve API, because the local cluster's
  Kubernetes API responds with 403.
  The argument is the management node's id. When the argument matches no id but
  is a node's name, the error names the id; naming the id needs access to
  Rancher's local cluster. `patch` is refused with `VALIDATION` and the
  reason, before any request, `create resource` refuses a
  manifest of it, and `delete` does not exist for it: `rancher delete
  management-node` fails with the reason. The CLI hides `spec.customConfig.sshKey`.
  The group `node` and the kind `node` share a name, so `rancher schema node` shows
  the `node` group card and `rancher schema --kind node` the node kind card.
- `rancher charts --cluster <id|name>` lists the charts the ClusterRepos of one
  cluster offer, with each chart's newest version that is not a prerelease:
  Rancher serves each chart's versions newest first, and the CLI keeps that
  order and shows the first version that is not a prerelease (the first version
  when the chart has only prereleases). A prerelease is a version of the form
  `N.N.N-<label>`, three numeric parts, a `-` and a label, as in `1.0.0-rc.1`; a
  build suffix such as `+up1.2-rc` or a shorter version such as `3.1908-rc1` is
  not one. `--all-versions` lists every version in the order Rancher serves them
  and `--repo <name>` reads one ClusterRepo. The list is the Helm repository
  index Rancher serves for each ClusterRepo (the `index` link of the ClusterRepo
  in the Steve API), as Rancher filters it for the cluster: it drops the
  versions whose `catalog.cattle.io/rancher-version` or
  `catalog.cattle.io/kube-version` annotation, or whose `kubeVersion`, does not
  allow the cluster's Kubernetes version or the server's Rancher version.
  Release, `-rc` and `-alpha` builds of Rancher always filter; any other build
  skips the filtering when the `skip-helm-index-filtering` setting is `"true"`,
  its default, and then lists every version. The filter does not check the
  `catalog.cattle.io/permits-os` annotation, the
  `catalog.cattle.io/requires-gvr` annotation or the fixed namespace of a chart,
  and the CLI sends no parameter that changes the filter. A chart with the
  `catalog.cattle.io/hidden` annotation (present and not empty, whatever the
  value) is not listed by the Rancher UI; `charts` lists it, with `hidden: true`
  in JSON. A chart that is a Rancher UI extension (any of its versions has the
  annotation `catalog.cattle.io/ui-component` set to `plugins`) is left out, as the
  Rancher UI's Charts page leaves it out, whatever its other annotations say; `--repo`
  naming a repository that holds only extension charts prints an empty table. A version is deprecated when its index entry has `deprecated: true`
  or the annotation `catalog.cattle.io/deprecated` is `"true"`. The CLI decides
  per version; the Rancher UI decides per chart from its first served version.
  Deprecated versions are left out, before the version to show is picked, and so
  is a chart that has only deprecated versions; `--include-deprecated` lists
  them, with a DEPRECATED column in the table and `deprecated` in JSON. It only
  widens the list, unlike `--allow-deprecated` of the commands that change
  things. A ClusterRepo with `spec.enabled` false is skipped when `--repo` is
  not given. `--repo` reads the ClusterRepo before its index and refuses a
  missing one with `NOT_FOUND` and one with `spec.enabled` false with
  `VALIDATION` (exit code 2, not retryable): the message is `ClusterRepo
  '<name>' is disabled`, the hint is the `get clusterrepo` command that shows
  it, and the index is not read. `--repo` therefore needs `get` on the
  ClusterRepo. A `--repo` value that is not a ClusterRepo name (`a/b`, for
  example) is refused with `VALIDATION` before any request;
  `app install --repo` and `app upgrade --repo` refuse it the same way. A
  ClusterRepo name is a DNS subdomain name.
  Without `--repo`, a ClusterRepo whose index cannot be read (for example one
  that answers 503, or one with no stored index yet, which answers 500) is left
  out and named in one warning, and the exit code is 0; with `--repo` the same
  failure is the command's error. A 401 for an index is reported as Rancher
  refusing to serve it, not as a rejected credential. The repositories are read
  one after another in name order.
- The CLI hides the Helm `values` and `templateValues` of HelmOps, bundles,
  bundle deployments and ManagedCharts from every output. For a HelmOp or a
  bundle it also hides them in each item of `targets`. For a ManagedChart it
  hides `spec.values`, and `values` and `templateValues` in each item of
  `spec.targets`. For a bundle deployment it hides them in `options` and
  `stagedOptions`. A HelmOp can take values from a Secret through
  `valuesFrom`. Those values are in the Secret, not in the HelmOp. The HelmOp
  output shows only the `valuesFrom` reference.
- `etcd-snapshot` (`rke.cattle.io`) is read-only: Rancher creates one etcd
  snapshot object for each snapshot file of a cluster. `--namespace` defaults to
  `fleet-default`, the namespace of provisioning clusters in the default Fleet
  workspace. You cannot list the snapshots of all namespaces at once. For a
  provisioning cluster in another Fleet workspace, pass that workspace's name.
  For an imported cluster, or a cluster imported through Rancher Turtles, pass
  the cluster's id: `--namespace <cluster id>`. Rancher v2.15 and later creates
  etcd snapshot objects for these clusters; Rancher v2.14 creates them only for
  provisioning clusters. `--selector rke.cattle.io/cluster-name=<name>` lists
  the snapshots of one cluster. For a provisioning cluster, `<name>` is the
  cluster's name. For an imported cluster, or a cluster imported through Rancher
  Turtles, `<name>` is the cluster's id (`c-...`). `STATUS` is the
  `snapshotFile.status` that Rancher sets: "successful" or "failed". A snapshot
  that is not ready yet also shows "failed". `snapshotFile.message` gives the
  reason for "failed"; `-o wide` shows it as MESSAGE. `patch` and `create
  resource` with an ETCDSnapshot manifest are refused with `VALIDATION` before
  any request. There is no `delete` for it: `rancher delete etcd-snapshot` fails
  with `VALIDATION` and an "unknown command" message that gives the reason. The
  columns follow the Rancher UI, since the server's Table has only the Name and
  Created At columns. `rancher cluster save-etcd-snapshot` takes a snapshot of a
  provisioned cluster ([Taking an etcd snapshot](#taking-an-etcd-snapshot-of-a-provisioned-cluster)),
  and `rancher cluster restore-etcd-snapshot` restores a provisioned cluster from one
  ([Restoring a provisioned cluster](#restoring-a-provisioned-cluster-from-an-etcd-snapshot)).
  To take a snapshot of an imported cluster, create an `etcd-snapshot-save`
  ([Day-2 operations on imported clusters](#day-2-operations-on-imported-clusters)).
- `etcd-snapshot-save`, `etcd-snapshot-restore`, `encryption-key-rotation` and
  `certificate-rotation` (`operation.cattle.io`) are the objects through which
  Rancher takes an etcd snapshot of an imported RKE2 or K3s cluster, restores
  one, rotates the cluster's secrets encryption key and rotates its
  certificates. Each takes `--cluster` and lives in the namespace named by the
  cluster's id. `create resource -f` creates them after checking the cluster,
  and `patch` and `delete` check the object ([Day-2 operations on imported
  clusters](#day-2-operations-on-imported-clusters)). Rancher v2.15 and later
  serve the first three; `certificate-rotation` needs Rancher v2.16 or later,
  and a server without a kind answers `CAPABILITY_UNSUPPORTED`. The columns are
  CLUSTER, PAUSED, PHASE and STEP; the restore adds SNAPSHOT and MODE, and the
  certificate rotation adds SERVICES. The default wait is
  `condition=Succeeded`.
- `managedchart` (`management.cattle.io`) is a chart Rancher installs through
  Fleet on the target clusters: the clusters that `spec.targets` matches, except
  a cluster whose first matching target has `doNotDeploy: true`. Rancher serves
  it only when its `fleet` and `provisioningv2` features are both on; when
  either is off, a list fails with `NOT_FOUND` and the server's text, and a
  `get` of one object fails with `NOT_FOUND`, the message "managedchart not
  found: <name>" and a hint to list. `--namespace` defaults to `fleet-default`,
  the default Fleet workspace; for the local cluster pass `--namespace
  fleet-local`. The columns are CHART, VERSION and REPO from `spec`,
  BUNDLEDEPLOYMENTS-READY from `status.display.readyClusters`, the number of
  ready clusters out of the clusters desired to be ready, for example 1/2 (Fleet
  shows the same value in the BundleDeployments-Ready column of `kubectl get
  bundles`), and READY, from the `Ready` condition (`Ready` for True, `NotReady`
  for False). `patch` and `delete` of a ManagedChart, and `create resource` with
  a ManagedChart manifest, require `--yes` with `--apply`. The `create resource`
  preview warns that Rancher installs the chart on every target cluster.
  `delete` makes Rancher delete the chart's Fleet Bundle, which makes Fleet
  uninstall the chart from every target cluster, except a cluster whose first
  matching target has `keepResources: true`. The paths the CLI hides are in the
  bullet about Helm `values` above. The default wait is `condition=Ready`.
  Rancher deletes the ManagedChart that installs system-upgrade-controller on a
  cluster it provisions, on its own, when all of these hold: the cluster is not
  being deleted, `spec.rkeConfig` is set, `status.fleetWorkspaceName` is set,
  the management cluster named in `status.clusterName` exists and is connected,
  `status.clientSecretName` is set, and the Rancher settings
  `system-agent-upgrade-image` and `system-upgrade-controller-chart-version`
  both have a value. That ManagedChart is in the cluster's Fleet workspace
  (`status.fleetWorkspaceName`). Its name is
  `<name>-managed-system-upgrade-controller`, where `<name>` is the provisioning
  cluster's name, not its `c-` id. Rancher shortens that name to 48 characters
  and ends it with a hash when it is longer than 48 characters, which is the
  case for a cluster name of more than 14 characters.
- `authconfig` (Rancher's `management.cattle.io/v3` AuthConfig, not namespaced)
  lists the auth configs of the Rancher server. Before Rancher v2.16 the list
  holds one auth config for every auth provider Rancher supports, most of them
  disabled and never configured. From v2.16 it holds the local auth config and
  the ones that were configured. ENABLED says which ones users can log in with.
  It is read-only. The columns are TYPE, ENABLED, ACCESS-MODE,
  ALLOWED-PRINCIPALS (the number of `allowedPrincipalIds`) and CLEANUP; `-o
  wide` adds DISPLAY NAME and DESCRIPTION. TYPE is the kind of auth provider,
  for example `githubConfig`. On Rancher v2.16 a client names an auth config
  with the `configName` it sends when it configures an auth provider. The name
  can therefore differ from the name of the auth provider, and TYPE always tells
  you which auth provider it is. Before v2.16 an auth config has no display name
  and DISPLAY NAME is empty. An empty ACCESS-MODE is the same as `unrestricted`:
  any user the auth provider authenticates can log in. CLEANUP is the
  `management.cattle.io/auth-provider-cleanup` annotation: when it is `unlocked`
  on a disabled auth config, Rancher deletes the users, tokens and role bindings
  of that auth provider. The argument is the auth config's id (the NAME column),
  not the display name. A display name that belongs to one auth config fails
  with `NOT_FOUND`, and the message names its id. A display name that belongs to
  several fails with `NOT_FOUND` and lists their ids in `data.error.candidates`.
  The CLI hides the fields that hold credentials: `clientSecret`, `privateKey`,
  `applicationSecret`, `serviceAccountPassword`, `spKey`, `oauthCredential`,
  `serviceAccountCredential`, `additionalClientIds` and
  `openLdapConfig.serviceAccountPassword`. It also hides every string value that
  starts with `cattle-global-data:`, wherever it appears in the object. When
  Rancher moves a value into a Secret, it stores the namespace and name of that
  Secret in place of the value. The
  `kubectl.kubernetes.io/last-applied-configuration` and
  `objectset.rio.cattle.io/applied` annotations are hidden too. The CLI hides
  these values in get output in every `-o` format and in the table cells. It
  does not hide them in the `--wait` and `--for` messages, which print the
  condition message the server sent. `patch` and `create resource` with an
  AuthConfig manifest are refused with `VALIDATION` before any request. There is
  no `delete` for it: `rancher delete authconfig` fails with `VALIDATION` and an
  "unknown command" message that gives the reason.
- `delete` exists only for kinds where deleting an object makes sense. Rancher
  settings and feature flags (`setting`, `feature`), role templates and global
  roles (`roletemplate`, `globalrole`), and objects a controller creates and
  manages (Fleet bundle deployments, CAPI machines) are not deletable. Deleting
  a GitRepo or a HelmOp deletes its bundles and their bundle deployments, which
  uninstalls what they deployed (the workloads of a GitRepo, the chart of a
  HelmOp) from every target cluster; lowering a machine
  pool's node count with `cluster scale` deletes machines; deleting a
  provisioning cluster deletes its Fleet cluster and CAPI cluster. Fleet bundles
  and cluster groups have no `delete` in this CLI either, and neither do Fleet
  workspaces (`fleet-workspace`): deleting one deletes its namespace and
  everything in it. The `cluster` kind
  (management.cattle.io) cannot be deleted either; to delete a cluster, use
  `delete provisioning-cluster`. `delete user` is destructive (requires
  `--yes`): it deletes the User object, and Rancher's controllers then delete
  the user's role bindings (cluster role template bindings, project role
  template bindings, global role bindings).
- `delete project` is destructive and lists the project's namespaces before it
  deletes anything. It reads them on the project's cluster: from the namespace
  list narrowed by the project label or, if Rancher refuses you that list (as it
  does a project owner), from the namespaces the Steve API lists for you; either
  way the project's namespaces are the ones whose annotation names the project.
  Rancher deletes the project's namespaces that have the
  `field.cattle.io/creatorId` annotation, with everything in them, and keeps the
  others, removing the project annotation from each; it also deletes the
  project's role bindings and project-scoped secrets. The dry-run preview and
  the result carry the list in `data.objects`: one item per namespace with
  `kind`, `name`, `outcome` and, for a failure, `code` and `message` (a `not
  deleted` item gives its reason in `message`). Text output shows at most five
  names per outcome and a count of the rest; JSON carries every item. Without
  `--delete-namespace` the outcomes say what Rancher will do: `rancher deletes`,
  `rancher keeps`, `being deleted` (the namespace already has a deletion
  timestamp or the Terminating phase) and `unknown` (you cannot get the
  namespace, which hides its `field.cattle.io/creatorId` annotation). The CLI
  deletes a namespace only when you list it with `--delete-namespace`. If the
  namespaces cannot be read, the dry-run warns and the delete goes on. When a
  namespace is kept, the dry-run sends one `SelfSubjectAccessReview` to the
  project's cluster (verb `get`, resource `namespaces`, no name); if the cluster
  denies it, you can get namespaces only through your project, and a warning
  names the kept namespaces you will not be able to get after the delete. A
  failed review gives no warning. `--delete-namespace <name>`, given once per
  namespace, deletes the namespaces that you list, then the project. The list
  has every namespace of the project that the command deletes. It may also have
  namespaces of the project that are being deleted, and nothing else. The order
  does not matter. The caller names what is deleted, because the namespaces of a
  project can change between the preview and the apply. Each run, `--dry-run`
  included, compares the list with the namespaces it reads. When they differ,
  the command is refused with `CONFLICT` (exit 5, not retryable) before it sends
  anything that changes the server. `data.error.details` has `notGiven` (the
  namespaces the list lacks) and `givenNotDeleted` (each listed name with its
  `reason`). Each is sorted and cut to 10 entries, and `notGivenTotal` and
  `givenNotDeletedTotal` give the full counts. The `hint` is the `--dry-run`
  with every namespace that the command deletes or waits for, in name order.
  When the project has no such namespace, the hint is the plain `--dry-run`, the
  one without `--delete-namespace`. The message says to delete the project
  without `--delete-namespace`. A hint longer than 30000 characters is left out.
  The message then gives the number of namespaces and the command that lists
  them, `rancher delete project <id> --cluster <c> --dry-run -o json`. It also
  says that you can delete the project without `--delete-namespace`, or delete
  the namespaces one by one first. A name given twice is refused with
  `VALIDATION` (exit 2). Each namespace the command will delete gets a
  server-side dry-run delete first; the namespaces left alone, described next,
  get none. The command is refused before anything is deleted if the server
  refuses a dry-run delete or reading the project's namespaces fails. It is also
  refused, whatever the list, when you cannot read a namespace of the project in
  full. This does not apply to a namespace that is being deleted, or one that
  Kubernetes or Rancher never deletes. Namespaces already being deleted are
  listed and get no delete. Kubernetes never deletes `default`, `kube-system`
  and `kube-public` on any cluster. Rancher never deletes `local` and
  `fleet-local` on the local cluster. They are listed as `not deleted` with that
  reason, and a list that has one of them is refused. The command deletes the
  namespaces one at a time, in name order, each with the resourceVersion it was
  read with. It then waits until every namespace it deleted, and every namespace
  that was already being deleted, is gone. Before it deletes the project, with
  or without the wait, it reads the project's namespaces again, as the first
  read did. It stops, keeping the project, if it finds one that is not being
  deleted. It does not stop for one that it deleted or waited for, or one that
  Kubernetes or Rancher never deletes. When it stops, the error is `CONFLICT`.
  `data.error.details.objects` lists each namespace that stopped it as `not
  deleted` and the project as `not attempted`. The hint is the `--dry-run` with
  the namespaces of the project then, or the plain `--dry-run` when you cannot
  read one of them in full. A failed second read keeps its code, and its hint is
  the plain `--dry-run`. Otherwise the command deletes the project and waits
  until the project and its backing namespace are gone, all within one
  `--timeout`. A window remains between the second read and the moment Rancher
  removes the project. Rancher deletes a namespace that is added to the project
  in that window when it has the `field.cattle.io/creatorId` annotation. For a
  caller who reads the namespaces through the Steve API, the window starts
  earlier, by the delay of the Steve cache. The CLI cannot close the window.
  `delete project` without `--delete-namespace` is unchanged. With
  `--delete-namespace` the outcomes are `will be deleted` (dry-run), `deletion
  started`, `deleted` (the command saw the object gone after its own delete),
  `already gone` (the namespace was gone when the delete was sent), `not
  deleted`, `being deleted` (a namespace that was already Terminating: the
  command does not delete it again and waits for it; the result still says
  `being deleted` after it is gone), `failed`, `unknown` (the delete was sent
  and the server did not say whether it applied it) and `not attempted`; the
  project comes last in the list. If a namespace delete fails, the command stops
  and does not delete the project. The error carries the failing call's code.
  `data.error.details.objects` holds every item with its outcome. The hint is
  the `--dry-run` with the namespaces that remain. If the wait for a namespace
  ends with an error (a timeout, an interrupt, `AUTH` or `TLS_TRUST`), the
  command sends no project delete. The message says the project was kept. The
  hint is the `--dry-run` with the namespaces that are not known to be gone,
  starting with the one whose wait failed. `AUTH` and `TLS_TRUST` are the
  exception and keep their own hint. For `AUTH` it is `rancher auth login`. For
  `TLS_TRUST` it is the read of the project, and the message says how to trust
  the certificate. Their message ends with "; the project was kept; once that is
  fixed, the plain --dry-run lists the namespaces that remain".
  `data.error.details` has `committed`, `resourceKind` `project`, `resourceName`
  and `recovery` (`rancher get project`) beside `objects`, which lists the
  project as `not attempted`. When the project changes while its namespaces are
  being deleted, the project delete is retried up to three times with the new
  resourceVersion if only its used resource quota
  (`spec.resourceQuota.usedLimit`) and its status changed; any other change, or
  a fourth conflict, is `CONFLICT` and the project is not deleted. The wait for
  the namespaces can last up to `--timeout` after the dry-run preview read the
  project. The project can change in that time too. A change other than its used
  resource quota and its status ends with `CONFLICT`. The project is not
  deleted, and its namespaces are deleted or being deleted. The command in the
  hint previews the delete of the project. With `--wait=false` the hint is the
  `--dry-run` with the namespaces whose deletion started or that were being
  deleted, when there are any.
  The result's `kind` stays `ProjectDelete`; its `data` has the fields
  `deleted`, `waited` and `objects`. The first line is `project/<id> deleted`
  when the command saw the project and its backing namespace deleted, else
  `project/<id> deletion started`. The first line also says `deletion started`
  with `--wait=false`, or when the server refused (403) a read during the wait.
  The project's item in `data.objects` says `deleted` once the command saw the
  project gone. If the server refused the read of its backing namespace, the
  item says `deleted` and the first line says `deletion started`. When the wait
  for the project or its backing namespace ends with an error,
  `data.error.details` has `committed`, `resourceKind`, `resourceName` and
  `recovery` of that object beside `objects`.
- `user`, `project`, `roletemplate`, `globalrole`, `nodedriver`, `authconfig`
  and `management-node` take the object's id as the argument, named `id` in help
  and the schema: the NAME column of `get`, not the username, display name or
  node name. When `get`, `patch` or `delete` finds no object with the id you
  typed, and the text you typed is exactly the username, display name or node
  name of an object, the error message says
  which id that is, the object is listed in `data.error.candidates`, and the
  hint is `rancher get <kind> '<id>'`; several objects with that text stay
  `NOT_FOUND` with every candidate listed. The lookup is one more read, made
  with your permissions and a 10 s limit, only after the first read finds no
  object; any failure leaves the original error. The CLI only reports a match;
  it never runs the command again with that id. A project is looked up among the
  projects you can read on the cluster that `--cluster` selects, and also after
  Rancher refuses the read (RBAC), because a project member's role allows
  getting a project only by its id. The error keeps its code; its message,
  candidates and hint change only when the lookup finds a match. `get cluster`
  and `patch cluster` take an id or a display name.
- `create` has a dedicated command for kinds such as `project`, `namespace`,
  `secret`, `token`, `kubeconfig` and `cluster`; `create resource -f` covers any
  supported kind from a manifest, except a token or a kubeconfig: `create
  token` and `create kubeconfig` create those and show the value once. A
  manifest of a kind where Rancher acts on the object as soon as it exists
  (ManagedChart) gets a warning in the preview that says what Rancher does.
- `create secret` takes values from `--from-literal key=value` pairs, which are
  on the command line and comma-separated (a value with a comma is refused), and
  from `--from-file [key=]path`, which can be repeated and keeps them off the
  command line. `--from-file` is kubectl's flag of `create secret generic`: the
  key is the last element of the path when you leave out `key=`, a key must be
  one a Secret can hold, a key and a path cannot contain `=` (give such a file
  on stdin), and the Secret keeps the bytes of the file as they are in `data`,
  a final newline and a byte order mark included; the preview warns of a file
  that starts with a UTF-8 or a UTF-16 mark (Windows PowerShell 5.1 writes a
  UTF-16 file with `>`), and the value of a UTF-16 file is its UTF-16 bytes.
  `--from-file key=-` reads stdin once, with every UTF-8 byte order mark at the
  start of stdin dropped, and a UTF-16 mark kept and warned of as in a file; it
  is refused when stdin is a terminal, or is empty once the UTF-8 marks are
  dropped, and it needs a key. A path that is the stdin of the command (such as
  `/dev/stdin`, or the file stdin was redirected from; on Windows only that
  file) is read as stdin is, once; a device such as `/dev/null` is read as a
  file, even when stdin is that device. A file that is a terminal is
  refused, and so is a file or stdin of more than 1 MiB, the size limit of a
  Secret; the CLI reads no more than that. Unlike kubectl, a directory is
  refused and a comma is part of a path. Unlike
  `create cloud-credential`, which splits at the first `=`, `create secret`
  refuses a second one, as kubectl does. A refusal names the argument by its
  position and never repeats it, and a file that cannot be read is named by
  its position and the reason the operating system gives (the reason differs by
  platform), never by its path: the argument may be a pasted secret. The
  position is counted from 1, in the order the `--from-file` flags were
  typed; for example, `the 2nd --from-file cannot be read: <reason>`. What a
  file holds is in no refusal the CLI writes; a refusal of the server is shown
  as the server wrote it, and the server can quote a character of a value it
  finds invalid (a `kubernetes.io/dockerconfigjson` Secret whose file is not
  JSON). A key given twice, by two files or by a file and `--from-literal`, is
  refused. The files are read after the cluster and the project are found. The
  preview shows `<redacted>` for every value.
- `create secret --from-env-file path` reads `KEY=value` lines, as `kubectl create
  secret generic --from-env-file` does, and stores each value in `data` as its
  bytes. It can be repeated, and the files are read in order. It cannot be
  combined with `--from-file` or `--from-literal`. A line is split at its first
  `=`: the key is the text before it and the value is everything after it;
  quotes, trailing white space and a `#` stay in the value; there is no
  `export`, expansion or escape. White space at the start of a line is dropped,
  and a blank line and a line that starts with `#` are skipped. Every line must be
  UTF-8 text, a comment line too. A UTF-8 byte order mark at the start of the
  first line is dropped, and a UTF-16 file is refused. CRLF line ends read as LF.
  A key must be valid as a Secret key and as a variable name (up to 253 letters,
  digits, `-`, `_` or `.`, not starting with a digit), and a key given twice, in
  one file or in two, is refused. Unlike kubectl, `--from-env-file` with a path of `-`
  reads stdin once, with every UTF-8 byte order mark at its start dropped (refused when stdin
  is a terminal, or is empty); a line with no `=` is refused, where kubectl takes
  the value from the variable of that name in its own environment, because this
  command reads no environment; the preview warns of a value in quotes, which
  kubectl stores with its quotes and does not warn of; and a line of more than
  64 KiB is read, where kubectl stops reading the file at that line without an error. A
  file or stdin of more than 1 MiB is refused, and a file with no key gets a
  warning. A refusal says which argument it is about by its position and which
  line by its number, counted from 1 over every line of the file, and never
  repeats a path, a key, a value or the text of a line. The files are read after
  the cluster and the project are found. The preview shows each key as a `/data/<key>`
  path and `<redacted>` for every value; the result shows no value.
- Rancher role bindings (`projectroletemplatebinding`,
  `clusterroletemplatebinding`, `globalrolebinding`): prefer `grant`/`revoke`,
  which resolve the subject, detect duplicates and report partial failures. The
  generated verbs are for working from manifests or with declarative tools;
  `get projectroletemplatebindings --project <p> --cluster <c>` lists the
  bindings of a project.
- `role`, `rolebinding`, `clusterrole` and `clusterrolebinding` are the
  Kubernetes RBAC objects of one cluster (rbac.authorization.k8s.io/v1). Read
  them with `get` and `--cluster` (`local` is the local cluster). `role` and
  `rolebinding` take `--namespace` and `--project`; the other two are not
  namespaced. The columns come from the server's Table: NAME, ROLE and AGE for a
  RoleBinding or ClusterRoleBinding, with USERS, GROUPS and SERVICEACCOUNTS
  under `-o wide`, and NAME and CREATED AT for a Role or ClusterRole. Get
  output hides the `kubectl.kubernetes.io/last-applied-configuration` and
  `objectset.rio.cattle.io/applied` annotations. `patch` and `create resource`
  with a manifest of one of them are refused with `VALIDATION` before any
  request, and there is no `delete` (`rancher delete role` fails with
  `VALIDATION` and an "unknown command" message that gives the reason). To
  change the access Rancher grants, use `grant` and `revoke`, which manage the
  Rancher role bindings listed above. Completion offers only names made of
  letters, digits, `.`, `_`, `-` and `+` that do not start with `-` or `+`.
  Type any other name, such as `system:node` or `oidc-user@example.com`, in
  full.

`rancher schema <kind>` shows the verbs of one kind: available (with contract
and stability), refused (with the reason), or not available (with the reason).
Every kind has a `create` verb. When it is `available`, its note says how to
create an object of the kind: the dedicated commands that create one, when
there are any, then the `create resource -f` command for a manifest, with the
flags the kind needs. For a kind whose objects Rancher, Fleet, Kubernetes or
Cluster API create, the note starts with what creates them; for a kind whose
`create resource` preview always carries the same warning, the note ends with
the warning. The Project warning about the creatorId annotation is not in the
note. It appears only when the command cannot set the annotation and the
manifest does not opt out.
An `available` `create` verb does not mean that a `create <kind>` command
exists (there is no `create deployment`). When it is `refused`, `create
resource` refuses a manifest of the kind and the note says what to use
instead. `rancher schema create <kind>` and `rancher create <kind>`, for a
kind with no such command, fail with `VALIDATION`; the message has the note of
the kind's `create` verb and the hint is the `rancher schema` command to read
next. `rancher schema delete <kind>` and `rancher delete <kind>`, for a kind
that cannot be deleted, fail the same way with the note of its `delete` verb.
`rancher schema get <command>` (`schema get grant`, `schema get create
namespace`) fails the same way, with `rancher schema <command>` as the hint.

`feature` (Rancher's `management.cattle.io/v3` Feature flags) is one of those
generated kinds - not deletable, sensitive (`patch feature` flips a flag and
requires `--yes`). Its main fields (`spec.value`, `status.default`,
`status.lockedValue`) can be true, false or unset (an unset `spec.value` means
"follow the default"), and a table cell can hide which of the three applies; use
`-o json` to read a feature's actual state.

`nodedriver` (Rancher's `management.cattle.io/v3` NodeDriver resource - the
server side of `create cluster`'s node-driver mode) is a generated kind that is
mostly read-only: not deletable, sensitive (`patch nodedriver` activates or
deactivates a driver for all of Rancher and requires `--yes`). `get nodedrivers`
lists NAME, DISPLAY NAME, ACTIVE and BUILTIN.

On a Rancher older than 2.14 (the CLI's supported minimum), the generated `get`,
`patch` and `delete` of `token` and `kubeconfig` fail with `NOT_FOUND` (the
message includes `requires Rancher >= 2.14, the supported minimum`) and point to
`auth list-tokens` for tokens and to the default exec-credential mode of
`rancher kubeconfig` for kubeconfigs. These two kinds are registered with an
empty API version, which the CLI resolves through discovery when the command
runs, as it does for the CAPI kinds. You can do the same operations with kubectl
on these two kinds: `kubectl get/create tokens.ext.cattle.io` /
`kubeconfigs.ext.cattle.io`. A standard user needs `--validate=false`, because
kubectl falls back to reading the CRD schema for validation, which requires list
permission that most users lack. The CLI adds authentication with your stored
login (or `RANCHER_CLI_TOKEN`), the conversion of `--ttl` (a duration) to the
unit of `spec.ttl` (milliseconds for a token, seconds for a kubeconfig), and
showing the created secret only once. `create token` and `create kubeconfig`
set the label `cli.rancher.io/request-id` on the object they send, with a
random value made for each run and shown in the preview. It is there for one
case: after a create whose response was lost, the error names the `get
--selector` list that finds exactly that object. The label is not proof that the CLI created
an object: anyone who can create a token or a kubeconfig can set it, and the
CLI never reads it.

`oidcclient` (Rancher's `management.cattle.io/v3` OIDCClient - the server side
of the embedded OIDC provider) is the first generated kind that requires a
Rancher Prime capability (feature `oidc-provider`): `rancher schema oidcclient`
and `--help` say so. On a server where the feature is explicitly disabled, the
verbs refuse with `VALIDATION` and a message that says the feature is disabled,
on every edition, before the verb makes any read or server-side dry-run of its
own; `PRIME_REQUIRED` (exit 9) is used only for a Rancher Prime feature on a
server whose edition cannot enable it. Sensitive (`patch oidcclient` requires
`--yes`): `patch` can set the same client secret annotations that the dedicated
commands `create oidc-client` and `oidc-client
add-secret|rotate-secret|remove-secret` protect with confirmation, waiting and a
secret shown once; prefer the dedicated commands. Deleting a client also deletes
its Secret (Kubernetes garbage collection through an owner reference,
independent of the `oidc-provider` controller), which invalidates every client
secret at once.

### Field ownership

Every create, update and patch request the CLI sends to a Kubernetes API sets
the field manager to `cli.rancher.io`, including the ext Token create and the
access review requests. For an object the CLI creates or changes, the managed
fields (`kubectl get <kind> <name> -o yaml --show-managed-fields`) show which
fields the CLI wrote. Rancher's token API does not keep the request's field
manager: the managed fields of an ext Token show `rancher`, and the access
review requests are not stored. The field manager has no version in it; it stays
the same across releases and binary names.

A delete carries no field manager: Kubernetes has none for deletes. Requests
to Rancher's own endpoints (login, logout, the Norman token API) are not
Kubernetes writes and have none.

`patch` reads the object's managed fields before it changes anything. When a
field the patch changes is owned by a manager that applies it (server-side
apply, as Flux and Argo CD do), the dry-run preview carries a warning naming
that manager: it may put the old value back on its next reconcile. Fields owned
by managers that merely updated them (Rancher's controllers, `kubectl edit`) are
not flagged. The warning is informational; it never blocks the patch. A patch
operation whose `path` (or `from`) is `/metadata/managedFields` or
`/metadata/resourceVersion`, or anything under them, is refused with
`VALIDATION`; so is a replace of `/metadata` or of the whole object whose value
carries them. A merge patch (`--type merge`) that sets or removes either field
is refused the same way. The server sets both fields; the CLI always sends them
back exactly as fetched.

`patch` reads the object before it updates it: your role needs `get` as well as
`update` on the resource. When the Kubernetes authorizer refuses that get, the
command returns the `RBAC` error (exit 6) before any write, with the hint `this
patch reads the <kind> first; your role needs permission to get <resource> as
well as update` (the resource with its group, for example
`clusters.provisioning.cattle.io`); `patch cluster` keeps the hint `rancher
inspect cluster <name>` that every refused get of a management cluster has.

The commands that change a provisioning cluster (`cluster scale`, `cluster
set-autoscaling`, `cluster clear-autoscaling`, `cluster pause-autoscaling`,
`cluster resume-autoscaling`, `cluster save-etcd-snapshot`, `cluster
restore-etcd-snapshot`, `cluster rotate-certificates`, `cluster rotate-encryption-keys`, `cluster upgrade`, `cluster set-upgrade-strategy`), the `oidc-client` secret commands and `project
add-namespace`, `project move-namespace` and `project remove-namespace` read their object first in the
same way, and their hint starts `this command reads the <kind> first`. The hint
of `cluster upgrade` and `cluster set-upgrade-strategy` names only `get`: for an
imported cluster they write its management cluster, not the provisioning cluster
they read. For an imported cluster they also read its management cluster through
the Steve API; a refusal of that read says `you cannot read cluster <id>` and
has the hint `rancher access clusters`.

`patch cloud-credential` and `delete cloud-credential` read the credential first
(by its id, when the list of Secrets is refused or does not have it); the hint is
`this command reads the cloud-credential first; your role needs permission to
get secrets as well as update` (patch) or `... as well as delete` (delete).
After a 403 to the list, they list the credentials through the Steve API. A
value that is not in that list and that Rancher refuses to read ends with
`NOT_FOUND`. With `--apply` they read the credential again by its id just before
they write, and a refusal of that read has the same hint.

The hint of a command that reads another object before the one it acts on names
only `get`. `create secret --project`, and `get`, `patch`, `delete`, `grant` and
`revoke` with `--project` for a project's role bindings, read the project; the
hint is `this command reads the project first; your role needs permission to
get projects.management.cattle.io`. `create cluster` reads the cloud credential
it uses; the hint is `this command reads the cloud-credential first; your role
needs permission to get secrets`.

Every `diff[].path` a dry-run reports (in `-o json` and in the default text
output) is an RFC 6901 JSON Pointer - `~1` for a literal `/` and `~0` for a
literal `~` inside a key; a domain-prefixed label or annotation key therefore
renders as one escaped segment. The string is usable verbatim as the `path` of a
JSON Patch operation.

A create's dry-run lists the fields the command sends, one entry per field,
with `from` null; it does not list the server's defaults. The fields that
name the object (`apiVersion`, `kind`, `metadata.name`,
`metadata.generateName`) are in the headline, not the list, and a create that
sets nothing past its name has no `diff`. In the diff of a preview, `from` is
left out when the CLI did not read the stored value, and is null when the field
had no value; the default text render shows `(stored value not read)` in place
of `from` when it is left out. In the default text render a map or list value
prints as compact JSON. A value that is hidden shows `<redacted>` in `from` or
`to`, and a side that has no value stays null.
The `--apply` result of a mutating command in json, yaml and template leaves
out the same values. The exceptions are the commands that show a secret once on
purpose: `create token`, `create oidc-client`, `oidc-client add-secret` and
`oidc-client rotate-secret`. `create kubeconfig` prints its kubeconfig, after
a header that names its tokens and when they expire (the kubeconfig's creation
time plus its ttl; each token's own expiry can be a few seconds later), and
accepts only table output. `get` in json, yaml and template leaves out the same
values, except that `get secret` shows `data` and `stringData`. kubectl with a
kubeconfig from `rancher create kubeconfig` shows a value the server returns
on a read.

`patch <kind>` takes an RFC 6902 JSON Patch (an array of operations) by default,
and an RFC 7386 JSON merge patch (an object) with `--type merge`. In a merge
patch, every list you include replaces the whole list in the object; kubectl's
default strategic merge patch merges some lists by key, and the CLI does not
support strategic merge patch. When a merge patch removes entries of a list
the object has, the dry-run preview carries a warning naming the list. A path
(and a from of move or copy) in a JSON Patch must be empty or start with /, as
RFC 6901 requires; the patch is refused before the object is read otherwise.
The path of a move or copy cannot be empty; to replace the whole object, use
replace with an empty path.

`--patch-file -` reads the patch from stdin. It drops every byte order mark at
the start of stdin (Windows PowerShell 5.1 sends one before piped text, and two
when `$OutputEncoding` is `[System.Text.Encoding]::UTF8`), and at the start of a
file given to `--patch-file`.

A manifest or a patch file that cannot be read is refused with `VALIDATION`:
`--filename cannot be read: <reason>` for `create resource -f` (long form
`--filename`), and `--patch-file cannot be read: <reason>` for `patch`, or
`cannot read stdin for --filename` and `cannot read stdin for --patch-file` when
`-` names stdin. The text never has the path, which may be a pasted secret. The
reason is the one the operating system gives and differs by platform.

An operation of a JSON Patch that does not apply to the object (no value at the
path, a failed `test`, an index past the end of a list) is refused with
`VALIDATION` after the object is read and before anything is sent. The message
names the operation when it can, by its number, counted from 0, and its name,
then the path and what to check. The refusal of a patch that replaces the whole
object with a value that is not an object, and the fixed sentences for a merge
patch and for a failure with no known operation, name no operation.

## Cluster provisioning

Rancher's provisioning model (node drivers, machine pools, imported and custom
clusters) is documented in the
[Rancher Manager documentation](https://ranchermanager.docs.rancher.com/how-to-guides/new-user-guides/launch-kubernetes-with-rancher).

Node-driver clusters take a machine config plus a cloud credential. Two
prerequisites before the example below: a cloud credential must already
exist (`rancher create cloud-credential` creates one, see
[Cloud credentials](#cloud-credentials); `rancher get cloud-credentials` lists them,
and its NAME column is the id, `<credential-id>` below),
and the Kubernetes version must be one the server accepts
(`rancher get kubernetes-versions` lists them - substitute it for
`<supported-version>`):

    rancher create machine-config digitaloceanconfig web-pool \
      --region sfo3 --size s-2vcpu-4gb --image debian-13-x64 --apply
    rancher create cluster web \
      --machine-config digitaloceanconfig/web-pool --cloud-credential <credential-id> \
      --k8s-version <supported-version> --etcd --controlplane --worker --apply
    rancher get cluster web --wait --timeout 15m
    rancher kubeconfig --cluster web > web.yaml

`--wait` on `get <kind>` applies the kind's default wait condition; for
clusters that is `condition=Ready`. `--for <condition>` on its own also
starts the wait; `--timeout` on its own waits for the kind's default wait
condition, and a kind with none refuses it and asks for `--for`. An
authentication (`AUTH`) or certificate (`TLS_TRUST`) failure of a request ends
the wait at once with that error, and so does `NOT_FOUND` (exit 4); any other
error of a request is retried, and a timeout names the last one (`last error:
<CODE>: <message>`). The commands that wait on an OIDC client (`create
oidc-client` and `oidc-client add-secret|rotate-secret|remove-secret`) follow
the same rule.

The wait of `get <kind>` watches the object and sees a change within a
fraction of a second. The wait lists the object by name, watches it from the
list's resourceVersion for about a minute, then lists again. The wait needs the
`list` and `watch` permissions to be fast; with `get` alone, when the server
refuses a List or a watch, or when a List has no resourceVersion or holds more
than one item, it polls with a GET every 5 seconds. A refused List or watch
counts as one of the requests: when the List is refused, the second GET comes 10
seconds after the first; when the List works and the watch is refused, the
first GET comes 10 seconds after the List. A user who has only `get` on the
object always polls, with one refused List first; Rancher's cluster member role
on the management Cluster is such a user. A change of permission or a revoked
token is noticed at the next cycle, within about 70 seconds. An `AUTH` error
from the List or the watch may name `list` or `watch` where an error from a Get
names `get`. The commands that wait on an OIDC client watch the object the same
way, with a poll interval of 2 seconds instead of 5 and a default timeout of 60
seconds; with `get` alone they poll every 2 seconds, and the second GET comes 4
seconds after the first request.

Waiting for deletion: `delete <kind>` waits until the object is gone unless
`--wait=false` is given; the one other exception, the token this command uses,
is below. The object is gone when a read of it responds `NOT_FOUND`, a watch
reports it deleted, or an object with the same name has a different uid from the
deleted one (a new object took the name). An object that still exists is not
gone, even with a `metadata.deletionTimestamp` (Terminating); when the command
read no uid before the delete, only `NOT_FOUND` or the watch ends the wait. The
wait reads the object as the wait of `get <kind>` does, from the moment the
server accepts the delete request. `--timeout` is a positive duration, `5m` by
default, and is one time limit for all the objects the command waits for.
`--wait=false` returns once the server accepts the request, and the first line
says `deletion started` instead of `deleted`; `--wait=false` with `--timeout` is
refused. With `-o json`, `data.waited` is `true` only when the command saw every
object deleted. A timeout (exit 1), an interrupt (exit 130), or an
authentication (`AUTH`, exit 3) or certificate (`TLS_TRUST`, exit 10) failure
after the server accepted the delete request is an error that is not retryable.
Its `data.error.details` say the deletion was requested (`committed: true`) and
name the object (`resourceKind`, `resourceName`) and a `rancher get` command
that reads it (`recovery`). The next step is that read, not a second delete;
after an `AUTH` error, log in again before the read (if `RANCHER_CLI_TOKEN`
holds the token this command uses, set it to another token or unset it).
Deleting the ext token this command uses ends with an `AUTH` error after the
delete, with the committed details, because before the delete the command does
not check whether the token to delete is the ext token it uses. When the server
refuses (403) a read of an object the command read before the delete, the wait
for that object ends: the result says `deletion started` with a warning that
your access ended after the request and the deletion is not confirmed, and
`data.waited` is `false`. A project owner's access ends when Rancher deletes the
project, which ends the owner's wait this way. Deleting the token this command
uses (from a login or `RANCHER_CLI_TOKEN`) does not wait when Rancher marks it
as derived, since the server refuses every read made with a deleted token: the
result says `deletion started` with a note to log in again (or, if
`RANCHER_CLI_TOKEN` holds the token, to set it to another token or unset it).
With the wait on, `delete project` also reads the project's backing namespace on
the local cluster before the delete (`status.backingNamespace`, else the project
id) and waits for it too when it can read it, with or without
`--delete-namespace`; when that read is refused (403) it does not wait for the
namespace, warns, and `data.waited` is `false`. Any other server or network
error on that read stops the command before it sends the delete, and fails a
`--dry-run` the same way; nothing that changes the server is sent. With
`--delete-namespace` the command waits for the namespaces and then for the
project, as described under `delete project`; `--wait` and `--timeout` work as
for every other delete, and `--wait=false` skips the wait and the read of the
backing namespace.

When the Kubernetes authorizer refuses you permission to get the object (your
role grants `delete` and not `get`), the command still deletes it: the dry-run
delete carries no precondition, and the delete carries a uid precondition with
the uid in the response to the dry-run delete. It fails if the object
was deleted and created again after the preview, and not if the object changed.
The dry-run preview has `uid`, no `resourceVersion` and `conflictDetection`
false, with a warning that says so. The command does not wait: the result says
`deletion started` with the warning
`you cannot get <kind> <name>; the command does not
wait for it` and `data.waited` is `false` (with `--wait=false`, no warning). A
409 on that delete that says the uid is not the object's is `CONFLICT` (exit 5),
not retryable: the object was deleted and created again after the preview,
nothing was deleted, and the hint is the same delete with `--dry-run`, to
preview the object that has the name now. `delete project`, `delete token`,
`delete kubeconfig` and the deletes of the four day-2 operations
(`etcd-snapshot-save`, `etcd-snapshot-restore`, `encryption-key-rotation`,
`certificate-rotation`) read the object before they delete it, and so does the
delete of the token this command uses: when you cannot get it they
return the `RBAC` error (exit 6), whose hint names the missing verb. The uid
holds within one invocation only: a later `--apply` run sends the uid of its
own dry-run delete, not the one an earlier `--dry-run` run showed.

`rancher kubeconfig` prints one context through the Rancher proxy and, when the
cluster has the Authorized Cluster Endpoint enabled and the
multi-cluster-management feature is on, the Authorized Cluster Endpoint contexts
Rancher's own kubeconfig carries: `<profile>-fqdn` when the endpoint names an fqdn
(its `caCerts` as the CA), else one `<profile>-<node>` per control-plane node at
`https://<address>:6443` with the cluster's CA; every context uses the one user
whose `exec` block runs the plugin. The fqdn context, else the first Ready node,
is current; with no Ready node the proxy stays current. For a caller who cannot
get the local cluster, the command reads the feature through the Steve API when
the Kubernetes API responds with 403. When the endpoint has no fqdn, it reads
the nodes the same way. A control-plane node that you have no permission to get
has no context in the file. When the Authorized Cluster Endpoint contexts cannot
be derived (the feature off or unreadable, the nodes not readable, no
control-plane node with an address, a malformed CA or address) the proxy-only
file is printed and one stderr notice says why; when Rancher refuses the
credential (401) at any of those reads, the command fails with `AUTH` (exit 3)
and prints no file. The `exec` block then sets
`provideClusterInfo`, which tells the plugin which endpoint kubectl is about to
use. A cluster token the plugin has just created is accepted by the Authorized
Cluster Endpoint only after Rancher has synced it there. The plugin therefore
waits up to ten seconds until that endpoint accepts the token (it sends a
SelfSubjectReview; a Forbidden answer counts as accepted, a 401 does not), and
records in its cache that this endpoint accepts it. If the wait times out, the
plugin returns the credential with a warning that names the proxy context as the
fallback. If you cancel, the plugin revokes the token it created. There are two
limits. First, the plugin needs Rancher to create or refresh the token; an
Authorized Cluster Endpoint context therefore keeps working while Rancher is
unreachable only until the cached credential expires. Second, the identity the
Authorized Cluster Endpoint sees has only the user and `system:authenticated`,
without the `system:cattle:authenticated` group and the `principalid` and
`username` extra attributes the proxy adds; a binding on the groups the proxy
adds therefore gives different access on the two paths.

The `exec` block records the config directory and the credential store the
kubeconfig depends on. Its `env` sets `RANCHER_CLI_CONFIG_DIR` to the config
directory `rancher kubeconfig` ran against, absolute, the default included, and
`RANCHER_CLI_CREDENTIAL_STORE` to the empty value when that directory's config
file sets `credentialStore`, else to the value set when it ran (or empty);
kubectl adds the `exec` block's `env` after its own environment; the plugin
therefore opens that directory and credential store from any shell or working
directory. The file therefore works for this user on this machine only, and
every run says so on stderr. If a config directory is moved, renamed or deleted,
its kubeconfigs stop working: the plugin opens the recorded path, which is then
empty (signing in there creates a new directory); write the kubeconfig again
from the directory's new location. `--exec-command <command>` names the command
the `exec` block runs, default `rancher`: a bare name kubectl looks up on its
PATH, or a path, made absolute from the working directory (a leading `~` or `~/`
is the home directory; `~user` is refused). `installHint`, which kubectl prints
when it cannot run the command, gives the install URL for the default command.
For another command it gives the steps that write the kubeconfig again from the
profile it was written from (`rancher --config <dir> --profile <name> kubeconfig
--cluster <id>`). A file written in a
session that used only environment variables, which has no profile, tells you
which variables to set (`RANCHER_CLI_URL`, `RANCHER_CLI_CACERT` when the file
carries a CA, and `RANCHER_CLI_TOKEN`) before `rancher --config <dir> kubeconfig
--cluster <id>`. When the directory's path has characters a terminal
cannot show, the commands that would name it are left out, in `installHint` or in any
remedy: the text says why. A second stderr notice comes from the exec
plugin's own lookup in the credential store it will open: which stored login
kubectl will use when it is not this session's (under `RANCHER_CLI_TOKEN`, the
kubectl login, or a profile or kubectl login named `<current>-<id>`), how to get one when
none answers, that the plugin will refuse the file and why, or that the
credential store could not be read. The notices are a snapshot: a later login or
logout changes the answer.

`create machine-config` has its own flags for `digitaloceanconfig` (`--region`,
`--size`, `--image`, `--monitoring`, `--ipv6`, `--private-networking`,
`--tags`); every other kind takes `--set field=value` for driver-specific
fields; credential fields are always rejected. Multi-pool node-driver clusters
go through `create resource -f`.

Imported and custom clusters need no machine config: `create cluster
<name> --import` or `--custom`. A custom cluster gets its nodes from the node
commands (`nodeCommand`, `insecureNodeCommand`) that `inspect cluster <name>
--registration` fetches. Those commands carry no role flag, and run as printed
they stop with `You must select at least one role.` Add node command options to
`inspect cluster <name> --registration` and the CLI composes the commands as
the Rancher UI does, under `registration.withOptions` (`nodeCommand`,
`insecureNodeCommand`): Rancher's node command, then the options, each value in
single quotes. The options are `--etcd`, `--controlplane` and `--worker` (all
three when none is given, as in the Rancher UI, where the role checkboxes start
checked), `--node-name`, `--address` and `--internal-address` (one address, or
several separated by `,`), and `--label key=value` and `--taint key=value:effect`
(`NoSchedule`, `PreferNoSchedule` or `NoExecute`), both repeatable. The composed
Linux command writes each `--taint` as `--taints`, as the Rancher UI does. For
example:

```
rancher inspect cluster <name> --registration --worker --label tier=db -o json
```

The options need `--registration` and apply only to a custom cluster
(`spec.rkeConfig` set, no machine pools); on an imported or node-driver
cluster, and on a cluster with no provisioning.cattle.io Cluster (such as
`local`), they are refused. Each value is checked before any request. It is
refused, never changed, when it has a character the Rancher UI would remove, or
when it breaks the Kubernetes rule for a label or taint key or value, or for a
node name (a lowercase DNS subdomain). A label key that Rancher sets on the node
itself, such as `cattle.io/os` or `rke.cattle.io/node-name`, is refused too, as
is a label key given twice.

`--windows` composes the Windows node commands instead, under
`registration.withOptions` (`windowsNodeCommand`, `insecureWindowsNodeCommand`),
with `-Address`, `-InternalAddress`, `-NodeName` and one `-Taint`. Rancher's
Windows node command already ends in `-Worker` and passes `-Label`: with
`--windows`, a role flag, `--label` and a second `--taint` are refused.
`--windows` is also refused where the Rancher UI shows no Windows node command
for the server's Rancher version: a K3s cluster; a Kubernetes version below
v1.21.0 (the version is read from the provisioning `spec.kubernetesVersion`
below Rancher v2.15, else from the management Cluster's
`status.info.kubernetesVersion`); or a CNI other than calico (a cluster with no
CNI set is accepted; Rancher v2.14 and newer also accept flannel from
Kubernetes v1.29.2). A Kubernetes version that is not MAJOR.MINOR.PATCH, such as
the pre-release `v1.29.2-rc1+rke2r1`, is refused too, because this CLI compares
only such versions with v1.21.0. When the cluster is not connected yet, lacks a
node for any of the etcd, control plane and worker roles (one node can have
several roles), or reports no Kubernetes version yet, the command fails with a
retryable `GENERIC` error: try again later.

A `creatorId annotation not set` warning from `create cluster` means the
CLI could not set the `field.cattle.io/creatorId` annotation: the
SelfUser request for your user ID failed or returned no valid user ID, or
the CLI could not add the annotation to the cluster object it builds.
rancher-webhook may then reject the server-side dry-run, and a rejected
dry-run also stops `--apply`, which runs the same dry-run first. Log in
again, or check that you may create `selfusers.ext.cattle.io`, then
retry.

`create project <id>` creates the project with that id (`metadata.name`);
`--display-name` sets its display name and defaults to the id. An id you give
must be a DNS-1123 label (lowercase letters, digits and `-`, starting and
ending with a letter or digit, at most 63 characters): Rancher names the
project's backing namespace after it. An id that is not valid is refused
before any request. Without an id the command sends
`metadata.generateName: p-` and `--display-name` is required: Rancher generates
the id. The real create generates a different id from the dry-run, which is why
the preview shows `p-*` in place of the id; the `--apply` result shows the
generated id (`data.metadata.name` in json). `get`, `patch` and `delete project`
take the id; `--project` and `inspect project` also take the display name.

`create project`, and `create resource -f` with a Project manifest, set the
`field.cattle.io/creatorId` annotation to your user ID, from a SelfUser
request, before the server-side dry-run; the preview lists it. Rancher then
gives you the project's creator default roles (Project Owner unless an
administrator changed them) shortly after the create. A `creatorId annotation
not set` warning means the CLI could not get a valid user ID: the project is
created without the annotation, and Rancher adds no owner binding for you on it.
A manifest that sets `field.cattle.io/creatorId` to your own user ID keeps it,
and one that sets another value is refused. When the CLI cannot get your user
ID, a manifest that sets `field.cattle.io/creatorId` is refused too. A manifest
that sets `field.cattle.io/no-creator-rbac` gets nothing added. A project
created earlier keeps no owner binding: a cluster owner or an administrator
grants the role.

**What `create cluster` leaves to defaults.** The Rancher UI cluster form sets
more than the CLI does for a custom or machine-pool cluster. The CLI does not
set the items below; each stays unset unless a full manifest sent with
`create resource -f` sets it:

- Machine pool: the UI sets `drainBeforeDelete: true`. With `drainBeforeDelete`
  unset, Rancher ignores the drain when it deletes a machine of the pool. The
  flags set one pool (name, roles, quantity, machine config); several pools
  need `create resource -f` with a full manifest.
- `cni` (for RKE2, Rancher uses `calico` when nothing sets it; the UI sets the
  default of the Kubernetes version), and for RKE2 `ingress-controller` (the UI
  sets `traefik` on create); `chartValues` (the UI sends only the values edited
  in the form).
- The Pod Security Admission template: the UI sets `rancher-restricted` when a
  compliance profile is chosen. The CLI has no flag for it.
- Etcd snapshot retention and schedule: the UI sets both; the CLI sets neither,
  which leaves them to RKE2's or K3s's own default.
- `localClusterAuthEndpoint`, registries, agent environment variables, agent
  scheduling customization and data directories: the CLI has no flag for them.
- Cluster members: the UI adds the members chosen in its form when it creates
  the cluster; the CLI adds none (`rancher grant` afterwards).
- Cloud credentials: the UI creates one from its form; `rancher create
  cloud-credential` creates one (see [Cloud credentials](#cloud-credentials)), and
  `rancher get cloud-credentials` lists the ones that exist.
- Hosted clusters: the CLI has no command or flag for hosted clusters (EKS, AKS,
  GKE). `create machine-config` covers five node drivers (`amazonec2config`,
  `azureconfig`, `digitaloceanconfig`, `harvesterconfig`,
  `vmwarevsphereconfig`).

Rancher creates the management cluster, its default and system projects, and the
registration token `default-token` with its node and import commands. For a
cluster created without the `field.cattle.io/no-creator-rbac` annotation it
also creates the creator's owner binding on the cluster.

### Cloud credentials

`rancher create cloud-credential <driver> <display-name>` creates a cloud credential
through Rancher's Norman API (`/v3/cloudcredentials`), the one API that runs Rancher's
credential checks: the driver must be active, the required fields must be given and, for
Harvester, the tokens of the kubeconfig are checked. A credential made with `create secret`
skips those checks. The CLI sends the request once and never retries it. The commands read
the credentials through the Kubernetes API, except as the next paragraph says.

`rancher get cloud-credential` lists the credentials through the Kubernetes API.
When the Kubernetes API responds with 403 to that list, the command lists them
through the Steve API with your permissions. Steve returns only the credentials
you have permission to get. Without a name, the command says so in a warning.
The Steve request asks Rancher to leave the values of the credential's fields
out of the response. A display name then matches only among the credentials you
have permission to get. `create cloud-credential`, `patch cloud-credential`,
`delete cloud-credential` and `create cluster --cloud-credential` list the
credentials in the same way. A patch, a delete and `create cluster` then read
the credential by its id through the Kubernetes API. Completion lists the
credentials through the Steve API for every user, in one request. That request
also asks Rancher to leave the values of the credential's fields out of the
response. A credential created a moment ago can be missing from the Steve API
list for a short time.

`<driver>` is the node driver's display name as `rancher get nodedrivers` shows it
(`amazonec2`, never `aws`), `s3` for the credential of etcd snapshot backups, or `alibaba`
while its Rancher operator is active. The fields of a node driver come from the server (the
annotations of its NodeDriver); `s3` and `alibaba` have fixed fields.

| Driver | `--set` fields (required unless marked) | `--from-file` fields |
|---|---|---|
| `amazonec2` | `accessKey`; `defaultRegion` (optional) | `secretKey` |
| `azure` | `clientId`, `subscriptionId`, `environment`; `tenantId` (optional) | `clientSecret` |
| `digitalocean` | none | `accessToken` |
| `exoscale` | `apiKey` | `apiSecretKey` |
| `google` | none | `authEncodedJson` |
| `harvester` | `clusterType` (default `imported`); `clusterId` (optional) | `kubeconfigContent` |
| `linode` | none | `token` |
| `nutanix` | `endpoint`, `username`, `port` | `password` |
| `oci` | `tenancyId`, `userId`, `fingerprint` | `privateKeyContents` |
| `otc` | `accessKey`, `username` | `secretKey`, `password`, `token` |
| `openstack` | none | `password` |
| `packet` | none | `apiKey` |
| `pnap` | `clientIdentifier` | `clientSecret` |
| `rackspace`, `softlayer` | none | `apiKey` |
| `vmwarevsphere` | `username`, `vcenter`, `vcenterPort` (default `443`) | `password` |
| `outscale` | `accessKey`, `region` | `secretKey` |
| `s3` | `accessKey`; `defaultRegion`, `defaultEndpoint`, `defaultEndpointCA`, `defaultSkipSSLVerify`, `defaultBucket`, `defaultFolder` (optional) | `secretKey` |
| `alibaba` | `accessKeyId` (optional) | `accessKeySecret` (optional) |

The table lists the built-in drivers. For a driver with required fields, `create cloud-credential <driver> <name>
--dry-run` with no fields refuses and names the fields it needs.

- Public fields go in `--set <field>=<value>`. The preview shows their values, so never
  type a secret as the value of a public field.
- Secret fields (the fields Rancher marks as private or as a password) go in
  `--from-file <field>=<path>`; `--from-file <field>=-` reads stdin, once. A secret in
  `--set` is refused. The preview shows `<redacted>` in place of a secret value. An error
  from Rancher has every secret value of 4 characters or more, and each line of a
  multi-line secret value, replaced by `<hidden>`; a secret shorter than 4 characters is
  not hidden in an error.
- A file that cannot be read is named by the position of its `--from-file` argument, for
  example `the 2nd --from-file cannot be read: <reason>`, never by its path: the argument may
  be a pasted secret. A file the command refuses, because it is not UTF-8 text or, for
  Harvester, not a kubeconfig, is named the same way. The reason is the one the operating
  system gives, and it differs by platform. What a file holds is in no refusal the CLI
  writes.
- `kubeconfigContent`, `privateKeyContents`, `authEncodedJson`, `sshKeyContents` and `s3`
  `defaultEndpointCA` have several lines and also take `--from-file`. The CLI keeps their line
  breaks and trims white space at both ends of the value.
- A single-line value loses one trailing line ending. Any other line break, and white space at
  either end, is refused, because Rancher stores the trimmed value. A byte order mark at the
  start of a file or of stdin is dropped. A file or stdin that starts with a UTF-16 mark, or has
  a NUL byte, is refused: save it as UTF-8.
- `--description <text>` sets the description. The display name must not match the display
  name of an existing cloud credential, because two credentials with one display name are hard to tell
  apart. Rancher allows duplicates. The CLI checks and ends with `CONFLICT` (exit 5).
  After a 403 to the list of credentials, the CLI checks only the credentials that the
  Steve API returns. When the Steve API returns no list, the CLI skips the check. A warning
  says which of the two happened.
- The preview comes from server reads (`previewSource: serverReads`): Rancher checks the
  request only when it is sent, and does not check the values against the provider. The
  Effect of a create carries no `resourceVersion`, and `conflictDetection` is false.
- After the create the command waits, up to 30 seconds, until you can read the new
  credential, which is when `rancher create cluster --cloud-credential` finds it.
  `--wait=false` skips the wait.
- After a response of 500, 502 or 504, or a lost response, the credential may exist. The error
  says so, is not retryable and has `outcomeUnknown: true`; check with its hint, `rancher get
  cloud-credential <name>`, before you try again.
  A 500 from Rancher's Harvester kubeconfig check is a refusal and wrote nothing.

A Harvester credential needs a kubeconfig whose tokens Rancher can check. Generate one without
the Rancher server's default entry and pipe it in, so it never reaches a file:

```sh
rancher create kubeconfig --clusters <cluster-id> --include-default-entry false --apply --yes | rancher create cloud-credential harvester <display-name> --set clusterId=<cluster-id> --from-file kubeconfigContent=- --apply
```

`rancher patch cloud-credential <credential>` changes a credential. `<credential>` is its id,
as the NAME column of `rancher get cloud-credential` shows it (with or without
`cattle-global-data:`), not its display name. A display name stops with `NOT_FOUND`, and the
error lists the ids of the credentials with that display name. A value that is the
id of one credential and the display name of another is refused with `AMBIGUOUS_SELECTION`
naming every match: give the id as `cattle-global-data:<id>`. `rancher create cluster
--cloud-credential` and `rancher delete cloud-credential <credential>` select a credential the
same way. After a 403 to the list, these three commands read the list that the Steve API
returns. It has only the credentials you have permission to get. A value that is not in that
list and that Rancher refuses to read ends with `NOT_FOUND` (exit 4). Give at least one of
`--set`, `--from-file`, `--display-name` and `--description`; fields you do not give keep
their values, and a stored secret is kept unless `--from-file` names it. A `--display-name`
that another credential has ends with `VALIDATION` (exit 2). After a 403 to the list, that
check reads only the credentials that the Steve API returns. When the Steve API returns no
list, the CLI skips the check. A warning says which of the two happened. The command takes no
patch document: `--patch`, `-p`, `--patch-file` and `--type` are refused. A patch that
replaces a secret value needs `--apply --yes`; any other patch needs `--apply`. Rancher
refuses a Harvester `kubeconfigContent` whose token another credential, or this one, already
has: remove the field, or give a newly generated kubeconfig.

`rancher delete cloud-credential <credential>` deletes a credential with `--apply --yes` and
waits until it is gone (`--wait=false` returns once Rancher accepts the request; `--timeout`
limits how long it waits). The preview refuses while a provisioning cluster uses the
credential, for the whole cluster or a machine pool, as Rancher does when the request is sent;
on Rancher v2.13, which does not check machine pools, the preview is stricter than Rancher.
The preview warns for each hosted cluster (EKS, AKS, GKE, Alibaba ACK) that uses the
credential and for each provisioning cluster that uses it only for etcd snapshots in S3;
Rancher does not check these references. When the Kubernetes API of the local cluster and the
Steve API both refuse to list the provisioning clusters or the management clusters, a warning
says the provisioning clusters or the hosted clusters were not checked. When the Kubernetes
API refuses and the Steve API lists them, the list has only the clusters you have permission
to get, and a warning says only those were checked.

Both are previewed from server reads (`previewSource: serverReads`). The Effect carries the
`resourceVersion` the preview read and `conflictDetection` false, because Rancher's Norman API
takes no precondition. `--apply` reads the credential again and stops with `CONFLICT` when it
changed; a change after that read is not detected.

### Taking an etcd snapshot of a provisioned cluster

`rancher cluster save-etcd-snapshot <cluster>` takes an etcd snapshot of a
cluster that Rancher provisions with RKE2 or K3s (a node-driver cluster, or a
custom cluster whose `spec.rkeConfig` is empty), as the Rancher UI does. Preview
the request, then apply it:

    rancher cluster save-etcd-snapshot <cluster> --dry-run
    rancher cluster save-etcd-snapshot <cluster> --apply --yes

The command writes the next generation of `spec.rkeConfig.etcdSnapshotCreate` on
the provisioning cluster, one more than the higher of that field's generation
and the generation Rancher copied into the status of the cluster's
RKEControlPlane. The write goes through the usual gates: the server-side dry-run
preview, `--apply` and `--yes` (the preview says the change is not reversible),
and the resourceVersion of the preview; a change made in between is refused as
`CONFLICT`. Rancher takes the snapshot with its own controllers: it runs `rke2
etcd-snapshot save` or `k3s etcd-snapshot save` on every etcd node, and each
node keeps its snapshot file. When `spec.rkeConfig.etcd.s3` is set, Rancher also
sends the file to S3. The preview names the command Rancher runs and, when the
file goes to S3, the bucket. Rancher creates an etcd snapshot object for each
snapshot file once it reads the file from the cluster.

The command waits until the request Rancher copied into the status of the
RKEControlPlane equals the generation written and its `etcdSnapshotCreatePhase`
is `Finished`; the result then lists the cluster's snapshots, newest first, up
to ten. The command does not tell which of them this run created, and the etcd
snapshot object for a snapshot just taken may not be readable yet. A phase
`Failed` for that generation ends the wait with an error that gives the reason
and message of the RKEControlPlane's `Ready` condition. When the status of the
RKEControlPlane has a later generation than the one written, another write
replaced the request: the wait ends at once with an error that says the snapshot
this run asked for may not have been taken. A timeout (`--timeout`, default 30m)
or a stopped command ends the wait with an error that says the snapshot was
requested and goes on. A cluster deleted during the wait ends it with an error
that says the cluster was deleted. None of these errors is retryable, and each
has the same command with `--dry-run` as its hint (for a deleted cluster, `get
provisioning-clusters`). `--wait=false` returns once the server accepts the
request. If Rancher refuses (HTTP 403) to get the RKEControlPlane during the
wait, the command stops waiting and exits 0, with a warning and `waited` false
in the result.

Rancher runs one operation at a time on a cluster. The command refuses, with a
retryable `GENERIC` error, while a certificate rotation, an encryption key
rotation or a Kubernetes upgrade is in progress, and, with a `GENERIC` error that
is not retryable, while an etcd snapshot restore is in progress (its hint is
`cluster restore-etcd-snapshot` with `--dry-run`). The hint of the refusal for a
certificate rotation is `cluster rotate-certificates` with the services of that
rotation and `--dry-run`; the hint for an encryption key rotation is `cluster
rotate-encryption-keys` with `--dry-run`. Run the command in the hint with
`--apply --yes` to wait for the rotation. The refusal for a certificate rotation
of a service the `--service` flag does not accept has no hint. It refuses while
the cluster is not ready: the Rancher UI offers the operation only when the
management cluster's `Connected` condition is `True`, or, when it has no such
condition, its `Ready` condition.
When the cluster's own snapshot is
already in progress, run the same command again with `--apply --yes`: it changes
nothing and waits for that snapshot. A snapshot that ended, `Finished` or
`Failed`, is not in progress, and the command requests a new one. When the
RKEControlPlane cannot be read, a warning says so: the command cannot see an
operation in progress and does not wait.

The cluster must be one Rancher provisions. An imported cluster
(`spec.rkeConfig` absent or null), a hosted cluster and the local cluster are
refused with `VALIDATION`; Rancher takes the snapshots of an imported RKE2 or
K3s cluster through `etcd-snapshot-save` objects, which `rancher create resource
-f` creates ([Day-2 operations on imported
clusters](#day-2-operations-on-imported-clusters)).

The Cluster Owner role grants `update` on the provisioning cluster, which the
command needs. Tab completion offers the provisioning clusters of the namespace
that have `spec.rkeConfig`; with no offer, for example when the role does not
grant `list` on them, type the cluster's name. If the command refuses a request,
you can preview the same change of the field with `rancher patch
provisioning-cluster` and read the server's response before you apply it:

    rancher patch provisioning-cluster <cluster> --namespace <namespace> --type merge \
      --patch '{"spec":{"rkeConfig":{"etcdSnapshotCreate":{"generation":<generation>}}}}' --dry-run

### Restoring a provisioned cluster from an etcd snapshot

`rancher cluster restore-etcd-snapshot <cluster> --snapshot <name>` restores a
cluster that Rancher provisions with RKE2 or K3s (a node-driver cluster, or a
custom cluster whose `spec.rkeConfig` is empty) from one of its etcd snapshots,
as the Rancher UI does. `<name>` is the NAME column of `rancher get
etcd-snapshots`, the name of the etcd-snapshot object, not the name of the
snapshot file. Preview the request, then apply it:

    rancher cluster restore-etcd-snapshot <cluster> --snapshot <name> --dry-run
    rancher cluster restore-etcd-snapshot <cluster> --snapshot <name> --apply --yes

The command writes the next generation of `spec.rkeConfig.etcdSnapshotRestore`
on the provisioning cluster, with the snapshot's name and the restore mode in
`restoreRKEConfig`. The generation is one more than the higher of that field's
generation and the generation Rancher copied into the status of the cluster's
RKEControlPlane. The write goes through the usual gates: the server-side dry-run
preview, `--apply` and `--yes` (the preview says the change is not reversible),
and the resourceVersion of the preview; a change made in between is refused as
`CONFLICT`.

A restore is destructive. Rancher stops Kubernetes on every node of the cluster
(the cluster's API server is down until the restore ends), removes the server
certificate files on the etcd and control plane nodes, replaces the cluster's
etcd data with the snapshot and starts the nodes again. Every Kubernetes object
created or changed after the snapshot was taken is lost, objects deleted since
then come back, and Rancher deletes the Node objects of nodes that are no longer
part of the cluster. A restore cannot be undone; the only way back is to restore another
snapshot. The preview says all of this, names the time of the snapshot
and where it is (the node, or the S3 bucket), and warns when a snapshot in S3 has
no S3 cloud credential in the etcd snapshot object or in `spec.rkeConfig.etcd.s3`:
Rancher then restores it with no S3 credentials.

`--restore-mode` is the field `restoreRKEConfig`, and the preview names what each
mode replaces, with the Rancher UI's label for it:

- `none` (Only etcd): the cluster's configuration and Kubernetes version stay as
  they are.
- `kubernetesVersion` (Kubernetes version and etcd): Rancher first sets
  `spec.kubernetesVersion` to the version recorded in the snapshot.
- `all` (Cluster config, Kubernetes version and etcd): Rancher first replaces
  `spec.kubernetesVersion` and, from the snapshot, the `machineGlobalConfig`,
  `machineSelectorConfig`, `chartValues`, `registries`, `upgradeStrategy`,
  `additionalManifest` and `networking` of `spec.rkeConfig`, the
  `defaultPodSecurityAdmissionConfigurationTemplateName` of the cluster, and the
  cluster agent, Fleet agent and webhook deployment customizations. Machine pools
  are not restored.

`kubernetesVersion` keeps its capital letter because the values are Rancher's own.
Without `--restore-mode` the command writes the Rancher UI's default mode
for the snapshot, and a warning says which. The modes a snapshot offers come from
the `etcdsnapshot.rke.io/restore-mode-options` annotation Rancher sets on it
(Rancher v2.13 sets none, and every mode the snapshot's metadata allows is
offered) and from the cluster spec recorded in the snapshot's metadata: `all`
needs a recorded `rkeConfig`, and `kubernetesVersion` and `all` need a recorded
Kubernetes version. A snapshot with no readable metadata offers only `none`.

The command checks the snapshot, before the preview, as the Rancher UI does. It
refuses, with `VALIDATION`, a snapshot with no `spec.clusterName` or of another
cluster, a snapshot whose `rke.cattle.io/cluster-name` label names another
cluster, a snapshot whose status is not successful (the error carries the
snapshot's message), a snapshot with no `createdAt` or taken at or before the
time the cluster was created, and a restore mode the snapshot does not offer (the
error lists the modes it offers). It also refuses a snapshot whose metadata has
a Kubernetes version that Rancher cannot parse, because Rancher would fail the
restore on every attempt and block every other operation on the cluster, and a
snapshot taken before Kubernetes 1.25 restored with mode `none` onto a cluster at
1.25 or newer, which Rancher does not restore (the error names the snapshot's
version, the cluster's version and the modes of the snapshot that Rancher
restores). A cluster spec in the metadata
larger than 16 MiB is not read: the modes follow the annotation alone, the check for
Kubernetes 1.25 is not made and a warning says so. A name with no etcd-snapshot is
`NOT_FOUND`, with the cluster's restorable etcd-snapshots as candidates (up to
ten, newest first) and the command for the newest as its hint. If the etcd
snapshot cannot be read (HTTP 403), the error is `RBAC`.

The command waits until the request Rancher copied into the status of the
RKEControlPlane equals the generation written and its
`etcdSnapshotRestorePhase` is `Finished`; the result then says the cluster was
restored from the snapshot. A phase `Failed` for that generation ends the wait
with an error that gives the reason and message of the RKEControlPlane's `Ready`
condition. When the status of the RKEControlPlane has a later generation than the
one written, another write replaced the request and the wait ends at once with an
error. A timeout (`--timeout`, default 30m) or a stopped command ends the wait
with an error that says the restore was requested and goes on; a cluster deleted
during the wait ends it with an error that says so. None of these errors is
retryable, and each has the same command with `--dry-run` as its hint (for a
deleted cluster, `get provisioning-clusters`). The timeout error says that the
command in the hint sends no write and shows the phase while the restore is in
progress, and previews a new restore, which `--apply --yes` would request, once
the restore has ended. `--wait=false` returns once the
server accepts the request. If Rancher refuses (HTTP 403) to get the RKEControlPlane,
the command stops waiting and exits 0, with a warning and `waited` false in the
result.

Rancher runs one operation at a time on a cluster. The command refuses, with a
retryable `GENERIC` error, while an etcd snapshot, a certificate rotation, an
encryption key rotation or a Kubernetes upgrade is in progress, and while the
cluster is not ready (the same rule and the same hints as the snapshot command). When a restore of
the same etcd-snapshot and the same restore mode (any mode when `--restore-mode`
is not given) is in progress, the command run with `--dry-run` sends no write
and shows the phase of the restore; run with `--apply --yes` it changes nothing
and waits for that restore. Run it with `--apply --yes` only after the preview
says the restore is in progress: a restore that ended, `Finished` or `Failed`, is
not in progress, and the command then requests a new restore, which stops
Kubernetes on every node again. A restore of another snapshot or mode is
refused, and the refusal, which is not retryable, has as its hint the command for
the restore in progress with `--dry-run`; it says that this command shows the
phase while the restore is in progress and previews a new restore once it has
ended. During a `kubernetesVersion` or `all` restore Rancher also reports a
Kubernetes upgrade in progress; the command waits on the restore and does not refuse the
upgrade. `cluster save-etcd-snapshot` and `cluster upgrade` refuse while a
restore is in progress with the same text and hint, and that refusal is not
retryable either.

The cluster must be one Rancher provisions. An imported cluster
(`spec.rkeConfig` absent or null), a hosted cluster and the local cluster are
refused with `VALIDATION`; Rancher restores an imported RKE2 or K3s cluster
through `etcd-snapshot-restore` objects, which `rancher create resource -f`
creates ([Day-2 operations on imported
clusters](#day-2-operations-on-imported-clusters)).

The Cluster Owner role grants `update` on the provisioning cluster and `get` on
its etcd snapshots, which the command needs. Tab completion offers the
provisioning clusters of the namespace that have `spec.rkeConfig`, then the
etcd-snapshots the command accepts and the restore modes the chosen snapshot
offers; with no offer, for example when the role does not grant `list` on them,
type the names. If the command refuses a restore, you can preview the same change
of the field with `rancher patch provisioning-cluster` and read the server's
response before you apply it:

    rancher patch provisioning-cluster <cluster> --namespace <namespace> --type merge \
      --patch '{"spec":{"rkeConfig":{"etcdSnapshotRestore":{"generation":<generation>,"name":"<name>","restoreRKEConfig":"none"}}}}' --dry-run

### Rotating the certificates of a provisioned cluster

`rancher cluster rotate-certificates <cluster>` rotates the certificates of a
cluster that Rancher provisions with RKE2 or K3s (a node-driver cluster, or a
custom cluster whose `spec.rkeConfig` is empty), as the Rancher UI does. Preview
the request, then apply it:

    rancher cluster rotate-certificates <cluster> --dry-run
    rancher cluster rotate-certificates <cluster> --apply --yes

The command writes the next generation of `spec.rkeConfig.rotateCertificates` on
the provisioning cluster. The generation is one more than the higher of that
field's generation and the generation Rancher copied into
`status.certificateRotationGeneration` of the cluster's RKEControlPlane. Without
`--service` the command writes an empty `services` list, which rotates every
service, as the Rancher UI does. `--service` takes one service; repeat the flag for
several (`--service api-server --service kubelet`). The services of RKE2 are
admin, api-server, auth-proxy, cloud-controller, controller-manager, etcd,
kube-proxy, kubelet, rke2-controller, rke2-server and scheduler; those of K3s are
the same with k3s-controller and k3s-server in place of rke2-controller and
rke2-server. The command decides the distribution as Rancher does: K3s when
`spec.kubernetesVersion` has `k3s` in it, RKE2 otherwise. It refuses a service
typed twice with `VALIDATION` before any request, and a service of the other
distribution with `VALIDATION` before the preview (the error lists the services of
the cluster). The flag accepts only the 13 names in the two lists above; any other
value, `supervisor` among them, is refused by the flag itself (the Rancher UI offers
`supervisor` only for an imported cluster).

The write goes through the usual gates: the server-side dry-run preview,
`--apply` and `--yes` (the preview says the change is not reversible), and the
resourceVersion of the preview; a change made in between is refused as
`CONFLICT`.

Rancher rotates one node at a time: etcd nodes first, then control plane
nodes, then workers. On an etcd or control plane node it stops RKE2 or K3s, runs
`rke2 certificate rotate` or `k3s certificate rotate` (with `-s <service>` for each
service given) and starts it again; on a worker node it restarts the agent. Rancher
pauses changes to the cluster's machines until the last node is done. A rotation
cannot be undone.

The command waits until the generation Rancher copied into
`status.certificateRotationGeneration` of the RKEControlPlane equals the generation
written; the result then says the certificates were rotated. A certificate rotation
has no phase and no failure state: when a node fails, Rancher tries it again, and
the wait ends at the timeout (`--timeout`, default 30m). The timeout error gives the
`Ready` message of the RKEControlPlane. When `status.certificateRotationGeneration`
is later than the generation written, another write replaced the request and the
wait ends at once with an error. A timeout, a stopped command and a cluster
deleted during the wait end the wait with errors that are not retryable; each has
the same command with `--dry-run` as its hint (for a deleted cluster, `get
provisioning-clusters`). `--wait=false` returns once the server accepts the
request. If Rancher refuses (HTTP 403) to get the RKEControlPlane during the wait,
the command stops waiting and exits 0, with a warning and `waited` false in the
result.

Rancher runs one operation at a time on a cluster. While another operation is in
progress the command refuses: with a retryable `GENERIC` error for an etcd
snapshot, an encryption key rotation or a Kubernetes upgrade, and with a `GENERIC`
error that is not retryable for an etcd snapshot restore. The hint of that refusal
is the command for the operation in progress, with `--dry-run`; for every operation
but a restore, run it with `--apply --yes` instead to wait for the operation. The
command also refuses while the cluster is not ready (the same rule as the snapshot
command). When a certificate rotation of the same services is in progress (every
service when `--service` is not given), the command run with `--apply --yes`
changes nothing and waits for that rotation; run with `--dry-run` it shows the
rotation in progress. A certificate rotation of other services is refused, and its
hint is the command for the rotation in progress (none when the rotation has a
service the flag does not accept). A rotation that ended is not in progress, and
the command then requests a new one.
When the RKEControlPlane cannot be read, a warning says so: the command cannot see
an operation in progress and does not wait.

The cluster must be one Rancher provisions. An imported cluster
(`spec.rkeConfig` absent or null), a hosted cluster and the local cluster are
refused with `VALIDATION`; the certificates of an imported RKE2 or K3s cluster are
rotated through a `certificate-rotation` object, which `rancher create resource -f`
creates ([Day-2 operations on imported
clusters](#day-2-operations-on-imported-clusters)).

The Cluster Owner role grants `update` on the provisioning cluster and `get` on its
RKEControlPlane, which the command needs. Tab completion offers the provisioning
clusters of the namespace that have `spec.rkeConfig`, then the services of the
distribution of the chosen cluster, without those already typed; with no offer, for
example when the role does not grant `list` on the clusters, type the names. If the
command refuses a rotation, you can preview the same change of the field with
`rancher patch provisioning-cluster` and read the server's response before you apply
it:

    rancher patch provisioning-cluster <cluster> --namespace <namespace> --type merge \
      --patch '{"spec":{"rkeConfig":{"rotateCertificates":{"generation":<generation>,"services":[]}}}}' --dry-run

### Rotating the encryption keys of a provisioned cluster

`rancher cluster rotate-encryption-keys <cluster>` rotates the secrets encryption
key of a cluster that Rancher provisions with RKE2 or K3s (a node-driver cluster,
or a custom cluster whose `spec.rkeConfig` is empty), as the Rancher UI does.
Preview the request, then apply it:

    rancher cluster rotate-encryption-keys <cluster> --dry-run
    rancher cluster rotate-encryption-keys <cluster> --apply --yes

The command writes the next generation of `spec.rkeConfig.rotateEncryptionKeys` on
the provisioning cluster. The generation is one more than the higher of that
field's generation and the generation Rancher copied into
`status.rotateEncryptionKeys` of the cluster's RKEControlPlane. The write goes
through the usual gates: the server-side dry-run preview, `--apply` and `--yes`
(the preview says the change is not reversible), and the resourceVersion of the
preview; a change made in between is refused as `CONFLICT`.

Rancher creates a new secrets encryption key on a control plane node and
re-encrypts every Secret with it, restarting the Kubernetes server on each etcd and
control plane node, one node at a time, after each of the Prepare, Rotate and
Reencrypt phases. Rancher pauses changes to the cluster's machines until the
rotation ends. A rotation cannot be undone, and when it fails
Rancher asks for an etcd restore: every change made after the newest etcd snapshot
is lost then. The command therefore refuses, with a `GENERIC` error that is not
retryable, a cluster with no etcd snapshot (a snapshot of any status counts); the
hint is `cluster save-etcd-snapshot` with `--dry-run`. When the newest snapshot is a
day old or more, the preview warns with its age. When the etcd snapshots cannot be
listed, a warning says the command did not check for an etcd snapshot and goes
on. Rancher starts the rotation only once the RKEControlPlane reports `Ready`;
the preview warns when it does not.

The command waits until the generation in `status.rotateEncryptionKeys` of the
RKEControlPlane equals the generation written and
`status.rotateEncryptionKeysPhase` is `Done`; the result then says the encryption
keys were rotated and gives the phase. The phases Prepare, PostPrepareRestart,
Rotate, PostRotateRestart, Reencrypt and PostReencryptRestart go on waiting. A phase
`Failed` for that generation ends the wait with an error that gives the reason and
message of the RKEControlPlane's `Ready` condition, which carries Rancher's request
for an etcd restore. A `Done` of an earlier generation does not end the wait. When
the status has a later generation than the one written, another write replaced the
request and the wait ends at once with an error. A timeout (`--timeout`, default
30m), a stopped command and a cluster deleted during the wait end the wait with
errors that are not retryable; each has the same command with `--dry-run` as its
hint (for a deleted cluster, `get provisioning-clusters`). `--wait=false` returns
once the server accepts the request. If Rancher refuses (HTTP 403) to get the
RKEControlPlane during the wait, the command stops waiting and exits 0, with a
warning and `waited` false in the result.

Rancher runs one operation at a time on a cluster. While another operation is in
progress the command refuses: with a retryable `GENERIC` error for an etcd
snapshot, a certificate rotation or a Kubernetes upgrade, and with a `GENERIC`
error that is not retryable for an etcd snapshot restore. The hint of that refusal
is the command for the operation in progress, with `--dry-run`; for every operation
but a restore, run it with `--apply --yes` instead to wait for the operation.
The refusal for a certificate rotation with a service the `--service` flag of
`cluster rotate-certificates` does not accept, or with a service twice, has no
hint. The command also refuses while the cluster is not ready (the same rule as
the snapshot command). When an encryption key rotation is in progress, the
command run with `--apply --yes` changes nothing and waits for it; run with
`--dry-run` it shows the phase. A rotation that ended, `Done` or `Failed`, is
not in progress, and the command then requests a new one.

The cluster must be one Rancher provisions. An imported cluster
(`spec.rkeConfig` absent or null), a hosted cluster and the local cluster are
refused with `VALIDATION`; the encryption keys of an imported RKE2 or K3s cluster are
rotated through an `encryption-key-rotation` object, which `rancher create resource
-f` creates ([Day-2 operations on imported
clusters](#day-2-operations-on-imported-clusters)).

The Cluster Owner role grants `update` on the provisioning cluster and `get` on its
RKEControlPlane, which the command needs. Tab completion offers the provisioning
clusters of the namespace that have `spec.rkeConfig` and at least one etcd snapshot;
with no offer, for example when the role does not grant `list` on them, type the
name. If the command refuses a rotation, you can preview the same change of the field
with `rancher patch provisioning-cluster` and read the server's response before you
apply it:

    rancher patch provisioning-cluster <cluster> --namespace <namespace> --type merge \
      --patch '{"spec":{"rkeConfig":{"rotateEncryptionKeys":{"generation":<generation>}}}}' --dry-run

## Upgrading a cluster's Kubernetes version

`rancher cluster upgrade <cluster> --k8s-version <version>` sets the Kubernetes
version of an RKE2 or K3s cluster that Rancher provisions (the version of its
provisioning cluster, `spec.kubernetesVersion`) or that is imported into
Rancher (`spec.rke2Config` or `spec.k3sConfig` of its management cluster), and
waits until Rancher reports the upgrade done. Rancher runs the upgrade with its
own controllers; the command sends one update. It previews with a server-side
dry-run, and `--apply --yes` writes it. The local cluster, hosted clusters (EKS,
AKS, GKE and Alibaba) and clusters that are not RKE2 or K3s are refused.

### Version rules

No Rancher server component refuses a lower version or another distribution.
The Rancher UI offers only some versions, and the command applies the same
rules before its dry-run. The differences from the UI are listed.

- The version is a release of the cluster's own distribution that the server
  offers for an upgrade: it is listed (`rancher get kubernetes-versions`) and
  has `serverArgs`, a field that command does not show. A server that has no
  release list for the distribution gives `CAPABILITY_UNSUPPORTED`: the command
  cannot check the version.
- A version of the other distribution is refused: Rancher does not change the
  distribution of a cluster.
- A version lower than the current one is refused. The UI lists older versions
  disabled. The release number compares as a number (`rke2r10` is above
  `rke2r9`); the UI compares it as text.
- An imported cluster is also refused a version that Rancher would not upgrade
  to because it compares the versions as text, where, for example, `rke2r10`
  is lower than `rke2r9`.
- When the version you give equals the current version, the command is refused
  if the upgrade is finished, and waits for the upgrade if it is not (see Waits).
- A version that is not MAJOR.MINOR.PATCH (a pre-release included) is refused,
  and so is a cluster whose current version is not: this CLI cannot compare such
  a version.
- A provisioned cluster that uses the in-tree azure cloud provider is refused
  Kubernetes 1.30 and newer, as the UI refuses it.
- A version that skips a minor, one that is not the newest patch of its minor
  and one newer than the default version are accepted with a warning.
- The current version of an imported cluster is the version it runs
  (`status.version.gitVersion`), else the version of its config. A cluster whose
  config version is lower than the version it runs is shown by the UI as
  manually upgraded; the command compares with the running version and warns.

### Imported clusters and version management

Rancher manages the version of an imported RKE2 or K3s cluster only while
version management is on: the annotation
`rancher.io/imported-cluster-version-management` of its management cluster is
`true`, or it is `system-default`, empty or absent and the setting
`imported-cluster-version-management` is `true`. The command refuses a cluster
with version management off, with another annotation value, with an unreadable
setting, or that Rancher paused for an etcd snapshot restore. When the
annotation is absent or empty, the update also sets it to `system-default`,
because Rancher's admission webhook denies an update without it. For a cluster
that has not reported its version or its distribution yet, the command fails
with a retryable error: try again later.

### Preview

The preview says how Rancher runs the upgrade (the order of the nodes and how
many at a time), whether drain is on, how many nodes run the current version,
and how to return to an earlier version. The upgrade cannot be reversed with
this command. To return to an earlier version, restore an etcd snapshot of type
Kubernetes version and etcd: it sets the Kubernetes version recorded in the
snapshot and restores etcd to its state when the snapshot was taken; changes
made after the snapshot are lost. On an imported cluster this works on Rancher
v2.16 and later. The preview names the newest successful etcd snapshot of the
cluster, or says that none is recorded or that the list could not be read. The
dry-run preview marks the upgrade as not reversible (`data.reversible` is false).

### Refusals while another operation runs

On a provisioned cluster, while an etcd snapshot, an etcd snapshot restore, a
certificate rotation or an encryption key rotation is in progress, the command
refuses with a `GENERIC` error that names the operation and, when Rancher reports
one, its state; the error is retryable except for a restore. The hint of the
refusal for a restore is `cluster restore-etcd-snapshot` with `--dry-run`; the hint
for any other operation is the command that waits for it (run it with `--apply
--yes` and without `--dry-run`). A certificate rotation with a service that the
`--service` flag of `cluster rotate-certificates` does not accept (for example
`supervisor`), or with a service twice, has no hint, and its refusal says to try
again after the operation ends. While an
upgrade is in progress the command does not refuse: the preview warns that the
new version replaces the version it upgrades to. If the RKEControlPlane cannot
be read, the command warns and does not refuse.

### Waits

`rancher get provisioning-cluster --wait` returns when the cluster's `Ready`
condition is `True`, which can be before or during an upgrade; `rancher cluster
upgrade` waits until Rancher reports the upgrade done, and running it again with
the same version waits again. A provisioned cluster is done when Rancher has
seen the update (`status.observedGeneration`), its `Updated` condition is `True`
and every node reports the version the command set; an imported cluster when
its `Upgraded` condition is `True` and it runs that version or newer.
`--timeout` defaults to 30m; `--wait=false` returns once the server accepts the
update, and the two together are refused.

- Output: `cluster/<name> upgraded to <version>` with `data.waited` true, and
  for a provisioned cluster `data.nodes`; with `--wait=false` `cluster/<name>
  upgrade requested` and `data.waited` false.
- A timeout, a cancel and a cluster deleted during the wait end with a
  `GENERIC` error that is not retryable and carries `committed` details: the
  upgrade was requested and goes on. The timeout error names the last state.
  To wait again, run the same command again with the same version: it changes
  nothing and waits.
- If your access to the cluster ends after the update, the command exits 0
  with a warning, `data.waited` false.
- If the nodes of a provisioned cluster cannot be listed, the preview warns and
  the wait ends when `Updated` is `True` and Rancher has seen the update,
  without checking the nodes.

### Access and completion

The Cluster Owner role grants `update` on the cluster. Rancher's proxy to the
local cluster refuses that update to a caller who cannot get the local cluster.
For such a caller the command writes through Rancher's Norman API, the API that
the Rancher UI uses. That preview comes from server reads (`previewSource:
serverReads`, `writeVia: normanAPI`). Rancher checks the request only when it is
sent. `--apply` reads the cluster again and stops with a retryable `CONFLICT` if
it changed. The request has the display name and the changed fields, with the
Kubernetes version. It has every annotation only when the command adds the
version management annotation. A change made after that read, or missing from it
because Steve's cache was behind, is not detected. The request can then
overwrite it, a rename or a Kubernetes version change included. A lost response
gives `outcomeUnknown`: run `rancher get cluster <id>` before you run the
command again.

Completion offers the clusters the command accepts and, after the cluster, the
versions it accepts except the version the cluster runs. It offers nothing to a
Cluster Owner with no other role, who types the name. An imported cluster that
is not on the first page of the list the Steve API returns is not offered; type
its name.

For an imported cluster with an upgrade pending, the command accepts the version
the cluster runs: it sets the version in the cluster's config back to that
version, and the pending upgrade does not run.

### Upgrade strategy

`rancher cluster set-upgrade-strategy <cluster>` sets how Rancher upgrades the
nodes of an RKE2 or K3s cluster: how many control plane and worker nodes it
upgrades at a time and whether it drains them first. It writes the strategy of
a provisioned cluster (`spec.rkeConfig.upgradeStrategy` of its provisioning
cluster) or of an imported cluster (`spec.rke2Config.rke2upgradeStrategy` or
`spec.k3sConfig.k3supgradeStrategy` of its management cluster). It previews
with a server-side dry-run. For a caller who cannot get the local cluster, an
imported cluster is written through Norman, as for `cluster upgrade` (see
"Access and completion"). A provisioned cluster needs `--apply --yes`; an
imported cluster needs `--apply` only. The command does not wait for an
upgrade: the strategy applies to the next upgrade, for a provisioned cluster
also to machine rollouts, and to an upgrade that is running.

    rancher cluster set-upgrade-strategy <cluster> --control-plane-concurrency 1 --worker-concurrency 10% --dry-run
    rancher cluster set-upgrade-strategy <cluster> --worker-drain --worker-grace-period 60 --apply --yes

- Flags of both kinds of cluster: `--control-plane-concurrency` and
  `--worker-concurrency` (how many nodes at a time), `--control-plane-drain` and
  `--worker-drain` (`--control-plane-drain=false` turns the drain off). A
  provisioned cluster takes a number or a percentage such as `10%`; Rancher
  checks it at the dry-run. An imported cluster takes a whole number of 1 or
  more, as the Rancher UI does.
- Flags of a provisioned cluster only: `--control-plane-drain-force` and
  `--worker-drain-force`, `--control-plane-delete-emptydir` and
  `--worker-delete-emptydir` (the option kubectl calls
  `--delete-emptydir-data` and Rancher stores as `deleteEmptyDirData`),
  `--control-plane-grace-period` and `--worker-grace-period` (whole seconds of
  1 or more, or `-1` for the pod's default, typed `--worker-grace-period=-1`),
  and `--control-plane-drain-timeout` and `--worker-drain-timeout` (a duration
  of 1s or more in whole seconds, for example `5m`).
- An imported cluster refuses those drain options: the upgrade plan of Rancher's
  system-upgrade-controller drains with force and has no other drain option;
  only `--control-plane-drain` and `--worker-drain` apply. A drain option typed
  with `--<group>-drain=false` of the same group is refused as a conflict.
- When the command turns drain on for a provisioned cluster whose drain is not
  enabled, it also writes the Rancher UI's value for each drain option the
  cluster does not have and the command line does not give: `deleteEmptyDirData`
  `true`, `disableEviction` `false`, `force` `false`, `gracePeriod` `-1` (the
  pod's default), `ignoreDaemonSets` `true`, `skipWaitForDeleteTimeoutSeconds`
  `0` and `timeout` `120` seconds. Rancher reads a drain that has no
  `gracePeriod` as `gracePeriod` 0, which gives a pod no time to stop. A drain
  that is already enabled gets no default, and a flag you type takes
  precedence. A value of 0 the cluster has is a value, not a missing one. A
  cluster Rancher has written has 0 and `false` for the options it was not
  given (`gracePeriod` 0, `deleteEmptyDirData` `false`), and the command keeps
  them, as the Rancher UI does; the preview warns when the command turns drain
  on and the cluster has `gracePeriod` 0 or `deleteEmptyDirData` `false`, and
  names `--<group>-grace-period` and `--<group>-delete-emptydir`, which change
  them.
- The local cluster and hosted clusters are refused, as for `cluster upgrade`.
  An imported cluster that has not reported its version, or whose version
  management annotation holds a value Rancher refuses, is refused too. An
  imported cluster with version management off is not refused: the preview warns
  that the strategy applies once version management is on. An imported cluster
  paused for an etcd snapshot restore is not refused either: Rancher applies the
  strategy once the restore ends and version management resumes. When the
  annotation is absent or empty, the update also sets it to `system-default`,
  because Rancher's admission webhook denies an update without it.
- A provisioned cluster is refused, with a retryable `GENERIC` error, while an
  etcd snapshot restore with `restoreRKEConfig` set to `all` is in progress:
  it would replace the upgrade strategy. Other operations do not stop the
  command. If the RKEControlPlane cannot be read, the command warns and does
  not refuse.
- The preview warns when an upgrade is in progress (the new strategy applies to
  it at once) and when a concurrency of 0 upgrades every node of a group at
  once. For an imported cluster it also warns when the command turns drain on
  (the drain then stays in Rancher's upgrade plan), when Rancher keeps the
  drain in that plan after drain is turned off, and when version management is
  off or cannot be read. A run whose values are already set succeeds, warns,
  and changes nothing.
- The Cluster Owner role grants `update` on the cluster.
- Completion offers the clusters the command accepts (one list of the
  provisioning clusters and one page of the management clusters in the Steve
  API; a Cluster Owner with no other role is offered nothing and types the
  name, and a cluster beyond the first page is not offered). It reads only the
  cluster objects and cannot see an etcd snapshot restore in progress. The two
  concurrency flags offer `1`, `2` and `3`. With the completion network opt-in
  on, the grace period and
  drain timeout flags offer values for a provisioned cluster typed before them,
  and none for an imported cluster or after `--<group>-drain=false` of the
  same group.
- Output: `cluster/<name> upgrade strategy set`; `data` is the written cluster.

## Day-2 operations on imported clusters

Rancher takes etcd snapshots of an imported RKE2 or K3s cluster, restores them,
rotates the cluster's secrets encryption key and rotates its certificates
through four kinds of objects on the local cluster: `etcd-snapshot-save`,
`etcd-snapshot-restore`, `encryption-key-rotation` and `certificate-rotation`.
`rancher create resource -f` creates them, after it checks the cluster. A
provisioned cluster has its own commands (see "Taking an etcd snapshot of a
provisioned cluster"); the checks refuse an object for one.

The manifest is the object the Rancher UI creates. Its namespace is the cluster's
id, it sets `metadata.generateName`, `spec.ttl: 60` and `spec.clusterRef`:

    cat > save.yaml <<'EOF'
    apiVersion: operation.cattle.io/v1alpha1
    kind: ETCDSnapshotSave
    metadata:
      namespace: c-m-abcde
      generateName: c-m-abcde-
    spec:
      ttl: 60
      clusterRef:
        apiVersion: management.cattle.io/v3
        kind: Cluster
        name: c-m-abcde
    EOF
    rancher create resource -f save.yaml --dry-run
    rancher create resource -f save.yaml --apply
    rancher get etcd-snapshot-save <name> --cluster c-m-abcde --wait

The preview of a manifest with `metadata.generateName` and no name shows the
prefix, such as `etcdsnapshotsaves/c-m-abcde-*`; the result of `--apply` names
the object Rancher created. A snapshot needs `--apply`. A restore, an encryption
key rotation and a certificate rotation need `--apply --yes`, because each
changes the cluster in a way the CLI cannot undo. Every preview says the create
is not reversible: deleting the object does not undo what Rancher did.

What Rancher does, as the preview warns:

- A snapshot: Rancher takes an etcd snapshot on every etcd node, then restarts the
  Kubernetes server on each etcd node, one node at a time. Each snapshot appears
  as an `etcd-snapshot` object in the cluster's namespace once Rancher reads it
  from the cluster; list them with `rancher get etcd-snapshot --namespace
  <cluster id>`. Rancher deletes the object `spec.ttl` seconds after it ends.
- A restore: Rancher stops Kubernetes on every node: the cluster's API server
  is down until the restore ends. It removes the server certificate and
  credential directories (`server/tls`, `server/cred`) on the etcd and control
  plane nodes, replaces the cluster's etcd data with the snapshot named in
  `spec.args.name`, and starts the nodes again one at a time. Every Kubernetes
  object created or changed after the snapshot was taken is lost, objects
  deleted since then come back, and Rancher deletes the Node objects of nodes
  that are no longer part of the cluster. A restore that fails can leave the
  cluster stopped.
- An encryption key rotation: Rancher creates a new secrets encryption key,
  re-encrypts every Secret with it, then restarts the Kubernetes server on each
  etcd and control plane node, one node at a time. Rancher asks for an etcd
  restore when a rotation fails, and changes made after the newest etcd snapshot
  cannot be restored then.
- A certificate rotation: Rancher issues new certificates for the services in
  `spec.args.services`, every service when it is empty, and restarts those
  services one node at a time.

What Rancher does on each of these is read from Rancher's source and not checked
against a running server.

### The checks of a create

A manifest is checked before the dry-run. A refusal is `VALIDATION` and sends no
request that changes anything. First the manifest alone:

- `spec.clusterRef` names a management cluster: apiVersion
  `management.cattle.io/v3`, kind `Cluster`, no namespace, a name.
- The object's namespace is the cluster's id from `spec.clusterRef.name`.
- A restore sets `spec.args.name`, the name of an `etcd-snapshot` object in the
  same namespace.
- `spec.paused` is not `true`: Rancher does not start a paused object, and the
  CLI does not un-pause one that has not started.
- `spec.ttl` of 0 or none is a warning: Rancher deletes the object a few seconds
  after the operation ends, and a wait can then answer `NOT_FOUND`.

Then the server, read with the user's own credentials. The management cluster is read through the Steve
API, because a Cluster Owner can read it by name only there:

- A cluster that does not exist is `NOT_FOUND`.
- The cluster is ready: its `Connected` condition is `True`, or, with no such
  condition, its `Ready` condition, as the Rancher UI offers day-2 operations only
  on a ready cluster.
- The cluster is not the local cluster, not a cluster Rancher provisions
  (annotation `provisioning.cattle.io/administrated` is `true`), not a Rancher
  Turtles cluster (a label `cluster-api.cattle.io/capi-cluster-owner` or
  `cluster-api.cattle.io/capi-cluster-owner-ns`), not a Harvester cluster, and an
  RKE2 or K3s cluster by its driver or its label `provider.cattle.io`.
- Day-2 operations are on for the cluster: the annotation
  `rancher.io/operations-enabled` is `true`, or it is absent, `system-default` or
  any other value and the setting `imported-cluster-day2-ops-enabled` is `true`.
- The features `imported-day-2-ops` and `provisioningv2` are on. Rancher does not
  create a `provisioningv2` Feature object; without one the feature is on, and the
  check passes.
- A restore: the `etcd-snapshot` exists, belongs to the cluster, is successful and
  was taken after the cluster was imported into Rancher. `spec.args.restoreMode`
  is one of the modes the Rancher UI offers for the cluster and the snapshot:
  `none`; `kubernetesVersion` and `all` only while version management is on for
  the cluster; of those, the ones the snapshot's annotation
  `etcdsnapshot.rke.io/restore-mode-options` lists. With no `restoreMode`, a
  warning says which mode the UI would preselect. The closing warning says to
  which snapshot time the cluster goes back and that every later change is lost.
- An encryption key rotation: the cluster has an etcd snapshot of any status, as
  the Rancher UI requires. A warning gives the age of the newest when it is a day
  old or more.
- A certificate rotation: every service in `spec.args.services` is one the
  cluster's distribution has, and the error lists them. Rancher runs the commands
  of RKE2 when `status.provider` is `rke2` and of K3s otherwise.

A read that fails (for example a 403 on a Setting, or on the management cluster
for a standard user, also when the id names no cluster) is a warning, and the
checks that needed it are left out; only the two cases of a missing cluster and a
missing snapshot are errors. The dry-run then decides. After the dry-run, every
field under `spec` that the manifest sets and the server's answer lacks is
refused: the server removed it because its version of the kind has no such
field. `spec.args.restoreMode` of a restore and `spec.cancel` of any kind are
`CAPABILITY_UNSUPPORTED` and name Rancher v2.16, which added them. A field with a
null value is not compared, and a list passes when the response keeps its
field; its entries are not compared.

The restore mode checks run only while the server serves `certificate-rotation`,
which Rancher v2.16 added together with `spec.args.restoreMode`. That the two
arrive together is read from Rancher's source and not checked against a running
server.

### Waits, patch and delete

`rancher get <kind> <name> --cluster <id> --wait` waits for the condition
`Succeeded`. It ends at once with an error, `<name> failed: <reason>: <message>`,
when the `Failed` or the `Canceled` condition is `True`. Phase `Pending` is not an
error: Rancher runs one operation at a time on a cluster and keeps the others
pending. With a `spec.ttl` of 0 the object can be deleted before the wait sees
it.

`patch` changes `spec.paused` and `spec.ttl` only; a change to another field of
`spec` is refused with the path, and the error says to create a new object.
Un-pausing an object that has not started is refused, because a patch does not
check the cluster: delete it and create it again from a manifest, which does. Un-pausing one
that is part way through carries the same warning as the create. `delete` before
the operation ends warns that Rancher's work stops part way, which can leave the
cluster in an unstable state; `delete <kind> <name> --cluster <id>` waits until the
object is gone.

### Versions and access

The kinds need Rancher v2.15, and `certificate-rotation` and the fields
`spec.args.restoreMode` and `spec.cancel` need v2.16. The CLI reads the group list
and the resource list of `operation.cattle.io` on the local cluster
(`/k8s/clusters/local/apis`), not a version number; a server that lacks the group
or the resource answers `CAPABILITY_UNSUPPORTED` with the Rancher version that
added it. When the features `provisioningv2` and `imported-day-2-ops` are both
off, a v2.15 server lacks the group as well, and that error says to upgrade the
server, which does not help: turn the feature `imported-day-2-ops` on.

The Cluster Owner role grants every verb on these kinds in the cluster's
namespace. Rancher's proxy to the local cluster can refuse the features and the
settings to a caller who cannot get the local cluster. The check then reads them
through the Steve API as the caller. When that fails too, the check warns and
goes on.

## k3k clusters

`rancher create k3k-cluster <name> --cluster <c> --namespace <ns>` creates one k3k Cluster (`clusters.k3k.io`), the
object that the k3k controller runs a virtual cluster from, on the host cluster `--cluster`. It previews the object with a
server-side dry-run; `--apply` creates it and waits until the `Ready` condition of the k3k Cluster is True
(`--timeout`, default 10m; `--wait=false` returns once it is created). `rancher get k3k-cluster` lists them with the
CRD's columns MODE, STATUS and POLICY.

- The namespace must exist. A missing one is NOT_FOUND, with the `create namespace` command as the hint.
- A field that is not set by a flag keeps k3k's default: one server, shared mode, dynamic persistence of 2G. The Rancher UI form
  writes `storageRequestSize: 5Gi` and turns on the sync of StorageClasses; add
  `--storage-request-size 5Gi --sync-storage-classes` for the same object.
- `--k8s-version` takes the K3s version in either form, `v1.35.10-k3s1` or `v1.35.10+k3s1`, and writes the image tag
  form, with `-`. Without it the virtual cluster runs the host cluster's version. Completion offers the K3s releases of
  the Rancher server.
- When the namespace has the label `policy.k3k.io/policy-name`, the command reads that VirtualClusterPolicy and, as the
  Rancher UI does, writes its `allowedMode` to `spec.mode` and its `sync`, `defaultNodeSelector`,
  `defaultServerAffinity` and `defaultAgentAffinity` to `spec.sync`, `spec.nodeSelector`, `spec.serverAffinity` and
  `spec.agentAffinity`. It refuses a `--mode` other than the policy's `allowedMode`, which the controller would refuse
  only after the create, and `--node-selector` and the `--sync-*` flags, whose fields the policy replaces. When it
  cannot read the namespace, it warns and copies nothing. When it cannot read the policy, it warns, copies nothing and
  still refuses `--node-selector` and the `--sync-*` flags; the controller applies the policy after the create.
- `--agents`, `--agent-arg` and `--agent-env` need virtual mode. `--sync-ingresses` and `--sync-priority-classes`
  need shared mode. Mode `hcp` needs an `--expose` other than `none`. `--expose ingress` needs a host name in
  `--tls-san`. `--server-port` and `--etcd-port` need `--expose load-balancer` or `node-port`.
  `--storage-class-name` and `--storage-request-size` conflict with `--persistence-type ephemeral`.
  `--ingress-class-name` needs `--expose ingress`.
- `--server-port` with `--expose load-balancer` needs k3k 1.3.0 or later. The command reads the version from the app
  `k3k-system/suse-virtual-cluster-engine`, which the Rancher UI's Install K3K button installs, as the Rancher UI
  reads it (a pre-release such as `v1.3.0-rc2` counts as 1.3.0), and allows the flag when it cannot read one.
- `--server-port` and `--etcd-port` take a port from 1 to 65535. With `--expose node-port`, k3k does not expose a port
  outside 30000 to 32767, the range of the node ports that k3k allocates. The command writes such a port, as the
  Rancher UI does, and the preview warns about it. To leave a load balancer's port unexposed, set it to 0 or a
  negative number from a manifest: k3k reads either as no port.
- Before the dry-run, the command reads the discovery of the host cluster: a cluster that does not serve the `k3k.io`
  API is refused with CAPABILITY_UNSUPPORTED and what to install. It also lists the apps in `k3k-system` and
  warns when there are none, because the k3k chart keeps its CRDs after an uninstall. Every `k3k-cluster` command
  (`get`, `patch`, `delete`, and `create resource` with `--cluster`) reads the same discovery; a discovery that
  cannot be read never blocks.
- The wait ends at once when the controller sets `Ready` False with the reason `ValidationFailed`, for example for
  a k3k Cluster named `system` or a mode that the policy does not allow; the error has the condition's message.
- `--server-env` values are written as typed to the k3k Cluster's spec. A secret value belongs in a Kubernetes Secret that the k3k
  Cluster mounts with `spec.secretMounts`; set that field from a manifest.
- Secret mounts, affinities, annotations, the load balancer class, the token Secret, custom CAs, resources and the
  other fields with no flag are set from a manifest: `rancher create resource -f <file> --cluster <c> --namespace <ns>`.
- The command creates only the k3k Cluster. Rancher does not import it: it has no row in `get cluster` and no Rancher kubeconfig.
  On Rancher Prime, with the SUSE Virtual Clusters extension installed, the Rancher UI creates a virtual cluster and imports it in one step:
  Cluster Management > Create > K3K (listed as K3K under Create a Virtual Cluster).
  The extension is not installed by default. To install it, run `rancher extension add-repository rancher-ui-plugins --dry-run`
  (skip it when the repository is added) and add `--apply` after reading the preview, then run
  `rancher extension install virtual-clusters --dry-run` and add `--apply` after reading the preview; the Extensions page of the
  Rancher UI installs it too (see [Extensions](#extensions)).
  After `--apply`, the result carries a warning that says Rancher does not import the k3k Cluster and gives this route and the two commands.
- On Rancher Prime, `create virtual-cluster` creates a k3k Cluster and imports it, and
  `create virtual-cluster <name> --cluster <c> --from-k3k-cluster <ns>/<name>` imports an existing one; see
  [Virtual clusters](#virtual-clusters).

`rancher get virtual-cluster-policy --cluster <c>` lists the VirtualClusterPolicies (`virtualclusterpolicies.k3k.io`,
short name `vcp`) of the host cluster `<c>`, with the columns MODE (`spec.allowedMode`) and ASSIGNED-PROJECTS (the
annotation `policy.k3k.io/ui-project-ids`, in which the Rancher UI keeps the projects that it assigns the policy to).
A policy has no namespace. The k3k controller applies a policy to each namespace of the host cluster that has the
label `policy.k3k.io/policy-name` with the policy's name, and to the k3k Clusters in it;
`rancher get namespace --cluster <c> --selector policy.k3k.io/policy-name=<name>` lists those namespaces.

- `rancher create resource -f <file> --cluster <c> --dry-run` previews a policy from a manifest; add `--apply --yes`
  after reading the preview. While the k3k controller runs, it creates in each namespace of the policy a NetworkPolicy
  unless `spec.disableNetworkPolicy` is true, a ResourceQuota from `spec.quota` and a LimitRange from `spec.limit`. It
  sets the `pod-security.kubernetes.io` labels from `spec.podSecurityAdmissionLevel` and removes them when the field is
  not set. A k3k Cluster there whose `spec.mode` is not the policy's `allowedMode` gets the `Ready`
  condition False with the reason `ValidationFailed`. With no controller running, none of this happens until it
  starts. The preview warns about this.
- `rancher patch virtual-cluster-policy <name> --cluster <c>` changes a policy and requires `--apply --yes`. While the
  k3k controller runs, it applies a change of `spec` to each namespace of the policy and to the k3k Clusters in them,
  and it can recreate their server and agent pods; with no controller running, this happens when it starts. The
  preview warns about it. k3k does not let `spec.allowedMode` change: the server's dry-run refuses such a patch.
- `rancher delete virtual-cluster-policy <name> --cluster <c>` deletes a policy and waits until it is gone. While the
  k3k controller runs, it first removes the label `policy.k3k.io/policy-name` from each namespace of the policy. It also
  removes the `pod-security.kubernetes.io` labels when the policy sets `spec.podSecurityAdmissionLevel`; it does not
  restore labels that the namespace had before. Then it removes the finalizer `policy.k3k.io/finalizer` of the policy. A
  label that it cannot remove stays. Kubernetes deletes the
  NetworkPolicy, ResourceQuota and LimitRange that the policy created, and the k3k Clusters in those namespaces can
  have their pods recreated. The namespaces stay.
- With no k3k controller running, a policy that has the finalizer stays and the delete waits until `--timeout`; start
  the controller and it finishes the delete. A policy that no controller has seen has no finalizer: its delete ends at
  once and every label stays. The controller reports an error for each k3k Cluster in a namespace whose label has the
  name of a policy that does not exist; the `rancher get namespace` command above lists the namespaces that have the
  label.
- Every `virtual-cluster-policy` command reads the discovery of the host cluster, as the `k3k-cluster` commands do.

## Virtual clusters

Which command:

- `rancher create virtual-cluster <name> --cluster <c> --namespace <ns>` (Rancher Prime) creates a virtual cluster that
  Rancher manages, as the Rancher UI's Create a Virtual Cluster (K3K) does: the k3k Cluster and the Rancher cluster that
  imports it. The virtual cluster then has a row in `get cluster` and can have members, and
  `rancher kubeconfig --cluster <id>` gives its kubeconfig.
- `rancher create k3k-cluster` creates only the k3k Cluster object, which is not imported into Rancher
  (see [k3k clusters](#k3k-clusters)). On Rancher Prime,
  `rancher create virtual-cluster <name> --cluster <c> --from-k3k-cluster <ns>/<name>` imports it later.

On Rancher Prime with the SUSE Virtual Clusters extension installed, the Rancher UI does the same at Cluster Management >
Create > K3K. The commands need no extension.

`create virtual-cluster` and `delete virtual-cluster` are Rancher Prime commands: every edition lists them with
`[Prime]`. On a server that is not Rancher Prime they are refused with PRIME_REQUIRED, as every Rancher Prime command
is, before any request but the read of the edition. When the edition cannot be read, the refusal has the code of the
failed read, or GENERIC when the server's response does not say whether it has Rancher Prime.

`create virtual-cluster` previews each object with its own server-side dry-run, and `--apply` creates them in this order,
the objects on the host after the command has read the Rancher cluster id and the manifest URL:

1. the provisioning cluster `fleet-default/<name>`, with no spec and the annotations that the Rancher UI writes:
   `ui.rancher/provider: k3k`, `ui.rancher/parent-cluster` (the host's id), `ui.rancher/parent-cluster-display`,
   `ui.rancher/k3k-namespace`, `ui.rancher/k3k-mode` and `rancher.io/imported-cluster-version-management: "false"`,
   and the `field.cattle.io/creatorId` annotation that `create cluster` sets;
2. the k3k Cluster in the namespace `--namespace` of the host cluster `--cluster`, from the flags of `create k3k-cluster`,
   with the same namespace and policy rules. A field that is not set by a flag gets the Rancher UI form's default:
   `storageRequestSize: 5Gi` (not with `--persistence-type ephemeral`) and the sync of StorageClasses on
   (`--sync-storage-classes=false` turns it off), unless the namespace's policy sets `spec.sync`;
3. the ConfigMap `import-<name>` in the k3k Cluster's namespace, with the script of the import and, when the setting
   `cacerts` has a value, Rancher's CA certificates, written with `immutable: true`: Kubernetes refuses any change of its
   data;
4. the Secret `import-<name>` with the manifest URL of the new Rancher cluster (key `url`), written after the URL is
   read; it carries the annotation `cli.rancher.io/import-script`;
5. the Job `import-<name>` (`backoffLimit: 4`), which mounts the Secret `k3k-<name>-kubeconfig` that k3k writes and
   installs the Rancher cluster agent in the virtual cluster; it reads the manifest URL from the Secret. Its image is the value of the setting `shell-image`, else
   `rancher/shell:v0.7.0`, with the value of `system-default-registry` in front when the image has no registry host, as
   the Rancher UI picks it. The script verifies Rancher's certificate. Before it runs the script,
   the Job copies the script and the CA file into a new directory of its pod and checks the sha256 of each copy against
   the hashes in its command, which Kubernetes does not let anyone change after the Job is created (a Job's pod template is
   immutable); it then runs the copied script. A ConfigMap that changed after the preview stops the command with CONFLICT
   before the Job is created; one that changed after that fails the Job, and the wait reports it.

- The Job needs the manifest URL of the new Rancher cluster, which exists only after the provisioning cluster is
  created. The command reads it within 2m from the default cluster registration token of that cluster: it reads a refused (403) or
  missing (404) token again and never creates a token. The URL is only in the Secret: the preview's Secret has a placeholder in
  its place, the pod template of the Job that the preview shows is the one that `--apply` creates, and no output shows the URL. Each host object that the run creates
  (the k3k Cluster, which `--from-k3k-cluster` does not create, the ConfigMap, the Secret and the Job) has the labels
  `cli.rancher.io/virtual-cluster-id`, whose value is the Rancher cluster id (the `status.clusterName` of the
  provisioning cluster), and `cli.rancher.io/virtual-cluster-uid`, whose value is the `metadata.uid` of the provisioning
  cluster. In the preview the id label has the
  placeholder `the-rancher-cluster-id` when the run creates the provisioning cluster or the provisioning cluster has no
  `status.clusterName` yet, and the uid label has the placeholder `the-provisioning-cluster-uid` when the run creates the
  provisioning cluster; `--apply` creates the objects with the values. Writing the Secret makes the run destructive: it requires
  `--apply --yes`.
- `--cluster local` and a virtual cluster as the host are refused, as the Rancher UI offers neither. When you cannot list
  the provisioning clusters in `fleet-default` through the Kubernetes API and, after a 403, in any namespace through the
  Steve API, the command stops before any write, with the refused list in the error: it cannot tell whether the host is a
  virtual cluster. It stops the same way when the Kubernetes API refuses that list, and the list that the Steve API
  returns has no provisioning cluster for the host; the Steve API returns only the provisioning clusters that you can
  get. It also stops before any write, with the error of the read, when it cannot read the management cluster of the host
  through the Steve API. The display name of that cluster goes into the annotation `ui.rancher/parent-cluster-display`; a
  host with no display name has its id there.
- `--from-k3k-cluster <ns>/<name>` imports an existing k3k Cluster (from `create k3k-cluster`, a manifest or the k3k CLI)
  and writes the objects of the list above except the k3k Cluster; it does not label the k3k Cluster, and
  `delete virtual-cluster` lists a k3k Cluster without the labels as not deleted, with the command that previews its
  delete. Its name part must equal `<name>`; it is refused with `--namespace` and with every flag
  that sets a field of the k3k Cluster. The preview warns when the k3k Cluster is not ready.
- The wait (`--timeout`, default 15m; `--wait=false` returns once the objects are created) ends when the k3k Cluster's
  `Ready` condition is True, the Job's `Complete` condition is True and the Rancher cluster is Active (the state that the
  Rancher UI shows for it). A Job whose `Failed` condition is True ends the wait with the condition's message; the remedy
  is given for a Job that this CLI wrote. A timeout on the Job gives the waiting reason of its pod, such as `ImagePullBackOff`.
- When the command runs again, it keeps the provisioning cluster that exists, once it has checked its creator, and a k3k
  Cluster given with `--from-k3k-cluster`, as it is. It keeps the other host objects that exist and have the labels of the
  provisioning cluster. It replaces a ConfigMap whose data differs from the one that this CLI writes or that is not
  immutable; the Secret, with its Job; and a Job that has failed, whose ConfigMap is replaced, or that has no
  `cli.rancher.io/import-script` annotation with the sha256 of this CLI's script. The run ends with CONFLICT before any
  write at an import object without those labels, and at a k3k Cluster without them when `--from-k3k-cluster` is not
  given; when the run creates the provisioning cluster, it ends with CONFLICT at any import object that exists, and at a
  k3k Cluster that exists when `--from-k3k-cluster` is not given. The preview has a dry-run delete with the object's resourceVersion, the
  delete is sent with it, and the run requires `--yes`. If an earlier run stopped before the Rancher cluster was Active,
  the command goes on from there. A virtual cluster whose Rancher cluster is Active is refused with
  CONFLICT: `virtual cluster <name> exists and is imported`. When the command cannot read the Rancher cluster of an
  existing provisioning cluster, it stops with the error of that read before any write.
- A failure after the first write stops, lists each object with its outcome, and has the hint that previews
  `delete virtual-cluster <name>`. The command deletes nothing itself.

`rancher delete virtual-cluster <name>` reads the provisioning cluster `fleet-default/<name>` and refuses one without
`ui.rancher/provider: k3k` (`delete provisioning-cluster` deletes it). It deletes the provisioning cluster, then, on the
host cluster and in the namespace of its annotations `ui.rancher/parent-cluster` and `ui.rancher/k3k-namespace`, the
Job `import-<name>` with its pod, the ConfigMap `import-<name>`, the Secret `import-<name>` and the k3k Cluster `<name>`,
each only when it has the labels `cli.rancher.io/virtual-cluster-id`, with the Rancher cluster id (`status.clusterName`)
as its value, and `cli.rancher.io/virtual-cluster-uid`, with the uid of the provisioning cluster; the namespace stays.
An object of those names that does not have the two labels, or has other values, is listed as not deleted, with the
command that previews its delete, and a warning gives how many are left; the exit code is 0. Each
delete is previewed with a dry-run and sent with the resourceVersion of its read; it is destructive (`--apply --yes`) and
waits until each object is gone (`--timeout`, default 5m). An object that is already gone is listed as already gone, and the command goes
on. A host object that you cannot get stops the command before any delete, and so does a failed read of the management
cluster of the host through the Steve API: the error has the code of that read, and the command in its hint previews
`delete provisioning-cluster <name>`.
The command also stops before any delete when it cannot tell whether the host is a virtual cluster: when you cannot list
the provisioning clusters in `fleet-default` through the Kubernetes API and, after a 403, in any namespace through the
Steve API, and when the Kubernetes API refuses that list and the list that the Steve API returns has no provisioning
cluster for the host. A host that does not serve the `k3k.io` API is refused with
CAPABILITY_UNSUPPORTED.

On every edition, `delete provisioning-cluster` of a virtual cluster deletes only the provisioning cluster and warns that
the k3k Cluster, the Job and the ConfigMap, and the Secret `import-<name>` when there is one, stay on the host; `delete k3k-cluster` of a k3k Cluster that a Rancher cluster
imports warns that the Rancher cluster stays and loses its cluster agent. Each warning gives a command to run next.
On Rancher Prime it is `delete virtual-cluster`, which deletes the Rancher cluster and the host objects that have the
labels of the provisioning cluster; the warning of `delete provisioning-cluster` also gives the commands that preview
the delete of each host object. On any other edition it is `delete k3k-cluster` in the warning of
`delete provisioning-cluster` and `delete provisioning-cluster` in the warning of `delete k3k-cluster`. The warning of `delete provisioning-cluster` gives no
command when the annotations `ui.rancher/parent-cluster` and `ui.rancher/k3k-namespace` do not both have a value.

## Installing, upgrading and uninstalling apps

`rancher app install <release>` installs a chart from a ClusterRepo as a Helm
release, `rancher app upgrade <release>` changes an installed release (a newer
version, an older one or new values), and `rancher app uninstall <release>`
removes one. Rancher does the work: it fetches the chart, runs Helm in a pod of
its own and records the release as an App. The CLI renders no chart, stores no
release and runs no `helm`. All three commands require `--cluster` (`local` for
the local cluster) and `--namespace`; the namespace `default` is never assumed.
`app install` also requires `--repo` and `--chart`. Without `--wait` all three
return once Rancher accepts the request. `--wait` and `--timeout` wait for the
end of Helm's run (see "What follows the request").

**The preview comes from server reads.** Rancher's install and upgrade actions
have no dry-run. The CLI never sends the uninstall action's `dryRun` option. `--dry-run`
therefore builds the preview from what the server answers to reads, and the
Effect says so: `previewSource` is `serverReads` (every other mutation says
`serverDryRun`, except `extension install`, `extension upgrade` and
`extension uninstall`, and `node drain` and `node stop-drain` for a caller
without access to Rancher's local cluster, and except the cloud credential
writes through Norman, and `cluster upgrade` and `cluster set-upgrade-strategy`
of an imported cluster for a caller that the local cluster's proxy refuses),
`resourceVersion` is empty and `conflictDetection` is false.
Every preview warns that it comes from server reads and names who Helm runs as.
For an install that is the ClusterRepo's `spec.serviceAccount` in its
`spec.serviceAccountNamespace` (both set, the namespace holding no `:`). For an
uninstall it is `spec.serviceAccount` of the ClusterRepo the App names in its
`catalog.cattle.io/ui-source-repo-type` and `catalog.cattle.io/ui-source-repo`
annotations, in the App's namespace (the same `:` rule). For an upgrade it is
the same as for an install, taken from the ClusterRepo `--repo` names, or from
the ClusterRepo the App came from when you give no `--repo`. Otherwise it is
you.

What the preview proves, each from a server answer:

- the ClusterRepo exists on the cluster, is enabled, and you can read it;
- the chart and version are in the index Rancher serves for the cluster, and
  the chart's annotations that Rancher's server never reads, but the Rancher UI
  does and this command enforces, pass: the fixed namespace and release name,
  `catalog.cattle.io/requires-gvr` and `catalog.cattle.io/permits-os`. The
  annotations come from the chart's entry in the index; only an entry with none
  falls back to the chart metadata of the version's info link. The management
  cluster is read once for every install. When the server refuses that read,
  the `permits-os` check is skipped with a warning when it applies, and the
  cluster values and the cluster's registry are left out with a warning of
  their own (see "Values added by the CLI"); any other failure of that read is
  the command's error;
- the App is absent for an install, and present for an uninstall;
- no operation for the release is running or was just created (for an
  uninstall, under the App's `spec.name`), when you can list operations in the
  namespace (otherwise a warning says it was not checked);
- the namespace exists and you can read it;
- who Helm runs as.

The Diff of the values sent shows the path of every value, `<hidden>` for a
value from your files, and the value itself for a value the CLI added and for
a string registry host, for a chart that declares a registry path.

What it cannot prove:

- that Helm's writes of the chart's resources are allowed, pass admission
  webhooks or are valid: Rancher checks them only when Helm runs them;
- that a service account the ClusterRepo names has the rights the chart needs;
- that the values pass the chart's `values.schema.json`, or that the chart's
  hooks succeed;
- that the chart's content when Helm runs is the content previewed;
- that nothing changes the release between the request and the start of Helm in
  the pod, which can be minutes;
- which resources an upgrade or an uninstall changes or deletes, and which
  hooks an upgrade runs;
- which image pull secrets Rancher creates, changes or deletes for the
  release: the install preview warns "Rancher may create, change or delete
  image pull secrets for this release; the preview cannot list them", and the
  uninstall preview warns "Rancher may delete image pull secrets for this
  release; the preview cannot list them".

**Gates.** `app install` needs `--apply`. `app upgrade` and `app uninstall` need
`--apply --yes`. There is no resourceVersion precondition. With `--apply` the CLI
reads the App, the operations and, for an install or an upgrade, the index entry
of the version again (an upgrade that stays on a version the index no longer
lists has no entry to read), and refuses with `CONFLICT` (retryable) when the
App or the chart's content changed, the index cannot be read again, or an
operation started since the preview; run the command again to see a new preview.
This is a check before the request, not a precondition: without `--wait` nothing
checks for a change after the request is sent, and the result says so. When the
connection fails, or the request times out or is stopped, after it was sent, or
the server responds with 500, 502 or 504 (a 500 that refuses the pod Rancher
runs Helm in is the exception in the next paragraph), the CLI does not know
whether Rancher ran the action. Every other status keeps its code from the
error codes table. The CLI reports `GENERIC`, not retryable, with
`outcomeUnknown: true`. The hint is the command that lists the operations, and
the message also names the command that shows the App; read them before you
run the command again, because a second
request runs Helm a second time. An install or an upgrade sends a request id in
the chart's annotations (`cli.rancher.io/request-id`) and prints it in this
error.

**A refused Helm pod.** When Kubernetes admission refuses the pod Rancher
runs Helm in (a ValidatingAdmissionPolicy, a ResourceQuota, a LimitRanger or Pod
Security admission), Rancher 2.14 to 2.16 answer the install, upgrade or
uninstall with a 500 whose message begins `pods "helm-operation-<id>" is
forbidden: ` (the id is empty when admission ran before Rancher generated the
pod's name). When the text after it is an admission text, the CLI reports it as
it reports a 403 with that text: VALIDATION (exit 2), or a retryable GENERIC
ending " - retry later" for a temporary refusal, with the server's text up to
2048 bytes and no hint. The message says Rancher created no operation for the
request. Fix the policy or the values, then try the command again. A 403 that
carries the same refusal gets the same message. On Rancher 2.15 and later, or
when the CLI cannot read the server's version, Rancher may already have created,
changed or deleted the image pull secrets it manages for the release before it
created the pod, and the message says so; each refused attempt also leaves one
ClusterRoleBinding named `helm-op-...`, which Rancher's own cleanup may remove
later. One case remains: Rancher's Kubernetes client retries a pod create when
the API server says it may not have finished, and the retry can be refused while
the first pod exists. Then "created no operation" does not promise that Helm did
not run. A 500 that names another object, a 502, a 504 and an admission
webhook's denial of the pod keep the error above that says the CLI does not know
whether Rancher ran the action.

**Values come only from files.** `--values <file>` is repeatable; the files merge
in the order given (maps merge key by key; any other value replaces the earlier
one). `--values -` reads stdin, once, and is refused when stdin is a terminal.
`--values -` also drops every byte order mark at the start of stdin (Windows
PowerShell 5.1 sends one mark before piped text, and two when `$OutputEncoding`
is `[System.Text.Encoding]::UTF8`), and so does a file given to `--values`.
There is no flag that takes a value on the command line. The preview lists the
path of every value from your files (`values.auth.password: <hidden>`), never
the value, except the registry host, for a chart that declares a registry path
(below), where it shows the value sent when it is a string. The error
about a values file that cannot be read names the position of its `--values`
argument and gives the reason the operating system gives, never the path, which
may be a pasted secret: for example `the 2nd --values cannot be read: <reason>`,
or `cannot read stdin for the 2nd --values` for `-`. Any other error about a
values file names the file and at most a line number, never text from the file.

**Values added by the CLI.** As the Rancher UI does, `app install` adds these
values to every chart, each unless your files set a value on that path (a value
set to `""`, `null`, `false` or `0` counts as set and is sent as the file has
it); a parent your files set to anything but a mapping (`global`,
`global.cattle`, `global.cattle.windows`) blocks every path below it:

| Value | Source |
|---|---|
| `global.cattle.clusterId` | the cluster id |
| `global.cattle.clusterName` | the management Cluster's `spec.displayName`, else `metadata.name` |
| `global.cattle.systemProjectId` | the name of the cluster's Project labeled `authz.management.cattle.io/system-project=true` among the Projects you can list, `""` when none is listed |
| `global.cattle.url` | the `server-url` Setting: its value, else its default |
| `global.cattle.rkePathPrefix` | the management Cluster's `spec.rancherKubernetesEngineConfig.prefixPath`, else `""` |
| `global.cattle.rkeWindowsPathPrefix` | the management Cluster's `spec.rancherKubernetesEngineConfig.winPrefixPath`, else `""` |
| `global.cattle.windows.enabled` | `true`, only when the cluster has Windows workers |

For a chart whose default values declare `global.cattle.systemDefaultRegistry`
or `global.systemDefaultRegistry` (with any value), the CLI also sets both paths
to one registry value, the first of:

1. `--system-default-registry <host>`;
2. the non-empty string at `global.cattle.systemDefaultRegistry`, else at
   `global.systemDefaultRegistry`, in your files' values merged over the chart's
   default values;
3. the management Cluster's `spec.importedConfig.privateRegistryURL`, else
   `spec.clusterSecrets.privateRegistryURL`;
4. the `system-default-registry` Setting: its value, else its default (which can
   be `""`).

For the registry, the private registry of an RKE1 cluster
(`rancherKubernetesEngineConfig.privateRegistries`) is not read, which the
Rancher UI does read.

`--no-system-default-registry` sends neither path, also when a values file sets
one; the preview then warns. The two flags together, and either flag on a chart
that declares neither path, are `VALIDATION`; `--system-default-registry` is also
`VALIDATION` where your files set a parent of a registry path to a value that is
not a mapping. When your files block either registry path that way and no flag is
given, the CLI adds neither path.

A source you cannot read (HTTP 403) leaves its values out, with one warning
that names the source and the values: the management Cluster (and the cluster's
registry), the `server-url` Setting, the Projects of the cluster, and the
`system-default-registry` Setting (the registry values are then sent empty). A
Setting or a list of Projects that is not found counts as `""`. One warning lists
the paths the CLI added.

Where values live on the server: the operation's Secret in `cattle-system`
until Rancher removes the operation, and the release's Secret in the release
namespace. Anyone who can read those Secrets reads the values.

The CLI replaces a value with `<hidden>` in the error answer of the install,
upgrade or uninstall action: each string value of 4 characters or more from your
files (for an upgrade, also from the release's values it sends), each line of 4
characters or more of a multi-line string, and the JSON-escaped form of each. A
value the CLI added is not hidden unless your files hold the same text. It does
not cover numbers, booleans, strings under 4 characters, or a value the chart
changes before it is printed.

**Stated limits.** The CLI does not check the values against the chart's values
schema. Helm does, in the pod, and a rejected value shows only as an exit code.
A chart whose `values.schema.json` forbids unknown keys under `global` fails in
Helm's pod, as it does from the Rancher UI. Neither Rancher nor the CLI checks a
chart signature. There is no rollback: Rancher's catalog has no rollback action,
and Helm does not roll back a failed upgrade (see "What `app upgrade` does after
a failure"). The Rancher UI sends only the difference from the chart's defaults
when it upgrades a release; rancher-cli sends the release's values in full (see
"Where the values of an upgrade come from").

**What `app install` refuses.** Each refusal is a typed error before any request.

- A chart that names another chart to install first, through the annotations
  `catalog.cattle.io/auto-install` or `catalog.cattle.io/auto-install-gvr`
  (`VALIDATION`, naming that chart). Install it from the Rancher UI.
- A namespace that does not exist (`NOT_FOUND`, with the `rancher create
  namespace` commands that create it); the command does not create it.
- A ClusterRepo that is disabled (`VALIDATION`).
- A release name Helm refuses (`VALIDATION`): more than 53 characters, or
  anything but lowercase letters, digits, `-` and `.`, with each part between
  dots starting and ending with a letter or digit.
- A version that is not in the index (`VALIDATION`), a range included. Without
  `--version` the version is the one `rancher charts` shows for the chart.
- A release name that already has an App in the namespace (`CONFLICT`, naming
  `rancher get app`, and for a failed release `rancher app uninstall --dry-run`).
- A registry flag that cannot apply (`VALIDATION`; see Values added by the CLI).

`app uninstall` refuses an App that does not exist (`NOT_FOUND`) and
`--keep-history` on an App already uninstalled with its history kept
(`VALIDATION`). Without `--keep-history`, uninstalling such an App removes its
kept history, and the preview says so. When the chart installed another chart
with it, a warning names that chart and the command that lists the apps to find
it; the other chart stays installed.

**What `app install` does not do.** The Rancher UI does more in one install:

- Upgrade. `app install` refuses a release name that already has an App
  (`CONFLICT`). To change a release, use `rancher app upgrade` (see
  "Upgrading" below).
- A chart that names another chart to install first (rancher-monitoring is an
  example). The UI installs the dependency chart in the same request, in the
  same namespace, with the main chart's `global` values. `app install` refuses
  such a chart; install it from the Rancher UI.
- The namespace. The CLI refuses a namespace that does not exist, before it
  sends anything; the UI creates the namespace when it does not exist.
- Pull secrets. For a repo with `defaultImagePullSecrets`, the UI offers a pull
  secret and sets `global.imagePullSecrets` to the one chosen; for a SUSE
  Application Collection repo it can create the secret from the repo's
  credentials. The CLI creates none.

**Helm options.** `--helm-wait` makes Helm wait for the chart's resources
(default true; `--helm-wait=false` sends false). `--helm-timeout` is a
duration such as `10m`, at least 1s and at most 15m, and is Helm's timeout: the
default is 10m on install, and uninstall sends it only when given. The chart's
hooks can make a run longer, and Rancher removes a run's access one hour after
the operation starts. `--no-hooks` skips the chart's hooks,
`--disable-openapi-validation` (install, upgrade) skips the validation of the
rendered resources against the OpenAPI schema, `--description` (install,
upgrade) sets the release description, and `--keep-history` (uninstall) keeps
the release's history. `app upgrade` also takes `--force` (Helm replaces the
release's resources instead of patching them), `--take-ownership` (Helm takes
ownership of resources that exist; Rancher also sends `--server-side=true` and
`--force-conflicts`), `--cleanup-on-fail` (Helm deletes the resources the
upgrade created when it fails) and `--history-max` (how many revisions Helm
keeps; see "What `app upgrade` refuses").

**Upgrading.** `app upgrade <release>` sends Rancher's upgrade action of a
ClusterRepo. A newer version, an older one and a change of values are all
upgrades. The chart is the App's chart (`spec.chart.metadata.name`): `--chart`
is accepted only with that name. `--repo` defaults to the ClusterRepo the App's
`catalog.cattle.io/ui-source-repo` annotation names (when
`catalog.cattle.io/ui-source-repo-type` is `cluster`), and `--version` to the
App's installed version. A `--repo` other than the ClusterRepo the App came from
warns that the App records that ClusterRepo from now on. An older `--version`
than the installed version is a downgrade, and the preview names it; when the
index does not list the installed version, the preview warns that it could not
check whether the version is older.

**The upgrade preview.** It reads the App (its status must be `deployed`,
`failed` or `superseded`), the ClusterRepo (it must be enabled), the chart and
version in the index Rancher serves for the cluster, the chart's default values
and annotations from the version's info link, the management cluster as an
install does, the Helm release Secret the App's owner reference names (it holds
the release's values) and the operations of the namespace (none may be running
for the release). The Diff lists the ClusterRepo (repo), the chart, the version,
the namespace, the release name, the revision (from the App's `spec.version` to
the next), `wait`, `timeout`, each option you gave, and then the path of every
value that is added, removed or changed. In `from` and `to`, a value shows as
`<hidden>`, except a value the CLI added and a string registry host for a chart
that declares a registry path, which show the value. A warning counts the
release's values the request sends unchanged ("12 of the release's values are
sent unchanged"). Every upgrade preview also warns that an upgrade can delete
resources and run hooks the preview cannot show.

**Where the values of an upgrade come from.** Helm keeps a release's values in a
Secret for each revision: the values that revision was installed or upgraded
with (the release's `config`; `helm get values` shows them). The CLI reads the
Secret the App's owner reference names, which is the Secret of the revision the
App shows, through the Steve API with `includeHelmData=true`; without that query
the Steve API does not return the release data. Of that data the CLI uses only
the release's `config`. The read needs permission to get Secrets in the
release's namespace. When the CLI cannot get the release's values, the command
stops and names `--reset-values`.

The request carries the release's values, with each `--values` file merged over
them in order (maps merge key by key, any other value replaces the earlier one,
and `null` removes a key; the preview lists the paths a `null` removes, and a
`null` for a key the release does not have changes nothing). `--reset-values`
sends instead only the `--values` files and the values the CLI adds; Helm takes
every other value from the chart's default values. With it the preview lists the
paths it removes when it can read the release's values, and warns when it
cannot. The CLI never asks Helm to reuse the release's values. As for an
install, the CLI adds the cluster values and the registry values that the
release's values lack (see "Values added by the CLI");
`--system-default-registry <host>` sets both registry values over the release's
values, and `--no-system-default-registry` sends neither.

The preview names the revision, its status and the Secret the release's values
come from. When the App's newest revision failed, its values are the ones that
failed: the preview warns that the upgrade sends them with your changes. The
Rancher UI sends only the difference from the chart's default values when it
upgrades; rancher-cli sends the release's values in full. Helm treats the two
requests the same, and the values Helm keeps with the next revision then differ
from the ones the Rancher UI would keep.

**What `app upgrade` refuses.** Each refusal is a typed error before any request.

- An App that does not exist (`NOT_FOUND`, naming `rancher get apps`).
- An App whose status is not `deployed`, `failed` or `superseded` (`CONFLICT`,
  naming `rancher get app`): `uninstalled` (Helm would install the release again
  rather than upgrade it; install the chart under another release name),
  `uninstalling`, `pending-install`, `pending-upgrade`, `pending-rollback` and
  any other status. When the status is `pending-install`, `pending-upgrade` or
  `pending-rollback` and an operation is still running, the refusal is the one
  for a running operation (the next item).
- An operation that may still be running for the release (`CONFLICT`, naming
  `rancher get operation`), when you can list operations in the namespace.
- A `--chart` other than the App's chart (`VALIDATION`, naming the `rancher app
  install` command that installs it as a new release).
- A chart that names another chart to install first, through
  `catalog.cattle.io/auto-install` or `catalog.cattle.io/auto-install-gvr`
  (`VALIDATION`). Upgrade it from the Rancher UI, which upgrades the chart it
  names too.
- A version whose `catalog.cattle.io/namespace` or `catalog.cattle.io/release-name`
  annotation does not match the release's namespace or name (`VALIDATION`). The
  installed version is exempt.
- A `catalog.cattle.io/requires-gvr` or `catalog.cattle.io/permits-os`
  annotation the target does not meet (`VALIDATION`).
- An App that does not say which ClusterRepo it came from, without `--repo`
  (`VALIDATION`, naming `rancher get clusterrepos`).
- A ClusterRepo that is disabled, and a version that is not in the index
  (`VALIDATION`), except the installed version (see "A version the index no
  longer lists").
- A `--repo` value that is not a ClusterRepo name (`VALIDATION`).
- `--force` with `--take-ownership` (`VALIDATION`): Helm refuses
  `--force-replace` (sent for `--force`) together with `--force-conflicts` (sent
  for `--take-ownership`).
- A `--history-max` below 1 or above 100 (`VALIDATION`). Rancher uses 5 when it
  is omitted and replaces 0 with 5, although Helm reads 0 as no limit. Helm
  deletes the oldest revisions before it runs, never the last deployed one, and
  the preview warns when that applies.
- A request that changes nothing (`VALIDATION`, naming `rancher get app`): the
  version is the installed version and the ClusterRepo is the one the App came
  from; the values sent are the same as the release's values; and no flag that
  makes a change was given. These flags make no change: `--wait`, `--timeout`,
  `--cluster`, `--namespace`, `--dry-run`, `--apply` and `--yes`. `--version`
  and `--repo` make a change only when they differ from the App's, and
  `--values` only when the merge changes a value. Every other flag you give
  makes a change, `--chart`, `--reset-values` and `--description` included. This
  check is skipped when the release's values could not be read.

**A version the index no longer lists.** The index Rancher serves for the
cluster can stop listing the installed version when the server's Rancher or
Kubernetes version no longer matches the chart's annotations. The command still
accepts that version, for a change of values on it. It reads the version's info
link and sends no request that asks for the versions the server filters out of
the index. It warns that the chart's content is not compared between the preview
and the request. A version other than the installed one must be in the index.
The installed version must also be in the index when you give `--repo` a
ClusterRepo other than the one the App came from.

**What follows the request.** Without `--wait`, the result names the operation Rancher created and
the commands that follow it: `rancher get operation <name> --cluster <c>
--namespace <ns> --wait` (only when you can read the operation) and `rancher get
app <release> --cluster <c> --namespace <ns>`. The App exists once Helm stores
the release; its `spec.info.status` and `spec.info.description` then show whether
Helm succeeded. A chart that fails before that (a values schema or a template
error) leaves no App, and `rancher get operation <name> --cluster <c> --namespace
<ns> --wait` shows the failure: its Stalled message is Rancher's text, which
ends in Helm's exit code when the container ended. The result carries the line
"a chart that fails before Helm stores the release leaves no app; the operation
then shows the failure". For an upgrade the App exists already, and the result
carries the line "an upgrade Helm refuses before it stores a revision leaves the
app unchanged; the operation then shows the failure".

**`--wait` and `--timeout`.** `--wait` waits until Helm's run finishes and
reports how it ended. `--timeout <duration>` (default 55m, at most 55m) bounds
the wait and alone starts it. A value over 55m is `VALIDATION`, because
Rancher removes the operation one hour after it starts; `--wait=false` with
`--timeout` is `VALIDATION` too. With `--dry-run`, or without `--apply`,
nothing is sent and nothing waits. Without `--wait` the result is as described
above. These are the CLI's flags; `--helm-wait` and `--helm-timeout` are Helm's
options.

The wait reads the operation named in Rancher's answer until it is done
(`status.observedGeneration` is current and the `Reconciling` condition is
`False`) or `Stalled` is `True` (the pod's `helm` container ended with a
non-zero exit code or could not run). The `Stalled` message is Rancher's text,
which ends in `exit code: <n>` when the container ended; the CLI shows the exit
code when the message is only that, else the message. The wait then reads the
App. After `Stalled`, the App is read for at most 30 seconds, or the time left.
After a done operation, an install or an upgrade reads an App that does not exist
yet, or whose revision is not this request's yet, until
the timeout, and a revision of this request at a status other than `deployed`
or `failed` for at most 30 seconds more, or the time left; an uninstall reads
the App for at most 30 seconds, or the time left, and an App still there at
the end ends the wait with `the release stays installed`, or with `its kept
history was not removed` when it reads `uninstalled`. A watch event that
the App was deleted ends an uninstall's wait at once.

- `app install` is done when the revision that carries this request's id
  (`cli.rancher.io/request-id` in `spec.chart.metadata.annotations`) reads
  `deployed`. `data.status` is `deployed`, `data.revision` is the App's
  `spec.version`, `data.followUp` holds only `rancher get app ...`, and the text
  is `app <release>: installed (revision <n>, status deployed)`.
- `app upgrade` is done when the revision that carries this request's id reads
  `deployed`. `data.status` is `deployed`, `data.revision` is the App's
  `spec.version`, `data.followUp` holds only `rancher get app ...`, and the text
  is `app <release>: upgraded (revision <n>, status deployed)`.
- `app uninstall` is done when the App is gone, or with `--keep-history` when
  its status reads `uninstalled`. `data.status` is `uninstalled` and the text is
  `app <release>: uninstalled`. `data.followUp` is empty when the App is gone,
  and holds `rancher get app ...` when it keeps its history.

An install ends in an error when:

- the revision reads `failed`: the error carries `spec.info.description` (with
  the values from your files hidden), the status and, when the operation was
  `Stalled`, Helm's exit code, says the release stays installed and names the command that previews its uninstall;
- the operation is `Stalled` and no revision carries this request's id: Helm
  records no revision when it fails before it stores the release, for example
  on values that fail the chart's values schema, template errors or resources
  another release owns; the error's hint is `rancher get operation ...`;
- the revision is left pending;
- another change to the release ran;
- the release is `deployed` but a later step of the operation failed.

An uninstall ends in an error when the operation is `Stalled` and the App is
gone or reads `uninstalled` within the 30 seconds (`release <name> was
uninstalled; a later step failed`), when the App is still there at the end
with a status other than `uninstalled` (`the release stays installed`), or
when the App reads `uninstalled` at the end without `--keep-history` (its
kept history was not removed).

**What `app upgrade` does after a failure.** An upgrade ends in an error in the
cases listed for an install. When the revision of the request reads `failed`,
the error carries `spec.info.description` (with the values
hidden), the revision and its status and, when the operation was `Stalled`,
Helm's exit code. Helm does not roll back: the resources the upgrade already
changed stay changed, and in the release's history the last deployed revision
still has the status deployed. With `--cleanup-on-fail` the error says Helm was
asked to delete the resources the upgrade created. The error names the command
that previews another upgrade and the one that previews the uninstall. The next
upgrade sends the release's values from the failed revision, which are the
values that failed; change them with a `--values` file or send `--reset-values`.

When the operation is not found (Rancher removes it one hour after it starts),
a warning says the wait reads the app only. A release left pending after the
operation was read and is gone ends the wait with `Helm's run was cut off`.
When Helm runs as a ClusterRepo's service account and you cannot get
operations in the namespace, the preview and the result warn that the wait
reads the app only, and that a chart Helm refuses before it stores a release
(for an uninstall, an uninstall that fails and leaves the app unchanged) is seen
only as the wait timeout. When the access review request itself fails, the
warning says rancher-cli could not check whether you can get operations.

Every error the wait returns is not retryable. The errors above and the
timeout are `GENERIC`; Ctrl-C ends the wait with `INTERRUPTED` (exit 130). An
error a read returned (an `AUTH` or `TLS_TRUST` failure, or any other) keeps
its code and its hint, with the committed details added. The error carries
`committed: true`, `resourceKind: app`, the `resourceName` and a `recovery`
command: the command the error's hint names, `rancher get app ...` for most
errors, `rancher get apps ...` when the App is gone and `rancher get operation
...` when no revision carries this request's id; for an `AUTH` or `TLS_TRUST`
failure it is `rancher get app ...`, and an error a read returned with no hint
gets `rancher get app ...` as both. A timeout reads `timed out after <duration>
waiting for release <release>; last state: ...`; an operation whose
`status.observedGeneration` is behind `metadata.generation` shows as `behind`
there. The `INTERRUPTED` error of Ctrl-C carries the same details and, for an
install, the request id.

## Extensions

The Rancher UI's Extensions page lists extensions: add-ons to the Rancher UI
that a Helm chart delivers. `rancher extension add-repository <name>` adds one
of the two repositories that page adds, and no other repository.

| Name | Label in the Rancher UI | Git repository | Offered on |
|---|---|---|---|
| `partner-extensions` | Add Partners Extensions Repository | `https://github.com/rancher/partner-extensions` | every server |
| `rancher-ui-plugins` | Add Rancher Prime Extensions Repository | `https://github.com/rancher/ui-plugin-charts` | Rancher Prime |

- The command creates a ClusterRepo on the local cluster with the repository's
  name, `spec.gitRepo` and `spec.gitBranch` (`main`), and nothing else: the
  three fields the Rancher UI sends. It previews through a server-side
  dry-run and needs `--apply`; it is not destructive and has no `--wait`. It
  lists the ClusterRepos first, so it needs `list` and `create` on
  `clusterrepos`. The Rancher UI shows the Extensions page to administrators
  by default.
- `rancher-ui-plugins` is offered on Rancher Prime only. The command reads the
  edition from `/rancherversion` (the field `RancherPrime`) and refuses the
  repository with `VALIDATION` on a server that is not Rancher Prime or whose
  edition cannot be read. Neither case asks for the edition when the name is
  `partner-extensions`. Any other name is refused with `VALIDATION` before a
  request.
- A repository is already added when a ClusterRepo's `status.url`, else its
  `spec.gitRepo`, else its `spec.url`, equals the repository's address, character
  for character: a trailing slash or a `.git` suffix makes another address. The
  command then refuses with `CONFLICT` and names the ClusterRepo. A
  ClusterRepo of the same name with another address is `CONFLICT` too, from the
  server's dry-run.
- Rancher downloads the repository from github.com after the command. A
  server with no access to github.com (an air-gapped server) cannot download it. The
  result's warning says so and names the command that shows the
  ClusterRepo's state.
- The CLI does not change the setting `display-add-extension-repos-banner`,
  which the Rancher UI sets when it opens its dialog.
- Shell completion offers the names the command accepts: `partner-extensions`,
  and `rancher-ui-plugins` on Rancher Prime, and neither once added.
- `rancher get uiplugin` reads the UIPlugin objects, whose plugin name, version
  and state it shows. Without `--namespace` it reads the namespace
  `cattle-ui-plugin-system`, where Rancher installs extensions;
  `--namespace <namespace>` reads another one. There is no `-A` flag: the CLI
  has no all-namespaces flag. `patch` and `delete` of a UIPlugin and `create
  resource` of one are refused with `VALIDATION`.
- `create resource` of a ClusterRepo is refused with `VALIDATION`, and the text
  names `rancher extension add-repository`.

### Listing extensions

`rancher extension list [--show all|installed|available]` lists the extensions
the Rancher UI's Extensions page shows, one line per extension, with what is
installed, what can be upgraded and, in `-o json`, why a version is not compatible
with the server.

- An extension is a chart of a ClusterRepo the Rancher UI reads (not hidden by
  the annotation `clusterrepo.cattle.io/hidden`, `spec.enabled` not false, in
  the state `active`) with a version that has the annotation
  `catalog.cattle.io/ui-component` set to `plugins`. A chart with any version
  that has `catalog.cattle.io/hidden` set to `true` is left out. A ClusterRepo
  that is not active, or whose index cannot be read, is left out with a warning
  that names it, and a 503 response, which Rancher sends while it is still
  downloading the repository, gets its own warning; the exit code stays 0.
- An extension is installed when a UIPlugin of any namespace has
  `spec.plugin.name` equal to the extension's name (`get uiplugins` reads the namespace `cattle-ui-plugin-system` only).
  A UIPlugin is paired with a chart through the App of the same name in
  `cattle-ui-plugin-system`: the chart is the one of that name in the
  repository the App's annotation `catalog.cattle.io/ui-source-repo` names,
  else its label `catalog.cattle.io/cluster-repo-name`. On a Rancher server
  below v2.15 the UIPlugin is paired with the first chart of that name in
  repository name order. A UIPlugin with no App is installed and has no
  repository; an App with no UIPlugin is not installed, and its STATE is
  `app without a UIPlugin`.
- Columns: NAME, DISPLAY-NAME, REPO, INSTALLED (the UIPlugin's
  `spec.plugin.version`), INSTALLABLE (the newest version compatible with this server),
  UPGRADE (that version, when it differs from the installed one), PRIME-ONLY
  (`yes` when a version has `catalog.cattle.io/prime-only` set to `true`) and
  STATE (the UIPlugin's `status.cacheState`, or `error` when `status.error`
  is set). A version is shown as its `appVersion`, or `<appVersion>
  (<version>)` when the two differ.
- A version is compatible with the server when none of these checks fails,
  run in this order and stopping at the first failure, as the Rancher UI does:
  `kube-version`
  (against the Kubernetes version of the local cluster, from
  `status.info.kubernetesVersion`, else `status.version.gitVersion`, with the
  `+...` or `-...` suffix removed), `rancher-version`, `ui-version`,
  `ui-extensions-version` (against the Extensions API version of the Rancher
  UI that this Rancher release ships, and a version without the annotation is
  not compatible), `ui-extensions-host` (a version that has it is not
  compatible, as in the Rancher UI) and `prime-only` (on a server that is not
  Rancher Prime). Ranges are read with the rules of Node's `semver` package, which the
  Rancher UI uses.
- The Extensions API version of each Rancher release comes from a table
  recorded in the CLI. The table has one row for each release of every minor
  from the oldest minor this CLI supports, and a weekly check compares it with
  the Rancher and Rancher UI sources. A Rancher version not in the table makes
  the `ui-extensions-version` ranges not checked, and one warning names the
  ranges. A Kubernetes version that cannot be read makes a version with the
  annotation `catalog.cattle.io/kube-version` not compatible, with a warning.
- `-o json` lists each extension with `versions`, every version of the chart
  in the index's order, each with `installable`, `reason` and `checks`: the
  checks that ran, each with its annotation, range, value and a result of `ok`,
  `failed` or `notChecked`.
- It is refused with `VALIDATION` when the feature `uiextension` is turned off,
  and with `NOT_FOUND` when the namespace `cattle-ui-plugin-system` does not
  exist. With no extension chart offered, no UIPlugin and no ClusterRepo at the
  address of either Rancher extension repository, the list is empty and a
  warning names the two repositories and the command that previews adding one.
- It reads the Feature `uiextension`, the namespace, the management Cluster
  `local`, the ClusterRepos through Steve, the index of each repository the
  Rancher UI reads, and the UIPlugins and Apps; it needs `get` or `list` on
  each of them, and a refused read of the management Cluster only gives the
  warning.
- `rancher charts` leaves extension charts out, as the Rancher UI's Charts page
  does, and `rancher app install` refuses one with `VALIDATION`, with and
  without `--version`; `rancher extension install` installs one, `rancher extension upgrade` upgrades one and `rancher extension uninstall` uninstalls one.

### Installing an extension

`rancher extension install <chart> [--repo <repo>] [--version <version>]`
installs an extension as the Rancher UI's Extensions page does: through the
`install` action of the ClusterRepo that offers the chart, into the namespace
`cattle-ui-plugin-system` of the local cluster, with the chart's name as the
release name and no Helm option. The request body is the Rancher UI's: the
namespace and one chart entry with the chart name, version, release name and
`values: {}`, plus three annotations on the chart entry (a request ID and the
type and name of the source ClusterRepo). The values have
`global.cattle.systemDefaultRegistry` only when the setting
`system-default-registry` has a value and the chart's default `image.repository`
starts with `rancher/`.

- Without `--repo`, exactly one ClusterRepo that the Rancher UI reads must offer
  the chart; with two, the command names them and asks for `--repo`.
- Without `--version` the version is the first one in the index that passes the
  checks the Rancher UI runs; a prerelease or deprecated default is named in a
  warning. A version that fails a check is refused with the check's reason.
- The command is refused when an App with the chart's name exists in the
  namespace (`CONFLICT`), when a UIPlugin of that name exists with no App (an
  extension loaded from a URL, `CONFLICT`), and for a chart that installs several
  extensions together.
- The preview comes from server reads (`previewSource: serverReads`) because
  Rancher has no dry-run for the action; `--apply` reads the App, the operations
  and the index entry again before the request. `--wait` follows the Operation
  and the App as `rancher app install` does and does not wait for the Rancher UI
  to load the extension.
- Differences from the Rancher UI, on purpose: the request carries three
  annotations (a request ID, `catalog.cattle.io/ui-source-repo-type` and
  `catalog.cattle.io/ui-source-repo`) where the UI sends none, so that `--wait`
  finds the revision and an uninstall finds the repository's service account,
  and an extension that is already installed is refused, where the UI sends the
  `upgrade` action.
- It needs the Kubernetes verbs `get` and `list` on the ClusterRepos and their
  index links, `list` on `uiplugins`, `get` on apps in
  `cattle-ui-plugin-system`, `list` on operations there (without it the
  preview warns that running operations were not checked), `get` on the setting `system-default-registry` and the `install`
  action of the ClusterRepo; `--wait` also needs `get` on operations there. The
  Extensions page needs the admin role in the Rancher UI.

### Upgrading an extension

`rancher extension upgrade <chart> [--repo <repo>] [--version <version>]`
upgrades an installed extension as the Rancher UI's Extensions page does:
through the `upgrade` action of the ClusterRepo the App came from, for the
release with the chart's name in the namespace `cattle-ui-plugin-system`. The
request body and the registry rule are those of the install. It is destructive:
`--apply` needs `--yes`.

- The ClusterRepo is the one in the App's annotation
  `catalog.cattle.io/ui-source-repo`, else in its label
  `catalog.cattle.io/cluster-repo-name`; an App with neither is refused. A
  `--repo` other than that ClusterRepo is refused.
- Without `--version` the version is the first one in the index that passes the
  checks the Rancher UI runs, as for the install. The version that is already
  installed (the App's chart version) is refused. An older version is a downgrade: it is
  accepted, with a warning, and Helm runs it as any upgrade. When the index
  does not list the installed version, the warning says that whether the new
  version is older was not checked.
- An extension with no App is `NOT_FOUND`: not installed, or loaded from a URL
  (a UIPlugin with no App), which this command does not upgrade. An App with a status
  other than `deployed`, `failed` or `superseded` is `CONFLICT`.
- The preview comes from server reads (`previewSource: serverReads`); `--apply`
  reads the App again and refuses when it changed, reads the operations and the
  index entry again, then sends the request. `--wait` follows the Operation and
  the App as `rancher app upgrade` does.
- It needs what the install needs, with the `upgrade` action of the ClusterRepo
  in place of the `install` action.

### Uninstalling an extension

`rancher extension uninstall <chart>` uninstalls an installed extension as the
Rancher UI's Extensions page does: through the `uninstall` action of the App
with the chart's name in the namespace `cattle-ui-plugin-system` of the local
cluster. The request body is empty, as the Rancher UI's is. It is destructive:
`--apply` needs `--yes`.

- An extension with no App is `NOT_FOUND`: not installed, or loaded from a URL
  (a UIPlugin with no App), which the Rancher UI uninstalls. An App with no UIPlugin
  is uninstalled.
- An App with the status `uninstalled` (Helm kept its history) is accepted, with
  a warning that the command removes the kept history.
- The preview comes from server reads (`previewSource: serverReads`); `--apply`
  reads the App and the operations again and refuses when the App changed, then
  sends the request. `--wait` follows the Operation and the App as
  `rancher app uninstall` does.
- It needs `get` on the App, `list` on the operations in
  `cattle-ui-plugin-system`, and the `uninstall` action of the App.

## Draining a node

`rancher node drain <node> --cluster <cluster>` asks Rancher to drain a node,
and `rancher node stop-drain <node> --cluster <cluster>` asks it to stop a
running drain. `<node>` is the name of the node, the NAME column of `rancher
get node --cluster <cluster>`.

**What the command writes.** Rancher keeps one management node for each node of
a cluster: a `management.cattle.io/v3` Node in the cluster's namespace on the
local cluster. `node drain` sets `spec.desiredNodeUnschedulable` to `drain` and
`spec.nodeDrainInput` to the five options Rancher's own drain action writes
(`force`, `ignoreDaemonSets`, `deleteLocalData`, `gracePeriod` and `timeout`);
`node stop-drain` sets `spec.desiredNodeUnschedulable` to `stopDrain` and
nothing else. Both commands need `--apply`, and `node drain` also `--yes`.
`previewSource`, how the write is checked and what the command needs depend on
the path (see "Two paths"). The CLI finds the management node by the label
`management.cattle.io/nodename`, or among every management node of the
cluster's namespace when the label finds none, and reads the state Rancher shows
for it through the Steve API.

**Two paths.** The first request of both commands lists the management nodes
through the local cluster's Kubernetes API. The response chooses the path, and
`writeVia` in the Effect names it:

| First list | Path | `writeVia` | `previewSource` | What guards the write |
|---|---|---|---|---|
| responds | the local cluster's Kubernetes API | `kubernetesAPI` | `serverDryRun` | a server-side dry-run, and the resourceVersion read from the management node as a precondition |
| refused with 403 (a Cluster Owner or Manage Nodes user has no access to the local cluster) | Rancher's node action, the action the Rancher UI uses | `rancherAction` | `serverReads` | the request is not checked against the preview: Rancher has no dry-run for the action and accepts it in any state; the command reads Rancher's actions for the node again just before it sends the request |

A 403 on the dry-run or on the write of the Kubernetes API path stays `RBAC` and sends
nothing through the node action: the path never changes after the first list.
Any other error of the first list is that error. A command that does not choose
between paths has no `writeVia`. The field appears in the Effect of these two
commands, and of `cluster upgrade` and `cluster set-upgrade-strategy` for an
imported cluster (`kubernetesAPI` or `normanAPI`).

On the node action path the command lists the management nodes of the cluster through
the Steve API (`GET /v1/management.cattle.io.nodes/<cluster id>`), asks the local
cluster with a SelfSubjectAccessReview whether you may `update`
`nodes.management.cattle.io` in the cluster's namespace, and reads the node
from Rancher's Norman API (`GET /v3/nodes/<cluster id>:<management node name>`).
The `actions` map of that response decides: when it lists `drain` (or `stopDrain`)
the command goes on; when it has keys and lacks the action the command refuses;
when the answer has no `actions` or an empty map, the command checks the state
of the node with the rules below and warns that it did. The request is `POST
/v3/nodes/<cluster id>:<management node name>?action=drain` with the five
options as its body, or `?action=stopDrain` with no body, sent once and never
retried.

Rancher's API also sets `metadataUpdate`, `desiredNodeTaints` (its copy of the
node's taints) and `updateTaintsFromAPI` on the management node, and then sets
the node's taints to that copy. When a taint changed on the node and Rancher
has not copied it yet, the drain puts the old taints back, as the Rancher UI's
drain does. The Kubernetes API path sets none of the three.

**Another way to get the Kubernetes API path.** An admin can give the user a GlobalRole
rule with verb `get` on `clusters` in `management.cattle.io`, resource name
`local`. The user then has the access the Kubernetes API path needs, and the command
needs no node action. The grant also opens the local cluster's shell and
`apply` routes, the `local` cluster object and every management kind the user's
own RBAC on the local cluster allows.

**Who runs the drain.** Rancher runs `kubectl drain` as its system user for the
cluster, not with your permissions. It cordons the node and evicts the pods
through the Eviction API, so a PodDisruptionBudget that allows no disruption
blocks an eviction until the drain times out. The Kubernetes API path needs access to the
local cluster, where Rancher keeps the management nodes: `get` and `list` on the
management nodes of the cluster and `update` on `nodes.management.cattle.io` in
the cluster's namespace there. The node action path needs `list` and `get` on the
management nodes through the Steve API and `update` on
`nodes.management.cattle.io` in the cluster's namespace on the local cluster,
which the cluster roles Cluster Owner and Manage Nodes grant, and no other access
to the local cluster.

**Options of `node drain`.** `ignoreDaemonSets` is always sent as true, as the
Rancher UI sends it; without it kubectl refuses every node that runs a
DaemonSet pod. The other options and their defaults:

| Flag | Field | Default |
|---|---|---|
| `--force` | `force` | false: pods that no controller manages block the drain |
| `--delete-emptydir-data` | `deleteLocalData` | false: pods with an emptyDir volume block the drain |
| `--grace-period <seconds>` | `gracePeriod` | each pod's own (-1); 1 or more |
| `--drain-timeout <duration>` | `timeout` | 2m, Rancher's default; 1s to 3h in whole seconds; a large node can need more |
| `--wait` | - | true; `--wait=false` returns once the server accepts the request |
| `--timeout <duration>` | - | `--drain-timeout` plus 1m; the wait only, refused with `--wait=false` |

A request with no `timeout` would run kubectl with no time limit, so the
command always sends all five fields.

**The preview.** It lists the pods on the node, read with your permissions through a field
selector in every namespace, and what kubectl drain does to each: `will be
evicted`; `skipped` for a DaemonSet pod or a mirror pod; `blocks the drain` for
a pod with an emptyDir volume without `--delete-emptydir-data` or with no
controller without `--force`, with kubectl's text. A pod that has finished
(phase Succeeded or Failed) passes every filter except the mirror pod filter. Text output names up to five pods
per outcome; `-o json` lists every pod. When a pod blocks the drain the preview
warns that kubectl refuses the node before it evicts anything and Rancher then
marks the drain failed. A pod List that fails is a warning, not an error. The
list is read at the preview; Rancher lists the pods again when it runs. A
DaemonSet pod whose DaemonSet is gone cannot be told apart from the pod list
alone: kubectl evicts it with `--force` and refuses the node without it, and the
preview says so when a DaemonSet pod is listed and `--force` is not typed. A
drain of the local cluster's own node warns that evicting Rancher's own pods can
stop the drain and the API the command uses.

**When Rancher offers the actions.** Rancher offers drain and stop drain only
for worker nodes (a node with none of the roles etcd, controlPlane and worker
counts as a worker), and the CLI repeats that rule on the state the Steve API
reports, so it refuses with Rancher's state:

| Node | `node drain` | `node stop-drain` |
|---|---|---|
| not a worker | refused (`VALIDATION`) | refused (`VALIDATION`) |
| state other than active, cordoned, draining or drained (for example `unavailable`) | refused, with Rancher's state and message | refused, the same |
| active | allowed | refused: not draining (a drain that is requested and has not started: Rancher offers no stop until it starts) |
| cordoned (a failed drain whose message names `--ignore-daemonsets`, `--delete-emptydir-data`, `--force` or a timeout reads as cordoned) | allowed | refused: not draining |
| draining | refused: already draining, with `rancher node stop-drain <node> --cluster <cluster> --dry-run` as the hint | allowed |
| drained | refused: already drained | refused: not draining, it is drained |

A node that is cordoned and not ready reads as cordoned, so drain is allowed on
it; a node that is not ready and not cordoned reads as `unavailable`, and the
refusal says to cordon it first by setting `spec.unschedulable` to true on the
node. A drain of a schedulable node whose `Drained` condition is still True is
refused with a retryable `CONFLICT`: Rancher removes the condition on its next
sync of the node. `--dry-run` shows the same refusals.

**The wait.** After the write the command reads the management node until
Rancher reports how the request ended, within `--timeout`; on the node action path
it reads through the Steve API:

| `desiredNodeUnschedulable` | `Drained` | End of `node drain` |
|---|---|---|
| `drain` | absent, Unknown, True, or False as read before the write | keeps waiting |
| `drain` | False, updated after the write | error: Rancher could not drain the node and retries until you stop it; hint `rancher node stop-drain <node> --cluster <cluster> --dry-run` |
| empty | True | success: `node/<node> drained` |
| empty | Unknown, or False as read before the write | keeps waiting |
| empty | False, updated after the write | error: the drain failed and the node stays cordoned; the hint is the drain command again with the flag the message names (`--force`, `--delete-emptydir-data`), or for a drain that did not complete in time a `--drain-timeout` of twice the time used, up to 3h, and the commands that read the PodDisruptionBudgets of the namespaces of the pods the preview listed as `will be evicted` |
| empty | absent | keeps waiting; at the timeout the error says the request was removed and Rancher reported neither done nor failed |
| `stopDrain`, `true`, `false` | any | error: another request changed the node |

`node stop-drain` ends with `node/<node> drain stopped; the node stays
cordoned` when the request is empty and the `Drained` condition is gone. A new
drain after the stop, a request of `drain`, `true` or `false`, and a timeout end
it with an error. Every error after Rancher accepted the request is `GENERIC`
and not retryable, with `committed: true`, `resourceKind: node`, the node's name
and `rancher get management-node <id> --cluster <cluster>` as the recovery,
because a second drain is not the next step. A timeout reads `timed out after
<duration> waiting for node <node> to drain; the drain was requested and goes on
in Rancher; last state: ...`; the drain goes on in Rancher. A node that is gone
ends the wait with an error that says so. A 403 on the reads after the write
ends the command with exit 0, the no-wait result and a warning that the request
was not confirmed. Ctrl-C ends the wait with the message "stopped waiting for
node <node> to drain; the drain was requested" (for `node stop-drain`: "stopped
waiting for the drain of node <node> to stop; the stop was requested").

With `--wait=false` no read follows the write and `data.waited` is false. The
result is `node/<node> drain requested` or `node/<node> stop requested`, with
`data.node` and `data.managementNode` (`<cluster id>/<management node name>`).
A waited drain adds `data.drained` and `data.condition`, the type, status,
reason and message of the `Drained` condition.

**Errors before the write.**

| Case | Code |
|---|---|
| a bad `--grace-period`, `--drain-timeout` or `--timeout`, or `--wait=false` with `--timeout` | `VALIDATION` |
| no management node for the node | `NOT_FOUND`, with `rancher get node --cluster <cluster>` as the hint |
| two management nodes for the node | `AMBIGUOUS_SELECTION`, with their ids |
| the first list refused with 403 | not an error: the command takes the node action path |
| a later list, the namespace list after the label list answered, refused with 403 | `RBAC`, naming the request and that the command needs access to the local cluster |
| the Steve read refused with 403 | `RBAC`, naming the request |
| the node changed between the list and the Steve read | `CONFLICT`, retryable |
| the dry-run write refused with 403 | `RBAC`, with what the write needs on the local cluster added to the message; an admission refusal is `VALIDATION` |
| the resourceVersion changed since the read | `CONFLICT`, retryable |

**Errors of the node action path.**

| Case | Code |
|---|---|
| the Steve list of the management nodes refused with 403 or 404 | `RBAC`, naming the request |
| the access review does not allow `update` | `RBAC`, naming the management node and the roles that grant it; the review's own message is added when it reports an error; nothing is sent to the node action |
| Rancher refuses to get the node | `RBAC` for 403, `NOT_FOUND` for 404, `VALIDATION` for 422 |
| Rancher's `actions` lacks the action | `VALIDATION`, with the text of the rules above when they name the case, else "Rancher does not offer to drain node <node> while it is <state>" (for stop-drain, "Rancher does not offer to stop the drain of node <node> while it is <state>"; with no state, "...: Rancher gave no state for the node") |
| Rancher refuses the action, 403, 404 or 422 | `RBAC`, `NOT_FOUND` or `VALIDATION`; nothing was written |
| Rancher responded 409 | `CONFLICT`, retryable; the request may or may not have been written. Read the management node first |
| Rancher's action responded with 500, 502 or 504, or the connection failed, or the request timed out or was stopped, after it was sent | `GENERIC`, not retryable, with `outcomeUnknown: true` and `rancher get management-node <id> --cluster <cluster>` as the hint, and no `details`: read the management node before you run the command again |

The CLI treats an HTTP 409 from the action as CONFLICT; this has not been confirmed against a running Rancher.

**Cordon and uncordon.** Set `spec.unschedulable` on the node with a merge patch
through `rancher patch node <node> --cluster <cluster> --type merge --patch
'{"spec":{"unschedulable":true}}' --dry-run` (false to uncordon), then add
`--apply`. Stopping a drain leaves the node cordoned, so uncordon it the same
way.

**Completion.** `<node>` completes live with the nodes the command is allowed
on, and needs `--cluster` typed first: put `--cluster` before the TAB, as in
`rancher node drain --cluster prod <TAB>`.

**What has not run against a real Rancher.** The PodDisruptionBudget hints and
the stop of a running drain follow Rancher's source code. The end texts of a
drain that kubectl refuses or that times out follow Rancher's controller and
kubectl.

## Composite commands

`inspect cluster` is a composite read: the management cluster's id, name,
state and Kubernetes version + agent connectivity (management Connected/Ready
conditions; an agent that is not connected adds a warning) + provisioning
status/conditions (ready derived from the Ready condition), machine pools,
members (ClusterRoleTemplateBindings with display names resolved), machines
([Cluster API](https://cluster-api.sigs.k8s.io/) Machines with phase and the
message of the first failing condition, preferring a condition whose reason
contains `Error`), and the registration commands (node command and import
command). Registration commands are not fetched by default - they contain the
cluster registration token; pass `--registration` to fetch them, or use `get
clusterregistrationtoken default-token --namespace <cluster-id>`. The node
command options (`--etcd`, `--controlplane`, `--worker`, `--node-name`,
`--address`, `--internal-address`, `--label`, `--taint`, `--windows`) need `--registration`
and add the composed commands under `registration.withOptions`; with any of
these flags, a failed registration token read fails the command. The
management read is mandatory (unknown/ambiguous cluster or a failed read is a
structured error, non-zero exit); if reading the provisioning, members,
machines or registration section fails, the command shows a note or warning
for that section and the other sections still show.

`inspect project` prints text in sections (PROJECT, NAMESPACES, MEMBERS,
RESOURCE QUOTA, USAGE); members are ProjectRoleTemplateBindings with display
names resolved from Users/UserAttributes; if the members section cannot be
read, it shows a warning and the other sections still show. The pod and
deployment counts of NAMESPACES and the totals of USAGE come from lists of
pods, deployments and pod metrics. When the Kubernetes API refuses a list of
pods, deployments or pod metrics across all namespaces (a 403 whose body is a
Kubernetes Status), `inspect project` lists that kind in each namespace of the
project instead, at most 5 requests at a time. Any other error of a list across
all namespaces, a 403 from Rancher or a proxy included, leads to no list of a
namespace. When a list fails (a list across all namespaces with that other
error, or the list of one namespace for any reason), the warning quotes its
error, for the list of a namespace the error of the first failing namespace in
alphabetical order. A failed list of pods makes NAMESPACES and USAGE
unavailable, a failed list of deployments makes NAMESPACES unavailable, and a
failed list of pod metrics leaves the CPU and memory usage totals out. A project
with one namespace lists its pod metrics in that namespace only.

`inspect user <id|username|principal>` answers who a user is and
what role bindings they have at global, cluster and project level - never what
they can actually do (only the server can answer that, and no command in this
CLI asks it). The output puts the user's id and names, group memberships (as
Rancher last refreshed them, which also happens at login), role bindings at
global, cluster and project level, and tokens into one document. If reading
group memberships fails, the role binding sections are left out too, because
without the groups the CLI cannot confirm the role bindings are complete. A
project entry has `project`, written `<cluster id>:<project id>`, and `cluster`,
the cluster id. `cluster` is left out when the `projectName` of the entry's
bindings has no cluster id or no project id.

`data.user.enabled` is always `true` or `false`: a User object with no
`enabled` field is enabled, which is Rancher's default for the field. In
`-o json`, `data.tokens` is always there and has the user's tokens of both
kinds. `token` is the ext.cattle.io Token (`get tokens`, which `create token`
creates) and `managementToken` is the management.cattle.io v3 Token
(`get management-tokens`). Each is `{total, items}`: `items` lists 25 tokens at
most, in the order of their names, and `total` is how many the user has. A
token has `name`, `description`, `kind` (ext.cattle.io only), `authProvider`
(v3 only), `clusterName`, `enabled`, `expired`, `expiresAt` and `lastUsedAt`,
and never its value. `enabled` and `expired` are always there, true or false.
`expired` of a v3 token is worked out as Rancher works it out for its API: the
token's `ttl` (milliseconds, 0 for none) against its creation time. The CLI does
not read the stored field, which `get management-tokens -o json` shows as it was
written. `expired` of an ext.cattle.io token is the field the server sets. A
kind the CLI could not read is left out of `data.tokens` and named in
`data.degraded` as `token` or `managementToken`. A kind with no tokens for the
user has `total` 0 and an empty `items`. Rancher lists only the caller's own ext
tokens unless the caller may list every resource. The CLI asks the server who
the caller is and, for a user other than the caller, whether the caller may list
every resource. When the caller may not, or either question fails, `token` is
left out and named in `data.degraded` (code `RBAC` when the caller may not),
never shown as an empty list. When a kind has more than 25 tokens, a warning
says how many are listed and gives the `get` command that lists them all. The
text output has a TOKENS block with one list for each kind, headed `TOKEN` (the
ext.cattle.io Token) and `MANAGEMENT-TOKEN` (the v3 Token).

`get tokens` and `get management-tokens` take `--user <id>` to list one user's
tokens of that kind, by the label whose value is the user id; Rancher sets that
label on every token. For a caller who can read users, an id that no user has
fails with `NOT_FOUND` instead of printing an empty list; the error names the
user when the text is a username. A caller who cannot read users gets the empty
list for an id that no user has. A value that cannot be an id (a username with
an at sign or a space, or more than 63 characters) is `NOT_FOUND` for every
caller, and the CLI sends no token list; it reads the list of users only to name
the user whose username it is. A value with a comma, an equals sign or an
exclamation mark is a usage error. A caller who cannot list another user's
tokens gets the server's response: for `get tokens`, an empty list, because
Rancher lists only the caller's own tokens there; for `get management-tokens`,
the tokens Kubernetes access control lets the caller list, or a refusal.

`create user` lists the users before it creates one. When a user already has the
username, the command ends with `CONFLICT` (exit 5, not retryable) at the preview,
before any create. The message gives the id of that user and the hint is
`get user <id>`. Rancher refuses such a create too, with a 400. The CLI cannot
tell that 400 from Rancher's other 400 refusals. A caller who cannot list users,
or whose list fails, gets no check and a warning in the preview that says so.
The create goes on, and Rancher answers a username in use with `VALIDATION`
(exit 2).

## Access management

`grant` and `revoke` manage
[Rancher role bindings](https://ranchermanager.docs.rancher.com/how-to-guides/new-user-guides/authentication-permissions-and-global-configuration/manage-role-based-access-control-rbac)
at project, cluster, or global scope. `grant` auto-provisions unknown principals when the binding
applies - this is Rancher behavior, not a CLI choice. For both commands,
partial failures leave already-created (or already-deleted) bindings in
place. Omitting `--role` on `revoke` revokes every role at the scope. A subject that is not a
principal is matched by user id, then by username. A display name is never matched: when the value
is the display name of one or more users and the user id or username of no user, the command fails
with NOT_FOUND and lists those users with their user ids.

The preview and the result of `revoke` list every binding it deletes with its
role: the `globalRoleName` of a GlobalRoleBinding, or the `roleTemplateName` of
a ClusterRoleTemplateBinding or a ProjectRoleTemplateBinding. `role` is the
CLI's word for that value, as in `--role` and `rancher inspect`. With `-o json`
the list is `data.objects`: one item per binding, in name order, with `kind`,
`name`, `role` and `outcome` (`will be deleted` in the preview, `deleted` in
the result); `role` is `""` for a binding that has none. `data.deleted` of the
result still lists the names of the bindings. The text preview has one line for
each binding, `will be deleted: <name> (role <role>)`, and leaves none out; the
text result has one line for each binding, `<kind>/<name> deleted (role
<role>)`. A line for a binding with no role has no `(role <role>)` part. The
error of a run that stopped part way lists every binding the same way in
`data.error.details.objects`, with `outcome` `deleted`, `failed`, `unknown`
(the delete was sent and the server did not say whether it applied it) or `not
attempted`; the binding that failed or is `unknown` has `code` and `message`.
`details.deleted`, `details.failed` and `details.unattempted` still list the
same bindings by name.

When Rancher refuses the read of a user (you may create role bindings but not read users, for
example as a project owner), `grant` and `revoke` warn and use the subject exactly as typed if it is
`local://<id>` or an id that looks like `u-lpnxw`: `u-`, `m-` or `user-` followed by at least five
characters from the set Kubernetes uses to generate names (`bcdfghjklmnpqrstvwxz2456789`). `grant`
then sends `userName` with that id, and `userPrincipalName` too for `local://<id>`; for an id
without `local://` it sends no `userPrincipalName`, and Rancher fills that in when the user exists.
The preview shows the warning, and the server-side dry-run checks only that Rancher accepts the
create. If no user has that id, the create still succeeds and the binding has no effect. A username,
an id that does not look like `u-lpnxw`, or a user principal other than `local://<id>` fails with
Rancher's refusal and advice to pass the user id as `local://<id>`; an administrator can list ids
with `rancher get users`. `grant` also continues, with a warning, when Rancher refuses the read of
the existing bindings; `grant` then cannot check whether the subject already has the role. `revoke`
must list the bindings, and it fails when Rancher refuses the read of them. It matches `userName`
equal to the id, and `userPrincipalName` equal to the `local://<id>` you typed; a binding that has
only `userPrincipalName` is not found when you pass an id without `local://`.

A role template whose `hidden` field is true is one Rancher tells its UI not to display. `grant`
accepts one typed in full and warns, in the preview and in the result: `role "admin" is a hidden role
template: Rancher tells its UI not to display it`. `revoke` does not warn: it removes a binding that
exists. The `HIDDEN` column of `rancher get roletemplates` shows the field.

`get` reads the Kubernetes role bindings and roles that `access explain` names:
`rolebinding`, `clusterrolebinding`, `role` and `clusterrole`.

`access can` and `access list` ask the cluster's own authorizer through
the Rancher proxy (SelfSubjectAccessReview, SubjectAccessReview,
SelfSubjectRulesReview); nothing is inferred from bindings. For
`access can`, `--as` names a user, a group (`--type group` or a group
principal), or `system:serviceaccount:<ns>:<name>`; for `access list`,
`--as` names a user or a service account only (no server operation
lists a group's rules; a group is refused with a validation error that
points at `access can`). A named user is impersonated when
your GlobalRoles allow it; otherwise the CLI asks a SubjectAccessReview
about the user with the group principals Rancher has cached for it. The
CLI reads those principals (the user's UserAttribute) through Rancher's
`/v1` API, which applies your own roles; it needs `get` on
`userattributes.management.cattle.io`. When Rancher refuses the read, the
review carries only `system:authenticated` and `system:cattle:authenticated`,
`groupAliases.status` is `unavailable` (the text line reads `groups from
rancherUserAttribute (unavailable)`), a warning says why, and a denied
answer is reported `unknown` (exit 13): an allowed answer still stands.
`access explain` then marks the chain `partial` or `unknown` with a
`managementRead` issue for the UserAttribute. An impersonated review does
not send the groups, so its answer does not change. The management cluster never impersonates: `access can --cluster local --as`
uses SubjectAccessReview and `access list --as` refuses there. Exit
codes: `can` 0 allowed, 12 denied, 13 unknown; `list` 13 when any
namespace answered incompletely or not at all. Every answer states its
source (`authorizer`, `rancherProxy`, `scopeDiscovery`, `request`,
`mixed`) and identity (`caller`, `impersonated`,
`subjectAccessReview`). When Rancher's proxy refuses a `--as` user access to
the cluster, `access can`, `access list` and `access explain` do not ask the
cluster's own RBAC: `access can` and `access explain` answer `denied` with
source `rancherProxy`, and the note says that Rancher refuses the user before
the cluster's own RBAC is asked. The first line of an unknown answer of
`access can` and `access explain` says why: `unknown  not decided: whether
<subject> can <verb> <resource>` (an evaluation error, a request issue, or,
for a project question, namespaces denied without the groups of the user; the
lines after it, or the cause after each namespace of a project, say which),
`unknown  denied without the user's groups (not final): whether ...` (the
server said no and was not given the groups of the user: Rancher's cached
groups were not read, or the user is a `system:` name, whose groups the CLI
does not know), or,
for `access can --project` on a project with no namespaces, `unknown  no
question was asked: whether ...`.

A question about a namespaced resource with no `-n`, `--project` or
`--all-namespaces` (`access can` takes no `--all-namespaces`, `access explain`
neither that nor `--project`) is asked cluster-wide, the same way in
`access can`, `access who-can` and `access explain`. Every verb on the whole
resource has that form: one review with no namespace, the question
`kubectl auth can-i <verb> <resource> --all-namespaces` asks, which an RBAC
grant through a ClusterRoleBinding allows and a RoleBinding never does. The
first line of the answer says `cluster-wide`, and a denied or unknown answer
adds a note that it counts only RBAC grants made cluster-wide, apart from the
`system:masters` group, which the apiserver allows before RBAC is consulted
(`access who-can` always adds it); a user Rancher's proxy refuses gets
neither: no access review is sent. In the JSON, for a namespaced resource, a
`data.scope` with no `namespace`, `project` or `allNamespaces` is that
question. A subject that is allowed only by a RoleBinding in a namespace is
denied by the cluster-wide question: ask with `-n`, `--project` or, for
`access who-can`, `--all-namespaces`, which asks each subject cluster-wide
and in each namespace where a RoleBinding names it, and prints `in all
namespaces`. A named object is in one namespace: with no selector it
is refused with `VALIDATION` and the selectors the command takes. The label is
in the text only. The note is in `data.note` too, on a denied or unknown answer of
`access can` and `access explain` and on every cluster-wide `access who-can`
answer; when `data.note` already has text, the note comes after it, joined with `; `.

`access can`, `explain`, `list`, `clusters` and `projects` find a `--as`
user by reading Rancher's users: `get` on `users.management.cattle.io` for
a user id, bare or as `local://<id>`, and `list` for a username or a
principal, and for `local://<id>` when the `get` is refused. Rancher's
cluster-owner role grants neither. When Rancher refuses the read, the
command uses the id exactly as typed if the value is `local://<id>`, or an
id that looks like `u-lpnxw` without `local://` (the rule `grant` follows;
pass an id Rancher derived from an external principal, which may not look
like that, as `local://<id>`). An id whose `get` Rancher answers with not
found never goes on as typed: `local://<id>` fails with NOT_FOUND, and a
bare id is then looked up as a username. The command then asks with the
groups Rancher has cached for the id, when it can read them, and
`system:authenticated` and `system:cattle:authenticated`, the groups
Rancher gives every user, and warns that the CLI could not check that a
user with this id exists: an id no user has is answered as a Rancher user
with no bindings of its own. A username, an id that does not look like
`u-lpnxw`, or a principal other than `local://<id>` fails with Rancher's
refusal (RBAC, exit 6) and advice to pass the user id as `local://<id>`:
a cluster member can read user ids, not usernames, in the MEMBER column
of `rancher get clusterroletemplatebindings --cluster <cluster>`, a
project member in the MEMBER column of `rancher get
projectroletemplatebindings --project <project> --cluster <cluster>`, and
an administrator can list ids with `rancher get users`. An id picked from
those lists for a username is a guess; ask for the id instead.
The CLI sends only a user id it read, the id of a typed `local://<id>`,
or a value that looks like `u-lpnxw`:
Rancher's proxy takes the impersonated user as a user id, and the
cluster's bindings name users by id.

The first line of `access can`, `explain`, `list`, `clusters` and `projects`
names a user other than you as the user picker of the Rancher UI does:
`<display name> (<id>)`, or `<username> (<id>)` for a user with no display
name. It is the id alone when Rancher has neither, or when the display name
(else the username) equals the id. A question about yourself says `you`. `--as`
takes the user id or the username, never the display name. In the JSON,
`data.subject` has `username` beside `displayName` when the CLI read the user
and the user has a username; `name` and `id` stay the user id. A user the CLI
could not read, because Rancher refused the read (above), has neither field,
and the first line shows the id alone.

Every `access` command runs under one time limit for the whole command:
discovery, identity reads and every review share it, at most five
reviews in flight at once. The default is 60 s; `--timeout <duration>`
(for example `--timeout 5m`) sets it for that command. When the time limit
runs out, the command ends with a terminal error, and the clusters or
namespaces that had already answered are not reported. The error names the
limit and the stage it ended in, says how many reviews were answered of how
many (or that the reviews had not started, or that every review was
answered), and names `--timeout`: `the time limit of 1m0s ran out during the
reviews; evaluated 6 of 9; raise --timeout, or ask in fewer namespaces with
-n or --project`. With `--project` on `access can`, `access list` and
`access who-can`, or `--all-namespaces` on `access list` and
`access who-can`, it also says how to ask in fewer namespaces: `-n` with
`--project`, and `-n` or `--project` with `--all-namespaces`. A fleet-wide
`access clusters` on a large installation needs a longer `--timeout`;
`access projects` can also be narrowed to one cluster with `--cluster`, and
`access can|list|who-can` to one namespace (`-n`) or project
(`--project`).

Resource names resolve against the cluster's discovery, asked for in
aggregated form (two requests) and read group by group where a server
does not serve it. When the server could not describe every API group (an
aggregated API whose backend is down), the answer says so instead of
pretending: a bare name that one healthy group serves resolves and a
warning names the groups that were not consulted; a name no healthy
group serves, or one qualified with a failed group, is a retryable error
naming those groups, never "unknown resource"; a qualified name a healthy
group serves is exact and carries no warning.

The core API group, which Kubernetes writes as the empty string
(`apiGroups: [""]`), is written `core` in the output of the access commands;
`--group core` and `<resource>.core` name it.

`access who-can` answers the reverse question. It reads the subjects the
cluster's RoleBindings and ClusterRoleBindings name (plus `system:masters`),
posts one SubjectAccessReview per subject with your permissions (with
`--project` or `--all-namespaces`, also one per namespace where a
RoleBinding names the subject, below), and lists who is allowed; denied subjects
are listed with `--show-denied`, in the JSON as in the text. Without it
`data.subjects` has no denied row, `data.deniedListed` is `false` and
`data.rollup.denied` counts the denied rows (the rollup counts every row
either way). The same goes for the rows that are `unknown` only because the
subject's groups are unknown (the note "groups unknown", below): the JSON has
them only with `--show-denied`, `data.groupsUnknown` names each such subject
once with or without the flag, and the text always folds them into one line
that names each such subject. Every key of a row is always there, and so is
`data.note`:
`id`, `displayName`, `username`, `namespace` (`""` without `--project` or
`--all-namespaces`; with them, `*` on the row of the cluster-wide question),
`groupsFrom` (`""` for a row whose identity was not read),
`note` and `evaluationError` are `""` when they do not apply, `via` and `knownMembers`
are `[]`, `issue` is `null` without one, and `data.note` is `""`; test a
value, never whether a key is there. `data.scope` has `cluster` and the
selector given: `namespace`; `project`, with `namespaces` when the project has
any; or `allNamespaces`, as in every access command. `-o template` prints an empty
value for a key of a row that does not apply, never `<no value>`, except
`issue`, which is `null` without one and prints `<no value>`: test it with
`{{if .issue}}`. The text table has the columns KIND, NAME (the name the
binding gives), DISPLAY NAME and USERNAME (the display name and the username of
a Rancher user), NAMESPACE (with `--project` or `--all-namespaces`), DECISION
and VIA. A binding user that is a Rancher user is asked with the group
principals Rancher has cached for it, read through Rancher's `/v1` API (when
Rancher refuses the read, the user is asked with `system:authenticated` and
`system:cattle:authenticated` only: an allowed answer stands, a denied one is
reported as `unknown` with the note "groups unknown" as below, and one warning
for the run says so); a group is asked as itself and lists, under
`knownMembers`, the users Rancher has cached in it (users who have logged in -
groups are not expanded further). The members come from listing every
UserAttribute through `/v1`, which needs `list` on
`userattributes.management.cattle.io`; without it a warning says so and no
`knownMembers` are claimed; a username with no Rancher User, and a binding
user the CLI cannot look up because Rancher refuses the read (`get` on
`users.management.cattle.io`, which Rancher's cluster-owner role does not
grant), are asked by their binding name with `system:authenticated` only: an
allowed answer is definite and a denied one is reported as `unknown` ("groups
unknown"), folded into one text line and counted in `rollup.groupsUnknown`. The
row of a user the CLI cannot look up, or of a username with no Rancher User,
has an empty `id`, `displayName` and `username`. Every Kubernetes cluster binds
users with no Rancher User (`system:kube-scheduler`, ...), which is why they
never affect the exit code; a refused read of users or of their cached groups
gives one warning for the run instead. Exit 0 therefore does not mean every
row was answered: rows
reported `unknown` with the note "groups unknown" are counted in
`rollup.groupsUnknown`. With `--project` or `--all-namespaces` each subject is
first asked the cluster-wide question (one review with no namespace), on a row
with `namespace: "*"` that carries that review's `reason`. When that review
allows, with no evaluation error, that row is the subject's only row: a grant in
every namespace of the cluster. Otherwise the subject is also asked in each
namespace where a RoleBinding names it (for `--project`, each such namespace of
the project), one row per namespace, sorted by namespace. It is asked in no
other namespace: there RBAC gives the same answer as the cluster-wide question,
apart from a RoleBinding that names one of the subject's groups. Such a grant is
on the group's row only. That row lists the user under `knownMembers` only for a
group of the identity provider and a user Rancher has cached, never for a
`system:` group or a service account. A RoleBinding that names a ServiceAccount
with no namespace names the service account of its own namespace, in every
scope. An authorizer other than RBAC can grant in a namespace where no
RoleBinding names the subject; such a grant shows only with `-n` for that
namespace, and only for a subject that a ClusterRoleBinding names.
`--all-namespaces` lists no namespaces and needs no permission to
list them; with `--show-denied`, a namespace not asked has no row. The text of a
`--project` or `--all-namespaces` answer says what was asked under its first
line, and `data.note` has the same words, after any other note; the answer for a
project with no namespaces, which asks nothing, has neither. A review that fails
shows as the `issue` of its row. The run ends with that error and no rows when
the time limit runs out, the server refuses to create a review (HTTP 403), you
lose access to the cluster, or the command is stopped, during any review.
Exit 13 when a row has a
request issue or is unknown because the authorizer returned an evaluation
error; an allowed answer that also carries an evaluation error stays allowed
and raises a warning. Needs `list` on rolebindings and clusterrolebindings on
the cluster and `create subjectaccessreviews` there;
`rollup.outsideCandidateSet` names what no row can show (`system:masters`
members, non-RBAC authorizers). Every row but the fixed `system:masters` row
is the cluster's own RBAC answer: to reach the cluster through Rancher a user
also needs a Rancher binding that lets the user in, such as a
ClusterRoleTemplateBinding, a ProjectRoleTemplateBinding or a
GlobalRoleBinding, which `access who-can` does not check; the text says so
under the rows, and `access clusters --as <user-id>` shows whether Rancher
lets the user in. A subject can read secrets through `get`, `list` or `watch`:
`get` reads a named secret, `list` and `watch` return every secret in scope.
One verb is asked per run: to find who can read secrets in any namespace, ask
each of the three with `--all-namespaces` and take every subject that any of
them allows; with no namespace selector each is the cluster-wide question,
which counts only grants through a ClusterRoleBinding (apart from the
`system:masters` group, which the apiserver allows before RBAC is consulted).

`access explain` answers why. For one subject (you, or `--as`), one verb
and resource, and one namespace (or the cluster scope), it asks the same
review `access can` asks and renders the answer as a tree. On allow, the
root is the one binding the server's reason names, its role with the
rules covering the request (a display filter; the server chose the
binding), and the Rancher chain behind the binding read from Rancher's
own labels and annotations: the ClusterRoleTemplateBinding or
ProjectRoleTemplateBinding, its RoleTemplate and what it inherits, or the
GlobalRoleBinding and GlobalRole with its inherited RoleTemplates. Both of
Rancher's label grammars are followed (the default `rtb-owner-updated`
form and the `crtb-owner-<name>`/`prtb-owner-<name>` form of the
`aggregated-roletemplates` feature). On deny, the root lists the bindings
on the cluster naming the subject or its groups. The decision is the
server's and alone decides the exit (0, 12, 13); what the chain could not
establish is typed in `chainIssues` (`bindingRead`, `roleRead`,
`labelTraversal`, `managementRead`, `reasonParse`) with `chain:
partial|unknown`, printed after the tree, never as a warning. A caller
the downstream refuses its RBAC objects still sees the binding and role
from the reason and, under `Bindings held by the subject`, the
ClusterRoleTemplateBindings and ProjectRoleTemplateBindings it may read on
the management plane. A binding with no Rancher owner label or annotation
says so and nothing more; Rancher itself creates such bindings. A binding
whose label names a parent the caller could not match says that no
Rancher parent could be verified, and `chainIssues` names the label.

`access clusters` answers where Rancher lets a subject in. It lists the
management clusters you can see (read from Rancher's steve API, which
answers every caller with exactly the clusters their access grants; the
Kubernetes-style LIST through the proxy is refused to anyone who is not an
administrator) and, for each, whether Rancher's proxy admits you, or an
impersonated `--as` user, to the cluster's API: `reachable`, `refused`, or
`unknown` when the review itself failed. Reachability is the proxy's answer
before any Kubernetes rule is consulted; what the identity may do inside a
cluster is `access list`'s question. The management cluster is always a
row: in caller mode your own identity review answers for it; for another
user it is `notApplicable`, because the management cluster does not
impersonate, and that row never makes the run incomplete. Beside each
row, GRANTED BY shows the management bindings that name the subject, its
principals, or a group Rancher has cached for it: ClusterRoleTemplateBindings
in the cluster's namespace, ProjectRoleTemplateBindings on its projects,
and GlobalRoleBindings whose GlobalRole reaches clusters (`admin`,
`restricted-admin`, or one with `inheritedClusterRoles`). Those reads have
their own completeness (`bindingsDiscovery`: `complete`, `partial`,
`unavailable`, with one issue per failed read) and never change the exit
code; a caller who cannot read the management plane, such as a member
asking about themselves, gets the reachability rows and `unavailable`
bindings. `groupAliases` says whether Rancher's cached groups could be
read, through Rancher's `/v1` API with your own roles (`get` on
`userattributes.management.cattle.io`); a match through a group is limited
to what Rancher has cached.
`reachable[]` is the compact answer for a program: every reachable
cluster with its grants (RoleTemplates and GlobalRoles, `null` unless the
binding reads were complete). Exit 0 when every cluster answered, 13 when
any is `unknown`. `--as` takes a user (name, id, or principal); a group or a
service account is refused.

`access projects [--cluster <c>] [--as <user>]` answers which projects a
subject can see into and which of them it is a Rancher member of, and keeps
the two apart. The projects are what steve lists for you, grouped by
cluster, each cluster carrying its `access clusters` row; `--cluster`
restricts the run to one cluster of that set, by id or display name (an id
wins over another cluster's display name, with a warning).
For every reachable cluster the command reads the namespaces you see
through steve (a project member cannot LIST namespaces through the
Kubernetes API, and steve answers every caller with exactly the namespaces
their access grants), groups them by the project their
`field.cattle.io/projectId` annotation names on that cluster,
and asks the cluster's authorizer, as you or as the impersonated user,
whether it may get each namespace a project owns: that is the grant Rancher
gives every member of the project, and false for other projects'
namespaces. A project's `visibility` is the rollup of those answers:
`all`, `partial`, `none`, or `unknown` when a review failed, the project
owns no namespace, or the cluster's namespace read failed
(`namespaceDiscovery`); each namespace row keeps the server's reason
verbatim. Membership is a Rancher fact read from the management plane: a
visible project with a ProjectRoleTemplateBinding naming the subject is in
`memberOf.projects[]` with the RoleTemplates its bindings name. The set's
own `complete` is true only when every read the match depends on
succeeded: the ProjectRoleTemplateBinding LIST, the UserAttribute (the
cached group principals, read through Rancher's `/v1` API) and, when you ask about yourself, your own User
(its principal ids; a `--as` user arrives resolved with them, but a
`--as` user id that Rancher refused to read carries no principal ids read
from Rancher (a typed `local://<id>` carries only itself): `complete` is
then false and `inheritedAccess` is `null`). When one of
those failed, proven memberships stay, `complete` is false and their
`grants` are `null`. `memberOf` itself is `null` only when the
ProjectRoleTemplateBinding read failed ("membership not determined"). A
visible project reached only through ClusterRoleTemplateBindings or
GlobalRoleBindings is `inheritedAccess[]`, never a membership; that list is
`null` ("inherited access not determined") whenever the evidence for an
exclusive classification is incomplete: the membership reads above, or the
ClusterRoleTemplateBinding or GlobalRoleBinding LIST, failed. Its entries'
grants are `null` when a GlobalRoleBinding is among the bindings and the
GlobalRole read failed. A visible project with no Rancher binding at all
is noted as such, with the Kubernetes bindings the authorizer's reasons
credit when every reason parses, and a project whose binding the
authorizer denies everywhere is a disagreement row, not hidden. Namespaces
whose label names a project outside your set are listed per cluster and
never asked about.
A member asking about themselves gets visibility and no membership: the
binding reads are refused to them. Exit 0 when every cluster, project and
namespace answered, 13 when any is `unknown`.

## Diagnostics & support

`logs`/`support-bundle` cover only what Rancher's own Kubernetes API can reach.
`rancher-system-agent` is a node systemd unit, not a pod - its logs are
`journalctl -u rancher-system-agent` on the node itself, and generic pod
logs outside the Rancher components that `logs` covers stay with `inspect pod`
and kubectl.
A log the server refuses is missing evidence, not an absent artifact: the
target's `manifest.json` item becomes an `error:` status naming the pod and
container, the result's `errors` count includes it, and a warning names
it, so `errors: 0` means every requested log is in the archive. A
previous-container log that does not exist stays silent (the container
never restarted); a refused one is a warning.
A run that collects no item from the server fails with the error of those
reads: the code they share (`GENERIC` for a 530, `AUTH` for a 401, `RBAC` for
a 403, `TLS_TRUST` for a certificate failure) and `GENERIC` when they differ.
The first failure's hint and `retryable` are kept only when every failure
shares one code. The archive is written anyway and its `manifest.json` lists
every failure; `data.error.details.outputFile` is its path, `attempted` and
`failed` count the items read from the server, and `first` holds the
certificate facts when the first failure was a certificate failure. The rule
counts the whole bundle, not each requested cluster: a run that collects at
least one item from the server exits 0 with the failures in the manifest,
`errors` and `warnings`. A `--clusters` value naming an offline cluster
therefore still exits 0 while the local cluster answers. The settings, schema
and version files are not counted. Neither is an item the CLI itself could
not write: one left out because a cluster id or namespace in its name is not
a plain file name, or one the server answered whose archive write failed.
A failed settings read still counts in `errors`, though the settings file is
not counted by that rule. A setting the server refuses or fails to answer
(anything but not found) makes the `rancher/settings.json` item an `error:`
status that names the settings not read and the first failure; a setting the
Rancher version does not have (not found) stays silent. When the local
cluster's Kubernetes API responds with 403, the settings and the features are
read through the Steve API as the caller. When the Steve API does the read, a
missing setting is a failed item. The Steve API responds with 404 for a missing
setting and for a refused one. The file holds the settings that were read and is
left out when every read failed. `errors: 0` therefore also means every settings
read got an answer (not found counts as one).
A run ended by an interrupt closes the archive, keeps it and ends with
`INTERRUPTED` (exit code 130), the message naming its path. The default
name is `rancher-support-<unix seconds>.tar.gz`: a rerun in the same second
meets the refusal to overwrite and fails with `VALIDATION`; a rerun a second
later, or at another `--output-file`, works.
An entry is left out of the archive when its file name is not a plain
file name: it has a character other than letters, digits, `.`, `_` and
`-` (a cluster id, namespace, pod or container name is part of it), it is
over 255 bytes, or its part before the first `.` is a Windows device name
such as `con` or `aux`. The `manifest.json` item is an `error:` status (a
cluster whose id is left out is listed as the item `cluster`), the
result's `errors` count includes it, and a warning names the value.
Each pod has its own directory under `logs/<cluster>/<target>/`: the
current log of a container is `<pod>/<container>.log` and the log of its
previous run is `<pod>/previous/<container>.log`. An entry whose name was
already written (ignoring letter case) is left out and shows like any other
left-out entry. A cluster or target named twice in `--clusters` or
`--targets` is used once. A long pod name can make a log path longer
than 260 bytes, which some Windows extractors refuse unless long paths are
turned on.
`support-bundle` is deliberately the half of a two-bundle story that covers
only what Rancher's Kubernetes API can reach: pair it with
[rancherlabs/support-tools](https://github.com/rancherlabs/support-tools)'
node collector for the
node-level half (journald, the system-agent unit, OS state) that no API
call can reach.

## Output formats

`-o`/`--output`: `table` (default, for users) · `wide` (table plus the
wide-only columns: a kind's Wide-marked columns, or the priority columns the
cluster's API server sends for a built-in kind - presentation, never a scope
change: a payload with no wide-only columns renders identically to `table`) ·
`json` · `yaml` ·
`name` (only the NAME column, one per line) · `template=<go-template>` - a
Go template over the `data` of the JSON output (same shape as `-o json`).
Any other value is rejected with a `VALIDATION` error before the command
runs. Every kind has its own table, its columns or the cluster's own (next
paragraph); there is no pretty-JSON fallback under `table`/`wide` - a kind
that did not implement it would fail with a rendering error instead of
silently dumping JSON, so use `-o json` for the versioned envelope.

The table of a built-in Kubernetes kind (node, namespace, pod, deployment,
service, configmap, secret, statefulset, daemonset, replicaset, job, cronjob,
ingress, persistentvolume, persistentvolumeclaim, serviceaccount, event,
horizontalpodautoscaler, limitrange, networkpolicy, poddisruptionbudget,
resourcequota, storageclass, role, rolebinding, clusterrole,
clusterrolebinding) comes from the cluster's API server, as
kubectl's does: the server's column names and cells, the same as
`kubectl get` shows, and with `-o wide` the columns the
server marks as wide. The columns follow the cluster's Kubernetes version.
`json`, `yaml`, `name` and `template=` ask for the object as before. A
namespaced kind listed without `--namespace` has a NAMESPACE column first, and
an empty list prints its header line. If the server answers without a table,
the CLI shows NAME and AGE with a warning. The kinds of Rancher's own APIs
keep the CLI's columns.

Some commands (e.g. `logs`) render a plain-text default
under `table`/default format instead, with warnings on stderr as
`# warning: <w>` lines; `-o json`/`yaml`/`template=`/`name` still see the
normal envelope over `data`.

A warning Kubernetes sends in the `Warning` header of a response, such as
the one for a deprecated API version, is a warning of the command: it is in
`warnings` under `-o json` and `-o yaml`, and a `# warning:` line on stderr
under every other format, as `from the server: <text>` with the server's
text. A `# warning:` line whose text has an invisible format character is
written as a double-quoted string with escapes, and a text with a control
character is dropped. A text the server sends more than once in a run is
shown once. The server's warnings come after the command's own warnings; the
command's own warnings keep their position in `warnings`. When a command
reports in its own warning what the server also warns about, only the
command's warning is shown: `create machine-config` does so for a field the
server removed. A warning sent during a wait is shown when the command ends,
with its result or its error.

Every text format - the text of composites and
`access` - removes control characters (including the escape character
that starts an ANSI sequence, carriage return and tab) and Unicode format
characters from server-sourced text before it reaches the terminal, so server
text cannot drive the terminal. Progress messages on stderr get the same
treatment under every `-o` format. The dry-run preview writes its fields and
values as they are, except that a field or value with a control character, an
invisible format character, a line or paragraph separator or an invalid UTF-8
byte is written as a double-quoted string with escapes, and nothing is
removed. The fields and values are: the kind and name, the profile, the server
URL and the cluster, each changed field's path and values, and each object's kind, outcome, name
and message. A newline in one is the text `\n`: a value cannot add a line. The
namespace lines of the `delete project` result are written the same way. In
the text of `inspect cluster`, `inspect deployment`, `inspect project`,
`inspect user`, `config status`, `config set-token-reuse`, `create token`,
`project move-namespace`, `project remove-namespace`, the OIDC client commands and `auth status`, in the
revoke lines of `auth logout`, `auth delete-token` and `auth delete-profile`,
and in the messages `auth login` and the kubectl plugin
print, free text such as a display name, description, condition message or
error text, and timestamps, token names, user ids and auth config names,
whether read from the server or from config.yaml, lose their newlines too. A
user id is the exception in these texts: one that holds a control character,
an invisible format character or a line or paragraph separator is written as a
double-quoted string with each of them as an escape; no character is removed.
The same holds for each value in the details lines under an `error (...)`
line and for the name and id of each candidate in the `candidates` line under
it. Each cell and header of the `table` and `wide` formats and each name that
`-o name` prints is written the same way. A value that has a control
character, an invisible format character, a line or paragraph separator or an
invalid UTF-8 byte is written as a double-quoted string with escapes, as a user
id is, and nothing is removed. A value in any of these places that is already
such a double-quoted string with escapes, as Go writes it, is written in double
quotes again, with its quotes and backslashes escaped, unless it has a single
quote. The message and hint of an `error (...)` line and the `# warning:` lines
written with an error are cut at `; `, at ` (` and at each remedy command. A
piece that has a control character, an invisible format character, a line or
paragraph separator or an invalid UTF-8 byte is written as a double-quoted
string with escapes; any other piece prints as written. A remedy command in the
line names its `--config` directory outside the quotes. The words after a
command, up to the next `; ` or ` (`, are in the same piece; when that piece has
such a character they are inside the quotes too. The message and hint of a
`TLS_TRUST` error still have such characters removed. The `# warning:` lines of
a command that succeeds or of a dry-run preview, the summary line and each
prompt label are cut and written the same way; a newline in a piece is the text
`\n`, so a value cannot add a line.
When the text of a result had a character removed or an invalid UTF-8 byte
replaced, one more line on stderr follows the result's warnings and says so:
`# warning: this output had characters a terminal cannot show; run the command
again with -o json to see the exact values` for a command that reads from the
server, `# warning: this output had characters a terminal cannot show; -o json
shows the exact values` for a command that works only on this machine, and
`# warning: this output had characters a terminal cannot show; they were left
out or replaced` for a command that writes to the server or shows its result
once. A notice on stderr that had a character removed or replaced is followed
by the line `characters a terminal cannot show were left out or replaced`.
`-o json` and `-o yaml` print no such line, and neither do `auth logout`, `auth
delete-token`, `auth delete-profile` and `auth set-server-ca`.
Verbatim by design, and untrusted content when echoed: `json`, `yaml` and
`template=` (the bytes are
the data), `logs` (container output whose newlines are its structure), and the
file and script output of `kubeconfig`, `create kubeconfig` and `completion`.
`-o yaml` and `kubeconfig` write DEL, the characters U+0080 to U+009F, U+FFFE
and U+FFFF as YAML escapes (`\x7F`, `\N`, `\uFFFE`) inside a double-quoted
string, which YAML readers decode back to the original character, and `-o json`
writes them as they are.
A value a command shows only once (a bearer token, a client secret) that holds
such a character prints in Go's quoted form, and its line says so; `-o json`
carries the value as it is.
Structured output (json, yaml, and template)
omits `metadata.managedFields` (kubectl-parity; no opt-out flag - read the
raw API for
[server-side-apply](https://kubernetes.io/docs/reference/using-api/server-side-apply/)
forensics). The structured output of `get` also leaves out the values a
preview hides, except that `get secret` shows `data` and `stringData`.
The structured output of `get` also hides the annotations
`kubectl.kubernetes.io/last-applied-configuration` and
`objectset.rio.cattle.io/applied` of every sensitive kind and every kind with
hidden fields, `get secret` included, because both annotations hold a copy of
the object as it was last applied. Every other kind shows them.

Five commands are exceptions to the versioned-envelope rule, all for the
same reason: their consumer parses a specific format, not the envelope.
`completion`, `kubeconfig`, and `create kubeconfig` reject `-o json`/
`-o yaml` outright (a table-only `OutputPolicy`) - a shell completion
script and a kubeconfig YAML file have their own formats to satisfy.
`auth get-token` and `token` accept `-o json` but emit a raw Kubernetes
`ExecCredential` object with no envelope wrapper, verbatim to what
kubectl's exec-credential plugin protocol requires. `rancher schema
-o json`'s per-command `outputPolicy` field is the authoritative
machine-readable source for which formats any given command accepts.

The envelope of a command that acts with a profile has a top-level key
`profile` under `-o json` and `-o yaml`, in a result, a dry-run preview and
an error alike; no other format shows it. Its keys:

- `name`: the profile's name. Absent when the run uses no profile:
  `RANCHER_CLI_URL` names a server other than the profile's, or the directory
  has no profile and the run uses `RANCHER_CLI_URL` and `RANCHER_CLI_TOKEN`.
- `url`: the server URL, scheme and host only.
- `user`: `{kind, id}`, the user the profile records, when the credential
  is the profile's stored login. It is `null` when the user is not known: the
  credential comes from a credential helper or `RANCHER_CLI_TOKEN`, there is
  no credential, or the profile records no user. The login name is never
  given.
- `credential`: where the run's credential comes from, `{source, helper}`.
  `source` is one of `stored` (the profile's login in the keychain or the
  file store), `helper` (a credential helper), `none` (the profile is logged
  out, or its store has no token) and `RANCHER_CLI_TOKEN`. `helper` is the
  credential helper's name, present only when `source` is `helper`.
- `chosenBy`: how the profile was chosen: `flag` (`--profile`), `variable`
  (`RANCHER_CLI_PROFILE`), `argument` (the profile name the command takes as
  its argument) or `default`. Absent when `name` is absent.

The object has three forms, which differ in the keys they have:

- The full form has every key. It is on the result of a change, and on every
  preview and every error of a command whose result has the full or the
  short form, except the errors listed below.
- The short form has `name` and `credential`. It is on the result of a read.
- The name-only form has `name` and `chosenBy`. `auth login`, `auth logout`,
  `auth delete-profile`, `auth set-default-profile` and `auth
  set-server-ca` put it on their results, their previews and their errors: the profile they
  act on is the one the run names, else the default profile, even when
  `RANCHER_CLI_URL` names another server. Every other command puts it on an
  error that refuses the profile:
  - an unknown name;
  - `--profile` beside `RANCHER_CLI_TOKEN` or beside another server's
    `RANCHER_CLI_URL`;
  - a refused URL;
  - a run by the name of one of several profiles at the same server whose CAs
    differ;
  - a `credentialStore` in `config.yaml` that
    `RANCHER_CLI_CREDENTIAL_STORE` contradicts.

`auth logout` and `auth delete-profile` of a kubectl login give the name-only
form under `pluginLogin` in place of `profile`.

There is no `profile` key when the run uses no profile:

- there is no default profile, or no profile at all;
- the directory has no `config.yaml` and `RANCHER_CLI_URL` and
  `RANCHER_CLI_TOKEN` are not both set;
- `config.yaml` cannot be read or is of another version;
- the run is by `RANCHER_CLI_URL` alone, at a server whose profiles have
  different CAs;
- `RANCHER_CLI_URL` names another server and `RANCHER_CLI_TOKEN` is not set;
- an error is raised before the run has a profile: a usage error, or
  `--profile` beside `--all`, `--clear` or a different profile name
  argument;
- the command is `auth logout --all`, `auth set-default-profile --clear`,
  `auth set-default-profile` with no name and no `--clear` (its refusal lists
  the profiles), or `auth login --url` with no name and no `--profile`;
- the command uses no profile (for example `rancher schema`);
- the output is the kubeconfig that `kubeconfig` and `create kubeconfig`
  write, or the kubectl plugin's output.

The `profile` key is built from the `config.yaml` the run loaded, before the
command runs. It reports what that file and the credential store setting say;
it does not contact the server. The text of a dry-run preview names the
profile and the server URL on its `profile:` and `url:` lines.

Each command in `rancher schema -o json` also carries `serverAccess`, the
most it may do on the Rancher server: `none` (never contacts it), `read`
(reads server state only) or `write` (may create or delete server objects;
the command's `desc` names which). A mutating command is always `write`;
`auth logout`, `auth delete-token` and `auth delete-profile` are `write`
because they delete the tokens the CLI created. A command card's contract
line shows it as `server=read` or `server=write`.

## Color

`--color`: `auto` (default) · `always` · `never` - controls whether
`table`/default/`wide` text (the header row, the `error (CODE):`/`hint:`
prefixes, a once-only credential's shown-once line) is styled with ANSI
escapes; `json`, `yaml`, `name`, and `template` output never carries styling
regardless of this flag. Precedence, checked in order: `--color=never` or
`--color=always` always wins, overriding every environment variable. Under
`auto`, `NO_COLOR` set to any non-empty value turns styling off; otherwise
`CLICOLOR_FORCE` or `FORCE_COLOR` set to a non-empty value other than `0`
turns it on. If none of those apply, styling follows whether the stream
being written to (stdout or stderr, resolved independently) is a
terminal.

## Error codes

Every error the CLI reports carries one of these codes in
`data.error.code` (and in the `error (CODE):` text prefix) and exits with
the status shown. The set is stable: `rancher schema --common -o json` lists
it under `errorCodes` (as does `rancher schema --all -o json`) with the same
exit and meaning, and this table is tested against that manifest. Whether a
particular error is worth retrying is a property of the error, not of its
code, and travels in the envelope's `retryable` field; the `hint`, when
present, is the remedy.

<!-- conformance:error-codes -->
| Code | Exit | Meaning |
|---|---|---|
| `NOT_LOGGED_IN` | 2 | the config directory has no profile, or the selected profile has no stored credential and RANCHER_CLI_TOKEN is not set |
| `NO_DEFAULT_PROFILE` | 2 | the config directory has profiles but no default profile, or its default names no profile, and the run named none with --profile or RANCHER_CLI_PROFILE |
| `HELPER_CANNOT_STORE` | 2 | a login signed in and the directory's credential helper responded that it cannot store a credential: nothing was stored and the token the login created was revoked; a login with --from-helper records the user of the credential the helper has instead |
| `HELPER_HAS_NO_CREDENTIAL` | 2 | a login with --from-helper found no credential in the directory's credential helper for the profile at its server: the helper must have one, or create one; nothing was stored or recorded |
| `CONFIRMATION_REQUIRED` | 2 | the mutation was not applied because a required gate flag (--apply, --yes, --allow-deprecated) was missing; the message names the flags |
| `DRY_RUN_NOT_APPLICABLE` | 2 | --dry-run was given to a command that does not mutate |
| `AMBIGUOUS_SELECTION` | 2 | more than one value matched and none was selected; the error lists the candidates the command has |
| `CONFLICT` | 5 | a write collided with existing state: a resource changed on the server since it was read, a name already exists, a profile has a different CA saved for its server than the one --cacert names, the config directory changed while the command ran, or the server returned 409 |
| `LOCK_TIMEOUT` | 8 | a config-directory lock was not released within the wait, usually because another rancher process is writing |
| `AUTH` | 3 | authentication failed: the server rejected the credential (HTTP 401), Rancher refused the sign-in, the exchange with the identity provider failed or timed out, an environment URL was set without RANCHER_CLI_TOKEN, or the credential belongs to another Rancher user than the call names |
| `CREDENTIAL_REPLACED` | 3 | the stored credential of a profile or kubectl login was replaced by another config directory that shares this one's identity, or by a login in progress |
| `LOGIN_INCOMPLETE` | 3 | a login for a profile or kubectl login is in progress, or ended before it recorded its credential identity |
| `CREDENTIAL_TRANSITION_INCOMPLETE` | 3 | a change of this directory's credential store has work left: the old copy of the credential it changed, or the store pin, is not settled yet; a second store change is refused until it is, and other commands proceed |
| `CREDENTIAL_STORE_UNAVAILABLE` | 14 | the credential store this directory uses cannot be read or written right now: a locked keychain, a keychain prompt that was cancelled, a keychain that cannot be reached, or a credential helper that is missing, timed out or failed; the message gives the store, the name the credential is stored under when one credential failed, the cause as far as it is known, and the remedy |
| `CONFIG_VERSION` | 15 | a file of the config directory was written by another release of the CLI; details name the file (file), the version number it has (foundVersion, null when it has none) and the version number this release writes (expectedVersion), both integers; a file with no version number or a lower one was written by an earlier release, and the message gives the steps that remove the directory and log in again with this release; a higher one was written by a newer release, and the remedy is to run that newer release |
| `NOT_FOUND` | 4 | no such resource, profile, or name: the server returned 404 for an object or for an API through a downstream cluster, the config directory has no such profile, the config directory does not exist (for a command that only removes or changes what it has), or the name matched nothing in already-fetched data; when the command has the list of names it could have meant, the error lists them as candidates |
| `RBAC` | 6 | the server denied the request for lack of permission (HTTP 403, except a 403 from Kubernetes admission that the VALIDATION description lists, and a temporary 403 from Kubernetes admission (the server could not check the request yet), which is a retryable GENERIC; and for `create password-change-request` the 401 Rancher sends when you change another user's password without permission) |
| `VALIDATION` | 2 | the request was refused before or by the server: a missing or invalid flag or argument, a mutation under read-only mode, a disabled feature, a config.yaml whose `version` is not an integer, an object the server refused (HTTP 400 or 422, or a 403 from Kubernetes admission: a ResourceQuota, a LimitRanger, PodSecurity, a namespace that is being deleted or may not be deleted, a ValidatingAdmissionPolicy, or a refusal by one of the ServiceAccount, Priority, RuntimeClass, PersistentVolumeClaimResize or CertificateSubjectRestriction admission plugins; for `app install`, `app upgrade` and `app uninstall`, also the 500 that Rancher returns when Kubernetes admission refuses the pod it runs Helm in), or, for `create password-change-request`, a missing or wrong current password that Rancher reports with a 500 |
| `PRIME_REQUIRED` | 9 | the command requires Rancher Prime and the connected server does not have it |
| `TLS_TRUST` | 10 | the server's TLS certificate is not trusted and was not accepted |
| `CAPABILITY_UNSUPPORTED` | 11 | the workflow the command needs is not supported by the connected server or by this CLI |
| `INTERRUPTED` | 130 | the command was ended by Ctrl-C or a termination signal |
| `GENERIC` | 1 | an error with no more specific code, including a server or transport failure |
<!-- /conformance:error-codes -->

The `NOT_FOUND` error of a project, cluster, cloud credential, pod, user or role
lists at most 10 candidates. The one exception is `get`, `patch` or `delete` of
a `user`, `project`, `roletemplate`, `globalrole`, `nodedriver`, `authconfig` or
`management-node`, when several objects have the username, display name or node
name you typed: the error has every one of them as candidates. The lookup of a
project, a cluster, a cloud credential or a pod lists the first 10: the entries
whose id or name contains the typed text come first and the others follow, each
part by id (ids sort as text: `p-10` comes before `p-2`). The `VALIDATION` error
of `--project` without `--cluster` lists the first 10 clusters that have the
project, by id. The lookup of a user or a role lists the first 10 that contain
the typed text, or the first 10 of all when none does. When a list is longer
than 10, `data.error.candidatesTotal` gives the size of the full list, and the
text output reads `candidates (10 of 77)`. The `hint`, when there is one, is the
command that lists them all; when the `--project` error tells you which clusters
to pass, its hint lists every cluster you can read, and when several projects on
one cluster have that display name, its hint lists the projects on that cluster.
`AMBIGUOUS_SELECTION` lists every match.

The `--dry-run` preview of a command that changes the server names every flag
its `--apply` run needs: the text ends with `dry-run preview - re-run with
<flags> to apply the change`, and the JSON or YAML preview lists the same flags
in `data.gates`. The flags are `--apply`, then `--yes` for a destructive change,
then `--allow-deprecated` for a command whose stability is `deprecated`.
`rancher schema` lists the same flags as the `gates` of the command, and the
`CONFIRMATION_REQUIRED` message names the ones the run was not given. For a
command whose `destructive` is `dependsOnInput`, `rancher schema` lists
`--apply` only, and the preview adds `--yes` when the change is destructive.
A read-only or local command refuses a typed `--apply`, `--yes` or `--allow-deprecated`, whatever its value
(`--apply=false` too), with `VALIDATION` (exit 2). Only a mutating command takes them.

`data.error.outcomeUnknown` is `true` on the error of a write the server may
have received whole and whose result the CLI does not know: the connection
failed, or the request timed out or was stopped, after it was sent, or the
server responded with 502 or 504, or with 500 or 503 and a body that is not a
Kubernetes Status. A request counts as sent when the CLI finished writing it.
It also counts as sent when it timed out or was stopped after the CLI started
to send it, unless the CLI saw the write of the request fail, because the
server may have received all of it. The same applies when the server
responded before it read the whole request and the command was stopped while
the CLI read that response: the server may not have received all of it, and
the CLI cannot tell.
A proxy between the CLI and the Kubernetes API server, or the API server when a
request runs past its own time limit, responds with 502 or 504 after the
request may have reached the API server. Rancher's cluster proxy responds to a
failed round trip with a 500, and the Kubernetes aggregation layer in front of
ext.cattle.io responds to a failed proxy call with a 503, whether or not the
request reached the API server; neither body is a Kubernetes Status. A 500 or
503 that is a Kubernetes Status is the API server's own response and keeps its
error. The error is `GENERIC` and not retryable: running the command again can
apply the change a second time, or create a second object. Its message and
`hint` give the `rancher get`
command that reads the object, or lists the objects of its kind for a create
that sent no name. Run that command first: if the object shows the change, do
not repeat it. An error with no `hint` is a write the CLI has no command to
read back: the message says to check whether the change is on the server. A
delete of an object you cannot get, which is sent with a uid precondition, has
no `hint` either: the message says to ask a user who can get the object to
check, and names the command that lists the objects of its kind, which you may
not be allowed to run. The field is set on the writes of the commands that
create, patch or delete a resource through the Kubernetes API, and `create
user` keeps it on an error after the user was created. `auth login` sets it
when its sign-in or the create of its derived token was sent and got no
response, or one of the responses above: the server may have created a token
whose value the CLI never received, and `details.sessionToken.outcome` or
`details.derivedToken.outcome` is `unknown` (see "When login fails after a
token was created"). That error keeps the code and `hint` of the failure it
reports and is not always `GENERIC`; it is not retryable, nor is its copy in
`details.primary`, and neither message ends with the words that say a retry
may succeed. Its `hint` is the next step, not a read to run
first: logging in again creates another token and changes nothing else, and
`details.recovery` says how to find and revoke a token the failed login left.
A SAML sign-in sets it too, in `auth login`, `auth get-token` and `token`, when
it fails, times out or is stopped after the sign-in page was shown and before
the CLI has an auth token to check: the browser sign-in can still create the
token. A token that fails the check, because it is not a usable Rancher token,
is `unidentified` and does not set it.
`auth get-token` and `token` set it, as `auth login` does, when the result of a
sign-in, or of the create of a derived or cluster token, is unknown (see "When
login fails after a token was created"). Their error keeps its code and is not
retryable, and its message does not end with the words that say a retry may
succeed. Running kubectl again creates another token and changes nothing else;
when the error has `details`, `details.recovery` says how to find and revoke a
token the sign-in left. A failed `auth login` or `auth get-token` whose only
unknown result is a token delete does not set it; the delete is
`cleanup.result: unknown` in its details.
`auth logout`, `auth delete-token` and `auth delete-profile` do not set it: a
token whose delete has an unknown result is in `data.notRevoked` with reason
`unknown`.
`revoke` and `delete project --delete-namespace`, which send a sequence of
deletes, set it when the delete that stopped the sequence has an unknown result.
`revoke` lists that binding in `details.failed` with `outcomeUnknown: true`, not
in `details.deleted`, and the `hint` lists the bindings at the scope; read them
before you run the same command again. `delete project --delete-namespace` lists
that namespace, or the project, as `unknown` in `details.objects` with the
message of its delete. The `hint` reads that namespace, or the project. After a
namespace, read it, then list the namespaces that remain with the plain
`--dry-run` and preview the delete for them. The plain `delete project` returns
the error of its delete, with the field and no `details.objects`. `create token`
and `create kubeconfig` add to the message that the value of a token or
kubeconfig the request created was never shown and cannot be read later, and the
list that finds exactly that object: `get token` or `get kubeconfig` with
`--selector` on the `cli.rancher.io/request-id` label the request sent, which is
also their `hint`. `create oidc-client`, `oidc-client add-secret` and
`oidc-client rotate-secret` add that a client secret may exist whose value was
never shown, and how to rotate it (for `rotate-secret`, that the old value may
have stopped working). `app install`, `app upgrade`, `app uninstall`, `extension
install`, `extension upgrade`, `extension uninstall`, `node drain` and `node
stop-drain` through Rancher's node action, and the cloud credential writes,
which send a Rancher action or a request to Rancher's Norman API, set the field
too, and word their message the same way as the other writes. For these a 500 is
an unknown result, because Rancher responds 500 to an error it meets after it
started the work. The exceptions are a 500 that refuses the pod Rancher runs
Helm in (see "A refused Helm pod") and a 500 from the Harvester kubeconfig
check, which wrote nothing. A 503 keeps the code the error codes table gives it.
The field is never set on a dry run, which changes nothing, or on a request that
was not sent, such as one whose connection was refused. A command stopped after
such a request was sent ends with `INTERRUPTED` and keeps the field, the message
and the `hint`.

`rancher create password-change-request` gives two of Rancher's responses to
a PasswordChangeRequest a different error code, chosen by the text of the
message. A 500 whose message contains `error updating password: invalid
current password` is `VALIDATION` (exit 2). Rancher sends it when you change
your own password without permission to change every user's password and the
current password (`spec.currentPassword`) is wrong or missing; Rancher gives
the same response for both. Changing every user's password takes permission
to update `users.management.cattle.io` and `secrets` in the
`cattle-local-user-passwords` namespace. A 401 whose message contains `not
authorized to update password` is `RBAC` (exit 6). Rancher sends it when you
change another user's password without permission to change every user's
password. Neither error has a hint. A response with any other text keeps the
code it gets on every other command (`GENERIC` for a 500, `AUTH` for a 401).

When the error cannot be encoded in the chosen format, or its write to
stderr fails once, stderr gets the one line `error (CODE): message`, the same
line under `-o json` and `-o yaml`. When stderr cannot be written at all,
nothing is written and the exit code is the error's own.

## Machine hints

An error's `data.error.hint` field, when present, is exactly one command
that reads the same in POSIX sh, bash, zsh, fish, PowerShell 7 and Windows
PowerShell 5.1: every value is in single quotes. It carries only concrete,
already-known values - never prose, a `<placeholder>`, an `[optional]`
flag, or an "X or Y" alternative. A value that cannot be written that way
(it has a single or double quote, a typographic single quote, two
backslashes in a row, a final backslash or a character a terminal cannot
show, or it is empty) leaves its command out: the `hint` field is absent,
or for a delete of a token or kubeconfig holds the command that lists them,
and the message says a command is left out. A sequence of commands is left
out whole. One text is for POSIX shells only: the pipeline that sets a
password after `rancher create user`. cmd.exe is not a target. Guidance that
needs a value the CLI does not have (an unknown URL, a name that does not
exist) goes in the message body instead, with no `hint` field at all: the
field's absence is itself informative - nothing here is safe to run as-is.
Agents may execute a present hint after the same inspection any other
emitted text gets before being treated as argv.

A hint or remedy that changes something carries `--dry-run`, and the
message says to add the gates of the command (`--apply`, `--yes` for a
destructive change, and `--allow-deprecated` for a deprecated command) after
reading the preview. A command that deletes a
token or kubeconfig the CLI created or recorded keeps `--apply --yes`: the
header of a created kubeconfig file and the text that says how to create a
token or kubeconfig again name the delete that way, or the command that lists
them when the name cannot be printed so that every supported shell reads it
as written. A remedy command ends
its sentence: no comma, period, parenthesis or word follows its last
argument. A name that starts with `-` follows the command's flags and `--`,
and is read as a name. These rules hold for every text. The exceptions keep
`--apply --yes`: a command that deletes a token or kubeconfig the CLI created
or recorded, and the `create kubeconfig` remedy in the notice `rancher kubeconfig`
prints when no stored login answers.

A remedy command in an error's message, hint, warnings or details, in the
warnings of a successful run and in the prompter's notices names `--config`
and the config directory (absolute, shell-quoted) after `rancher` unless a
command pasted without `--config` in the same environment would open the same
directory. So a run against a directory other than the platform default
names it (chosen with `--config`, `RANCHER_CLI_CONFIG_DIR` or a custom
`XDG_CONFIG_HOME`), and so does a run against the platform default when
`RANCHER_CLI_CONFIG_DIR` or `XDG_CONFIG_HOME` points elsewhere; a run whose
directory is the default and nothing else says otherwise prints no
`--config`. A config directory whose path cannot be printed so that every
supported shell reads it as written leaves the commands that name it out. Result text, the summary line, the dry-run preview and the json and
yaml output, result data included, name the directory like the other channels,
and so do `notRevoked[].error` and `notRevoked[].recovery` of `auth
delete-profile`, `auth logout` and `auth delete-token`;
the text of `rancher logs`, table, wide, name and template output print remedy
commands without it. Errors rendered before the directory is
resolved (an unknown command or flag, a flag value that is another flag)
print them without it too, and so do commands that read no directory
(`--help`, `--version`, `rancher schema`, `rancher completion`,
`rancher skill`). `kubeconfig` names the directory in every remedy, the
default included; `auth get-token` does too, except in a call with
`--user-id` and no `--name`, and so does the legacy `token` command.

## Read-only mode

Any one of three sources puts a run into read-only mode, which refuses
every command that makes changes before any network call; once on,
nothing in that run turns it off:

- Config: `readOnly: true` (top-level config field).
- Env: `RANCHER_CLI_READONLY`.
- Flag: `--read-only` (global); refused on local commands (see Scoping).

> [!IMPORTANT]
> `RANCHER_CLI_READONLY` follows non-empty-means-set - the literal string
> `"false"` still turns read-only mode ON. Every `RANCHER_*` variable in
> this CLI behaves this way.

Refusal is `VALIDATION`, naming the command and the active source(s) (e.g.
"enabled by RANCHER_CLI_READONLY"). Nothing in a run turns read-only mode
off; to run the command, remove every source the message names.
`rancher schema -o json` reports the resolved state (`readOnly`,
`readOnlySources`) so an agent can check before trying.

Scoping, stated honestly: read-only mode refuses `Mutating` commands - the
CLI's managed-resource surface - and the typed flag is also refused on local
commands (below). Under config or environment read-only mode, local commands
(`auth login`, `auth status`, `config *`, `kubeconfig`, `skill *`,
`completion`) stay usable; otherwise read-only mode would also stop you from
logging in and editing the config. A typed `--read-only` on a local command
is refused with `VALIDATION` before the command does anything
(`--read-only=false` included), with no hint: run the command without
`--read-only` and without any value typed with it. The environment variable and the
config field are the only forms that apply to every run. An agent that types
`--read-only` on every call loses `auth status`, `config *` and
`kubeconfig`; set `RANCHER_CLI_READONLY` for the process instead.

Under config or environment read-only mode the CLI still revokes its own
tokens: `auth logout`, `auth delete-token` and `auth delete-profile` delete
the tokens the CLI created and recorded (see
[Revoking the CLI's tokens](#revoking-the-clis-tokens)).

> [!WARNING]
> Read-only mode is a CLI-side courtesy layer, not a security boundary.
> Real enforcement is a Rancher token bound to read-only RBAC - pair them.

`--dry-run` of a mutating command still sends write-verb requests
server-side (admission dry-run); a genuinely read-only RBAC token cannot
dry-run at all. `app install`, `app upgrade`, `app uninstall`, `extension
install`, `extension upgrade` and `extension uninstall`; `node drain` and
`node stop-drain` for a caller without access to Rancher's local cluster; and
the cloud credential writes through Norman are the exceptions: their preview
comes from server reads (`previewSource: serverReads`). Read-only mode doesn't
special-case this - it refuses mutating commands outright, `--dry-run` included.

## Supported server version

The CLI declares a minimum supported Rancher version, `>= 2.14`
(`rancher schema -o json` → `minRancherVersion`). Enforcement today is
warn-only: `auth login` and `auth status` call the unauthenticated
`GET /rancherversion` endpoint and emit a warning - never a failure - when
the connected server is below the floor, or when the version can't be
determined at all. An unreachable endpoint, a non-200 response, or an
unparseable value (e.g. a dev/head build) all assume "supported" and warn
instead of refusing. No RBAC permissions are required.

One command refuses on a server below a named version. On Rancher before
2.15, `create kubeconfig` with a token the CLI created for a login (or an ext
token in `RANCHER_CLI_TOKEN`) ends in `CAPABILITY_UNSUPPORTED` (exit `11`),
names Rancher 2.15 and the remedy: log in with an API token
(`rancher auth login <name> --token-stdin`) or set `RANCHER_CLI_TOKEN` to one.
The error has no hint. Its message ends with the login command only when the
stored login is a profile's, which `rancher auth login` accepts (a kubectl
login's is not); otherwise the message names `RANCHER_CLI_TOKEN`. A server whose version
cannot be read, or that reports no version number, keeps the server's own
error.

Graduation intent, not implemented today: refuse-with-escape-hatch (e.g. a
`--allow-unsupported-server`-style flag) once there's real-use feedback on
the warn-only period.

**`auth status` enrichment.** `rancher auth status [name]` checks the named
profile, else the profile `--profile` or `RANCHER_CLI_PROFILE` names, else the
default profile. Beyond connectivity, `auth status -o json` also
reports `user`, the user the profile records (`{kind, id, name}`, with `name`
the login name as the server reported it at login and `null` when no login
name is recorded (a v3 token, `--no-verify`, or a server that reported none);
the whole `user` is `null` under `RANCHER_CLI_TOKEN` and when the profile
records none), `credential` (always present: `{source, helper, provenance,
authConfig, tokenRef, expiresAt}`, with `source` one of `stored`, `helper`,
`none` and `RANCHER_CLI_TOKEN`, `helper` the credential helper under a helper
store, and the record's values `null` under `RANCHER_CLI_TOKEN`; `tokenRef` is
`{kind, name, uid}`, with `uid` omitted when none is recorded),
`rancherVersion`/`supported` (the version-floor check above),
`identity` (the caller's `userID`, from a create-verb identity probe against
`ext.cattle.io`), `token` (the effective token's
name/kind/provider/expiry/`current` marker), and `tls`, the TLS details of the
connection that carried the version request to the server that the command used (the
URL of the profile, or `RANCHER_CLI_URL`):
`{version, keyExchange, postQuantum, cipherSuite, certificateKey, godebug}`.
`keyExchange` is the name of the key exchange group (`X25519MLKEM768`,
`X25519`, and `secp256r1`, `secp384r1` and `secp521r1` for the P-256, P-384
and P-521 curves), `postQuantum` is true when the group has a post-quantum
part, `certificateKey` is the type and size of the key in the certificate that the
server presented (for example `RSA 2048`, `ECDSA P-256`, `Ed25519` or
`ML-DSA` with its parameter set), and `godebug` lists the settings of the
`GODEBUG` environment variable that turn off a post-quantum key exchange group
(`tlsmlkem=0`, `tlssecpmlkem=0`) or restrict the key exchange groups or the
certificate keys (`tlskex` and `tlsauth` with the value `no256ecc` or `pq`),
each as `name=value` (an empty array when none is set). `keyExchange` and
`certificateKey` are `null` when the connection does not report them. `tls`
describes the server that answered the CLI: Rancher itself when nothing sits in
front of it, otherwise the load balancer or proxy that ends the TLS. `tls` is
`null`, with a warning, for an `http` server URL and when the connection gives no
TLS details. A `GODEBUG` setting that
turns off a post-quantum key exchange group also gives a warning that says which
setting it is and to remove it from `GODEBUG`; a setting that only restricts
the handshake gives a note line in the text view. An `ext.cattle.io` token is read
through the Kubernetes API of Rancher's local cluster. A
`management.cattle.io/v3` token is read with `GET /v3/tokens/<name>` on the
Norman token API, which Rancher lets the token's owner call with no further
permission. `token` is `null`, with a warning, only when the token cannot be
read. The warning carries the message of the error, for example the server's
message for a 403 or `the server rejected the credential (401)` for a 401. A
404 for a `management.cattle.io/v3` token gives
`the server has no such token (revoked or rotated)`, followed by the command to
log in again, or by `set RANCHER_CLI_TOKEN to another token` when
`RANCHER_CLI_TOKEN` supplies the token. A 404 for an `ext.cattle.io` token
gives the same text when the version check finds the server at or above the
supported minimum; when the server is below it, or its version cannot be read,
the warning says `ext.cattle.io` is not served by this server. A token with no
`:`, or with nothing before it (after `ext/` for an ext token), is not read,
and the warning says the token is not in the form `<name>:<secret>` or
`ext/<name>:<secret>`.
Any of these fields degrading to `null` with a warning is expected, not a bug -
including `identity` under a read-only-RBAC token, since the identity probe is
itself a create-verb request. `auth status`'s connectivity result (`ok`) never
depends on them.

`token.kind` is Rancher's own kind of token: `session` for a login token,
`derived` for any other token, an API key pasted at login included. For a
`management.cattle.io/v3` token, Rancher reports `current` as true only for a
login token; a pasted API key shows `current: false`.
`credential.provenance` is the CLI's own record of who created the stored
token: `derived`, `legacySession` or `execLogin` for a token that a CLI login
created, `userSupplied` for a pasted token. It decides whether `auth logout`
and `auth delete-profile` delete the token from the server; they leave a
`userSupplied` token in place. The two fields are separate facts, and both can
read `derived`.

When the profile records a user id and the server's SelfUser response names
another user, `auth status` fails with `AUTH` (exit 3) and prints no report:
a profile is for one user. The message names both user ids, and `details`
holds them as `recordedUserId` and `serverUserId`; the remedy is to log in to
the profile again with the credential of the recorded user, or to log in
under another name for the other user. For a profile on a credential helper
the remedy is, when the credential helper stores credentials, to log in to
the profile again as the recorded user with `auth login <name>`; or to make
the credential helper return the credential of the recorded user and run
`auth status` again; or, to keep both users, to make the credential helper
return the other user's credential for a new name and record that user under
it with `auth login <new-name> --url <url> --from-helper`. Under
`RANCHER_CLI_TOKEN`, for a profile that records no user, and when the
SelfUser request fails, nothing is compared.

## When login fails after a token was created

A provider sign-in creates tokens on the server before anything is stored
locally. If the login then fails, the CLI revokes what it created and
reports the outcome in the error's `details`:

- `stage`: `authentication` (before the credential was ready), `commit`, or
  `clusterToken` (the kubectl plugin's own step, creating the first
  cluster-scoped token from a login credential it just created).
- `sessionToken` / `derivedToken` / `clusterToken`: each token's `outcome`
  (`known`, `unknown` when the server may have a token the CLI never saw,
  `unidentified`, `notCreated`), its resource name, and its `cleanup`
  result. `clusterToken` is the cluster token of the kubectl login, revoked
  with the login credential as bearer. A create is `unknown` when it was sent
  and got no response, or got a 502, a 504, or a 500 or 503 with a body that
  is not a Kubernetes Status (the responses that set `outcomeUnknown` on other
  writes), or got a 2xx response whose body could not be read or does not
  show a token; any other error response is `notCreated`, and a create that
  was not sent is not reported. `cleanup.result` is `revoked`,
  `alreadyGone`, `failed` (`cleanup.error` has the response or the error),
  `unknown` (the result of the delete is unknown: it was sent and got no
  response, or got one of those responses; or, for a v3 token deleted with
  its own bearer, it got 401 or was not sent after a logout with an unknown
  result (the logout was sent and got no response, or got one of those
  responses); `cleanup.error` has it), `notAttempted` or `notApplicable`.
- `credentialRecovery`: what the local credential store may still have and
  the command that clears it (`rancher auth logout <name>`, which removes
  the credential from every backend).
- `configRecovery`: a profile or kubectl login this login wrote could not be
  restored; `command` removes it and `prior` is its complete earlier state
  (absent when the login created it). For the exec plugin in a config
  directory whose path cannot be printed so that every supported shell reads
  it as written, both recovery `command` fields are empty and the message says
  why: no command can name that directory. Both `command` fields are also
  empty when a value in the command cannot be printed so that every supported
  shell reads it as written; the message says so.
  Each superseded token in `prior.supersededTokens` carries `server`, the
  canonical URL of the server it lives on, and `uid` when it has one.
- `operationMarker`: the tokens a password or device-code sign-in creates
  carry `[op:<marker>]` in their description, so a leftover can be found
  by listing the collection its `kind` names and revoked with the
  `recovery` command.
- `primary.details`: the certificate's facts (`kind`, `fingerprint`,
  `subject`, `issuer`, `notBefore`, `notAfter`) when `primary` is a
  `TLS_TRUST` error, including the check of the signed-in user against
  `--user-id` in the kubectl plugin's sign-in. Absent for any other failure.

Login deletes the transient session token (a kubeconfig token after a
browser (SAML) sign-in) with its own bearer through
Rancher's logout endpoint (`POST /v1/logout`, which deletes the token its
bearer names), and sends the delete through the Rancher proxy when logout
does not answer 200 or 204. A standard user cannot delete a
`management-token` through the proxy, so a token neither request
deleted (a provider set to forced single logout fails logout) stays valid
until it expires. It is listed in `residualTokens` (on a failed login, in
`sessionToken`) with its `cleanup.error` naming both answers, for example
`logout 500; delete 403 Forbidden`. The text `<ref> expires at <time>; an
administrator can delete it sooner with: <command>` (`<ref> expires; an
administrator can delete it sooner with: <command>` when the server
reported no expiry) is in
`warnings` on a successful login and in `details.recovery` on a failed one;
it carries no command hint, because
only an administrator can run the command.

A leftover derived token is always a `token`. A leftover session token is
whatever kind Rancher created it as: `management-token` (a deprecated
kind: deleting it needs `--allow-deprecated`) or, on a Rancher that has
moved session tokens to the new API, a `token`; the failure details say
which (`sessionToken.ref.kind`, or `sessionToken.kind` when the name is
unknown). When the sign-in response of a password or OAuth login was
lost, the kind is unknown too and `recovery` names both collections, so
the marker search cannot miss the token. The management-token list and
delete commands are an administrator's to run. A pasted or piped token is
yours and is never revoked.

A browser (SAML) sign-in is different: Rancher creates a kubeconfig
token from the browser, with its own description, so it carries no marker.
A kubeconfig token is always a `management-token`, and deleting it needs
`--allow-deprecated`. When the CLI learned its name from the sign-in,
`recovery` gives the exact `management-token` command, which is an
administrator's to run. When it did not, `sessionToken.search` carries
what the CLI knows: the auth provider, when the browser was opened
(`handoffAt`), when the CLI stopped waiting (`pollEndedAt`, which is not
a bound: the browser sign-in can complete later), and, when the server
declared one, the request expiry (`requestExpiresAt`). Those facts narrow
a manual check; they cannot identify the token. An administrator can
inspect the candidates with `rancher get management-tokens -o json`; the
user who signed in can find them in the UI under Account & API Keys.

## Revoking the CLI's tokens

`rancher auth logout`, `rancher auth logout --all`, `rancher auth
delete-token` and `rancher auth delete-profile` delete the CLI's local
copies - the login token in every backend and the exec-credential cache
records - then delete on the server ("revoke") the tokens among them the CLI
created and recorded:

- a cached cluster token whose cache record carries `tokenRef`, revoked with
  the token itself as bearer;
- a superseded token of the same server and the same owner, revoked with the
  stored login, and the delete carries the token's `uid` as a precondition;
- the login token itself, last, with itself;
- an unscoped v3 token - a cache token with no cluster, cached by the legacy
  `rancher token` command - and a v3 login token, through Rancher's logout
  endpoint with the token itself as bearer; when logout does not answer 200
  or 204 a `DELETE` of its `management.cattle.io` object is sent, again with
  its own bearer (a standard user's answers 403);
- a v3 superseded record that is the stored login's own token (the record a
  logout leaves when its login delete failed), revoked the same way with that
  login once the run deletes the login, and `notDeleted` until then.

The CLI cannot delete a cluster-scoped v3 token (Rancher refuses it on every
request that names no cluster) or a superseded v3 record whose bearer it does
not store (a standard user cannot delete a v3 token with another token's
bearer). Both are reported with reason `v3`.

A delete of an ext token with another token's bearer (a superseded record, or
a cache record whose own bearer the server refused, deleted with the stored
login) carries the token's `uid` as a precondition, in a body of
`{"kind":"DeleteOptions","apiVersion":"v1","preconditions":{"uid":"<uid>"},"propagationPolicy":"Background"}`
with `Content-Type: application/json`. The server refuses the delete when the name
now belongs to another token. A delete with the token's own bearer has no body.
No token is deleted with another token's bearer when its `uid` is not
recorded (a record an earlier version wrote, and every v3 token). The CLI reads
an ext record with no `uid` by name instead: a 404 removes the record, and any
other response keeps it with reason `noUid`. After the server refuses a delete
that carries a `uid` with a status other than 2xx or 404, the CLI reads the
token by name: a 404 or a token with a different `uid` removes the record as
revoked, the same `uid` keeps it with reason `failed`, and a read that fails
keeps it with reason `uidUnconfirmed`. A delete that got no status is not read.

These commands revoke only tokens the CLI created and recorded. The tokens in
a kubeconfig from `rancher create kubeconfig` are not in `rancher auth
list-tokens` and `rancher auth logout --all` leaves them. They stay valid
until they expire or the kubeconfig is deleted with `rancher delete kubeconfig
<name> --apply --yes`, which deletes its tokens; `rancher get kubeconfigs`
lists the kubeconfigs.

Every revoke runs after the local delete, outside the config lock, one at a
time, under one 10 s budget. A request goes only to a server a current
profile or kubectl login names, with its CA (or `RANCHER_CLI_CACERT` for a
profile `auth login` saved without a CA under that variable): a bearer is
never sent anywhere else.
Read-only mode set by config or the environment does not stop these revokes
(a typed `--read-only` is refused on these commands). The command exits 0
when every local delete succeeds, whatever response the server gives.
Ctrl-C or a termination signal ends the command with `INTERRUPTED` (exit
130) when it stops the local delete or leaves a token unreached. Both lists
are in the error's details. `auth delete-profile` then keeps the profile or
kubectl login; run the command again to remove it. When its login token was
deleted, the tokens recorded on it are `manual`. A signal during the wait for the first
config lock stops the command before anything changes. A signal after the
local delete, when no token is left unreached, does not stop the command:
it ends normally, and `auth delete-profile` still removes it. If
that last step fails (a `CONFLICT`, say), the error is reported as
`INTERRUPTED`, with its message and details kept. A process killed after
the local delete loses the report of the tokens it had neither revoked nor
recorded; none of them were revoked.

A login token delete that fails is the command's failure (a non-zero exit;
`INTERRUPTED` for a signal), with both lists in the error's details, and
the deletes of the other targets' login tokens stop there. When the store
the CLI reads no longer holds the token after the failure (the keychain
item was deleted, then removing its identity record or deleting another
backend's copy failed), the login still counts as deleted: it is revoked
and reported by its outcome, the profile or kubectl login stays logged out, and `deletedFrom`
names the backends it was deleted from. `auth logout` does not list the
target in `loggedOut`. A copy the failed step left (a plaintext token in an
unreadable `credentials.yaml`, say) stays; the error names the step, and a
rerun deletes the copy once that step can succeed.

The data of each command gains two lists, `[]` when empty, never null:

- `revoked`: `{ref, source, server}` for each token the server confirmed
  deleted (200 or 204, or 404 to another token of the same owner, or a read by
  name that shows the name has no token or a token with a different `uid`).
  `source` is `cache`, `superseded` or `login`. `ref` is `{kind, name, uid}`;
  `uid` is the `metadata.uid` of an ext token and is omitted for a v3 token
  and for a record an earlier version wrote.
- `notRevoked`: `{ref?, source, server, entry?, reason, code?, error?,
  certificate?, retry, recovery?, afterRecovery?, loginAs?}` for each token that may still be
  live. `entry` is the profile or kubectl login the token is recorded on, `error` the response or
  transport error behind `failed` or `unknown`, `recovery` a command sequence; for a v3
  token it is the administrator's delete alone. When a value in the sequence
  or the delete cannot be printed so that every supported shell reads it as
  written, `recovery` has only the command that lists the tokens (`rancher get
  tokens`, or `rancher get management-tokens` for a v3 token), to run against
  `server`, and `loginAs` is omitted. `afterRecovery` is the sentence after the
  last command of `recovery` for an ext token: when to run the delete that
  `recovery` only previews, and the logout of the profile that the first command
  of `recovery` creates. It is
  omitted for a v3 token, for a token whose server cannot be used and when
  `recovery` is omitted; when `recovery` has only the command that lists the
  tokens, it says to compare the token's `metadata.uid` with the recorded one
  before any delete. `loginAs` is the user the
  first command of `recovery` logs in as, the token's owner; it is omitted
  when the recovery needs no login or the token's owner is unknown. `loginAs`
  holds the owner's id exactly as recorded; a text that names the id writes any
  control character, invisible format character (bidi overrides and isolates
  among them) or line or paragraph separator in it as an escape, in a double-quoted
  string. `code` is `TLS_TRUST` when the delete failed because the server's
  certificate failed verification (it is absent for any other failure),
  `error` then says how to fix the certificate problem for what revokes the
  token, and `certificate`
  holds the certificate's facts: `kind`, `fingerprint`, `subject`, `issuer`,
  `notBefore`, `notAfter`. When the config directory's path cannot be printed
  so that every supported shell reads it as written, no command names it: each
  `recovery` item of `auth
  delete-profile` has the sentence that says so,
  and each `recovery` item of the details of a failed `auth logout` or `auth
  delete-token` is an empty string, so the list keeps its length, and
  `afterRecovery` is omitted. In the result of `auth delete-profile`,
  `afterRecovery` has the sentence without its last clause, the one with the
  logout command, followed by the sentence that says so.

The text output lists one line per token under `tokens on <server>:`, for
example `revoked ext/abc (cluster token, c-1)` or `not revoked ext/def
(unconfirmed; recorded on prod: the next login of prod as u-1 revokes it)`.
A token with reason `unknown` has `revoke result unknown` in place of `not
revoked`, and its parenthesis starts with the error, for example `revoke
result unknown ext/ghi (502 Bad Gateway; recorded on prod: the next login of
prod as u-1 revokes it)`.
A token whose `code` is `TLS_TRUST` is followed by the message and the
certificate's lines, indented under its line. A user id that holds a control
character, an invisible format character (bidi overrides and isolates among
them) or a line or paragraph separator is written, in these lines and in the
warnings that name the next login, as a double-quoted string with each of
them as an escape; no character is removed.

| `reason` | Meaning |
|---|---|
| `failed` | any other response, or a delete that was not sent, except after a logout with an unknown result (`error` has it) |
| `unknown` | the result of the delete is unknown: it was sent and got no response, or got a 502, a 504, or a 500 or 503 with a body that is not a Kubernetes Status; or it was not sent after a logout with an unknown result (the logout was sent and got no response, or got one of those responses). The server may have deleted the token (`error` has it) |
| `unconfirmed` | 401 or 404 to the token's own bearer; for a v3 token, 401 from logout (the token is deleted, expired or disabled), 404 to the delete, or 401 to the delete after a logout with an unknown result |
| `forbidden` | 403 to an ext token's own bearer; the record is removed |
| `budget` | the 10 s budget ran out before this token |
| `cancelled` | a Ctrl-C or termination signal |
| `noBearer` | no readable bearer matches the token's `ref` |
| `noUid` | an ext token whose `uid` was not recorded: the CLI never deletes it with another token's bearer, and the read by name did not show that the server has no token of that name; no delete is sent |
| `uidUnconfirmed` | the server refused the delete that carries the token's `uid`, and the read of the token by name failed |
| `v3` | a cluster-scoped v3 token, or a v3 record without its bearer: the CLI cannot delete it; an administrator can run `rancher delete management-token <name> --apply --yes --allow-deprecated`, or it expires |
| `unproven` | no `tokenRef`: nothing proves the CLI created it; find it with `rancher get tokens` |
| `noEntry` | no profile or kubectl login is at the token's server; nothing is sent |
| `otherServer` | a token of a server the profile or kubectl login no longer names |
| `notDeleted` | its local copy was not deleted and it stays in use; run the command again |
| `otherOwner`, `unknownOwner` | the token's owner is not the user of the profile or kubectl login, or is not known |
| `noCliBearer` | a superseded record under a pasted login |
| `userSupplied` | the pasted login token itself; not the CLI's to revoke |

`retry` says what revokes the token later:

| `retry` | Meaning |
|---|---|
| `nextLogin` | the next login the CLI creates for the profile or kubectl login in `entry` revokes it: for a profile, `rancher auth login <name>` without a pasted token; for a kubectl login, the exec plugin's sign-in. Given only when the token's owner equals the `tokenUserId` of that profile or kubectl login (both known) and the token's server is the current server of that profile or kubectl login; never for a v3 token and never for an ext token with no recorded `uid`. A token with reason `uidUnconfirmed` has it: the next login sends the delete again |
| `manual` | run `recovery`, or the reason's remedy; for a v3 token, an administrator's delete; for an ext token with no recorded `uid` (reason `noUid`), logging in again does not delete it |
| `none` | a pasted token |

A command warns once per `manual` token, and once per profile or kubectl
login for its `nextLogin` tokens.

`rancher auth logout <name>` deletes only the cache records its login made:
records naming that profile or kubectl login, and records that list only
removed ones. A record another profile or kubectl login still reads stays,
and so does a record bound to none of them: the cluster tokens kubectl got by
signing in on its own, which belong to no profile or kubectl login.
`auth logout --all` and `auth delete-token` delete such a record and revoke its
token with its own bearer, through a profile or kubectl login that records
its owner when it is a record of a user's `--user-id` calls, else through
one at the token's server: the one with a CA fingerprint, else one with a CA,
else one with no saved CA whose last `auth login` connected with `RANCHER_CLI_CACERT`, else the first by name; with no profile or kubectl
login at the server nothing is sent and the token is reported as
`noEntry`. The
result of `auth logout <name>` lists the keys of the unexpired records it left
in `leftCache`, in the form `auth delete-token` accepts, and says what deletes
them: the whole `rancher auth delete-token '<key>'` for one, the count with
`rancher auth list-tokens` and `rancher auth delete-token <name>` for several.
`leftCache` is empty under `--all`. It clears the `tokenRef` of the profile or kubectl login and stamps
`loggedOutAt` on every target. When a logout fails, the error's details carry
both lists. `auth delete-profile` lists the records it left in `leftCache` the
same way, in its result and in the details of an error that stops it.

`rancher auth delete-token` takes the config lock and refuses an unparseable
`config.yaml` before it deletes anything. `data.deleted` lists the deleted
cache keys, with `--all` too. `data.kept` lists records the exec plugin
rewrote meanwhile; they stay, with a warning. `--all` prints `deleted N
cached credentials`. Under `--all` a cache file that cannot be read is
removed, and its tokens can be neither revoked nor recorded.

`rancher auth delete-profile` removes the profile or kubectl login after the
revokes only while it still has `loggedOutAt` set. A login in between makes it
refuse with `CONFLICT` and keep it. `revoked` and `notRevoked` report
each token; one left on the removed profile or kubectl login is `manual`, with
its `recovery`.

`rancher auth list-tokens` has a `TOKEN` column: the kind and name from the
record's `tokenRef`, or `-`. In JSON a record adds `tokenRef` (`{kind, name, uid}`,
`uid` omitted for a v3 token and for a record an earlier version wrote),
`tokenUserId` and `tokenAuthConfig` when present. The exec plugin records them
only for a token it created in the same call, never for the stored login it
hands out as is on a Rancher without `ext.cattle.io` tokens. A token name or
user id that is longer than 256 bytes or has a character that cannot be shown is
not written to the record, as `tokenRef` or `tokenUserId`. The record still
stores the whole bearer, which has the token name in it (`ext/<name>:<secret>`
for an ext token, `<name>:<secret>` for a v3 token). A record with no `tokenRef`
is deleted without revoking its token; the token keeps working until it expires
or is deleted.

An `auth login`, the exec plugin's own sign-in or a config change can leave a
cached kubectl credential that the exec plugin no longer serves to any kubectl
call in this config directory. Its token may still work. The next kubectl call that meets such a record moves
it to `tokens-not-in-use.yaml` in the config directory (0600, guarded by the
same lock as `token-cache.yaml`) under a `kept-token:` key, and prints on
stderr: `the cached kubectl credential <name> for <server> (cluster
<cluster>) is not in use (<message>); its token <kind/name> may still work;
revoke it with: rancher auth delete-token '<key>'`. A record another config
directory wrote (a copied or moved directory) is removed instead, with a
notice that gives that directory and the commands that revoke its token
with that directory or, when it no longer exists, the commands that read an ext
token by name and preview its delete on the server. A record with no
`tokenRef`, or that has expired, is removed. A record whose
directory is this directory under another path (a symlink, a Windows directory link (NTFS junction), a
drive letter of another case) is still served. Each kubectl call then looks that
directory up on disk (`stat`). When the directory is on a network share or
automount that does not respond, the call waits until the share fails.

`rancher auth list-tokens` lists both files, one item per token. Every JSON
item has `inUse`. It is false for a record in `tokens-not-in-use.yaml` (under a
`kept-token:` key) and for a record in `token-cache.yaml` that the exec plugin
would not serve with the current config; the command decides this the way the
plugin does and moves nothing. It is true for every other record, and for every
record of `token-cache.yaml` while the CLI cannot tell, for example because
config.yaml changed while it was read. An item not in use adds `reason` and
`message`, and the table's `STATE` column says `not in use` (it is empty for a
record in use). `reason` is one of
`login` (an `auth login`, the exec plugin's own sign-in or an `auth logout`
changed a profile or kubectl login it is bound to), `tokenReuse` (the token-reuse setting changed),
`authConfigRecorded` (a profile or kubectl login it lists recorded an auth
config since it was cached), `otherVersion` (another version of the CLI wrote it),
`configChanged` (the profiles and kubectl logins changed in another way),
`otherDirectory` (another config directory wrote it), `entryURLUnusable`
(it names a profile or kubectl login whose URL cannot be used) or
`refusedByServer` (the server refused it when the exec plugin checked it).
`rancher auth delete-token '<key>'`, `auth logout`, `auth delete-profile`
and `auth logout --all` read both files and revoke such a token; a file that
cannot be read is named in their warning. When `tokens-not-in-use.yaml`
cannot be read, `auth list-tokens` lists the records of `token-cache.yaml`
with a warning that names the file and `rancher auth delete-token --all`,
which removes that file and every cached credential. The warning says the
tokens of the unreadable file are not revoked.

A superseded record carries `server`, the canonical URL of the server the
token lives on. `rancher config status` shows it, gives a record whose server
the profile or kubectl login no longer names the state `otherServer`, and
prints its recovery against that server. A superseded ext record with no recorded
`uid` has the state `noUid` there, checked after `otherServer` and before the
owner states; `ref.uid` is in its JSON when recorded. The retirement pass, at the next
`rancher auth login` or the exec plugin's sign-in, skips records of another server, leaves v3 records
unattempted (the CLI cannot delete them without their bearer), drops records
whose `expiresAt` passed more than an hour ago, and attempts nothing under a
pasted login. It reads a record with no recorded `uid` by name and never deletes
it: a 404 removes the record, and any other response keeps it with one warning and
no `lastAttempt`.

## Auth configs (`--auth-provider`)

A Rancher server can have several auth configs of one provider type (Rancher
v2.16 and later: two OpenLDAP configs, or two Azure AD configs). `--auth-provider`
on `auth login`, `auth get-token` and the legacy `token` names one auth config.
The name is the auth config's Kubernetes name, the `id` the server's provider
list (`/v1-public/authproviders`) shows, not the name the Rancher UI shows. The
menu, the candidates of an error and shell completion all list these names.

The value is matched in this order:

1. An auth config whose name is the value. If that auth config's type is one
   this CLI cannot sign in with, the call fails with `CAPABILITY_UNSUPPORTED`
   (exit 11), names the auth config and its type and the types it cannot use,
   and offers the auth configs it can sign in with; it does not go on to the
   next step. The remedy is the login that takes an API token piped to it
   (`auth login <name> --url <url> --token-stdin`), for a token created in the
   Rancher UI. The hint is that login when it runs as written. Otherwise the
   hint is empty: the call has no profile or kubectl login name, an inline
   CA, or (for `auth login`) a profile that changed since it was saved; the
   message then has the command, or says to check the profile.
2. Otherwise every auth config whose provider type (`openLdapProvider`) or
   provider name (`openldap`) is the value. One match is used. With several, a
   terminal gets a menu of only those; with no terminal the call fails with
   `AMBIGUOUS_SELECTION` and an error that lists their names, each valid as
   given to `--auth-provider`. Through the exec plugin, its remedies name
   `--auth-provider` with the auth configs that sign in in a browser (SAML and
   OAuth), only when stderr is a terminal (the terminal window of Git Bash
   counts); when none does, when neither stdin nor stderr is a terminal, or
   under `--no-input`, the refusal is `AUTH`.
3. When no auth config this CLI can sign in with matched, an auth config of a
   type this CLI cannot sign in with whose provider type or provider name is
   the value fails the way an auth config named by the value does (the first in
   the server's order when several match), also when the server has no auth
   config this CLI can sign in with. A call with `--user-id` matches by name
   only (the first and last items).
4. No match is `NOT_FOUND`, with the auth configs this CLI can sign in with as
   candidates.

Every password and OAuth sign-in sends the chosen auth config's name as
`configName` in the login request, which Rancher v2.16 needs for LDAP, Active
Directory and Azure AD. When the chosen type has several auth configs, the
sign-in first says which one it signs in through, before the first prompt. An
entry of the provider list with no `id` is named by its provider name and sends
no `configName`.

A SAML sign-in goes through the Rancher sign-in page in the browser, which
makes its own choice among the SAML auth configs. The CLI cannot pass the
chosen one to it; when several SAML auth configs are enabled, the CLI says
which one to select, in the words the page shows. The CLI prints the link
to the page, then opens it in the browser. When the browser cannot be started,
the call says so with the reason and the sign-in goes on: the link is printed
already and can be opened by hand.

A SAML or OAuth sign-in is refused as `AUTH`, before any request that starts
it, when nobody can see its link: neither stdin nor stderr is a terminal, or
`--no-input` is set. On Windows the terminal window of Git Bash (or another
Cygwin or MSYS shell) counts as a terminal here, although it can give a program
a pipe in place of a console; it counts for a sign-in link only, never for a
prompt. A terminal on stderr is enough: kubectl gives the exec plugin no stdin
when its own is not a terminal (`cat x.yaml | kubectl apply -f -`). A CI job
that runs in a pseudo-terminal still waits for a person, and a command with
stderr redirected shows no link. A graphical client that runs kubectl with no
terminal gets this refusal too, although the browser could open the page. Sign
in once in a terminal, or pipe an API token (`rancher auth login <name>
--token-stdin`). The OAuth device-code flow opens the page with the code filled
in (the `verification_uri_complete` that the identity provider sends) only when
both addresses are https and have the same host and port, and that one has no
user part.

Without `--user-id` the flag chooses the auth config of a new sign-in only. A
cached exec credential, a stored login and a kubectl login (token
reuse on) are served whatever `--auth-provider` says.

With `--user-id` the flag also decides which tokens the call may use (see [The
user a kubeconfig names](#the-user-a-kubeconfig-names---user-id)). The value
must be an auth config's exact name, a Kubernetes object name such as
`corp-ldap`: a provider type such as `openLdapProvider` is `VALIDATION`, and a
provider name such as `openldap` that no auth config is named by fails at the
sign-in with `NOT_FOUND`, before any prompt, with the auth configs this CLI can
sign in with as candidates. The
token every call hands kubectl was made through that auth config, as the
principal Rancher reported when it created the token says (its name begins with
the auth config, `<auth config>_user://<id>`, or is `local://<id>`).

A stored login records the auth config of the token its login created
(`tokenAuthConfig` in `config status` and `config set-token-reuse off`,
`authConfig` in `auth status`). A pasted token, a v3 API key included, records
none; the first token the plugin creates from such a login for a call that
names an auth config records the auth config Rancher reports, whichever it is.
A login whose token was made through another auth config than the one its
profile records is refused (see [Profiles](#profiles)), and so is a login as
another user: `this login is for Rancher user u-abc12, but profile 'prod'
records Rancher user u-xyz34 and a login cannot change a profile's user;
nothing was stored`. A logout keeps the user and auth config the profile
records.

## kubectl integration

`rancher auth get-token` is a `client.authentication.k8s.io/v1beta1`
[exec-credential plugin](https://kubernetes.io/docs/reference/config-api/client-authentication.v1beta1/). Rancher-generated kubeconfigs invoke it to create
short-lived Kubernetes credentials; you don't run it directly. Older
kubeconfigs generated by the legacy Rancher CLI (which call `rancher token`
instead) also work after a binary swap - the compatibility shim delegates to
the same machinery. Flags: `--server` (required: the plugin never takes the
server from a profile or kubectl login; `RANCHER_CLI_URL` stands in when the flag is
omitted, and with neither the call fails with `VALIDATION`),
`--cluster` (required unless `--user-id` is given), `--name` (cache slot, keyed per name+server+cluster; omitted = no
caching, unless `--user-id` is given), `--user-id` (the Rancher user every token must belong to; see below), `--cacert`,
`--auth-provider` (an auth config name, see [Auth configs](#auth-configs---auth-provider); with `--user-id` the exact name, and only tokens made through it are used), `--auth-flow`. The CA is the first of `--cacert`,
`RANCHER_CLI_CACERT` and the saved CA of the profile or kubectl login the
call identifies; with none identified, the CA of the profiles at the URL (they
share one), else the saved CA of the first kubectl login for the URL by sorted
name. A server taken from `RANCHER_CLI_URL` takes its CA like a
typed `--server`. The plugin ignores the default profile
in every part of this section. It supports SAML,
OAuth (device-code / auth-code), and basic auth flows. SAML and OAuth need a
terminal on stdin or stderr to show the link (the terminal window of Git Bash
counts). Long-poll flows can be canceled with Ctrl-C. List cached credentials
with `rancher auth list-tokens`.
Clear them with `rancher auth delete-token [<name>]`. That deletes the
cache records, then revokes the cluster tokens the plugin created and
recorded in them (see [Revoking the CLI's tokens](#revoking-the-clis-tokens));
a token it could not revoke stays valid on the server until it expires, and
`rancher get tokens` lists it. The plugin's interactive sign-in (with
`--cluster` or `--user-id`, token reuse off) creates the cluster token itself:
Rancher creates a token for the sign-in, the plugin creates an ext cluster token
with it (with no cluster for a call with `--user-id` and none), and deletes the
sign-in's token. The cluster token belongs to the user who signed
in, who can delete it. On a server without `ext.cattle.io` tokens the cluster
token is a cluster-scoped v3 token the CLI cannot delete; an administrator can
run `rancher delete management-token <name> --apply --yes --allow-deprecated`
to delete it before it expires. When the sign-in's own token cannot be deleted (a provider set
to forced single logout), the call still succeeds and a warning says who can
delete it; the exec plugin's sign-in, when it creates a kubectl login, warns
the same way for the token it could not delete. On a cache miss the plugin tries to
create a token from a stored `auth login` credential only when the exec block
names it: with `--name` for the profile that has it, or with `--user-id`
for the user whose login it is (see below). A call that names neither never
reads a stored `auth login` credential. When the credential lives in the OS
keychain, reading it can trigger a keychain-unlock prompt - CI and other
non-interactive runs should run `rancher kubeconfig` from a directory that
declares the file store (log in with `--credential-store file`), whose exec
block then reads that store whatever kubectl's environment sets, or keep a warm
`--name` cache.

kubectl runs the plugin for each request until a run returns a credential, and
does not cache a failed run, so it runs the plugin again for the next request.
An error of the plugin, for example the refusal to sign in with no terminal,
therefore prints once per request: several times on
a first call with no discovery cache, and once more under a kubectl wrapper
that asks the server's version before it runs kubectl (Rancher Desktop's
kuberlr does). kubectl then exits 1 and names the plugin's exit code.

About once every two minutes while a cached token is used, the plugin asks the
server whether the token still works: one SelfSubjectReview, sent with that
token to the endpoint kubectl uses, which is the Rancher proxy or, when the
kubeconfig has one, an Authorized Cluster Endpoint. A check at the
Rancher proxy goes only over a connection that verifies the server, whatever
`--skip-verify` says. A check at an Authorized Cluster Endpoint uses the TLS
settings of the kubeconfig's cluster entry. A call within two minutes of the last
check sends nothing and writes nothing. Parallel calls send one check between
them, and the others do not wait for it. In a config directory the CLI cannot write
(a read-only mount) the plugin sends no check and reads config.yaml and the CA
on every call until the token expires. A token the server refuses (HTTP 401, or
at the Rancher proxy Rancher's 404 for a missing cluster) is not handed to
kubectl again unless a later check accepts it. The plugin
prints `the server refused the cached token for '<name>' (<response>); requesting
a new one` and gets a new token as a call with no cached token does: from the
stored login, by a sign-in when there is a terminal, or with the error and
remedies of that case. One call at a time requests the new token for a cache
key; a parallel call fails with `another kubectl run is requesting a new token
for '<name>'; run the command again`. The new token is checked before it is
cached. When the server refuses it too, the plugin records it as refused, does
not hand it to kubectl, and fails with `the server refused the cached token for
'<name>' (<response>) at <time>; to remove it, run: rancher auth delete-token
'<key>'`. When the response is the 404 for a missing cluster, the error first says
to check that the cluster exists and that you can access it, and then `to remove
the cached token, run:` with the same command. It requests no other token for
that key. About once every two minutes a call
checks the kept token again, and a check that the server accepts clears the
refusal. The token
that was refused first is in `tokens-not-in-use.yaml` with the reason
`refusedByServer`, or deleted when nothing proves the CLI created it. When the
new token is the stored login credential itself and the server refuses it, the
call fails with an error that says what to do next, and no record of that token
is kept.

The plugin opens the directory the `exec` block records (`RANCHER_CLI_CONFIG_DIR`
in its `env`), and every command that reads a config directory it prints as a
remedy - in an error, a warning or a notice, its own and the shared ones it
relays - names that directory with `--config`, the default included, to run
from a shell that names another. Two cases name none: a command that reads no
directory, such as `rancher schema`, and a call with `--user-id` and no
`--name`, whose kubeconfig is a file Rancher wrote and has no `env`.
`rancher kubeconfig` and the legacy `rancher token` shim also name that
directory with `--config` in every remedy, the default included.

A stored `auth login` credential answers the plugin only when the exec block
names it. `--name` picks the profile or kubectl login whose credential is
used: the one with exactly that name, else the one named `<profile>` when
`--name` is `<profile>-<cluster>` with the call's own `--cluster` (the form
`rancher kubeconfig` writes). Only its credential is used - another profile
or kubectl login for the same URL never stands in. With token reuse on, when
it has no credential, the kubectl login (`exec-login-*`) for the server that
records the user it records is the one fallback; a profile or kubectl login
that records no user has none, unless the call has `--user-id`, and then
only that user's kubectl login. Several that answer are refused
(`AMBIGUOUS_SELECTION`). A `--name` whose profile or kubectl login has no
credential, and no kubectl login answers, signs in: a sign-in as a user
other than the one it records is refused (`AUTH`) with its tokens revoked,
and one under a profile or kubectl login that records no user and with no
`--user-id` keeps only the cluster token, never a kubectl login. A `--name`
that names a profile or kubectl login whose URL is another server is an
error (`CONFLICT`).

A call that names no profile or kubectl login and no user - no `--name`, or
a `--name` that picks none, and no `--user-id` - never reads a stored `auth
login` credential, whatever the default profile is and however many profiles
have one: a profile change never moves kubectl. With token reuse on and
exactly one kubectl login for the server, that kubectl login answers,
whatever its user. With token reuse on and none, the call signs in and saves
a kubectl login. With
several, or with token reuse off, it signs in and keeps only the cluster token.
A hand-written exec block with neither `--name` nor `--user-id`, at a server
with several kubectl logins and a terminal, therefore signs in at every
kubectl call
(a call with no `--name` is never cached; for a `--name` that picks no
profile or kubectl login the token is cached until a login or logout changes
the kubectl logins the call read). The legacy `rancher token` shim picks no
profile or kubectl login by name and is
answered the same way; its token is cached in the slot of its `--user`. To use a stored login, add `--name <profile>-<cluster>`
or `--user-id` to the exec block, or regenerate the kubeconfig with `rancher
--profile <name> kubeconfig --cluster <id>`. A kubeconfig that Rancher wrote
in its legacy form (`rancher token`, with no `--name` and no `--user-id`)
signs in by itself, once per cluster at each expiry, or uses the one
kubectl login; an unattended job that relied on a login piped to `auth login
--token-stdin` needs `rancher kubeconfig`.

A cached kubectl credential is served only while that choice would still be
made the same way. None is served once `--name` picks another profile or
kubectl login, or one at another server, nor while the call would be
refused. One made from the login of the profile or kubectl login that
`--name` picked is a miss after its next login, logout, removal or URL
change. One made any
other way - through the kubectl login, by an interactive sign-in, or for a
`--name` that picks none - is also a miss after a login, logout, removal or
URL change of any kubectl login the choice reads, or a new one it would
read. A change of the default profile moves no record: `rancher auth
set-default-profile` leaves every cached credential served. Each one
whose choice depends on token reuse is a miss after `rancher config
set-token-reuse` changes it. A miss makes one fresh token for the cluster,
which is then cached. A sign-in for a `--name` that picks a kubectl login
with no login is stored in that kubectl login, so its record is that kubectl
login's own: a miss after its next login, logout, removal or URL
change, or a change of token reuse. A cached credential written by an earlier
version, one that depends on the default profile or on a profile's login,
is a miss: it is deleted without a revoke and fetched again once.

### The user a kubeconfig names (`--user-id`)

Rancher writes the legacy form (`rancher token --server <url> --user <cluster>`,
no `--name` and no `--user-id`) into the kubeconfigs it generates by default;
from v2.16, with `kubeconfig-exec-get-token` on, it writes `rancher auth
get-token` with `--user-id <id>`, `--server`, `--cluster` for a cluster and no
`--name`. `rancher kubeconfig` writes `--user-id` after `--name` with the user
the profile records (the Rancher user id that creating the token reported,
or that `auth login`'s check of a pasted token reported). It refuses
(`VALIDATION`) a profile that
records no user, naming the login that records one, and a profile whose user
`--user-id` does not accept. A kubeconfig written for a run with no profile
(only `RANCHER_CLI_URL` and `RANCHER_CLI_TOKEN`, or a `RANCHER_CLI_URL` other
than the server of the profile the run would use) names the user the server reports for the token,
read the way `auth status` reads its identity, before anything is written. A
failed read refuses the run with the read's code and writes nothing, and a user
`--user-id` does not accept is refused (`VALIDATION`). The read is a create of
`selfusers.ext.cattle.io`, which Rancher's built-in global roles `user` and
`user-base` allow: a token whose user has no such permission (a custom global
role without it, for example) is refused with `RBAC` (exit `6`), and the
message names the two ways to a kubeconfig: a token of a user who can read
itself, or, with `RANCHER_CLI_URL` and `RANCHER_CLI_TOKEN` unset (a run with
`--profile` is refused while `RANCHER_CLI_TOKEN` is set), `rancher auth login
<new-name> --url <url>`, then `rancher --profile <new-name> kubeconfig` from
that profile. With `--user-id`, the
plugin hands kubectl only tokens Rancher reports as that user's. Rancher's exec
blocks of that form also carry `--auth-provider <auth config>` beside it, and
`rancher kubeconfig` writes that after `--user-id` when the profile records an
auth config, or, for a run with no profile, when the stored login the exec
plugin will use records that user and an auth config (and no notice when it
records none); with it, the
plugin hands kubectl only tokens Rancher reports as made through that auth
config. The rules below apply to a call with an auth
config as noted:

- which stored login the exec plugin uses: with a `--name` that identifies a
  profile or kubectl login, that one; with none, or a name that identifies
  none, the profiles and kubectl logins for the server that record that
  user, profiles before kubectl logins (read only with token reuse on), then
  by name; the default profile is no part of the order (to choose another
  profile or kubectl login, add `--name <profile>-<cluster>` to the exec
  block). The first with a login is used and the rest are not read; a failed
  read of one before it is the error. A profile or kubectl login that records
  no owner or another user is never chosen. With an auth config, the ones
  that record it come first, then the ones that record none, and one that
  records another is never chosen. When the profile or kubectl login the
  `--name` identifies has no login, the
  fallback is the kubectl login that records that user (with an auth
  config: the ones that record it, else the ones that record none), and
  several of them are refused (`AMBIGUOUS_SELECTION`). With no login on it
  and no kubectl login of its user, the call signs in, and the sign-in
  must be as the user it records or the call's `--user-id`: another
  user is refused (`AUTH`), the tokens created revoked and nothing cached;
- the profile or kubectl login the `--name` identifies, when its login
  records another owner, is refused before any request (`AUTH`), naming a
  login of that profile with `--token-stdin`, or, for a kubectl login, its
  removal, after
  which the next call signs in as the call's user in a terminal, or uses a
  login piped to `auth login <new-name> --url <url> --token-stdin`. With a cluster
  the error also names regenerating the kubeconfig from a profile that has
  the user's login;
- the profile or kubectl login the `--name` identifies, when it has a
  login that records another auth config, is refused before any request
  (`AUTH`), naming a sign-in through
  the call's auth config with `auth login <new-name> --auth-provider <auth
  config>` and a token piped to `auth login <new-name> --token-stdin` that was
  made through it; for a kubectl login, which has a login or last had one
  through another auth config, the removal as above. The owner is checked
  first, and a profile or kubectl login that records none or the call's goes
  on to the create;
- a token created from a stored login whose create response names another
  owner, or none, is revoked and nothing is cached (`AUTH`, or `GENERIC`
  for no owner); one whose response names another auth config, or none, is
  revoked the same way (`AUTH`). A response that names another auth config is
  recorded on a profile or kubectl login that recorded none, so a later call
  that names none goes on to the next one and a `--name` that identifies it
  is refused as above. The write that records an auth config is skipped,
  with the token still served, when the config lock is busy or
  `RANCHER_CLI_CONFIG_NO_LOCK` is set, when the cache binding id of that
  profile or kubectl login changed or its cache writes were paused when the
  call loaded, and when it records an auth config already or records no
  owner; a later call tries again, and a failed write
  is no error;
- on a Rancher without `ext.cattle.io` tokens the call is refused
  (`CAPABILITY_UNSUPPORTED`): no response names whose login it would hand
  over;
- an interactive sign-in creates the cluster token itself, with the sign-in's
  login token as bearer, and deletes the login token. The create response names
  the owner, and with an auth config the auth config: another user revokes the
  token (`AUTH`), and so does another auth config (a browser sign-in chooses its
  own on Rancher's sign-in page) or none (`AUTH`). Only a response that names no
  owner makes one `SelfSubjectReview` through `/k8s/clusters/<cluster>`
  (`/k8s/clusters/local` without a cluster), whose `status.userInfo.username`
  names it; a failed request revokes the token with the request's error. With
  an auth config the sign-in accepts only an enabled auth config of exactly
  that name;
- the exec plugin's sign-in, when it creates a kubectl login, names that
  kubectl login for the server, the user and the auth config, `exec-login-<host>-<user
  id>-<auth config>` (with the port appended to the host when the URL names
  one; a call without an auth config has `-<user id>` alone), records both, and
  stores nothing unless one of its creates names the user and the auth config
  and neither names another. A kubectl login under that name that records
  another user or auth config is not written over: the call signs in
  instead. A name longer than the credential store accepts, 454 characters,
  is refused (`VALIDATION`) with a sign-in through the auth config as a
  login of a profile with a shorter name, or a piped token, as the remedy.

Without `--cluster`, `--user-id` asks for a token for Rancher itself, with no
cluster: the sign-in creates it as it creates a cluster token, from a create
with no cluster, and it is checked as any other and cached in a slot of its own.
A sign-in in a terminal is kept as for a call with a cluster: as a kubectl
login with token reuse on, else the token until it expires. `--cluster` is
required without `--user-id`.

Without a terminal, the plugin's error prints what failed on its first line and
each remedy on a line of its own; with `-o json` the message is the same text on
one line, with its lines joined by `; `. The first remedy is what to
do in kubectl or the kubeconfig: run kubectl once in a terminal and sign in, as
that user when the call names one.
The sign-in is kept as a kubectl login with token reuse on, and lasts
until the cached token expires when token reuse is off. For an exec block with
neither `--name` nor `--user-id` the first remedy is to add one of them to the
exec block, since a sign-in in a terminal would not be kept. The ways that need
no terminal follow:

- a token of that user, made through the call's auth config when it names one,
  piped to `auth login`;
- for an exec block whose `--name` stands for a kubectl login, which `auth
  login` refuses, the login of a new profile and the kubeconfig written again
  from it;
- when the config directory has a profile at the call's server, the kubeconfig
  written again from a profile that has a login: the command names the profile
  when there is one, and has the placeholder `<name>` after a line that lists
  the profiles at that server when there are several. When the one profile has a
  name that cannot be written in a command, a line says that a command is left
  out instead.

Every error of `auth get-token` and `token` follows one rule. A refusal
that a change in kubectl or the kubeconfig answers says that first and may name
a `rancher` command after it. A refusal that no such change answers - an auth
config the CLI cannot sign in with, a credential store that cannot hold the
login, an unfinished store change, a credential replaced by another process, a
profile or kubectl login named by `--name` at another server (its message says to correct `--name`
or `--server`) - says what it is. A refusal reachable only after `auth login`
stored a login may name `rancher` commands first. The plugin never names `rancher create
kubeconfig`: it cannot tell which profile of the directory holds a working
login. For a kubeconfig that carries no token, a person with a working profile
at that server can run `rancher --profile <name> create kubeconfig`. A call with
`--user-id` and no `--name` names no `--config` in any remedy: the file is
Rancher's, and the environment that ran kubectl chose the directory; with a
`--name` every remedy does.

With token reuse on, a call without `--user-id` that reaches the server's
kubectl logins and finds more than one signs in and keeps only the
cluster token, before any is read and whichever holds a login: one per user
can exist. With no terminal it fails with the refusal to sign in. The legacy
`rancher token` does the same.

A cached token is kept under the user id and the name, so a call with
`--user-id` and one without it never share a slot, and a call with `--user-id`
and no `--name` is cached. Its record is valid while the profiles and
kubectl logins for the server that record the user are as they were - none
appears, goes, is logged in again, or begins or stops recording that user -
and while token reuse is as it was. Another user's profiles and kubectl
logins changing leaves it valid, and so
does a change of the default profile. `--user-id` must be a Rancher user id (a
lowercase object name such as `u-abc12`); typed empty, it is refused, as is a typed
empty `--cluster`. `--name` values and the names of profiles and kubectl
logins starting with `user-id:` are reserved, as `legacy:` ones are; `rancher
kubeconfig` refuses to write a `--name` that would start with either. A new
profile or kubectl login name cannot
hold a control character, an invisible or direction-control character (Unicode
category Cf) or a line or paragraph separator, because some text removes them
when it prints the name, and a command that names the profile or kubectl
login would then name another; a name that is not valid UTF-8 is refused
too. A profile or kubectl login already stored
with such a name keeps working. A login that records no owner (a
pasted token stored with `--no-verify`, or one made before owners were
recorded) answers a call with `--user-id` only through the `--name` that
identifies it; `rancher kubeconfig` refuses its profile and says how to log in
so it records one.

A cached token of a call with an auth config is kept under the user id, the auth
config and the name, so it never serves a call with another auth config or none.
Its record lists each of the user's profiles and kubectl logins with the
auth config it recorded, the ones that recorded none included, and is valid
while they are as they were: a profile or kubectl login that has since
recorded an auth config ends it. When the exec plugin's sign-in creates a kubectl login through
another auth config than the call's, the sign-in is refused
(`AUTH`) with nothing stored, as is one whose tokens name none.

## Token reuse for kubectl (opt-in)

By default every kubeconfig cluster logs in on its own: a cache miss for a
cluster the CLI has no stored `auth login` credential for runs an
interactive login, and the token that login creates is scoped to that
cluster. `rancher config set-token-reuse on` (config key `tokenReuse`,
default off) changes the miss path: the first miss for a server runs one
interactive login, stores the resulting unscoped login credential under a
kubectl login (`pluginLogins` in `config.yaml`) named `exec-login-<host>`
(with the port appended when the URL
names one, for a call with `--user-id` the user id after it, and with
`--auth-provider` the auth config after that; the kubectl plugin refuses to
create it for a host that holds a character of the kind above) whose
`provenance` is `execLogin`, and creates a cluster-scoped
token from that credential for every other cluster of the same server
without prompting. Credentials you created with `rancher auth login` are
never touched, read differently, or removed by the setting.

The credential this stores is unscoped: it reaches the whole management
plane, not one cluster, and it lives as long as the server allows: the
login sends no TTL, so the server applies `auth-token-default-ttl-minutes`
clamped by `auth-token-max-ttl-minutes`. When the credential store is the
plaintext file, the CLI says so before the login runs, naming the file the
credential will be written to. This setting is a client-side convenience,
not an enforcement boundary: it decides what this CLI does on a cache miss,
and nothing about what the stored token can do on the server.

`rancher config set-token-reuse off` restores the per-cluster login and
deletes nothing. Its output lists every dormant kubectl login and the
command that removes each: `rancher auth delete-profile <name>`.

`rancher config status` reports `tokensNotInUse`: the records in
`tokens-not-in-use.yaml`, where the exec plugin moves a cached kubectl
credential it no longer serves. In text it shows the count and names `rancher
auth list-tokens`, which lists them. In JSON it gives `count`; at most 100
`items` (`key`, `tokenRef`, `server`, `cluster`, `owner`, `expiry`, `reason`,
`message`), soonest expiry first, with `key` and `server` shown as `rancher
auth list-tokens` shows them; and, when `count` is larger, `more`, which names
`rancher auth list-tokens -o json`. When the file cannot be read,
`tokensNotInUse` has `unreadable: true`, no `count`, no items and a warning
that names the file. `rancher auth list-tokens` also lists the records of
`token-cache.yaml`, in use or not.

`rancher config status` lists every profile under `profiles`, and under
`pluginLogins` every kubectl login whose CLI-created tokens are still live on
a server: its provenance, the token's owner and expiry, and, for each
profile or kubectl login that has CLI-created tokens, for its current token
and for each superseded record it still names, a recovery sequence of three
commands for an ext token: it logs in to a new profile, reads the token by
name (`rancher get token <name> -o yaml`) and previews its delete (`rancher
delete token <name> --dry-run`), both with `--profile` set to that profile.
No command has `--apply`. The sentence
after the commands says when to run the delete: if the read's `metadata.uid`
is the recorded `uid` and the preview's `resourceVersion` equals the read's
`metadata.resourceVersion`, run the same delete without `--dry-run`, with the
gate flags the preview lists and `--profile` set to that profile; whether or
not you run it, log out that profile afterwards with `rancher auth logout <profile>`, because the
login created a token of its own. For a record with no recorded `uid`, or a
`uid` that cannot be printed so that every supported shell reads it as written,
the condition is that the read's `spec.description` is `cli.rancher.io login @
<host>`, with the name of this machine as the host, or starts with that text and
` [`, and, when the record has an expiry, that the read's `status.expiresAt` is
that expiry. When the name of this machine cannot be printed so that every
supported shell reads it as written, the condition on the description is only
that it starts with `cli.rancher.io login @ `. The text prints the sentence
after the commands. The json and yaml forms carry it in the string
`afterRecovery` beside `recovery`, in each record, in `currentToken` and in
each `notRevoked` item; it is omitted for a v3 token, whose recovery is the
administrator's delete, and for a record whose server cannot be used. When a
value in the sequence cannot be printed, the sequence is left out and
`afterRecovery` says to compare the token's `metadata.uid` with the recorded
one before any delete. When the config directory's path cannot be printed, the
`recovery` items are the sentence that says so, and `afterRecovery` has the
sentence without the clause with the logout command, followed by the sentence
that says so.
`rancher config status -o json` always has `profiles` and `pluginLogins`,
lists of objects in name order, each naming its profile or kubectl login under
`name`, and each an empty list when there are none. `rancher config
set-token-reuse` names each kubectl login of `dormantLogins` under `name` too.
A line before the commands says who logs in: the token's owner when the CLI
knows it, else the token's owner or an administrator.
A superseded record whose server the profile or kubectl login no longer names has the state
`otherServer`, and its sequence runs against that server.
A sequence with a value that cannot be printed so that every supported shell
reads it as written is left out whole; the text says so and gives `rancher get
tokens` to run against the record's server.
Every text rendering of the sequence ends with what it assumes:
`RANCHER_CLI_URL` and `RANCHER_CLI_TOKEN` are unset; with `RANCHER_CLI_TOKEN`
set, or `RANCHER_CLI_URL` set to another server, the steps with `--profile` are
refused. For a v3 token the
recovery is the administrator's delete alone, `rancher delete
management-token <name> --apply --yes --allow-deprecated`, and the text is
one line: `an administrator logged in to <server> can delete it; run:
<command>`, naming the record's server, else the server of the profile or kubectl login. `rancher auth
delete-profile` reports a token it could not revoke under `notRevoked`, with
the same recovery, in the invocation that removes the profile, so the last
reference to a live token is not lost with it.

Two `rancher` processes cannot log in to one server at once: the exec
plugin's sign-in holds a per-server lock across the whole interactive wait. A
concurrent kubectl blocked behind it waits up to 60 seconds and then fails
with `LOCK_TIMEOUT` (exit 8), which is retryable: the message names the
server being logged in to; retry once that login completes.

## Usage recording

`rancher telemetry` shows, turns on, turns off and deletes the usage data
stored in `<config dir>/telemetry`. Release builds send no recorded event. A
development build with the `telemetryupload` experiment sends them; see
[Experiments](#experiments).

| Command | What it does |
|---|---|
| `rancher telemetry status` | Shows whether recording is on and what decided it, the counts of recorded and dropped events, the contract version and the config directory id. It also says whether this build sends the events that later recorded runs store: a release build sends none, and a development build sends only with an upload endpoint and recording on. A release build prints `sending: none - this build sends no event; recorded events stay on this machine`; a development build with no endpoint prints `sending: none - no upload endpoint is set; recorded events stay on this machine`; `-o json` has `sendsEvents`. In a development build with `RANCHER_CLI_EXPERIMENT` set, it also lists the active experiments and the upload endpoint; with an endpoint it shows the last upload attempt, the next attempt, the events waiting and the events of the current hour, and warns about an upload lock that cannot be read. Creates nothing and works while recording is off. |
| `rancher telemetry on` | Writes `telemetry: "true"` to config.yaml. Creates the config directory when it is missing and deletes nothing. |
| `rancher telemetry off` | Writes `telemetry: "false"`, then deletes the recorded events, the server facts, the config directory id and the upload state (the upload lock and the state file in `telemetry/upload`). Creates the config directory when it is missing. |
| `rancher telemetry reset` | Deletes the recorded events, the server facts, the config directory id and the upload state (the upload lock and the state file in `telemetry/upload`), and keeps the `telemetry` key. |
| `rancher telemetry show` | Lists the recorded events, oldest hour first; the order inside one hour is not recorded; the HOUR column is the hour in UTC, the only time an event stores; `-o json` carries every stored field of each event. In a development build with the `telemetryupload` experiment, a sent event is listed until the file that holds it is deleted. |
| `rancher telemetry upload` | Sends the stored events of finished hours and of the current hour to the `telemetryupload` experiment endpoint now, without waiting for the hourly limit. Development builds only, at most 30 seconds, never from the kubectl exec plugin; see [Experiments](#experiments). |

Only `rancher telemetry upload` makes a request, to the experiment endpoint,
through a function the CLI passes it; none of them reads a credential.

The config directory id is a random id stored for this config directory,
shown by `rancher telemetry status`. The contract version is the version of
the event format. The server facts are stored details about Rancher servers:
version, edition and install id. They come from the requests described below.

Each command run records one event, when recording is on and the config
directory already exists: a run never creates the directory to record into.
The event holds:

- the command, by its registered name (`get cluster`, `auth login`), and the
  names of the flags typed on the command line, never their values;
- the outcome (`ok` or `error`), the error code when there is one, and the
  exit code;
- how long the run took, as a bucket (`lt1s`, `1to5s` or `gt5s`);
- the operating system, the architecture and the CLI version;
- the client type (`person`, `agent` or `automation`), whether it ran in CI
  and whether kubectl ran it as the exec plugin;
- the server's version, edition and install id, when they are known;
- a random id for the config directory, a random id for the process and one
  for the event, and the hour the run happened (never a finer time).

Never recorded: resource, namespace, cluster, project, user or server names,
server URLs, positional arguments, flag values, file paths, tokens and error
messages.

A run records nothing when no command was chosen: an unknown command, a
group or `rancher` alone, `--help`, `--version`, a flag the CLI cannot parse
(an unknown flag, a flag with no value or a value of the wrong type, or a
true/false flag with a value that is neither), a line the CLI refuses before
running it (words after a lone `-`, a true/false flag typed with `=` and no
value, or a true/false word after a true/false flag), and a shell completion
request. The `completion`
command and the `telemetry` commands record nothing either. A refusal after
the command is chosen, such as a missing argument or an invalid `-o` value, is
recorded as an error with the code `VALIDATION`. Recording never changes a
command's output or exit code.

While recording is on and the config directory existed, a command that got an
answer from a Rancher server may ask that server for its version and edition
(`GET /rancherversion`, with no credential). When the command also called the
root API, it may ask for the install id too, with the command's own token.
Commands that call the root API include `access`, `inspect cluster`,
`get kubernetes-versions`, `support-bundle` and `kubeconfig`, and any command
that names a cluster other than `local` with `--cluster` or a project by name
with `--project`. A command that names only the `local` cluster, such as
`get node --cluster local`, does not ask for the install id. `auth login` asks
for it with the token it stored, after it checked a pasted token or signed in
through an auth provider; never for a pasted token stored with `--no-verify`.
`auth status` asks with the token it checked, after the server answered its
connectivity check, unless the server reported another user than the
profile records. `auth get-token` and `token` ask for the install id only
when they do not serve a cached credential, with the token they signed in with
or the stored login. These requests go out after the output is written, add up
to 2 seconds, and never change the output or the exit code. A fact is asked
for again 24 hours after an answer the CLI could use or one it could not, 6
hours after a 403 or 404, and an hour after any other failure. After
`auth login`, and after an `auth get-token` or `token` call that signed in or
created a login, the install id is asked for again whatever failure is stored.
A call of `auth get-token` or `token` that signs in asks during the sign-in
instead, before it deletes the token it signed in with, and for the version
and edition when those are due too; kubectl can wait up to 2 seconds longer
for the credential. The first `auth login --url`, `auth get-token` or `token`
run that creates the config directory writes only the server's facts file when
it succeeds and recording is on, and records no event. A call that serves a
cached credential sends nothing. The answers reach the next recorded event,
never the one just written.

Recording is on by default. The first of these that applies decides,
in this order, and `rancher telemetry status` names it as `decidedBy`:

1. `RANCHER_CLI_TELEMETRY`: `true` turns recording on and `false` turns it
   off, whatever the key says. An empty value counts as unset. Any other
   value is ignored: the key or the default decides, and the telemetry
   commands warn.
2. The `telemetry` key of config.yaml: `telemetry: true` turns recording on
   and `telemetry: false` turns it off. The commands above write them, and
   YAML's own boolean spellings (`on`, `off`, `yes`, `no`) load as `true` and
   `false`. A missing key means the default. Any other value is ignored, the
   default applies, and `telemetry status`, `show` and `reset` warn.
3. The default: on.

`rancher telemetry off` and `reset` delete what is recorded and keep
config.yaml and the `pruned` marker in the telemetry directory.
`RANCHER_CLI_TELEMETRY=false` turns recording off and deletes nothing.
`RANCHER_CLI_TELEMETRY=true` turns it on whatever the key says, and
`rancher telemetry off` still deletes what is recorded and warns that the
variable keeps recording on.

A config.yaml the CLI cannot load stops these commands like every config
command: repair the file first, or choose another config directory.

## Experiments

`RANCHER_CLI_EXPERIMENT` turns on experimental settings. An experiment can
change or go away in any release. Only a development build reads the variable:
a build whose version is `dev`, `dev-<hex>` or `dev-unknown`. A release build
never reads it and prints no warning for it.

The value is a comma-separated list of `name` or `name=value` items:

- An item splits at its first `=`; the value runs to the next comma. An empty
  item is skipped, and nothing is trimmed. An empty value is the same as the
  bare name.
- A name is lower-case letters and digits, starting with a letter. Any other
  item is ignored with the warning `ignored an unrecognized item (item <n>)`,
  where `<n>` counts the items from 1, empty ones included. The warning never
  holds the item, because it can hold a password.
- A name that is not in the table is ignored with a warning that names it.
- The last item of a name decides. An invalid value leaves the experiment off,
  with a warning that names the experiment and the reason and never shows the
  value, and an earlier item of the same name does not apply.

A warning goes to stderr, or to `warnings` in `-o json` and `-o yaml`. There is
none for completion, `--help`, `--version`, the kubectl exec plugin (the
commands `auth get-token` and `token`, and any run with `KUBERNETES_EXEC_INFO`
set) or a command that fails before it runs. `rancher telemetry status` lists
the warnings in every other run, and none in an exec plugin run.

| Experiment | Value | Effect |
|---|---|---|
| `telemetryupload` | `scheme://host[:port]` with a path that is empty or `/`: `https`, or `http` for `localhost`, `::1` and `127.0.0.0/8`; a port from 1 to 65535, read as a number (leading zeros and the default port are dropped); a host that is an IP address or a DNS name in ASCII (write an international name in its `xn--` form); no user name, password, query or fragment | the upload endpoint, shown by `rancher telemetry status` as its canonical origin; a development build sends the stored events of finished hours to it, see below |

`telemetryupload` with no value warns that it has no endpoint, and
`rancher telemetry status` shows `upload endpoint: not set`. There is no
default endpoint.

With an endpoint, a development build sends the stored events after a recorded
run. Release builds never send. The kubectl exec plugin (the commands
`auth get-token` and `token`, and any run with `KUBERNETES_EXEC_INFO` set)
never sends, and nothing is sent while recording is off, including when
`rancher telemetry off` runs during an upload.

- When: at most once an hour for one config directory, after the run's event
  and the server facts refresh, inside the same 2-second deadline (counted from
  the end of the hourly pass over the stored files, which follows the event
  write, when the refresh sent no request). Nothing is sent
  when less than 1 second of the deadline is left. One process at a time sends
  for a directory.
- What: every stored event of an hour that has ended and is at most 30 days
  old, including events stored before the experiment was set and events a
  release build stored in the same config directory. The events of the current
  hour wait until the hour ends; `rancher telemetry upload` sends them now. A
  request holds one contract version, at most 1000 events and at most 1 MiB
  compressed, goes to the endpoint's origin as OTLP/HTTP JSON with
  `Content-Encoding: gzip`, and is never redirected.
- The request carries the CLI's User-Agent and no credential, and honors the
  proxy variables (`HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`).
- Decisions: the HTTP status and `Retry-After` only, never the answer's body. A
  2xx, a 400, a 413 or a 415 answer deletes the files whose events the request
  held (events in 400, 413 and 415 answers are counted as deleted, not sent).
  Every other answer, a redirect, a timeout and a network error keep the files
  and end the attempt. The next attempt is about an hour later, with up to 10
  more minutes after an attempt that kept nothing; after a kept answer it is
  the larger of 1 hour and `Retry-After`, or 1 hour doubled for each earlier
  attempt in a row that kept files, at most 24 hours.
- A file whose events were all sent is deleted. A file that is open in another
  program on Windows, and the files of an attempt that ran out of time, are
  deleted by a later attempt without sending their events again, as long as
  `state.json` still holds their record ids; it keeps the 1280 most recent, and
  events with older ids are sent again.
- `rancher telemetry status` shows the last attempt, the next attempt, the
  events waiting and the events of the current hour.
- `rancher telemetry upload` sends the stored events now, on request. It
  refuses with a `VALIDATION` error (exit 2) in a release build, in an exec
  plugin run, with no valid `telemetryupload` endpoint and while recording is
  off. It sends the events of finished hours and of the current hour, ignores
  the limit of one attempt an hour and any `Retry-After` wait, uses the same
  upload lock, request limits and decisions, records its attempt in
  `state.json` (the next automatic attempt comes about an hour later) and
  stops after 30 seconds. It exits 0 whatever the endpoint answered, when
  another upload holds the lock, when nothing waits and when the 30 seconds
  passed before the first request. It exits 1 with a `GENERIC` error that
  names the failed step and the requests already sent when `telemetry` or
  `telemetry/upload` is a symlink or not a directory, the upload lock cannot
  be read or created, the stored events cannot be listed, a request cannot be
  built or the sender fails; it exits 2 with a `VALIDATION` error when
  recording is turned off while it runs, and nothing is deleted; Ctrl-C gives
  `INTERRUPTED` (exit 130). Text output is one line. `-o json` and `-o yaml`
  carry `sent`, `refused`, `dropped`, `httpStatus`, `noAnswer`, `nextAttempt`,
  `timeLimitReached` and `skipped` (`lockHeld`, `nothingWaiting`, `timeUp` or
  empty). `sent` counts every event in a request the endpoint answered with a
  2xx, including the ones it refused; `refused` says how many. The upload
  command takes `--debug` like an automatic attempt, described below.

With `--debug` on a run that attempts an upload, stderr gets one line before
each request, `debug: telemetry upload: sending <n> events (contract
<version>) to <origin>`, and one after it, `debug: telemetry upload: answer
HTTP <status>, <k> refused` (or `refused count unknown`) or `debug: telemetry
upload: no answer: <timeout | network error | refused redirect>`. The lines
never hold event contents, ids or the configured text of the endpoint. A run
that attempts no upload prints nothing more.

Set the variable for one shell, not in a shell profile, and check
`rancher telemetry status`.

## TLS & proxy

Server connections verify TLS against a CA from `--cacert`, `RANCHER_CLI_CACERT` or
the CA saved on the profiles at the server, which one depending on the command (see
[Which CA a command trusts](#which-ca-a-command-trusts)), or the system trust store
by default - verification is never disabled implicitly. HTTP(S) proxies are honored from the environment.

Trust is scoped to the Rancher server's origin. The configured CA (and the
legacy shim's `--skip-verify`) applies only to requests aimed at that
scheme, host, and port. An identity provider reached during an OAuth login
is verified against the operating system trust store, and its endpoints
must be `https`; `--cacert` cannot make a self-signed provider trusted. A
redirect to a different origin is never followed: the request fails with a
`GENERIC` error naming both origins, because a redirected request would
carry credentials to a server the configured trust was never meant to
cover.

A certificate failure from the Rancher server is a `TLS_TRUST` error (exit
10, not retryable) on every command that stops on the failed request. Two
groups keep their own handling: the revoke commands (`auth logout`, `auth
delete-token`, `auth delete-profile`) report it in their `notRevoked` list
with `code` `TLS_TRUST`, the message in `error` and the certificate's facts in
`certificate`, and keep exit 0 when the local deletes succeed; and steps that
collect across many requests (`support-bundle`, the per-cluster notes of
`access`, the degraded parts of `inspect`) record it as they do any failed
request; `support-bundle` ends with `TLS_TRUST` when every item it asked the
server for failed on the certificate. A wait (`--wait`, and the OIDC client
commands) stops on it at once.
The error's `details` hold the certificate's kind, subject, issuer and
fingerprint (for `auth login` and the sign-in of kubectl's credential plugin,
inside the login failure's `primary` error; for `support-bundle`, in
`details.first`). Where a command already wrote to
the server (the four OIDC client commands, `create user`, and a `delete` whose
wait ends with the failure), the error's `details` are what the command already
changed, and its message names the
certificate's subject, issuer and fingerprint. The message names the remedy
for the command that failed: a command that takes `--cacert` names it, `auth
get-token` and `rancher token` name their own flags, a command that reads a
profile names `rancher auth set-server-ca`, and a server taken from
`RANCHER_CLI_URL` names `RANCHER_CLI_CACERT`. When `RANCHER_CLI_CACERT`
supplied the CA, the message says so. A certificate failure of an `https://`
proxy is not a `TLS_TRUST` error: it keeps the transport error's text.

There is no skip-verify flag anywhere in the native surface, ever: a
self-signed or private-CA server is used by pinning its CA (`--cacert`,
`RANCHER_CLI_CACERT` or the CA saved on a profile), never by turning verification off. The one
exception is the flag `--skip-verify` of the legacy `rancher token` shim. The
legacy CLI defined it, and `exec` blocks written by hand or by scripts may pass
it. It exists for compatibility, not as an endorsement. Kubeconfigs that
Rancher or this CLI writes never pass it. It skips verifying the server for a
new sign-in only. A stored login is sent only over a connection that verifies
the server, except for a kubectl login that has no saved CA and whose
login came from a sign-in that did not verify the server. See
[Which CA a command trusts](#which-ca-a-command-trusts) for
`signedInWithSkipVerify` and for the sign-in after the server rejects (HTTP
401) a stored login.

Proxying is environment-only - there is no `--proxy` flag, matching
kubectl's posture. Three variables control it, each also honored in
lowercase (`https_proxy`, `http_proxy`, `no_proxy`); when a variable is
set in both cases with different values, the uppercase one wins and the
lowercase one is silently ignored - worth checking first when a proxy
setting seems to have no effect, since shell profiles usually set the
lowercase form:

- `HTTPS_PROXY` - the proxy used for `https://` server connections (every
  Rancher server this CLI talks to).
- `HTTP_PROXY` - the proxy used for `http://` server connections.
- `NO_PROXY` - a comma-separated list of hosts to reach directly: exact
  hostnames, domain suffixes (`foo.com` also matches `bar.foo.com`; a
  leading dot restricts it to subdomains only), IP addresses, CIDR blocks,
  optionally with a literal port, or a bare `*` to disable proxying
  entirely.

An `https://` connection routed through a proxy is tunneled with `CONNECT`:
the proxy never terminates TLS, so the pinned CA (or system trust store)
still verifies the real server's certificate end to end. A loopback target
(`127.0.0.1`, `::1`, or `localhost`) is never proxied, proxy settings
notwithstanding - the same rule Go's standard library applies everywhere.
If the proxy itself is unreachable, the error names the proxy's address so
it reads distinctly from a failure to reach the Rancher server itself.

## What the CLI sends to the server

Every request the CLI sends to Rancher or to a downstream cluster's direct
endpoint carries a User-Agent that says which CLI version sent it, on which
platform, and how the process was started:

```
cli.rancher.io/<version> (<os>/<arch>[; exec-plugin][; agent=<id>][; ci])
```

| Example | Meaning |
|---|---|
| `cli.rancher.io/v0.1.0-alpha.8 (darwin/arm64)` | a terminal or a script |
| `cli.rancher.io/v0.1.0-alpha.8 (darwin/arm64; agent=claude-code)` | inside a Claude Code session |
| `cli.rancher.io/v0.1.0-alpha.8 (linux/amd64; exec-plugin)` | kubectl's exec plugin |
| `cli.rancher.io/v0.1.0-alpha.8 (linux/amd64; exec-plugin; agent=codex)` | kubectl run inside a Codex session |
| `cli.rancher.io/v0.1.0-alpha.8 (linux/amd64; ci)` | CI |
| `cli.rancher.io/dev-83a23a71 (darwin/arm64)` | a local build |

The product, `cli.rancher.io`, is the name the CLI also uses as its Kubernetes
field manager and in the `apiVersion` of its output envelope, so an
administrator can match audit entries and managed fields by one name.

The version is `unknown` when it is empty, longer than 64 bytes, has a
character outside the HTTP token characters, or contains "mozilla" in any
case (Rancher treats a User-Agent with it as a browser). The value is built
once per process, from the environment only; no file, keychain, terminal or
network is read.

### What each part means

- `exec-plugin`: `KUBERNETES_EXEC_INFO` is non-empty, which client-go sets on
  every call of an exec credential plugin. It marks only the plugin's own
  requests: creating the token at Rancher, and the check that the direct
  endpoint accepts it, which goes to that endpoint and not to Rancher. The API
  requests kubectl then sends carry kubectl's User-Agent. A hand-run
  `rancher auth get-token` is not the plugin.
- `ci`: `CI` is non-empty and not `false` or `0` (in any case), or
  `JENKINS_URL`, `TEAMCITY_VERSION`, `TF_BUILD` or `CODEBUILD_BUILD_ARN` is
  non-empty. `CODEX_CI` belongs to Codex and does not mean CI.
- `agent=<id>`: the process ran inside that agent harness's session. It says
  where the process ran; it does not show that the model chose the command.
  The first row that matches decides:

  | Order | Variables | Id |
  |---|---|---|
  | a | `CLAUDE_CODE_CHILD_SESSION=1`, or `CLAUDECODE=1` with `AI_AGENT` starting `claude-code` | `claude-code` |
  | b | `CODEX_THREAD_ID` non-empty, or `CODEX_CI=1` | `codex` |
  | c | `GEMINI_CLI=1` | `gemini-cli` |
  | d | `COPILOT_CLI=1`, also when a Copilot `AI_AGENT` is set | `copilot-cli` |
  | e | `OPENCODE=1` | `opencode` |
  | f | `CLINE_ACTIVE=true` | `cline` |
  | g | `ROO_ACTIVE=true` | `roo-code` |
  | h | `AI_AGENT` non-empty | its normalized value when it is on the list, else `agent` |

  The list: `claude-code`, `codex`, `gemini-cli`, `copilot-cli`, `opencode`,
  `cline`, `roo-code`, `copilot-vscode`, `copilot-cloud`, `crush`, `pi`. No
  environment value is ever copied into the User-Agent: an `AI_AGENT` that is
  not on the list is reported as `agent`.

  `AI_AGENT` is normalized first: lower case; cut at the first `@`;
  `github_copilot_<x>_agent` becomes `copilot-<x>`; otherwise cut at the first
  `_`. So `claude-code_2-1-308_agent` is `claude-code` and
  `github_copilot_vscode_agent` is `copilot-vscode`. `CLAUDECODE=1` alone is
  not detected: IDE extension terminals set it with no session.

  The variables of rows a to g are set inside an agent session, also for a
  command the user types there. When harnesses are nested, the first match
  can name the outer one. A harness the CLI does not detect can set
  `AI_AGENT` to its name.

### The variables the CLI reads for this

`CLAUDE_CODE_CHILD_SESSION`, `CLAUDECODE`, `AI_AGENT`, `CODEX_THREAD_ID`,
`CODEX_CI`, `GEMINI_CLI`, `COPILOT_CLI`, `OPENCODE`, `CLINE_ACTIVE`,
`ROO_ACTIVE`, `KUBERNETES_EXEC_INFO`, `CI`, `JENKINS_URL`, `TEAMCITY_VERSION`,
`TF_BUILD` and `CODEBUILD_BUILD_ARN`. The CLI defines none of them and reads no
other variable for this. A test checks that this section names every variable
the CLI reads for this.

### Limits

- The value is self-reported by the caller's environment. It never selects a
  credential, a profile or a code path, and a server must not authorize
  on it.
- There is no way to turn it off in the CLI, and `DO_NOT_TRACK` does not
  change it. An administrator who must not record the header redacts it with
  a Rancher `AuditPolicy` (`additionalRedactions` with `headers:
  ["User-Agent"]`).
- Requests to an identity provider during a login carry Go's default
  User-Agent, not this one.
- The CONNECT request that sets up a tunnel to an `https://` server through an
  HTTP proxy carries Go's default User-Agent; the requests inside the tunnel
  carry this one.

### Where it shows up on the server

- Rancher's audit log, as `requestHeader["User-Agent"]`, when the audit log is
  enabled (it is off by default) and either its level is 1 or higher or an
  `AuditPolicy` keeps request headers. Level 0 records no headers, and an
  `AuditPolicy` applies only when the audit log is enabled. This covers every
  path through Rancher, including `/v3`, `/v1` and `/ext`.
- The audit log of a downstream cluster's API server (and of Rancher's own
  cluster), as `userAgent`, for `/k8s/clusters/<id>/api` and `/apis` requests,
  and for requests to the direct endpoint. Rancher forwards the header
  unchanged on those paths.
- Not in a cluster's audit log for `/v1` requests (`/k8s/clusters/<id>/v1/...`,
  and `/v1/...` for Rancher's own cluster): the cluster agent, or Rancher for
  its own cluster, makes the request to the API server with its own
  User-Agent, and a list may be answered from the agent's cache with no audit
  entry there. Rancher's own audit log still records it.
- Rancher stores it on no token or other object.
