package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// TestUsageProjectListsPodsAndMetricsInEachNamespaceAfterA403 asserts that
// usage --project (grouped by namespace, and by pod) gives the same rows when
// the Kubernetes API refuses the lists of pods and pod metrics across all
// namespaces as when it returns them, by listing each namespace of the project
// after the refusal.
func TestUsageProjectListsPodsAndMetricsInEachNamespaceAfterA403(t *testing.T) {
	t.Parallel()
	pods := mustKind(t, "pod")
	for _, by := range []string{"", "pod"} {
		t.Run("by "+by, func(t *testing.T) {
			t.Parallel()
			in := input{s: map[string]string{"cluster": "c-test", "project": "p-1", "by": by}}

			fac, root, allowed := setUpRefusedListsFixture(t, false)
			want, err := execReadCtx(t, withProject(t, "c-test", "p-1", "web", "ns-a", "ns-b"), NewUsage(fac, root.roots()), in)
			require.NoError(t, err)
			wantRows := want.Data.(usageEnvelope).Data
			require.NotEmpty(t, wantRows)
			assert.Equal(t, []string{""}, allowed.listedNamespaces(pods.GVR), "the allowed run sends one list of pods")

			fac, root, refused := setUpRefusedListsFixture(t, true)
			got, err := execReadCtx(t, withProject(t, "c-test", "p-1", "web", "ns-a", "ns-b"), NewUsage(fac, root.roots()), in)
			require.NoError(t, err)
			assert.Equal(t, wantRows, got.Data.(usageEnvelope).Data)
			assert.Equal(t, want.Warnings, got.Warnings)
			assert.Empty(t, got.Data.(usageEnvelope).Degraded)
			assert.Equal(t, []string{"", "ns-a", "ns-b"}, refused.listedNamespaces(pods.GVR))
			assert.Equal(t, []string{"", "ns-a", "ns-b"}, refused.listedNamespaces(podMetricsGVR))
		})
	}
}

// TestUsageByProjectReadsTheNamespacesThroughSteveAfterA403 asserts that
// usage --by project, when the Kubernetes API refuses the list of every
// namespace, reads the namespaces the Steve API lists for the caller, lists the pods of
// each of them, and says so in a warning unless --project is set.
func TestUsageByProjectReadsTheNamespacesThroughSteveAfterA403(t *testing.T) {
	t.Parallel()
	nsKind := mustKind(t, "namespace")
	pods := mustKind(t, "pod")
	annotated := func(name, project string) map[string]any {
		return map[string]any{"id": name, "metadata": map[string]any{"name": name, "annotations": map[string]any{"field.cattle.io/projectId": "c-test:" + project}}}
	}
	setUp := func() (*fakeFactory, *steveRoot, *fakeClient) {
		fac, root, refused := setUpRefusedListsFixture(t, true)
		refused.withListErrNS(nsKind.GVR, "", kubeForbidden(nsKind.GVR, ""))
		refused.withListNS(pods.GVR, "ns-c", &unstructured.UnstructuredList{})
		refused.withListNS(podMetricsGVR, "ns-c", &unstructured.UnstructuredList{})
		root.answer(steveNamespacesPath("c-test"), stevePage(annotated("ns-a", "p-1"), annotated("ns-b", "p-1"), annotated("ns-c", "p-2")))
		return fac, root, refused
	}

	t.Run("without --project", func(t *testing.T) {
		t.Parallel()
		fac, root, client := setUp()
		res, err := execRead(t, NewUsage(fac, root.roots()), input{s: map[string]string{"cluster": "c-test", "by": "project"}})
		require.NoError(t, err)
		env := res.Data.(usageEnvelope)
		require.Contains(t, env.Data, "p-1")
		assert.Equal(t, "150m", env.Data["p-1"].CPUUsage, "the pod metrics of both namespaces")
		require.NotEmpty(t, res.Warnings)
		assert.Equal(t, resources.NamespaceListRefusedWarning("c-test"), res.Warnings[0])
		assert.Equal(t, []string{"", "ns-a", "ns-b", "ns-c"}, client.listedNamespaces(pods.GVR), "every namespace the Steve API returns")
	})

	t.Run("with --project", func(t *testing.T) {
		t.Parallel()
		fac, root, client := setUp()
		res, err := execReadCtx(t, withProject(t, "c-test", "p-1", "web", "ns-a", "ns-b"), NewUsage(fac, root.roots()),
			input{s: map[string]string{"cluster": "c-test", "by": "project", "project": "p-1"}})
		require.NoError(t, err)
		assert.Contains(t, res.Data.(usageEnvelope).Data, "p-1")
		for _, w := range res.Warnings {
			assert.NotContains(t, w, "refused the list of every namespace")
		}
		assert.Equal(t, []string{"", "ns-a", "ns-b"}, client.listedNamespaces(pods.GVR), "the project's namespaces only")
	})
}

