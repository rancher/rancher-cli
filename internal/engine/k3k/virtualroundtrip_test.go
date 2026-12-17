package k3k

import (
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeleteVirtualClusterDeletesEveryObjectThatCreateVirtualClusterCreates
// asserts that the set of objects create virtual-cluster creates equals the
// set that delete virtual-cluster deletes, found from the annotations of the
// provisioning cluster, and that the delete's preview shows the host cluster
// and namespace.
func TestDeleteVirtualClusterDeletesEveryObjectThatCreateVirtualClusterCreates(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	var created []string
	for _, c := range w.writes() {
		if c.verb == "create" && !c.dryRun && c.resource != "selfusers" {
			created = append(created, c.cluster+" "+c.resource+" "+c.namespace+"/"+c.name)
		}
	}
	before := len(w.writes())

	del, ok := NewDeleteVirtualCluster(vcFactory{w: w}, vcFactory{w: w}).(runtime.MutatingCommand)
	require.True(t, ok)
	in := input{args: []string{"vc1"}, strs: map[string]string{}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}}
	eff, delExec, err := del.Plan(t.Context(), in)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(eff.Warnings, func(s string) bool {
		return strings.Contains(s, "host cluster c-host in namespace vc")
	}), "the preview shows the host cluster and namespace: %v", eff.Warnings)
	_, err = delExec(t.Context())
	require.NoError(t, err)
	var deleted []string
	for _, c := range w.writes()[before:] {
		if c.verb == "delete" && !c.dryRun {
			deleted = append(deleted, c.cluster+" "+c.resource+" "+c.namespace+"/"+c.name)
		}
	}
	slices.Sort(created)
	slices.Sort(deleted)
	assert.Equal(t, created, deleted)
}
