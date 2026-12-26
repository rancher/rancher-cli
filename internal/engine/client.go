// Package engine holds pure domain operations. It depends on the runtime
// contracts and safety types only - never on the provider adapter, the
// command-line parser, or the terminal.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/secret"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// LocalCluster is the management cluster's proxy id.
const LocalCluster = "local"

// FileSource is the port mutation commands use to read manifest/patch input.
// Path "-" reads the invocation's stdin. The surface implements it; engine
// code never touches os.Stdin (surface-neutral engine).
type FileSource interface {
	Read(path string) ([]byte, error)
}

// ClusterClient is the port for one cluster's Rancher-proxied k8s API
// (https://<rancher>/k8s/clusters/<id>). The dynamic implementation lives in
// internal/client/provider. Cluster-scoped resources pass ns == "". Writes
// take a dryRun flag (server-side dry-run). Delete takes a resourceVersion
// precondition; "" sends none, which only a dry run may do: a delete that is
// not a dry run with an empty resourceVersion is refused before any request.
type ClusterClient interface {
	Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error)
	// List lists objects in ns; selector "" lists all (no label filter).
	List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error)
	Create(ctx context.Context, gvr schema.GroupVersionResource, ns string, obj *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error)
	Update(ctx context.Context, gvr schema.GroupVersionResource, ns string, obj *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error)
	Delete(ctx context.Context, gvr schema.GroupVersionResource, ns, name, resourceVersion string, dryRun bool) error
	// Logs fetches a container's log per opts.
	Logs(ctx context.Context, ns, pod string, opts LogOptions) (string, error)
	// PostReview posts one authorization or authentication review and
	// returns the server's answer with its HTTP status and raw body kept.
	// error is non-nil only when no HTTP response was obtained (transport,
	// timeout, cancellation) or a 2xx body failed to decode or lacks the
	// fields the kind requires; every HTTP status, 2xx or not, returns a
	// nil error and a populated ReviewResponse. The kind set is closed.
	PostReview(ctx context.Context, req ReviewRequest) (ReviewResponse, error)
	// ServerResources lists the server's preferred-version resources.
	// Three outcomes: a complete list with a nil error; a PARTIAL list
	// together with a non-nil *DiscoveryIncomplete naming the group
	// versions the server could not describe (the list is still what the
	// server did describe, possibly empty); or nil and another error when
	// discovery failed outright. A caller that treats every error as
	// fatal loses only the partial list; a caller that needs to tell a
	// complete inventory from a survivor unwraps *DiscoveryIncomplete.
	ServerResources(ctx context.Context) ([]APIResource, error)
}

// TableAnswer is the server's answer to a table request: the decoded Table,
// or, when the server answered with the ordinary list or object instead,
// those objects. A reader chooses by Table: it is set for a Table, and
// otherwise Items holds the answer.
type TableAnswer struct {
	// Table is the server's Table. Each row's Object holds a
	// *metav1.PartialObjectMetadata when the server sent the row's object
	// (DecodeRowObjects).
	Table *metav1.Table
	// Items is the answer when Table is nil: the listed objects, possibly
	// none, or the one named object.
	Items []unstructured.Unstructured
}

