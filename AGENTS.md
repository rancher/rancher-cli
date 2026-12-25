# AGENTS.md

Guidance for the maintainers and their coding agents working **on** this repository. To
operate the CLI itself as an agent, see
[`skills/rancher/SKILL.md`](skills/rancher/SKILL.md) instead.

`rancher` is a kubectl-style, agent-first CLI for Rancher Manager. Read
[`ARCHITECTURE.md`](ARCHITECTURE.md) for the layer map and design decisions, and
[`README.md`](README.md) for the command surface.

## Build & test

Go: the version go.mod names (1.27). Automation is `make`, dispatching to
`scripts/`:

| Command | Does |
|---|---|
| `make build` | build `bin/rancher` (CGO-free) |
| `make test` | `go test -cover` on every package, with `-race` on all but `test/conformance` and `test/cachemodel`; `test/conformance` runs uncached |
| `make validate` | gofmt, vet, lint, tests (race detector except the source scans and the cache model) - the commit gate; CI runs it as six parallel jobs, with the race pass in three shards: `./scripts/validate static`, `tests-race-1`, `tests-race-2`, `tests-race-3`, `tests-conformance` and `tests-cachemodel` |
| `make e2e` | envtest provider suite + testscript scenarios |
| `make e2e-fidelity` | verify recorded fidelity goldens against a real Rancher in Docker, installed with its Helm chart in a k3s container, with an imported k3s downstream (never on PRs - CI runs it on demand or weekly) |
| `make e2e-fidelity-update` | re-record the fidelity oracle goldens, downstream family included (review the diff like the schema golden) |
| `make e2e-fidelity-downstream` | compare a Rancher you run yourself, with its own downstream cluster, against the downstream goldens (never on PRs) |
| `make e2e-fidelity-downstream-update` | re-record the downstream fidelity goldens from that server instead of the pinned oracle |
| `make rancher-api-fields` | compare `internal/cli/testdata/rancher-api-fields.golden.json` with the Rancher API types at the commit each oracle image names in its labels, pseudo-versions included (needs the Go module proxy and the images' registries; runs weekly in e2e-fidelity.yaml) |
| `make rancher-api-fields-update` | rewrite that golden after an oracle image bump (review the diff like the schema golden) |
| `make extension-sources` | compare the table that maps each Rancher release to the Extensions API version of its UI (`internal/engine/catalog/extension/extensions-api-versions.json`) with the Rancher and dashboard sources on GitHub, and the two Rancher extension repositories (`internal/engine/catalog/extension/testdata/extension-repositories.golden.json`: addresses, branches, the edition each is offered on and the checkbox labels) with the dashboard at the version of each pinned oracle image (the labels at the newest); needs network access to github.com, curl, jq and git, and no Docker; runs weekly in e2e-fidelity.yaml |
| `make extension-sources-update` | rewrite that table after a new Rancher release (review the diff like the schema golden) |
| `make mcp-kinds` | compare the kind keys in `internal/engine/kinds/testdata/mcp-kinds.json` with `K8sKindsToGVRs` in `pkg/converter/grv.go` on the main branch of rancher/rancher-ai-mcp (a newer commit with the same map passes); needs network access to github.com, curl, git and Go, and no Docker; runs weekly in e2e-fidelity.yaml |
| `make mcp-kinds-update` | rewrite that fixture from the main branch of rancher/rancher-ai-mcp (review the diff like the schema golden; a key added to that map fails `TestConformsToMCPVocabulary` until it gets a row or an `mcpNotYetKinds` entry) |
| `make k3k-crd` | compare the k3k Cluster CRD, without its description fields, in `internal/engine/k3k/testdata/k3k.io_clusters.yaml` and the persistence modes in `internal/engine/k3k/testdata/k3k-persistence-modes.json` with the newest release of rancher/k3k (a newer release with the same files passes); needs network access to github.com and raw.githubusercontent.com, curl and git, and no Docker; runs weekly in e2e-fidelity.yaml |
| `make k3k-crd-update` | rewrite those two fixtures from the newest release of rancher/k3k (review the diff like the schema golden; a field or a value that a flag of `create k3k-cluster` writes and that is gone fails the tests of `internal/engine/k3k`) |
| `make admission-text-check` | check that the words of every admission text in `internal/clierr/admission.go` are written together, in order, in one string literal of the module that writes the text (`k8s.io/apiserver`, `k8s.io/kubernetes` or `k8s.io/pod-security-admission`), and that the words of each entry of `uidConflictWords` in the same file (the 409 texts Kubernetes sends when a uid precondition fails) are written together, in order, in one string literal of `k8s.io/apiserver`, all at the versions the Rancher commit of each pinned Rancher image requires and at the versions in this repository's `go.mod` (there `k8s.io/pod-security-admission` takes the version of `k8s.io/apiserver`; needs the Go module proxy; runs weekly in e2e-fidelity.yaml) |
| `make dev` | run the binary hermetically (temp config dir, file credential store) |

`make` with no target runs `ci` (the full pipeline).

Gotchas:

- **The source scans never come from the test cache.** `test/conformance`
  lists the repository's files through git, which Go's test cache does
  not see, so `scripts/test` runs it with `-count=1`.
- **The e2e suite is behind a build tag** - a bare `go test ./test/e2e/` silently runs
  nothing. Use `make e2e`.
- **Never run `bin/rancher` bare.** Use `make dev`, or prefix
  `RANCHER_CLI_CONFIG_DIR=$(mktemp -d) RANCHER_CLI_CREDENTIAL_STORE=file`. A bare
  run writes to the real OS keychain and config directory.
- **The fidelity oracle never runs on PRs.** `make e2e-fidelity` needs Docker and
  boots the pinned `rancher/rancher-server` image from the Rancher chart in a
  k3s container; CI runs it only on demand
  (`workflow_dispatch` on e2e-fidelity.yaml) or on its weekly schedule. The image
  pins (the oracle image with its chart and the k3s image of its node container,
  and the k3s downstream image it imports) live in `scripts/e2e-fidelity`;
  bumping any of them is a reviewed golden-regeneration change.
- **Upcoming Rancher minors get their own oracle.**
  `E2E_FIDELITY_MINOR=<major>.<minor>` (for example `2.17`) boots the
  newest build of a minor with no GA release yet:
  `rancher/rancher:v<minor>-head` once `release/v<minor>` exists, else
  `rancher/rancher:head` when its `CATTLE_SERVER_VERSION` is of that
  minor; anything else stops the run before boot. The downstream is the
  k3s that build names in `CATTLE_K3S_VERSION`. Both are resolved to
  digests and recorded in the state file. `E2E_FIDELITY_UPCOMING_IMAGE`
  and `E2E_FIDELITY_K3S_IMAGE` (each `repo:tag@sha256:<hex>`) override
  them; `E2E_FIDELITY_PRINT_IMAGES=1` prints the choice and boots
  nothing. `E2E_FIDELITY_UPCOMING_BOOT` is `container` (the default) or
  `helm`. With `helm` the run boots `rancher/rancher-server` (same tag rule)
  from the Rancher chart built from the same commit as the image, taken from
  the image's `org.opencontainers.image.revision` label, in a node container
  that runs the k3s `CATTLE_K3S_VERSION` names. An image override must then
  name a `rancher-server` image. The derived chart exists for head builds
  only: an override whose tag does not end in `-head` needs
  `E2E_FIDELITY_UPCOMING_CHART` (`<URL>@sha256:<hex>`, only with `helm`),
  which names another chart archive. A print with `helm`, without an image
  override, also stops when `rancher/rancher` and `rancher/rancher-server`
  of that tag are built from different commits. Each minor has its own port,
  subnet, containers and state root from the slot table in
  `scripts/e2e-fidelity`; a minor with no
  row is refused. It runs the boot smoke; with `E2E_FIDELITY_DRIFT=1` it
  also compares every probe that runs on that minor with the community
  goldens, lists the probes whose `MaxMinor` is older than that minor as not
  checked, and writes a report (exit 0 clean, 3 differences, 5 the oracle
  container stopped, any other code a boot or harness failure), matching
  differences against
  `internal/testrancher/fidelity/testdata/upcoming/v<minor>.json`.
  `E2E_FIDELITY_UPCOMING_IMAGE`, `E2E_FIDELITY_K3S_IMAGE`,
  `E2E_FIDELITY_PRINT_IMAGES=1`, `E2E_FIDELITY_UPCOMING_BOOT`,
  `E2E_FIDELITY_UPCOMING_CHART` and `E2E_FIDELITY_DRIFT` are refused
  without `E2E_FIDELITY_MINOR`.
- **Every pin in `scripts/e2e-fidelity` names its boot.** `ORACLE_BOOT` and
  `PRIME_ORACLE_BOOT` sit beside their image lines; each is set to `container`
  (one `docker run` of the single-container image) or `helm` (a k3s container
  with the Rancher chart installed). A `helm` pin also names `<PREFIX>_CHART`
  (archive URL and sha256) and `<PREFIX>_LOCAL_K3S_IMAGE` (the k3s image of the
  node container). An image of the `rancher-server` repository is always
  `helm`, and the image of a `helm` pin is always a `rancher-server` image. A
  `helm` pin's chart is the Rancher chart of the same version as the image's
  tag, and its node container runs the k3s the image's `CATTLE_K3S_VERSION`
  names. The community pin is `helm`; the Prime pin is `container`. A guard
  test in `internal/testrancher/fidelity` reads the pins and fails when:
  - a pin has no boot line, or its boot is not `container` or `helm`;
  - a `helm` pin lacks its chart or the k3s image of its node container, or a
    `container` pin has either;
  - a `helm` pin's chart version differs from its image tag;
  - a `helm` pin's image is not a `rancher-server` image, or a `rancher-server`
    image is not `helm`.

  The script checks two more at boot, before it removes anything: the chart's
  `appVersion` against the image's `CATTLE_SERVER_VERSION` (`helm_check_chart`),
  and the tag of the node container's k3s image against the image's
  `CATTLE_K3S_VERSION` (`helm_prepare`).
  `testdata/install/v2.15.json` keeps the differences a `helm` boot of v2.15
  showed against the goldens recorded under `container`; its entries are
  checked for format and probe names only.
- **The downstream fidelity axis rides on `make e2e-fidelity`.** The oracle
  imports a pinned `rancher/k3s` container on every boot and exports
  `E2E_FIDELITY_DOWNSTREAM`, so probes marked `Downstream: true` (family
  `access-downstream`) record and verify against the pinned image like
  every other family. `scripts/e2e-fidelity-downstream` (and its `-update`
  twin) compares a Rancher you run yourself, with its own downstream
  cluster, against the same goldens: `E2E_FIDELITY_URL`,
  `E2E_FIDELITY_ADMIN_TOKEN`, `E2E_FIDELITY_CACERT` (a PEM, or the literal
  `system` to trust your OS root store), `E2E_FIDELITY_DOWNSTREAM` (the
  cluster id). It never runs the catalog write probes, which install charts:
  they run only on a pair `scripts/e2e-fidelity` booted or kept. Of the two,
  only the failing install on the downstream is in its test set, and the
  comparison lists that probe as not checked. Never on PRs.
- **A test the Windows jobs run takes no recovered hardware fault.** On
  Windows a fault the runtime recovers from (a nil dereference that `fmt`
  catches) can corrupt memory on some hosts. The Linux job `fault-check`
  runs the Windows jobs' commands without `-race` under strace and fails on a
  fault with no row in `.github/fault-allowlist`; a change to a Windows job's
  tests is made in `fault-check` too. A run that strace stops with an error
  on a failed ptrace request (the kernel then kills the traced program) is
  repeated once when its log holds no fault; `scripts/fault-check` prints a
  note for each repeat, as a GitHub Actions warning too. Locally on Linux:
  `FAULT_LOG_DIR=$(mktemp -d) GOFLAGS=-exec=$PWD/scripts/fault-trace go test
  -count=1 <package>`, then `FAULT_LOG_DIR=<that dir> scripts/fault-check`;
  on macOS `dlv trace --exec <test binary> '^runtime\.sigpanic$' --
  -test.count=1`. It cannot see `_windows.go` files or tests that skip on
  Linux. Production code formats the name of a Kubernetes object, never the
  object or a value that contains one (`%T` and `%p` are fine), because a nil
  dereference in the String method of such a value is one that `fmt` catches;
  `TestNoProductionCodeFormatsAKubernetesObject` in test/conformance asserts
  it for each operating system the release builds.

## Invariants - do not break these

- **The surface describes itself.** `rancher schema` emits a versioned manifest of
  every command and flag, golden-tested at
  `internal/cli/testdata/schema.golden.json`. A surface change fails the build
  until you regenerate the golden on purpose:
  `go test ./internal/cli/ -run TestSchemaManifestGolden -update`. Unexpected drift
  is a signal, not noise. COMMANDS.md's surface facts (the counts paragraph, the
  Commands table) are conformance-tested against the schema manifest - a failure
  there means update COMMANDS.md, not the test.
  A surface change also needs the help, parse and completion goldens regenerated
  on purpose (`go test ./internal/cli/ -run
  'TestHelpGolden|TestParseGolden|TestCandidatesGolden' -update`); review that
  diff like the schema golden's.
