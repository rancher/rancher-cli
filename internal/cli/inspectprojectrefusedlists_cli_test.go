package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// refusedListsAPIs are the API paths of the kinds inspect project lists for a
// project's namespaces and usage, each with its group, its resource and the
// kind and apiVersion of its list.
var refusedListsAPIs = []struct{ prefix, group, resource, listKind, apiVersion string }{
	{"/api/v1", "", "pods", "PodList", "v1"},
	{"/apis/apps/v1", "apps", "deployments", "DeploymentList", "apps/v1"},
	{"/apis/metrics.k8s.io/v1beta1", "metrics.k8s.io", "pods", "PodMetricsList", "metrics.k8s.io/v1beta1"},
}

// refusedListsItems are the items of each namespace's lists, by API prefix:
// team-a has one pod with its metrics and one deployment, team-b none.
func refusedListsItems(prefix, ns string) []any {
	if ns != "team-a" {
		return []any{}
	}
	switch prefix {
	case "/api/v1":
		return []any{map[string]any{"metadata": map[string]any{"name": "web-1", "namespace": ns},
			"spec":   map[string]any{"containers": []any{map[string]any{"name": "web", "resources": map[string]any{"requests": map[string]any{"cpu": "100m", "memory": "64Mi"}}}}},
			"status": map[string]any{"phase": "Running"}}}
	case "/apis/apps/v1":
		return []any{map[string]any{"metadata": map[string]any{"name": "web", "namespace": ns}}}
	default:
		return []any{map[string]any{"metadata": map[string]any{"name": "web-1", "namespace": ns},
			"containers": []any{map[string]any{"name": "web", "usage": map[string]any{"cpu": "20m", "memory": "30Mi"}}}}}
	}
}

