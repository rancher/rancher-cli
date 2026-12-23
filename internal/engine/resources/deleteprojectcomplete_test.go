package resources

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/completion/completiontest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// TestDeleteProjectCompletionOffersTheListThatThePlanAccepts asserts that the
// names that the source of --delete-namespace offers for a project are a list
// that the command accepts, and that the list with one of them left out is
// refused: the source and the command agree on which namespaces are being
// deleted, which are never deleted, and which belong to the project. The
// source cannot call the command; this test ties them.
func TestDeleteProjectCompletionOffersTheListThatThePlanAccepts(t *testing.T) {
	t.Parallel()
	for _, cluster := range []string{"c-abc", "local"} {
		t.Run(cluster, func(t *testing.T) {
			t.Parallel()
			in := func(ns *unstructured.Unstructured, project string) {
				ns.SetAnnotations(map[string]string{"field.cattle.io/projectId": cluster + ":" + project})
			}
			mk := func(name string, opts ...nsOption) unstructured.Unstructured {
				ns := member(name, "1", opts...)
				in(&ns, "p-1")
				return ns
			}
			elsewhere := mk("elsewhere")
			in(&elsewhere, "p-2")
			members := []unstructured.Unstructured{
				mk("apps"), mk("ending", terminatingByTimestamp), mk("stopping", terminatingByPhase),
				mk("default"), mk("local"), mk("fleet-local"), mk("kube-system"), elsewhere,
			}
			items := make([]map[string]any, len(members))
			for i := range members {
				items[i] = members[i].Object
			}
			body, err := json.Marshal(map[string]any{"items": items})
			require.NoError(t, err)
			server := completiontest.NewFixed(t, string(body))
			offered := (&deleteProjectCmd{}).LiveSource().Complete(t.Context(), server.Conn(2), completion.Request{
				Command: "delete project", Flag: "delete-namespace", ClusterID: cluster, Positionals: []string{"p-1"},
			}).Names
			slices.Sort(offered)
			require.GreaterOrEqual(t, len(offered), 3)

			plan := func(names []string) error {
				var log []string
				client := &projClient{log: &log, list: &unstructured.UnstructuredList{Items: members},
					objs: map[string][]*unstructured.Unstructured{cluster + "/p-1": {deleteTestProject("5", "1")}}}
				cmd := NewDeleteProject(mustKind(t, "project"), projFactory{local: client, down: client}, &steveRoots{}).(runtime.MutatingCommand)
				_, _, err := cmd.Plan(t.Context(), input{args: []string{"p-1"}, s: map[string]string{"cluster": cluster},
					l: map[string][]string{FlagDeleteNamespace: names}})
				return err
			}
			require.NoError(t, plan(offered), "the offered names %v", offered)
			err = plan(offered[1:])
			require.Error(t, err)
			assert.Equal(t, clierr.CodeConflict, clierr.From(err).Code)
		})
	}
}