- **The surface follows SURFACE.md.** A new or changed command, flag or argument
  follows the rules in [`SURFACE.md`](SURFACE.md); if it cannot, the same commit
  changes the rule, its test and every command the rule covers. A rule with a
  test names it. The tests in `internal/cli/surfaceconventions_test.go` each
  have an allowlist: a row, with a reason, for each flag, argument or command
  that does not follow the rule.
- **The behavior follows BEHAVIOR.md.** A new or changed command follows the
  rules in [`BEHAVIOR.md`](BEHAVIOR.md) for what it does and returns; if it
  cannot, the same commit changes the rule, its test and every command the rule
  covers. Every rule has the tests that check it and the allowlists that those
  tests read: a row, with a reason, for each command or call that does not
  follow the rule. `TestBehaviorRulesHaveTestsThatExist` checks that each test
  and allowlist of a rule exists, and that each allowlist that a test of the
  rule reads and that has the words of an allowlist in its name is on the rule.
- **One safety pipeline for every mutation.** Server-side dry-run → an `Effect` →
  explicit gates (`--apply`, `--yes` for destructive, `--allow-deprecated`) →
  execute. An update is bound to its preview by the resourceVersion of the
  object it read, when the object has one. A delete in this pipeline is bound
  to its preview by a precondition the server checks: a resourceVersion, or the
  uid from the dry-run response when the Kubernetes authorizer refuses
  (HTTP 403) permission to get the object. The Effect of a delete with a uid
  precondition has `uid`, no `resourceVersion`, `conflictDetection: false`
  and a warning that says so. The cluster client refuses a delete that is not
  a dry run and has neither precondition, before any request
  (`TestEveryDeleteIsBoundByAPrecondition` in
  `internal/cli/deleteprecondition_conformance_test.go`, which also runs
  every path that deletes a token the CLI recorded); every DELETE request to
  Rancher or Kubernetes is sent by that client, by the Norman cloud
  credential client or by a file the Local rule below lists
  (`TestEveryDeleteIsSentByTheProviderOrIsListed`);
  for a delete through the cluster client, only the authorizer's refusal of
  the read selects the uid precondition
  (`TestTheUIDPreconditionIsChosenOnlyByTheAuthorizersRefusal`,
  `TestEveryDeleteDeletesAnObjectTheCallerCannotGet`). A token that the CLI
  deletes with another token's bearer is bound by its uid instead, and a token
  with no recorded uid is never deleted with another token's bearer
  (`TestRevokeTokenIsBoundByItsOwnBearerOrItsUID`,
  `TestEveryTokenRevokeCallHasABearerRow`). A command cannot weaken
  its own gates. The exceptions: a Rancher action the CLI previews from
  server reads (`app install`, `app upgrade`, `app uninstall`,
  `extension install`, `extension upgrade`, `extension uninstall`, and
  `node drain` and `node stop-drain` for a caller without access to Rancher's
  local cluster), and the cloud credential writes through Norman
  (`create cloud-credential`, `patch cloud-credential`,
  `delete cloud-credential`), and `cluster upgrade` and
  `cluster set-upgrade-strategy` of an imported cluster through Norman, for a
  caller that the local cluster's proxy refuses, carry no precondition the
  server checks and say so in the Effect (`previewSource: serverReads`); the
  patch and delete Effects of a cloud credential and the Effects of the two
  cluster commands carry the `resourceVersion` that the preview read, and
  `--apply` reads the object again before it writes; every other mutation
  sets `previewSource: serverDryRun`. The two cluster commands take the Norman
  path only after an access review on the local cluster allows the update.
