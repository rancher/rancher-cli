package k3k

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// TestThePolicyRowIsThePolicyThatTheCreateCommandsRead asserts that the
// virtual-cluster-policy row has the resource that the create commands read
// with policyGVR, shows the field that the create commands copy as the mode,
// and carries the label of a namespace in the texts that say what the k3k
// controller does with it, in the warning of its patch check too. Its
// capability requirement is the one of the k3k-cluster row, for its own
// resource.
func TestThePolicyRowIsThePolicyThatTheCreateCommandsRead(t *testing.T) {
	t.Parallel()
	row, ok := kinds.ByKey("virtualclusterpolicy")
	require.True(t, ok)
	cluster, ok := kinds.ByKey("k3kcluster")
	require.True(t, ok)

	assert.Equal(t, policyGVR, row.GVR)
	require.NotEmpty(t, row.Columns)
	assert.Equal(t, "MODE", row.Columns[0].Header)
	assert.Equal(t, []string{"spec", policyCopies[0].from}, row.Columns[0].Path)

	assert.Contains(t, row.GetDesc, PolicyLabel)
	assert.Contains(t, row.CreateWarning, PolicyLabel)
	assert.Contains(t, row.DeleteCascadeWarning, PolicyLabel)

	require.NotNil(t, row.ObjectChecks)
	require.NotNil(t, row.ObjectChecks.Patch)
	orig := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"allowedMode": "virtual"}}}
	patched := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"allowedMode": "virtual", "defaultPriorityClass": "x"}}}
	verdict := row.ObjectChecks.Patch(orig, patched)
	require.Len(t, verdict.Warnings, 1)
	assert.Contains(t, verdict.Warnings[0], PolicyLabel)

	want := cluster.Capability
	want.Feature = row.Capability.Feature
	assert.Equal(t, want, row.Capability)
	assert.Equal(t, policyGVR.Resource, row.Capability.Feature)
}
