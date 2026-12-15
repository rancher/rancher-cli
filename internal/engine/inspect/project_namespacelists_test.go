package inspect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// kubeForbidden is the error the cluster client returns for the Kubernetes
// API's 403 to a list of gvr by the user u-caller: across all namespaces when
// ns is "", else in ns. The message is the one the API server writes for a
// refusal of its authorizer (k8s.io/apiserver,
// pkg/endpoints/handlers/responsewriters/errors.go, forbiddenMessage), in the
// Status k8s.io/apimachinery's NewForbidden builds.
func kubeForbidden(gvr schema.GroupVersionResource, ns string) error {
	scope := "at the cluster scope"
	if ns != "" {
		scope = fmt.Sprintf("in the namespace %q", ns)
	}
	qualified := schema.GroupResource{Group: gvr.Group, Resource: gvr.Resource}.String()
	return statusResponse(http.StatusForbidden, "Forbidden",
		fmt.Sprintf("%s is forbidden: User %q cannot list resource %q in API group %q %s", qualified, "u-caller", gvr.Resource, gvr.Group, scope),
		map[string]any{"group": gvr.Group, "kind": gvr.Resource})
}

// kubeResponse is the error the cluster client returns for a Kubernetes Status
// response with status, reason and message.
func kubeResponse(status int, reason, message string) error {
	return statusResponse(status, reason, message, nil)
}

func statusResponse(status int, reason, message string, details map[string]any) error {
	st := map[string]any{"kind": "Status", "apiVersion": "v1", "metadata": map[string]any{},
		"status": "Failure", "message": message, "reason": reason, "code": status}
	if details != nil {
		st["details"] = details
	}
	body, _ := json.Marshal(st)
	return clierr.FromResponse("", http.MethodGet, status, body, nil)
}

// listedNamespaces returns the namespace of each List of gvr the client
// received, sorted ("" for a list across all namespaces).
func (f *fakeClient) listedNamespaces(gvr schema.GroupVersionResource) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for i, g := range f.listGVRs {
		if g == gvr {
			out = append(out, f.listNamespaces[i])
		}
	}
	slices.Sort(out)
	return out
}

func podMetricsItem(ns, name, cpu, memory string) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"metadata":   map[string]any{"name": name, "namespace": ns},
		"containers": []any{map[string]any{"name": "c", "usage": map[string]any{"cpu": cpu, "memory": memory}}},
	}}
}

// projectWorkloadGVRs are the kinds inspect project lists across all
// namespaces of the downstream cluster: pods and deployments for the
// namespaces section, pod metrics for the usage section.
func projectWorkloadGVRs(t *testing.T) []schema.GroupVersionResource {
	t.Helper()
	return []schema.GroupVersionResource{mustKind(t, "pod").GVR, mustKind(t, "deployment").GVR, podMetricsGVR}
}

// setUpRefusedListsFixture is setUpProjectFixture with the responses of each
// namespace's lists of pods, deployments and pod metrics, the same items the
// lists across all namespaces return. With refuse, the Kubernetes API refuses
// the three lists across all namespaces (403).
func setUpRefusedListsFixture(t *testing.T, refuse bool) (*fakeFactory, *steveRoot, *fakeClient) {
	t.Helper()
	fac, root, _, downstream := setUpProjectFixture(t, "")
	podKind := mustKind(t, "pod")
	depKind := mustKind(t, "deployment")
	list := func(items ...unstructured.Unstructured) *unstructured.UnstructuredList {
		return &unstructured.UnstructuredList{Items: items}
	}
	downstream.withList(podMetricsGVR, list(podMetricsItem("ns-a", "pod-a1", "100m", "64Mi"), podMetricsItem("ns-b", "pod-b1", "50m", "32Mi")))
	downstream.withListNS(podKind.GVR, "ns-a", list(podListItem("ns-a", "pod-a1")))
	downstream.withListNS(podKind.GVR, "ns-b", list(podListItem("ns-b", "pod-b1"), podListItem("ns-b", "pod-b2")))
	downstream.withListNS(depKind.GVR, "ns-a", list(deploymentListItem("ns-a", "dep-a")))
	downstream.withListNS(depKind.GVR, "ns-b", list())
	downstream.withListNS(podMetricsGVR, "ns-a", list(podMetricsItem("ns-a", "pod-a1", "100m", "64Mi")))
	downstream.withListNS(podMetricsGVR, "ns-b", list(podMetricsItem("ns-b", "pod-b1", "50m", "32Mi")))
	if refuse {
		for _, gvr := range projectWorkloadGVRs(t) {
			downstream.withListErrNS(gvr, "", kubeForbidden(gvr, ""))
		}
	}
	return fac, root, downstream
}

