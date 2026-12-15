package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// refusedListsRequests counts the GET requests of a run by path.
func refusedListsRequests(run callerRun) map[string]int {
	gets := map[string]int{}
	for _, q := range run.requests {
		if q.method == http.MethodGet {
			gets[q.path]++
		}
	}
	return gets
}

// usageRow is one row of the usage envelope.
type usageRow struct {
	CPURequest string `json:"cpuRequest"`
	CPUUsage   string `json:"cpuUsage"`
}

func usageRows(t *testing.T, stdout string) map[string]usageRow {
	t.Helper()
	i := strings.Index(stdout, "{")
	require.GreaterOrEqual(t, i, 0, stdout)
	var env struct {
		Data struct {
			Rows map[string]usageRow `json:"rows"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout[i:]), &env), stdout)
	return env.Data.Rows
}

// TestGetProjectListsEachNamespaceWhenTheClusterListIsRefusedThroughTheFacade
// asserts that when the Kubernetes API refuses the list of pods across all
// namespaces, get --project lists the pods in each namespace of the project
// once and in no other namespace, and that a refused list in one namespace is
// the error of that namespace.
func TestGetProjectListsEachNamespaceWhenTheClusterListIsRefusedThroughTheFacade(t *testing.T) {
	h := newRefusedListsHarness(t)
	run := h.run(t, []string{"get", "pods", "--project", "web", "--cluster", "c-abc", "-o", "json"})
	require.Nil(t, run.err, run.stderr)
	assert.Equal(t, []string{"web-1"}, namespaceNames(t, run.stdout), "the pods of team-a and team-b")
	gets := refusedListsRequests(run)
	const pods = "/k8s/clusters/c-abc/api/v1/"
	assert.Equal(t, 1, gets[pods+"pods"], "one list across all namespaces")
	assert.Equal(t, 1, gets[pods+"namespaces/team-a/pods"])
	assert.Equal(t, 1, gets[pods+"namespaces/team-b/pods"])
	assert.Zero(t, gets[pods+"namespaces/other/pods"], "a namespace of another project is not listed")

	h = newRefusedListsHarness(t, "/api/v1/namespaces/team-b/pods")
	run = h.run(t, []string{"get", "pods", "--project", "web", "--cluster", "c-abc", "-o", "json"})
	require.NotNil(t, run.err, run.stdout)
	assert.Equal(t, "RBAC", run.err.Code)
	assert.Contains(t, run.err.Message, `in the namespace "team-b"`)
}

// TestUsageProjectListsEachNamespaceWhenTheClusterListsAreRefusedThroughTheFacade
// asserts that usage --project reads pods and pod metrics in each namespace of
// the project after the Kubernetes API refuses the lists across all
// namespaces, that usage --by project reads the namespaces the Steve API lists and
// warns that it did, and that usage with neither --namespace nor --project
// stays refused.
func TestUsageProjectListsEachNamespaceWhenTheClusterListsAreRefusedThroughTheFacade(t *testing.T) {
	h := newRefusedListsHarness(t)
	run := h.run(t, []string{"usage", "--project", "web", "--cluster", "c-abc", "-o", "json"})
	require.Nil(t, run.err, run.stderr)
	rows := usageRows(t, run.stdout)
	require.Len(t, rows, 2, run.stdout)
	assert.Equal(t, "100m", rows["team-a"].CPURequest)
	assert.Equal(t, "20m", rows["team-a"].CPUUsage)
	assert.Equal(t, "0", rows["team-b"].CPURequest)
	gets := refusedListsRequests(run)
	for _, api := range refusedListsAPIs {
		if api.resource == "deployments" {
			continue
		}
		assert.Equal(t, 1, gets["/k8s/clusters/c-abc"+api.prefix+"/namespaces/team-a/"+api.resource], api.resource)
		assert.Equal(t, 1, gets["/k8s/clusters/c-abc"+api.prefix+"/namespaces/team-b/"+api.resource], api.resource)
		assert.Zero(t, gets["/k8s/clusters/c-abc"+api.prefix+"/namespaces/other/"+api.resource], api.resource)
	}

	run = h.run(t, []string{"usage", "--by", "project", "--cluster", "c-abc", "-o", "json"})
	require.Nil(t, run.err, run.stderr)
	rows = usageRows(t, run.stdout)
	require.Len(t, rows, 2, run.stdout)
	assert.Equal(t, "100m", rows["p-1"].CPURequest)
	assert.Equal(t, "20m", rows["p-1"].CPUUsage)
	require.Len(t, run.warnings, 1, "%v", run.warnings)
	assert.True(t, strings.HasPrefix(run.warnings[0], "the Kubernetes API refused the list of every namespace (403); showing the namespaces the Steve API lists for you"), run.warnings[0])

	run = h.run(t, []string{"usage", "--cluster", "c-abc", "-o", "json"})
	require.NotNil(t, run.err, run.stdout)
	assert.Equal(t, "RBAC", run.err.Code)
}
