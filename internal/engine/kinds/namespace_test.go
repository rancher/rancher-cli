package kinds

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// nsObj returns a Namespace with the given name, labels and annotations.
func nsObj(name string, labels, annotations map[string]string) *unstructured.Unstructured {
	ns := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]any{},
	}}
	if name != "" {
		ns.SetName(name)
	}
	if labels != nil {
		ns.SetLabels(labels)
	}
	if annotations != nil {
		ns.SetAnnotations(annotations)
	}
	return ns
}

func fleetWarning(name string) []string {
	return []string{name + namespaceFleetWarningSuffix}
}

// TestIsFleetNamespace asserts the three names, and the label
// fleet.cattle.io/managed with the exact value "true", make a Fleet
// namespace; a similar name, another value or no label does not.
func TestIsFleetNamespace(t *testing.T) {
	t.Parallel()
	managed := func(v string) map[string]string { return map[string]string{"fleet.cattle.io/managed": v} }
	tests := []struct {
		name string
		ns   *unstructured.Unstructured
		want bool
	}{
		{"fleet-local", nsObj("fleet-local", nil, nil), true},
		{"fleet-default", nsObj("fleet-default", nil, nil), true},
		{"cattle-fleet-clusters-system", nsObj("cattle-fleet-clusters-system", nil, nil), true},
		{"a similar name", nsObj("fleet-default-x", nil, nil), false},
		{"label true", nsObj("team-a", managed("true"), nil), true},
		{"label True", nsObj("team-a", managed("True"), nil), false},
		{"label false", nsObj("team-a", managed("false"), nil), false},
		{"no labels", nsObj("team-a", nil, nil), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, IsFleetNamespace(tt.ns))
		})
	}
}

// TestNamespaceRowRunsTheFleetChecks asserts the namespace row runs the
// Fleet checks on a create and on a patch, has no check on a delete, and
// describes its patch with the sentences below.
func TestNamespaceRowRunsTheFleetChecks(t *testing.T) {
	t.Parallel()
	k, ok := ByKey("namespace")
	require.True(t, ok)
	require.NotNil(t, k.ObjectChecks)
	require.NotNil(t, k.ObjectChecks.Create)
	require.NotNil(t, k.ObjectChecks.Patch)
	assert.Equal(t, reflect.ValueOf(namespaceCreateCheck).Pointer(), reflect.ValueOf(k.ObjectChecks.Create).Pointer())
	assert.Equal(t, reflect.ValueOf(namespacePatchCheck).Pointer(), reflect.ValueOf(k.ObjectChecks.Patch).Pointer())
	assert.Nil(t, k.ObjectChecks.Delete)
	assert.Equal(t, strings.Join([]string{
		"The command submits the field.cattle.io/projectId label and annotation as given.",
		"It does not refuse a Fleet namespace, as `rancher project add-namespace` and `rancher project move-namespace` do.",
		"It can move a namespace from one project to another, which `rancher project add-namespace` refuses.",
		"The preview and the result show a warning when the patch changes the field.cattle.io/projectId label or annotation of a Fleet namespace.",
		"The command decides whether the namespace is a Fleet namespace from the namespace as your patch would leave it.",
		"A Fleet namespace is fleet-local, fleet-default, cattle-fleet-clusters-system, or a namespace with the label fleet.cattle.io/managed set to \"true\".",
	}, " "), k.PatchDesc)
}

// TestNamespaceFleetWarningText asserts the text of the warning: the name
// of the namespace, then the fixed text.
func TestNamespaceFleetWarningText(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "fleet-default is a Fleet namespace. This write sets, changes or removes its field.cattle.io/projectId label or annotation. Unlike project add-namespace and project move-namespace, this command does not refuse a Fleet namespace.", "fleet-default"+namespaceFleetWarningSuffix)
}

