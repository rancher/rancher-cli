package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning/cloudcredfields"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ccrStevePath is the one request of a Steve list of the cloud credentials
// that has one page.
const ccrStevePath = "/v1/secrets/cattle-global-data?excludeValues=data"

// ccrValue is a made-up value of a data key that no error, warning or record
// may have.
const ccrValue = "fake-cc-reader-value-0001"

// ccrRoot is the root client of a reader test: serve responds to each path,
// and the paths are recorded.
type ccrRoot struct {
	mu    sync.Mutex
	serve func(path string) ([]byte, error)
	paths []string
}

func (r *ccrRoot) GetJSON(_ context.Context, path string) ([]byte, error) {
	r.mu.Lock()
	r.paths = append(r.paths, path)
	r.mu.Unlock()
	return r.serve(path)
}

func (r *ccrRoot) requested() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.paths)
}

// ccrRoots hands out root, or fails with err.
type ccrRoots struct {
	root *ccrRoot
	err  error
}

func (f ccrRoots) Root() (engine.RootClient, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.root, nil
}

// ccrPages serves each path of pages and responds with 404 to any other.
func ccrPages(pages map[string]any) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		page, ok := pages[path]
		if !ok {
			return nil, clierr.ResponseError(http.MethodGet, http.StatusNotFound, nil)
		}
		if raw, ok := page.(string); ok {
			return []byte(raw), nil
		}
		return json.Marshal(page)
	}
}

// ccrList serves items as the one page of the Steve list.
func ccrList(items ...map[string]any) func(string) ([]byte, error) {
	return ccrPages(map[string]any{ccrStevePath: ccdSteveItems(items...)})
}

// ccrStatus responds with code to every request.
func ccrStatus(code int) func(string) ([]byte, error) {
	return func(string) ([]byte, error) { return nil, clierr.ResponseError(http.MethodGet, code, nil) }
}

// ccrSteveSecret is a Secret of cattle-global-data as the Steve API returns it
// with excludeValues=data: every key of data with the value "".
func ccrSteveSecret(name, display string, keys ...string) map[string]any {
	data := map[string]any{}
	for _, k := range keys {
		data[k] = ""
	}
	meta := map[string]any{"name": name, "namespace": cloudCredNamespace, "uid": "uid-" + name, "resourceVersion": "5", "creationTimestamp": "2024-01-01T00:00:00Z"}
	if display != "" {
		meta["annotations"] = map[string]any{displayNameAnnotation: display, "e2e/keep": ccrValue}
	}
	return map[string]any{"id": cloudCredNamespace + "/" + name, "type": "secret", "metadata": meta, "data": data}
}

// ccrKubernetesError is a Kubernetes API error with the status code.
func ccrKubernetesError(code int) error {
	status := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: int32(code), Message: "the server said no"}}
	return clierr.New(clierr.CodeGeneric, "kubernetes responded").WithCause(status)
}

// ccrClient is fakeClient with a GET that responds with the error of refused
// for the names in it.
type ccrClient struct {
	*fakeClient
	refused map[string]error
}

func (c *ccrClient) Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if err, ok := c.refused[name]; ok {
		c.mu.Lock()
		c.gets = append(c.gets, name)
		c.mu.Unlock()
		return nil, err
	}
	return c.fakeClient.Get(ctx, gvr, ns, name)
}

func (c *ccrClient) requested() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.gets)
}

// ccrFactory is fakeFactory over a ccrClient.
type ccrFactory struct {
	fakeFactory
	c *ccrClient
}

func (f ccrFactory) Cluster(context.Context, string) (engine.ClusterClient, error) { return f.c, nil }

// ccrRefusedList is a client whose Kubernetes list responds with 403 and whose
// GET has the given objects.
func ccrRefusedList(objects ...*unstructured.Unstructured) *ccrClient {
	byName := map[string]*unstructured.Unstructured{}
	for _, obj := range objects {
		byName[obj.GetName()] = obj
	}
	return &ccrClient{fakeClient: &fakeClient{listErr: ccdForbidden(), objects: byName}, refused: map[string]error{}}
}

func ccrNames(records []credentialRecord) []string {
	var out []string
	for _, r := range records {
		out = append(out, r.name)
	}
	return out
}

