package resources

import (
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

// TestGetFeatureReadsSteveOnlyAfterA403 asserts that GetFeature gets a feature
// through the Steve API only after the Kubernetes API responds with 403, in the
// shape of the Kubernetes object, and that a name that is absent from a Steve
// list with items is NOT_FOUND, an empty list and a Steve 403 or 404 return the
// Kubernetes error and any other Steve error is returned.
// Mutation: read Steve after any Kubernetes error; return the Kubernetes error
// for a name that is not in the list; return NOT_FOUND for an empty list;
// remove SteveReadOnForbidden from the feature row.
func TestGetFeatureReadsSteveOnlyAfterA403(t *testing.T) {
	t.Parallel()
	status403 := kubernetesStatus(http.StatusForbidden, false)
	status404 := kubernetesStatus(http.StatusNotFound, false)
	status500 := kubernetesStatus(http.StatusInternalServerError, false)
	notAStatus := apierrors.NewGenericServerResponse(http.StatusForbidden, "get", schema.GroupResource{Group: "management.cattle.io", Resource: "features"}, "fleet", "", 0, true)

	steveStatus := func(code int) func(string, int) (int, any) {
		return func(string, int) (int, any) { return code, nil }
	}
	steveTwo := func(string, int) (int, any) {
		return http.StatusOK, steveCollection(steveFeature("harvester", false), steveFeature("fleet", true))
	}
	steveNone := func(string, int) (int, any) { return http.StatusOK, steveCollection() }
	want := kubernetesFeature("fleet", true)

	tests := []struct {
		name         string
		k8sErr       error
		serve        func(path string, n int) (int, any)
		noRoots      bool
		wantFound    bool
		wantSameErr  bool
		wantNotFound bool
		wantStatus   int
		wantRequests []string
	}{
		{name: "Kubernetes 200", serve: steveTwo, wantFound: true},
		{name: "Kubernetes 403 and found through Steve", k8sErr: status403, serve: steveTwo,
			wantFound: true, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 with no Status and found through Steve", k8sErr: notAStatus, serve: steveTwo,
			wantFound: true, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 and absent from a list with items", k8sErr: status403,
			serve:        func(string, int) (int, any) { return http.StatusOK, steveCollection(steveFeature("harvester", false)) },
			wantNotFound: true, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 and an empty list", k8sErr: status403, serve: steveNone,
			wantSameErr: true, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 and Steve 403", k8sErr: status403, serve: steveStatus(http.StatusForbidden),
			wantSameErr: true, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 and Steve 404", k8sErr: status403, serve: steveStatus(http.StatusNotFound),
			wantSameErr: true, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 403 and Steve 500", k8sErr: status403, serve: steveStatus(http.StatusInternalServerError),
			wantStatus: http.StatusInternalServerError, wantRequests: []string{steveFeaturesPath}},
		{name: "Kubernetes 404", k8sErr: status404, serve: steveTwo, wantSameErr: true},
		{name: "Kubernetes 500", k8sErr: status500, serve: steveTwo, wantSameErr: true},
		{name: "Kubernetes 403 and no root client", k8sErr: status403, serve: steveTwo, noRoots: true, wantSameErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			local := &memClient{getErr: tc.k8sErr, items: []unstructured.Unstructured{want}}
			root := &steveRoot{serve: tc.serve}
			f := &steveFactory{root: root}
			var roots engine.RootClientFactory = f
			if tc.noRoots {
				roots = nil
			}
			got, err := GetFeature(t.Context(), local, roots, "fleet")
			switch {
			case tc.wantFound:
				require.NoError(t, err)
				assert.Equal(t, want.Object, got.Object)
			case tc.wantSameErr:
				require.Error(t, err)
				assert.Same(t, tc.k8sErr, err)
			case tc.wantNotFound:
				require.Error(t, err)
				assert.True(t, clierr.IsNotFound(err), "error: %v", err)
				assert.NotSame(t, tc.k8sErr, err)
			default:
				st, ok := clierr.HTTPStatus(err)
				require.True(t, ok, "error: %v", err)
				assert.Equal(t, tc.wantStatus, st)
			}
			assert.Equal(t, []string{"fleet"}, local.getName)
			assert.Equal(t, len(tc.wantRequests), f.rootCalls, "root clients handed out")
			assert.ElementsMatch(t, tc.wantRequests, root.requested())
		})
	}
}
