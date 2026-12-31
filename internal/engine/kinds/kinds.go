// Package kinds is the single source of kind knowledge for generic verbs:
// canonical MCP-vocabulary keys (conformance-tested against rancher-ai-mcp's
// converter table), CLI-facing names/aliases, GVRs, scope, deletability,
// contract/stability bindings for GENERATED ops, and table projections.
package kinds

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
)

type Scope string

const (
	Management Scope = "management" // served by the management cluster ("local")
	Downstream Scope = "downstream" // served by a --cluster target
)

type Column struct {
	Header string
	Path   []string // unstructured.NestedString path; empty = metadata.name
	// AltPaths are fallback NestedString paths tried in order when Path
	// (and earlier alternates) yield no non-empty string - the first
	// non-empty value renders. Lets one column project a field that lives
	// under different keys per object (crtb/prtb MEMBER: userName |
	// groupPrincipalName | userPrincipalName).
	AltPaths [][]string
	// Bool marks the leaf boolean-typed: an absent field renders "false"
	// instead of blank, because an omitempty bool (e.g. NodeDriverSpec's
	// builtin) drops its false value from the wire entirely. Unmarked
	// (string-typed) columns keep rendering absent fields blank.
	Bool bool
	// Default, when non-empty, renders when Path (and AltPaths) yield
	// nothing - for fields whose ABSENCE means a non-blank value, e.g.
	// User.enabled is an omitempty *bool whose nil means true. Mutually
	// exclusive with Bool (both are absent-fallbacks; Bool is the
	// false-when-absent special case).
	Default string
	// Join marks Path as naming a string-ARRAY field: every element
	// renders comma-joined in server order (e.g. User.principalIds).
	// Deliberately not "first element": Rancher's server code treats
	// principal order as meaningless - every consumer scans the whole
	// slice - so projecting one index would assert an ordering contract
	// the server never made. Mutually exclusive with Bool and Condition;
	// AltPaths are not consulted.
	Join bool
	// Condition, when set, derives the cell from the status.conditions
	// entry of this type instead of Path/AltPaths (which are ignored):
	// status True renders the type name ("Ready"), False renders
	// "Not<Type>" ("NotReady"), anything else renders verbatim
	// ("Unknown") - the kubectl node-STATUS idiom. An absent condition -
	// or a degenerate entry with no status - renders blank: nothing is
	// fabricated. Exists because Rancher's Norman-computed status.state
	// never appears on raw CRD reads.
	//
	// Condition types are CamelCase by k8s convention (e.g. "Ready",
	// "DiskPressure"); the "Not" prefix rendering depends on this.
	// validateKinds rejects any value whose first rune is not uppercase.
	Condition string
	// Wide marks the column secondary: -o table omits it, -o wide includes
	// it (after every non-Wide column, in declaration order). Orthogonal to
	// every projection mode above - any column, whatever its axis, may
	// carry Wide.
	Wide bool
	// Count names the path to a map or slice field; the cell renders its
	// length: absent → blank, present-but-empty → "0" (a real count, never
	// fabricated). Covers configmap/secret DATA, serviceaccount SECRETS.
	// Mutually exclusive with Path, AltPaths, Bool, Default, Join, and
	// Condition - validateKinds enforces.
	Count []string
}

// NamespacePolicy decides namespace semantics and flag generation for a
// kind. Scope decides WHICH cluster serves the request; Policy decides how
// the namespace is chosen. The two are orthogonal.
type NamespacePolicy string

const (
	// NSNone: cluster-scoped resource - no namespace flag.
	NSNone NamespacePolicy = "none"
	// NSCluster: the namespace IS a cluster id (project,
	// clusterroletemplatebinding) - --cluster flag, resolved via
	// ResolveCluster, required for named ops; client is management.
	NSCluster NamespacePolicy = "cluster"
	// NSWorkspace: management-plane namespace with a default (fleet,
	// provisioning, CAPI kinds - all default fleet-default) - --namespace
	// flag with DefaultNamespace fallback, NO --cluster; client is management.
	// The value is a Fleet workspace unless the row says otherwise in
	// NamespaceDesc (bundledeployment: the cluster namespace of a Fleet
	// cluster; for a cluster Rancher does not provision, etcd-snapshot: the
	// cluster's id, the CAPI kinds: the namespace the CAPI cluster was created
	// in, and uiplugin: the namespace where Rancher installs extensions).
	NSWorkspace NamespacePolicy = "workspace"
	// NSPlain: ordinary namespace - --namespace flag, required for named
	// ops; --cluster routes when Scope is Downstream. A Management NSPlain
	// kind lives on the local cluster and describes its --namespace in
	// NamespaceDesc: projectroletemplatebinding in a project's backing
	// namespace (ProjectBackingNamespace), clusterregistrationtoken in the
	// namespace named by the cluster's id.
	NSPlain NamespacePolicy = "plain"
)

// operationStalledRemedy is the StalledRemedy of the operation row: the command
// that shows the app of the Helm release the operation ran for, read from the
// operation's status.releaseName and status.namespace. It gives no command
// when one of them or the typed cluster is empty: get app requires --cluster.
func operationStalledRemedy(obj *unstructured.Unstructured, cluster string) (clierr.Command, bool) {
	release, _, _ := unstructured.NestedString(obj.Object, "status", "releaseName")
	ns, _, _ := unstructured.NestedString(obj.Object, "status", "namespace")
	if release == "" || ns == "" || cluster == "" {
		return clierr.Command{}, false
	}
	return clierr.NewCommand("get app").Arg(release).FlagValue("--cluster", cluster).FlagValue("--namespace", ns), true
}

type Kind struct {
	Key              string   // canonical MCP-vocabulary key ("managementcluster")
	Name             string   // CLI-facing singular ("cluster")
	Aliases          []string // plural/short forms
	GVR              schema.GroupVersionResource
	Policy           NamespacePolicy // namespace semantics + flag generation
	DefaultNamespace string          // NSWorkspace fallback, shown in --namespace's description ("" elsewhere)
	K8sKind          string          // manifest `kind:` value ("Deployment") - consumed by parity branch 2 reverse lookup
	Scope            Scope
	Deletable        bool // false = no generic delete generated (clusters, nodes)
	// NoDeleteReason states, for a Deletable: false row, why generic delete
	// is absent - surfaced by `rancher schema`. "" renders a plain
	// "not available". Meaningless on Deletable: true rows; leave empty.
	NoDeleteReason string
	// NoPatchReason, when non-empty, makes the generated patch always fail
	// with a VALIDATION error before any request, with this text as the
	// reason; `rancher schema` shows it as the verb's note. The command keeps
	// its flags, says in its usage and description that it is refused, and
	// offers no candidates when completing. "" generates the ordinary patch.
	// A row that also has a patch override makes the CLI fail at startup.
	NoPatchReason string
	Sensitive     bool // patch on this kind is Destructive (parity branch 2)
	// WaitDefault is the --for expression --wait or --timeout alone applies;
	// "" = no default (--wait or --timeout alone rejects) - an explicit --for
	// is honored regardless. Set only for kinds where the expression is
	// grounded in a real, well-known status.state/status.conditions shape;
	// when in doubt, leave empty.
	WaitDefault string
	// WaitFailsOnStalled marks the kind's controller as kstatus-conformant and
	// gates BOTH consequences: the Stalled=True fail-fast (abort the wait even
	// when the awaited condition reads satisfied - Fleet sets Ready=True
	// alongside Stalled=True on a failed GitRepo clone) AND the fresh-success
	// advisory warning (freshSuccessWarning), AND the generation staleness gate
	// (settled). Opt-in per row because not every controller treats Stalled as
	// terminal; set it only where the kind's controller is known to use kstatus
	// abort semantics. Six condition=Ready rows (provisioningcluster,
	// capicluster, capimachine, capimachineset, capimachinedeployment,
	// k3kcluster) are candidate beneficiaries of the fresh-success advisory but
	// stay unset deliberately: their controllers are unvetted for kstatus
	// semantics and no birth-window race has been observed on them. A future
	// kind wanting only one of the gated behaviours would need a new axis.
	WaitFailsOnStalled bool
	// WaitFailsOn lists condition types that end a wait with a failure when the
	// object reports one with status True: the object reached an end state
	// that the awaited condition will never follow. It is independent of
	// WaitFailsOnStalled. A type the caller waits for with --for is not a
	// failure. No entry is empty.
	WaitFailsOn []string
	// StalledRemedy, when set on a row with WaitFailsOnStalled, writes the
	// command that shows why a wait stopped on Stalled=True; the error of that
	// wait carries it as its hint. It is for a kind whose Stalled message does
	// not say why. obj is the observed object and cluster is --cluster as the
	// user typed it ("" when none). It returns false when obj or cluster lacks
	// a value the command needs, and then the error carries no command. The
	// command it returns is built with clierr.NewCommand, which leaves out a
	// value that cannot be printed.
	// Every row with WaitFailsOnStalled sets this or is listed with its reason
	// in the guard test of this package.
	StalledRemedy func(obj *unstructured.Unstructured, cluster string) (clierr.Command, bool)
	// DeleteCascadeWarning, when non-empty, is appended to the generic
	// delete's Effect warnings: a plain statement of what the server removes
	// beyond the named object. Advisory only, never a gate (Destructive
	// already forces --yes). Bespoke delete overrides carry their own text.
	DeleteCascadeWarning string
	// CreateWarning, when non-empty, is appended to the Effect warnings of
	// `create resource` for a manifest of this kind: what the server's
	// controller does once the object exists, which the dry-run cannot show.
	// Advisory only, never a gate.
	CreateWarning string
	// CreatedBy, when non-empty, says what creates the objects of this kind
	// (a Kubernetes, Rancher, Fleet or Cluster API component) and, for a
	// setting or feature flag, that patch changes one: the note of the
	// kind's create entry in the schema manifest starts with it, before the
	// command that creates one from a manifest. A row with
	// NoCreateViaManifest cannot set it: its refusal says what creates the
	// objects.
	CreatedBy string
	// CreateNotReversible, when true, makes `create resource` report the
	// create as not reversible: deleting the object it creates does not undo
	// what its controller does once the object exists. A row with
	// NoCreateViaManifest cannot set it, because it has no create.
	CreateNotReversible bool
	// ObjectChecks, when set, holds the checks a row's create, patch and
	// delete run on the object before any request that changes it. The
	// generated patch and delete run them; an override of either verb for the
	// row must build its command with resources.NewPatch or resources.NewDelete
	// so it still does (the build of the command tree refuses a row whose
	// override does not).
	ObjectChecks *ObjectChecks
	// Completable marks this kind as eligible for live name completion.
	// Deny-by-default: a new row gets no completion until this is explicitly set.
	// Secrets and cloud-credentials are never set.
	Completable bool
	Binding     safety.Binding
	Columns     []Column // extra table columns beyond NAME
	// GetDesc, when non-empty, is the description of the generated get (help
	// and the schema's desc): what a reader of the table needs to know that
	// the columns alone do not say.
	GetDesc string
	// DeleteDesc, when non-empty, is appended to the description of the
	// generated delete (help and the schema's desc): what a reader needs to
	// know about this kind's delete that the generic text does not say.
	// Only a Deletable row may set it.
	DeleteDesc string
	// PatchDesc, when non-empty, is the description of the generated patch in
	// the schema: what a reader needs to know about this kind's patch that
	// the generic text does not say. A row with NoPatchReason may not set it.
	PatchDesc string
	// DeleteNeedsGet, when non-empty, is why the generated delete of this
	// kind needs get on the object: when the authorizer refuses the GET, the
	// delete returns that refusal with the hint that names get and sends no
	// delete. Without it, when the authorizer refuses the caller permission to
	// get the object, the delete sends a uid precondition from the response to
	// the dry-run delete. Only a Deletable row may set it.
	DeleteNeedsGet string
	// ServerTable marks a kind whose text tables (the default format,
	// table and wide) come from the cluster's API server, as kubectl's do:
	// get asks for the server's Table and shows its columns and cells, so
	// the row carries no Columns, and the server's answer is shown as it
	// is, so the row carries no SystemFilter or RedactPaths either. A row
	// that also sets SteveReadOnForbidden has a table builder (SteveTable):
	// when the server refuses the Table request, it writes the same columns
	// and cells from the objects the Steve API returns.
	ServerTable bool
	// RedactPaths lists dot-path field paths (each as a []string key sequence)
	// hidden from every serialized representation - list/get JSON/YAML output,
	// the result of a create or patch, and diff From/To entries - because they
	// carry live credentials. The root-level token field on
	// management.cattle.io/v3 Token is the canonical example. Hiding is removal
	// in JSON/YAML output (get and mutation results) and "<redacted>" in diff
	// entries. A "*" segment is a wildcard: it matches any one segment of
	// an object path. {"spec", "targets", "*", "helm", "values"} hides the
	// values of every target.
	RedactPaths [][]string
	// RedactReferences hides every string value that starts with exactly
	// "cattle-global-data:" (case-sensitive, colon included). It hides the
	// value wherever it sits in the object, in get output in every format and
	// in table cells. Rancher stores such a string, the namespace and name of a
	// Secret, in a field whose value it moved into that Secret. This package
	// calls it a reference. Map keys, numbers, booleans and null are never
	// tested; a value with the prefix in another letter case, or a reference
	// inside longer text, is shown. A --wait or --for message prints the
	// condition message or status.transitioningMessage the server sent, and
	// RedactReferences does not apply to it. A row with ServerTable cannot set
	// it.
	RedactReferences bool
	// NoCreateViaManifest, when non-empty, prevents `create resource` from
	// accepting a manifest whose resolved kind matches this row. The value is
	// surfaced as the error hint. Use it for kinds whose creation must go
	// through a higher-level command that handles key generation, lifecycle
	// derivation, or other invariants that a raw manifest write cannot satisfy.
	NoCreateViaManifest string
	// SetsCreatorID marks a kind whose create sets the creator annotation
	// before the dry-run: `create project` and `create resource` call the
	// projects package's SetCreatorID for it.
	SetsCreatorID bool
	// SystemFilter, when set, marks objects matching it as system-managed:
	// LIST hides them by default (announced via a warning and reversible
	// with the generated --include-system flag); a NAMED get always
	// returns the object, and a typed --include-system on a named get is
	// rejected as VALIDATION, never silently ignored.
	// Matching: any element of the string array at Path has Prefix.
	// Independent of the Columns axes: it filters rows, not cells.
	SystemFilter *PrefixFilter
	// UserLabel, when set, is the label whose value is the id of the user an
	// object belongs to; Rancher sets it on every object of the kind and lists
	// a user's objects by it. The generated get then takes --user, which
	// lists the objects whose label has that value, and inspect user lists a
	// user's objects of the kind the same way. validateKinds accepts it only
	// on a Management row with no namespace and no ServerTable.
	UserLabel string
	// Capability is this kind's capability requirement (the zero value means
	// none). Declared once here; get/patch/delete each copy it into their own
	// Descriptor so the manifest, help, and runtime pipeline cannot drift.
	Capability runtime.CapabilityRequirement
	// Handle is set on a kind whose positional argument is the object's id
	// while users know the object by another field (a username, a display
	// name): the generated get, patch and delete name the argument Handle.Arg
	// and, on a miss, look the typed text up in Handle.Lookup. Nil for a kind
	// whose name is what users type.
	Handle *Handle
	// ArgDesc is the schema description of the generated verbs' positional
	// argument. Set on every Handle row and on the management cluster, whose
	// argument takes an id or a display name and has no Handle.
	ArgDesc string
	// ProjectBackingNamespace marks a Management NSPlain row whose objects
	// live on the local cluster in a project's backing namespace: the
	// project's status.backingNamespace, or the project id when that is empty.
	// The generated get, patch and delete then take --cluster and --project
	// and read the namespace from the project; --namespace names it directly.
	// validateKinds rejects the field on any other row.
	ProjectBackingNamespace bool
	// NamespaceDesc is the description of the generated --namespace flag of a
	// Management row. A plain row sets it: its value is the id of the cluster a
	// cluster registration token belongs to, or a project's backing namespace. A
	// workspace row sets it only when its objects can be outside a Fleet
	// workspace (bundledeployment: the cluster namespace of a Fleet cluster;
	// etcd-snapshot and the CAPI kinds; uiplugin: the namespace where
	// Rancher installs extensions); otherwise the flag is described as a
	// Fleet workspace with DefaultNamespace. One backtick pair marks the
	// placeholder. validateKinds rejects the field on a row that is not
	// Management with a plain or workspace namespace.
	NamespaceDesc string
	// SteveReadOnForbidden is set on a row whose generated get, when the
	// Kubernetes API responds to it (a list or one object) with 403, reads the
	// same list or object through the Steve API as the caller. Rancher gives a
	// member or owner permission to get some objects by name but not to list
	// them (a cluster, a project, a provisioning cluster and the objects that
	// belong to it, such as its etcd snapshots, and the namespaces of a
	// project), and the Steve API lists what the caller has permission to
	// get. A row may also set it when Rancher's proxy to the local cluster
	// refuses the kind to a caller who cannot get the local cluster, while
	// Rancher's RBAC allows list and get (the management nodes, settings,
	// features and role templates). Any other error is returned unchanged,
	// and a refusal from Steve returns the Kubernetes API's error.
	//
	// A Management row reads the Steve API of the local cluster, and its name
	// completion lists the objects through the Steve API for every caller. The
	// namespace row, the one downstream row that sets it, reads the Steve API
	// of the typed cluster (/k8s/clusters/<id>/v1), and its name completion
	// lists through the Kubernetes API first and reads Steve only after a 403.
	// Only a Management row with a Steve reader, and the namespace row, may set
	// it; a test in this package lists both kinds of row and asserts which of
	// them set it.
	SteveReadOnForbidden bool
}