// TableReader is implemented by a ClusterClient that can ask the cluster's
// API server for a kind's table, as kubectl does: the columns and cells the
// server's printers produce, with each row's object metadata. A command
// type-asserts it, as it does ClusterArgumentResolver; a command that
// requires it while its client lacks it has a bug. The arguments and the
// errors are those of List and Get.
type TableReader interface {
	ListTable(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) (TableAnswer, error)
	GetTable(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (TableAnswer, error)
}

// FieldSelectorLister is implemented by a ClusterClient that can list objects
// by a field selector, such as spec.nodeName=<node> for the pods of one node.
// A command type-asserts it, as it does TableReader; a command that requires
// it while its client lacks it has a bug. The arguments and the errors are
// those of List, with fieldSelector in place of the label selector.
type FieldSelectorLister interface {
	ListFieldSelector(ctx context.Context, gvr schema.GroupVersionResource, ns, fieldSelector string) (*unstructured.UnstructuredList, error)
}

// UIDDeleter is implemented by a ClusterClient that can delete with a uid
// precondition and return the uid in the server's response. A command
// type-asserts it, as it does TableReader; a command whose client lacks it
// sends no delete. With dryRun and an empty uid it sends no precondition and
// returns the uid in the server's response: details.uid of a Status, else
// metadata.uid of an object, and "" with a nil error when a 2xx response
// carries neither; nothing else of the response is kept. With a uid it sends
// preconditions.uid and returns "". A delete that is not a dry run with an
// empty uid is refused before any request. The errors are those of Delete.
type UIDDeleter interface {
	DeleteWithUID(ctx context.Context, gvr schema.GroupVersionResource, ns, name, uid string, dryRun bool) (string, error)
}

// DecodeRowObjects decodes each row's raw object of t into
// *metav1.PartialObjectMetadata. A row without an object is left as it is.
func DecodeRowObjects(t *metav1.Table) error {
	for i := range t.Rows {
		row := &t.Rows[i]
		if row.Object.Object != nil || len(row.Object.Raw) == 0 {
			continue
		}
		var meta metav1.PartialObjectMetadata
		if err := json.Unmarshal(row.Object.Raw, &meta); err != nil {
			return fmt.Errorf("could not read the object in row %d of the table: %w", i, err)
		}
		row.Object.Object = &meta
	}
	return nil
}

// LogOptions parameterizes a Logs call. SinceSeconds and TailLines are both
// pointers because nil (unset) and *0 (an explicit zero) are different
// requests to corev1.PodLogOptions - SinceSeconds' nil means "no limit" vs
// *0 meaning "since now" (silently empty output); TailLines' nil means "no
// limit" vs *0 meaning "request exactly zero lines". A plain int64 here
// would let a caller that forgets to set TailLines silently ask for zero
// lines instead of "no limit". Callers that only have a duration/count
// string must decide which one they mean before constructing this struct.
type LogOptions struct {
	Container    string
	TailLines    *int64
	SinceSeconds *int64
	Previous     bool
	Timestamps   bool
}

// ClusterClientFactory hands out per-cluster clients at call time (network
// deferred; memoized per invocation).
//
// The profile a run uses is NOT part of this port: the surface adapter
// builds the profile object from the run's config, outside the engine.
type ClusterClientFactory interface {
	Cluster(ctx context.Context, clusterID string) (ClusterClient, error)
	// ImpersonatedCluster is Cluster with an Impersonate-User header on
	// every request. The identity is part of the memo key: two subjects
	// never share a client.
	ImpersonatedCluster(ctx context.Context, clusterID string, as Impersonation) (ClusterClient, error)
	// ResolveCluster maps a cluster display name or id to its cluster id
	// (rancher-ai-mcp GetClusterID semantics); "" and LocalCluster
	// short-circuit to LocalCluster. Memoized per invocation.
	ResolveCluster(ctx context.Context, nameOrID string) (string, error)
}

// ClusterArgumentResolver is implemented by a ClusterClientFactory whose
// ResolveCluster warning names the --cluster flag: ResolveClusterArgument
// is the same lookup for a value given as a positional argument or as one
// entry of a list flag such as --clusters, worded without a flag.
type ClusterArgumentResolver interface {
	ResolveClusterArgument(ctx context.Context, nameOrID string) (string, error)
}

// ResolveClusterArgument resolves a cluster a command names by positional
// argument or list entry: clients' ResolveClusterArgument when it has one,
// else its ResolveCluster.
func ResolveClusterArgument(ctx context.Context, clients ClusterClientFactory, nameOrID string) (string, error) {
	if r, ok := clients.(ClusterArgumentResolver); ok {
		return r.ResolveClusterArgument(ctx, nameOrID)
	}
	return clients.ResolveCluster(ctx, nameOrID)
}

// ProjectRef is one project the caller can read: its id (metadata.name) and
// its display name.
type ProjectRef struct{ ID, DisplayName string }

// ProjectNameLister is implemented by a ClusterClientFactory that can list the
// projects the caller can read on one cluster. The generated verbs use it, on
// a miss, to tell a caller who typed a project's display name which id it
// has; a factory without it leaves the miss as the server answered it.
type ProjectNameLister interface {
	ListProjects(ctx context.Context, clusterID string) ([]ProjectRef, error)
}

// RootClient is the GET-only port for reads against the Rancher server
// ROOT (Steve /v1 collections, the channel-server release routes) - the
// surfaces ClusterClient's per-cluster /k8s/clusters/<id> proxy cannot
// reach. GET-only BY DESIGN: no write verb exists on this port, keeping
// the zero-Norman / writes-through-CRDs posture structural. Every call sends
// the session's credentials, including to routes that happen to be
// unauthenticated server-side - one policy, no anonymous special-casing.
type RootClient interface {
	// GetJSON GETs path (absolute, starting "/") against the server root
	// and returns the response body. A non-2xx answer is classified by
	// clierr's status table, and clierr.HTTPStatus reads its status.
	GetJSON(ctx context.Context, path string) ([]byte, error)
}

// RootClientFactory hands out the root client at call time, mirroring
// ClusterClientFactory's deferred-network shape.
type RootClientFactory interface {
	Root() (RootClient, error)
}

// ActionClient is the one port that POSTs a steve action: a Rancher API
// action on a Rancher resource, such as a chart install on a ClusterRepo.
// RootClient stays GET-only; nothing else here sends a steve write.
type ActionClient interface {
	// PostAction POSTs body, a JSON document, to path (absolute, starting
	// "/v1/" or "/k8s/clusters/<id>/v1/", with its ?action= query) against
	// the server root, with the caller's credential, once: it never retries,
	// whatever the answer or the transport error. It reads at most 1 MiB
	// of the answer and returns the 2xx answer body. A 500, a 502 and a 504
	// are an *ActionOutcomeUnknown, as is any error once the server may have
	// the whole request (httpx.TraceWrite): Rancher responds with 500 for an
	// error it meets after it started the run, and the cluster proxy may
	// respond with 502 or 504 after the cluster accepted the request. Every
	// other non-2xx response is an *ActionRefused. An error before the server
	// may have the whole request sent nothing.
	PostAction(ctx context.Context, path string, body []byte) ([]byte, error)
}

// ActionClientFactory hands out the action client at call time.
type ActionClientFactory interface {
	Action() (ActionClient, error)
}

// NodeAction is a Rancher action on a node that the node action client sends.
type NodeAction string

const (
	// NodeActionDrain is the drain action, which takes the five drain options
	// as its body.
	NodeActionDrain NodeAction = "drain"
	// NodeActionStopDrain is the stop drain action, which takes no body.
	NodeActionStopDrain NodeAction = "stopDrain"
)

// Valid reports whether a is one of the two node actions.
func (a NodeAction) Valid() bool {
	return a == NodeActionDrain || a == NodeActionStopDrain
}

// NormanNode is what the node action client reads of a node from Rancher's
// Norman API: the node's state and the names of the actions Rancher offers on
// it.
type NormanNode struct {
	// State is the node's state as the response gives it.
	State string
	// Actions are the sorted names of the response's actions map.
	Actions []string
	// HasActions is false when the response has no actions key or its map is
	// empty.
	HasActions bool
}

// Offers reports whether the node's actions map has the action.
func (n NormanNode) Offers(a NodeAction) bool {
	return slices.Contains(n.Actions, string(a))
}

// NodeActionClient is the port that reads a node from Rancher's Norman API
// and sends a node action to it, for a caller with no access to Rancher's
// local cluster. Nothing else here sends a Norman request except
// CloudCredentialClient and NormanClusterClient. The reads and the writes go
// through the caller's credential.
type NodeActionClient interface {
	// GetNode reads node nodeID of cluster clusterID. A non-2xx response is
	// classified by clierr's status table, and clierr.HTTPStatus reads its
	// status. A 2xx response that is not a JSON object, or whose actions is
	// present and not a map, is an error.
	GetNode(ctx context.Context, clusterID, nodeID string) (NormanNode, error)
	// PostNodeAction sends action once, with body, a JSON document, or with
	// no body and no Content-Type header when body is nil. It never retries,
	// whatever the response or the transport error. A 500, a 502 and a 504 are
	// an *ActionOutcomeUnknown, as is any error once the server may have the
	// whole request (httpx.TraceWrite). Every other non-2xx response is an
	// *ActionRefused. An error before the server may have the whole request
	// sent nothing, and so does an action that is not one of the two
	// NodeAction values.
	PostNodeAction(ctx context.Context, clusterID, nodeID string, action NodeAction, body []byte) error
}

// NodeActionClientFactory hands out the node action client at call time.
type NodeActionClientFactory interface {
	NodeActions() (NodeActionClient, error)
}

// NormanClusterClient is the port that sends the update of a management
// Cluster through Rancher's Norman API, for a caller whose dry-run update
// through the local cluster's proxy was refused. The request goes through the
// caller's credential.
type NormanClusterClient interface {
	// UpdateCluster sends one PUT of cluster id with body, never retried, with
	// no query. A 500, a 502 and a 504 are an *ActionOutcomeUnknown, as is any
	// error once the server may have the whole request (httpx.TraceWrite).
	// Every other non-2xx response is an *ActionRefused. An error before the
	// server may have the whole request sent nothing.
	UpdateCluster(ctx context.Context, id string, body NormanClusterBody) error
}

// NormanClusterClientFactory hands out the Norman cluster client at call time.
type NormanClusterClientFactory interface {
	NormanClusters() (NormanClusterClient, error)
}

// NormanClusterBody is the request body of a management Cluster update through
// Rancher's Norman API. Its JSON has the key name, the key ConfigKey (k3sConfig
// or rke2Config) with Changes when Changes has a key, and annotations when
// Annotations is not nil; nothing else.
type NormanClusterBody struct {
	// Name is the display name of the cluster, which Norman requires.
	Name string
	// ConfigKey is the key of the distribution's config: k3sConfig or
	// rke2Config.
	ConfigKey string
	// Changes are the fields the update sets under ConfigKey, nested as in
	// the object, with kubernetesVersion, which Rancher requires in every
	// config that a request carries; Norman merges nested maps into the
	// stored object.
	Changes map[string]any
	// Annotations, when not nil, are every annotation the cluster is to have:
	// Norman removes each annotation that is not in it, except keys that
	// contain cattle.io/.
	Annotations map[string]string
}

// MarshalJSON writes the body as the Norman API reads it.
func (b NormanClusterBody) MarshalJSON() ([]byte, error) {
	doc := map[string]any{"name": b.Name}
	if len(b.Changes) > 0 {
		doc[b.ConfigKey] = b.Changes
	}
	if b.Annotations != nil {
		doc["annotations"] = b.Annotations
	}
	return json.Marshal(doc)
}

// ActionOutcomeUnknown is the error of a Rancher write sent once, a steve
// action or a Norman request, whose request was sent but whose response did not
// tell whether the server ran it: the connection failed, or the call timed out
// or was stopped, once the server may have had the whole request
// (httpx.TraceWrite), or the server responded with 500, 502 or 504. Err
// is the transport error, or the server's response as clierr.ResponseError
// builds it, whose status clierr.HTTPStatus reads; the cloud credential client
// builds the Err of a response from the status and a fixed text only, and it
// has no server text. Body is the server's response, read up to a bound, and a
// classifier hides the values the request carried from it before it shows any
// of it (FilteredOutcome).
type ActionOutcomeUnknown struct {
	Err error
	// Body is the body of the server's answer, read up to a bound; nil
	// for a transport failure.
	Body []byte
}

func (e *ActionOutcomeUnknown) Error() string { return e.Err.Error() }

func (e *ActionOutcomeUnknown) Unwrap() error { return e.Err }

// ActionRefused is a non-2xx response to a Rancher write sent once, a steve
// action or a Norman request, that says the server did not run it. Err is the
// response as clierr's status table classifies it (its code, retry advice and
// hint, and its status, which clierr.HTTPStatus reads); for a steve action its
// message has the server's text as sent, and for the cloud credential client
// it has the status and a fixed text only. Body is the response's body, read up
// to a bound, and Request names the server, for a caller that classifies the
// response again after hiding what the request carried.
type ActionRefused struct {
	Err     *clierr.Error
	Body    []byte
	Request *clierr.Request
}

func (e *ActionRefused) Error() string { return e.Err.Error() }

func (e *ActionRefused) Unwrap() error { return e.Err }

// CloudCredentialClient is the one client that sends Rancher's Norman cloud
// credential requests: Rancher serves no other API that runs its credential
// checks. Each method sends one request and never retries, whatever the
// response or the transport error. A 500, a 502 or a 504, and an error once
// the server may have the whole request (httpx.TraceWrite), are an
// *ActionOutcomeUnknown; any other non-2xx response is an *ActionRefused. The
// Err of a response is built from the HTTP status and a fixed text only: never
// the response's text, which the caller reads from Body and filters. The Err
// of an error with no response is the transport's error. An error before the
// server may have the whole request sent nothing.
type CloudCredentialClient interface {
	// Create sends a create and returns the id Rancher responded with. It decodes
	// the id from the response and nothing else: the response may have decoded
	// config values.
	Create(ctx context.Context, body CloudCredentialBody) (id string, err error)
	// Update sends an update of the credential id.
	Update(ctx context.Context, id string, body CloudCredentialBody) error
	// Delete sends a delete of the credential id.
	Delete(ctx context.Context, id string) error
}

// CloudCredentialClientFactory hands out the cloud credential client at call
// time.
type CloudCredentialClientFactory interface {
	CloudCredentials() (CloudCredentialClient, error)
}

// CloudCredentialBody is the request body of a cloud credential create or
// update. Its document has the values the request sends as secret.Value, and
// the body prints as <hidden> in every format; only RequestJSON writes the
// values, and only the client that sends the request calls it. The methods have
// value receivers; a body inside another value prints <hidden> too.
type CloudCredentialBody struct {
	doc map[string]any
}

// NewCloudCredentialBody wraps doc, the JSON object the request sends.
func NewCloudCredentialBody(doc map[string]any) CloudCredentialBody {
	return CloudCredentialBody{doc: doc}
}

func (CloudCredentialBody) String() string             { return HiddenText }
func (CloudCredentialBody) GoString() string           { return HiddenText }
func (CloudCredentialBody) Format(f fmt.State, _ rune) { writeHiddenText(f) }
func (CloudCredentialBody) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(HiddenText)), nil
}
func (CloudCredentialBody) MarshalYAML() (any, error)    { return HiddenText, nil }
func (CloudCredentialBody) MarshalText() ([]byte, error) { return []byte(HiddenText), nil }