// TestInspectProjectListsEveryKindInEachNamespaceAfterA403 asserts that every
// kind inspect project lists across all namespaces is in projectWorkloadGVRs,
// and that for each of them a 403 to that list is followed by one list in each
// of the project's namespaces, which gives the same document as the lists
// across all namespaces give.
func TestInspectProjectListsEveryKindInEachNamespaceAfterA403(t *testing.T) {
	t.Parallel()
	in := input{args: []string{"p-1"}, s: map[string]string{"cluster": "c-test"}}
	nsKind := mustKind(t, "namespace")

	fac, root, allowed := setUpRefusedListsFixture(t, false)
	want, err := execRead(t, NewInspectProject(fac, root.roots()), in)
	require.NoError(t, err)
	wantData := want.Data.(projectResult)
	require.Len(t, wantData.Namespaces, 2)
	require.NotNil(t, wantData.Usage)
	assert.Equal(t, "150m", wantData.Usage.CPUUsage, "the fixture's pod metrics are read")
	allowed.mu.Lock()
	var acrossAll []schema.GroupVersionResource
	for i, gvr := range allowed.listGVRs {
		if allowed.listNamespaces[i] == "" && gvr != nsKind.GVR {
			acrossAll = append(acrossAll, gvr)
		}
	}
	allowed.mu.Unlock()
	assert.ElementsMatch(t, projectWorkloadGVRs(t), acrossAll,
		"every list inspect project sends across all namespaces is in projectWorkloadGVRs, and each is sent once")

	fac, root, refused := setUpRefusedListsFixture(t, true)
	got, err := execRead(t, NewInspectProject(fac, root.roots()), in)
	require.NoError(t, err)
	gotData := got.Data.(projectResult)
	assert.Empty(t, gotData.Degraded)
	assert.Equal(t, wantData.Namespaces, gotData.Namespaces)
	assert.Equal(t, wantData.Usage, gotData.Usage)
	assert.Equal(t, want.Warnings, got.Warnings)
	for _, gvr := range projectWorkloadGVRs(t) {
		assert.Equal(t, []string{"", "ns-a", "ns-b"}, refused.listedNamespaces(gvr), "%s: the refused list, then one list in each namespace of the project", gvr)
	}
}

// TestInspectProjectRefusedNamespaceListMarksItsSectionUnavailable asserts that
// when the list of one namespace is refused after the list across all
// namespaces was, the section is unavailable as it is when the list across all
// namespaces fails with another error, and the warning quotes the refusal of
// that namespace's list.
func TestInspectProjectRefusedNamespaceListMarksItsSectionUnavailable(t *testing.T) {
	t.Parallel()
	podKind := mustKind(t, "pod")
	depKind := mustKind(t, "deployment")
	cases := []struct {
		name         string
		gvr          schema.GroupVersionResource
		degraded     []string
		namespaces   bool
		usage        bool
		warningLabel string
	}{
		{name: "pods", gvr: podKind.GVR, degraded: []string{sectionNamespaces, sectionUsage}, warningLabel: "namespaces unavailable: "},
		{name: "deployments", gvr: depKind.GVR, degraded: []string{sectionNamespaces}, usage: true, warningLabel: "namespaces unavailable: "},
		{name: "pod metrics", gvr: podMetricsGVR, degraded: []string{sectionMetrics}, namespaces: true, usage: true, warningLabel: "metrics unavailable: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fac, root, downstream := setUpRefusedListsFixture(t, true)
			refusal := kubeForbidden(tc.gvr, "ns-b")
			downstream.withListErrNS(tc.gvr, "ns-b", refusal)

			res, err := execRead(t, NewInspectProject(fac, root.roots()), input{args: []string{"p-1"}, s: map[string]string{"cluster": "c-test"}})
			require.NoError(t, err)
			data := res.Data.(projectResult)
			var sections []string
			for _, d := range data.Degraded {
				assert.Equal(t, clierr.CodeRBAC, d.Code, d.Section)
				sections = append(sections, d.Section)
			}
			assert.Equal(t, tc.degraded, sections)
			assert.Equal(t, tc.namespaces, data.Namespaces != nil, "namespaces")
			assert.Equal(t, tc.usage, data.Usage != nil, "usage")
			require.NotEmpty(t, res.Warnings)
			assert.Equal(t, tc.warningLabel+refusal.Error(), res.Warnings[0])
		})
	}
}