// TestCloudCredentialListReadsSteveOnlyAfterA403 asserts that listCredentials
// reads the Steve list only after the Kubernetes API responded with 403, with
// or without a Kubernetes Status, once, with excludeValues=data on every page;
// that it returns the Kubernetes error for any other Kubernetes error, for a
// missing root client and for a Steve 403 or 404; that any other Steve failure
// is returned as from Steve; and that the records are the credentials, with
// their fields and sorted by name.
func TestCloudCredentialListReadsSteveOnlyAfterA403(t *testing.T) {
	t.Parallel()
	forbidden := ccdForbidden()
	notAStatus := apierrors.NewGenericServerResponse(http.StatusForbidden, "list", schema.GroupResource{Resource: "secrets"}, "", "", 0, true)
	k8s401, k8s404, k8s500 := ccrKubernetesError(http.StatusUnauthorized), ccrKubernetesError(http.StatusNotFound), ccrKubernetesError(http.StatusInternalServerError)
	rootErr := errors.New("no root client")
	twoPages := ccrPages(map[string]any{
		ccrStevePath: map[string]any{"data": []any{ccrSteveSecret("cc-bbbbb", "B", "amazonec2credentialConfig-accessKey")}, "count": 2, "revision": "1", "continue": "page 2", "type": "collection"},
		"/v1/secrets/cattle-global-data?continue=page+2&excludeValues=data": map[string]any{"data": []any{ccrSteveSecret("cc-aaaaa", "A", "azurecredentialConfig-clientId")}, "count": 2, "revision": "1", "type": "collection"},
	})
	steveOK := ccrList(ccrSteveSecret("cc-zzzzz", "Z", "amazonec2credentialConfig-accessKey"), ccrSteveSecret("cc-aaaaa", "", "azurecredentialConfig-clientId"))
	k8sList := listOf(
		secretObj("cc-zzzzz", map[string]string{displayNameAnnotation: "Z"}, map[string]any{"amazonec2credentialConfig-accessKey": "eA=="}),
		secretObj("db-password", nil, map[string]any{"password": "eA=="}),
		secretObj("cc-aaaaa", nil, nil),
	)

	tests := []struct {
		name         string
		k8sErr       error
		serve        func(string) ([]byte, error)
		rootErr      error
		noRoots      bool
		wantNames    []string
		wantSteve    bool
		wantSameErr  bool
		wantErrIs    error
		wantStatus   int
		wantErrText  string
		wantRequests []string
	}{
		{name: "Kubernetes 200", serve: steveOK, wantNames: []string{"cc-zzzzz", "cc-aaaaa"}},
		{name: "Kubernetes 401", k8sErr: k8s401, serve: steveOK, wantSameErr: true},
		{name: "Kubernetes 404", k8sErr: k8s404, serve: steveOK, wantSameErr: true},
		{name: "Kubernetes 500", k8sErr: k8s500, serve: steveOK, wantSameErr: true},
		{name: "Kubernetes 403 and Steve 200", k8sErr: forbidden, serve: steveOK, wantNames: []string{"cc-aaaaa", "cc-zzzzz"}, wantSteve: true, wantRequests: []string{ccrStevePath}},
		{name: "Kubernetes 403 with no Status and Steve 200", k8sErr: notAStatus, serve: steveOK, wantNames: []string{"cc-aaaaa", "cc-zzzzz"}, wantSteve: true, wantRequests: []string{ccrStevePath}},
		{name: "Kubernetes 403 and no root client", k8sErr: forbidden, serve: steveOK, noRoots: true, wantSameErr: true},
		{name: "Kubernetes 403 and Steve 403", k8sErr: forbidden, serve: ccrStatus(http.StatusForbidden), wantSameErr: true, wantRequests: []string{ccrStevePath}},
		{name: "Kubernetes 403 and Steve 404", k8sErr: forbidden, serve: ccrStatus(http.StatusNotFound), wantSameErr: true, wantRequests: []string{ccrStevePath}},
		{name: "Kubernetes 403 and Steve 500", k8sErr: forbidden, serve: ccrStatus(http.StatusInternalServerError), wantSteve: true, wantStatus: http.StatusInternalServerError, wantRequests: []string{ccrStevePath}},
		{name: "Kubernetes 403 and a failing root client", k8sErr: forbidden, serve: steveOK, rootErr: rootErr, wantSteve: true, wantErrIs: rootErr},
		{name: "Kubernetes 403 and a malformed collection", k8sErr: forbidden, serve: ccrPages(map[string]any{ccrStevePath: "not json"}), wantSteve: true,
			wantErrText: "unexpected response from " + ccrStevePath, wantRequests: []string{ccrStevePath}},
		{name: "Kubernetes 403 and an item in another namespace", k8sErr: forbidden, wantSteve: true,
			serve:       ccrList(map[string]any{"metadata": map[string]any{"name": "cc-xxxxx", "namespace": "other"}, "data": map[string]any{}}),
			wantErrText: "unexpected response from " + ccrStevePath + `: item "cc-xxxxx" is in namespace "other", not "cattle-global-data"`, wantRequests: []string{ccrStevePath}},
		{name: "Kubernetes 403 and an item with no name", k8sErr: forbidden, wantSteve: true,
			serve:       ccrList(map[string]any{"metadata": map[string]any{"namespace": cloudCredNamespace}}),
			wantErrText: "unexpected response from " + fmt.Sprintf("%s: item %d has no name", ccrStevePath, 0), wantRequests: []string{ccrStevePath}},
		{name: "Kubernetes 403 and an empty collection", k8sErr: forbidden, serve: ccrPages(map[string]any{ccrStevePath: map[string]any{"data": []any{}, "revision": "1", "type": "collection"}}),
			wantSteve: true, wantRequests: []string{ccrStevePath}},
		{name: "Kubernetes 403 and two pages", k8sErr: forbidden, serve: twoPages, wantNames: []string{"cc-aaaaa", "cc-bbbbb"}, wantSteve: true,
			wantRequests: []string{ccrStevePath, "/v1/secrets/cattle-global-data?continue=page+2&excludeValues=data"}},
		{name: "Kubernetes 403 and items that are not credentials", k8sErr: forbidden, wantSteve: true, wantRequests: []string{ccrStevePath},
			serve:     ccrList(ccrSteveSecret("db-password", "", "password"), ccrSteveSecret("my-cred", "", "googlecredentialConfig-authEncodedJson"), ccrSteveSecret("cc-ccccc", "", "other")),
			wantNames: []string{"cc-ccccc", "my-cred"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeClient{list: k8sList, listErr: tc.k8sErr}
			root := &ccrRoot{serve: tc.serve}
			var roots engine.RootClientFactory = ccrRoots{root: root, err: tc.rootErr}
			if tc.noRoots {
				roots = nil
			}
			records, viaSteve, err := listCredentials(t.Context(), client, roots)
			assert.Equal(t, tc.wantSteve, viaSteve)
			switch {
			case tc.wantSameErr:
				require.Error(t, err)
				assert.Same(t, tc.k8sErr, err)
				assert.Nil(t, records)
			case tc.wantErrIs != nil:
				require.ErrorIs(t, err, tc.wantErrIs)
				assert.Nil(t, records)
			case tc.wantStatus != 0:
				st, ok := clierr.HTTPStatus(err)
				require.True(t, ok, "error: %v", err)
				assert.Equal(t, tc.wantStatus, st)
				assert.Nil(t, records)
			case tc.wantErrText != "":
				require.ErrorContains(t, err, tc.wantErrText)
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok)
				assert.Equal(t, clierr.CodeGeneric, ce.Code)
				assert.Nil(t, records)
			default:
				require.NoError(t, err)
				assert.Equal(t, tc.wantNames, ccrNames(records))
			}
			assert.Equal(t, tc.wantRequests, root.requested())
		})
	}

	t.Run("the record fields", func(t *testing.T) {
		t.Parallel()
		root := &ccrRoot{serve: steveOK}
		records, viaSteve, err := listCredentials(t.Context(), &fakeClient{listErr: forbidden}, ccrRoots{root: root})
		require.NoError(t, err)
		assert.True(t, viaSteve)
		created := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		assert.Equal(t, []credentialRecord{
			{name: "cc-aaaaa", uid: "uid-cc-aaaaa", resourceVersion: "5", displayName: "cc-aaaaa", driver: "azure", created: created},
			{name: "cc-zzzzz", uid: "uid-cc-zzzzz", resourceVersion: "5", displayName: "Z", driver: "amazonec2", created: created},
		}, records, "the display name is backfilled from the name and no other annotation is kept")
	})
	t.Run("a creation time that does not parse", func(t *testing.T) {
		t.Parallel()
		item := ccrSteveSecret("cc-aaaaa", "A", "x")
		item["metadata"].(map[string]any)["creationTimestamp"] = "yesterday"
		records, _, err := listCredentials(t.Context(), &fakeClient{listErr: forbidden}, ccrRoots{root: &ccrRoot{serve: ccrList(item)}})
		require.NoError(t, err)
		require.Len(t, records, 1)
		assert.True(t, records[0].created.IsZero())
	})
}

