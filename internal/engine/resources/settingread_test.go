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

const settingsPath = "/v1/management.cattle.io.settings/"

// steveSetting is a setting as Steve returns it: the Kubernetes object plus
// what Steve adds.
func steveSetting(name, value, def string) map[string]any {
	return map[string]any{
		"id": name, "type": "management.cattle.io.setting", "links": map[string]any{"self": "x"},
		"apiVersion": "management.cattle.io/v3", "kind": "Setting",
		"metadata": map[string]any{
			"name": name, "fields": []any{name, value}, "relationships": nil,
			"state": map[string]any{"name": "active"},
		},
		"value": value, "default": def,
	}
}

// kubernetesSetting is the setting that the Kubernetes API returns for the
// same input as steveSetting.
func kubernetesSetting(name, value, def string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "Setting",
		"metadata": map[string]any{"name": name},
		"value":    value, "default": def,
	}}
}

// TestGetSettingReadsSteveOnlyAfterA403 asserts that GetSetting reads a
// setting through the Steve API only after the Kubernetes API answered 403,
// and returns the Kubernetes error for every refusal or absence that Steve
// repeats.
func TestGetSettingReadsSteveOnlyAfterA403(t *testing.T) {
	t.Parallel()
	const name = "shell-image"
	gr := schema.GroupResource{Group: "management.cattle.io", Resource: "settings"}
	notAStatus := apierrors.NewGenericServerResponse(http.StatusForbidden, "get", gr, name, "", 0, true)
	status403 := kubernetesStatus(http.StatusForbidden, false)
	status404 := kubernetesStatus(http.StatusNotFound, false)
	status500 := kubernetesStatus(http.StatusInternalServerError, false)

	otherSetting := func(string, int) (int, any) { return http.StatusOK, steveSetting("cacerts", "x", "") }
	steveStatus := func(code int) func(string, int) (int, any) {
		return func(string, int) (int, any) { return code, nil }
	}
	steveOK := func(string, int) (int, any) {
		return http.StatusOK, steveSetting(name, "rancher/shell:v1", "rancher/shell:v0")
	}

	tests := []struct {
		name         string
		k8sObj       *unstructured.Unstructured
		k8sErr       error
		serve        func(path string, n int) (int, any)
		noRoots      bool
		wantObj      *unstructured.Unstructured
		wantSameErr  bool
		wantStatus   int
		wantErrText  string
		wantRequests []string
	}{
		{name: "Kubernetes 200", k8sObj: kubernetesSetting(name, "rancher/shell:v1", "rancher/shell:v0"), serve: steveOK,
			wantObj: kubernetesSetting(name, "rancher/shell:v1", "rancher/shell:v0")},
		{name: "Kubernetes 403 and Steve 200", k8sErr: status403, serve: steveOK,
			wantObj: kubernetesSetting(name, "rancher/shell:v1", "rancher/shell:v0"), wantRequests: []string{settingsPath + name}},
		{name: "Kubernetes 403 with no Status and Steve 200", k8sErr: notAStatus, serve: steveOK,
			wantObj: kubernetesSetting(name, "rancher/shell:v1", "rancher/shell:v0"), wantRequests: []string{settingsPath + name}},
		{name: "Kubernetes 403 and Steve 403", k8sErr: status403, serve: steveStatus(http.StatusForbidden),
			wantSameErr: true, wantRequests: []string{settingsPath + name}},
		{name: "Kubernetes 403 and Steve 404", k8sErr: status403, serve: steveStatus(http.StatusNotFound),
			wantSameErr: true, wantRequests: []string{settingsPath + name}},
		{name: "Kubernetes 403 and Steve 500", k8sErr: status403, serve: steveStatus(http.StatusInternalServerError),
			wantStatus: http.StatusInternalServerError, wantRequests: []string{settingsPath + name}},
		{name: "Kubernetes 403 and Steve answers for another setting", k8sErr: status403, serve: otherSetting,
			wantErrText: "unexpected response from", wantRequests: []string{settingsPath + name}},
		{name: "Kubernetes 404", k8sErr: status404, serve: steveOK, wantSameErr: true},
		{name: "Kubernetes 500", k8sErr: status500, serve: steveOK, wantSameErr: true},
		{name: "Kubernetes 403 and no root client", k8sErr: status403, serve: steveOK, noRoots: true, wantSameErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			local := &memClient{getErr: tc.k8sErr}
			if tc.k8sObj != nil {
				local.items = []unstructured.Unstructured{*tc.k8sObj}
			}
			root := &steveRoot{serve: tc.serve}
			f := &steveFactory{root: root}
			var roots engine.RootClientFactory = f
			if tc.noRoots {
				roots = nil
			}
			got, err := GetSetting(t.Context(), local, roots, name)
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
				assert.Equal(t, tc.wantObj.Object, got.Object)
			}
			assert.Equal(t, []string{name}, local.getName)
			assert.Equal(t, len(tc.wantRequests), f.rootCalls, "root clients handed out")
			assert.ElementsMatch(t, tc.wantRequests, root.requested())
		})
	}
}
