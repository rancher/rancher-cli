package safety

import (
	"bytes"
	"encoding/json"
)

// Action is the closed verb vocabulary for Effects. A strict superset of
// rancher-ai-mcp's PlanResource.Type (create|update|delete).
type Action string

const (
	ActionCreate Action = "create"
	ActionUpdate Action = "update"
	ActionDelete Action = "delete"
)

// Valid reports whether a is one of the closed enum values.
func (a Action) Valid() bool {
	switch a {
	case ActionCreate, ActionUpdate, ActionDelete:
		return true
	}
	return false
}

// Contract is the Rancher Kubernetes Public API membership designation for an
// operation. Public means the kind is on the semi-official Rancher Kubernetes
// Public API list; Internal means it is not cited there.
type Contract string

const (
	ContractPublic   Contract = "public"
	ContractInternal Contract = "internal"
)

// Stability is the support contract of an operation, independent of
// Contract: today's rows pair {public,stable} and {internal,beta}, and
// Deprecated's designated first row is the legacy v3 Token kind
// (Token.management.cattle.io - still serving UI session tokens and some
// derived tokens in Rancher 2.15), which will land as internal/deprecated
// with its writes behind --allow-deprecated.
type Stability string

const (
	Stable     Stability = "stable"
	Beta       Stability = "beta"
	Deprecated Stability = "deprecated"
)

// Binding is the resolved contract+stability for an operation.
type Binding struct {
	Contract  Contract
	Stability Stability
}

// The flags that gate a mutation, spelled as they are typed on the command line.
const (
	GateApply           = "--apply"
	GateYes             = "--yes"
	GateAllowDeprecated = "--allow-deprecated"
)

// RequiredGates lists the flags a real run of a mutation needs, in the order
// the refusal and the preview name them: --apply always, --yes for a
// destructive change, --allow-deprecated for a deprecated stability. The
// refusal of a run, the preview, the Effect and the schema manifest all take
// the list from here.
func RequiredGates(destructive bool, stability Stability) []string {
	gates := []string{GateApply}
	if destructive {
		gates = append(gates, GateYes)
	}
	if stability == Deprecated {
		gates = append(gates, GateAllowDeprecated)
	}
	return gates
}

// PreviewSource says where an Effect comes from. Every Plan sets one of the
// two values; the pipeline refuses any other, the empty value included.
type PreviewSource string

const (
	// PreviewServerDryRun is a preview from a server-side dry-run of the
	// same write the command then sends.
	PreviewServerDryRun PreviewSource = "serverDryRun"
	// PreviewServerReads is a preview built from server reads, for a
	// Rancher action or a Norman write the CLI does not preview with a server
	// dry-run. Such an Effect carries no resourceVersion precondition and no
	// conflict detection; a command may add its own check that reads the
	// object again before it writes.
	PreviewServerReads PreviewSource = "serverReads"
)

// Valid reports whether s is one of the two preview sources.
func (s PreviewSource) Valid() bool {
	return s == PreviewServerDryRun || s == PreviewServerReads
}

// WriteVia says which API a command's write goes through, for a command that
// has more than one path. The empty value means the command has one path,
// which PreviewSource describes.
type WriteVia string

const (
	// WriteViaKubernetesAPI is a write through the Kubernetes API of
	// Rancher's local cluster, with a server-side dry-run and a
	// resourceVersion precondition.
	WriteViaKubernetesAPI WriteVia = "kubernetesAPI"
	// WriteViaRancherAction is a write through a Rancher action, which has no
	// dry-run and no precondition.
	WriteViaRancherAction WriteVia = "rancherAction"
	// WriteViaNormanAPI is an update through Rancher's Norman API, which has no
	// dry-run and takes no resourceVersion.
	WriteViaNormanAPI WriteVia = "normanAPI"
)

// Valid reports whether w is one of the three paths.
func (w WriteVia) Valid() bool {
	return w == WriteViaKubernetesAPI || w == WriteViaRancherAction || w == WriteViaNormanAPI
}

// DiffEntry is a single field change in an Effect.
type DiffEntry struct {
	Path string `json:"path"`
	From any    `json:"from"`
	To   any    `json:"to"`
	// FromUnread is true when the command did not read the stored value; the
	// entry then has no `from`. It is not a field of the output.
	FromUnread bool `json:"-" yaml:"-"`
}

// MarshalJSON writes {path, from, to} in that order, with `from` null when it
// is nil, and {path, to} when FromUnread is set. The YAML and template
// outputs are built from this JSON. It does not escape `<`, `>` and `&`, as
// the JSON renderer does not.
func (d DiffEntry) MarshalJSON() ([]byte, error) {
	if d.FromUnread {
		return encodeEntry(struct {
			Path string `json:"path"`
			To   any    `json:"to"`
		}{d.Path, d.To})
	}
	return encodeEntry(struct {
		Path string `json:"path"`
		From any    `json:"from"`
		To   any    `json:"to"`
	}{d.Path, d.From, d.To})
}