// ccrGetEntry is an entry point of get cloud-credential with its arguments.
func ccrGetEntry(args ...string) func(t *testing.T, client *ccrClient, roots ccrRoots) {
	return func(t *testing.T, client *ccrClient, roots ccrRoots) {
		t.Helper()
		cmd := NewGetCloudCredential(ccrFactory{c: client}, roots).(runtime.ReadCommand)
		_, _ = cmd.Execute(t.Context(), in{args: args}, nil)
	}
}

// ccrEntryPoints are the lines that read the Steve list of the cloud
// credentials: the lines of get cloud-credential with their arguments, and the
// lookups and the display name checks of the writes.
var ccrEntryPoints = map[string]func(t *testing.T, client *ccrClient, roots ccrRoots){
	"get with no name":                       ccrGetEntry(),
	"get with a display name":                ccrGetEntry("prod"),
	"get with an id that the list lacks":     ccrGetEntry("cc-fresh1"),
	"get with an id that the list has":       ccrGetEntry("cc-abcde"),
	"get with an id and its namespace":       ccrGetEntry("cattle-global-data:cc-abcde"),
	"get with a display name that is absent": ccrGetEntry("no such name"),
	"create cluster by id": func(t *testing.T, client *ccrClient, roots ccrRoots) {
		t.Helper()
		_, _, _ = ResolveCloudCredential(t.Context(), ccrFactory{c: client}, roots, "cc-abcde", lookupForChange)
	},
	"patch by id": func(t *testing.T, client *ccrClient, roots ccrRoots) {
		t.Helper()
		_, _, _ = readStoredCredential(t.Context(), ccrFactory{c: client}, roots, "cc-abcde", "update", lookupForChange)
	},
	"patch by display name": func(t *testing.T, client *ccrClient, roots ccrRoots) {
		t.Helper()
		_, _, _ = readStoredCredential(t.Context(), ccrFactory{c: client}, roots, "prod", "update", lookupForChange)
	},
	"delete by id": func(t *testing.T, client *ccrClient, roots ccrRoots) {
		t.Helper()
		_, _, _ = readStoredCredential(t.Context(), ccrFactory{c: client}, roots, "cc-abcde", "delete", lookupForChange)
	},
	"the display name check of create": func(t *testing.T, client *ccrClient, roots ccrRoots) {
		t.Helper()
		_, _ = checkDisplayName(t.Context(), client, roots, clierr.CodeConflict, "prod", "")
	},
	"the display name check of patch": func(t *testing.T, client *ccrClient, roots ccrRoots) {
		t.Helper()
		_, _ = checkDisplayName(t.Context(), client, roots, clierr.CodeValidation, "prod", "cc-abcde")
	},
}

// TestEverySteveReadOfCloudCredentialsLeavesOutTheValues asserts that every
// request that the cloud credential commands send for the Secrets of
// cattle-global-data through the Steve API has the query excludeValues=data,
// and that each entry point sends at least one.
func TestEverySteveReadOfCloudCredentialsLeavesOutTheValues(t *testing.T) {
	t.Parallel()
	for name, entry := range ccrEntryPoints {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := ccrRefusedList(
				secretObj("cc-abcde", map[string]string{displayNameAnnotation: "prod"}, map[string]any{"amazonec2credentialConfig-accessKey": "eA=="}),
				secretObj("cc-fresh1", nil, map[string]any{"amazonec2credentialConfig-accessKey": "eA=="}),
			)
			root := &ccrRoot{serve: ccrList(ccrSteveSecret("cc-abcde", "prod", "amazonec2credentialConfig-accessKey"))}
			entry(t, client, ccrRoots{root: root})
			sent := 0
			for _, p := range root.requested() {
				path, query, _ := strings.Cut(p, "?")
				if !strings.HasPrefix(path, "/v1/secrets/cattle-global-data") {
					continue
				}
				sent++
				values, err := url.ParseQuery(query)
				require.NoError(t, err)
				assert.Equal(t, []string{"data"}, values["excludeValues"], p)
			}
			assert.Positive(t, sent, "the entry point reads the Steve list")
		})
	}
}