// ObjectChecks are the checks a row runs on an object before its create,
// patch or delete reaches the server. Each field is optional. A check reads
// only the object it is given and makes no request; a check that needs a read
// belongs to the command that wires it (see resources.CreateCheck).
type ObjectChecks struct {
	// Create checks the object a manifest creates, after the manifest's
	// namespace has been routed and before the server dry-run.
	Create func(obj *unstructured.Unstructured) Verdict
	// Patch checks a patch: orig is the object as fetched and patched the
	// object with the patch applied, before the server dry-run.
	Patch func(orig, patched *unstructured.Unstructured) Verdict
	// Delete checks the object as fetched before the delete. A row that sets
	// it must be Deletable.
	Delete func(obj *unstructured.Unstructured) Verdict
}

// Verdict is the result of one object check. A non-empty Refusal stops the
// command with a VALIDATION error carrying it, and no request that changes
// the object follows. Warnings are shown in the preview.
type Verdict struct {
	Refusal  string
	Warnings []string
}

// Handle names the positional argument of a kind whose users do not type the
// object's id, and the fields they type instead.
type Handle struct {
	// Arg is the positional argument's name in help and the schema ("id").
	Arg string
	// Lookup lists the fields a user knows the object by. Two contracts
	// hold for every row:
	//   - a candidate is named by the last non-empty field of its object in
	//     Lookup order; the field that reads best as a name is listed last;
	//   - a project row is matched through the project lister on the
	//     project's display name, and its message uses the first label; its
	//     Path serves the guard and help only.
	// Completion also describes each id with every Lookup field, in order
	// (DescriptionPaths): a field added here shows in those descriptions.
	Lookup []HandleField
}

// HandleField is one field of an object that a user may type in place of
// its id.
type HandleField struct {
	Path  []string // field path in the object, e.g. {"spec", "displayName"}
	Label string   // plain name in messages, e.g. "display name"
}

// PrefixFilter marks objects whose string-array field at Path carries an
// element with the given Prefix as system-managed. Matching is PER ELEMENT:
// each element is string-asserted independently and a non-string element is
// skipped, never fatal - matching Rancher's own transformer, which casts
// each principalIds element independently and continues past failed casts.
type PrefixFilter struct {
	Path   []string // string-array field, e.g. principalIds
	Prefix string   // e.g. "system://"
	Label  string   // singular noun for warnings/desc, e.g. "system account"
}

// Matches reports whether obj, an object as decoded from JSON, carries
// an element with the prefix in the string array at Path. A missing or
// non-array field never matches; each element is string-asserted on its
// own and a non-string element is skipped, never fatal - the rule
// Rancher's user-store transformer applies to principalIds. A nil filter
// matches nothing: the kind has no system accounts.
func (f *PrefixFilter) Matches(obj map[string]any) bool {
	if f == nil {
		return false
	}
	var cur any = obj
	for _, key := range f.Path {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		cur = m[key]
	}
	values, ok := cur.([]any)
	if !ok {
		return false
	}
	for _, v := range values {
		if s, ok := v.(string); ok && strings.HasPrefix(s, f.Prefix) {
			return true
		}
	}
	return false
}

// Plural returns the English plural of a lowercase kind name. Sibilant endings
// take -es, a consonant followed by -y takes -ies, everything else -s. Used
// for the alias-invariant check in validateKinds, by hintToken's fallback, and
// by external callers that need a plain plural form without registering a kind
// (e.g. get's Usage string). Identical semantics to the former resources.plural,
// which is now removed - this is the canonical single copy.
func Plural(name string) string {
	switch {
	case strings.HasSuffix(name, "s"), strings.HasSuffix(name, "x"),
		strings.HasSuffix(name, "z"), strings.HasSuffix(name, "ch"),
		strings.HasSuffix(name, "sh"):
		return name + "es"
	case len(name) > 1 && strings.HasSuffix(name, "y") && !isVowel(name[len(name)-2]):
		return name[:len(name)-1] + "ies"
	default:
		return name + "s"
	}
}

func isVowel(b byte) bool {
	switch b {
	case 'a', 'e', 'i', 'o', 'u':
		return true
	}
	return false
}

// hintToken derives the CLI plural token for a kind's NOT_FOUND hint. The
// table invariant (enforced by validateKinds) is that Aliases[0] is always
// the plural of the hyphen-stripped name - "fleet-cluster" → "fleetclusters".
// When no alias is registered, plural(hyphen-stripped Name) is the fallback.
func hintToken(k Kind) string {
	if len(k.Aliases) > 0 {
		return k.Aliases[0]
	}
	return Plural(strings.ReplaceAll(k.Name, "-", ""))
}

// Word is the kind's CLI name as a command word. The kinds table is a
// reviewed table whose Name values are constants; this is one of the two
// conversions of a non-constant string to clierr.CommandWord that the
// command-word conformance rules allow.
func (k Kind) Word() clierr.CommandWord { return clierr.CommandWord(k.Name) }

// SteveType is the type of the kind as the Steve API spells it in a /v1 path:
// the group and the resource joined by a dot, or the resource alone when the
// group is empty.
func (k Kind) SteveType() string {
	if k.GVR.Group == "" {
		return k.GVR.Resource
	}
	return k.GVR.Group + "." + k.GVR.Resource
}

// AliasWord is the word NotFoundCurated's list hint names: the kind's first
// alias, or the plural of its name without hyphens when it has none.
func (k Kind) AliasWord() clierr.CommandWord { return clierr.CommandWord(hintToken(k)) }

// NotFoundCurated returns the curated NOT_FOUND error for a named-get miss:
// "<kind> not found: <name>" with a hint naming the list command. The dynamic
// client calls this after mapErr when ByGVR resolves the GVR to a kind row -
// that is the single seam, and it passes the --cluster value the failing
// invocation itself was already scoped to. Exported so test helpers can
// build the expected curated shape without duplicating the hint formula.
// A Downstream-scoped kind's list command is never valid without --cluster,
// so the hint carries it; a Management-scoped kind's list command needs no
// cluster and clusterID is ignored.
//
// Rule: an error that ALREADY CARRIES A HINT is already curated - the dynamic
// client checks for an existing hint in curateNotFound and passes such errors
// through untouched. Only hint-less NOT_FOUNDs (the raw apiserver passthrough)
// get the "<kind> not found: <name>" treatment.
func NotFoundCurated(k Kind, name, clusterID string) error {
	return clierr.New(clierr.CodeNotFound, k.Name+" not found: "+name).
		WithHintCommand(ListCommand(k, clusterID))
}

// ListCommand is the command that lists the objects of k: get with the
// kind's hint word, and --cluster clusterID for a Downstream kind, whose
// list command is never valid without it.
func ListCommand(k Kind, clusterID string) clierr.Command {
	cmd := clierr.NewCommand("get").Word(k.AliasWord())
	if k.Scope == Downstream {
		cmd = cmd.FlagValue("--cluster", clusterID)
	}
	return cmd
}

// ReadCommand is the get command that reads the object called name of kind
// k in namespace ns, through the proxy of cluster (the --cluster value of the
// request); with an empty name it lists the objects of k there. It has the
// flags that get of k takes: --cluster with the namespace's value for an
// NSCluster kind, whose namespace is a cluster id, and with cluster for a
// Downstream kind that is not ProjectBackingNamespace; --namespace when ns is
// set, for an NSPlain or NSWorkspace kind only.
func ReadCommand(k Kind, ns, name, cluster string) clierr.Command {
	cmd := clierr.NewCommand("get").Word(k.Word())
	if name != "" {
		cmd = cmd.Arg(name)
	}
	switch {
	case k.Policy == NSCluster && ns != "":
		cmd = cmd.FlagValue("--cluster", ns)
	case k.Scope == Downstream && !k.ProjectBackingNamespace && cluster != "":
		cmd = cmd.FlagValue("--cluster", cluster)
	}
	if ns != "" && (k.Policy == NSPlain || k.Policy == NSWorkspace) {
		cmd = cmd.FlagValue("--namespace", ns)
	}
	return cmd
}

// ForbiddenCommand is the caller-scoped command for an RBAC refusal of a
// kind verb, and false when there is none: the generated verbs keep kubectl's
// semantics on the local cluster's proxy, where Rancher answers some
// management kinds only for users with access to the local cluster, and
// the access and inspect commands answer from what the caller can read.
// namespace and name are the values the request carried.
func ForbiddenCommand(k Kind, verb, namespace, name string) (clierr.Command, bool) {
	switch {
	case k.Key == "managementcluster" && verb == "list":
		return clierr.NewCommand("access clusters"), true
	case k.Key == "managementcluster" && verb == "get" && name != "":
		return clierr.NewCommand("inspect cluster").Arg(name), true
	case k.Key == "project" && verb == "list" && namespace != "":
		return clierr.NewCommand("access projects").FlagValue("--cluster", namespace), true
	case k.Key == "project" && verb == "list":
		return clierr.NewCommand("access projects"), true
	}
	return clierr.Command{}, false
}

// groupResource is the (Group, Resource) pair used as a map key for O(1)
// kind lookups in kindsByGR and in validateKinds' uniqueness check.
type groupResource struct{ group, resource string }

// kindsByGR is the static Group+Resource → Kind index built once from the
// table. ByGVR uses it for O(1) lookup instead of a linear scan. The
// Group+Resource uniqueness invariant (enforced by validateKinds) guarantees
// the map is injective.
var kindsByGR = func() map[groupResource]Kind {
	m := make(map[groupResource]Kind, len(table))
	for _, k := range table {
		m[groupResource{k.GVR.Group, k.GVR.Resource}] = k
	}
	return m
}()

// wildcardVersionMatch reports whether a table row's version matches an
// incoming version. An empty row version is a discovery-resolved wildcard
// that matches any incoming version.
func wildcardVersionMatch(rowVersion, incoming string) bool {
	return rowVersion == "" || rowVersion == incoming
}

// ByGVR resolves a GroupVersionResource to a kind table row by matching
// Group and Resource. Empty-Version rows (CAPI kinds whose served version
// varies by Rancher release) match any incoming version for their Group+Resource;
// non-empty Version rows require an exact version match. Returns the matching
// Kind and true, or the zero Kind and false when no row matches.
//
// ByGVR is safe to call concurrently; it reads the package-level kindsByGR
// index without modification.
func ByGVR(gvr schema.GroupVersionResource) (Kind, bool) {
	k, ok := kindsByGR[groupResource{gvr.Group, gvr.Resource}]
	if !ok {
		return Kind{}, false
	}
	if !wildcardVersionMatch(k.GVR.Version, gvr.Version) {
		return Kind{}, false
	}
	return k, true
}

// MachineConfigGroup is the GVR group shared by every rke-machine-config
// kind row below (amazonec2config, azureconfig, digitaloceanconfig,
// harvesterconfig, vmwarevsphereconfig) - the single source createcluster.go
// filters kinds.All() on to derive the --machine-config kind set.
const MachineConfigGroup = "rke-machine-config.cattle.io"

