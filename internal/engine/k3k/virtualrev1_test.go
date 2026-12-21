package k3k

import (
	"strings"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// TestCreateVirtualClusterReadsTheProvisioningClusterThroughSteveAfterA403
// asserts that a caller whom the Kubernetes API refuses every read of the
// provisioning cluster (a caller who may create clusters gets the ones that it
// owns through Steve only) still previews the create, and that the apply reads
// the cluster id through Steve and creates the Secret with the manifest URL,
// and the Job that reads it.
func TestCreateVirtualClusterReadsTheProvisioningClusterThroughSteveAfterA403(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.errs["get "+vcKey("local", "clusters", "fleet-default", "vc1")] = forbiddenErr("clusters", "vc1")
	eff, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	assert.Equal(t, safety.OutcomeWillBeCreated, outcomes(eff.Objects)["provisioning-cluster fleet-default/vc1"])
	_, err = exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, testURL, importURL(t, w))
}

// TestARefusedReadOfTheProvisioningClusterIsReadAgainForTheToken asserts that
// a provisioning cluster that neither the Kubernetes API nor Steve lets the
// caller read yet is read again within the time limit, not a stop at the
// first 403.
func TestARefusedReadOfTheProvisioningClusterIsReadAgainForTheToken(t *testing.T) {
	saved := tokenTimeLimit
	tokenTimeLimit = 20 * time.Millisecond
	t.Cleanup(func() { tokenTimeLimit = saved })
	w := newVCWorld()
	w.errs["get "+vcKey("local", "clusters", "fleet-default", "vc1")] = forbiddenErr("clusters", "vc1")
	w.steveErrs["vc1"] = forbiddenErr("clusters", "vc1")
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err, "a provisioning cluster that cannot be read is left to the dry-run of the create")
	_, err = exec(t.Context())
	require.ErrorContains(t, err, "no cluster registration token after")
	require.ErrorContains(t, err, "you cannot get provisioning cluster fleet-default/vc1 yet (HTTP 403)")
	gets := 0
	for _, c := range w.calls {
		if c.verb == "get" && c.cluster == "local" && c.resource == "clusters" && c.name == "vc1" {
			gets++
		}
	}
	assert.Greater(t, gets, 2, "the read is sent again after a 403")
}

// TestAConflictOfTheDryRunCreateSaysToGiveAnotherName asserts that a
// provisioning cluster of the name that the caller cannot read ends the
// preview with CONFLICT and what to do.
func TestAConflictOfTheDryRunCreateSaysToGiveAnotherName(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.errs["get "+vcKey("local", "clusters", "fleet-default", "vc1")] = forbiddenErr("clusters", "vc1")
	w.errs["create "+vcKey("local", "clusters", "fleet-default", "vc1")] = clierr.New(clierr.CodeConflict, "clusters.provisioning.cattle.io \"vc1\" already exists")
	_, _, err := planVC(t, w, vcInput())
	require.ErrorContains(t, err, "give the virtual cluster another name")
	assert.Equal(t, clierr.CodeConflict, clierr.From(err).Code)
}

// TestAnImportObjectFoundWhenTheProvisioningClusterIsNewEndsWithConflict asserts that an
// import Job and ConfigMap that exist when the run creates the provisioning
// cluster end it with CONFLICT before any write: no existing object can have
// the labels of a provisioning cluster that does not exist yet.
func TestAnImportObjectFoundWhenTheProvisioningClusterIsNewEndsWithConflict(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	imp := buildImport("vc1", "vc", defaultShellImage, "", "https://rancher.example.com/v3/import/old-token_c-old.yaml")
	job := imp.job.DeepCopy()
	_ = unstructured.SetNestedSlice(job.Object, []any{map[string]any{"type": "Complete", "status": "True"}}, "status", "conditions")
	w.put("c-host", "jobs", "vc", job)
	w.put("c-host", "configmaps", "vc", imp.configMap.DeepCopy())
	_, exec, err := planVC(t, w, vcInput())
	require.ErrorContains(t, err, "and this run creates provisioning cluster fleet-default/vc1")
	assert.Equal(t, clierr.CodeConflict, clierr.From(err).Code)
	assert.Nil(t, exec)
	assert.Empty(t, w.realWrites())
}

