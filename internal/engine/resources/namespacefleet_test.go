package resources

import (
	"context"
	"errors"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const fleetNamespaceWarningSuffix = " is a Fleet namespace. This write sets, changes or removes its field.cattle.io/projectId label or annotation. Unlike project add-namespace and project move-namespace, this command does not refuse a Fleet namespace."

const fleetDefaultJSON = `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"fleet-default","resourceVersion":"7","annotations":{"field.cattle.io/projectId":"c-abc:p-sys"}}}`

// dryRunRefusingClient refuses the dry-run update, as a server that rejects
// the patched object does.
type dryRunRefusingClient struct {
	*patchClient
}

func (c dryRunRefusingClient) Update(ctx context.Context, gvr schema.GroupVersionResource, ns string, obj *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	if _, err := c.patchClient.Update(ctx, gvr, ns, obj, dryRun); err != nil {
		return nil, err
	}
	return nil, clierr.New(clierr.CodeValidation, "the server refused the object")
}

func planNamespacePatch(t *testing.T, client *patchClient, name, patchType, patch string) (warnings []string, err error) {
	t.Helper()
	fac := &recFactory{client: client, resolve: map[string]string{"prod": "c-abc"}}
	s := map[string]string{"cluster": "prod", "patch": patch}
	if patchType != "" {
		s["type"] = patchType
	}
	eff, _, err := planPatch(t, NewPatch(mustKind(t, "namespace"), fac, nil), input{args: []string{name}, s: s})
	return eff.Warnings, err
}

// TestPatchNamespaceWarnsWhenTheProjectFieldsOfAFleetNamespaceChange asserts
// a patch of a Fleet namespace warns exactly once when it changes or removes
// the project annotation, and not when it sets the value the annotation has
// or changes another label.
func TestPatchNamespaceWarnsWhenTheProjectFieldsOfAFleetNamespaceChange(t *testing.T) {
	t.Parallel()
	want := []string{"fleet-default" + fleetNamespaceWarningSuffix}
	tests := []struct {
		name      string
		patchType string
		patch     string
		want      []string
	}{
		{"a merge patch that changes the annotation", "merge", `{"metadata":{"annotations":{"field.cattle.io/projectId":"c-abc:p-1"}}}`, want},
		{"a merge patch that sets the value it has", "merge", `{"metadata":{"annotations":{"field.cattle.io/projectId":"c-abc:p-sys"}}}`, nil},
		{"a merge patch that changes another label", "merge", `{"metadata":{"labels":{"nfw-check":"x"}}}`, nil},
		{"a merge patch that removes the annotation", "merge", `{"metadata":{"annotations":{"field.cattle.io/projectId":null}}}`, want},
		{"a merge patch that adds the label", "merge", `{"metadata":{"labels":{"field.cattle.io/projectId":"p-1"}}}`, want},
		{"a JSON patch that removes the annotation", "", `[{"op":"remove","path":"/metadata/annotations/field.cattle.io~1projectId"}]`, want},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := &patchClient{obj: objFromJSON(t, fleetDefaultJSON)}
			got, err := planNamespacePatch(t, client, "fleet-default", tt.patchType, tt.patch)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			require.Len(t, client.updates, 1, "one dry-run update")
			assert.True(t, client.updates[0].dryRun)
		})
	}
}

// TestPatchNamespaceWarnsOnceWhenThePatchAddsTheManagedLabelAndChangesTheAnnotation
// asserts a patch that makes a namespace without a Fleet name a Fleet
// namespace with the managed label, and changes the annotation in the same
// write, warns once: the patched namespace decides.
func TestPatchNamespaceWarnsOnceWhenThePatchAddsTheManagedLabelAndChangesTheAnnotation(t *testing.T) {
	t.Parallel()
	client := &patchClient{obj: objFromJSON(t, `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"team-a","resourceVersion":"7","annotations":{"field.cattle.io/projectId":"c-abc:p-1"}}}`)}
	got, err := planNamespacePatch(t, client, "team-a", "merge", `{"metadata":{"labels":{"fleet.cattle.io/managed":"true"},"annotations":{"field.cattle.io/projectId":"c-abc:p-2"}}}`)
	require.NoError(t, err)
	assert.Equal(t, []string{"team-a" + fleetNamespaceWarningSuffix}, got)
}

// TestPatchNamespaceThatRemovesTheManagedLabelCarriesNoWarning asserts a
// patch that removes the managed label from a namespace without a Fleet name
// and changes the annotation gives no warning, because the patched namespace
// is not a Fleet namespace. It asserts one dry-run update that submits the
// namespace without the label and with the new annotation.
func TestPatchNamespaceThatRemovesTheManagedLabelCarriesNoWarning(t *testing.T) {
	t.Parallel()
	client := &patchClient{obj: objFromJSON(t, `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"team-a","resourceVersion":"7","labels":{"fleet.cattle.io/managed":"true"},"annotations":{"field.cattle.io/projectId":"c-abc:p-1"}}}`)}
	got, err := planNamespacePatch(t, client, "team-a", "merge", `{"metadata":{"labels":{"fleet.cattle.io/managed":null},"annotations":{"field.cattle.io/projectId":"c-abc:p-2"}}}`)
	require.NoError(t, err)
	assert.Empty(t, got)
	require.Len(t, client.updates, 1, "one dry-run update")
	assert.True(t, client.updates[0].dryRun)
	submitted := client.updates[0].obj
	assert.NotContains(t, submitted.GetLabels(), "fleet.cattle.io/managed")
	assert.Equal(t, "c-abc:p-2", submitted.GetAnnotations()["field.cattle.io/projectId"])
}