// writeHiddenText writes <hidden> for a Format method. fmt.Formatter returns no
// error: a failed write is the caller's writer failing, which fmt reports to
// its own caller through the writer, and nothing is left to do here.
func writeHiddenText(f fmt.State) {
	if _, err := io.WriteString(f, HiddenText); err != nil {
		return
	}
}

// RequestJSON is the one encoding that writes the values: the request body. It
// encodes a copy of the document with each secret.Value revealed, in nested
// objects and in lists. It returns an error before encoding when a Value is
// left at a position it does not reveal (a typed list or map, a struct) or the
// document is nested deeper than it can check; no request carries the
// placeholder <hidden> in place of a value.
func (b CloudCredentialBody) RequestJSON() ([]byte, error) {
	doc := maps.Clone(b.doc)
	pending := []any{doc}
	for len(pending) > 0 {
		last := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch c := last.(type) {
		case map[string]any:
			for k, v := range c {
				switch x := v.(type) {
				case secret.Value:
					c[k] = secret.Reveal(x)
				case map[string]any:
					copied := maps.Clone(x)
					c[k] = copied
					pending = append(pending, copied)
				case []any:
					copied := slices.Clone(x)
					c[k] = copied
					pending = append(pending, copied)
				}
			}
		case []any:
			for i, v := range c {
				switch x := v.(type) {
				case secret.Value:
					c[i] = secret.Reveal(x)
				case map[string]any:
					copied := maps.Clone(x)
					c[i] = copied
					pending = append(pending, copied)
				case []any:
					copied := slices.Clone(x)
					c[i] = copied
					pending = append(pending, copied)
				}
			}
		}
	}
	if holdsSecretValue(reflect.ValueOf(doc), 0) {
		return nil, errors.New("internal error: the request body has a secret value that RequestJSON does not reveal, or is nested too deep to check")
	}
	return json.Marshal(doc)
}