// TestTheCredentialReaderRefusesAValue asserts that a Steve response with a value
// of data that is not "", on the first page or on a later one, ends the list
// with GENERIC and the fixed text of the refusal, with no records and no part
// of the value in the error; that a get by id, the lookup of a patch, a delete
// and create cluster, and the display name check stop with it and send no GET;
// and that a malformed "data" has a fixed text that has no part of it.
func TestTheCredentialReaderRefusesAValue(t *testing.T) {
	t.Parallel()
	withValue := func(v any) map[string]any {
		item := ccrSteveSecret("cc-abcde", "prod", "amazonec2credentialConfig-accessKey")
		item["data"].(map[string]any)["amazonec2credentialConfig-secretKey"] = v
		return item
	}
	secondPage := ccrPages(map[string]any{
		ccrStevePath: map[string]any{"data": []any{ccrSteveSecret("cc-aaaaa", "A", "x")}, "count": 2, "revision": "1", "continue": "2", "type": "collection"},
		"/v1/secrets/cattle-global-data?continue=2&excludeValues=data": map[string]any{"data": []any{withValue(ccrValue)}, "count": 2, "revision": "1", "type": "collection"},
	})
	for name, serve := range map[string]func(string) ([]byte, error){
		"a base64 value":          ccrList(withValue("eA==")),
		"a canary value":          ccrList(withValue(ccrValue)),
		"a number":                ccrList(withValue(12345)),
		"an object":               ccrList(withValue(map[string]any{"k": ccrValue})),
		"null":                    ccrList(withValue(nil)),
		"a value on a later page": secondPage,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records, viaSteve, err := listCredentials(t.Context(), &fakeClient{listErr: ccdForbidden()}, ccrRoots{root: &ccrRoot{serve: serve}})
			assert.True(t, viaSteve)
			assert.Nil(t, records)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.Equal(t, credentialValueRefusal, ce.Message)
			require.ErrorIs(t, err, cloudcredfields.ErrValueNotLeftOut)
			for _, part := range []string{"eA==", "12345", ccrValue} {
				assert.NotContains(t, err.Error(), part)
			}

			client := ccrRefusedList(secretObj("cc-abcde", nil, map[string]any{"amazonec2credentialConfig-accessKey": "eA=="}))
			cmd := NewGetCloudCredential(ccrFactory{c: client}, ccrRoots{root: &ccrRoot{serve: serve}}).(runtime.ReadCommand)
			_, err = cmd.Execute(t.Context(), in{args: []string{"cc-abcde"}}, nil)
			require.ErrorIs(t, err, cloudcredfields.ErrValueNotLeftOut)
			assert.Empty(t, client.requested(), "the refusal stops the lookup by id")

			for entry, call := range map[string]func(*ccrClient, ccrRoots) error{
				"readStoredCredential": func(client *ccrClient, roots ccrRoots) error {
					_, _, err := readStoredCredential(t.Context(), ccrFactory{c: client}, roots, "cc-abcde", "update", lookupForChange)
					return err
				},
				"ResolveCloudCredential": func(client *ccrClient, roots ccrRoots) error {
					_, _, err := ResolveCloudCredential(t.Context(), ccrFactory{c: client}, roots, "cc-abcde", lookupForChange)
					return err
				},
				"checkDisplayName": func(client *ccrClient, roots ccrRoots) error {
					_, err := checkDisplayName(t.Context(), client, roots, clierr.CodeConflict, "prod", "")
					return err
				},
			} {
				client := ccrRefusedList(secretObj("cc-abcde", nil, map[string]any{"amazonec2credentialConfig-accessKey": "eA=="}))
				err := call(client, ccrRoots{root: &ccrRoot{serve: serve}})
				require.ErrorIs(t, err, cloudcredfields.ErrValueNotLeftOut, entry)
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "%s: %v", entry, err)
				assert.Equal(t, clierr.CodeGeneric, ce.Code, entry)
				assert.Equal(t, credentialValueRefusal, ce.Message, entry)
				assert.Empty(t, client.requested(), "%s: the refusal stops the lookup by id", entry)
				for _, part := range []string{"eA==", "12345", ccrValue} {
					assert.NotContains(t, err.Error(), part, entry)
				}
			}
		})
	}
	for name, data := range map[string]any{"a number": 12345, "a string": ccrValue} {
		t.Run("data as "+name, func(t *testing.T) {
			t.Parallel()
			item := ccrSteveSecret("cc-abcde", "prod")
			item["data"] = data
			_, viaSteve, err := listCredentials(t.Context(), &fakeClient{listErr: ccdForbidden()}, ccrRoots{root: &ccrRoot{serve: ccrList(item)}})
			assert.True(t, viaSteve)
			require.ErrorContains(t, err, fmt.Sprintf("unexpected response from %s: item %d is not a Secret", ccrStevePath, 0))
			require.NotErrorIs(t, err, cloudcredfields.ErrValueNotLeftOut)
			for _, part := range []string{"12345", ccrValue} {
				assert.NotContains(t, err.Error(), part)
			}
		})
	}
	t.Run("data as null", func(t *testing.T) {
		t.Parallel()
		item := ccrSteveSecret("cc-abcde", "prod")
		item["data"] = nil
		records, _, err := listCredentials(t.Context(), &fakeClient{listErr: ccdForbidden()}, ccrRoots{root: &ccrRoot{serve: ccrList(item)}})
		require.NoError(t, err)
		require.Len(t, records, 1)
		assert.Empty(t, records[0].driver, "no keys")
	})
	t.Run("an invalid escape inside a value", func(t *testing.T) {
		t.Parallel()
		// The body is not valid JSON: the escape after the value has no four
		// hexadecimal digits.
		body := `{"type":"collection","revision":"1","count":1,"data":[{"metadata":{"name":"cc-abcde","namespace":"cattle-global-data"},"data":{"amazonec2credentialConfig-accessKey":"` + ccrValue + `\u12zW"}}]}`
		serve := ccrPages(map[string]any{ccrStevePath: body})
		parts := []string{ccrValue, "12zW", "invalid character", "escape", "json:"}

		_, viaSteve, err := listCredentials(t.Context(), &fakeClient{listErr: ccdForbidden()}, ccrRoots{root: &ccrRoot{serve: serve}})
		assert.True(t, viaSteve)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeGeneric, ce.Code)
		assert.Equal(t, "unexpected response from "+ccrStevePath+": not a steve collection: the body is not valid JSON", ce.Message)
		for _, text := range ccrErrorTexts(err) {
			for _, part := range parts {
				assert.NotContains(t, text, part)
			}
		}

		cmd := NewGetCloudCredential(ccrFactory{c: ccrRefusedList()}, ccrRoots{root: &ccrRoot{serve: serve}}).(runtime.ReadCommand)
		res, err := cmd.Execute(t.Context(), in{}, nil)
		ce, ok = errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		var out bytes.Buffer
		require.NoError(t, runtime.RenderError(&out, "json", ce))
		var envelope map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
		texts := append(ccrErrorTexts(err), res.Warnings...)
		texts = append(texts, ccrStrings(envelope)...)
		require.NotEmpty(t, ccrStrings(envelope))
		for _, text := range texts {
			for _, part := range parts {
				assert.NotContains(t, text, part)
			}
		}
	})
}

