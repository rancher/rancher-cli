# Behavior conventions

The conventions that every command of `rancher` follows: what each command of a class does and returns in one situation.
[`SURFACE.md`](SURFACE.md) covers commands, flags and arguments; this file covers what happens when a command runs. A
new or changed command follows these rules; if it cannot, the same commit changes the rule, its test and every command
that the rule covers.

A rule is worded for every case of its class, and says only what its tests assert. Its tests run commands against test
servers, or read the source of the CLI and fail on code that would break the rule. Each rule has one or more
`Checked by:` lines, each with its tests and the file that declares them. It also has `Exceptions:` lines: either
`Exceptions: none.` or the allowlists of its tests, each with the file that declares it. An allowlist has one row,
with its reason, for each command or call that does not follow the rule today. A rule has no `Not checked yet:` line,
because a rule comes with the test that checks it.

`TestBehaviorRulesHaveTestsThatExist` in `test/conformance/behaviorrules_test.go` checks these lines. It also reads
each test of a rule, and the functions of its package that the test calls, and fails on a variable or constant that
looks like an allowlist (its name has a word that `behaviorExceptionWord` matches) and that is neither on an
`Exceptions:` line of the rule nor in `behaviorNotAllowlists`, which gives each name its reason. It also fails on a
name on an `Exceptions:` line that no test of the rule reads. It cannot see an exception that a test writes inline, an
allowlist whose name has none of those words, one that a test reads from another package, or one that a test reads
only through a method. A name on an `Exceptions:` line passes when a test of the rule reads it, whether or not it is
an allowlist.

## Terms

- Error code and exit code: the `code` of the error in the envelope and the exit code of the process, as the error
  code table of REFERENCE.md lists them (`CONFLICT` exits 5, `NOT_FOUND` 4, `RBAC` 6, `VALIDATION` 2).
- Mutating command: a command whose command type in the schema manifest (`rancher schema --all -o json`) is
  `mutating`.
- Dry-run preview (the rules say "the preview"): what a mutating command prints with `--dry-run`; its `Effect` is in the
  envelope with `-o json` and `-o yaml`.
- Gate flags: `--apply`, `--yes` and `--allow-deprecated`, listed per command in the `gates` of the schema manifest.
- Create command: a command whose name starts with `create `, and every other mutating command whose preview creates
  an object (for example `grant`); the test of rule 3 finds them.
- Delete command: a command whose name starts with `delete `. Other commands that delete objects (for example
  `revoke` or `app uninstall`) are not delete commands in these rules.

## 1. The preview lists the gate flags

With `--dry-run`, every mutating command that reaches its preview lists the gate flags that its change needs:
`--apply` first, `--yes` when the change is destructive, `--allow-deprecated` when the command is deprecated, in
the order of the schema manifest. The last line of the text preview lists them, and so does `gates` in the `Effect` of
the json preview. A command whose every test row is refused before the preview reaches no preview and is not checked;
the test fails when the number of those commands changes.

Checked by: `TestEveryMutatingCommandPreviewNamesItsGates` (internal/cli/previewgates_conformance_test.go)

Exceptions: `refusalOnlyCommandCount` (internal/cli/previewgates_conformance_test.go)

## 2. The preview says where it comes from

With `--dry-run`, the `Effect` of every mutating command that reaches one says `previewSource: serverDryRun`, except a
command in `serverReadsCommands` or a row in `serverReadsRows`, which say `previewSource: serverReads`. An update or a
delete whose `Effect` says `conflictDetection: true` has a `resourceVersion`, and one with a `uid` says
`conflictDetection: false`. A command whose every test row is refused before the preview is not checked.

Checked by: `TestEveryMutatingCommandNamesItsPreviewSource` (internal/cli/previewsource_conformance_test.go)

Exceptions: `serverReadsCommands`, `serverReadsRows` (internal/cli/previewsource_conformance_test.go)

Exceptions: `deleteNeedsGet` (internal/cli/deletecannotget_conformance_test.go)

Exceptions: `dedicatedDeletes` (internal/cli/deletewait_conformance_test.go)

## 3. A create of an object that exists ends with CONFLICT