- **A Local command writes to the server only objects the CLI created for its
  own use and can prove it created.** Anything else is a resource mutation and
  goes through the gated pipeline (`rancher delete token <name> --apply --yes`).
  Proof is the provenance plus `tokenRef` the CLI recorded at creation, and a
  bearer `usableBearer` binds to that ref. The revoke entry points are called
  only from the files `TestTokenRevokesOnlyFromTheFilesThatMayDeleteTokens`
  (test/conformance/revokecallers_test.go) lists.
- **A resource is a reviewed table row.** Add a kind to `internal/engine/kinds`;
  get/patch/delete are generated from it. Reach for bespoke code only when a row
  cannot express it.

## Conventions

- `docs/` is gitignored - never stage anything under it.
- **Commits:** sentence-style subject, no Conventional-Commits prefix. The
  body has two or three short paragraphs: the prior behavior, the change
  and, when it applies, how the change was checked. It describes behavior
  and has no list of files, functions or tests. A sentence has one fact and
  at most 25 words. History is linear - no merge commits.
- **No attribution.** Nothing names an assistant, model, or automated tool as
  an author or contributor: not in source, docs, reviews, generated artifacts,
  or commit messages (no Co-Authored-By or similar trailers). Dependency
  bots (Renovate, Dependabot) are the exception: their trailers stay.
