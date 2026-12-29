package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning/cloudcredfields"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// credentialValueRefusal is the error of a Steve response that has a value of
// data although the request asked Steve to leave the values out.
const credentialValueRefusal = "the Steve API returned a cloud credential value that the CLI asked it to leave out; report this as a defect in rancher-cli"

// credentialRecord is one credential as the reader returns it: metadata and
// the names of the data keys. annotations is set only by a Kubernetes read
// and only a write reads it, to send it back; no output, warning or error
// reads it. displayName is backfilled from name as displayNameOf does.
// created is the zero time when the server wrote none or one that does not
// parse.
type credentialRecord struct {
	name, uid, resourceVersion, displayName, driver string
	created                                         time.Time
	annotations                                     map[string]string
}

// recordFrom converts a Secret that the Kubernetes API returned, for the list
// and for the GET by name. It reads metadata and the names of the data keys,
// never a value.
func recordFrom(obj *unstructured.Unstructured) credentialRecord {
	return credentialRecord{
		name:            obj.GetName(),
		uid:             string(obj.GetUID()),
		resourceVersion: obj.GetResourceVersion(),
		displayName:     displayNameOf(obj),
		driver:          driverFromDataKeys(obj),
		created:         obj.GetCreationTimestamp().Time,
		annotations:     obj.GetAnnotations(),
	}
}

// steveCredentialRow is one credential of the Steve list: the comparable row
// that steve.ReadCollection needs. It has no field for a value, because the
// Steve request leaves the values out and the decoder refuses any value.
type steveCredentialRow struct {
	name, uid, resourceVersion, created, displayName, driver string
}

// decodeSteveCredential decodes one item of the Steve list of the Secrets in
// cattle-global-data. A value of data that is not empty is the value refusal,
// with a fixed text. Every other error has a fixed text too and never the
// text of the decode error, which can quote a value.
func decodeSteveCredential(path string, index int, raw json.RawMessage) (string, steveCredentialRow, error) {
	s, err := cloudcredfields.DecodeSteveSecret(raw)
	switch {
	case errors.Is(err, cloudcredfields.ErrValueNotLeftOut):
		return "", steveCredentialRow{}, clierr.New(clierr.CodeGeneric, credentialValueRefusal).WithCause(cloudcredfields.ErrValueNotLeftOut)
	case err != nil:
		return "", steveCredentialRow{}, clierr.New(clierr.CodeGeneric, fmt.Sprintf("unexpected response from %s: item %d is not a Secret", path, index))
	case s.Metadata.Name == "":
		return "", steveCredentialRow{}, clierr.New(clierr.CodeGeneric, fmt.Sprintf("unexpected response from %s: item %d has no name", path, index))
	case s.Metadata.Namespace != cloudCredNamespace:
		return "", steveCredentialRow{}, clierr.New(clierr.CodeGeneric,
			fmt.Sprintf("unexpected response from %s: item %q is in namespace %q, not %q", path, s.Metadata.Name, s.Metadata.Namespace, cloudCredNamespace))
	}
	display := s.Metadata.Annotations.DisplayName
	if display == "" {
		display = s.Metadata.Name
	}
	return s.Metadata.Name, steveCredentialRow{
		name:            s.Metadata.Name,
		uid:             s.Metadata.UID,
		resourceVersion: s.Metadata.ResourceVersion,
		created:         s.Metadata.CreationTimestamp,
		displayName:     display,
		driver:          driverOfKeyNames(s.KeyNames()),
	}, nil
}

// listCredentials lists the cloud credentials the caller may read. It reads
// the Kubernetes list first. Rancher gives the creator of a credential get and
// list on that one Secret only. The Kubernetes API then refuses the list with
// 403 to a caller who may not list every Secret of the namespace; the Steve
// API lists the Secrets the caller may get. Only after a 403 it reads the
// Steve list once, as the caller, with excludeValues=data, every page. A Steve
// 403 or 404 says that Steve does not list them for the caller either, and
// returns the Kubernetes error. viaSteve reports that the records, or the
// error, came from the Steve list.
func listCredentials(ctx context.Context, client engine.ClusterClient, roots engine.RootClientFactory) (records []credentialRecord, viaSteve bool, err error) {
	list, err := client.List(ctx, secretsGVR, cloudCredNamespace, "")
	if err == nil {
		for _, obj := range credentialObjects(list) {
			records = append(records, recordFrom(obj))
		}
		return records, false, nil
	}
	if st, ok := clierr.HTTPStatus(err); !ok || st != http.StatusForbidden || roots == nil {
		return nil, false, err
	}
	rows, serr := steve.ReadCollection(ctx, steve.RootFactoryGetter(roots),
		steve.Request{Type: "secrets", Namespace: cloudCredNamespace, ExcludeValues: "data"}, decodeSteveCredential)
	if serr != nil {
		if steveListRefused(serr) {
			return nil, false, err
		}
		return nil, true, serr
	}
	for _, row := range rows {
		if !strings.HasPrefix(row.name, cloudCredPrefix) && row.driver == "" {
			continue
		}
		created, _ := time.Parse(time.RFC3339, row.created)
		records = append(records, credentialRecord{
			name: row.name, uid: row.uid, resourceVersion: row.resourceVersion,
			displayName: row.displayName, driver: row.driver, created: created,
		})
	}
	slices.SortFunc(records, func(a, b credentialRecord) int { return strings.Compare(a.name, b.name) })
	return records, true, nil
}