A create command whose object already exists on the server ends with `CONFLICT` (exit 5) and sends no create of that
object after the one that was refused. It ends with `CONFLICT` whether a read that the command makes or the
server-side dry-run create refuses the name. The test makes the server refuse every create of the object's kind that
has a name, dry-run creates included, with the 409 AlreadyExists of a Kubernetes API server. `app install`,
`extension install`, `grant` and `create user` read before they create. For `app install` the test sets up a deployed
release, and for `extension install` a deployed App. For `grant` it sets up a GlobalRoleBinding of the subject to the
role, and for `create user` a User that has the `username`. For `create cloud-credential`, which also reads before it
creates, it sets up a credential that has the display name. `extension add-repository` reads the ClusterRepos before it
creates and is tested with the refused create only. `grant` is tested only with a global role; its cluster and project
scopes are not run. The commands in `createsWithoutAnExistingName` do not follow the rule today: the server generates
the name of the object, or the object has no name. Each row has the ending that the command has today and its reason,
and the test asserts that ending.

The one exception to the rule: a create that writes several objects and that stopped part way continues, when it
is run again, with the objects of the names that it writes, once it has checked each: the creator and the uid of
an object that records its creator, and the labels that the first run wrote on an object that records none. Run
again after it completed, it ends with `CONFLICT`. Each such command has a row in
`createsThatContinueAnInterruptedRun` with the test that asserts the continuation.

Checked by: `TestEveryCreateRefusesAnExistingName` (internal/cli/objectexists_conformance_test.go)

Exceptions: `createsWithoutAnExistingName`, `createsThatContinueAnInterruptedRun` (internal/cli/objectexists_conformance_test.go)

## 4. A delete command of an object that does not exist ends with NOT_FOUND

A delete command whose object does not exist ends with `NOT_FOUND` (exit 4) and sends no write to an object of that
kind.

Checked by: `TestEveryDeleteOfAMissingObjectIsNotFound` (internal/cli/objectexists_conformance_test.go)

Exceptions: `deletesWithoutAMissingObject` (internal/cli/objectexists_conformance_test.go)

## 5. A refused read before a write ends with RBAC

With `--dry-run`, a command whose run stops at a GET that the Kubernetes authorizer refuses (HTTP 403), and that sends
no write, ends with `RBAC` (exit 6) and a hint for `get` on the resource of the first refused GET; the commands in
`dedicatedReadsBeforeWrite` have the hint that is written there. Rule 18 says when a command that takes a cloud
credential ends with `NOT_FOUND` after such a GET. A command listed there that a refused GET does not stop fails the
test. `cluster upgrade` and `cluster set-upgrade-strategy` of an imported cluster, which read the management Cluster
through the Steve API, end with `RBAC` when that read is refused, have a message that says which read was refused, give
`rancher access clusters` as the hint and send no write, not even a server-side dry-run. Delete commands, the rows
refused before the preview and the commands in `readsNotRunHere` are not run; rule 6 covers deletes.

Checked by: `TestEveryCommandThatReadsBeforeItWritesNamesTheMissingVerb`, `TestACommandThatReadsThroughSteveBeforeItWritesNamesTheRead` (internal/cli/readbeforewrite_conformance_test.go)

Exceptions: `readsNotRunHere` (internal/cli/readbeforewrite_conformance_test.go)

## 6. A delete of an object that the caller cannot get is bound by its uid

When the Kubernetes authorizer refuses the caller `get` on the object (HTTP 403), a delete command sends a dry-run
delete with no precondition, then the delete with the uid from the dry-run response as its precondition. Its `Effect`
has `uid`, no `resourceVersion`, `conflictDetection: false` and a warning; its result says `deletion started` and that
the command did not wait. After a 403 that is not the authorizer's refusal of `get`, a refused dry-run delete or a
dry-run response with no uid, the command sends no delete. The commands in `deleteNeedsGet` return the refusal with
the hint for the missing verb and send no delete. The cluster client refuses a delete that is not a server-side
dry-run and has no precondition, before any request, and only the functions in `uidDeleteCallers` call the delete with
a uid precondition. A token that the CLI deletes with another token's bearer is bound by its uid; rule 16 has it.

Checked by: `TestEveryDeleteDeletesAnObjectTheCallerCannotGet`, `TestADeleteOfAnObjectTheCallerCannotGetWhenARequestFails` (internal/cli/deletecannotget_conformance_test.go)

Checked by: `TestEveryDeleteIsBoundByAPrecondition` (internal/cli/deleteprecondition_conformance_test.go)

Checked by: `TestTheUIDPreconditionIsChosenOnlyByTheAuthorizersRefusal` (test/conformance/deletesenders_test.go)

