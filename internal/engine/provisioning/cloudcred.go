package provisioning

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning/cloudcredfields"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/rancher/rancher-cli/internal/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	// cloudCredNamespace is the fixed namespace Rancher stores cloud
	// credentials in (norman proxy_store.go's cattle-global-data convention).
	cloudCredNamespace = "cattle-global-data"
	// cloudCredPrefix + a 5-char suffix is Rancher's cloud-credential secret
	// name pattern (norman proxy_store.go:440-446 + GenerateTypePrefix).
	cloudCredPrefix = "cc-"
	// displayNameAnnotation carries the user-facing name (rancher
	// credentialmapper.go:15-25); backfilled from the object name when absent.
	displayNameAnnotation = "field.cattle.io/name"
	// descriptionAnnotation carries the credential's description.
	descriptionAnnotation = "field.cattle.io/description"
	// credentialConfigMarker is the fixed substring every driver's data key
	// carries before its own config block (rancher credentialmapper.go:36-51;
	// literals validator.go:435, aks/handler.go:247, vsphere/handler.go:55,
	// cred/store.go:116) - the driver name is the key's prefix before this.
	credentialConfigMarker = "credentialConfig-"
)

// secretsGVR is the core/v1 Secrets resource cloud credentials are stored as.
var secretsGVR = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

// CloudCredRef is the resolved internal reference plus display metadata.
type CloudCredRef struct {
	// ID is the namespaced form the provisioning spec consumes:
	// "cattle-global-data:cc-xxxxx".
	ID          string `json:"id"`
	SecretName  string `json:"secretName"`  // "cc-xxxxx"
	DisplayName string `json:"displayName"` // annotation field.cattle.io/name (may equal SecretName for legacy entries)
	Driver      string `json:"driver"`      // derived from the <driver>credentialConfig- data-key prefix; "" if unidentifiable
}

// credentialLookup says how a command selects a cloud credential from the
// value the user typed. A function that resolves a credential takes it as an
// explicit parameter, so no call falls back to a default.
type credentialLookup int

const (
	// lookupForRead is the lookup of a command that only reads: the value is a
	// credential id or a display name.
	lookupForRead credentialLookup = iota + 1
	// lookupForChange is the lookup of a mutation that takes a cloud
	// credential: the value is a credential id only, the Secret name with or
	// without "cattle-global-data:".
	lookupForChange
)

// ResolveCloudCredential resolves nameOrID to exactly one credential for the
// command that calls it. With lookupForRead the value is an id (with or
// without the "cattle-global-data:" prefix) or a display name under the
// shared match rule; with lookupForChange it is an id only (see
// resolveCredential). Reads Secret objects but retains ONLY key names +
// metadata - never a data value. The Kubernetes authorizer's refusal of the
// GET by id gets the hint that names get on secrets: the command reads the
// credential before it writes the object that uses it. roots lists the
// credentials through the Steve API after the Kubernetes API refuses the list;
// nil reads the Kubernetes list only. The warning is the one of a Steve list
// that failed or, with lookupForRead, the one of MatchOne.
func ResolveCloudCredential(ctx context.Context, clients engine.ClusterClientFactory, roots engine.RootClientFactory, nameOrID string, lookup credentialLookup) (CloudCredRef, string, error) {
	rec, warning, err := resolveCredential(ctx, clients, roots, nameOrID, "--cloud-credential", lookup)
	if err != nil {
		return CloudCredRef{}, "", engine.WithMissingGetHint(err, "command", "cloud-credential", secretsGVR, cloudCredNamespace, credentialSecretName(nameOrID), "")
	}
	return refFrom(rec), warning, nil
}

// credentialSecretName is the name of the Secret that nameOrID names. The
// namespaced id form (cattle-global-data:cc-...) names the same Secret as the
// name without the namespace. The hint of a refused GET must name what the GET
// asked for; the GET and the hint both take the name from here.
func credentialSecretName(nameOrID string) string {
	return strings.TrimPrefix(nameOrID, cloudCredNamespace+":")
}