// steveListRefused reports whether err is a 403 or 404 response from Steve to
// the list of cloud credentials.
func steveListRefused(err error) bool {
	st, ok := clierr.HTTPStatus(err)
	return ok && (st == http.StatusForbidden || st == http.StatusNotFound)
}

// notFoundAmong is the start of the NOT_FOUND of a value that is not in a list
// read through the Steve API.
const notFoundAmong = "cloud credential not found among the cloud credentials you have permission to get: "

// readCredential reads one credential by its Secret name through the Kubernetes
// API, for a lookup by id and for the record of a write. The record has the
// resourceVersion, uid and annotations of that read. A missing Secret, or one
// that is not a credential, is notFound, which does not contain the name of the
// Secret behind the credential; any other error is returned as is. Rancher gives
// the creator permission to get its own Secret by name. The read then works
// after a refused list.
func readCredential(ctx context.Context, client engine.ClusterClient, name string, notFound error) (credentialRecord, error) {
	obj, err := client.Get(ctx, secretsGVR, cloudCredNamespace, name)
	switch {
	case clierr.IsNotFound(err):
		return credentialRecord{}, notFound
	case err != nil:
		return credentialRecord{}, err
	case len(credentialObjects(&unstructured.UnstructuredList{Items: []unstructured.Unstructured{*obj}})) == 0:
		return credentialRecord{}, notFound
	}
	return recordFrom(obj), nil
}

// readAgain reads the credential's Secret by name and refuses when its
// resourceVersion differs from the one the preview read: a patch or a delete
// stops, and nothing is sent. typed is the credential as the user typed it. verb
// is the verb of the write, in the hint of a refused read. It returns the
// credential's row.
func readAgain(ctx context.Context, clients engine.ClusterClientFactory, typed, name, verb, resourceVersion string) (CloudCredRef, error) {
	client, err := clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return CloudCredRef{}, err
	}
	obj, err := client.Get(ctx, secretsGVR, cloudCredNamespace, name)
	switch {
	case clierr.IsNotFound(err):
		return CloudCredRef{}, clierr.New(clierr.CodeNotFound, "cloud credential not found: "+typed).WithHintCommand(clierr.NewCommand("get cloud-credential"))
	case err != nil:
		return CloudCredRef{}, engine.WithMissingGetHint(err, "command", "cloud-credential", secretsGVR, cloudCredNamespace, name, verb)
	case obj.GetResourceVersion() != resourceVersion:
		return CloudCredRef{}, clierr.New(clierr.CodeConflict, "the cloud credential changed since the preview; try again").WithRetryable(true)
	}
	return refFrom(recordFrom(obj)), nil
}

// credentialObjects filters list to credential-shaped secrets: named with the
// cc- prefix, or whose first data key in sorted order that contains
// credentialConfig- has a driver name in front of it (the
// cattle.io/creator=norman label is corroborating in real Rancher data, not
// required here).
func credentialObjects(list *unstructured.UnstructuredList) []*unstructured.Unstructured {
	var out []*unstructured.Unstructured
	for i := range list.Items {
		obj := &list.Items[i]
		if strings.HasPrefix(obj.GetName(), cloudCredPrefix) || driverFromDataKeys(obj) != "" {
			out = append(out, obj)
		}
	}
	return out
}

// displayNameOf reads the field.cattle.io/name annotation, backfilling from
// the object's own name when absent (rancher credentialmapper.go:15-25).
func displayNameOf(obj *unstructured.Unstructured) string {
	if display := obj.GetAnnotations()[displayNameAnnotation]; display != "" {
		return display
	}
	return obj.GetName()
}

// driverFromDataKeys scans `data` KEY NAMES ONLY - never a value - with
// driverOfKeyNames.
func driverFromDataKeys(obj *unstructured.Unstructured) string {
	raw, ok := obj.Object["data"]
	if !ok {
		return ""
	}
	data, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	return driverOfKeyNames(keys)
}

// driverOfKeyNames returns, for the first key name containing
// "credentialConfig-", the prefix before that marker (rancher
// credentialmapper.go:36-51). Keys are sorted first so the choice is
// deterministic if a secret somehow carries more than one.
func driverOfKeyNames(keys []string) string {
	keys = slices.Clone(keys)
	sort.Strings(keys)
	for _, k := range keys {
		if before, _, ok := strings.Cut(k, credentialConfigMarker); ok {
			return before
		}
	}
	return ""
}
