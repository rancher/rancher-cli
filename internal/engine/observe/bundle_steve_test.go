package observe

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	steveSettingType = "management.cattle.io.settings"
	steveFeatureType = "management.cattle.io.features"
)

// steveSettingsRoot is a root client that serves the settings and the features
// as the Steve API does and every other path as its fakeRoot does.
type steveSettingsRoot struct {
	*fakeRoot
	settings map[string]string
	features []map[string]any
	// statusErr, when set, is the error that every settings and features
	// request returns.
	statusErr error
	paths     []string
}

func (r *steveSettingsRoot) GetJSON(ctx context.Context, path string) ([]byte, error) {
	r.paths = append(r.paths, path)
	isSetting := slices.ContainsFunc(settingsAllowlist, func(name string) bool {
		return path == (steve.Request{Type: steveSettingType, Name: name}).Path()
	})
	isFeatures := path == (steve.Request{Type: steveFeatureType}).Path()
	if !isSetting && !isFeatures {
		return r.fakeRoot.GetJSON(ctx, path)
	}
	if r.statusErr != nil {
		return nil, r.statusErr
	}
	if isFeatures {
		data := make([]any, len(r.features))
		for i, item := range r.features {
			data[i] = item
		}
		return json.Marshal(map[string]any{"data": data, "count": len(data), "revision": "1", "type": "collection"})
	}
	for name, value := range r.settings {
		if path == (steve.Request{Type: steveSettingType, Name: name}).Path() {
			return json.Marshal(map[string]any{
				"id": name, "type": "management.cattle.io.setting", "links": map[string]any{"self": "x"},
				"apiVersion": "management.cattle.io/v3", "kind": "Setting",
				"metadata": map[string]any{"name": name, "fields": []any{name, value}, "relationships": nil},
				"value":    value,
			})
		}
	}
	return nil, rootStatusError(http.StatusNotFound, path)
}

// steveFeature is a feature as the Steve API returns it.
func steveFeature(name string, value bool) map[string]any {
	return map[string]any{
		"id": name, "type": "management.cattle.io.feature", "links": map[string]any{"self": "x"},
		"apiVersion": "management.cattle.io/v3", "kind": "Feature",
		"metadata": map[string]any{"name": name, "fields": []any{name}, "relationships": nil},
		"spec":     map[string]any{"value": value},
		"status":   map[string]any{"default": false, "lockedValue": false, "description": "the feature " + name},
	}
}

// proxyRefusal is the error of Rancher's proxy to the local cluster for a
// caller that cannot get the local cluster: a 403 with no Kubernetes Status.
func proxyRefusal() error {
	return clierr.FromResponse("kubernetes GET /apis/management.cattle.io/v3/settings", http.MethodGet, http.StatusForbidden, nil, &clierr.Request{})
}

func allowlistValues() map[string]string {
	values := map[string]string{}
	for _, name := range settingsAllowlist {
		values[name] = "value of " + name
	}
	return values
}

// TestCollectSettingsReadsSteveAfterA403 asserts that each setting that the
// Kubernetes API refuses with 403 is read through the Steve API, that a Steve
// 403 or 404 leaves the Kubernetes error as the failure, that any other Steve
// error is the failure, and that no other Kubernetes error sends a Steve
// request.
// Mutation: read the settings with the local client only.
func TestCollectSettingsReadsSteveAfterA403(t *testing.T) {
	t.Parallel()
	refusal := proxyRefusal()
	steveFailure := rootStatusError(http.StatusInternalServerError, "/v1/steve-failure")
	k8s500 := statusFailure(500)
	tests := []struct {
		name         string
		k8sErr       error
		steve        *steveSettingsRoot
		noRoots      bool
		wantValues   map[string]string
		wantFailure  error
		wantRequests int
	}{
		{name: "Kubernetes 403 and Steve 200", k8sErr: refusal, steve: &steveSettingsRoot{settings: allowlistValues()},
			wantValues: allowlistValues(), wantRequests: len(settingsAllowlist)},
		{name: "Kubernetes 403 and Steve 403", k8sErr: refusal, steve: &steveSettingsRoot{statusErr: rootStatusError(http.StatusForbidden, "/v1/x")},
			wantFailure: refusal, wantRequests: len(settingsAllowlist)},
		{name: "Kubernetes 403 and Steve 404", k8sErr: refusal, steve: &steveSettingsRoot{},
			wantFailure: refusal, wantRequests: len(settingsAllowlist)},
		{name: "Kubernetes 403 and Steve 500", k8sErr: refusal, steve: &steveSettingsRoot{statusErr: steveFailure},
			wantFailure: steveFailure, wantRequests: len(settingsAllowlist)},
		{name: "Kubernetes 403 and no root client", k8sErr: refusal, steve: &steveSettingsRoot{settings: allowlistValues()}, noRoots: true,
			wantFailure: refusal},
		{name: "Kubernetes 500", k8sErr: k8s500, steve: &steveSettingsRoot{settings: allowlistValues()},
			wantFailure: k8s500},
		{name: "Kubernetes 404", k8sErr: statusFailure(404), steve: &steveSettingsRoot{settings: allowlistValues()},
			wantValues: map[string]string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.steve.fakeRoot = &fakeRoot{}
			local := newFakeClient()
			for _, name := range settingsAllowlist {
				local.withGetErr(settingKind.GVR, "", name, tc.k8sErr)
			}
			var roots engine.RootClientFactory = rootOf{root: tc.steve}
			if tc.noRoots {
				roots = nil
			}
			values, data, err := collectSettings(t.Context(), local, roots)
			assert.Len(t, tc.steve.paths, tc.wantRequests)
			if tc.wantFailure != nil {
				require.ErrorIs(t, err, tc.wantFailure)
				assert.Empty(t, values)
				assert.Nil(t, data)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantValues, values)
			assert.NotNil(t, data)
		})
	}
}

