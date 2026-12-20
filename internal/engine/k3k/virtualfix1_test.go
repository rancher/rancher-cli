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

// withoutHostProvisioningCluster removes the provisioning cluster of the host
// cluster c-host from every list of the provisioning clusters.
func withoutHostProvisioningCluster(w *vcWorld) {
	delete(w.objects, vcKey("local", "clusters", "fleet-default", "prod"))
}

// TestCreateVirtualClusterStopsWhenTheListOfSteveHasNoProvisioningClusterOfTheHost
// asserts that create stops before any write, dry-runs included, when the
// Kubernetes API refuses the list of the provisioning clusters and the list of
// Steve has no provisioning cluster of the host; the error has the code of the
// Kubernetes API's refusal. Steve lists only the ones that the caller can get:
// the check cannot tell whether the host is a virtual cluster. With the list
// of the Kubernetes API the same host passes.
func TestCreateVirtualClusterStopsWhenTheListOfSteveHasNoProvisioningClusterOfTheHost(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	withoutHostProvisioningCluster(w)
	w.errs["list "+vcKey("local", "clusters", "fleet-default", "")] = forbiddenErr("clusters", "")
	_, _, err := planVC(t, w, vcInput())
	require.ErrorContains(t, err, "cannot check whether cluster c-host is a virtual cluster: the Kubernetes API refused the list of the provisioning clusters in fleet-default")
	require.ErrorContains(t, err, "the list that the Steve API returns has no provisioning cluster for it that you can get")
	require.ErrorContains(t, err, "nothing was written")
	assert.Equal(t, clierr.CodeRBAC, clierr.From(err).Code)
	assert.Empty(t, w.writes(), "no create, update or delete, dry-runs included")

	listed := newVCWorld()
	withoutHostProvisioningCluster(listed)
	_, _, err = planVC(t, listed, vcInput())
	require.NoError(t, err, "a host that the list of the Kubernetes API does not have is not a virtual cluster")
}

// TestDeleteVirtualClusterStopsWhenTheListOfSteveHasNoProvisioningClusterOfTheHost
// asserts that delete stops before any delete, dry-runs included, when the
// Kubernetes API refuses the list of the provisioning clusters and the list of
// Steve has no provisioning cluster of the host; the error has the code of the
// Kubernetes API's refusal. Steve lists only the ones that the caller can get:
// the check cannot tell whether the host is a virtual cluster. With the list
// of the Kubernetes API the same host passes.
func TestDeleteVirtualClusterStopsWhenTheListOfSteveHasNoProvisioningClusterOfTheHost(t *testing.T) {
	t.Parallel()
	plan := func(w *vcWorld) error {
		cmd, ok := NewDeleteVirtualCluster(vcFactory{w: w}, vcFactory{w: w}).(runtime.MutatingCommand)
		require.True(t, ok)
		_, _, err := cmd.Plan(t.Context(), input{args: []string{"vc1"}, strs: map[string]string{}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}})
		return err
	}
	vc1 := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")

	w := newVCWorld()
	withoutHostProvisioningCluster(w)
	w.put("local", "clusters", "fleet-default", vc1.DeepCopy())
	w.errs["list "+vcKey("local", "clusters", "fleet-default", "")] = forbiddenErr("clusters", "")
	err := plan(w)
	require.ErrorContains(t, err, "cannot check whether cluster c-host is a virtual cluster: the Kubernetes API refused the list of the provisioning clusters in fleet-default")
	require.ErrorContains(t, err, "the list that the Steve API returns has no provisioning cluster for it that you can get")
	require.ErrorContains(t, err, "nothing was deleted")
	assert.Equal(t, clierr.CodeRBAC, clierr.From(err).Code)
	assert.Empty(t, w.writes(), "no delete, dry-runs included")

	listed := newVCWorld()
	withoutHostProvisioningCluster(listed)
	listed.put("local", "clusters", "fleet-default", vc1.DeepCopy())
	require.NoError(t, plan(listed), "a host that the list of the Kubernetes API does not have is not a virtual cluster")
}

// TestCreateVirtualClusterStopsWhenTheDisplayNameOfTheHostCannotBeRead
// asserts that create stops before any write, dry-runs included, with the
// error of the read of the host's management cluster, for a 503 and for a 403:
// the display name is written into ui.rancher/parent-cluster-display, which
// the Rancher UI shows as the parent cluster of the virtual cluster, and the
// command never writes the id of the host in its place.
func TestCreateVirtualClusterStopsWhenTheDisplayNameOfTheHostCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"a server error", clierr.New(clierr.CodeGeneric, "the server responded 503 Service Unavailable").WithRetryable(true), clierr.CodeGeneric},
		{"a refusal", forbiddenErr("clusters", "c-host"), clierr.CodeRBAC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			w.stateErrs["c-host"] = tc.err
			_, _, err := planVC(t, w, vcInput())
			require.Error(t, err)
			assert.Equal(t, tc.code, clierr.From(err).Code)
			assert.Empty(t, w.writes(), "no create, update or delete, dry-runs included")
			assert.Empty(t, w.bodies, "no request carries the annotation")
		})
	}

	w := newVCWorld()
	eff, _, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	assert.NotEmpty(t, eff.Objects)
	var provisioning *unstructured.Unstructured
	for _, b := range w.bodies {
		if b.call.resource == "clusters" && b.call.namespace == "fleet-default" && b.call.dryRun {
			provisioning = &unstructured.Unstructured{Object: map[string]any{}}
			require.NoError(t, provisioning.UnmarshalJSON([]byte(b.body)))
		}
	}
	require.NotNil(t, provisioning, "the preview dry-runs the provisioning cluster")
	assert.Equal(t, "prod", provisioning.GetAnnotations()["ui.rancher/parent-cluster-display"])
}

// TestDeleteVirtualClusterPreviewListsTheProvisioningClusterFirst asserts
// that the objects of the preview are the objects of the result, in the same
// order: the provisioning cluster first with "will be deleted", then the four
// host objects.
func TestDeleteVirtualClusterPreviewListsTheProvisioningClusterFirst(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	eff, exec, err := planVirtual(t, w.factory, virtualInput())
	require.NoError(t, err)
	require.NotEmpty(t, eff.Objects)
	assert.Equal(t, safety.Object{Kind: "provisioning-cluster", Name: "fleet-default/vc1", Outcome: safety.OutcomeWillBeDeleted}, eff.Objects[0])
	res, err := exec(t.Context())
	require.NoError(t, err)
	var previewed, resulted []string
	for _, o := range eff.Objects {
		previewed = append(previewed, o.Kind+" "+o.Name)
	}
	for _, o := range resultObjects(t, res) {
		resulted = append(resulted, o.Kind+" "+o.Name)
	}
	assert.Equal(t, resulted, previewed, "the preview has a row for each object of the result")
}