// ccrErrorTexts returns the text of err and of every error that it wraps,
// through Unwrap() error and Unwrap() []error.
func ccrErrorTexts(err error) []string {
	var out []string
	queue := []error{err}
	for len(queue) > 0 {
		e := queue[0]
		queue = queue[1:]
		if e == nil {
			continue
		}
		out = append(out, e.Error())
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			queue = append(queue, u.Unwrap())
		case interface{ Unwrap() []error }:
			queue = append(queue, u.Unwrap()...)
		}
	}
	return out
}

// ccrStrings returns every string of a decoded JSON document, map keys
// included.
func ccrStrings(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, e := range v {
			out = append(out, ccrStrings(e)...)
		}
		return out
	case map[string]any:
		var out []string
		for k, e := range v {
			out = append(out, k)
			out = append(out, ccrStrings(e)...)
		}
		return out
	}
	return nil
}

// TestACloudCredentialLookupByIDSurvivesAFailedSteveList asserts that, after
// the Kubernetes API refused the list, a Steve list that failed or that lacks
// the id is followed by the Kubernetes GET by name and the row of the GET, as
// without the Steve list; that a failed Steve list adds the warning that the
// display names were not checked, to the row and to the refusal of the GET;
// and that a display name that is no Secret name returns Steve's error. It
// covers the lookups of patch, delete and create cluster too, and the Effect
// of each of them, whose whole list of warnings, in order, has the warning of a
// failed Steve list once and has none after a list that lacks the id.
func TestACloudCredentialLookupByIDSurvivesAFailedSteveList(t *testing.T) {
	t.Parallel()
	const warning = "the CLI did not check whether another cloud credential has the display name 'cc-abcde', because the list through the Steve API failed"
	transport := func(string) ([]byte, error) { return nil, errors.New("connection reset") }
	type failure struct {
		serve   func(string) ([]byte, error)
		warning bool
	}
	failures := map[string]failure{
		"a Steve 500":           {serve: ccrStatus(http.StatusInternalServerError), warning: true},
		"a transport error":     {serve: transport, warning: true},
		"a malformed body":      {serve: ccrPages(map[string]any{ccrStevePath: "{"}), warning: true},
		"a list without the id": {serve: ccrList(ccrSteveSecret("cc-other", "other", "x"))},
	}
	for name, tc := range failures {
		for _, typed := range []string{"cc-abcde", "cattle-global-data:cc-abcde"} {
			t.Run(name+"/"+typed, func(t *testing.T) {
				t.Parallel()
				client := ccrRefusedList(secretObj("cc-abcde", map[string]string{displayNameAnnotation: "prod"}, map[string]any{"amazonec2credentialConfig-accessKey": "eA=="}))
				cmd := NewGetCloudCredential(ccrFactory{c: client}, ccrRoots{root: &ccrRoot{serve: tc.serve}}).(runtime.ReadCommand)
				res, err := cmd.Execute(t.Context(), in{args: []string{typed}}, nil)
				require.NoError(t, err)
				rows, ok := res.Data.(cloudCredRows)
				require.True(t, ok)
				require.Len(t, rows, 1)
				assert.Equal(t, CloudCredRef{ID: "cattle-global-data:cc-abcde", SecretName: "cc-abcde", DisplayName: "prod", Driver: "amazonec2"}, rows[0].CloudCredRef)
				assert.Equal(t, []string{"cc-abcde"}, client.requested())
				if tc.warning {
					assert.Equal(t, []string{warning}, res.Warnings)
				} else {
					assert.Empty(t, res.Warnings)
				}
			})

			t.Run(name+"/"+typed+"/the lookup of a write", func(t *testing.T) {
				t.Parallel()
				for _, run := range []struct {
					name string
					call func(*ccrClient, ccrRoots) (CloudCredRef, string, error)
				}{
					{"update", func(client *ccrClient, roots ccrRoots) (CloudCredRef, string, error) {
						stored, warning, err := readStoredCredential(t.Context(), ccrFactory{c: client}, roots, typed, "update", lookupForChange)
						return stored.ref, warning, err
					}},
					{"delete", func(client *ccrClient, roots ccrRoots) (CloudCredRef, string, error) {
						stored, warning, err := readStoredCredential(t.Context(), ccrFactory{c: client}, roots, typed, "delete", lookupForChange)
						return stored.ref, warning, err
					}},
					{"create cluster", func(client *ccrClient, roots ccrRoots) (CloudCredRef, string, error) {
						return ResolveCloudCredential(t.Context(), ccrFactory{c: client}, roots, typed, lookupForChange)
					}},
				} {
					client := ccrRefusedList(secretObj("cc-abcde", map[string]string{displayNameAnnotation: "prod"}, map[string]any{"amazonec2credentialConfig-accessKey": "eA=="}))
					ref, got, err := run.call(client, ccrRoots{root: &ccrRoot{serve: tc.serve}})
					require.NoError(t, err, run.name)
					assert.Equal(t, CloudCredRef{ID: "cattle-global-data:cc-abcde", SecretName: "cc-abcde", DisplayName: "prod", Driver: "amazonec2"}, ref, run.name)
					assert.Equal(t, []string{"cc-abcde"}, client.requested(), "%s: one GET", run.name)
					if tc.warning {
						assert.Equal(t, warning, got, run.name)
					} else {
						assert.Empty(t, got, run.name)
					}
				}
			})
		}
	}

	for _, name := range []string{"a Steve 500", "a list without the id"} {
		tc := failures[name]
		var lookup []string
		if tc.warning {
			lookup = []string{warning}
		}
		t.Run(name+"/the Effect of a patch", func(t *testing.T) {
			t.Parallel()
			r := newCCPRig(newCCWRig(nil), "amazonec2")
			r.client.secretsErr = ccdForbidden()
			r.patch.roots = ccrRoots{root: &ccrRoot{serve: tc.serve}}
			in := ccpInputOf()
			in.description = new("changed")
			eff, _, err := r.plan(t, in)
			require.NoError(t, err)
			assert.Equal(t, slices.Concat([]string{serverReadsWarning, "fields not given keep their values", readsAgainWarning}, lookup), eff.Warnings)
		})
		t.Run(name+"/the Effect of a delete", func(t *testing.T) {
			t.Parallel()
			r := newCCDRig(newCCWRig(nil), "amazonec2")
			r.client.secretsErr = ccdForbidden()
			if tc.warning {
				r.root.status = http.StatusInternalServerError
			} else {
				r.root.answers[ccrStevePath] = ccdSteveItems(ccrSteveSecret("cc-other", "other", "x"))
			}
			eff, _, err := r.plan(t, ccpInputOf())
			require.NoError(t, err)
			assert.Equal(t, slices.Concat([]string{deleteServerReadsWarning, readsAgainWarning}, lookup), eff.Warnings)
		})
		t.Run(name+"/the Effect of a patch that also has a value warning and a review warning", func(t *testing.T) {
			t.Parallel()
			r := newCCPRig(newCCWRig(map[string]string{"ca.pem": "line one\nline two\n\n"}), "s3")
			r.client.secretsErr = ccdForbidden()
			r.client.review = func() (engine.ReviewResponse, error) { return engine.ReviewResponse{}, assert.AnError }
			r.patch.roots = ccrRoots{root: &ccrRoot{serve: tc.serve}}
			in := ccpInputOf()
			in.fromFile = []string{"defaultEndpointCA=ca.pem"}
			eff, _, err := r.plan(t, in)
			require.NoError(t, err)
			assert.Equal(t, slices.Concat(
				[]string{serverReadsWarning, "fields not given keep their values", readsAgainWarning},
				lookup,
				[]string{
					"the value of defaultEndpointCA was trimmed of white space at its ends, as Rancher trims it",
					"whether you have permission to update the cloud credential was not checked; Rancher checks it when the request is sent",
				}), eff.Warnings)
		})
		t.Run(name+"/the Effect of a delete that also has warnings about the clusters that were not checked", func(t *testing.T) {
			t.Parallel()
			r := newCCDRig(newCCWRig(nil), "amazonec2")
			r.client.secretsErr = ccdForbidden()
			r.del.roots = ccrRoots{root: &ccrRoot{serve: func(path string) ([]byte, error) {
				if path == ccrStevePath {
					return tc.serve(path)
				}
				return ccrStatus(http.StatusForbidden)(path)
			}}}
			r.refuseClusters(ccdProvisioning, ccdForbidden())
			r.refuseClusters(ccdManagement, ccdForbidden())
			eff, _, err := r.plan(t, ccpInputOf())
			require.NoError(t, err)
			assert.Equal(t, slices.Concat([]string{deleteServerReadsWarning, readsAgainWarning}, lookup, []string{ccdProvisionedWarning, ccdManagedWarning}), eff.Warnings)
		})
		for _, stamped := range []bool{false, true} {
			title := "the Effect of create cluster"
			var before []string
			if stamped {
				title += " that also warns about the creatorId annotation"
				before = []string{stampContext("probe fail")}
			}
			t.Run(name+"/"+title, func(t *testing.T) {
				t.Parallel()
				client := &ccRecClient{listErr: ccdForbidden(), objects: map[string]*unstructured.Unstructured{
					"cc-abcde": secretObj("cc-abcde", map[string]string{displayNameAnnotation: "prod"}, map[string]any{"amazonec2credentialConfig-accessKey": "eA=="}),
				}}
				if stamped {
					client.probeErr = errors.New("probe fail")
				}
				cmd := NewCreateCluster(fakeFactory{c: client}, ccrRoots{root: &ccrRoot{serve: tc.serve}})
				eff, _, err := planCluster(t, cmd, ccInput{
					a: []string{"node-1"},
					s: map[string]string{"machine-config": "amazonec2config/mycfg", "cloud-credential": "cc-abcde", "k8s-version": "v1.30.5+rke2r1"},
					b: map[string]bool{"worker": true},
				})
				require.NoError(t, err)
				assert.Equal(t, slices.Concat(before, lookup), eff.Warnings)
			})
		}
	}
	t.Run("a refused GET after a Steve 500", func(t *testing.T) {
		t.Parallel()
		client := ccrRefusedList()
		refusal := credentialGetRefusal("cc-abcde")
		client.refused["cc-abcde"] = refusal
		cmd := NewGetCloudCredential(ccrFactory{c: client}, ccrRoots{root: &ccrRoot{serve: ccrStatus(http.StatusInternalServerError)}}).(runtime.ReadCommand)
		_, err := cmd.Execute(t.Context(), in{args: []string{"cc-abcde"}}, nil)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeRBAC, ce.Code)
		assert.Equal(t, refusal.(*clierr.Error).Message, ce.Message)
		assert.Equal(t, []string{warning}, ce.Warnings())
		assert.Empty(t, refusal.(*clierr.Error).Warnings(), "the error of the GET is not changed")

		writeClient := ccrRefusedList()
		writeClient.refused["cc-abcde"] = refusal
		_, _, err = readStoredCredential(t.Context(), ccrFactory{c: writeClient}, ccrRoots{root: &ccrRoot{serve: ccrStatus(http.StatusInternalServerError)}}, "cc-abcde", "update", lookupForChange)
		ce, ok = errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeRBAC, ce.Code)
		assert.Equal(t, "this command reads the cloud-credential first; your role needs permission to get secrets as well as update", ce.Hint)
		assert.Equal(t, []string{warning}, ce.Warnings())
	})
	t.Run("a missing id after a Steve 500", func(t *testing.T) {
		t.Parallel()
		client := ccrRefusedList()
		cmd := NewGetCloudCredential(ccrFactory{c: client}, ccrRoots{root: &ccrRoot{serve: ccrStatus(http.StatusInternalServerError)}}).(runtime.ReadCommand)
		_, err := cmd.Execute(t.Context(), in{args: []string{"cc-abcde"}}, nil)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeNotFound, ce.Code)
		assert.Equal(t, "cloud credential not found: cc-abcde", ce.Message)
		assert.Empty(t, ce.Candidates)

		_, _, err = readStoredCredential(t.Context(), ccrFactory{c: ccrRefusedList()}, ccrRoots{root: &ccrRoot{serve: ccrStatus(http.StatusInternalServerError)}}, "cc-abcde", "update", lookupForChange)
		ce, ok = errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeNotFound, ce.Code)
		assert.Equal(t, "cloud credential not found: cc-abcde", ce.Message)
		assert.Empty(t, ce.Candidates)
		assert.Empty(t, ce.Warnings())
	})
	t.Run("a display name after a Steve 500", func(t *testing.T) {
		t.Parallel()
		client := ccrRefusedList()
		cmd := NewGetCloudCredential(ccrFactory{c: client}, ccrRoots{root: &ccrRoot{serve: ccrStatus(http.StatusInternalServerError)}}).(runtime.ReadCommand)
		_, err := cmd.Execute(t.Context(), in{args: []string{"AWS Prod"}}, nil)
		st, ok := clierr.HTTPStatus(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, http.StatusInternalServerError, st)
		assert.Empty(t, client.requested())
	})
}