// TestCollectFeaturesReadsSteveAfterA403 asserts that the features list that
// the Kubernetes API refuses with 403 is read through the Steve API, in the
// order of the feature names, that a Steve 403 or 404 returns the Kubernetes
// error, that any other Steve error is returned, and that no other Kubernetes
// error sends a Steve request.
// Mutation: list the features with the local client only.
func TestCollectFeaturesReadsSteveAfterA403(t *testing.T) {
	t.Parallel()
	refusal := proxyRefusal()
	steveFailure := rootStatusError(http.StatusInternalServerError, "/v1/steve-failure")
	k8s500 := statusFailure(500)
	features := []map[string]any{steveFeature("zeta", true), steveFeature("alpha", false)}
	tests := []struct {
		name         string
		k8sErr       error
		steve        *steveSettingsRoot
		noRoots      bool
		wantNames    []string
		wantErr      error
		wantRequests int
	}{
		{name: "Kubernetes 403 and Steve 200", k8sErr: refusal, steve: &steveSettingsRoot{features: features},
			wantNames: []string{"alpha", "zeta"}, wantRequests: 1},
		{name: "Kubernetes 403 and Steve 200 with no features", k8sErr: refusal, steve: &steveSettingsRoot{},
			wantNames: []string{}, wantRequests: 1},
		{name: "Kubernetes 403 and Steve 403", k8sErr: refusal, steve: &steveSettingsRoot{statusErr: rootStatusError(http.StatusForbidden, "/v1/x")},
			wantErr: refusal, wantRequests: 1},
		{name: "Kubernetes 403 and Steve 404", k8sErr: refusal, steve: &steveSettingsRoot{statusErr: rootStatusError(http.StatusNotFound, "/v1/x")},
			wantErr: refusal, wantRequests: 1},
		{name: "Kubernetes 403 and Steve 500", k8sErr: refusal, steve: &steveSettingsRoot{statusErr: steveFailure},
			wantErr: steveFailure, wantRequests: 1},
		{name: "Kubernetes 403 and no root client", k8sErr: refusal, steve: &steveSettingsRoot{features: features}, noRoots: true,
			wantErr: refusal},
		{name: "Kubernetes 500", k8sErr: k8s500, steve: &steveSettingsRoot{features: features}, wantErr: k8s500},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.steve.fakeRoot = &fakeRoot{}
			local := newFakeClient().withDeniedKind(featureKind.GVR, tc.k8sErr)
			var roots engine.RootClientFactory = rootOf{root: tc.steve}
			if tc.noRoots {
				roots = nil
			}
			data, err := collectFeatures(t.Context(), local, roots)
			assert.Len(t, tc.steve.paths, tc.wantRequests)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			var rows []featureRow
			require.NoError(t, json.Unmarshal(data, &rows))
			names := make([]string, len(rows))
			for i, row := range rows {
				names[i] = row.Name
			}
			assert.Equal(t, tc.wantNames, names)
		})
	}
}

// TestSupportBundleReadsSettingsAndFeaturesThroughSteveAfterA403 asserts that
// a bundle for a caller that Rancher's proxy to the local cluster refuses
// holds the settings, the version and the features that the Steve API
// returns, and that the settings and features items are collected with no error.
// Mutations: read the settings with the local client only; list the features
// with the local client only.
func TestSupportBundleReadsSettingsAndFeaturesThroughSteveAfterA403(t *testing.T) {
	t.Parallel()
	values := allowlistValues()
	values["server-version"] = "v2.16.0"
	factory := exitFactory(failOnly(proxyRefusal(), readSettings, readFeatures))
	steveRoot := &steveSettingsRoot{
		fakeRoot: factory.root, settings: values,
		features: []map[string]any{steveFeature("zeta", true), steveFeature("alpha", false)},
	}
	res, path, err := runExit(t, t.Context(), factory, "local", "webhook", func(c *supportBundleCmd) { c.roots = rootOf{root: steveRoot} })
	require.NoError(t, err)
	data, ok := res.Data.(bundleResult)
	require.True(t, ok)
	assert.Zero(t, data.Errors)
	m := manifestFrom(t, path)
	assert.Equal(t, statusCollected, findItem(t, m, settingsItemName, "").Status)
	assert.Equal(t, statusCollected, findItem(t, m, "rancher/features.json", "").Status)
	assert.Equal(t, "v2.16.0", m.ServerVersion)

	archive := readArchive(t, path)
	file, hasFile := decodeSettingsFile(t, archive)
	require.True(t, hasFile)
	assert.Equal(t, values, file)
	var rows []featureRow
	require.NoError(t, json.Unmarshal([]byte(archive["rancher/features.json"]), &rows))
	require.Len(t, rows, 2)
	assert.Equal(t, "alpha", rows[0].Name)
	assert.Equal(t, "zeta", rows[1].Name)
	assert.True(t, rows[1].Value)
}
