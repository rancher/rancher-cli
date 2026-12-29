package resources

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
)

const managementNodesPath = "/v1/management.cattle.io.nodes/c-1"

// steveControlNode is a management node of the cluster c-1 as Steve returns
// it: the Kubernetes object plus what Steve adds.
func steveControlNode(name, hostname string, controlPlane bool) map[string]any {
	return map[string]any{
		"id": "c-1/" + name, "type": "management.cattle.io.node", "links": map[string]any{"self": "x"},
		"apiVersion": "management.cattle.io/v3", "kind": "Node",
		"metadata": map[string]any{
			"name": name, "namespace": "c-1", "fields": []any{name, hostname}, "relationships": nil,
			"state":       map[string]any{"name": "active"},
			"annotations": map[string]any{"a": "b"},
		},
		"spec": map[string]any{"controlPlane": controlPlane, "requestedHostname": hostname},
		"status": map[string]any{
			"internalNodeStatus": map[string]any{"addresses": []any{map[string]any{"type": "InternalIP", "address": "10.0.0.1"}}},
		},
	}
}

// kubernetesControlNode is the management node that the Kubernetes API
// returns for the same input as steveControlNode.
func kubernetesControlNode(name, hostname string, controlPlane bool) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "Node",
		"metadata": map[string]any{"name": name, "namespace": "c-1", "annotations": map[string]any{"a": "b"}},
		"spec":     map[string]any{"controlPlane": controlPlane, "requestedHostname": hostname},
		"status": map[string]any{
			"internalNodeStatus": map[string]any{"addresses": []any{map[string]any{"type": "InternalIP", "address": "10.0.0.1"}}},
		},
	}}
}

// managementNodeLocal is a local client whose List of management nodes
// responds with the items of memClient or with listErr, and counts the calls.
type managementNodeLocal struct {
	memClient
	listErr error
	lists   int
}

func (c *managementNodeLocal) List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	c.lists++
	if c.listErr != nil {
		c.listNS = append(c.listNS, ns)
		return nil, c.listErr
	}
	return c.memClient.List(ctx, gvr, ns, selector)
}