// TestGetCloudCredentialReadsThroughSteveAfterA403 asserts get cloud-credential
// after the Kubernetes API refused the list: the rows of the Steve list with
// the warning, an empty list with the warning, a display name that matches
// read again by its id, the NOT_FOUND among the credentials the caller may get
// for a name that is not in the list, whose GET responds with 404 or 403, such
// a name as a missing name of a get of several names, and AMBIGUOUS_SELECTION
// among the credentials of the list.
func TestGetCloudCredentialReadsThroughSteveAfterA403(t *testing.T) {
	t.Parallel()
	const listWarning = "only the cloud credentials you have permission to get are listed"
	const among = "cloud credential not found among the cloud credentials you have permission to get: "
	steveList := ccrList(ccrSteveSecret("cc-abcde", "prod", "amazonec2credentialConfig-accessKey"), ccrSteveSecret("cc-bbbbb", "", "azurecredentialConfig-clientId"))
	run := func(t *testing.T, client *ccrClient, serve func(string) ([]byte, error), args ...string) (runtime.Result, error) {
		t.Helper()
		cmd := NewGetCloudCredential(ccrFactory{c: client}, ccrRoots{root: &ccrRoot{serve: serve}}).(runtime.ReadCommand)
		return cmd.Execute(t.Context(), in{args: args}, nil)
	}
	candidates := []clierr.Candidate{{ID: "cc-abcde", Name: "prod"}, {ID: "cc-bbbbb", Name: "cc-bbbbb"}}

	t.Run("the list", func(t *testing.T) {
		t.Parallel()
		res, err := run(t, ccrRefusedList(), steveList)
		require.NoError(t, err)
		rows, ok := res.Data.(cloudCredRows)
		require.True(t, ok)
		assert.Equal(t, "CloudCredentialList", res.Kind)
		require.Len(t, rows, 2)
		assert.Equal(t, CloudCredRef{ID: "cattle-global-data:cc-abcde", SecretName: "cc-abcde", DisplayName: "prod", Driver: "amazonec2"}, rows[0].CloudCredRef)
		assert.Equal(t, CloudCredRef{ID: "cattle-global-data:cc-bbbbb", SecretName: "cc-bbbbb", DisplayName: "cc-bbbbb", Driver: "azure"}, rows[1].CloudCredRef)
		assert.Equal(t, []string{listWarning}, res.Warnings)
	})
	t.Run("an empty list", func(t *testing.T) {
		t.Parallel()
		res, err := run(t, ccrRefusedList(), ccrPages(map[string]any{ccrStevePath: map[string]any{"data": []any{}, "revision": "1", "type": "collection"}}))
		require.NoError(t, err)
		rows, ok := res.Data.(cloudCredRows)
		require.True(t, ok)
		assert.Empty(t, rows)
		assert.Equal(t, []string{listWarning}, res.Warnings)
	})
	t.Run("a display name that matches", func(t *testing.T) {
		t.Parallel()
		// The GET has another driver than the Steve item: the row is the GET's.
		client := ccrRefusedList(secretObj("cc-abcde", map[string]string{displayNameAnnotation: "prod"}, map[string]any{"googlecredentialConfig-authEncodedJson": "eA=="}))
		res, err := run(t, client, steveList, "prod")
		require.NoError(t, err)
		rows, ok := res.Data.(cloudCredRows)
		require.True(t, ok)
		require.Len(t, rows, 1)
		assert.Equal(t, CloudCredRef{ID: "cattle-global-data:cc-abcde", SecretName: "cc-abcde", DisplayName: "prod", Driver: "google"}, rows[0].CloudCredRef)
		assert.Equal(t, []string{"cc-abcde"}, client.requested(), "one GET of the id")
		assert.Empty(t, res.Warnings)
	})
	t.Run("a match whose GET responds with 404", func(t *testing.T) {
		t.Parallel()
		_, err := run(t, ccrRefusedList(), steveList, "prod")
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeNotFound, ce.Code)
		assert.Equal(t, "cloud credential not found: prod", ce.Message)
	})
	for name, getErr := range map[string]error{"404": nil, "403": credentialGetRefusal("cc-gone1")} {
		t.Run("a name not in the list whose GET responds with "+name, func(t *testing.T) {
			t.Parallel()
			client := ccrRefusedList()
			if getErr != nil {
				client.refused["cc-gone1"] = getErr
			}
			_, err := run(t, client, steveList, "cc-gone1")
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeNotFound, ce.Code)
			assert.Equal(t, 4, ce.ExitCode())
			assert.Equal(t, among+"cc-gone1", ce.Message)
			assert.ElementsMatch(t, candidates, ce.Candidates)
			assert.Equal(t, []string{"cc-gone1"}, client.requested())
		})
	}
	t.Run("a display name that is no Secret name and not in the list", func(t *testing.T) {
		t.Parallel()
		client := ccrRefusedList()
		_, err := run(t, client, steveList, "AWS Prod")
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeNotFound, ce.Code)
		assert.Equal(t, among+"AWS Prod", ce.Message)
		assert.ElementsMatch(t, candidates, ce.Candidates)
		assert.Empty(t, client.requested())
	})
	t.Run("a refused name is a missing name in a get of several names", func(t *testing.T) {
		t.Parallel()
		client := ccrRefusedList(secretObj("cc-abcde", map[string]string{displayNameAnnotation: "prod"}, nil))
		client.refused["cc-gone1"] = credentialGetRefusal("cc-gone1")
		_, err := run(t, client, steveList, "cc-gone1", "cc-abcde", "cc-gone2")
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeNotFound, ce.Code)
		assert.Equal(t, "2 of the 3 cloud credentials you named were not found: 'cc-gone1', 'cc-gone2'", ce.Message)
		assert.Equal(t, []string{"cc-gone1", "cc-abcde", "cc-gone2"}, client.requested(), "every name is read")
	})
	t.Run("two credentials with one display name", func(t *testing.T) {
		t.Parallel()
		client := ccrRefusedList()
		_, err := run(t, client, ccrList(ccrSteveSecret("cc-aaaaa", "dup", "x"), ccrSteveSecret("cc-bbbbb", "dup", "x")), "dup")
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeAmbiguousSelection, ce.Code)
		assert.Empty(t, client.requested())
	})
}

