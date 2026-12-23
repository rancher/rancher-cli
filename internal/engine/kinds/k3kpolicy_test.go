package kinds

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func virtualClusterPolicyFixture() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "k3k.io/v1beta1",
		"kind":       "VirtualClusterPolicy",
		"metadata": map[string]any{
			"name":        "p1",
			"annotations": map[string]any{"policy.k3k.io/ui-project-ids": "c-abc:p-1"},
			"labels":      map[string]any{"team": "a"},
		},
		"spec": map[string]any{
			"allowedMode": "virtual",
			"quota":       map[string]any{"hard": map[string]any{"pods": "20"}},
			"sync":        map[string]any{"ingresses": map[string]any{"enabled": true}},
			"replicas":    int64(1),
		},
	}}
}

// TestTheVirtualClusterPolicyPatchCheckWarnsOnlyWhenTheSpecChanges asserts
// that the patch check of the row warns when a changed, an added or a removed
// field makes the spec of the patched object unequal to the spec of the object
// that was read, and gives no warning and no refusal when only the
// metadata changes, when nothing changes, or when a number differs only in its
// Go type.
func TestTheVirtualClusterPolicyPatchCheckWarnsOnlyWhenTheSpecChanges(t *testing.T) {
	t.Parallel()
	k, ok := ByKey("virtualclusterpolicy")
	require.True(t, ok)
	require.NotNil(t, k.ObjectChecks)
	require.NotNil(t, k.ObjectChecks.Patch)
	assert.Equal(t, reflect.ValueOf(virtualClusterPolicyPatchCheck).Pointer(), reflect.ValueOf(k.ObjectChecks.Patch).Pointer())

	tests := []struct {
		name     string
		change   func(obj *unstructured.Unstructured)
		wantWarn bool
	}{
		{"a changed quota", func(o *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedField(o.Object, "30", "spec", "quota", "hard", "pods"))
		}, true},
		{"an added default node selector", func(o *unstructured.Unstructured) {
			require.NoError(t, unstructured.SetNestedStringMap(o.Object, map[string]string{"kubernetes.io/os": "linux"}, "spec", "defaultNodeSelector"))
		}, true},
		{"a removed sync", func(o *unstructured.Unstructured) {
			unstructured.RemoveNestedField(o.Object, "spec", "sync")
		}, true},
		{"a removed spec", func(o *unstructured.Unstructured) {
			unstructured.RemoveNestedField(o.Object, "spec")
		}, true},
		{"a changed annotation", func(o *unstructured.Unstructured) {
			o.SetAnnotations(map[string]string{"policy.k3k.io/ui-project-ids": "c-abc:p-2"})
		}, false},
		{"a changed label", func(o *unstructured.Unstructured) {
			o.SetLabels(map[string]string{"team": "b"})
		}, false},
		{"no change", func(*unstructured.Unstructured) {}, false},
		{"a number of another Go type", func(o *unstructured.Unstructured) {
			o.Object["spec"].(map[string]any)["replicas"] = float64(1)
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			orig := virtualClusterPolicyFixture()
			patched := orig.DeepCopy()
			tt.change(patched)
			got := k.ObjectChecks.Patch(orig, patched)
			assert.Empty(t, got.Refusal)
			if tt.wantWarn {
				assert.Equal(t, []string{virtualClusterPolicyPatchWarning}, got.Warnings)
				return
			}
			assert.Empty(t, got.Warnings)
		})
	}
}