- **Tests:** testify; a real server (`httptest`) or dependency injection over
  mocks; any test touching keyring code calls `keyring.MockInit()` first. Never
  string-match rendered JSON - decode the envelope and assert on fields.
  Error substrings: `require.ErrorContains(t, err, ...)`, never
  `assert.Contains(t, err.Error(), ...)` (a source-scan test enforces
  this); the negative form `NotContains(t, err.Error(), ...)` is the
  sanctioned spelling - testify has no ErrorNotContains. A test that
  starts a process sets its Env from `testfs.EnvWithoutGit()` (or a list
  written in the test), never from `os.Environ()`: git sets `GIT_*`
  variables for a hook, and the guard in
  `test/conformance/testenvironment_test.go` refuses a start that can
  inherit them.
- **Comments are self-contained.** A comment states a constraint the
  code can't show - never its provenance. No references to design
  docs, reviews, rounds or findings, handoffs, recordings, tasks, or
  commit hashes; a reader with only the repo must get the full
  meaning (test/conformance/planningrefs_test.go enforces this).
  Test doc-comments say "asserts", never "pins": "pin" is
  reserved for the credential-store and CA pin features and for
  dependency pins (images, tools, modules).
- **Descriptions:** operator-facing help is terse and plain; the schema `desc`
  carries the fuller, precise wording. Keep internal jargon out of both:
  plain verbs (create/generate - never "mint", in identifiers and comments
  as well as user-facing text; the token a login creates for storage is
  "the derived token"), no coined terms; for anything Kubernetes or
  Rancher names, use their term (the API field name or their docs'
  phrase) and never a synonym of our own. Established internal vocabulary
  (probe, seam, envelope) lives in code and comments only.