// TestInspectProjectListsNoNamespaceAfterAResponseOtherThanTheKubernetesRefusal
// asserts that the lists of the project's namespaces follow only a 403 to the
// list across all namespaces whose body is a Kubernetes Status. After a 401,
// 404 or 500, a 403 whose body is not a Kubernetes Status, or an RBAC error
// with no HTTP status, no namespace is listed and the section is unavailable
// with that error.
func TestInspectProjectListsNoNamespaceAfterAResponseOtherThanTheKubernetesRefusal(t *testing.T) {
	t.Parallel()
	responses := map[string]error{
		"401":                      kubeResponse(http.StatusUnauthorized, "Unauthorized", "Unauthorized"),
		"404":                      kubeResponse(http.StatusNotFound, "NotFound", "the server could not find the requested resource"),
		"500":                      kubeResponse(http.StatusInternalServerError, "InternalError", "Internal error occurred: etcd"),
		"RBAC with no HTTP status": clierr.New(clierr.CodeRBAC, "pods is forbidden"),
		"403 with a body that is not a Kubernetes Status": clierr.FromResponse("", http.MethodGet, http.StatusForbidden,
			[]byte(`{"type":"error","code":"Forbidden","message":"forbidden by the proxy"}`), nil),
	}
	for _, gvr := range projectWorkloadGVRs(t) {
		for name, response := range responses {
			t.Run(gvr.Resource+"."+gvr.Group+" "+name, func(t *testing.T) {
				t.Parallel()
				fac, root, downstream := setUpRefusedListsFixture(t, false)
				downstream.withListErrNS(gvr, "", response)

				res, err := execRead(t, NewInspectProject(fac, root.roots()), input{args: []string{"p-1"}, s: map[string]string{"cluster": "c-test"}})
				require.NoError(t, err)
				assert.Equal(t, []string{""}, downstream.listedNamespaces(gvr), "no namespace is listed after this response")
				require.NotEmpty(t, res.Data.(projectResult).Degraded)
				assert.Contains(t, res.Warnings[0], response.Error())
			})
		}
	}
}

// TestInspectProjectReturnsTheRefusalOfTheFirstRefusedNamespace asserts that
// when the lists of two namespaces are refused, the warning quotes the refusal
// of the first of them in the order of the namespace names, on every run.
func TestInspectProjectReturnsTheRefusalOfTheFirstRefusedNamespace(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		gvr   schema.GroupVersionResource
		label string
	}{
		{name: "pods", gvr: mustKind(t, "pod").GVR, label: "namespaces unavailable: "},
		{name: "deployments", gvr: mustKind(t, "deployment").GVR, label: "namespaces unavailable: "},
		{name: "pod metrics", gvr: podMetricsGVR, label: "metrics unavailable: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fac, root, downstream := setUpRefusedListsFixture(t, true)
			first := kubeForbidden(tc.gvr, "ns-a")
			downstream.withListErrNS(tc.gvr, "ns-a", first)
			downstream.withListErrNS(tc.gvr, "ns-b", kubeForbidden(tc.gvr, "ns-b"))

			res, err := execRead(t, NewInspectProject(fac, root.roots()), input{args: []string{"p-1"}, s: map[string]string{"cluster": "c-test"}})
			require.NoError(t, err)
			require.NotEmpty(t, res.Warnings)
			assert.Equal(t, tc.label+first.Error(), res.Warnings[0])
		})
	}
}