// maxBodyDepth is how deep holdsSecretValue looks. A document nested deeper
// counts as having a Value: the check refuses what it cannot inspect.
const maxBodyDepth = 64

// holdsSecretValue reports whether v has a secret.Value anywhere below it:
// in a map, a slice, an array, a pointer, an interface or a struct field, or
// is nested deeper than maxBodyDepth.
func holdsSecretValue(v reflect.Value, depth int) bool {
	if depth > maxBodyDepth {
		return true
	}
	if !v.IsValid() {
		return false
	}
	if v.Type() == reflect.TypeFor[secret.Value]() {
		return true
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		return !v.IsNil() && holdsSecretValue(v.Elem(), depth+1)
	case reflect.Map:
		for iter := v.MapRange(); iter.Next(); {
			if holdsSecretValue(iter.Key(), depth+1) || holdsSecretValue(iter.Value(), depth+1) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if holdsSecretValue(v.Index(i), depth+1) {
				return true
			}
		}
	case reflect.Struct:
		for _, field := range v.Fields() {
			if holdsSecretValue(field, depth+1) {
				return true
			}
		}
	}
	return false
}

// ServerBaseURLProvider exposes the canonical, resolved server base URL
// (scheme preserved, no trailing slash) - the SAME value RootClient's
// requests are built against, including a RANCHER_CLI_URL override or an
// http development server. Narrow by design: only a command that must
// construct a URL itself (discovery, and its degraded fallback) needs this;
// everything else goes through RootClient or ClusterClientFactory, which
// already have the base baked into their requests.
type ServerBaseURLProvider interface {
	ServerBaseURL() (string, error)
}