// TestPatchNamespaceRefusedByTheServerCarriesNoWarning asserts a patch of a
// Fleet namespace whose dry-run the server refuses returns the server's
// error without the warning.
func TestPatchNamespaceRefusedByTheServerCarriesNoWarning(t *testing.T) {
	t.Parallel()
	inner := &patchClient{obj: objFromJSON(t, fleetDefaultJSON)}
	fac := &recFactory{client: dryRunRefusingClient{inner}, resolve: map[string]string{"prod": "c-abc"}}
	_, exec, err := planPatch(t, NewPatch(mustKind(t, "namespace"), fac, nil), input{args: []string{"fleet-default"}, s: map[string]string{
		"cluster": "prod", "type": "merge", "patch": `{"metadata":{"annotations":{"field.cattle.io/projectId":"c-abc:p-1"}}}`,
	}})
	require.Error(t, err)
	assert.Nil(t, exec)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, "the server refused the object", ce.Message)
	assert.Empty(t, ce.Warnings())
}

// TestGeneratedPatchDescIsTheRowsPatchDesc asserts the generated patch of
// the namespace row describes itself with the row's PatchDesc and the patch
// of a row without one has no description.
func TestGeneratedPatchDescIsTheRowsPatchDesc(t *testing.T) {
	t.Parallel()
	ns := mustKind(t, "namespace")
	require.NotEmpty(t, ns.PatchDesc)
	assert.Equal(t, ns.PatchDesc, NewPatch(ns, nil, nil).Describe().Desc)
	assert.Empty(t, NewPatch(mustKind(t, "deployment"), nil, nil).Describe().Desc)
}

func fleetNamespaceManifest(extra string) []byte {
	return []byte("apiVersion: v1\nkind: Namespace\nmetadata:\n" + extra)
}

// TestCreateNamespaceManifestWarnsForAFleetNamespace asserts create
// resource of a Namespace manifest warns once when a Fleet namespace sets a
// project field, shows a generateName and a star for a manifest without a
// name, and does not warn when the manifest sets no project field. A dry-run
// that the server refuses, as for a namespace that exists, returns the error
// without the warning.
func TestCreateNamespaceManifestWarnsForAFleetNamespace(t *testing.T) {
	t.Parallel()
	in := input{s: map[string]string{"filename": "m.yaml", "cluster": "prod"}}
	plan := func(t *testing.T, client *createClient, manifest []byte) ([]string, error) {
		t.Helper()
		fac := &recFactory{client: client, resolve: map[string]string{"prod": "c-abc"}}
		eff, _, err := planCreate(t, NewCreate(fac, mapFileSource{"m.yaml": manifest}), in)
		return eff.Warnings, err
	}
	tests := []struct {
		name     string
		manifest []byte
		want     []string
	}{
		{"a Fleet namespace with the annotation", fleetNamespaceManifest("  name: nfw-managed\n  labels:\n    fleet.cattle.io/managed: \"true\"\n  annotations:\n    field.cattle.io/projectId: c-abc:p-nfw\n"), []string{"nfw-managed" + fleetNamespaceWarningSuffix}},
		{"a Fleet name with the label", fleetNamespaceManifest("  name: fleet-default\n  labels:\n    field.cattle.io/projectId: p-nfw\n"), []string{"fleet-default" + fleetNamespaceWarningSuffix}},
		{"a generateName", fleetNamespaceManifest("  generateName: nfw-\n  labels:\n    fleet.cattle.io/managed: \"true\"\n  annotations:\n    field.cattle.io/projectId: c-abc:p-nfw\n"), []string{"nfw-*" + fleetNamespaceWarningSuffix}},
		{"a Fleet namespace with no project field", fleetNamespaceManifest("  name: nfw-plain\n  labels:\n    fleet.cattle.io/managed: \"true\"\n"), nil},
		{"a namespace that is not a Fleet namespace", fleetNamespaceManifest("  name: team-a\n  annotations:\n    field.cattle.io/projectId: c-abc:p-nfw\n"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := plan(t, &createClient{}, tt.manifest)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("a namespace that exists", func(t *testing.T) {
		t.Parallel()
		client := &createClient{createErr: clierr.New(clierr.CodeConflict, "namespaces \"fleet-default\" already exists")}
		_, err := plan(t, client, fleetNamespaceManifest("  name: fleet-default\n  annotations:\n    field.cattle.io/projectId: c-abc:p-nfw\n"))
		require.Error(t, err)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "got %v", err)
		assert.Equal(t, clierr.CodeConflict, ce.Code)
		assert.Empty(t, ce.Warnings())
	})

	t.Run("a manifest that is not a Namespace", func(t *testing.T) {
		t.Parallel()
		k := mustKind(t, "deployment")
		require.Nil(t, k.ObjectChecks)
		got, err := plan(t, &createClient{}, []byte(deploymentManifest))
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}