// newRefusedListsHarness is a facade for the project p-1 (web), whose
// namespaces are team-a and team-b: the Kubernetes API refuses the lists of
// namespaces, pods, deployments and pod metrics across all namespaces (403),
// and returns the lists of pods, deployments and pod metrics in each namespace
// of the project, except the paths in refused, which it refuses too.
func newRefusedListsHarness(t *testing.T, refused ...string) *callerHarness {
	t.Helper()
	const downstream = "/k8s/clusters/c-abc"
	return newCallerHarnessWith(t, false, func(o *testrancher.Options) {
		o.NamespaceVisibility = func(b, _ string) ([]testrancher.NamespaceFixture, bool) {
			return []testrancher.NamespaceFixture{
				{Name: "team-a", Project: "p-1"},
				{Name: "team-b", Project: "p-1"},
				{Name: "other", Project: "p-2"},
			}, b == callerBearer
		}
		next := o.Fallthrough
		o.Fallthrough = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rest, ok := strings.CutPrefix(r.URL.Path, downstream)
			if !ok || r.Method != http.MethodGet {
				next.ServeHTTP(w, r)
				return
			}
			forbidden := func(group, resource, scope string) {
				qualified := resource
				if group != "" {
					qualified = resource + "." + group
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "metadata": map[string]any{}, "status": "Failure",
					"message": fmt.Sprintf("%s is forbidden: User %q cannot list resource %q in API group %q %s", qualified, "u-member", resource, group, scope),
					"reason":  "Forbidden", "details": map[string]any{"group": group, "kind": resource}, "code": 403})
			}
			if rest == "/api/v1/namespaces" {
				forbidden("", "namespaces", "at the cluster scope")
				return
			}
			for _, api := range refusedListsAPIs {
				tail, ok := strings.CutPrefix(rest, api.prefix+"/")
				if !ok {
					continue
				}
				if tail == api.resource {
					forbidden(api.group, api.resource, "at the cluster scope")
					return
				}
				parts := strings.Split(tail, "/")
				if len(parts) != 3 || parts[0] != "namespaces" || parts[2] != api.resource {
					continue
				}
				if slices.Contains(refused, rest) {
					forbidden(api.group, api.resource, fmt.Sprintf("in the namespace %q", parts[1]))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": api.listKind, "apiVersion": api.apiVersion,
					"metadata": map[string]any{"resourceVersion": "7"}, "items": refusedListsItems(api.prefix, parts[1])})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
}

// refusedListsInspection is the part of inspect project's envelope these tests read.
type refusedListsInspection struct {
	Namespaces []struct {
		Name      string `json:"name"`
		Workloads struct {
			Pods        int `json:"pods"`
			Deployments int `json:"deployments"`
		} `json:"workloads"`
	} `json:"namespaces"`
	Usage *struct {
		CPURequest string `json:"cpuRequest"`
		CPUUsage   string `json:"cpuUsage"`
	} `json:"usage"`
	Degraded []struct {
		Section string `json:"section"`
		Code    string `json:"code"`
	} `json:"degraded"`
}

func decodeRefusedListsInspection(t *testing.T, stdout string) refusedListsInspection {
	t.Helper()
	i := strings.Index(stdout, "{")
	require.GreaterOrEqual(t, i, 0, stdout)
	var env struct {
		Data refusedListsInspection `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout[i:]), &env), stdout)
	return env.Data
}

// TestInspectProjectListsEachNamespaceWhenTheClusterListsAreRefusedThroughTheFacade
// asserts that when the Kubernetes API refuses the lists of pods, deployments
// and pod metrics across all namespaces, the namespaces section and the usage
// come from the lists of each namespace of the project, and that a refused list
// of one namespace marks the section unavailable with that refusal.
func TestInspectProjectListsEachNamespaceWhenTheClusterListsAreRefusedThroughTheFacade(t *testing.T) {
	h := newRefusedListsHarness(t)
	run := h.run(t, []string{"inspect", "project", "web", "--cluster", "prod", "-o", "json"})
	require.Nil(t, run.err, run.stderr)
	got := decodeRefusedListsInspection(t, run.stdout)
	require.Len(t, got.Namespaces, 2, run.stdout)
	assert.Equal(t, "team-a", got.Namespaces[0].Name)
	assert.Equal(t, 1, got.Namespaces[0].Workloads.Pods)
	assert.Equal(t, 1, got.Namespaces[0].Workloads.Deployments)
	assert.Equal(t, "team-b", got.Namespaces[1].Name)
	assert.Zero(t, got.Namespaces[1].Workloads.Pods)
	require.NotNil(t, got.Usage, run.stdout)
	assert.Equal(t, "100m", got.Usage.CPURequest)
	assert.Equal(t, "20m", got.Usage.CPUUsage)
	for _, d := range got.Degraded {
		assert.NotContains(t, []string{"namespaces", "usage", "metrics"}, d.Section, "%s is read from the lists of each namespace", d.Section)
	}
	gets := map[string]int{}
	for _, q := range run.requests {
		if q.method == http.MethodGet {
			gets[q.path]++
		}
	}
	for _, api := range refusedListsAPIs {
		across := "/k8s/clusters/c-abc" + api.prefix + "/" + api.resource
		assert.Equal(t, 1, gets[across], "%s: one list across all namespaces", across)
		for _, ns := range []string{"team-a", "team-b"} {
			path := "/k8s/clusters/c-abc" + api.prefix + "/namespaces/" + ns + "/" + api.resource
			assert.Equal(t, 1, gets[path], "%s: one list in the namespace", path)
		}
		assert.Zero(t, gets["/k8s/clusters/c-abc"+api.prefix+"/namespaces/other/"+api.resource], "a namespace of another project is not listed")
	}

	h = newRefusedListsHarness(t, "/api/v1/namespaces/team-b/pods")
	run = h.run(t, []string{"inspect", "project", "web", "--cluster", "prod", "-o", "json"})
	require.Nil(t, run.err, run.stderr)
	got = decodeRefusedListsInspection(t, run.stdout)
	assert.Nil(t, got.Namespaces, "unknown pod counts are not shown as zeroes")
	assert.Nil(t, got.Usage)
	sections := map[string]string{}
	for _, d := range got.Degraded {
		sections[d.Section] = d.Code
	}
	assert.Equal(t, "RBAC", sections["namespaces"])
	assert.Equal(t, "RBAC", sections["usage"])
	i := slices.IndexFunc(run.warnings, func(w string) bool { return strings.HasPrefix(w, "namespaces unavailable: ") })
	require.GreaterOrEqual(t, i, 0, "%v", run.warnings)
	assert.Contains(t, run.warnings[i], `cannot list resource "pods" in API group "" in the namespace "team-b"`)
}