// TestInspectProjectReadsPodMetricsOfAOneNamespaceProjectInThatNamespace
// asserts that for a project with one namespace the pod metrics are listed in
// that namespace only, whether or not the lists of pods and deployments across
// all namespaces are refused.
func TestInspectProjectReadsPodMetricsOfAOneNamespaceProjectInThatNamespace(t *testing.T) {
	t.Parallel()
	nsKind := mustKind(t, "namespace")
	for _, refuse := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%v", refuse), func(t *testing.T) {
			t.Parallel()
			fac, root, downstream := setUpRefusedListsFixture(t, refuse)
			downstream.withList(nsKind.GVR, &unstructured.UnstructuredList{Items: []unstructured.Unstructured{nsListItem("ns-a")}})

			res, err := execRead(t, NewInspectProject(fac, root.roots()), input{args: []string{"p-1"}, s: map[string]string{"cluster": "c-test"}})
			require.NoError(t, err)
			data := res.Data.(projectResult)
			assert.Empty(t, data.Degraded)
			require.NotNil(t, data.Usage)
			assert.Equal(t, "100m", data.Usage.CPUUsage)
			assert.Equal(t, []string{"ns-a"}, downstream.listedNamespaces(podMetricsGVR), "pod metrics are listed in the one namespace only")
		})
	}
}

// slowClient is a cluster client whose list of one namespace takes a second
// of the test's clock, and which counts how many such lists run at once.
type slowClient struct {
	*fakeClient
	mu             sync.Mutex
	inFlight, most int
	total          int
}

func (c *slowClient) List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	if ns != "" {
		c.mu.Lock()
		c.inFlight++
		c.total++
		c.most = max(c.most, c.inFlight)
		c.mu.Unlock()
		time.Sleep(time.Second)
		c.mu.Lock()
		c.inFlight--
		c.mu.Unlock()
	}
	return c.fakeClient.List(ctx, gvr, ns, selector)
}

// TestListInProjectStopsWhenTheContextIsCancelledWhileWaitingToSend asserts
// that cancelling the context while the lists of namespaces wait for a free
// request returns context.Canceled, sends only the lists that were allowed to
// start and leaves inFlight empty.
func TestListInProjectStopsWhenTheContextIsCancelledWhileWaitingToSend(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gvr := mustKind(t, "pod").GVR
		downstream := newFakeClient()
		downstream.withListErrNS(gvr, "", kubeForbidden(gvr, ""))
		client := &slowClient{fakeClient: downstream}
		var namespaces []string
		for i := range 12 {
			namespaces = append(namespaces, fmt.Sprintf("ns-%02d", i))
		}
		ctx, cancel := context.WithCancel(t.Context())
		inFlight := engine.NewNamespaceListLimiter()
		done := make(chan error, 1)
		go func() {
			_, err := listInProject(ctx, client, gvr, namespaces, inFlight)
			done <- err
		}()
		time.Sleep(500 * time.Millisecond)
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
		assert.Equal(t, engine.NamespaceListLimit, client.total, "only the lists that were allowed to start are sent")
		assert.Empty(t, inFlight, "inFlight is empty: every list that started has ended")
	})
}

// TestInspectProjectSendsAtMostFiveNamespaceListsAtATime asserts the limit on
// the lists of one namespace: for a project with 12 namespaces, whose lists of
// pods, deployments and pod metrics across all namespaces are refused, at most
// 5 lists of one namespace run at a time, for the three kinds together.
func TestInspectProjectSendsAtMostFiveNamespaceListsAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		nsKind := mustKind(t, "namespace")
		downstream := newFakeClient()
		var items []unstructured.Unstructured
		for i := range 12 {
			items = append(items, nsListItem(fmt.Sprintf("ns-%02d", i)))
		}
		downstream.withList(nsKind.GVR, &unstructured.UnstructuredList{Items: items})
		for _, gvr := range projectWorkloadGVRs(t) {
			downstream.withListErrNS(gvr, "", kubeForbidden(gvr, ""))
		}
		client := &slowClient{fakeClient: downstream}
		sec := newSections(t.Context(), sectionNamespaces, sectionMembers, sectionUsage, sectionMetrics)

		rows, usage, err := (&projectCmd{}).downstreamSections(t.Context(), client, nil, "c-test", "p-1", sec)
		require.NoError(t, err)
		assert.Len(t, rows, 12)
		assert.NotNil(t, usage)
		degraded, _ := sec.Finalize()
		assert.Empty(t, degraded)
		assert.Equal(t, 36, client.total, "one list of each namespace for each of the three kinds")
		assert.Equal(t, 5, client.most, "at most 5 lists of one namespace at a time")
	})
}
