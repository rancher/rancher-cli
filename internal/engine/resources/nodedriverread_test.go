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

const nodeDriversPath = "/v1/management.cattle.io.nodedrivers"

// steveNodeDriver is a node driver as Steve returns it: the Kubernetes object
// plus what Steve adds.
func steveNodeDriver(name, display string, active bool) map[string]any {
	return map[string]any{
		"id": name, "type": "management.cattle.io.nodedriver", "links": map[string]any{"self": "x"},
		"apiVersion": "management.cattle.io/v3", "kind": "NodeDriver",
		"metadata": map[string]any{
			"name": name, "fields": []any{name, display}, "relationships": nil,
			"state":       map[string]any{"name": "active"},
			"annotations": map[string]any{"publicCredentialFields": "accessKey", "privateCredentialFields": "secretKey"},
		},
		"spec": map[string]any{"displayName": display, "active": active, "addCloudCredential": true},
	}
}

// kubernetesNodeDriver is the node driver that the Kubernetes API returns for
// the same input as steveNodeDriver.
func kubernetesNodeDriver(name, display string, active bool) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "NodeDriver",
		"metadata": map[string]any{
			"name":        name,
			"annotations": map[string]any{"publicCredentialFields": "accessKey", "privateCredentialFields": "secretKey"},
		},
		"spec": map[string]any{"displayName": display, "active": active, "addCloudCredential": true},
	}}
}

// nodeDriverLocal is a local client whose List of node drivers responds with
// the items of memClient or with listErr, and counts the calls.
type nodeDriverLocal struct {
	memClient
	listErr error
	lists   int
}

func (c *nodeDriverLocal) List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	c.lists++
	if c.listErr != nil {
		return nil, c.listErr
	}
	return c.memClient.List(ctx, gvr, ns, selector)
}

// TestListNodeDriversReadsSteveOnlyAfterA403 asserts that ListNodeDrivers lists
// node drivers through the Steve API only after the Kubernetes API answered
// 403, in the shape and the order of the Kubernetes list, and returns the
// Kubernetes error for every refusal or absence that Steve repeats.
func TestListNodeDriversReadsSteveOnlyAfterA403(t *testing.T) {
	t.Parallel()
	gr := schema.GroupResource{Group: "management.cattle.io", Resource: "nodedrivers"}
	notAStatus := apierrors.NewGenericServerResponse(http.StatusForbidden, "list", gr, "", "", 0, true)
	status403 := kubernetesStatus(http.StatusForbidden, false)
	status404 := kubernetesStatus(http.StatusNotFound, false)
	status500 := kubernetesStatus(http.StatusInternalServerError, false)

	steveStatus := func(code int) func(string, int) (int, any) {
		return func(string, int) (int, any) { return code, nil }
	}
	steveThree := func(string, int) (int, any) {
		return http.StatusOK, steveCollection(
			steveNodeDriver("oci", "oci", false),
			steveNodeDriver("amazonec2", "amazonec2", true),
			steveNodeDriver("linode", "linode", true))
	}
	steveNone := func(string, int) (int, any) { return http.StatusOK, steveCollection() }
	steveNoName := func(string, int) (int, any) {
		item := steveNodeDriver("oci", "oci", true)
		delete(item["metadata"].(map[string]any), "name")
		return http.StatusOK, steveCollection(item)
	}
	sorted := []unstructured.Unstructured{
		kubernetesNodeDriver("amazonec2", "amazonec2", true),
		kubernetesNodeDriver("linode", "linode", true),
		kubernetesNodeDriver("oci", "oci", false),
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
		wantErrText  string
		wantRequests []string
	}{
		{name: "Kubernetes 200", k8sItems: sorted, serve: steveThree, wantItems: sorted},
		{name: "Kubernetes 403 and Steve 200 out of order", k8sErr: status403, serve: steveThree,
			wantItems: sorted, wantRequests: []string{nodeDriversPath}},
		{name: "Kubernetes 403 with no Status and Steve 200", k8sErr: notAStatus, serve: steveThree,
			wantItems: sorted, wantRequests: []string{nodeDriversPath}},
		{name: "Kubernetes 403 and Steve 403", k8sErr: status403, serve: steveStatus(http.StatusForbidden),
			wantSameErr: true, wantRequests: []string{nodeDriversPath}},
		{name: "Kubernetes 403 and Steve 404", k8sErr: status403, serve: steveStatus(http.StatusNotFound),
			wantSameErr: true, wantRequests: []string{nodeDriversPath}},
		{name: "Kubernetes 403 and Steve 500", k8sErr: status403, serve: steveStatus(http.StatusInternalServerError),
			wantStatus: http.StatusInternalServerError, wantRequests: []string{nodeDriversPath}},
		{name: "Kubernetes 403 and a Steve item with no name", k8sErr: status403, serve: steveNoName,
			wantErrText: "metadata.name", wantRequests: []string{nodeDriversPath}},
		{name: "Kubernetes 404", k8sErr: status404, serve: steveThree, wantSameErr: true},
		{name: "Kubernetes 500", k8sErr: status500, serve: steveThree, wantSameErr: true},
		{name: "Kubernetes 403 and no root client", k8sErr: status403, serve: steveThree, noRoots: true, wantSameErr: true},
		{name: "Kubernetes 403 and Steve 200 with no items", k8sErr: status403, serve: steveNone,
			wantItems: []unstructured.Unstructured{}, wantRequests: []string{nodeDriversPath}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			local := &nodeDriverLocal{listErr: tc.k8sErr}
			local.items = tc.k8sItems
			root := &steveRoot{serve: tc.serve}
			f := &steveFactory{root: root}
			var roots engine.RootClientFactory = f
			if tc.noRoots {
				roots = nil
			}
			got, refused, err := ListNodeDrivers(t.Context(), local, roots)
			if len(tc.wantRequests) > 0 && err == nil {
				assert.Same(t, tc.k8sErr, refused, "the Kubernetes error is returned when Steve listed the drivers")
			} else {
				require.NoError(t, refused)
			}
			switch {
			case tc.wantSameErr:
				require.Error(t, err)
				assert.Same(t, tc.k8sErr, err)
			case tc.wantStatus != 0:
				st, ok := clierr.HTTPStatus(err)
				require.True(t, ok, "error: %v", err)
				assert.Equal(t, tc.wantStatus, st)
			case tc.wantErrText != "":
				require.ErrorContains(t, err, tc.wantErrText)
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