- **Plain spelling, one dash.** Normal spelling everywhere ("facade",
  never an accented letter) and the ASCII hyphen for every dash: `word -
  word` for an aside, `5-7` for a range; no em-dash or en-dash. In
  monospace source and CLI output the three dashes look the same, and the
  hyphen is the plain-text convention. Decorative characters (the middle
  dot, arrows, the ellipsis) are fine. A source-scan test enforces the
  rule; runtime text from users and servers is rendered verbatim and is
  out of its scope.
- **Completion ships with the surface.** A change that adds or alters a
  value-taking flag or argument includes its shell completion (static enum
  or live fetch) and completion tests in the same change. A suggestion must
  be valid verbatim - never offer a value the command would reject or
  resolve ambiguously.
- **Modern Go for the pinned toolchain.** `t.Context()` over
  `context.Background()` in tests, and current stdlib idioms (`slices`,
  `maps`, `strings.Cut*`/`SplitSeq`, `errors.AsType`, `sync.OnceValue`,
  `WaitGroup.Go`, and so on) elsewhere. New code is always written to the
  current idiom - never matched down to a stale one already in the file.

## Cutting a release

- A maintainer pushes the release tag, after a rehearsal of the same commit and tag (the next two bullets).
- A rehearsal comes first: the run of `release.yaml` that builds the release assets of a main commit before the tag
  exists. Start it by hand on main with `gh workflow run release.yaml --ref main -f tag=<tag>`. After zizmor,
  `make validate` and `make e2e`, it builds and attests the assets and keeps them, with `SHA256SUMS`, as workflow
  artifacts for 30 days. It creates no tag and no release.