var table = []Kind{
	{
		Key: "managementcluster", Name: "cluster", Aliases: []string{"clusters"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "clusters"},
		Policy: NSNone, K8sKind: "Cluster", Scope: Management, Deletable: false, WaitDefault: "condition=Ready",

		SteveReadOnForbidden: true,

		ArgDesc: "cluster id or display name",

		NoDeleteReason: "to delete a provisioning cluster (<name> is its name), run `rancher delete provisioning-cluster <name> --dry-run` and add --apply --yes after reading the preview",
		Completable:    true,
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Columns:        []Column{{Header: "DISPLAY NAME", Path: []string{"spec", "displayName"}}, {Header: "READY", Condition: "Ready"}},
	},
	{
		Key: "project", Name: "project", Aliases: []string{"projects"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "projects"},
		Policy: NSCluster, K8sKind: "Project", Scope: Management, Deletable: true, SetsCreatorID: true,

		SteveReadOnForbidden: true,

		Handle:  &Handle{Arg: "id", Lookup: []HandleField{{Path: []string{"spec", "displayName"}, Label: "display name"}}},
		ArgDesc: "project id (p-xxxxx when Rancher generated it; a project created with `rancher create project <id>` has that id), or <cluster id>:<project id>, whose cluster id must be the one --cluster gives",

		// The preview of the namespaces Rancher deletes or keeps, and the wait
		// for the backing namespace, come from the project object.
		DeleteNeedsGet: "the preview of the namespaces Rancher deletes or keeps comes from the project object",

		// Rancher deletes the namespaces of the project that carry
		// field.cattle.io/creatorId and keeps the rest, removing their project
		// annotation; role bindings and project-scoped secrets go regardless.
		DeleteCascadeWarning: "deleting this project keeps its namespaces and their workloads, except a namespace with the field.cattle.io/creatorId annotation (which Rancher writes on namespaces created through its v3 API): that namespace is deleted with everything in it. Rancher removes the project annotation from each kept namespace and deletes the project's role bindings and project-scoped secrets.",
		DeleteDesc:           "With the wait on, the command reads the project's backing namespace on the local cluster (status.backingNamespace, else the project id) before the delete and waits for it too when it can read it. With --delete-namespace, given once per namespace, it deletes the namespaces that it lists, then the project. The list has every namespace of the project that the command deletes, and may have namespaces that are being deleted. The command does not delete a namespace that is being deleted, or default, kube-system and kube-public, or local and fleet-local on the local cluster. If the list differs, the command refuses before any write, and the hint gives the dry-run with the namespaces of the project. With the wait on, it waits until every namespace it deleted, and every namespace that was already being deleted, is gone before it deletes the project, then waits until the project and its backing namespace are gone, all within --timeout; if a namespace is not gone within --timeout, the command stops with an error and does not delete the project. Before the project delete it reads the namespaces again and stops, keeping the project, if it finds one that is not being deleted. It does not stop for one that it deleted or waited for, or one that Kubernetes or Rancher never deletes. Without the flag the CLI deletes no namespace. Rancher deletes the namespaces with the field.cattle.io/creatorId annotation with the project.",
		Completable:          true,
		Binding:              safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable}, // Rancher Kubernetes Public API (semi-official list, 2026-07-30)
		Columns: []Column{
			{Header: "DISPLAY NAME", Path: []string{"spec", "displayName"}},
			{Header: "CLUSTER", Path: []string{"spec", "clusterName"}},
			{Header: "BACKING-NS", Path: []string{"status", "backingNamespace"}},
			{Header: "DESCRIPTION", Path: []string{"spec", "description"}, Wide: true},
		},
	},
	{
		Key: "node", Name: "node", Aliases: []string{"nodes"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "nodes"},
		Policy: NSNone, K8sKind: "Node", Scope: Downstream, Deletable: false, WaitDefault: "condition=Ready",
		NoDeleteReason: "nodes are created and deleted by the machine pools of a cluster that has them (<cluster> is the cluster, <pool> its machine pool and <nodes> the number of nodes; change a machine pool's number of nodes with `rancher cluster scale <cluster> --pool <pool> --nodes <nodes> --dry-run` and add --apply --yes after reading the preview), or outside Rancher for an imported, custom or local cluster",
		CreatedBy:      "the kubelet of each node registers the node with the cluster's API server",
		Completable:    true,
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable:    true,
	},
	// Rancher keeps one management node per node of a cluster, in the
	// cluster's namespace on the local cluster. It is read-only here: the
	// drain commands write it.
	{
		Key: "managementnode", Name: "management-node", Aliases: []string{"managementnodes", "management-nodes"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "nodes"},
		Policy: NSCluster, K8sKind: "Node", Scope: Management, Deletable: false, WaitDefault: "condition=Drained",
		NoDeleteReason: "Rancher deletes a management node when its node leaves the cluster",
		NoPatchReason: clierr.Text(
			clierr.Lead("drain a node with `"), clierr.NewCommand("node drain").Placeholder("<node>").FlagText(" --cluster <cluster>").Flag("--dry-run"),
			"`, ", clierr.Lead("stop a drain with `"), clierr.NewCommand("node stop-drain").Placeholder("<node>").FlagText(" --cluster <cluster>").Flag("--dry-run"),
			"`, and cordon or uncordon it by setting spec.unschedulable on the node (<node> is the node's name, <cluster> its cluster)"),
		NoCreateViaManifest:  "Rancher creates a management node for each node of a cluster",
		Handle:               &Handle{Arg: "id", Lookup: []HandleField{{Path: []string{"status", "nodeName"}, Label: "node name"}}},
		ArgDesc:              "management node id; the name of its node finds the id",
		Completable:          true,
		Binding:              safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		RedactPaths:          [][]string{{"spec", "customConfig", "sshKey"}},
		SteveReadOnForbidden: true,
		Columns: []Column{
			{Header: "NODE", Path: []string{"status", "nodeName"}},
			{Header: "DRAINED", Condition: "Drained"},
			{Header: "REQUEST", Path: []string{"spec", "desiredNodeUnschedulable"}},
			{Header: "WORKER", Path: []string{"spec", "worker"}, Bool: true},
		},
	},
	{
		Key: "namespace", Name: "namespace", Aliases: []string{"namespaces", "ns"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"},
		Policy: NSNone, K8sKind: "Namespace", Scope: Downstream, Deletable: true,
		Completable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
		// Rancher gives a project owner or member permission to get the
		// namespaces of their projects by name, and none to list the namespaces
		// of the cluster.
		SteveReadOnForbidden: true,
		ObjectChecks:         &ObjectChecks{Create: namespaceCreateCheck, Patch: namespacePatchCheck},
		PatchDesc: "The command submits the field.cattle.io/projectId label and annotation as given." + " " +
			"It does not refuse a Fleet namespace, as `rancher project add-namespace` and `rancher project move-namespace` do." + " " +
			"It can move a namespace from one project to another, which `rancher project add-namespace` refuses." + " " +
			"The preview and the result show a warning when the patch changes the field.cattle.io/projectId label or annotation of a Fleet namespace." + " " +
			"The command decides whether the namespace is a Fleet namespace from the namespace as your patch would leave it." + " " +
			"A Fleet namespace is fleet-local, fleet-default, cattle-fleet-clusters-system, or a namespace with the label fleet.cattle.io/managed set to \"true\".",
	},
	{
		Key: "pod", Name: "pod", Aliases: []string{"pods", "po"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "pods"},
		Policy: NSPlain, K8sKind: "Pod", Scope: Downstream, Deletable: true, WaitDefault: "condition=Ready",
		Completable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "deployment", Name: "deployment", Aliases: []string{"deployments", "deploy"},
		GVR:    schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"},
		Policy: NSPlain, K8sKind: "Deployment", Scope: Downstream, Deletable: true, WaitDefault: "condition=Available",
		Completable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "service", Name: "service", Aliases: []string{"services", "svc"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "services"},
		Policy: NSPlain, K8sKind: "Service", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "configmap", Name: "configmap", Aliases: []string{"configmaps", "cm"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "configmaps"},
		Policy: NSPlain, K8sKind: "ConfigMap", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "secret", Name: "secret", Aliases: []string{"secrets"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"},
		Policy: NSPlain, K8sKind: "Secret", Scope: Downstream, Deletable: true, Sensitive: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},

	{
		Key: "statefulset", Name: "statefulset", Aliases: []string{"statefulsets", "sts"},
		GVR:    schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"},
		Policy: NSPlain, K8sKind: "StatefulSet", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "daemonset", Name: "daemonset", Aliases: []string{"daemonsets", "ds"},
		GVR:    schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"},
		Policy: NSPlain, K8sKind: "DaemonSet", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "replicaset", Name: "replicaset", Aliases: []string{"replicasets", "rs"},
		GVR:    schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"},
		Policy: NSPlain, K8sKind: "ReplicaSet", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "job", Name: "job", Aliases: []string{"jobs"},
		GVR:    schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"},
		Policy: NSPlain, K8sKind: "Job", Scope: Downstream, Deletable: true, WaitDefault: "condition=Complete",
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "cronjob", Name: "cronjob", Aliases: []string{"cronjobs"},
		GVR:    schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"},
		Policy: NSPlain, K8sKind: "CronJob", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "ingress", Name: "ingress", Aliases: []string{"ingresses", "ing"},
		GVR:    schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"},
		Policy: NSPlain, K8sKind: "Ingress", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "persistentvolume", Name: "persistentvolume", Aliases: []string{"persistentvolumes", "pv"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "persistentvolumes"},
		Policy: NSNone, K8sKind: "PersistentVolume", Scope: Downstream, Deletable: false,
		NoDeleteReason: "a persistent volume is released when its claim is deleted; delete the persistentvolumeclaim instead",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable:    true,
	},
	{
		Key: "persistentvolumeclaim", Name: "persistentvolumeclaim", Aliases: []string{"persistentvolumeclaims", "pvc"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "persistentvolumeclaims"},
		Policy: NSPlain, K8sKind: "PersistentVolumeClaim", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "serviceaccount", Name: "serviceaccount", Aliases: []string{"serviceaccounts", "sa"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "serviceaccounts"},
		Policy: NSPlain, K8sKind: "ServiceAccount", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "event", Name: "event", Aliases: []string{"events", "ev"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "events"},
		Policy: NSPlain, K8sKind: "Event", Scope: Downstream, Deletable: false,
		NoDeleteReason: "an event is deleted when its TTL runs out",
		CreatedBy:      "Kubernetes components and controllers create events about the objects they act on",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable:    true,
	},
	{
		Key: "horizontalpodautoscaler", Name: "horizontalpodautoscaler", Aliases: []string{"horizontalpodautoscalers", "hpa"},
		GVR:    schema.GroupVersionResource{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"},
		Policy: NSPlain, K8sKind: "HorizontalPodAutoscaler", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "limitrange", Name: "limitrange", Aliases: []string{"limitranges", "limits"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "limitranges"},
		Policy: NSPlain, K8sKind: "LimitRange", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "networkpolicy", Name: "networkpolicy", Aliases: []string{"networkpolicies", "netpol"},
		GVR:    schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"},
		Policy: NSPlain, K8sKind: "NetworkPolicy", Scope: Downstream, Deletable: true, Sensitive: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "poddisruptionbudget", Name: "poddisruptionbudget", Aliases: []string{"poddisruptionbudgets", "pdb"},
		GVR:    schema.GroupVersionResource{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets"},
		Policy: NSPlain, K8sKind: "PodDisruptionBudget", Scope: Downstream, Deletable: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "resourcequota", Name: "resourcequota", Aliases: []string{"resourcequotas", "quota"},
		GVR:    schema.GroupVersionResource{Group: "", Version: "v1", Resource: "resourcequotas"},
		Policy: NSPlain, K8sKind: "ResourceQuota", Scope: Downstream, Deletable: true, Sensitive: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	{
		Key: "storageclass", Name: "storageclass", Aliases: []string{"storageclasses", "sc"},
		GVR:    schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "storageclasses"},
		Policy: NSNone, K8sKind: "StorageClass", Scope: Downstream, Deletable: true, Sensitive: true,
		Binding:     safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable: true,
	},
	// These rows are read-only: patch, create and delete are refused.
	{
		Key: "role", Name: "role", Aliases: []string{"roles"},
		GVR:    schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"},
		Policy: NSPlain, K8sKind: "Role", Scope: Downstream, Deletable: false, Completable: true, Sensitive: true,
		GetDesc: "Kubernetes RBAC objects of one cluster. Rancher creates many of them from its role templates, global roles and Rancher role bindings. This CLI shows them and does not change them yet. To see what a subject may do, run `" + clierr.Rancher + " access can <verb> <resource> --cluster <cluster> --as <subject>`.",

		NoPatchReason:       "this CLI does not change Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant and revoke commands for access that Rancher grants",
		NoDeleteReason:      "this CLI does not delete Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the revoke command for access that Rancher grants",
		NoCreateViaManifest: "this CLI does not create Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant command for access that Rancher grants",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable:         true,
	},
	{
		Key: "rolebinding", Name: "rolebinding", Aliases: []string{"rolebindings"},
		GVR:    schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"},
		Policy: NSPlain, K8sKind: "RoleBinding", Scope: Downstream, Deletable: false, Completable: true, Sensitive: true,
		GetDesc: "Kubernetes RBAC objects of one cluster. Rancher creates many of them from its role templates, global roles and Rancher role bindings. This CLI shows them and does not change them yet. To see what a subject may do, run `" + clierr.Rancher + " access can <verb> <resource> --cluster <cluster> --as <subject>`.",

		NoPatchReason:       "this CLI does not change Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant and revoke commands for access that Rancher grants",
		NoDeleteReason:      "this CLI does not delete Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the revoke command for access that Rancher grants",
		NoCreateViaManifest: "this CLI does not create Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant command for access that Rancher grants",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable:         true,
	},
	{
		Key: "clusterrole", Name: "clusterrole", Aliases: []string{"clusterroles"},
		GVR:    schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"},
		Policy: NSNone, K8sKind: "ClusterRole", Scope: Downstream, Deletable: false, Completable: true, Sensitive: true,
		GetDesc: "Kubernetes RBAC objects of one cluster. Rancher creates many of them from its role templates, global roles and Rancher role bindings. This CLI shows them and does not change them yet. To see what a subject may do, run `" + clierr.Rancher + " access can <verb> <resource> --cluster <cluster> --as <subject>`.",

		NoPatchReason:       "this CLI does not change Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant and revoke commands for access that Rancher grants",
		NoDeleteReason:      "this CLI does not delete Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the revoke command for access that Rancher grants",
		NoCreateViaManifest: "this CLI does not create Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant command for access that Rancher grants",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable:         true,
	},
	{
		Key: "clusterrolebinding", Name: "clusterrolebinding", Aliases: []string{"clusterrolebindings"},
		GVR:    schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"},
		Policy: NSNone, K8sKind: "ClusterRoleBinding", Scope: Downstream, Deletable: false, Completable: true, Sensitive: true,
		GetDesc: "Kubernetes RBAC objects of one cluster. Rancher creates many of them from its role templates, global roles and Rancher role bindings. This CLI shows them and does not change them yet. To see what a subject may do, run `" + clierr.Rancher + " access can <verb> <resource> --cluster <cluster> --as <subject>`.",

		NoPatchReason:       "this CLI does not change Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant and revoke commands for access that Rancher grants",
		NoDeleteReason:      "this CLI does not delete Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the revoke command for access that Rancher grants",
		NoCreateViaManifest: "this CLI does not create Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `" + clierr.Rancher + " kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant command for access that Rancher grants",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		ServerTable:         true,
	},

	{
		Key: "gitrepo", Name: "gitrepo", Aliases: []string{"gitrepos"},
		GVR:    schema.GroupVersionResource{Group: "fleet.cattle.io", Version: "v1alpha1", Resource: "gitrepos"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "GitRepo", Scope: Management, Deletable: true, WaitDefault: "condition=Ready",
		WaitFailsOnStalled:   true,
		DeleteCascadeWarning: "deleting this GitRepo makes Fleet delete its Bundles and their BundleDeployments, which uninstalls the deployed workloads from every target cluster",
		Binding:              safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "helmop", Name: "helmop", Aliases: []string{"helmops"},
		GVR:    schema.GroupVersionResource{Group: "fleet.cattle.io", Version: "v1alpha1", Resource: "helmops"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "HelmOp", Scope: Management, Deletable: true, WaitDefault: "condition=Ready",
		WaitFailsOnStalled:   true,
		DeleteCascadeWarning: "deleting this HelmOp makes Fleet delete its Bundles and their BundleDeployments, which uninstalls the chart from every target cluster unless spec.keepResources is true",
		RedactPaths: [][]string{
			{"spec", "helm", "values"}, {"spec", "helm", "templateValues"},
			{"spec", "targets", "*", "helm", "values"}, {"spec", "targets", "*", "helm", "templateValues"},
		},
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "bundle", Name: "bundle", Aliases: []string{"bundles"},
		GVR:    schema.GroupVersionResource{Group: "fleet.cattle.io", Version: "v1alpha1", Resource: "bundles"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "Bundle", Scope: Management, Deletable: false, WaitDefault: "condition=Ready",
		WaitFailsOnStalled: true,
		NoDeleteReason:     "this CLI does not delete bundles; deleting a GitRepo deletes the bundles Fleet created from it",
		CreatedBy:          "Fleet creates bundles from GitRepos and HelmOps and for its own operation, and Rancher creates one for each ManagedChart",
		RedactPaths: [][]string{
			{"spec", "helm", "values"}, {"spec", "helm", "templateValues"},
			{"spec", "targets", "*", "helm", "values"}, {"spec", "targets", "*", "helm", "templateValues"},
		},
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "bundledeployment", Name: "bundledeployment", Aliases: []string{"bundledeployments"},
		GVR:    schema.GroupVersionResource{Group: "fleet.cattle.io", Version: "v1alpha1", Resource: "bundledeployments"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "BundleDeployment", Scope: Management, Deletable: false,
		NamespaceDesc:  "cluster namespace of a Fleet cluster (`namespace`): its status.namespace, such as cluster-fleet-...",
		NoDeleteReason: "Fleet creates and manages it from a bundle; deleting a GitRepo deletes its bundles and their bundle deployments",
		CreatedBy:      "Fleet creates a bundle deployment for each bundle and each cluster the bundle targets",
		RedactPaths: [][]string{
			{"spec", "options", "helm", "values"}, {"spec", "options", "helm", "templateValues"},
			{"spec", "stagedOptions", "helm", "values"}, {"spec", "stagedOptions", "helm", "templateValues"},
		},
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "clustergroup", Name: "clustergroup", Aliases: []string{"clustergroups"},
		GVR:    schema.GroupVersionResource{Group: "fleet.cattle.io", Version: "v1alpha1", Resource: "clustergroups"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "ClusterGroup", Scope: Management, Deletable: false,
		NoDeleteReason: "this CLI does not delete cluster groups",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		// K8sKind "Cluster" is shared with provisioningcluster/capicluster -
		// branch 2's manifest reverse lookup disambiguates by apiVersion group.
		Key: "fleetcluster", Name: "fleet-cluster", Aliases: []string{"fleetclusters", "fleet-clusters"},
		GVR:    schema.GroupVersionResource{Group: "fleet.cattle.io", Version: "v1alpha1", Resource: "clusters"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "Cluster", Scope: Management, Deletable: false, Sensitive: true, WaitDefault: "condition=Ready",
		WaitFailsOnStalled: true,
		NoDeleteReason:     "a controller creates and manages it; delete the object it was created from",
		CreatedBy:          "Rancher creates a Fleet cluster for each management cluster that has a Fleet workspace",
		Binding:            safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Columns:            []Column{{Header: "LAST-SEEN", Path: []string{"status", "agent", "lastSeen"}}},
	},
	{
		Key: "fleetworkspace", Name: "fleet-workspace", Aliases: []string{"fleetworkspaces", "fleet-workspaces"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "fleetworkspaces"},
		Policy: NSNone, K8sKind: "FleetWorkspace", Scope: Management, Deletable: false, Sensitive: true,
		NoDeleteReason: "this CLI does not delete Fleet workspaces; deleting one deletes its namespace and every Fleet and provisioning object in it; a workspace with the annotation provisioning.cattle.io/managed: \"false\" is the exception",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		// The CRD has no printer columns. BUNDLEDEPLOYMENTS-READY is the first
		// column of the Fleet Bundle CRD, whose status a ManagedChart carries.
		Key: "managedchart", Name: "managedchart", Aliases: []string{"managedcharts"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "managedcharts"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "ManagedChart", Scope: Management, Deletable: true, Sensitive: true, Completable: true,
		WaitDefault: "condition=Ready",
		GetDesc:     "Rancher serves ManagedCharts when its fleet and provisioningv2 features are both on; when either is off, get returns NOT_FOUND.",
		Columns: []Column{
			{Header: "CHART", Path: []string{"spec", "chart"}},
			{Header: "VERSION", Path: []string{"spec", "version"}},
			{Header: "REPO", Path: []string{"spec", "repoName"}},
			{Header: "BUNDLEDEPLOYMENTS-READY", Path: []string{"status", "display", "readyClusters"}},
			{Header: "READY", Condition: "Ready"},
		},
		RedactPaths: [][]string{
			{"spec", "values"},
			{"spec", "targets", "*", "helm", "values"}, {"spec", "targets", "*", "helm", "templateValues"},
		},
		DeleteCascadeWarning: "deleting this ManagedChart makes Rancher delete its Fleet Bundle, which makes Fleet uninstall the chart from every target cluster, except a cluster whose first matching target has keepResources: true",
		CreateWarning:        "Rancher installs the chart from the ClusterRepo whose name is in spec.repoName, through Fleet, on every target cluster: a cluster that spec.targets matches, except one whose first matching target has doNotDeploy: true",
		Binding:              safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},

	{
		// Setting is a flat CRD: value/default/customized/source live at the
		// object root, not under spec/status. An effective-value VALUE column
		// (value when set, else default) is a plain string AltPaths fallback -
		// but some settings (cacerts and friends) carry credential-adjacent
		// material in value/default, and support-bundle's settingsAllowlist
		// (internal/engine/observe/bundle.go) deliberately withholds every
		// setting outside a short named list. The Column axes have no
		// per-object, name-keyed conditional (Path/AltPaths/Default/Join/Bool/
		// Condition all project the same field(s) for every row) - expressing
		// "reveal for these names, withhold for the rest" needs a hook this
		// package does not have, so VALUE stays unshipped rather than bending
		// an axis. CUSTOMIZED and SOURCE carry no secret material (provenance
		// only), so they ship instead.
		Key: "setting", Name: "setting", Aliases: []string{"settings"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "settings"},
		Policy: NSNone, K8sKind: "Setting", Scope: Management, Deletable: false, Sensitive: true,
		NoDeleteReason: "a Rancher setting or feature flag is changed with patch, not deleted",
		CreatedBy:      "Rancher creates each of its settings when it starts; to change one, use patch",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		// Rancher's proxy to the local cluster refuses the list and the get
		// of settings to a caller who cannot get the local cluster, while
		// Rancher's RBAC lets every standard user get and list them.
		SteveReadOnForbidden: true,
		Columns: []Column{
			{Header: "CUSTOMIZED", Path: []string{"customized"}},
			{Header: "SOURCE", Path: []string{"source"}},
		},
	},
	{
		// Feature's interesting fields (spec.value, status.default,
		// status.dynamic, status.lockedValue) are BOOLS. The table
		// renderer's typed leaf ladder falls Path/AltPaths through
		// string/bool/int64/float64 leaves, so a merged effective-value
		// column (spec.value when set, else status.default) is expressible
		// as a plain AltPaths row. DEFAULT/DYNAMIC/LOCKED remain their own
		// columns regardless: each is a single bool field kubectl doesn't
		// show, not something the merge folds away.
		Key: "feature", Name: "feature", Aliases: []string{"features"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "features"},
		Policy: NSNone, K8sKind: "Feature", Scope: Management, Deletable: false, Sensitive: true,
		NoDeleteReason: "a Rancher setting or feature flag is changed with patch, not deleted",
		CreatedBy:      "Rancher creates most of its feature flags when it starts; to change one, use patch",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		// Rancher's proxy to the local cluster refuses the list and the get
		// of features to a caller who cannot get the local cluster, while
		// Rancher's RBAC lets every standard user get and list them.
		SteveReadOnForbidden: true,
		Columns: []Column{
			// VALUE is the merged effective value: spec.value (*bool,
			// omitempty - absent means "follow default") falling through to
			// status.default when absent, via the typed leaf ladder's
			// bool-typed AltPaths fallback.
			{Header: "VALUE", Path: []string{"spec", "value"}, AltPaths: [][]string{{"status", "default"}}},
			{Header: "DEFAULT", Path: []string{"status", "default"}},
			{Header: "DYNAMIC", Path: []string{"status", "dynamic"}},
			{Header: "LOCKED", Path: []string{"status", "lockedValue"}},
			// PRIME-ONLY renders the wire's status.prime - the feature's
			// classification, never server-edition detection (a
			// prime-classified feature reads effective-false on BOTH
			// community and Prime-with-it-disabled). No Bool: an older
			// server's absent field renders blank (unknown), never false.
			{Header: "PRIME-ONLY", Path: []string{"status", "prime"}},
			{Header: "DESCRIPTION", Path: []string{"status", "description"}},
		},
	},
	{
		Key: "user", Name: "user", Aliases: []string{"users"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "users"},
		Policy: NSNone, K8sKind: "User", Scope: Management, Deletable: true, Completable: true, Sensitive: true,

		Handle: &Handle{Arg: "id", Lookup: []HandleField{
			{Path: []string{"username"}, Label: "username"},
			{Path: []string{"displayName"}, Label: "display name"},
		}},
		ArgDesc: "user id (the NAME column of `rancher get users`), not the username or display name",

		Binding: safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable}, // Rancher Kubernetes Public API (semi-official list, 2026-07-30)
		// The Norman v3 user store hides any user whose principalIds carry a
		// system:// entry from every API response (user_store.go, "filter
		// system users out of the api") - this row reads the management CRD
		// directly and would otherwise leak what the product hides.
		// Deliberately NARROWER than engine.IsSystemPrincipal ("system:"):
		// that predicate carries RBAC subject semantics; this one mirrors
		// the user store's exact system:// check, so the two differing is
		// intent, not drift.
		SystemFilter: &PrefixFilter{Path: []string{"principalIds"}, Prefix: "system://", Label: "system account"},
		// The v3 User type carries a root-level password field, write-only
		// on the CLI's side but echoed back verbatim in a create response -
		// a server never returns it on a later read, only on the create
		// that set it.
		RedactPaths: [][]string{{"password"}},
		// PRINCIPALS renders every principal raw, comma-joined in server
		// order (local://m-x, system://local, okta_user://…): the auth
		// provider and the system-account marker exactly as the server
		// states them, with no derivation and no ordering assumption -
		// Rancher's own code treats principal order as meaningless (every
		// consumer scans the whole slice). The id prefix carries no type
		// signal at all: EnsureUser creates u-* ids for external-SSO users
		// and system accounts alike, and locally-seeded users get m-* ids.
		// ENABLED: v3 User.enabled is an omitempty *bool whose absence
		// means enabled - Default carries that.
		Columns: []Column{
			{Header: "DISPLAY NAME", Path: []string{"displayName"}},
			{Header: "USERNAME", Path: []string{"username"}},
			{Header: "ENABLED", Path: []string{"enabled"}, Default: "true"},
			{Header: "PRINCIPALS", Path: []string{"principalIds"}, Join: true},
		},
	},
	{
		// On Rancher v2.16 a client names an auth config with the configName it
		// sends when it configures an auth provider, which makes TYPE the only
		// column that always says which auth provider it is. No column reads a
		// field that holds a credential. RedactPaths lists the credential
		// fields of every auth provider type (a path a type lacks matches
		// nothing); RedactReferences hides a reference to a Secret in any other
		// field.
		Key: "authconfig", Name: "authconfig", Aliases: []string{"authconfigs"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "authconfigs"},
		Policy: NSNone, K8sKind: "AuthConfig", Scope: Management, Deletable: false, Completable: true, Sensitive: true,

		Handle:  &Handle{Arg: "id", Lookup: []HandleField{{Path: []string{"displayName"}, Label: "display name"}}},
		ArgDesc: "auth config id (the NAME column of `rancher get authconfigs`), not the display name",

		NoPatchReason:       "auth configs are read-only in this CLI for now: Rancher configures, enables and disables auth providers through its own test-and-apply flow, and changing them from the CLI is planned separately",
		NoDeleteReason:      "deleting an auth config is not supported: in Rancher, deleting one removes none of its users, tokens or role bindings, and disabling an auth provider is planned separately",
		NoCreateViaManifest: "adding an auth config is not supported: Rancher adds and enables auth providers through its test-and-apply flow, which the CLI does not run yet",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		RedactPaths: [][]string{
			{"clientSecret"},
			{"privateKey"},
			{"applicationSecret"},
			{"serviceAccountPassword"},
			{"spKey"},
			{"oauthCredential"},
			{"serviceAccountCredential"},
			{"additionalClientIds"},
			{"openLdapConfig", "serviceAccountPassword"},
		},
		RedactReferences: true,
		Columns: []Column{
			{Header: "TYPE", Path: []string{"type"}},
			{Header: "ENABLED", Path: []string{"enabled"}, Bool: true},
			{Header: "ACCESS-MODE", Path: []string{"accessMode"}},
			{Header: "ALLOWED-PRINCIPALS", Count: []string{"allowedPrincipalIds"}},
			{Header: "CLEANUP", Path: []string{"metadata", "annotations", "management.cattle.io/auth-provider-cleanup"}},
			{Header: "DISPLAY NAME", Path: []string{"displayName"}, Wide: true},
			{Header: "DESCRIPTION", Path: []string{"metadata", "annotations", "field.cattle.io/description"}, Wide: true},
		},
		GetDesc: "Auth configs of the Rancher server. Before v2.16, Rancher keeps one for every auth provider it supports, most of them disabled and never configured. From v2.16 it keeps the local auth config and the ones that were configured. ENABLED says whether users can log in with an auth config; ACCESS-MODE and its Authorized Users & Groups say who (an empty mode means any user the provider authenticates). CLEANUP is Rancher's management.cattle.io/auth-provider-cleanup annotation: when a disabled auth config's annotation is unlocked, Rancher deletes its users, tokens and role bindings. Fields that hold credentials are never shown.",
	},
	{
		Key: "roletemplate", Name: "roletemplate", Aliases: []string{"roletemplates"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "roletemplates"},
		Policy: NSNone, K8sKind: "RoleTemplate", Scope: Management, Deletable: false, Completable: true, Sensitive: true,

		Handle:  &Handle{Arg: "id", Lookup: []HandleField{{Path: []string{"displayName"}, Label: "display name"}}},
		ArgDesc: "role template id (the NAME column of `rancher get roletemplates`), not the display name",

		NoDeleteReason: "role templates and global roles are the roles that grant gives and revoke takes away",
		Binding:        safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable}, // Rancher Kubernetes Public API (semi-official list, 2026-07-30)
		// Rancher's proxy to the local cluster refuses the list and the get
		// of role templates to a caller who cannot get the local cluster,
		// while Rancher's RBAC lets the User global role get and list them.
		SteveReadOnForbidden: true,
		Columns:              []Column{{Header: "CONTEXT", Path: []string{"context"}}, {Header: "DISPLAY NAME", Path: []string{"displayName"}}, {Header: "HIDDEN", Path: []string{"hidden"}, Bool: true}},
		GetDesc:              "HIDDEN is the hidden field of a role template: Rancher tells its UI not to display a hidden one. The grant command accepts one with a warning; the candidates in its NOT_FOUND error and its --role completion leave it out.",
	},
	{
		Key: "globalrole", Name: "globalrole", Aliases: []string{"globalroles"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "globalroles"},
		Policy: NSNone, K8sKind: "GlobalRole", Scope: Management, Deletable: false, Completable: true, Sensitive: true,

		Handle:  &Handle{Arg: "id", Lookup: []HandleField{{Path: []string{"displayName"}, Label: "display name"}}},
		ArgDesc: "global role id (the NAME column of `rancher get globalroles`), not the display name",

		NoDeleteReason: "role templates and global roles are the roles that grant gives and revoke takes away",
		Binding:        safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable}, // Rancher Kubernetes Public API (semi-official list, 2026-07-30)
	},
	{
		Key: "globalrolebinding", Name: "globalrolebinding", Aliases: []string{"globalrolebindings"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "globalrolebindings"},
		Policy: NSNone, K8sKind: "GlobalRoleBinding", Scope: Management, Deletable: true, Sensitive: true,
		Binding: safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable}, // Rancher Kubernetes Public API (semi-official list, 2026-07-30)
	},
	{
		Key: "clusterroletemplatebinding", Name: "clusterroletemplatebinding", Aliases: []string{"clusterroletemplatebindings", "crtb"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "clusterroletemplatebindings"},
		Policy: NSCluster, K8sKind: "ClusterRoleTemplateBinding", Scope: Management, Deletable: true, Sensitive: true,
		Binding: safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable}, // Rancher Kubernetes Public API (semi-official list, 2026-07-30)
		// MEMBER column prefers userName → groupPrincipalName → userPrincipalName:
		// the plain bare userName is most useful for operators scanning the table.
		// inspect cluster/project cards deliberately invert this priority
		// (userPrincipalName first) because display-name resolution joins on
		// principalIds. See internal/engine/inspect/members.go collectPrincipalRefs.
		Columns: []Column{
			{Header: "MEMBER", Path: []string{"userName"}, AltPaths: [][]string{{"groupPrincipalName"}, {"userPrincipalName"}}},
			{Header: "ROLE", Path: []string{"roleTemplateName"}},
			{Header: "CLUSTER", Path: []string{"clusterName"}},
		},
	},
	{
		// Management + NSPlain: the bindings live on the local cluster in the
		// project's backing namespace, so the generated verbs take --project
		// with --cluster and read the namespace from the project.
		Key: "projectroletemplatebinding", Name: "projectroletemplatebinding", Aliases: []string{"projectroletemplatebindings", "prtb"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "projectroletemplatebindings"},
		Policy: NSPlain, K8sKind: "ProjectRoleTemplateBinding", Scope: Management, Deletable: true, Sensitive: true, ProjectBackingNamespace: true,
		NamespaceDesc: "the project's backing `namespace` on the local cluster; or pass --project with --cluster",
		Binding:       safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable}, // Rancher Kubernetes Public API (semi-official list, 2026-07-30)
		// MEMBER column prefers userName → groupPrincipalName → userPrincipalName:
		// same deliberate divergence as crtb above; see that entry for rationale.
		Columns: []Column{
			{Header: "MEMBER", Path: []string{"userName"}, AltPaths: [][]string{{"groupPrincipalName"}, {"userPrincipalName"}}},
			{Header: "ROLE", Path: []string{"roleTemplateName"}},
			{Header: "PROJECT", Path: []string{"projectName"}},
		},
	},
	{
		// OIDCClient (management.cattle.io/v3, cluster-scoped) is the server
		// side of Rancher's embedded OIDC provider (feature "oidc-provider") -
		// the first kind row to carry a Capability requirement. Sensitive: true escalates
		// generic patch to --yes: patch can set the same lifecycle annotations
		// (create/regenerate/remove a client secret) the curated oidc-client
		// verbs gate behind confirmation, waiting, and one-time delivery - the
		// nodedriver precedent for a generic path that reaches a Rancherism the
		// curated commands exist to hide. Both TTL spec fields are CRD-required
		// (no server defaulting); the curated create command supplies its own
		// 3600/86400 defaults. status.clientSecrets' createdAt/lastUsedAt are
		// unix-seconds STRINGS with no epoch rendering in this table layer - a
		// LAST-USED column is deliberately cut rather than shown raw.
		// DeleteCascadeWarning: the backing Secret carries an OwnerReference to
		// this object (Kubernetes GC, not the oidc-provider controller), so
		// deleting the client invalidates every live secret even with the
		// feature off.
		Key: "oidcclient", Name: "oidcclient", Aliases: []string{"oidcclients"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "oidcclients"},
		Policy: NSNone, K8sKind: "OIDCClient", Scope: Management, Deletable: true, Sensitive: true,
		DeleteCascadeWarning: "deleting this OIDC client also deletes its Secret, which invalidates every client secret; every application that uses one loses access",
		Completable:          true,
		Binding:              safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Capability:           runtime.CapabilityRequirement{Tier: runtime.CapabilityPrime, Feature: "oidc-provider"},
		Columns: []Column{
			{Header: "CLIENT-ID", Path: []string{"status", "clientID"}},
			{Header: "SECRETS", Count: []string{"status", "clientSecrets"}},
			{Header: "TOKEN-EXPIRATION", Path: []string{"spec", "tokenExpirationSeconds"}},
			{Header: "REFRESH-EXPIRATION", Path: []string{"spec", "refreshTokenExpirationSeconds"}},
		},
	},

	{
		Key: "provisioningcluster", Name: "provisioning-cluster", Aliases: []string{"provisioningclusters", "provisioning-clusters"},
		GVR:    schema.GroupVersionResource{Group: "provisioning.cattle.io", Version: "v1", Resource: "clusters"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "Cluster", Scope: Management, Deletable: false, Completable: true, Sensitive: true, WaitDefault: "condition=Ready",
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},

		SteveReadOnForbidden: true,

		// The CRD's additionalPrinterColumns declares status.ready's type as
		// "string", so a plain Path is correct - the typed leaf ladder
		// renders a real bool leaf identically if the wire ever carries one.
		Columns: []Column{
			{Header: "VERSION", Path: []string{"spec", "kubernetesVersion"}},
			{Header: "CLUSTER-NAME", Path: []string{"status", "clusterName"}},
			{Header: "READY", Path: []string{"status", "ready"}},
		},
	},
	{
		// Empty GVR version: cluster.x-k8s.io is resolved via discovery at call
		// time (the served version varies by Rancher release).
		Key: "capicluster", Name: "capi-cluster", Aliases: []string{"capiclusters", "capi-clusters"},
		GVR:    schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: "", Resource: "clusters"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "Cluster", Scope: Management, Deletable: false, WaitDefault: "condition=Ready",
		NamespaceDesc:  "`namespace` of the CAPI cluster: for a cluster Rancher provisions, the namespace of its provisioning cluster (default: fleet-default); otherwise the namespace it was created in",
		NoDeleteReason: "a controller creates and manages it; delete the object it was created from",
		CreatedBy:      "Rancher creates a CAPI cluster for each provisioning cluster that has spec.rkeConfig",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "capimachine", Name: "machine", Aliases: []string{"machines"},
		GVR:    schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: "", Resource: "machines"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "Machine", Scope: Management, Deletable: false, WaitDefault: "condition=Ready",
		NamespaceDesc:  "`namespace` of the CAPI object: for a cluster Rancher provisions, the namespace of its provisioning cluster (default: fleet-default); otherwise the namespace the CAPI cluster was created in",
		NoDeleteReason: "a controller creates and manages it; to delete a machine of a machine pool (<cluster> is the cluster, <pool> its machine pool and <nodes> the number of nodes), change the machine pool's number of nodes with `rancher cluster scale <cluster> --pool <pool> --nodes <nodes> --dry-run` and add --apply --yes after reading the preview",
		CreatedBy:      "the CAPI MachineSet controller and the CAPI control plane providers create machines, and Rancher creates one for each node that joins a custom cluster",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "capimachineset", Name: "machineset", Aliases: []string{"machinesets"},
		GVR:    schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: "", Resource: "machinesets"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "MachineSet", Scope: Management, Deletable: false, WaitDefault: "condition=Ready",
		NamespaceDesc:  "`namespace` of the CAPI object: for a cluster Rancher provisions, the namespace of its provisioning cluster (default: fleet-default); otherwise the namespace the CAPI cluster was created in",
		NoDeleteReason: "a controller creates and manages it from a machine pool of a provisioning cluster (<cluster> is the cluster, <pool> its machine pool and <nodes> the number of nodes); change the machine pool's number of nodes with `rancher cluster scale <cluster> --pool <pool> --nodes <nodes> --dry-run` and add --apply --yes after reading the preview",
		CreatedBy:      "the CAPI MachineDeployment controller creates the machine sets of each machine deployment",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "capimachinedeployment", Name: "machinedeployment", Aliases: []string{"machinedeployments"},
		GVR:    schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: "", Resource: "machinedeployments"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "MachineDeployment", Scope: Management, Deletable: false, WaitDefault: "condition=Ready",
		NamespaceDesc:  "`namespace` of the CAPI object: for a cluster Rancher provisions, the namespace of its provisioning cluster (default: fleet-default); otherwise the namespace the CAPI cluster was created in",
		NoDeleteReason: "a controller creates and manages it from a machine pool of a provisioning cluster (<cluster> is the cluster, <pool> its machine pool and <nodes> the number of nodes); change the machine pool's number of nodes with `rancher cluster scale <cluster> --pool <pool> --nodes <nodes> --dry-run` and add --apply --yes after reading the preview",
		CreatedBy:      "Rancher creates a machine deployment for each machine pool of a provisioning cluster",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		// The CRD declares no printer columns, so the server's Table has only
		// the columns Name and Created At. The default columns follow the
		// Rancher UI; the wide columns add STORAGE, LOCATION, SNAPSHOT-NAME and
		// MESSAGE.
		Key: "etcdsnapshot", Name: "etcd-snapshot", Aliases: []string{"etcdsnapshots", "etcd-snapshots"},
		GVR:    schema.GroupVersionResource{Group: "rke.cattle.io", Version: "v1", Resource: "etcdsnapshots"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "ETCDSnapshot", Scope: Management, Deletable: false, Completable: true,

		SteveReadOnForbidden: true,

		NamespaceDesc:       "`namespace` of the cluster's snapshots: for a cluster Rancher provisions, the namespace of its provisioning cluster (default: fleet-default); otherwise the cluster's id (c-...)",
		NoDeleteReason:      "an etcd snapshot object is only Rancher's record of a snapshot file on a node or in S3; deleting the object leaves the file in place",
		NoPatchReason:       "Rancher creates and manages etcd snapshot objects from the snapshot files; this CLI does not change them",
		NoCreateViaManifest: "Rancher creates an etcd snapshot object for each snapshot file; to take a snapshot of a cluster Rancher provisions (<cluster> is its name), preview it with `" + clierr.Rancher + " cluster save-etcd-snapshot <cluster> --dry-run` and add --apply --yes after reading the preview; to take a snapshot of an imported cluster, create an etcd-snapshot-save object from a manifest",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Columns: []Column{
			{Header: "STATUS", Path: []string{"snapshotFile", "status"}},
			{Header: "CLUSTER", Path: []string{"spec", "clusterName"}},
			{Header: "NODE", Path: []string{"snapshotFile", "nodeName"}},
			{Header: "SIZE-BYTES", Path: []string{"snapshotFile", "size"}},
			{Header: "CREATED-AT", Path: []string{"snapshotFile", "createdAt"}},
			{Header: "STORAGE", Path: []string{"metadata", "annotations", "etcdsnapshot.rke.io/storage"}, Wide: true},
			{Header: "LOCATION", Path: []string{"snapshotFile", "location"}, Wide: true},
			{Header: "SNAPSHOT-NAME", Path: []string{"snapshotFile", "name"}, Wide: true},
			{Header: "MESSAGE", Path: []string{"snapshotFile", "message"}, Wide: true},
		},
		GetDesc: "CREATED-AT is when the snapshot was taken; AGE counts from when Rancher created the object. SIZE-BYTES is in bytes.",
	},
	{
		Key: "etcdsnapshotsave", Name: "etcd-snapshot-save", Aliases: []string{"etcdsnapshotsaves", "etcd-snapshot-saves"},
		GVR:    schema.GroupVersionResource{Group: "operation.cattle.io", Version: "v1alpha1", Resource: "etcdsnapshotsaves"},
		Policy: NSCluster, K8sKind: "ETCDSnapshotSave", Scope: Management, Deletable: true, Completable: false,
		WaitDefault: "condition=Succeeded", WaitFailsOn: []string{"Failed", "Canceled"}, CreateNotReversible: true,
		Binding:       safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Capability:    runtime.CapabilityRequirement{Tier: runtime.CapabilityDiscovery, Group: "operation.cattle.io", Version: "v1alpha1", Feature: "etcdsnapshotsaves", Unsupported: "the ETCDSnapshotSave operation, which Rancher v2.15 added"},
		ObjectChecks:  importedDay2Checks("etcd-snapshot-save", etcdSnapshotSaveWarning, false),
		CreateWarning: etcdSnapshotSaveWarning,
		GetDesc:       "Rancher takes etcd snapshots of imported RKE2 and K3s clusters from these objects, in the namespace named by the cluster's id (--cluster). Rancher deletes an object spec.ttl seconds after it ends; list the snapshots with `" + clierr.Rancher + " get etcd-snapshot --namespace <cluster>` (<cluster> is the cluster's id).",
		Columns: []Column{
			{Header: "CLUSTER", Path: []string{"spec", "clusterRef", "name"}},
			{Header: "PAUSED", Path: []string{"spec", "paused"}, Bool: true},
			{Header: "PHASE", Path: []string{"status", "phase"}},
			{Header: "STEP", Path: []string{"status", "step"}},
		},
	},
	{
		Key: "etcdsnapshotrestore", Name: "etcd-snapshot-restore", Aliases: []string{"etcdsnapshotrestores", "etcd-snapshot-restores"},
		GVR:    schema.GroupVersionResource{Group: "operation.cattle.io", Version: "v1alpha1", Resource: "etcdsnapshotrestores"},
		Policy: NSCluster, K8sKind: "ETCDSnapshotRestore", Scope: Management, Deletable: true, Completable: false, Sensitive: true,
		WaitDefault: "condition=Succeeded", WaitFailsOn: []string{"Failed", "Canceled"}, CreateNotReversible: true,
		Binding:       safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Capability:    runtime.CapabilityRequirement{Tier: runtime.CapabilityDiscovery, Group: "operation.cattle.io", Version: "v1alpha1", Feature: "etcdsnapshotrestores", Unsupported: "the ETCDSnapshotRestore operation, which Rancher v2.15 added"},
		ObjectChecks:  importedDay2Checks("etcd-snapshot-restore", etcdSnapshotRestoreWarning, true),
		CreateWarning: etcdSnapshotRestoreWarning,
		GetDesc:       "Rancher restores an imported RKE2 or K3s cluster's etcd from these objects, in the namespace named by the cluster's id (--cluster). spec.args.name is the name of an etcd-snapshot object in the same namespace.",
		Columns: []Column{
			{Header: "CLUSTER", Path: []string{"spec", "clusterRef", "name"}},
			{Header: "SNAPSHOT", Path: []string{"spec", "args", "name"}},
			{Header: "MODE", Path: []string{"spec", "args", "restoreMode"}},
			{Header: "PAUSED", Path: []string{"spec", "paused"}, Bool: true},
			{Header: "PHASE", Path: []string{"status", "phase"}},
			{Header: "STEP", Path: []string{"status", "step"}},
		},
	},
	{
		Key: "encryptionkeyrotation", Name: "encryption-key-rotation", Aliases: []string{"encryptionkeyrotations", "encryption-key-rotations"},
		GVR:    schema.GroupVersionResource{Group: "operation.cattle.io", Version: "v1alpha1", Resource: "encryptionkeyrotations"},
		Policy: NSCluster, K8sKind: "EncryptionKeyRotation", Scope: Management, Deletable: true, Completable: false, Sensitive: true,
		WaitDefault: "condition=Succeeded", WaitFailsOn: []string{"Failed", "Canceled"}, CreateNotReversible: true,
		Binding:       safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Capability:    runtime.CapabilityRequirement{Tier: runtime.CapabilityDiscovery, Group: "operation.cattle.io", Version: "v1alpha1", Feature: "encryptionkeyrotations", Unsupported: "the EncryptionKeyRotation operation, which Rancher v2.15 added"},
		ObjectChecks:  importedDay2Checks("encryption-key-rotation", encryptionKeyRotationWarning, false),
		CreateWarning: encryptionKeyRotationWarning,
		GetDesc:       "Rancher rotates the secrets encryption key of an imported RKE2 or K3s cluster from these objects, in the namespace named by the cluster's id (--cluster).",
		Columns: []Column{
			{Header: "CLUSTER", Path: []string{"spec", "clusterRef", "name"}},
			{Header: "PAUSED", Path: []string{"spec", "paused"}, Bool: true},
			{Header: "PHASE", Path: []string{"status", "phase"}},
			{Header: "STEP", Path: []string{"status", "step"}},
		},
	},
	{
		Key: "certificaterotation", Name: "certificate-rotation", Aliases: []string{"certificaterotations", "certificate-rotations"},
		GVR:    schema.GroupVersionResource{Group: "operation.cattle.io", Version: "v1alpha1", Resource: "certificaterotations"},
		Policy: NSCluster, K8sKind: "CertificateRotation", Scope: Management, Deletable: true, Completable: false, Sensitive: true,
		WaitDefault: "condition=Succeeded", WaitFailsOn: []string{"Failed", "Canceled"}, CreateNotReversible: true,
		Binding:       safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Capability:    runtime.CapabilityRequirement{Tier: runtime.CapabilityDiscovery, Group: "operation.cattle.io", Version: "v1alpha1", Feature: "certificaterotations", Unsupported: "the CertificateRotation operation, which Rancher v2.16 added"},
		ObjectChecks:  importedDay2Checks("certificate-rotation", certificateRotationWarning, false),
		CreateWarning: certificateRotationWarning,
		GetDesc:       "Rancher v2.16 and later rotate the certificates of an imported RKE2 or K3s cluster from these objects, in the namespace named by the cluster's id (--cluster). An empty spec.args.services rotates every service.",
		Columns: []Column{
			{Header: "CLUSTER", Path: []string{"spec", "clusterRef", "name"}},
			{Header: "SERVICES", Path: []string{"spec", "args", "services"}, Join: true},
			{Header: "PAUSED", Path: []string{"spec", "paused"}, Bool: true},
			{Header: "PHASE", Path: []string{"status", "phase"}},
			{Header: "STEP", Path: []string{"status", "step"}},
		},
	},
	{
		// The columns are the CRD's printer columns.
		Key: "k3kcluster", Name: "k3k-cluster", Aliases: []string{"k3kclusters", "k3k-clusters"},
		GVR:    schema.GroupVersionResource{Group: "k3k.io", Version: "v1beta1", Resource: "clusters"},
		Policy: NSPlain, K8sKind: "Cluster", Scope: Downstream, Deletable: true, WaitDefault: "condition=Ready",
		Binding:    safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Capability: runtime.CapabilityRequirement{Tier: runtime.CapabilityDiscovery, Group: "k3k.io", Version: "v1beta1", Feature: "clusters", Downstream: true, Unsupported: "k3k controller", Remedy: K3kInstallRemedy},
		Columns: []Column{
			{Header: "MODE", Path: []string{"spec", "mode"}},
			{Header: "STATUS", Path: []string{"status", "phase"}},
			{Header: "POLICY", Path: []string{"status", "policyName"}},
		},
	},
	{
		// The MODE column is the CRD's printer column. ASSIGNED-PROJECTS is
		// the annotation in which the Rancher UI keeps the projects that it
		// assigns the policy to; the Rancher UI heads the column Assigned
		// Projects.
		Key: "virtualclusterpolicy", Name: "virtual-cluster-policy", Aliases: []string{"virtualclusterpolicies", "virtual-cluster-policies", "vcp"},
		GVR:    schema.GroupVersionResource{Group: "k3k.io", Version: "v1beta1", Resource: "virtualclusterpolicies"},
		Policy: NSNone, K8sKind: "VirtualClusterPolicy", Scope: Downstream, Deletable: true, Completable: true, Sensitive: true, CreateNotReversible: true,
		Binding:      safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Capability:   runtime.CapabilityRequirement{Tier: runtime.CapabilityDiscovery, Group: "k3k.io", Version: "v1beta1", Feature: "virtualclusterpolicies", Downstream: true, Unsupported: "k3k controller", Remedy: K3kInstallRemedy},
		ObjectChecks: &ObjectChecks{Patch: virtualClusterPolicyPatchCheck},
		GetDesc: "Lists the VirtualClusterPolicies (k3k.io) of the host cluster (--cluster). The k3k controller applies a policy to each namespace of that cluster " +
			"that has the label policy.k3k.io/policy-name with the policy's name, and to the k3k Clusters in the namespace. " +
			"MODE is spec.allowedMode, the only mode that a k3k Cluster in such a namespace may have. " +
			"ASSIGNED-PROJECTS is the annotation policy.k3k.io/ui-project-ids, in which the Rancher UI keeps the projects that it assigns the policy to.",
		CreateWarning: "the k3k controller applies the policy to every namespace of the host cluster whose label policy.k3k.io/policy-name has the name of the policy. " +
			"It creates, changes or deletes the NetworkPolicy, ResourceQuota and LimitRange of the policy there as its spec says. " +
			"It replaces or removes the pod-security.kubernetes.io labels, which a delete of the policy does not restore. " +
			"A k3k Cluster there whose mode is not spec.allowedMode gets the Ready condition False",
		DeleteCascadeWarning: "Kubernetes deletes the NetworkPolicy, ResourceQuota and LimitRange objects of the policy; " +
			"the k3k controller removes the label policy.k3k.io/policy-name from the namespaces of the policy, " +
			"removes their pod-security.kubernetes.io labels when the policy sets spec.podSecurityAdmissionLevel, " +
			"and can recreate the pods of the k3k Clusters there. A label stays when the controller cannot update a namespace. " +
			"While the controller is not running, every label stays, and a policy that has the finalizer of the controller stays too",
		DeleteDesc: "The k3k controller removes the finalizer policy.k3k.io/finalizer of the policy after it cleans up the namespaces of the policy, " +
			"and the wait ends when the policy is gone. With no k3k controller running, a policy that has the finalizer stays and the wait ends at --timeout; " +
			"start the controller and it finishes the delete.",
		Columns: []Column{
			{Header: "MODE", Path: []string{"spec", "allowedMode"}},
			{Header: "ASSIGNED-PROJECTS", Path: []string{"metadata", "annotations", "policy.k3k.io/ui-project-ids"}},
		},
	},
	{
		// The catalog rows read the catalog objects of a cluster. Every
		// cluster has its own, hence Scope Downstream. The columns follow the
		// server's table for each CRD: the same field paths, and its headers
		// in capitals with a hyphen in place of each space.
		Key: "clusterrepo", Name: "clusterrepo", Aliases: []string{"clusterrepos"},
		GVR:    schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "clusterrepos"},
		Policy: NSNone, K8sKind: "ClusterRepo", Scope: Downstream, Deletable: false, Completable: true,
		NoDeleteReason:      "this CLI does not delete repositories",
		NoPatchReason:       "this CLI does not change repositories",
		NoCreateViaManifest: "this CLI adds only the Rancher extension repositories; to add one (<name> is partner-extensions, or rancher-ui-plugins on Rancher Prime), run `" + clierr.Rancher + " extension add-repository <name> --dry-run` and add --apply after reading the preview",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Columns: []Column{
			{Header: "HTTP-URL", Path: []string{"spec", "url"}},
			{Header: "ENABLED", Path: []string{"spec", "enabled"}},
			{Header: "GIT-REPO", Path: []string{"spec", "gitRepo"}},
			{Header: "GIT-BRANCH", Path: []string{"spec", "gitBranch"}},
			{Header: "DOWNLOAD-TIME", Path: []string{"status", "downloadTime"}},
		},
	},
	{
		Key: "app", Name: "app", Aliases: []string{"apps"},
		GVR:    schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "apps"},
		Policy: NSPlain, K8sKind: "App", Scope: Downstream, Deletable: false, Completable: true,
		NoDeleteReason:      "deleting an app object leaves its Helm release installed; to uninstall it (<name> is its name, <c> the cluster and <ns> its namespace), run `rancher app uninstall <name> --cluster <c> --namespace <ns> --dry-run` and add --apply --yes after reading the preview",
		NoPatchReason:       "Rancher creates and manages app objects from the Helm release; to change a release (<name> is its name, <c> the cluster and <ns> its namespace), run `" + clierr.Rancher + " app upgrade <name> --cluster <c> --namespace <ns> --dry-run` and add --apply --yes after reading the preview",
		NoCreateViaManifest: "Rancher creates an app when it installs a chart; to install one (<release> is the Helm release name, <c> the cluster, <ns> the namespace, <repo> the ClusterRepo and <chart> the chart), run `" + clierr.Rancher + " app install <release> --cluster <c> --namespace <ns> --repo <repo> --chart <chart> --dry-run` and add --apply after reading the preview",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Columns: []Column{
			{Header: "CHART", Path: []string{"spec", "chart", "metadata", "name"}},
			{Header: "VERSION", Path: []string{"spec", "chart", "metadata", "version"}},
			{Header: "RELEASE-NAME", Path: []string{"spec", "name"}},
			{Header: "RELEASE-VERSION", Path: []string{"spec", "version"}},
			{Header: "STATUS", Path: []string{"spec", "info", "status"}},
		},
		RedactPaths: [][]string{{"spec", "values"}, {"spec", "chart", "values"}, {"spec", "info", "notes"}},
	},
	{
		Key: "operation", Name: "operation", Aliases: []string{"operations"},
		GVR:    schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "operations"},
		Policy: NSPlain, K8sKind: "Operation", Scope: Downstream, Deletable: false, Completable: true,
		WaitDefault: "condition=Reconciling=False", WaitFailsOnStalled: true,
		StalledRemedy:       operationStalledRemedy,
		NoDeleteReason:      "this CLI does not delete operations",
		NoPatchReason:       "Rancher creates and manages operation objects; this CLI does not change them",
		NoCreateViaManifest: "Rancher creates an operation for each Helm command it runs",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Columns: []Column{
			{Header: "TARGET-NAMESPACE", Path: []string{"status", "podNamespace"}},
			{Header: "COMMAND", Path: []string{"status", "command"}, Join: true},
		},
		GetDesc:     "The columns follow the table the Rancher server returns. COMMAND shows the command's arguments joined with commas, and TARGET-NAMESPACE is the namespace of the pod that ran the command, where the Rancher UI's \"Tgt Namespace\" is the release's namespace.",
		RedactPaths: [][]string{{"status", "token"}},
	},
	{
		// Rancher's extension chart creates the UIPlugin and Rancher sets its
		// status. A UIPlugin lives in the
		// namespace of the chart's Helm release, which Rancher sets.
		Key: "uiplugin", Name: "uiplugin", Aliases: []string{"uiplugins"},
		GVR:    schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "uiplugins"},
		Policy: NSWorkspace, DefaultNamespace: "cattle-ui-plugin-system", K8sKind: "UIPlugin", Scope: Management, Deletable: false,
		NamespaceDesc:       "`namespace` of the UIPlugin (default: cattle-ui-plugin-system, where Rancher installs extensions)",
		NoDeleteReason:      "Helm deletes the UIPlugin of an extension chart when the extension is uninstalled, and the Rancher UI deletes the UIPlugin of an extension loaded from a URL when the extension is uninstalled there; to uninstall an extension chart, run `" + clierr.Rancher + " extension uninstall <name> --dry-run` and add --apply --yes after reading the preview",
		NoPatchReason:       "the chart of an extension creates the UIPlugin and Rancher sets its status; this CLI does not change a UIPlugin",
		NoCreateViaManifest: "this CLI does not load an extension from a URL",
		Binding:             safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Columns: []Column{
			{Header: "PLUGIN-NAME", Path: []string{"spec", "plugin", "name"}},
			{Header: "VERSION", Path: []string{"spec", "plugin", "version"}},
			{Header: "STATE", Path: []string{"status", "cacheState"}},
		},
	},
	{
		// Empty GVR version: ext.cattle.io is resolved via discovery at call
		// time; group absence means an older Rancher without the aggregated
		// imperative API (both kinds shipped in v2.12; the CLI's own
		// supported floor is now 2.14).
		Key: "token", Name: "token", Aliases: []string{"tokens"},
		GVR:    schema.GroupVersionResource{Group: "ext.cattle.io", Version: "", Resource: "tokens"},
		Policy: NSNone, K8sKind: "Token", Scope: Management, Deletable: true, Sensitive: true,
		Binding: safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable}, // Rancher Kubernetes Public API (semi-official list, 2026-07-30)
		// The ext.cattle.io store checks a uid precondition in its own code,
		// which no recorded response shows for a caller who may delete and not
		// get; the store responds to a caller without access to another user's
		// object with NOT_FOUND, not 403.
		DeleteNeedsGet: "the ext.cattle.io store checks the uid precondition in its own code",
		// Rancher sets this label on every ext token and lists a user's tokens by it.
		UserLabel: "cattle.io/user-id",
		Columns: []Column{
			// USER/KIND/EXPIRES/DESCRIPTION are plain strings on the wire;
			// there is still no EXPIRED bool column - EXPIRES carries the
			// signal.
			{Header: "USER", Path: []string{"spec", "userID"}},
			{Header: "KIND", Path: []string{"spec", "kind"}},
			{Header: "EXPIRES", Path: []string{"status", "expiresAt"}},
			{Header: "DESCRIPTION", Path: []string{"spec", "description"}},
		},
		// The create answer carries the token's value once, in status.bearerToken
		// and status.value; no other answer of the object does.
		RedactPaths: [][]string{{"status", "bearerToken"}, {"status", "value"}},
		// A manifest cannot create a token: `create token` shows the value
		// once under the once-only output rules.
		NoCreateViaManifest: "create tokens with '" + clierr.Rancher + " create token --dry-run' and add --apply --yes after reading the preview (the token's value is printed once)",
	},
	{
		// Not on the Rancher Kubernetes Public API list; deprecated in favor of
		// ext.cattle.io Token; still serving UI session tokens and derived tokens
		// in Rancher 2.15. The v3 Token type (pkg/apis/management.cattle.io/v3)
		// has its fields at the object root, not under spec/status.
		Key: "managementtoken", Name: "management-token", Aliases: []string{"managementtokens", "management-tokens", "v3token", "v3tokens"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "tokens"},
		Policy: NSNone, K8sKind: "Token", Scope: Management, Deletable: true, Sensitive: true,
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Deprecated},
		// Rancher sets this label on every v3 token and lists a user's tokens by it.
		UserLabel: "authn.management.cattle.io/token-userId",
		DeleteDesc: "When the token to delete is the token this command uses (from a login or RANCHER_CLI_TOKEN) and Rancher marks it as derived, the command sends the delete and does not wait: " +
			"the server refuses every read made with a deleted token. The result is deletion started with a note: log in again or, " +
			"if RANCHER_CLI_TOKEN holds the token, set it to another token or unset it. " +
			"The delete of the token this command uses reads it first and needs get.",
		Columns: []Column{
			// Plain strings, root-level fields on the v3 Token type (userId,
			// authProvider, expiresAt, description).
			{Header: "USER", Path: []string{"userId"}},
			{Header: "AUTH PROVIDER", Path: []string{"authProvider"}},
			{Header: "EXPIRES", Path: []string{"expiresAt"}},
			{Header: "DESCRIPTION", Path: []string{"description"}},
		},
		// management.cattle.io/v3 Token carries the raw credential at root-level
		// .token (writeOnly in Norman; plaintext when Rancher's token-hashing
		// feature is off, which is the default). Scrub it from every serialized
		// representation - get/list JSON/YAML output and patch diff entries.
		RedactPaths: [][]string{{"token"}},
		// A manifest cannot create a token: `create token` (the ext.cattle.io
		// kind) applies the key generation, TTL clamp and identity derivation
		// a new token needs.
		NoCreateViaManifest: "create tokens with '" + clierr.Rancher + " create token --dry-run' and add --apply --yes after reading the preview (it creates an ext.cattle.io Token)",
	},
	{
		Key: "kubeconfig", Name: "kubeconfig", Aliases: []string{"kubeconfigs"},
		GVR:    schema.GroupVersionResource{Group: "ext.cattle.io", Version: "", Resource: "kubeconfigs"},
		Policy: NSNone, K8sKind: "Kubeconfig", Scope: Management, Deletable: true, Sensitive: true,
		Binding: safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable}, // Rancher Kubernetes Public API (semi-official list, 2026-07-30)
		// The ext.cattle.io store checks a uid precondition in its own code,
		// which no recorded response shows for a caller who may delete and not
		// get; the store responds to a caller without access to another user's
		// object with NOT_FOUND, not 403.
		DeleteNeedsGet: "the ext.cattle.io store checks the uid precondition in its own code",
		Columns: []Column{
			// TTL and TOKENS/CLUSTERS are omitted: their exact wire paths
			// are not verified against a live server - not a renderer
			// limit. Add them once a server confirms the paths
			// (TOKENS/CLUSTERS would be Count-expressible).
			{Header: "SUMMARY", Path: []string{"status", "summary"}},
			// DESCRIPTION is wide-only: kubectl's own printer treats it (and
			// USER/CLUSTERS) as wide-only material too.
			{Header: "DESCRIPTION", Path: []string{"spec", "description"}, Wide: true},
		},
		// The create answer carries the kubeconfig once, in status.value.
		RedactPaths: [][]string{{"status", "value"}},
		// A manifest cannot create a kubeconfig: `create kubeconfig` prints it
		// once under the once-only output rules.
		NoCreateViaManifest: "create kubeconfigs with '" + clierr.Rancher + " create kubeconfig --dry-run' and add --apply --yes after reading the preview (the kubeconfig is printed once)",
	},

	{
		// K8sKind casing: derived from rancher's convert.Capitalize(driverName +
		// "Config") rule (dynamicschema.go:66-84,304-337; driver names from
		// machinedriver_data.go:24-39). "Amazonec2Config" is literal-confirmed in
		// rancher's own tests (status_test.go:70); the other four machine-config
		// kinds below follow the same capitalization rule but are not individually
		// literal-confirmed - verify against a real server before relying on the
		// exact casing.
		// Sensitive: false deliberately - these CONFIGS carry instance parameters
		// (region, size, image) for the node driver; credentials live in the
		// driver's cc-* Secret, not on this resource.
		Key: "amazonec2config", Name: "amazonec2config", Aliases: []string{"amazonec2configs"},
		GVR:    schema.GroupVersionResource{Group: MachineConfigGroup, Version: "v1", Resource: "amazonec2configs"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "Amazonec2Config", Scope: Management, Deletable: true,
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "azureconfig", Name: "azureconfig", Aliases: []string{"azureconfigs"},
		GVR:    schema.GroupVersionResource{Group: MachineConfigGroup, Version: "v1", Resource: "azureconfigs"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "AzureConfig", Scope: Management, Deletable: true,
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		// K8sKind "DigitaloceanConfig" confirmed against
		// rancher's convert.Capitalize(driverName+"Config") rule
		// (dynamicschema.go addConfigSchema) during the create
		// machine-config field-curation pass; field vocabulary lives in
		// machineconfigfields.go.
		Key: "digitaloceanconfig", Name: "digitaloceanconfig", Aliases: []string{"digitaloceanconfigs"},
		GVR:    schema.GroupVersionResource{Group: MachineConfigGroup, Version: "v1", Resource: "digitaloceanconfigs"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "DigitaloceanConfig", Scope: Management, Deletable: true,
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "harvesterconfig", Name: "harvesterconfig", Aliases: []string{"harvesterconfigs"},
		GVR:    schema.GroupVersionResource{Group: MachineConfigGroup, Version: "v1", Resource: "harvesterconfigs"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "HarvesterConfig", Scope: Management, Deletable: true,
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},
	{
		Key: "vmwarevsphereconfig", Name: "vmwarevsphereconfig", Aliases: []string{"vmwarevsphereconfigs"},
		GVR:    schema.GroupVersionResource{Group: MachineConfigGroup, Version: "v1", Resource: "vmwarevsphereconfigs"},
		Policy: NSWorkspace, DefaultNamespace: "fleet-default", K8sKind: "VmwarevsphereConfig", Scope: Management, Deletable: true,
		Binding: safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
	},

	{
		// The server-side registry of node drivers (management.cattle.io/v3
		// NodeDriver) - the discovery surface behind `create cluster`'s
		// node-driver mode. Read surface only for now: Deletable: false, and
		// Sensitive: true so the generated patch (toggling spec.active flips
		// driver availability platform-wide, like a setting/feature) escalates
		// to --yes. Column field paths follow rancher's NodeDriverSpec
		// (machine_types.go): displayName is a string; active and builtin are
		// BOOLS (Bool: true), rendered via the table renderer's bool fallback.
		// builtin is `json:"builtin,omitempty"` upstream, so a non-builtin
		// driver omits the field - Bool makes the absent field render "false"
		// instead of blank (active, `json:"active"`, is always present, but
		// is marked too: it is boolean-typed all the same).
		Key: "nodedriver", Name: "nodedriver", Aliases: []string{"nodedrivers"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "nodedrivers"},
		Policy: NSNone, K8sKind: "NodeDriver", Scope: Management, Deletable: false, Sensitive: true,

		Handle:  &Handle{Arg: "id", Lookup: []HandleField{{Path: []string{"spec", "displayName"}, Label: "display name"}}},
		ArgDesc: "node driver id (the NAME column of `rancher get nodedrivers`), not the display name",

		NoDeleteReason: "a node driver is deactivated by setting spec.active to false, not deleted; Rancher manages the built-in drivers",
		CreatedBy:      "Rancher creates the node drivers it ships with when it starts",
		Completable:    true,
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Columns: []Column{
			{Header: "DISPLAY NAME", Path: []string{"spec", "displayName"}},
			{Header: "ACTIVE", Path: []string{"spec", "active"}, Bool: true},
			{Header: "BUILTIN", Path: []string{"spec", "builtin"}, Bool: true},
			{Header: "URL", Path: []string{"spec", "url"}, Wide: true},
		},
	},

	{
		// Namespace = the cluster's management namespace; NSPlain gives the
		// --namespace flag. Deletable: false - the generic verb surface does not
		// delete CRTs. This row carries identity only: its get is
		// overridden to a Steve read and its patch is refused.
		Key: "clusterregistrationtoken", Name: "clusterregistrationtoken", Aliases: []string{"clusterregistrationtokens", "crt"},
		GVR:    schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "clusterregistrationtokens"},
		Policy: NSPlain, K8sKind: "ClusterRegistrationToken", Scope: Management, Deletable: false,
		NoDeleteReason: "this CLI does not delete cluster registration tokens",
		CreatedBy:      "Rancher creates a cluster registration token named default-token for each cluster, and one named system when it deploys the cluster agent",
		NamespaceDesc:  "the cluster's `id` (c-...), the namespace of its cluster registration tokens",
		Binding:        safety.Binding{Contract: safety.ContractInternal, Stability: safety.Beta},
		Columns:        []Column{{Header: "CLUSTER", Path: []string{"spec", "clusterName"}}},
	},
}

func All() []Kind { out := make([]Kind, len(table)); copy(out, table); return out }

// Bindings returns the contract bindings for generated generic ops: "get <Name>"
// and "patch <Name>" for every kind, and "delete <Name>" for deletable kinds.
// BuildRoot composes these with the bespoke resolver (single source per op).
func Bindings() map[string]safety.Binding {
	out := map[string]safety.Binding{}
	for _, k := range table {
		out["get "+k.Name] = k.Binding
		out["patch "+k.Name] = k.Binding
		if k.Deletable {
			out["delete "+k.Name] = k.Binding
		}
	}
	return out
}

// ProjectScopable reports whether --project applies to k. Three cases:
//   - a Downstream NSPlain kind validates/filters by project membership;
//   - the namespace kind itself (NSNone/Downstream) converts an unnamed
//     --project into a label-selector list rather than a rejection (Route's
//     default branch);
//   - a row with ProjectBackingNamespace reads the namespace from the
//     project's status.backingNamespace on the local cluster.
//
// Every other kind rejects a non-empty project outright. This is the single
// source of the rule; Route and the generated-command descriptor builders
// both consume it.
func ProjectScopable(k Kind) bool {
	if k.Policy == NSPlain && k.Scope == Downstream {
		return true
	}
	if k.ProjectBackingNamespace {
		return true
	}
	return k.Name == "namespace" && k.Policy == NSNone && k.Scope == Downstream
}

// LookupGVK resolves a manifest's apiVersion+kind to a table row. Group,
// VERSION, and K8sKind must all match - four rows share K8sKind "Cluster"
// across groups, and a version mismatch (apps/v1beta1 Deployment) must be
// rejected, never silently dispatched on the table's fixed GVR. Rows with an
// empty GVR.Version (CAPI) match any version of their group.
func LookupGVK(apiVersion, kind string) (Kind, bool) {
	group, version := "", apiVersion
	if before, after, ok := strings.Cut(apiVersion, "/"); ok {
		group, version = before, after
	}
	for _, k := range table {
		if k.K8sKind != kind || k.GVR.Group != group {
			continue
		}
		if wildcardVersionMatch(k.GVR.Version, version) {
			return k, true
		}
	}
	return Kind{}, false
}

// ByKey resolves a canonical key alone to a Kind: a Name or alias does
// not match, so a table keyed by Key cannot be satisfied by a spelling
// the surface accepts from an operator.
func ByKey(key string) (Kind, bool) {
	for _, k := range table {
		if k.Key == key {
			return k, true
		}
	}
	return Kind{}, false
}

// Lookup resolves a CLI-facing name, alias, or canonical key to a Kind.
func Lookup(q string) (Kind, bool) {
	for _, k := range table {
		if q == k.Name || q == k.Key {
			return k, true
		}
		if slices.Contains(k.Aliases, q) {
			return k, true
		}
	}
	return Kind{}, false
}

// Validate rejects Key duplicates and Name/Alias/Key collisions across kinds
// (BuildRoot calls it).
func Validate() error { return validateKinds(table) }

func validateKinds(ts []Kind) error {
	for _, k := range ts {
		if k.K8sKind == "" {
			return fmt.Errorf("kind %q has empty K8sKind", k.Name)
		}
		// Name is every generic create/patch/delete Effect's DisplayKind
		// (engine.PlanCreate/PlanUpdate/resources.PlanFromFetched pass it
		// straight through) - an empty value here would pass unnoticed
		// until checkPlan rejects the resulting Effect as a command bug on
		// the kind's first real mutation.
		if k.Name == "" {
			return fmt.Errorf("kind %q has empty Name", k.Key)
		}
		if k.DeleteDesc != "" && !k.Deletable {
			return fmt.Errorf("kind %q sets DeleteDesc but has no generated delete (Deletable is false)", k.Key)
		}
		if k.PatchDesc != "" && k.NoPatchReason != "" {
			return fmt.Errorf("kind %q sets PatchDesc but its generated patch is refused (NoPatchReason is set)", k.Key)
		}
		if k.DeleteNeedsGet != "" && !k.Deletable {
			return fmt.Errorf("kind %q sets DeleteNeedsGet but has no generated delete (Deletable is false)", k.Key)
		}
	}
	// Key uniqueness is its own pass: the self-Key exemption in the collision
	// pass below would otherwise mask two kinds sharing a Key.
	seenKeys := map[string]bool{}
	for _, k := range ts {
		if seenKeys[k.Key] {
			return fmt.Errorf("duplicate kind Key %q", k.Key)
		}
		seenKeys[k.Key] = true
	}
	// Checks run per kind in table order; the FIRST defect anywhere wins.
	// Identifier-collision and column-condition checks share this loop so a
	// single kind can trigger at most one error, and an earlier kind's defect
	// always takes precedence over a later kind's defect of a different type.
	seen := map[string]string{}
	for _, k := range ts {
		if problem := runtime.ValidCapabilityShape(k.Capability, k.Name); problem != "" {
			return fmt.Errorf("%s", problem)
		}
		if c := k.Capability; c.Tier == runtime.CapabilityDiscovery &&
			(c.Group != k.GVR.Group || c.Version != k.GVR.Version || c.Feature != k.GVR.Resource) {
			return fmt.Errorf("kind %q has a discovery capability for %s/%s %s, which differs from its resource %s/%s %s",
				k.Key, c.Group, c.Version, c.Feature, k.GVR.Group, k.GVR.Version, k.GVR.Resource)
		}
		// A discovery capability is read where the row's objects live: on
		// the target cluster for a Downstream row, on the local cluster
		// otherwise. The cluster it is read on is never part of a row.
		if c := k.Capability; c.Tier == runtime.CapabilityDiscovery && c.Downstream != (k.Scope == Downstream) {
			return fmt.Errorf("kind %q has a discovery capability with Downstream %t, but its scope is %s", k.Key, c.Downstream, k.Scope)
		}
		if k.Capability.Cluster != "" {
			return fmt.Errorf("kind %q sets the Cluster of its capability; it is set when a command runs", k.Key)
		}
		if k.ObjectChecks != nil && k.ObjectChecks.Delete != nil && !k.Deletable {
			return fmt.Errorf("kind %q sets ObjectChecks.Delete but has no generated delete (Deletable is false)", k.Key)
		}
		if k.NoCreateViaManifest != "" && (k.CreateNotReversible || (k.ObjectChecks != nil && k.ObjectChecks.Create != nil)) {
			return fmt.Errorf("kind %q sets CreateNotReversible or ObjectChecks.Create together with NoCreateViaManifest (a refused create has neither)", k.Key)
		}
		if slices.Contains(k.WaitFailsOn, "") {
			return fmt.Errorf("kind %q has an empty entry in WaitFailsOn", k.Key)
		}
		for _, id := range append([]string{k.Name, k.Key}, k.Aliases...) {
			if prev, dup := seen[id]; dup && prev != k.Key {
				return fmt.Errorf("kind identifier %q claimed by both %q and %q", id, prev, k.Key)
			}
			seen[id] = k.Key
		}
		if k.ProjectBackingNamespace && (k.Policy != NSPlain || k.Scope != Management) {
			return fmt.Errorf("kind %q sets ProjectBackingNamespace on a row that is not Management with a plain namespace", k.Key)
		}
		if k.SteveReadOnForbidden && k.Scope != Management && !slices.Contains(downstreamSteveReadKeys, k.Key) {
			return fmt.Errorf("kind %q sets SteveReadOnForbidden but is a downstream kind with no Steve read; the downstream kinds with a Steve read are %v", k.Key, downstreamSteveReadKeys)
		}
		if k.NamespaceDesc != "" {
			if k.Scope != Management || (k.Policy != NSPlain && k.Policy != NSWorkspace) {
				return fmt.Errorf("kind %q sets NamespaceDesc on a row that is not Management with a plain or workspace namespace", k.Key)
			}
			if strings.Count(k.NamespaceDesc, "`") != 2 {
				return fmt.Errorf("kind %q has a NamespaceDesc without exactly one backtick pair around the placeholder", k.Key)
			}
		}
		if k.ServerTable {
			if len(k.Columns) > 0 {
				return fmt.Errorf("kind %q sets ServerTable together with Columns (the server's table has its own columns)", k.Key)
			}
			if k.SystemFilter != nil {
				return fmt.Errorf("kind %q sets ServerTable together with SystemFilter (the server's table is shown as it is)", k.Key)
			}
			if len(k.RedactPaths) > 0 {
				return fmt.Errorf("kind %q sets ServerTable together with RedactPaths (the server's table is shown as it is)", k.Key)
			}
			if k.RedactReferences {
				return fmt.Errorf("kind %q sets ServerTable together with RedactReferences (the server's table is shown as it is)", k.Key)
			}
			if _, ok := steveTableBuilders[k.Key]; k.SteveReadOnForbidden && !ok {
				return fmt.Errorf("kind %q sets ServerTable together with SteveReadOnForbidden and has no table builder (the Steve API returns objects, and the text table is built from them when the server refuses the Table request)", k.Key)
			}
		}
		if k.RedactReferences && (k.NoPatchReason == "" || k.NoCreateViaManifest == "") {
			return fmt.Errorf("kind %q sets RedactReferences and must also set NoPatchReason and NoCreateViaManifest (the diff in a write preview does not hide references)", k.Key)
		}
		if k.CreatedBy != "" && k.NoCreateViaManifest != "" {
			return fmt.Errorf("kind %q sets CreatedBy together with NoCreateViaManifest (a refused create says what creates the objects)", k.Key)
		}
		if k.CreateWarning != "" && k.NoCreateViaManifest != "" {
			return fmt.Errorf("kind %q sets CreateWarning together with NoCreateViaManifest (a refused create shows no warning)", k.Key)
		}
		for _, col := range k.Columns {
			if col.Condition != "" && (len(col.Path) > 0 || len(col.AltPaths) > 0 || col.Bool) {
				return fmt.Errorf("kind %q column %q sets Condition together with Path/AltPaths/Bool", k.Key, col.Header)
			}
			if col.Condition != "" && !unicode.IsUpper(rune(col.Condition[0])) {
				return fmt.Errorf("kind %q column %q: Condition type %q must start with an uppercase letter (k8s CamelCase convention)", k.Key, col.Header, col.Condition)
			}
			if col.Join && (col.Bool || col.Condition != "" || len(col.AltPaths) > 0) {
				return fmt.Errorf("kind %q column %q sets Join together with Bool/Condition/AltPaths", k.Key, col.Header)
			}
			if col.Join && len(col.Path) == 0 {
				return fmt.Errorf("kind %q column %q sets Join without a Path", k.Key, col.Header)
			}
			if col.Default != "" && col.Bool {
				return fmt.Errorf("kind %q column %q sets Default together with Bool (both are absent-fallbacks)", k.Key, col.Header)
			}
			if len(col.Count) > 0 && (len(col.Path) > 0 || len(col.AltPaths) > 0 || col.Bool || col.Default != "" || col.Join || col.Condition != "") {
				return fmt.Errorf("kind %q column %q sets Count together with Path/AltPaths/Bool/Default/Join/Condition", k.Key, col.Header)
			}
		}
		if k.SystemFilter != nil {
			if len(k.SystemFilter.Path) == 0 {
				return fmt.Errorf("kind %q SystemFilter has an empty Path", k.Key)
			}
			if slices.Contains(k.SystemFilter.Path, "") {
				return fmt.Errorf("kind %q SystemFilter Path has an empty segment", k.Key)
			}
			if k.SystemFilter.Prefix == "" {
				return fmt.Errorf("kind %q SystemFilter has an empty Prefix", k.Key)
			}
			if k.SystemFilter.Label == "" {
				return fmt.Errorf("kind %q SystemFilter has an empty Label", k.Key)
			}
		}
		if k.UserLabel != "" {
			if k.Scope != Management || k.Policy != NSNone || k.ServerTable {
				return fmt.Errorf("kind %q sets UserLabel on a row that is not Management with no namespace, or that sets ServerTable", k.Key)
			}
			if len(validation.IsQualifiedName(k.UserLabel)) > 0 {
				return fmt.Errorf("kind %q UserLabel %q is not a valid label key", k.Key, k.UserLabel)
			}
		}
		if err := validateHandle(k); err != nil {
			return err
		}
		// Plural-first alias invariant: every row must register at least one
		// alias and Aliases[0] must equal plural(strings.ReplaceAll(k.Name,
		// "-", "")). hintToken relies on this to produce a resolvable CLI
		// token for the NOT_FOUND hint.
		if len(k.Aliases) == 0 {
			return fmt.Errorf("kind %q has no aliases; Aliases[0] must be the plural of the hyphen-stripped name", k.Name)
		}
		expected := Plural(strings.ReplaceAll(k.Name, "-", ""))
		if k.Aliases[0] != expected {
			return fmt.Errorf("kind %q: Aliases[0] must be the plural of the hyphen-stripped name (%q), got %q", k.Name, expected, k.Aliases[0])
		}
	}
	// Group+Resource uniqueness: ByGVR must resolve unambiguously. Two rows may
	// share a Resource name across different Groups (e.g. four "clusters" kinds
	// across management.cattle.io, provisioning.cattle.io, cluster.x-k8s.io, and
	// fleet.cattle.io), but no two rows may share the same Group+Resource - that
	// would make ByGVR return the wrong kind for whichever row comes second.
	// This check runs after the per-kind loop so that a per-kind defect (column,
	// alias) always takes precedence in the first-defect-wins ordering.
	seenGR := map[groupResource]string{}
	for _, k := range ts {
		gr := groupResource{k.GVR.Group, k.GVR.Resource}
		if prev, dup := seenGR[gr]; dup {
			return fmt.Errorf("kind rows %q and %q share Group+Resource {%q, %q}: ByGVR cannot distinguish them", prev, k.Key, k.GVR.Group, k.GVR.Resource)
		}
		seenGR[gr] = k.Key
	}
	return nil
}

// validateHandle rejects a Handle the generated verbs could not use: an
// argument name that is not a DNS-1123 label, a missing ArgDesc, and a lookup
// that names no field, an empty path or segment, or two fields with one
// label.
func validateHandle(k Kind) error {
	h := k.Handle
	if h == nil {
		return nil
	}
	if h.Arg == "" || len(validation.IsDNS1123Label(h.Arg)) > 0 {
		return fmt.Errorf("kind %q Handle.Arg %q must be a DNS-1123 word", k.Key, h.Arg)
	}
	if k.ArgDesc == "" {
		return fmt.Errorf("kind %q has a Handle and an empty ArgDesc", k.Key)
	}
	if len(h.Lookup) == 0 {
		return fmt.Errorf("kind %q Handle has an empty Lookup", k.Key)
	}
	labels := map[string]bool{}
	for _, f := range h.Lookup {
		if len(f.Path) == 0 {
			return fmt.Errorf("kind %q Handle.Lookup has an empty Path", k.Key)
		}
		if slices.Contains(f.Path, "") {
			return fmt.Errorf("kind %q Handle.Lookup path %v has an empty segment", k.Key, f.Path)
		}
		if f.Label == "" {
			return fmt.Errorf("kind %q Handle.Lookup path %v has an empty Label", k.Key, f.Path)
		}
		if labels[f.Label] {
			return fmt.Errorf("kind %q Handle.Lookup repeats the label %q", k.Key, f.Label)
		}
		labels[f.Label] = true
	}
	return nil
}

// K3kInstallRemedy is what the refusal of a command of a k3k.io kind says to do
// on a cluster that does not serve the k3k.io API: on Rancher Prime with the
// SUSE Virtual Clusters extension installed, use the Install K3K button, after
// installing the extension with extension add-repository and extension
// install; on any edition, create the namespace k3k-system and
// install the k3k chart into it with app install from a repository that
// offers it. The namespace may exist already, for example when k3k was
// removed and its CRDs and namespace stayed. The refusal writes the cluster's
// id in place of each <cluster>.
var K3kInstallRemedy = clierr.Text(
	"install k3k on that cluster. On Rancher Prime, with the SUSE Virtual Clusters extension installed, use the Install K3K button on the Virtual Clusters page of the cluster. ",
	clierr.Lead("To install the extension, run `"), clierr.NewCommand("extension add-repository").Placeholder("rancher-ui-plugins").Flag("--dry-run"),
	clierr.Lead("` (skip it when the repository is added) and add --apply after reading the preview, then run `"), clierr.NewCommand("extension install").Placeholder("virtual-clusters").Flag("--dry-run"),
	"` and add --apply after reading the preview. ",
	clierr.Lead("On any edition, run `"), clierr.NewCommand("create namespace").Placeholder("k3k-system").FlagText(" --cluster <cluster>").Flag("--dry-run"),
	clierr.Lead("` (skip it when the namespace k3k-system exists) and add --apply after reading the preview, then run `"), clierr.NewCommand("app install").Placeholder("k3k").FlagText(" --cluster <cluster> --namespace k3k-system --repo <repo> --chart k3k").Flag("--dry-run"),
	"` and add --apply after reading the preview, where <repo> is a ClusterRepo that offers the k3k chart")
