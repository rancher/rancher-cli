package resources

import (
	"context"
	"net/http"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	steveSettingsPath = "/v1/management.cattle.io.settings"
	steveFeaturesPath = "/v1/management.cattle.io.features"
)

// steveFeature is a feature as Steve returns it: the Kubernetes object plus
// what Steve adds.
func steveFeature(name string, value bool) map[string]any {
	return map[string]any{
		"id": name, "_id": name, "type": "management.cattle.io.feature", "links": map[string]any{"self": "x"},
		"apiVersion": "management.cattle.io/v3", "kind": "Feature",
		"metadata": map[string]any{"name": name, "fields": []any{name}, "relationships": nil},
		"spec":     map[string]any{"value": value},
		"status":   map[string]any{"default": false, "dynamic": true, "lockedValue": false, "description": "the feature " + name},
	}
}

// kubernetesFeature is the feature that the Kubernetes API returns for the
// same input as steveFeature.
func kubernetesFeature(name string, value bool) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "Feature",
		"metadata": map[string]any{"name": name},
		"spec":     map[string]any{"value": value},
		"status":   map[string]any{"default": false, "dynamic": true, "lockedValue": false, "description": "the feature " + name},
	}}
}

// TestGetSettingsAndFeaturesOfAUserReadThroughSteve asserts that a list and a
// get of settings and of features that the Kubernetes API refuses with 403,
// as Rancher's proxy to the local cluster does for a caller who cannot get the
// local cluster, are read from the Steve collection and the Steve object of
// the type, sorted by name, in the Kubernetes shape.
// Mutation: remove SteveReadOnForbidden from the setting row or the feature
// row; remove the key of the row from the types of steveList or steveGet.
func TestGetSettingsAndFeaturesOfAUserReadThroughSteve(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		key, path string
		items     []map[string]any
		one       string
		wantNames []string
	}{
		{"setting", steveSettingsPath, []map[string]any{steveSetting("server-url", "https://r", ""), steveSetting("cacerts", "x", "")}, "server-url", []string{"cacerts", "server-url"}},
		{"feature", steveFeaturesPath, []map[string]any{steveFeature("harvester", true), steveFeature("fleet", false)}, "harvester", []string{"fleet", "harvester"}},
	} {
		t.Run(tc.key+" list", func(t *testing.T) {
			t.Parallel()
			client, f, _ := memberFixture(typeResponse(map[string][]map[string]any{tc.path: tc.items}))
			res, err := runGet(t, tc.key, f, input{})
			require.NoError(t, err)
			items := decodeList(t, res)
			assert.Equal(t, tc.wantNames, namesOf(items))
			assertNoSteveFields(t, items)
			assert.Equal(t, []string{tc.path}, f.root.requested())
			assert.Equal(t, 1, client.listCalls)
		})
		for _, s := range steveItemShapes {
			t.Run(tc.key+" get "+s.name, func(t *testing.T) {
				t.Parallel()
				want := tc.path + "/" + tc.one
				_, f, _ := memberFixture(func(p string, _ int) (int, any) {
					if p == want {
						for _, item := range tc.items {
							if item["id"] == tc.one {
								return http.StatusOK, s.shape(item)
							}
						}
					}
					return http.StatusNotFound, nil
				})
				res, err := runGet(t, tc.key, f, input{args: []string{tc.one}})
				require.NoError(t, err)
				obj := decodeOne(t, res)
				assertNoSteveFields(t, []map[string]any{obj})
				assert.Equal(t, tc.one, obj["metadata"].(map[string]any)["name"])
				assert.Equal(t, []string{want}, f.root.requested())
			})
		}
	}
}

// TestGetSettingsAndFeaturesKeepTheKubernetesErrorWhenSteveRefuses asserts
// that a Steve 403 or 404 returns the Kubernetes 403 for a list and a get of
// settings and of features, and that any other Steve error is returned.
func TestGetSettingsAndFeaturesKeepTheKubernetesErrorWhenSteveRefuses(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"setting", "feature"} {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			client, f, denied := memberFixture(func(string, int) (int, any) { return status, nil })
			_, err := runGet(t, key, f, input{args: []string{"x"}})
			assert.Equal(t, error(denied), err, "%s get, steve %d", key, status)
			assert.Equal(t, 1, client.getCalls)
			_, err = runGet(t, key, f, input{})
			assert.Equal(t, error(denied), err, "%s list, steve %d", key, status)
		}
		_, f, _ := memberFixture(func(string, int) (int, any) { return http.StatusInternalServerError, nil })
		_, err := runGet(t, key, f, input{args: []string{"x"}})
		st, ok := clierr.HTTPStatus(err)
		require.True(t, ok, "%s get: %v", key, err)
		assert.Equal(t, http.StatusInternalServerError, st)
		_, err = runGet(t, key, f, input{})
		st, ok = clierr.HTTPStatus(err)
		require.True(t, ok, "%s list: %v", key, err)
		assert.Equal(t, http.StatusInternalServerError, st)
	}
}