- Install and run the assets of the rehearsal on every supported platform, and fix main until they pass; each fix gets
  a new rehearsal. The artifact does not keep the executable bit.
- Pushing a tag `vX.Y.Z` or `vX.Y.Z-{alpha|beta|rc}.N` on a commit that is already on main and was rehearsed
  (`scripts/check-release-tag <tag>` checks the format first) runs `.github/workflows/release.yaml`:
  zizmor on the tagged commit, then `make validate` and `make e2e`, then the build. The run stops before the draft
  unless the build's `SHA256SUMS` equals the one of the rehearsal of the same commit and tag; with no rehearsal of
  that commit and tag it fails, and the tag has used its number. After the check come the attestations and a draft
  release that holds every asset, with the tag as its title. No release is published yet.
- Review the draft in the GitHub UI: the assets and `SHA256SUMS`. Paste the reviewed notes into the draft, in the UI or
  with `gh release edit <tag> --notes-file <file>`, before publishing: watchers' notifications and the releases feed
  carry the body as it is at publish.
- Publish with `gh release edit <tag> --draft=false --prerelease=false --latest` (or in the UI). A draft for a tag
  with a suffix starts as a pre-release; the command publishes it as not a pre-release and as the latest release.
- Then update the milestones; a milestone's title is its release tag. Create the milestone of the next planned tag
  when it does not exist (`gh api 'repos/rancher/rancher-cli/milestones?state=all&per_page=100' --jq '.[].title'`
  lists them; `gh api repos/rancher/rancher-cli/milestones -f title=<next-tag>` creates one). Move every open issue
  still in the milestone `<tag>` to the milestone `<next-tag>` (`gh issue list --milestone <tag> --limit 500 --json
  number --jq '.[].number'`, then `gh issue edit <n> --milestone <next-tag>` for each) and report the moved issues to
  the maintainer who cut the release; the published notes stay as they are. Close the milestone `<tag>` (`gh api -X
  PATCH repos/rancher/rancher-cli/milestones/<number> -f state=closed`; `gh api
  'repos/rancher/rancher-cli/milestones?state=all&per_page=100' --jq '.[] | select(.title=="<tag>") | .number'`
  prints the number).
- After publishing, the title and notes can still be edited; the release cannot return to a draft. Assets cannot be
  added or changed, and a bad release is fixed only by a new version. `scripts/release-upsert` refuses to upload to a
  published release. Deleting a published release does not free its tag name: GitHub refuses a new release with that name.
  Immutable releases are on for the repository: once a release is published, GitHub locks its assets and its tag.
- Never move, delete and push again, or reuse a pushed tag. A failed cut uses up its number.
- A run that fails before publishing: re-run the failed jobs when the cause is a flake (the upload to the draft is
  idempotent). Otherwise delete the draft and the tag, fix on main, and cut the next number. A re-run of the tag run
  compares with the rehearsal again and passes only while the artifacts of the rehearsal exist.

## Knowledge graph (graphify)

The repo can carry a local knowledge graph at `graphify-out/` (gitignored,
per-machine). It is optional; grep and Read are the first tools for code
questions.

- To list the callers of one named function, run
  `graphify explain "<exact symbol>"` when `graphify-out/graph.json`
  exists; it answers quickly. The list also includes test callers and
  misses calls made through a function value; confirm it with grep
  before a change relies on it.
- For other code questions grep and Read give the same answers,
  faster. Free-text `graphify query` and `graphify path` are not
  recommended: `query` returns mostly test files, and `path` found no
  route in the cases tried.
- `graphify-out/GRAPH_REPORT.md` is optional reading for a broad view of the
  architecture.
- After modifying code, run `graphify update .` to keep the graph current
  (AST-only, no API cost).

## Before claiming done

- `make validate` passes (the pre-commit gate).
- `make e2e` before merging anything that touches the command surface.
- Cross-compile `GOOS=windows` and `GOOS=linux` before merging platform-adjacent
  changes.