// TestListManagementNodesReadsSteveOnlyAfterA403 asserts that
// ListManagementNodes lists the nodes of one cluster through the Steve API only
// after the Kubernetes API responded with 403, in the shape of the Kubernetes
// list and in the order of the node names, and returns the Kubernetes error for
// every refusal or absence that Steve repeats.
func TestListManagementNodesReadsSteveOnlyAfterA403(t *testing.T) {
	t.Parallel()
	gr := schema.GroupResource{Group: "management.cattle.io", Resource: "nodes"}
	notAStatus := apierrors.NewGenericServerResponse(http.StatusForbidden, "list", gr, "", "", 0, true)
	status403 := kubernetesStatus(http.StatusForbidden, false)
	status401 := kubernetesStatus(http.StatusUnauthorized, false)
	status404 := kubernetesStatus(http.StatusNotFound, false)
	status500 := kubernetesStatus(http.StatusInternalServerError, false)

	steveStatus := func(code int) func(string, int) (int, any) {
		return func(string, int) (int, any) { return code, nil }
	}
	steveThree := func(string, int) (int, any) {
		return http.StatusOK, steveCollection(
			steveControlNode("m-b", "c-1-cp2", true),
			steveControlNode("m-c", "c-1-w1", false),
			steveControlNode("m-a", "c-1-cp1", true))
	}
	steveNone := func(string, int) (int, any) { return http.StatusOK, steveCollection() }
	steveNoName := func(string, int) (int, any) {
		item := steveControlNode("m-a", "c-1-cp1", true)
		delete(item["metadata"].(map[string]any), "name")
		return http.StatusOK, steveCollection(item)
	}
	steveOtherNamespace := func(string, int) (int, any) {
		item := steveControlNode("m-a", "c-1-cp1", true)
		item["metadata"].(map[string]any)["namespace"] = "c-2"
		return http.StatusOK, steveCollection(item)
	}
	k8sItems := []unstructured.Unstructured{
		kubernetesControlNode("m-z", "c-1-cp9", true),
		kubernetesControlNode("m-y", "c-1-cp8", true),
	}
	sorted := []unstructured.Unstructured{
		kubernetesControlNode("m-a", "c-1-cp1", true),
		kubernetesControlNode("m-b", "c-1-cp2", true),
		kubernetesControlNode("m-c", "c-1-w1", false),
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
		{name: "Kubernetes 200", k8sItems: k8sItems, serve: steveThree, wantItems: k8sItems},
		{name: "Kubernetes 403 and Steve 200 out of order", k8sErr: status403, serve: steveThree,
			wantItems: sorted, wantRequests: []string{managementNodesPath}},
		{name: "Kubernetes 403 with no Status and Steve 200", k8sErr: notAStatus, serve: steveThree,
			wantItems: sorted, wantRequests: []string{managementNodesPath}},
		{name: "Kubernetes 403 and Steve 403", k8sErr: status403, serve: steveStatus(http.StatusForbidden),
			wantSameErr: true, wantRequests: []string{managementNodesPath}},
		{name: "Kubernetes 403 and Steve 404", k8sErr: status403, serve: steveStatus(http.StatusNotFound),
			wantSameErr: true, wantRequests: []string{managementNodesPath}},
		{name: "Kubernetes 403 and Steve 500", k8sErr: status403, serve: steveStatus(http.StatusInternalServerError),
			wantStatus: http.StatusInternalServerError, wantRequests: []string{managementNodesPath}},
		{name: "Kubernetes 403 and a Steve item with no name", k8sErr: status403, serve: steveNoName,
			wantErrText: "metadata.name", wantRequests: []string{managementNodesPath}},
		{name: "Kubernetes 403 and a Steve item of another namespace", k8sErr: status403, serve: steveOtherNamespace,
			wantErrText: "namespace", wantRequests: []string{managementNodesPath}},
		{name: "Kubernetes 401", k8sErr: status401, serve: steveThree, wantSameErr: true},
		{name: "Kubernetes 404", k8sErr: status404, serve: steveThree, wantSameErr: true},
		{name: "Kubernetes 500", k8sErr: status500, serve: steveThree, wantSameErr: true},
		{name: "Kubernetes 403 and no root client", k8sErr: status403, serve: steveThree, noRoots: true, wantSameErr: true},
		{name: "Kubernetes 403 and Steve 200 with no items", k8sErr: status403, serve: steveNone,
			wantItems: []unstructured.Unstructured{}, wantRequests: []string{managementNodesPath}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			local := &managementNodeLocal{listErr: tc.k8sErr}
			local.items = tc.k8sItems
			root := &steveRoot{serve: tc.serve}
			f := &steveFactory{root: root}
			var roots engine.RootClientFactory = f
			if tc.noRoots {
				roots = nil
			}
			got, refused, err := ListManagementNodes(t.Context(), local, roots, "c-1")
			if len(tc.wantRequests) > 0 && err == nil {
				assert.Same(t, tc.k8sErr, refused, "the Kubernetes error is returned when Steve listed the nodes")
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
			assert.Equal(t, []string{"c-1"}, local.listNS, "the Kubernetes List is sent with the namespace of the cluster")
			assert.Equal(t, len(tc.wantRequests), f.rootCalls, "root clients handed out")
			assert.Equal(t, tc.wantRequests, root.requested())
		})
	}
}

// TestListManagementNodesRefusesAnEmptyClusterID asserts that an empty cluster
// id returns an internal error before any List and before any root client.
func TestListManagementNodesRefusesAnEmptyClusterID(t *testing.T) {
	t.Parallel()
	local := &managementNodeLocal{}
	f := &steveFactory{root: &steveRoot{serve: func(string, int) (int, any) { return http.StatusOK, steveCollection() }}}
	list, refused, err := ListManagementNodes(t.Context(), local, f, "")
	require.ErrorContains(t, err, "the management nodes are listed for one cluster at a time")
	assert.Nil(t, list)
	require.NoError(t, refused)
	assert.Zero(t, local.lists)
	assert.Zero(t, f.rootCalls)
	assert.Empty(t, f.root.requested())
}