Exceptions: `deleteNeedsGet` (internal/cli/deletecannotget_conformance_test.go)

Exceptions: `dedicatedDeletes` (internal/cli/deletewait_conformance_test.go)

Exceptions: `uidDeleteCallers` (test/conformance/deletesenders_test.go)

## 7. A delete command waits until the object is gone

After its delete, a delete command reads the object until the response is `NOT_FOUND` or, when the object had a uid,
until an object of that name has a different uid from the one the command read before the delete. With `--wait=false`
it sends nothing after the delete. A timeout, an interrupt, or an authentication or certificate failure during the
wait ends with an error whose details say `committed: true`. After a timeout, `recovery` in the details is a get
command that reads the object. After an authentication or certificate failure, `recovery` starts with `rancher get`. A
refused read (a 403 with an empty body) ends the wait with a warning. `delete management-token` of the token that the
command uses, when Rancher marks it as derived (`isDerived` is true), does not wait and says that the deletion
started; so does the delete of an object that the caller cannot get (rule 6). Every call of `Delete` or
`DeleteWithUID` with six arguments, whose last argument is not the literal `true`, in a non-test file under
`internal/engine`, is in a function that waits for what it deleted, except the functions in `deleteCallsWithoutWait`.

The rule also has a `Checked by:` line with `TestCloudCredentialDeleteWait`
(internal/engine/provisioning/cloudcreddelete_test.go), which asserts the wait of `delete cloud-credential`, the one
delete command in `dedicatedDeletes`.

Checked by: `TestEveryDeleteWaitsUntilTheObjectIsGone`, `TestDeleteOfTheCommandsOwnTokenDoesNotWait` (internal/cli/deletewait_conformance_test.go)

Checked by: `TestEveryDeleteUnderTheEngineWaitsOrIsListed` (test/conformance/deletewaitcalls_test.go)

Checked by: `TestCloudCredentialDeleteWait` (internal/engine/provisioning/cloudcreddelete_test.go)

Exceptions: `dedicatedDeletes` (internal/cli/deletewait_conformance_test.go)

Exceptions: `deleteCallsWithoutWait` (test/conformance/deletewaitcalls_test.go)

## 8. A delete through the cluster client asks for background propagation

Every delete that the cluster client sends sets `propagationPolicy: Background`. Every other DELETE in the source of
the CLI is in `deletePropagationAllowlist` with its reason.

Checked by: `TestEveryClusterClientDeleteSendsTheBackgroundPropagationPolicy` (internal/client/provider/deletepropagation_test.go)

Checked by: `TestEveryDeleteSendsTheBackgroundPropagationPolicyOrIsListed` (test/conformance/deletepropagation_test.go)

Exceptions: `deletePropagationAllowlist` (test/conformance/deletepropagation_test.go)

## 9. Every Kubernetes write sets the field manager

`kube.NewWriteRequest` adds the field manager `cli.rancher.io` to a write request. Every other request with a write
method in the source of the CLI is in `fieldManagerRequestAllowlist`, and each of those is a request to something that
is not a Kubernetes API (a Rancher login or logout, Norman, Vault, telemetry) or the builder itself. Every create,
update, patch and apply options value in the source sets `kube.FieldManager`. No production file imports the client
packages that send no field manager (controller-runtime, except `pkg/envtest` imported from `internal/envtestlog`, and
the client-go packages `tools/record`, `tools/events` and `tools/leaderelection`).

Checked by: `TestFieldManagerIsTheCLIDomain`, `TestNewWriteRequestAddsTheFieldManager` (internal/client/kube/fieldmanager_test.go)

Checked by: `TestEveryKubernetesWriteRequestGoesThroughTheOneBuilder`, `TestEveryWriteOptionNamesTheFieldManager`, `TestNoKubernetesClientThatSendsNoFieldManagerIsImported` (test/conformance/fieldmanager_test.go)

Exceptions: `fieldManagerRequestAllowlist` (test/conformance/fieldmanager_test.go)

## 10. A get of several names fails as a whole