// resolveCredential is ResolveCloudCredential's shared innards, returning
// the record so the read command can also derive Age from the creation time
// without a second resolve pass; flag is "" for a positional value. Every
// value pays one list (listCredentials): an id carries no type signal, and
// the match needs every credential's display name. roots is nil for a lookup
// that reads the Kubernetes list only.
//
// With lookupForRead, an id takes precedence over another credential's display
// name and the warning names the others; two display-name matches are
// AMBIGUOUS_SELECTION; no match is NOT_FOUND with candidates, after one GET
// by id for a credential the list did not carry. The record has no
// annotations: only a write sends them back.
//
// With lookupForChange the value selects a credential only by id, and the
// result has a warning only after a failed Steve list. A value that is only a
// display name is NOT_FOUND, with the credentials of that display name as
// candidates. A value typed without "cattle-global-data:" that is the id of
// one credential and the display name of another is AMBIGUOUS_SELECTION
// naming every one; the prefixed form selects the Secret of that name.
// Candidates are written with the prefix, which never resolves as ambiguous.
//
// Any other lookup, the zero value included, is an error before any request.
//
// Rancher grants a credential's creator its own Secret by name only, so a
// Kubernetes list refused with RBAC, which the Steve API did not list either,
// falls back to the GET by id when the value is a Secret name: a credential is
// the result, with no warning; a 404 or a Secret that is not a credential is
// NOT_FOUND with no candidates; any other GET error is returned. A Steve list
// that failed for another reason falls back to the same GET, with a warning
// that the display names were not checked. A Steve response with a value stops
// the lookup with no GET.
//
// After a Steve list, a match is read again by its id through the Kubernetes
// API, and the record is that read's. A Secret name that is not in the Steve
// list and whose GET responds with 403 is the NOT_FOUND of the list, as for a
// missing name.
//
// After a Steve list, lookupForChange reads the selected id again through the
// Kubernetes API (selectCredentialByID), and a value that is not an id in that
// list and whose read responds with 403 is NOT_FOUND.
//
// Never inspects `data` values - see the package doc.
func resolveCredential(ctx context.Context, clients engine.ClusterClientFactory, roots engine.RootClientFactory, nameOrID string, flag clierr.CommandWord, lookup credentialLookup) (credentialRecord, string, error) {
	switch lookup {
	case lookupForRead, lookupForChange:
	default:
		return credentialRecord{}, "", clierr.New(clierr.CodeGeneric, "internal error: this command did not say how to select a cloud credential")
	}
	client, err := clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return credentialRecord{}, "", err
	}
	name := credentialSecretName(nameOrID)
	secretName := len(validation.IsDNS1123Subdomain(name)) == 0
	t := engine.MatchText{Noun: "cloud credential", Plural: "cloud credentials", Flag: flag,
		NotFound: "cloud credential not found: " + nameOrID, NotFoundHint: clierr.NewCommand("get cloud-credential")}
	// shown is the record as the caller gets it: only a write sends the
	// annotations back.
	shown := func(rec credentialRecord) credentialRecord {
		if lookup != lookupForChange {
			rec.annotations = nil
		}
		return rec
	}

	records, viaSteve, err := listCredentials(ctx, client, roots)
	switch {
	case errors.Is(err, cloudcredfields.ErrValueNotLeftOut):
		return credentialRecord{}, "", err
	case err != nil && !viaSteve:
		if ce, ok := errors.AsType[*clierr.Error](err); !ok || ce.Code != clierr.CodeRBAC || !secretName {
			return credentialRecord{}, "", err
		}
		rec, gerr := readCredential(ctx, client, name, clierr.New(clierr.CodeNotFound, t.NotFound))
		return shown(rec), "", gerr
	case err != nil:
		if !secretName {
			return credentialRecord{}, "", err
		}
		warning := fmt.Sprintf("the CLI did not check whether another cloud credential has the display name %s, because the list through the Steve API failed", clierr.ShellQuote(name))
		rec, gerr := readCredential(ctx, client, name, clierr.New(clierr.CodeNotFound, t.NotFound))
		if gerr == nil {
			return shown(rec), warning, nil
		}
		if st, ok := clierr.HTTPStatus(gerr); ok && st == http.StatusForbidden {
			if ce, ok := errors.AsType[*clierr.Error](gerr); ok {
				return credentialRecord{}, "", ce.WithMessage(ce.Message).WithWarnings(warning)
			}
		}
		return credentialRecord{}, "", gerr
	}
	if lookup == lookupForChange {
		rec, err := selectCredentialByID(ctx, client, nameOrID, name, records, viaSteve, t)
		return rec, "", err
	}
	if viaSteve {
		t.NotFound = notFoundAmong + nameOrID
	}

	ids := make([]string, 0, len(records))
	byID := map[string]credentialRecord{}
	cands := make([]clierr.Candidate, 0, len(records))
	for _, rec := range records {
		ids = append(ids, rec.name)
		byID[rec.name] = rec
		cands = append(cands, clierr.Candidate{ID: rec.name, Name: rec.displayName})
	}

	id, warning, err := engine.MatchOne(name, ids, func(id string) string { return byID[id].displayName }, cands, t)
	if err == nil {
		if !viaSteve {
			return shown(byID[id]), warning, nil
		}
		// The object a command shows comes from the Kubernetes read.
		rec, gerr := readCredential(ctx, client, id, clierr.New(clierr.CodeNotFound, "cloud credential not found: "+nameOrID))
		if gerr != nil {
			return credentialRecord{}, "", gerr
		}
		return shown(rec), warning, nil
	}
	if ce, ok := errors.AsType[*clierr.Error](err); !ok || ce.Code != clierr.CodeNotFound || !secretName {
		return credentialRecord{}, "", err
	}
	// A credential the list did not carry yet: one GET by id.
	rec, gerr := readCredential(ctx, client, name, err)
	if gerr != nil && viaSteve {
		// The Kubernetes API responds with 403 to the GET of a name that does
		// not exist. The refusal is then the NOT_FOUND of the list.
		if st, ok := clierr.HTTPStatus(gerr); ok && st == http.StatusForbidden {
			return credentialRecord{}, "", err
		}
	}
	if gerr != nil {
		return credentialRecord{}, "", gerr
	}
	return shown(rec), "", nil
}

