package resources

import (
	"net/http"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const steveRoleTemplatesPath = "/v1/management.cattle.io.roletemplates"

// steveRoleTemplate is a role template as Steve returns it: the Kubernetes
// object plus what Steve adds.
func steveRoleTemplate(name, context, display string) map[string]any {
	return map[string]any{
		"id": name, "_id": name, "type": "management.cattle.io.roletemplate", "links": map[string]any{"self": "x"},
		"apiVersion": "management.cattle.io/v3", "kind": "RoleTemplate",
		"metadata":    map[string]any{"name": name, "fields": []any{name, context}, "relationships": nil},
		"context":     context,
		"displayName": display,
		"hidden":      false,
		"locked":      false,
	}
}

// kubernetesRoleTemplate is the role template that the Kubernetes API returns
// for the same input as steveRoleTemplate.
func kubernetesRoleTemplate(name, context, display string) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "RoleTemplate",
		"metadata":    map[string]any{"name": name},
		"context":     context,
		"displayName": display,
		"hidden":      false,
		"locked":      false,
	}}
}

// TestGetRoleTemplateReadsSteveOnlyAfterA403 asserts that GetRoleTemplate reads
// a role template through the Steve API only after the Kubernetes API
// responded with 403, and returns the Kubernetes error for every refusal or
// absence that Steve repeats, a Steve 404 included: it is never NOT_FOUND,
// because Steve can respond with 404 for a role template that the caller may
// not get.
// Mutation: read Steve after any Kubernetes error; turn a Steve 404 into
// NOT_FOUND; remove the nil check of roots.
func TestGetRoleTemplateReadsSteveOnlyAfterA403(t *testing.T) {
	t.Parallel()
	const name = "project-member"
	gr := schema.GroupResource{Group: "management.cattle.io", Resource: "roletemplates"}
	notAStatus := apierrors.NewGenericServerResponse(http.StatusForbidden, "get", gr, name, "", 0, true)
	status403 := kubernetesStatus(http.StatusForbidden, false)
	status404 := kubernetesStatus(http.StatusNotFound, false)
	status500 := kubernetesStatus(http.StatusInternalServerError, false)

	otherRoleTemplate := func(string, int) (int, any) {
		return http.StatusOK, steveRoleTemplate("cluster-owner", "cluster", "Cluster Owner")
	}
	steveStatus := func(code int) func(string, int) (int, any) {
		return func(string, int) (int, any) { return code, nil }
	}
	steveOK := func(string, int) (int, any) {
		return http.StatusOK, steveRoleTemplate(name, "project", "Project Member")
	}
	want := kubernetesRoleTemplate(name, "project", "Project Member")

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
		{name: "Kubernetes 200", k8sObj: &want, serve: steveOK, wantObj: &want},
		{name: "Kubernetes 403 and Steve 200", k8sErr: status403, serve: steveOK,
			wantObj: &want, wantRequests: []string{steveRoleTemplatesPath + "/" + name}},
		{name: "Kubernetes 403 with no Status and Steve 200", k8sErr: notAStatus, serve: steveOK,
			wantObj: &want, wantRequests: []string{steveRoleTemplatesPath + "/" + name}},
		{name: "Kubernetes 403 and Steve 403", k8sErr: status403, serve: steveStatus(http.StatusForbidden),
			wantSameErr: true, wantRequests: []string{steveRoleTemplatesPath + "/" + name}},
		{name: "Kubernetes 403 and Steve 404", k8sErr: status403, serve: steveStatus(http.StatusNotFound),
			wantSameErr: true, wantRequests: []string{steveRoleTemplatesPath + "/" + name}},
		{name: "Kubernetes 403 and Steve 500", k8sErr: status403, serve: steveStatus(http.StatusInternalServerError),
			wantStatus: http.StatusInternalServerError, wantRequests: []string{steveRoleTemplatesPath + "/" + name}},
		{name: "Kubernetes 403 and Steve responds for another role template", k8sErr: status403, serve: otherRoleTemplate,
			wantErrText: "unexpected response from", wantRequests: []string{steveRoleTemplatesPath + "/" + name}},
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
			got, err := GetRoleTemplate(t.Context(), local, roots, name)
			switch {
			case tc.wantSameErr:
				require.Error(t, err)
				assert.Same(t, tc.k8sErr, err)
				assert.False(t, clierr.IsNotFound(err), "a Steve refusal is never NOT_FOUND")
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

// TestListRoleTemplatesReadsSteveOnlyAfterA403 asserts that ListRoleTemplates
// lists role templates through the Steve API only after the Kubernetes API
// responds with 403, in the shape of the Kubernetes list and in the order of
// the names, and returns the Kubernetes error for every refusal that Steve
// repeats, and the Steve error for any other.
// Mutation: remove SteveReadOnForbidden from the roletemplate row; list
// through the local client only; read Steve after any Kubernetes error; remove
// the nil check of roots.
func TestListRoleTemplatesReadsSteveOnlyAfterA403(t *testing.T) {
	t.Parallel()
	gr := schema.GroupResource{Group: "management.cattle.io", Resource: "roletemplates"}
	notAStatus := apierrors.NewGenericServerResponse(http.StatusForbidden, "list", gr, "", "", 0, true)
	status403 := kubernetesStatus(http.StatusForbidden, false)
	status404 := kubernetesStatus(http.StatusNotFound, false)
	status500 := kubernetesStatus(http.StatusInternalServerError, false)

	steveStatus := func(code int) func(string, int) (int, any) {
		return func(string, int) (int, any) { return code, nil }
	}
	steveThree := func(string, int) (int, any) {
		return http.StatusOK, steveCollection(
			steveRoleTemplate("project-owner", "project", "Project Owner"),
			steveRoleTemplate("cluster-owner", "cluster", "Cluster Owner"),
			steveRoleTemplate("admin", "cluster", "Admin"),
		)
	}
	steveNone := func(string, int) (int, any) { return http.StatusOK, steveCollection() }
	sorted := []unstructured.Unstructured{
		kubernetesRoleTemplate("admin", "cluster", "Admin"),
		kubernetesRoleTemplate("cluster-owner", "cluster", "Cluster Owner"),
		kubernetesRoleTemplate("project-owner", "project", "Project Owner"),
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
			wantItems: sorted, wantRequests: []string{steveRoleTemplatesPath}},
		{name: "Kubernetes 403 with no Status and Steve 200", k8sErr: notAStatus, serve: steveThree,
			wantItems: sorted, wantRequests: []string{steveRoleTemplatesPath}},
		{name: "Kubernetes 403 and Steve 403", k8sErr: status403, serve: steveStatus(http.StatusForbidden),
			wantSameErr: true, wantRequests: []string{steveRoleTemplatesPath}},
		{name: "Kubernetes 403 and Steve 404", k8sErr: status403, serve: steveStatus(http.StatusNotFound),
			wantSameErr: true, wantRequests: []string{steveRoleTemplatesPath}},
		{name: "Kubernetes 403 and Steve 500", k8sErr: status403, serve: steveStatus(http.StatusInternalServerError),
			wantStatus: http.StatusInternalServerError, wantRequests: []string{steveRoleTemplatesPath}},
		{name: "Kubernetes 404", k8sErr: status404, serve: steveThree, wantSameErr: true},
		{name: "Kubernetes 500", k8sErr: status500, serve: steveThree, wantSameErr: true},
		{name: "Kubernetes 403 and no root client", k8sErr: status403, serve: steveThree, noRoots: true, wantSameErr: true},
		{name: "Kubernetes 403 and Steve 200 with no items", k8sErr: status403, serve: steveNone,
			wantItems: []unstructured.Unstructured{}, wantRequests: []string{steveRoleTemplatesPath}},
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
			got, err := ListRoleTemplates(t.Context(), local, roots)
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

// TestGetRoleTemplatesOfAUserReadThroughSteve asserts that the generated get
// of role templates, a list and one by name, reads the Steve API after a
// Kubernetes 403, returns the Kubernetes shape sorted by name, keeps the
// objects whose labels match --selector without sending Steve a selector, and
// returns the Kubernetes error when Steve responds with 403 or 404. A missing id
// ends with that error.
// Mutation: remove SteveReadOnForbidden from the roletemplate row; remove the
// key of the row from the types of steveList or steveGet.
func TestGetRoleTemplatesOfAUserReadThroughSteve(t *testing.T) {
	t.Parallel()
	labeled := steveRoleTemplate("project-owner", "project", "Project Owner")
	labeled["metadata"].(map[string]any)["labels"] = map[string]any{"team": "a"}
	items := []map[string]any{labeled, steveRoleTemplate("cluster-owner", "cluster", "Cluster Owner")}

	t.Run("list", func(t *testing.T) {
		t.Parallel()
		client, f, _ := memberFixture(typeResponse(map[string][]map[string]any{steveRoleTemplatesPath: items}))
		res, err := runGet(t, "roletemplate", f, input{})
		require.NoError(t, err)
		got := decodeList(t, res)
		assert.Equal(t, []string{"cluster-owner", "project-owner"}, namesOf(got))
		assertNoSteveFields(t, got)
		assert.Equal(t, []string{steveRoleTemplatesPath}, f.root.requested())
		assert.Equal(t, 1, client.listCalls)
	})
	t.Run("list with a selector", func(t *testing.T) {
		t.Parallel()
		_, f, _ := memberFixture(typeResponse(map[string][]map[string]any{steveRoleTemplatesPath: items}))
		res, err := runGet(t, "roletemplate", f, input{s: map[string]string{"selector": "team=a"}})
		require.NoError(t, err)
		assert.Equal(t, []string{"project-owner"}, namesOf(decodeList(t, res)))
		assert.Equal(t, []string{steveRoleTemplatesPath}, f.root.requested(), "Steve is never sent a selector")
	})
	for _, s := range steveItemShapes {
		t.Run("get "+s.name, func(t *testing.T) {
			t.Parallel()
			want := steveRoleTemplatesPath + "/project-owner"
			_, f, _ := memberFixture(func(p string, _ int) (int, any) {
				if p == want {
					return http.StatusOK, s.shape(labeled)
				}
				return http.StatusNotFound, nil
			})
			res, err := runGet(t, "roletemplate", f, input{args: []string{"project-owner"}})
			require.NoError(t, err)
			obj := decodeOne(t, res)
			assertNoSteveFields(t, []map[string]any{obj})
			assert.Equal(t, "project-owner", obj["metadata"].(map[string]any)["name"])
			assert.Equal(t, []string{want}, f.root.requested())
		})
	}
	t.Run("a missing id", func(t *testing.T) {
		t.Parallel()
		client, f, denied := memberFixture(func(string, int) (int, any) { return http.StatusNotFound, nil })
		_, err := runGet(t, "roletemplate", f, input{args: []string{"no-such-role"}})
		assert.Equal(t, error(denied), err)
		assert.Equal(t, 1, client.getCalls)
		assert.Equal(t, []string{steveRoleTemplatesPath + "/no-such-role"}, f.root.requested())
	})
}

// TestGetRoleTemplateWaitSteve404EndsTheWait asserts that, with --wait, a
// Steve 404 for a role template that the Kubernetes API refused ends the wait
// at once with NOT_FOUND and the hint to list the role templates, and that a
// Steve 403 is the Kubernetes error that the wait treats as transient.
// Mutation: remove the roletemplate case of steveNotFound; remove the check of
// waiting in steveGet.
func TestGetRoleTemplateWaitSteve404EndsTheWait(t *testing.T) {
	withFastPoll(t)
	_, f, _ := memberFixture(func(string, int) (int, any) { return http.StatusNotFound, nil })
	start := time.Now()
	_, err := runGet(t, "roletemplate", f, waitInput([]string{"no-such-role"}, map[string]string{"for": "state=active"}))
	require.Error(t, err)
	assert.True(t, clierr.IsNotFound(err))
	assert.Equal(t, clierr.CodeNotFound, asClierr(t, err).Code)
	assert.Equal(t, clierr.Rancher+" get roletemplates", asClierr(t, err).Hint)
	assert.Less(t, time.Since(start), 10*time.Second, "the wait ends at once, not at the timeout")

	_, f, denied := memberFixture(func(string, int) (int, any) { return http.StatusForbidden, nil })
	_, err = runGet(t, "roletemplate", f, waitInput([]string{"no-such-role"}, map[string]string{"for": "state=active", "timeout": "100ms"}))
	require.Error(t, err)
	assert.False(t, clierr.IsNotFound(err))
	require.ErrorContains(t, err, "timed out waiting")
	require.ErrorContains(t, err, denied.Message)
}