SURFACE.md rule 21 states what a get of several names returns when a name does not exist and when the read of a name
fails for another reason. Every get that takes several names follows it, and the tests of this rule check it for each
such get: a missing name ends the get with `NOT_FOUND` (exit 4), and a refused read ends it with `RBAC` (exit 6), with
no name read after the refused one, whether a name that does not exist comes before it or after it. A `--cluster` that
no cluster has ends the get with the error of a get of one name, and no name is read. Each get that the kind table
does not generate and that takes a name reads every name and returns the objects in the order typed.
`get cloud-credential` can read the list through the Steve API (rule 18). A name that is not in that list and whose
own read responds with 403 is then a missing name.

Checked by: `TestGetSeveralNamesFailsWhenANameIsMissing`, `TestGetSeveralNamesARefusalIsTheOnlyErrorShown`, `TestGetSeveralNamesAFailureOfRoutingIsTheOnlyErrorShown`, `TestDedicatedGetsReadEveryName`, `TestGetCloudCredentialReportsEveryMissingNameAfterASteveList` (internal/cli/getseveralnames_conformance_test.go)

Exceptions: `getUnrowedCommands` (internal/cli/getscrub_conformance_test.go)

## 11. Output does not show a value that the kind hides

The output of every get of the kind table with `-o json`, `-o yaml`, `-o name` and a template that prints the whole
object does not show a value that the redaction of the kind hides; a get of the `secret` kind shows its `data` and
`stringData`. No column of a kind reads a path that its redaction hides. The json and yaml result of every mutating
command run with `--apply` does not show a value that the redaction hides, except the one secret that a row of the
class `classOnce` shows once on purpose (the token of `create token`, the kubeconfig of `create kubeconfig`, the
client secret of `create oidc-client`, `oidc-client add-secret` and `oidc-client rotate-secret`).

Checked by: `TestGetOutputHidesWhatThePreviewHides`, `TestNoColumnShowsAValueAReadHides` (internal/cli/getscrub_conformance_test.go)

Checked by: `TestApplyResultHidesWhatThePreviewHides` (internal/cli/resultscrub_conformance_test.go)

Exceptions: `getShownAllowlist`, `getUnrowedCommands`, `getColumnCountAllowlist` (internal/cli/getscrub_conformance_test.go)

Exceptions: `classOnce` (internal/cli/resultscrub_conformance_test.go)

## 12. An error with candidates is built with them

In the source of the CLI, an `AMBIGUOUS_SELECTION` error is built with its candidates. A list of candidates in an
error is either complete or cut to `clierr.CandidateLimit` with the size of the full list recorded, and a `NOT_FOUND`
error with candidates has a cut list.

Checked by: `TestAmbiguousSelectionCarriesCandidates` (test/conformance/ambiguousselection_test.go)

Checked by: `TestNoCutCandidateListWithoutItsTotal`, `TestNotFoundCandidatesAreCut` (test/conformance/cutcandidates_test.go)

Exceptions: `ambiguousSelectionAllowlist` (test/conformance/ambiguousselection_test.go)

Exceptions: `uncutCandidateAllowlist` (test/conformance/cutcandidates_test.go)

## 13. A hint has at most one command, and a command in a hint or a message matches the schema manifest

The text of a hint in the source of the CLI has no `run:`, no ` OR `, no part in square brackets, no placeholder in
angle brackets and at most one `rancher` command. A `rancher` command that the source builds with `clierr.Rancher` for
a hint or a message is a command of the schema manifest with flags of that command and its required flags and
arguments; a mutating one has `--dry-run` and none of its gate flags; text follows the command only after a semicolon,
a line break or a closing backtick or single quote.

Checked by: `TestHintGrammarConformance` (test/conformance/hint_grammar_test.go)

Checked by: `TestEveryMutatingRemedyCarriesDryRun`, `TestEveryRemedyCommandMatchesTheCommandSchema`, `TestEveryRemedyCommandEndsItsSentence` (test/conformance/remedypaste_test.go)

Exceptions: `pasteGatedList`, `pasteUnresolvedList`, `pasteLocalTextExceptions` (test/conformance/remedypaste_test.go)

## 14. Text from the server does not drive the terminal

Each planted control, escape, format or separator character of `terminalSequences` in text from the server reaches the
terminal as follows: a text print and a notice remove it, and a table cell, a name, a candidate, a details value, a
warning, the summary line and a prompt label show it as an escape. json, a template, logs and raw bytes keep the text
as the server sent it; yaml keeps it too, except that it writes DEL, U+0080 to U+009F, U+FFFE and U+FFFF as escapes.
Each writer in the five writer lists of `test/conformance/outputwrites_test.go` has a reason that starts with
`filtered:`, `raw:` or `no text:`. A `filtered:` writer has rows of `TestServerTextCannotDriveTheTerminal` that run
it, a `no text:` writer has none and a `raw:` writer may have some; a row that no reason names, and a `filtered:`
writer with no row, both fail.