// selectCredentialByID is resolveCredential's lookupForChange: typed is
// the value as typed and name the Secret name it has after the optional
// prefix. The credential is the Secret named name, from candidates or, when
// the list did not carry it yet, from one GET. A value typed without the
// prefix that is also another credential's display name (compared exactly) is
// AMBIGUOUS_SELECTION: a credential's display name is its own Secret name
// when it has no annotation, which is no collision. After a Steve list
// (viaSteve), the credential is the record of the Kubernetes GET, never the
// Steve record, and a value that is not an id in that list and whose GET
// responds with 403 is NOT_FOUND.
func selectCredentialByID(ctx context.Context, client engine.ClusterClient, typed, name string, candidates []credentialRecord, viaSteve bool, t engine.MatchText) (credentialRecord, error) {
	var byID *credentialRecord
	var sameDisplay []credentialRecord
	for i := range candidates {
		switch rec := &candidates[i]; {
		case rec.name == name:
			byID = rec
		case rec.displayName == name:
			sameDisplay = append(sameDisplay, *rec)
		}
	}
	ambiguous := typed == name && len(sameDisplay) > 0
	if byID == nil {
		notFound := clierr.New(clierr.CodeNotFound, t.NotFound).
			WithCandidatesMatchesFirst(prefixedCandidates(candidates), name).WithHintCommand(t.NotFoundHint)
		if viaSteve && len(sameDisplay) == 0 {
			notFound = clierr.New(clierr.CodeNotFound, notFoundAmong+typed).
				WithCandidatesMatchesFirst(prefixedCandidates(candidates), name).WithHintCommand(t.NotFoundHint)
		}
		if len(sameDisplay) > 0 {
			isDisplayName := name + " is a display name"
			notFound = clierr.New(clierr.CodeNotFound, t.NotFound+"; the command takes the credential id, and "+isDisplayName).
				WithCandidatesMatchesFirst(prefixedCandidates(sameDisplay), name).WithHintCommand(t.NotFoundHint)
		}
		if len(validation.IsDNS1123Subdomain(name)) > 0 {
			return credentialRecord{}, notFound
		}
		// A credential the list did not carry yet: one GET by id.
		rec, err := readCredential(ctx, client, name, notFound)
		if err != nil {
			if viaSteve {
				// The Kubernetes API responds with 403 to the GET of a name that
				// does not exist. After a Steve list the value is then a missing
				// name.
				if st, ok := clierr.HTTPStatus(err); ok && st == http.StatusForbidden {
					return credentialRecord{}, notFound
				}
			}
			return credentialRecord{}, err
		}
		byID = &rec
	} else if viaSteve && !ambiguous {
		// A write takes the resourceVersion, uid and annotations of the
		// Kubernetes read, never those of the Steve list.
		rec, err := readCredential(ctx, client, name, clierr.New(clierr.CodeNotFound, "cloud credential not found: "+typed))
		if err != nil {
			return credentialRecord{}, err
		}
		byID = &rec
	}
	if !ambiguous {
		return *byID, nil
	}
	matches := append([]credentialRecord{*byID}, sameDisplay...)
	return credentialRecord{}, clierr.New(clierr.CodeAmbiguousSelection,
		fmt.Sprintf("%d %s match %s: one has it as its id and the others have it as their display name; to use one, give its id as %s<id>",
			len(matches), t.Plural, clierr.ShellQuote(typed), cloudCredNamespace+":")).
		WithCandidates(prefixedCandidates(matches))
}