// TestTheManifestURLIsOnlyInTheSecretThatTheApplyCreates asserts, over the
// body of every create that the run sends, that the manifest URL and its token
// are in exactly one, the create of the Secret that is not a dry-run, and that
// the dry-run of the Secret has the placeholder.
func TestTheManifestURLIsOnlyInTheSecretThatTheApplyCreates(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	var with []string
	placeholder := false
	for _, b := range w.bodies {
		if strings.Contains(b.body, "secret-token-abc") {
			with = append(with, b.call.String())
		}
		if b.call.resource == "secrets" && b.call.dryRun {
			placeholder = strings.Contains(b.body, importURLPlaceholder)
		}
	}
	assert.Equal(t, []string{"c-host create secrets vc/import-vc1"}, with)
	assert.True(t, placeholder, "the dry-run of the Secret has the placeholder")
}

// TestAProvisioningClusterCreatedAgainStopsTheImport asserts that the import
// stops with CONFLICT when the provisioning cluster that the apply reads is
// not the one that the preview read: its manifest URL would give the virtual
// cluster to another Rancher cluster.
func TestAProvisioningClusterCreatedAgainStopsTheImport(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	_ = unstructured.SetNestedField(prov.Object, "c-vc", "status", "clusterName")
	_ = unstructured.SetNestedField(prov.Object, "u-abc", "metadata", "annotations", "field.cattle.io/creatorId")
	prov.SetUID("uid-first")
	w.put("local", "clusters", "fleet-default", prov)
	w.states["c-vc"] = "pending"
	w.put("c-host", "clusters", "vc", labeled(build("vc1", "vc", map[string]any{"mode": "shared"}), "c-vc", "uid-first"))
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	again := prov.DeepCopy()
	again.SetUID("uid-second")
	w.put("local", "clusters", "fleet-default", again)
	_, err = exec(t.Context())
	require.ErrorContains(t, err, "was deleted and created again")
	assert.Nil(t, w.get("c-host", "jobs", "vc", "import-vc1"), "no Job is created")
}

// TestWithoutURLReplacesTheTokenAndDropsTheDetails asserts that a refusal
// that quotes the token alone is rewritten without it, and that the error is
// rebuilt from its code and message.
func TestWithoutURLReplacesTheTokenAndDropsTheDetails(t *testing.T) {
	t.Parallel()
	in := clierr.New(clierr.CodeValidation, "invalid value: secret-token-abc").WithDetails(VirtualClusterObjects{})
	out := clierr.From(withoutURL(in, testURL))
	assert.NotContains(t, out.Message, "secret-token-abc")
	assert.Nil(t, out.Details)
	assert.Equal(t, clierr.CodeValidation, out.Code)
}

// TestAFailedJobWithAnotherScriptHashGetsNoLogCommand asserts that the remedy
// of a failed Job is given only for the hash of this CLI's script.
func TestAFailedJobWithAnotherScriptHashGetsNoLogCommand(t *testing.T) {
	t.Parallel()
	target := virtualTarget{name: "vc1", namespace: "vc", host: "c-host", typed: "c-host"}
	job := obj("batch/v1", "Job", "vc", "import-vc1")
	job.SetAnnotations(map[string]string{ImportScriptAnnotation: "another"})
	err := jobFailed(job, target, "BackoffLimitExceeded", "abc")
	require.ErrorContains(t, err, "BackoffLimitExceeded")
	assert.NotContains(t, err.Error(), "kubectl")
}

// TestAConflictAfterAReadThatFoundNothingKeepsTheServersMessage asserts that a
// 409 of the dry-run create after a read that found no provisioning cluster
// (404) says nothing about a cluster that the caller cannot read.
func TestAConflictAfterAReadThatFoundNothingKeepsTheServersMessage(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.errs["create "+vcKey("local", "clusters", "fleet-default", "vc1")] = clierr.New(clierr.CodeConflict, "clusters.provisioning.cattle.io \"vc1\" already exists")
	_, _, err := planVC(t, w, vcInput())
	require.ErrorContains(t, err, "already exists")
	assert.NotContains(t, err.Error(), "that you cannot read")
}

// TestACreatedProvisioningClusterReplacedBeforeTheTokenStopsTheImport asserts
// that the uid of the provisioning cluster that the run creates binds the
// read of its cluster registration token: another object of the name stops the
// import with CONFLICT and no Job.
func TestACreatedProvisioningClusterReplacedBeforeTheTokenStopsTheImport(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.onCreate = func(w *vcWorld, cluster, resource string, o *unstructured.Unstructured) {
		if cluster == "local" && resource == "clusters" {
			other := o.DeepCopy()
			other.SetUID("uid-another")
			w.mu.Lock()
			w.objects[vcKey("local", "clusters", "fleet-default", o.GetName())] = other
			w.mu.Unlock()
		}
	}
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.ErrorContains(t, err, "was deleted and created again")
	assert.Nil(t, w.get("c-host", "jobs", "vc", "import-vc1"))
}