Checked by: `TestServerTextCannotDriveTheTerminal` (test/conformance/terminaltext_test.go)

Checked by: `TestEveryListedWriterNamesItsTerminalTextRows` (test/conformance/outputwrites_test.go)

Exceptions: none.

## 15. A delete under the engine says what binds it to its object

Every delete that is not a dry run, sent by a call of a method named `Delete` or `DeleteWithUID` with six arguments
in a non-test Go file under internal/engine, is in a function that has a row in `engineDeleteSends`. Each row has its
binding and a reason, and the reason is never empty. The binding is one of three: `argument`, the object whose name the
caller gave; `label`, an object whose name the caller did not give, deleted only when its labels
`cli.rancher.io/virtual-cluster-id` and `cli.rancher.io/virtual-cluster-uid` equal the Rancher cluster id and the uid
of the provisioning cluster that the command read; or `listedByTheServer`, objects that a list of the server
returned. A `label` row, and an `argument` row that deletes several objects, has the test that asserts its binding. The
host deletes of `delete virtual-cluster` and the deletes that `create virtual-cluster` sends to replace an import object
are `label` rows: the scan fails when the row of one of them has another binding, and their tests fail on a delete of a
host object whose labels, as the test server serves them, do not match.
The namespace deletes of `delete project` are such an `argument` row.
The command deletes only namespaces that `--delete-namespace` lists and refuses before any write when the list differs
from the namespaces it would delete.
It reads the namespaces again before the project delete and stops, keeping the project, if it finds one that is not
being deleted.
It does not stop for one that it deleted or waited for, or one that Kubernetes or Rancher never deletes.
`deletesWithoutALabel` lists the `listedByTheServer` rows, the deletes for which the rule asserts no label. The rule
covers the deletes under internal/engine; updates are outside it, and token revokes are checked by
`TestTokenRevokesOnlyFromTheFilesThatMayDeleteTokens`.

Checked by: `TestEveryDeleteUnderTheEngineSaysWhatBindsIt` (test/conformance/deletewaitcalls_test.go)

Checked by: `TestDeleteVirtualClusterDeletesOnlyTheHostObjectsWithTheLabelsOfItsCluster`, `TestCreateVirtualClusterReplacesOnlyTheImportObjectsWithTheLabelsOfItsCluster` (internal/engine/k3k/virtualbinding_test.go)

Checked by: `TestDeleteProjectDeletesOnlyTheNamespacesTheCallerListed`, `TestDeleteProjectRefusesAListThatDiffersInEitherDirection` (internal/engine/resources/deleteprojectlist_test.go)

Exceptions: `deletesWithoutALabel` (test/conformance/deletewaitcalls_test.go)

## 16. A token that the CLI deletes with another token's bearer is bound by its uid

A delete of a token with the bearer of another token carries the token's `uid` as `preconditions.uid` of its delete
options, and the server refuses it when the name now belongs to another token. An ext token whose `uid` was not
recorded (a record an earlier version wrote) is never deleted with another token's bearer: the CLI reads it by name,
removes the record when the server has no token of that name, and otherwise keeps it. A v3 token has no `uid` and is
never deleted with another token's bearer. When the server refuses a delete that carries a `uid` with a status, the CLI
reads the token by name: a name with no token or with a different `uid` removes the record, the same `uid` keeps it. A
delete that got no status is not read. A delete with the token's own bearer carries no body and is sent with no read
before it; an ext session token is deleted with its own bearer. Every call that deletes a token has a row with the
bearer it sends, and the test Rancher records a token delete with another bearer that carries neither a `uid` nor a
`resourceVersion`.

The remedy of a kept ext token reads and previews before a delete and has no gate flag: the login, the read of the
token by name and the preview of its delete, then one sentence that says to run the delete only when the read shows the
recorded `uid` (or, with no `uid` recorded, its description and expiry), and to log out of the profile that the login
created whether or not the delete runs. The remedy of a kept v3 token is an administrator's delete, which this rule does not cover.