// prefixedCandidates lists records as candidates, sorted by id, each id written
// with "cattle-global-data:" so a candidate can be passed as typed.
func prefixedCandidates(records []credentialRecord) []clierr.Candidate {
	out := make([]clierr.Candidate, 0, len(records))
	for _, rec := range records {
		out = append(out, clierr.Candidate{ID: cloudCredNamespace + ":" + rec.name, Name: rec.displayName})
	}
	slices.SortFunc(out, func(a, b clierr.Candidate) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// storedCredential is the Secret readStoredCredential reads for patch and delete: the
// reference and the metadata the write needs. The annotations go only into the
// body of an update and, for the name and the description, the preview's diff;
// no `data` value is kept.
type storedCredential struct {
	ref             CloudCredRef
	resourceVersion string
	uid             string
	annotations     map[string]string
}

// readStoredCredential resolves nameOrID as ResolveCloudCredential does under
// lookup, and returns the Secret's resourceVersion, uid and annotations with
// the reference. It reads key names and metadata only. The warning says that a
// failed Steve list left the display names unchecked; it is empty otherwise.
// verb is the verb of the write, in the hint of a refused GET.
func readStoredCredential(ctx context.Context, clients engine.ClusterClientFactory, roots engine.RootClientFactory, nameOrID, verb string, lookup credentialLookup) (storedCredential, string, error) {
	rec, warning, err := resolveCredential(ctx, clients, roots, nameOrID, "", lookup)
	if err != nil {
		return storedCredential{}, "", engine.WithMissingGetHint(err, "command", "cloud-credential", secretsGVR, cloudCredNamespace, credentialSecretName(nameOrID), verb)
	}
	return storedCredential{
		ref:             refFrom(rec),
		resourceVersion: rec.resourceVersion,
		uid:             rec.uid,
		annotations:     rec.annotations,
	}, warning, nil
}

// refFrom builds the public CloudCredRef from a record, which has metadata
// and the names of the data keys only.
func refFrom(rec credentialRecord) CloudCredRef {
	return CloudCredRef{
		ID:          cloudCredNamespace + ":" + rec.name,
		SecretName:  rec.name,
		DisplayName: rec.displayName,
		Driver:      rec.driver,
	}
}

// now is Age's clock, overridden in tests for a deterministic duration -
// the same seam the kind-table renderer's AGE column uses.
var now = time.Now

// ageFrom renders the creation time with duration.HumanDuration - the
// formatter kubectl's own AGE column uses (translateTimestampSince). A
// zero time renders blank, a deliberate house deviation from kubectl's own
// "<unknown>" placeholder: no fabricated values, no placeholders.
func ageFrom(created time.Time) string {
	if created.IsZero() {
		return ""
	}
	return duration.HumanDuration(now().Sub(created))
}

// cloudCredRow is one `get cloud-credential` row: the resolved ref plus a
// display-only Age. creationTimestamp is metadata, not a `data` value, so
// adding it here does not weaken the hygiene guarantee.
type cloudCredRow struct {
	CloudCredRef
	Age string `json:"age"`
}

func rowFrom(rec credentialRecord) cloudCredRow {
	return cloudCredRow{CloudCredRef: refFrom(rec), Age: ageFrom(rec.created)}
}

// cloudCredRows is `get cloud-credential`'s payload; it implements
// output.Tabular so `-o table` shows NAME/DISPLAY NAME/DRIVER/AGE - secret
// material never appears in a column.
type cloudCredRows []cloudCredRow

func (r cloudCredRows) Columns() []string { return []string{"NAME", "DISPLAY NAME", "DRIVER", "AGE"} }

func (r cloudCredRows) Rows() [][]string {
	out := make([][]string, 0, len(r))
	for _, row := range r {
		driver := row.Driver
		if driver == "" {
			driver = "<none>"
		}
		out = append(out, []string{row.SecretName, row.DisplayName, driver, row.Age})
	}
	return out
}

type getCloudCredCmd struct {
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
}

// NewGetCloudCredential builds `get cloud-credential [name...]` (read-only
// listing: SecretName, DisplayName, Driver, Age - secret material NEVER
// shown); with names, the named credentials in the order typed. roots
// reads the list through the Steve API after the Kubernetes API refuses it.
func NewGetCloudCredential(clients engine.ClusterClientFactory, roots engine.RootClientFactory) runtime.Command {
	return &getCloudCredCmd{clients: clients, roots: roots}
}

func (c *getCloudCredCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:        "get cloud-credential",
		Usage:       "List cloud credentials or show the named ones (secret values never shown)",
		CommandType: runtime.ReadOnly,
		Args:        []runtime.ArgSpec{{Name: "name", Type: "stringSlice"}},
		Auth:        true,
		Shape:       runtime.ShapeTabular,
	}
}

func (c *getCloudCredCmd) Execute(ctx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	names := resources.TypedNames(in)
	if len(names) > 0 {
		var warnings []string
		reads := resources.NewNameReads("cloud credentials", func() clierr.Command { return clierr.NewCommand("get cloud-credential") })
		rows := make(cloudCredRows, 0, len(names))
		read := map[string]string{}
		for _, name := range names {
			rec, warning, err := resolveCredential(ctx, c.clients, c.roots, name, "", lookupForRead)
			if stop := reads.Add(name, err); stop != nil {
				return runtime.Result{}, stop
			}
			if err != nil {
				continue
			}
			if first, ok := read[rec.name]; ok {
				return runtime.Result{}, resources.SameObjectError("cloud-credential", first, name)
			}
			read[rec.name] = name
			if warning != "" {
				warnings = append(warnings, warning)
			}
			rows = append(rows, rowFrom(rec))
		}
		if err := reads.Err(); err != nil {
			return runtime.Result{}, err
		}
		kind := "CloudCredential"
		if len(names) > 1 {
			kind += "List"
		}
		return runtime.Result{Kind: kind, Data: rows, Warnings: warnings}, nil
	}

	client, err := c.clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return runtime.Result{}, err
	}
	records, viaSteve, err := listCredentials(ctx, client, c.roots)
	if err != nil {
		return runtime.Result{}, err
	}
	rows := make(cloudCredRows, 0, len(records))
	for _, rec := range records {
		rec.annotations = nil // a read shows no annotation
		rows = append(rows, rowFrom(rec))
	}
	var warnings []string
	if viaSteve {
		warnings = []string{"only the cloud credentials you have permission to get are listed"}
	}
	return runtime.Result{Kind: "CloudCredentialList", Data: rows, Warnings: warnings}, nil
}

var _ runtime.ReadCommand = (*getCloudCredCmd)(nil)