// ServerVersionProvider is implemented by a ClusterClientFactory that can
// report the connected server's version exactly as the server's unauthenticated
// version endpoint states it (for example "v2.14.5"; a dev or head build
// states no number). The answer is fetched at most once per invocation; a
// command that asks only after a request failed pays nothing on success.
type ServerVersionProvider interface {
	ServerVersion(ctx context.Context) (string, error)
}

// Edition is what the server says about itself on its version endpoint:
// Rancher Prime, a community build, or nothing a reader can tell. Unknown is
// not community: a caller must not treat it as false.
type Edition int

const (
	EditionUnknown Edition = iota
	EditionCommunity
	EditionPrime
)

// ServerEditionProvider is implemented by a ClusterClientFactory that can
// report the connected server's edition from the same memoized read of the
// version endpoint as ServerVersionProvider. A factory that does not implement
// it gives the commands that ask EditionUnknown.
type ServerEditionProvider interface {
	ServerEdition(ctx context.Context) (Edition, error)
}

// StoredLoginNamer is implemented by a ClusterClientFactory that knows which
// stored login its requests use: the name of the profile whose stored
// token is the bearer. The name is empty when the bearer comes from
// RANCHER_CLI_TOKEN or RANCHER_CLI_URL names a server other than the
// profile's, since no stored login is then in use.
type StoredLoginNamer interface {
	StoredLoginName() (string, error)
}

// SessionTokenNamer exposes the ID component of the current session's bearer
// credential - the part before ":" in the stored "id:secret" token. Only the
// ID (the token object name) is returned; the secret never crosses this
// boundary. Used by the management-token delete guard to detect when the
// target name matches the token backing the active session.
type SessionTokenNamer interface {
	// ActiveTokenID returns the name portion of the current session's bearer
	// token ("id" from "id:secret"). Returns "" when no credential is resolved
	// (not logged in). Never returns the secret half.
	ActiveTokenID() (string, error)
}