// TestGetSettingsAndFeaturesOfAnAdministratorReadKubernetesOnly asserts that a
// list and a get of settings and of features that the Kubernetes API responds
// to without an error send no Steve request and ask for no root client.
func TestGetSettingsAndFeaturesOfAnAdministratorReadKubernetesOnly(t *testing.T) {
	t.Parallel()
	for key, obj := range map[string]unstructured.Unstructured{
		"setting": {Object: map[string]any{"metadata": map[string]any{"name": "server-url"}, "value": "https://r"}},
		"feature": kubernetesFeature("server-url", true),
	} {
		root := &steveRoot{serve: func(string, int) (int, any) { return http.StatusInternalServerError, nil }}
		f := &steveFactory{client: &memClient{items: []unstructured.Unstructured{obj}}, root: root}
		res, err := runGet(t, key, f, input{})
		require.NoError(t, err, key)
		assert.Equal(t, []string{"server-url"}, namesOf(decodeList(t, res)))
		res, err = runGet(t, key, f, input{args: []string{"server-url"}})
		require.NoError(t, err, key)
		assert.Equal(t, "server-url", decodeOne(t, res)["metadata"].(map[string]any)["name"])
		assert.Zero(t, f.rootCalls, key)
		assert.Empty(t, root.requested(), key)
	}
}

// featureLocal is a local client whose List of features responds with the items
// of memClient or with listErr, and counts the calls.
type featureLocal struct {
	memClient
	listErr error
	lists   int
}

func (c *featureLocal) List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	c.lists++
	if c.listErr != nil {
		return nil, c.listErr
	}
	return c.memClient.List(ctx, gvr, ns, selector)
}

// TestListFeaturesReadsSteveOnlyAfterA403 asserts that ListFeatures lists
// features through the Steve API only after the Kubernetes API responds with
// 403, in the shape and the order of the Kubernetes list, and returns the
// Kubernetes error for every refusal or absence that Steve repeats, and the
// Steve error for any other.
// Mutation: remove SteveReadOnForbidden from the feature row; list through the
// local client only.
func TestListFeaturesReadsSteveOnlyAfterA403(t *testing.T) {
	t.Parallel()
	gr := schema.GroupResource{Group: "management.cattle.io", Resource: "features"}
	notAStatus := apierrors.NewGenericServerResponse(http.StatusForbidden, "list", gr, "", "", 0, true)
	status403 := kubernetesStatus(http.StatusForbidden, false)
	status404 := kubernetesStatus(http.StatusNotFound, false)
	status500 := kubernetesStatus(http.StatusInternalServerError, false)

	steveStatus := func(code int) func(string, int) (int, any) {
		return func(string, int) (int, any) { return code, nil }
	}
	steveThree := func(string, int) (int, any) {
		return http.StatusOK, steveCollection(steveFeature("harvester", false), steveFeature("fleet", true), steveFeature("continuous-delivery", true))
	}
	steveNone := func(string, int) (int, any) { return http.StatusOK, steveCollection() }
	sorted := []unstructured.Unstructured{
		kubernetesFeature("continuous-delivery", true),
		kubernetesFeature("fleet", true),
		kubernetesFeature("harvester", false),
	}

	tests := []struct {
		name         string
		k8sItems     []unstructured.Unstructured
		k8sErr       error
		serve        func(path string, n int) (int, any)
		noRoots      bool
		wantItems    []unstructured.Unstructured
		wantSameErr  bool
		wantStatus   int
		wantRequests []string
	}{
		{name: "Kubernetes 200", k8sItems: sorted, serve: steveThree, wantItems: sorted},
		{name: "Kubernetes 403 and Steve 200 out of order", k8sErr: status403, serve: steveThree,
			wantItems: sorted, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 with no Status and Steve 200", k8sErr: notAStatus, serve: steveThree,
			wantItems: sorted, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 and Steve 403", k8sErr: status403, serve: steveStatus(http.StatusForbidden),
			wantSameErr: true, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 and Steve 404", k8sErr: status403, serve: steveStatus(http.StatusNotFound),
			wantSameErr: true, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 and Steve 500", k8sErr: status403, serve: steveStatus(http.StatusInternalServerError),
			wantStatus: http.StatusInternalServerError, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 404", k8sErr: status404, serve: steveThree, wantSameErr: true},
		{name: "Kubernetes 500", k8sErr: status500, serve: steveThree, wantSameErr: true},
		{name: "Kubernetes 403 and no root client", k8sErr: status403, serve: steveThree, noRoots: true, wantSameErr: true},
		{name: "Kubernetes 403 and Steve 200 with no items", k8sErr: status403, serve: steveNone,
			wantItems: []unstructured.Unstructured{}, wantRequests: []string{steveFeaturesPath}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			local := &featureLocal{listErr: tc.k8sErr}
			local.items = tc.k8sItems
			root := &steveRoot{serve: tc.serve}
			f := &steveFactory{root: root}
			var roots engine.RootClientFactory = f
			if tc.noRoots {
				roots = nil
			}
			got, err := ListFeatures(t.Context(), local, roots)
			switch {
			case tc.wantSameErr:
				require.Error(t, err)
				assert.Same(t, tc.k8sErr, err)
			case tc.wantStatus != 0:
				st, ok := clierr.HTTPStatus(err)
				require.True(t, ok, "error: %v", err)
				assert.Equal(t, tc.wantStatus, st)
			default:
				require.NoError(t, err)
				assert.Equal(t, tc.wantItems, got.Items)
			}
			assert.Equal(t, 1, local.lists)
			assert.Equal(t, len(tc.wantRequests), f.rootCalls, "root clients handed out")
			assert.ElementsMatch(t, tc.wantRequests, root.requested())
		})
	}
}