// TestNamespacePatchCheckWarnsWhenTheProjectFieldsOfAFleetNamespaceChange
// asserts the patch check warns once when the annotation or the label of a
// Fleet namespace is added, changed or removed, and never refuses; it gives
// no warning for the same value, for other labels or annotations, or for a
// namespace that the patched object does not make a Fleet namespace.
func TestNamespacePatchCheckWarnsWhenTheProjectFieldsOfAFleetNamespaceChange(t *testing.T) {
	t.Parallel()
	const key = "field.cattle.io/projectId"
	managed := map[string]string{"fleet.cattle.io/managed": "true"}
	tests := []struct {
		name          string
		orig, patched *unstructured.Unstructured
		want          bool
	}{
		{"annotation added",
			nsObj("fleet-default", nil, nil),
			nsObj("fleet-default", nil, map[string]string{key: "c-abc:p-1"}), true},
		{"annotation changed",
			nsObj("fleet-default", nil, map[string]string{key: "c-abc:p-sys"}),
			nsObj("fleet-default", nil, map[string]string{key: "c-abc:p-1"}), true},
		{"annotation removed",
			nsObj("fleet-default", nil, map[string]string{key: "c-abc:p-sys"}),
			nsObj("fleet-default", nil, map[string]string{}), true},
		{"label added",
			nsObj("fleet-default", nil, nil),
			nsObj("fleet-default", map[string]string{key: "p-1"}, nil), true},
		{"label removed",
			nsObj("fleet-default", map[string]string{key: "p-1"}, nil),
			nsObj("fleet-default", map[string]string{}, nil), true},
		{"annotation added with an empty value",
			nsObj("fleet-default", nil, nil),
			nsObj("fleet-default", nil, map[string]string{key: ""}), true},
		{"annotation emptied",
			nsObj("fleet-default", nil, map[string]string{key: "c-abc:p-sys"}),
			nsObj("fleet-default", nil, map[string]string{key: ""}), true},
		{"label and annotation changed",
			nsObj("fleet-default", map[string]string{key: "p-1"}, map[string]string{key: "c-abc:p-1"}),
			nsObj("fleet-default", map[string]string{key: "p-2"}, map[string]string{key: "c-abc:p-2"}), true},
		{"fleet-local",
			nsObj("fleet-local", nil, nil),
			nsObj("fleet-local", nil, map[string]string{key: "local:p-1"}), true},
		{"cattle-fleet-clusters-system",
			nsObj("cattle-fleet-clusters-system", nil, nil),
			nsObj("cattle-fleet-clusters-system", nil, map[string]string{key: "local:p-1"}), true},
		{"managed label",
			nsObj("team-a", managed, map[string]string{key: "c-abc:p-1"}),
			nsObj("team-a", managed, map[string]string{key: "c-abc:p-2"}), true},
		{"managed label added with a project field changed",
			nsObj("team-a", nil, map[string]string{key: "c-abc:p-1"}),
			nsObj("team-a", managed, map[string]string{key: "c-abc:p-2"}), true},
		{"the same annotation value",
			nsObj("fleet-default", nil, map[string]string{key: "c-abc:p-1"}),
			nsObj("fleet-default", nil, map[string]string{key: "c-abc:p-1"}), false},
		{"the same label value",
			nsObj("fleet-default", map[string]string{key: "p-1"}, nil),
			nsObj("fleet-default", map[string]string{key: "p-1"}, nil), false},
		{"an empty annotation that stays empty",
			nsObj("fleet-default", nil, map[string]string{key: ""}),
			nsObj("fleet-default", nil, map[string]string{key: ""}), false},
		{"other labels and annotations",
			nsObj("fleet-default", map[string]string{"a": "1"}, map[string]string{"b": "1"}),
			nsObj("fleet-default", map[string]string{"a": "2"}, map[string]string{"b": "2", "c": "3"}), false},
		{"no change",
			nsObj("fleet-default", nil, nil),
			nsObj("fleet-default", nil, nil), false},
		{"not a Fleet namespace",
			nsObj("team-a", nil, map[string]string{key: "c-abc:p-1"}),
			nsObj("team-a", nil, map[string]string{key: "c-abc:p-2"}), false},
		{"the label is false",
			nsObj("team-a", map[string]string{"fleet.cattle.io/managed": "false"}, map[string]string{key: "c-abc:p-1"}),
			nsObj("team-a", map[string]string{"fleet.cattle.io/managed": "false"}, map[string]string{key: "c-abc:p-2"}), false},
		{"the label is True",
			nsObj("team-a", map[string]string{"fleet.cattle.io/managed": "True"}, map[string]string{key: "c-abc:p-1"}),
			nsObj("team-a", map[string]string{"fleet.cattle.io/managed": "True"}, map[string]string{key: "c-abc:p-2"}), false},
		{"the managed label removed with the annotation changed",
			nsObj("team-a", managed, map[string]string{key: "c-abc:p-1"}),
			nsObj("team-a", map[string]string{}, map[string]string{key: "c-abc:p-2"}), false},
		{"only the managed label added",
			nsObj("team-a", nil, map[string]string{key: "c-abc:p-1"}),
			nsObj("team-a", managed, map[string]string{key: "c-abc:p-1"}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := namespacePatchCheck(tt.orig, tt.patched)
			assert.Empty(t, got.Refusal)
			if tt.want {
				assert.Equal(t, fleetWarning(tt.patched.GetName()), got.Warnings)
				return
			}
			assert.Empty(t, got.Warnings)
		})
	}
}

// TestNamespaceCreateCheckWarnsForTheProjectFieldsOfAFleetNamespace asserts
// the create check warns once when the manifest of a Fleet namespace sets
// the project label or annotation, with any value. A manifest without a
// name shows its generateName and a star in the warning. It never refuses.
func TestNamespaceCreateCheckWarnsForTheProjectFieldsOfAFleetNamespace(t *testing.T) {
	t.Parallel()
	const key = "field.cattle.io/projectId"
	managed := map[string]string{"fleet.cattle.io/managed": "true"}
	generated := nsObj("", managed, map[string]string{key: "c-abc:p-1"})
	generated.SetGenerateName("nfw-")
	generatedNoField := nsObj("", managed, nil)
	generatedNoField.SetGenerateName("nfw-")
	tests := []struct {
		name string
		obj  *unstructured.Unstructured
		want []string
	}{
		{"a Fleet name with the annotation", nsObj("fleet-default", nil, map[string]string{key: "c-abc:p-1"}), fleetWarning("fleet-default")},
		{"the managed label with the label key", nsObj("nfw-managed", map[string]string{"fleet.cattle.io/managed": "true", key: "p-1"}, nil), fleetWarning("nfw-managed")},
		{"an empty annotation value", nsObj("fleet-local", nil, map[string]string{key: ""}), fleetWarning("fleet-local")},
		{"a generateName", generated, fleetWarning("nfw-*")},
		{"a Fleet name with no project field", nsObj("fleet-default", nil, nil), nil},
		{"a generateName with no project field", generatedNoField, nil},
		{"the managed label with other labels and annotations", nsObj("nfw-managed", map[string]string{"fleet.cattle.io/managed": "true", "a": "1"}, map[string]string{"b": "1"}), nil},
		{"not a Fleet namespace", nsObj("team-a", nil, map[string]string{key: "c-abc:p-1"}), nil},
		{"the label is True", nsObj("team-a", map[string]string{"fleet.cattle.io/managed": "True"}, map[string]string{key: "c-abc:p-1"}), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := namespaceCreateCheck(tt.obj)
			assert.Empty(t, got.Refusal)
			assert.Equal(t, tt.want, got.Warnings)
		})
	}
}