Checked by: `TestEveryDeleteIsBoundByAPrecondition`, `TestTokenDeleteRetireAfterAuthLogin`, `TestTokenDeleteRetireAfterAPluginSignIn`, `TestTokenDeleteAuthLogout`, `TestTokenDeleteAuthLogoutAll`, `TestTokenDeleteAuthDeleteProfile`, `TestTokenDeleteCacheRetryUnderAuthLogout`, `TestTokenDeleteCacheRetryUnderAuthDeleteToken` (internal/cli/deleteprecondition_conformance_test.go)

Checked by: `TestRevokeTokenIsBoundByItsOwnBearerOrItsUID`, `TestClassifyCreateReadsTheUIDOfAnExtToken` (internal/token/revokebinding_test.go)

Checked by: `TestEveryTokenRevokeCallHasABearerRow` (test/conformance/revokecallers_test.go)

Checked by: `TestFacadeRecordsATokenDeleteThatCarriesNoPrecondition`, `TestFacadeRecordsNoUnboundTokenDeleteWithTheExplicitOption`, `TestFailOnUnboundDeletesReportsTheEntries`, `TestFailOnWritesWithoutFieldManagerReadsTheUnboundDeletes`, `TestFacadeRespondsToATokenDeleteWithAWrongUID`, `TestFacadeHidesATokenOfAnotherUserFromAGetByName`, `TestFacadeReplaceTokenReusesTheName` (internal/testrancher/unbounddeletes_internal_test.go)

Checked by: `TestRetireDeletesARecordWithItsUIDAndKeepsATokenThatReusedTheName`, `TestRetireReadsARecordWithNoUIDAndNeverDeletesIt`, `TestRetireReadsAfterARefusedDeleteAndKeepsTheUID`, `TestRetireDoesNotReadAfterADeleteThatGotNoStatus` (internal/token/uidretire_test.go)

Checked by: `TestADeletionDeletesASupersededRecordWithItsUID`, `TestADeletionNeverDeletesARecordWithNoUIDWithAnotherBearer`, `TestAnOwnBearerDeleteIsSentWithNoReadAndNoBody`, `TestACacheTokenWhoseBearerIsRefusedIsRetriedWithTheLoginAndItsUID`, `TestADeleteTokenWithItsOwnBearerSendsNoRead`, `TestDeletionRetryOfARecordByItsUID`, `TestAFailedRevokeLeavesASupersededRecordThatKeepsTheUID` (internal/token/uidrevocation_test.go)

Checked by: `TestAnExtLoginDeletesWithTheTokensOwnBearerOrItsUID` (internal/token/uidsession_test.go)

Checked by: `TestTheUIDOfATokenSurvivesEveryWriteOfThisBuild`, `TestTheCredentialReportWritesTheUIDOfTheToken` (internal/config/uidsurvive_test.go)

Checked by: `TestRecordStateIsNoUIDForAnExtRecordWithNoUIDOnly`, `TestConfigStatusWritesTheUIDOfEachToken` (internal/commands/configcmd/uidrecords_test.go)

Checked by: `TestTheRemedyOfAKeptExtTokenReadsAndPreviewsAndHasNoGateFlag`, `TestTheKeptWarningOfARetireReadsAndPreviews`, `TestTheTextsWithNoLoginCommandHaveNoLogout` (internal/token/uidremedy_test.go)

Checked by: `TestConfigStatusRemedyOfAnExtTokenReadsAndPreviewsAndHasNoGateFlag` (internal/commands/configcmd/uidremedy_test.go)

Checked by: `TestAfterRecoveryOfAFailedRevokeHasTheDirectoryOrIsEmpty` (internal/runtime/afterrecovery_test.go)

Checked by: `TestEveryClierrRevokeUseIsAV3SiteOrAnAdministratorsDelete` (test/conformance/revokecallers_test.go)

Exceptions: none.

## 17. A cached credential that the server refuses stops being served

