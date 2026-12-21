package k3k

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// existingVirtualCluster puts in w a provisioning cluster of vc1 that the
// caller created, with the Rancher cluster id c-vc and the uid uid-vc1, and its
// k3k Cluster with the labels of that provisioning cluster.
func existingVirtualCluster(w *vcWorld) {
	prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	_ = unstructured.SetNestedField(prov.Object, "c-vc", "status", "clusterName")
	_ = unstructured.SetNestedField(prov.Object, "u-abc", "metadata", "annotations", "field.cattle.io/creatorId")
	prov.SetUID("uid-vc1")
	w.put("local", "clusters", "fleet-default", prov)
	w.states["c-vc"] = "pending"
	w.put("c-host", "clusters", "vc", labeled(build("vc1", "vc", map[string]any{"mode": "shared"}), "c-vc", "uid-vc1"))
}

// TestRunningTheCommandAgainRefusesASecretThatThisCLIDidNotWrite asserts that
// a Secret of the import name without the script annotation stops the preview
// with CONFLICT and nothing is deleted.
func TestRunningTheCommandAgainRefusesASecretThatThisCLIDidNotWrite(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	existingVirtualCluster(w)
	w.put("c-host", "secrets", "vc", labeled(obj("v1", "Secret", "vc", "import-vc1"), "c-vc", "uid-vc1"))
	_, _, err := planVC(t, w, vcInput())
	require.ErrorContains(t, err, "this CLI did not write it")
	assert.Equal(t, clierr.CodeConflict, clierr.From(err).Code)
	for _, c := range w.writes() {
		assert.NotEqual(t, "delete", c.verb, c.String())
	}
}

// TestTheImportSecretFollowsItsJob asserts that running the command again
// keeps the import Secret with a Job that it keeps, and replaces it, with the
// URL read now, with a Job that it replaces.
func TestTheImportSecretFollowsItsJob(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		w := newVCWorld()
		existingVirtualCluster(w)
		imp := buildImport("vc1", "vc", defaultShellImage, "", "https://rancher.example.com/v3/import/old-token_c-vc.yaml")
		w.put("c-host", "configmaps", "vc", labeled(imp.configMap.DeepCopy(), "c-vc", "uid-vc1"))
		w.put("c-host", "secrets", "vc", labeled(imp.secret.DeepCopy(), "c-vc", "uid-vc1"))
		job := labeled(imp.job.DeepCopy(), "c-vc", "uid-vc1")
		if failed {
			_ = unstructured.SetNestedSlice(job.Object, []any{map[string]any{"type": "Failed", "status": "True"}}, "status", "conditions")
		}
		w.put("c-host", "jobs", "vc", job)
		eff, exec, err := planVC(t, w, vcInput())
		require.NoError(t, err)
		want := safety.OutcomeExists
		if failed {
			want = safety.OutcomeWillBeReplaced
		}
		assert.Equal(t, want, outcomes(eff.Objects)["secret vc/import-vc1"], "failed %v", failed)
		_, err = exec(t.Context())
		require.NoError(t, err)
		if failed {
			assert.Equal(t, testURL, importURL(t, w), "the replaced Secret has the URL read now")
		}
	}
}

// TestDeleteVirtualClusterDeletesTheImportSecretAndNoOther asserts that delete
// virtual-cluster deletes the import Secret that has the labels of the
// provisioning cluster, and leaves a Secret of the name without them, as "not
// deleted", whether or not it has the script annotation.
func TestDeleteVirtualClusterDeletesTheImportSecretAndNoOther(t *testing.T) {
	t.Parallel()
	for _, ours := range []bool{true, false} {
		w := newVCWorld()
		existingVirtualCluster(w)
		secret := obj("v1", "Secret", "vc", "import-vc1")
		secret.SetAnnotations(map[string]string{ImportScriptAnnotation: "abc"})
		if ours {
			labeled(secret, "c-vc", "uid-vc1")
		}
		w.put("c-host", "secrets", "vc", secret)
		cmd, ok := NewDeleteVirtualCluster(vcFactory{w: w}, vcFactory{w: w}).(runtime.MutatingCommand)
		require.True(t, ok)
		in := input{args: []string{"vc1"}, strs: map[string]string{}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}}
		eff, exec, err := cmd.Plan(t.Context(), in)
		require.NoError(t, err)
		want := safety.OutcomeWillBeDeleted
		if !ours {
			want = safety.OutcomeNotDeleted
		}
		assert.Equal(t, want, outcomes(eff.Objects)["secret vc/import-vc1"], "ours %v", ours)
		_, err = exec(t.Context())
		require.NoError(t, err)
		assert.Equal(t, ours, w.get("c-host", "secrets", "vc", "import-vc1") == nil, "ours %v", ours)
	}
}

// TestCreateVirtualClusterWhoseJobCreateResultIsUnknownListsItAsUnknown asserts
// that a Job create whose response was lost, after the import Secret was
// created, ends with an error whose outcome is unknown, the Secret listed as
// created and the Job as unknown.
func TestCreateVirtualClusterWhoseJobCreateResultIsUnknownListsItAsUnknown(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	lost := clierr.New(clierr.CodeGeneric, "the connection was reset")
	lost.OutcomeUnknown = true
	w.errs["create! "+vcKey("c-host", "jobs", "vc", "import-vc1")] = lost
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.Error(t, err)
	ce := clierr.From(err)
	assert.True(t, ce.OutcomeUnknown)
	details, ok := ce.Details.(VirtualClusterObjects)
	require.True(t, ok, "the details list the objects: %T", ce.Details)
	assert.Equal(t, safety.OutcomeCreated, outcomes(details.Objects)["secret vc/import-vc1"])
	assert.Equal(t, safety.OutcomeUnknown, outcomes(details.Objects)["job vc/import-vc1"])
}