// TestOnlyAWriteKeepsTheAnnotationsOfACredential asserts that the record of a
// lookup for a read has no annotations, from the Kubernetes list and from the
// GET by name, and that the lookup of a write keeps them to send them back.
func TestOnlyAWriteKeepsTheAnnotationsOfACredential(t *testing.T) {
	t.Parallel()
	stored := secretObj("cc-abcde", map[string]string{displayNameAnnotation: "prod", "e2e/keep": ccrValue}, map[string]any{"amazonec2credentialConfig-accessKey": "eA=="})
	listed := &fakeClient{list: listOf(stored)}
	rec, _, err := resolveCredential(t.Context(), fakeFactory{c: listed}, nil, "prod", "", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, "cc-abcde", rec.name)
	assert.Nil(t, rec.annotations, "the Kubernetes list")

	refused := &fakeClient{listErr: clierr.New(clierr.CodeRBAC, "secrets is forbidden"), objects: map[string]*unstructured.Unstructured{"cc-abcde": stored}}
	rec, _, err = resolveCredential(t.Context(), fakeFactory{c: refused}, nil, "cc-abcde", "", lookupForRead)
	require.NoError(t, err)
	assert.Nil(t, rec.annotations, "the GET by name")

	s, _, err := readStoredCredential(t.Context(), fakeFactory{c: &fakeClient{list: listOf(stored)}}, nil, "cc-abcde", "update", lookupForChange)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{displayNameAnnotation: "prod", "e2e/keep": ccrValue}, s.annotations)
}