// encodeEntry encodes v as JSON with HTML escaping off and without the
// newline the encoder appends.
func encodeEntry(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Object is one object a multi-object mutation acts on or reports: its kind
// and name, what the command did or will do to it (Outcome, a short phrase
// the command defines), and for a failure the error's code and message. A
// refusal reason for an object the command leaves alone rides in Message.
// Role is set only for a role binding: the value of its roleTemplateName or
// globalRoleName field, which is empty for a binding that has none. Every
// other object leaves it nil, and a nil Role is left out of the output.
type Object struct {
	Kind    string  `json:"kind"`
	Name    string  `json:"name"`
	Role    *string `json:"role,omitempty"`
	Outcome string  `json:"outcome"`
	Code    string  `json:"code,omitempty"`
	Message string  `json:"message,omitempty"`
}

// The outcomes of an Object, in the order text output lists them. A command
// uses the ones that apply to what it does.
const (
	OutcomeRancherKeeps    = "rancher keeps"
	OutcomeRancherDeletes  = "rancher deletes"
	OutcomeUnknown         = "unknown"
	OutcomeWillBeDeleted   = "will be deleted"
	OutcomeNotDeleted      = "not deleted"
	OutcomeBeingDeleted    = "being deleted"
	OutcomeDeletionStarted = "deletion started"
	OutcomeDeleted         = "deleted"
	OutcomeAlreadyGone     = "already gone"
	OutcomeFailed          = "failed"
	OutcomeNotAttempted    = "not attempted"
	OutcomeWillBeEvicted   = "will be evicted"
	OutcomeSkipped         = "skipped"
	OutcomeBlocksTheDrain  = "blocks the drain"
	OutcomeWillBeCreated   = "will be created"
	OutcomeCreated         = "created"
	OutcomeExists          = "exists"
	OutcomeWillBeReplaced  = "will be replaced"
	OutcomeReplaced        = "replaced"
)

// Effect is the preview of a mutation (from Plan): its Diff lists the fields
// the request sets or changes, and the server's dry-run still decides whether
// the preview succeeds. Contract and Stability are NOT serialized - the
// schema manifest is the single published source for those; the internal
// Binding continues to drive the --allow-deprecated gate in the pipeline.
// Cluster is set by the command's Plan.
type Effect struct {
	Action Action `json:"action"`
	Target string `json:"target"`
	// DisplayKind is the canonical CLI kind from the kind table (e.g.
	// "globalrolebinding", "management-token", "provisioning-cluster") -
	// NEVER an API plural or a Kubernetes kind. Every default-format
	// mutation text renders from DisplayKind, never from Target (an API
	// resource plural unsuited for display). A Plan that omits it is a
	// command bug (checkPlan).
	DisplayKind string `json:"displayKind"`
	// DisplayName is the resource name, or a generateName prefix plus "*"
	// for a preview whose real name is not yet known (dry-run text only -
	// the committed success identity is derived from the returned object
	// and never carries the "*" suffix). A Plan that omits it is a command
	// bug (checkPlan).
	DisplayName string `json:"displayName"`
	// PreviewSource says whether the preview comes from a server-side
	// dry-run or from server reads. A Plan that leaves it empty is a
	// command bug (checkPlan).
	PreviewSource     PreviewSource `json:"previewSource"`
	Cluster           string        `json:"cluster,omitempty"`
	Diff              []DiffEntry   `json:"diff,omitempty"`
	ResourceVersion   string        `json:"resourceVersion,omitempty"`
	ConflictDetection bool          `json:"conflictDetection"`
	Reversible        bool          `json:"reversible"`
	Destructive       bool          `json:"destructive"`
	// Gates are the flags a real run of the command needs, in the order
	// RequiredGates lists them. The pipeline sets them from Destructive and the
	// command's stability after Plan returns, and replaces any value a Plan set.
	// The refusal of a run does not read them.
	Gates []string `json:"gates"`
	// UID is the uid precondition of a delete of an object the caller cannot
	// get, taken from the response to its dry-run delete; a delete that sends
	// a resourceVersion precondition leaves it empty.
	UID string `json:"uid,omitempty"`
	// Objects lists the objects beyond Target that the command acts on or
	// reports, each with its outcome. Empty for a command that touches one
	// object, which leaves its output unchanged.
	Objects []Object `json:"objects,omitempty"`
	// WriteVia names the API the write goes through, for a command with more
	// than one path; every other command leaves it empty. checkPlan refuses
	// any other value than the two paths.
	WriteVia WriteVia `json:"writeVia,omitempty"`
	// Warnings are advisory preview notes rendered with the Effect BEFORE
	// confirmation (version-not-in-discovery, etcd-quorum impact, deletion
	// cascade). They never gate - gating is Action/Destructive/Stability's
	// job - they inform the user/agent deciding whether to --apply.
	// json:"-" DELIBERATELY: the Effect marshals inside the
	// envelope's data field, and renderEffect copies these into the
	// envelope's top-level warnings - serializing here too would emit
	// every warning twice (data.warnings + warnings).
	Warnings []string `json:"-"`
}