// TestUsageByProjectFailsWithTheErrorOfTheFirstRefusedNamespace asserts that
// when the Kubernetes API refuses the list of pods in one of the namespaces the
// Steve API returned, usage --by project fails with that refusal.
func TestUsageByProjectFailsWithTheErrorOfTheFirstRefusedNamespace(t *testing.T) {
	t.Parallel()
	nsKind := mustKind(t, "namespace")
	pods := mustKind(t, "pod")
	fac, root, client := setUpRefusedListsFixture(t, true)
	client.withListErrNS(nsKind.GVR, "", kubeForbidden(nsKind.GVR, ""))
	client.withListErrNS(pods.GVR, "ns-b", kubeForbidden(pods.GVR, "ns-b"))
	item := func(name string) map[string]any {
		return map[string]any{"id": name, "metadata": map[string]any{"name": name, "annotations": map[string]any{"field.cattle.io/projectId": "c-test:p-1"}}}
	}
	root.answer(steveNamespacesPath("c-test"), stevePage(item("ns-a"), item("ns-b")))
	_, err := execRead(t, NewUsage(fac, root.roots()), input{s: map[string]string{"cluster": "c-test", "by": "project"}})
	require.ErrorContains(t, err, `in the namespace "ns-b"`)
}

// memoryRoot responds to the root GETs of a test from memory, with no socket. A
// test inside a synctest bubble can use it.
type memoryRoot map[string]steveAnswer

func (m memoryRoot) GetJSON(_ context.Context, path string) ([]byte, error) {
	a, ok := m[path]
	if !ok {
		a = steveAnswer{status: http.StatusNotFound}
	}
	if a.status >= 200 && a.status < 300 {
		return json.Marshal(a.body)
	}
	return nil, clierr.FromResponse("rancher root GET "+path, http.MethodGet, a.status, nil, &clierr.Request{})
}

// TestUsageSendsAtMostFiveNamespaceListsAtATime asserts that, for a project
// with 12 namespaces and a Kubernetes API that refuses the lists of pods and pod
// metrics across all namespaces, usage lists at most 5 namespaces at a time in
// every grouping that lists them one by one: the 12 lists of pods and the 12
// lists of pod metrics are all sent.
func TestUsageSendsAtMostFiveNamespaceListsAtATime(t *testing.T) {
	t.Parallel()
	nsKind := mustKind(t, "namespace")
	var members []string
	var items []map[string]any
	for i := range 12 {
		name := fmt.Sprintf("ns-%02d", i)
		members = append(members, name)
		items = append(items, map[string]any{"id": name, "metadata": map[string]any{"name": name, "annotations": map[string]any{"field.cattle.io/projectId": "c-test:p-1"}}})
	}
	for name, in := range map[string]input{
		"by namespace with --project": {s: map[string]string{"cluster": "c-test", "project": "p-1"}},
		"by pod with --project":       {s: map[string]string{"cluster": "c-test", "project": "p-1", "by": "pod"}},
		"by project with --project":   {s: map[string]string{"cluster": "c-test", "project": "p-1", "by": "project"}},
		"by project":                  {s: map[string]string{"cluster": "c-test", "by": "project"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := memoryRoot{steveProjectsPath("c-test"): stevePage(steveProjectItem("c-test", "p-1", "web")), steveNamespacesPath("c-test"): stevePage(items...)}
			downstream := newFakeClient()
			for _, gvr := range []schema.GroupVersionResource{nsKind.GVR, mustKind(t, "pod").GVR, podMetricsGVR} {
				downstream.withListErrNS(gvr, "", kubeForbidden(gvr, ""))
			}
			client := &slowClient{fakeClient: downstream}
			synctest.Test(t, func(t *testing.T) {
				_, err := execReadCtx(t, withProject(t, "c-test", "p-1", "web", members...), NewUsage(&fakeFactory{client: client}, fakeRoots{rc: root}), in)
				require.NoError(t, err)
			})
			assert.Equal(t, 24, client.total, "12 lists of pods and 12 of pod metrics")
			assert.Equal(t, 5, client.most, "at most 5 lists of one namespace at a time")
		})
	}
}

// TestUsageByProjectReadsNoSteveAfterAResponseOtherThanAKubernetes403 asserts that a 500 to the
// list of every namespace is the error of usage --by project and the Steve API
// is not read.
func TestUsageByProjectReadsNoSteveAfterAResponseOtherThanAKubernetes403(t *testing.T) {
	t.Parallel()
	nsKind := mustKind(t, "namespace")
	fac, root, client := setUpRefusedListsFixture(t, true)
	failure := kubeResponse(500, "InternalError", "etcd is down")
	client.withListErrNS(nsKind.GVR, "", failure)
	_, err := execRead(t, NewUsage(fac, root.roots()), input{s: map[string]string{"cluster": "c-test", "by": "project"}})
	assert.Same(t, failure, err)
	assert.NotContains(t, root.requests(), steveNamespacesPath("c-test"))
}

// TestUsageWithNeitherNamespaceNorProjectStaysRefused asserts that usage with
// neither --namespace nor --project returns the Kubernetes API's refusal of the
// list of pods across all namespaces: no namespace is listed and the Steve API
// is not read.
func TestUsageWithNeitherNamespaceNorProjectStaysRefused(t *testing.T) {
	t.Parallel()
	pods := mustKind(t, "pod")
	fac, root, client := setUpRefusedListsFixture(t, true)
	_, err := execRead(t, NewUsage(fac, root.roots()), input{s: map[string]string{"cluster": "c-test"}})
	require.Error(t, err)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeRBAC, ce.Code)
	assert.Equal(t, []string{""}, client.listedNamespaces(pods.GVR))
	assert.NotContains(t, root.requests(), steveNamespacesPath("c-test"))
}