The kubectl exec plugin asks the server whether a cached token still works at most about once every two minutes while the token is used, at the endpoint kubectl uses: the Rancher proxy or an Authorized Cluster Endpoint. When the server refuses the token (HTTP 401, or Rancher's 404 for its cluster), the plugin records the time and a short fixed text of the refusal on the cached record, and no later run hands that token to kubectl. A token the server had accepted and then refused is replaced once: one process at a time requests the new token for a key, and a later run does it when an earlier attempt ended before it finished. When the attempt ends, the refused record is in tokens-not-in-use.yaml, or it is deleted when nothing proves the CLI created the token. The new token is checked before it is cached. When the server refuses it too and it can be cached, the plugin keeps it recorded as refused and never hands it to kubectl, fails with an error that gives the server's response, and requests no other token for that key until the user acts or a later check of the kept token is accepted, which clears the refusal. When the server refuses it and it cannot be cached, or it is the stored login credential itself, the run fails with an error that says so and hands nothing to kubectl, no record of that token is kept, and the next run starts again as a run with no cached token. A record with a refusal is checked by one request to the endpoint only; it never goes through the wait for an Authorized Cluster Endpoint to accept a new token. A record with no refusal that has not yet been seen to work at an Authorized Cluster Endpoint goes through that wait instead. The wait never refuses the token: when the endpoint does not accept it in time, the token is handed to kubectl with a warning, as before. A later delete of a moved token follows rule 16.

Checked by: `TestEveryCacheHitPathChecksADueRecord` (internal/token/recheck_test.go)

Checked by: `TestARefusingServerGetsOneNewToken` (internal/token/replace_test.go)

Checked by: `TestEveryCachedTokenReachesKubectlThroughTheRecheck` (test/conformance/recheck_test.go)

Exceptions: none.

## 18. A list of cloud credentials is read through the Steve API, without values, after a 403 and for completion

The cloud credential commands and `create cluster --cloud-credential` read the list of the Secrets in cattle-global-data
through the Kubernetes API. When the Kubernetes API responds with 403, with a Kubernetes Status or without one, the
command lists the Secrets through the Steve API. It sends one request with `excludeValues=data` per page, as the caller,
and reads every page. Any other Kubernetes error is returned unchanged, with no Steve request. A Steve 403 or 404
returns the Kubernetes error. A Steve response with a value of `data` that is not empty ends with `GENERIC`. No output,
warning or error has the value. `get cloud-credential` with no name warns that the list has only the credentials the
caller has permission to get, also when it is empty. For `get cloud-credential`, a display name then matches only among
the credentials of that list. A value that is not in that list and whose own read responds with 403 is a missing name
and ends with `NOT_FOUND`. After a Steve list, a patch, a delete and `create cluster` take the credential from its
Kubernetes read by id, never from that list. When the Steve list fails for another reason, they read the id through the
Kubernetes API and warn that the display names were not checked. After a Steve list, the display name check of create
and patch compares only the credentials of that list, with a warning. When the Steve API returns no list, the check is
skipped with a warning. The cloud credential commands and `create cluster` list and get these Secrets only through the
reader in `internal/engine/provisioning/cloudcredread.go`. Their completion lists them only through `steveCredentials` in
`internal/engine/provisioning/complete/cloudcredential.go`. The reads in the allowlist below are the exceptions. The
completion of every cloud credential argument and flag lists these Secrets through the Steve API for every caller, in
one request with `excludeValues=data`. It offers nothing when it receives a value of `data` that is not empty, a Steve
API error or a response it cannot read. A get of the `secret` kind is outside this rule. Every call of
`listCredentials`, `resolveCredential`, `ResolveCloudCredential`, `readStoredCredential` and `checkDisplayName` passes
the root client.

Checked by: `TestCloudCredentialListReadsSteveOnlyAfterA403`, `TestEverySteveReadOfCloudCredentialsLeavesOutTheValues`, `TestTheCredentialReaderRefusesAValue`, `TestACloudCredentialLookupByIDSurvivesAFailedSteveList` (internal/engine/provisioning/cloudcredread_test.go)

Checked by: `TestACloudCredentialWriteIsBoundByTheKubernetesRead`, `TestACloudCredentialWriteSelectsAmongTheSteveList`, `TestTheDisplayNameCheckReadsThroughSteveAfterA403` (internal/engine/provisioning/cloudcredwriteread_test.go)

Checked by: `TestNoCloudCredentialCommandShowsAValue` (internal/cli/cloudcredvalues_test.go)

Checked by: `TestCloudCredentialCompletionSendsOneSteveRequest`, `TestCloudCredentialCompletionRefusesAValue` (internal/engine/provisioning/complete/cloudcredsteve_test.go)

Checked by: `TestCloudCredentialSecretsAreReadOnlyByTheReader` (test/conformance/cloudcredreads_test.go)

Exceptions: `cloudCredentialSecretReadsAllowed` (test/conformance/cloudcredreads_test.go)
