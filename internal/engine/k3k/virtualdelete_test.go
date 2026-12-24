package k3k

import (
	"errors"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func planVirtual(t *testing.T, clients engine.ClusterClientFactory, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	return planVirtualWith(t, clients, newDelRoots("c-host"), in)
}

func planVirtualWith(t *testing.T, clients engine.ClusterClientFactory, roots engine.RootClientFactory, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	cmd, ok := NewDeleteVirtualCluster(clients, roots).(runtime.MutatingCommand)
	require.True(t, ok, "delete virtual-cluster is a mutating command")
	return cmd.Plan(t.Context(), in)
}

// virtualObjects is the list of objects of a result or of the details of an
// error: the provisioning cluster, then the Job, the ConfigMap, the Secret and
// the k3k Cluster, each with its outcome.
func virtualObjects(provisioningOutcome, job, configMap, k3kCluster string) []safety.Object {
	return []safety.Object{
		{Kind: "provisioning-cluster", Name: "fleet-default/vc1", Outcome: provisioningOutcome},
		{Kind: "job", Name: "vcns/import-vc1", Outcome: job},
		{Kind: "configmap", Name: "vcns/import-vc1", Outcome: configMap},
		{Kind: "secret", Name: "vcns/import-vc1", Outcome: safety.OutcomeAlreadyGone},
		{Kind: "k3k-cluster", Name: "vcns/vc1", Outcome: k3kCluster},
	}
}

func failureOf(t *testing.T, err error) (*clierr.Error, VirtualClusterDeleteFailure) {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "the error is a clierr error: %v", err)
	details, ok := ce.Details.(VirtualClusterDeleteFailure)
	require.True(t, ok, "the details list the objects: %T", ce.Details)
	return ce, details
}

func resultObjects(t *testing.T, res runtime.Result) []safety.Object {
	t.Helper()
	data, ok := res.Data.(map[string]any)
	require.True(t, ok)
	objs, ok := data["objects"].([]safety.Object)
	require.True(t, ok)
	return objs
}

// TestDeleteVirtualClusterDeletesTheProvisioningClusterThenEveryHostObject
// asserts that the preview dry-runs the delete of each object with the
// resourceVersion of its read, and that the command then deletes the
// provisioning cluster, the Job, the ConfigMap and the k3k Cluster in that
// order, each with the same resourceVersion.
func TestDeleteVirtualClusterDeletesTheProvisioningClusterThenEveryHostObject(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	eff, exec, err := planVirtual(t, w.factory, virtualInput())
	require.NoError(t, err)

	assert.Equal(t, safety.ActionDelete, eff.Action)
	assert.Equal(t, "clusters/vc1", eff.Target)
	assert.Equal(t, "provisioning-cluster", eff.DisplayKind)
	assert.Equal(t, "vc1", eff.DisplayName)
	assert.Equal(t, engine.LocalCluster, eff.Cluster)
	assert.Equal(t, "7", eff.ResourceVersion)
	assert.Equal(t, safety.PreviewServerDryRun, eff.PreviewSource)
	assert.True(t, eff.ConflictDetection)
	assert.True(t, eff.Destructive)
	assert.Equal(t, []safety.Object{
		{Kind: "provisioning-cluster", Name: "fleet-default/vc1", Outcome: safety.OutcomeWillBeDeleted},
		{Kind: "job", Name: "vcns/import-vc1", Outcome: safety.OutcomeWillBeDeleted},
		{Kind: "configmap", Name: "vcns/import-vc1", Outcome: safety.OutcomeWillBeDeleted},
		{Kind: "secret", Name: "vcns/import-vc1", Outcome: safety.OutcomeAlreadyGone},
		{Kind: "k3k-cluster", Name: "vcns/vc1", Outcome: safety.OutcomeWillBeDeleted},
	}, eff.Objects)
	assert.Equal(t, []string{
		"the Job, ConfigMap, Secret and k3k Cluster are on host cluster c-host in namespace vcns (annotations ui.rancher/parent-cluster and ui.rancher/k3k-namespace of provisioning cluster fleet-default/vc1); the namespace stays",
		provisioning.CascadeWarning,
	}, eff.Warnings)
	assert.Equal(t, []request{
		{op: "dry-run", cluster: "c-host", resource: "jobs", ns: "vcns", name: "import-vc1", rv: "11"},
		{op: "dry-run", cluster: "c-host", resource: "configmaps", ns: "vcns", name: "import-vc1", rv: "12"},
		{op: "dry-run", cluster: "c-host", resource: "clusters", ns: "vcns", name: "vc1", rv: "13"},
		{op: "dry-run", cluster: engine.LocalCluster, resource: "clusters", ns: "fleet-default", name: "vc1", rv: "7"},
	}, w.log.withOp("dry-run"))
	assert.Empty(t, w.log.withOp("delete"), "the preview deletes nothing")

	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []request{
		{op: "delete", cluster: engine.LocalCluster, resource: "clusters", ns: "fleet-default", name: "vc1", rv: "7"},
		{op: "delete", cluster: "c-host", resource: "jobs", ns: "vcns", name: "import-vc1", rv: "11"},
		{op: "delete", cluster: "c-host", resource: "configmaps", ns: "vcns", name: "import-vc1", rv: "12"},
		{op: "delete", cluster: "c-host", resource: "clusters", ns: "vcns", name: "vc1", rv: "13"},
	}, w.log.withOp("delete"))
	assert.Equal(t, "VirtualClusterDelete", res.Kind)
	assert.Contains(t, res.Text, "virtual-cluster/vc1 deleted")
	assert.Equal(t, virtualObjects(safety.OutcomeDeleted, safety.OutcomeDeleted, safety.OutcomeDeleted, safety.OutcomeDeleted), resultObjects(t, res))
	data, _ := res.Data.(map[string]any)
	assert.Equal(t, "vc1", data["deleted"])
	assert.Equal(t, true, data["waited"])
	assert.Empty(t, res.Warnings)
}

// TestDeleteVirtualClusterReadsTheHostAndNamespaceFromTheAnnotations asserts
// that the host cluster and the namespace of the objects are the values of the
// annotations of the provisioning cluster: objects of the same names on another
// cluster, and in a namespace that has the name of the virtual cluster, are
// neither read nor deleted.
func TestDeleteVirtualClusterReadsTheHostAndNamespaceFromTheAnnotations(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	other := newDelClient("c-other", w.log)
	w.factory.clients["c-other"] = other
	for _, o := range []struct {
		cluster *delClient
		ns      string
	}{{other, "vcns"}, {other, "vc1"}, {w.host, "vc1"}} {
		o.cluster.put("jobs", object("batch/v1", "Job", o.ns, "import-vc1", "91", nil))
		o.cluster.put("configmaps", object("v1", "ConfigMap", o.ns, "import-vc1", "92", nil))
		o.cluster.put("clusters", object("k3k.io/v1beta1", "Cluster", o.ns, "vc1", "93", nil))
	}

	_, exec, err := planVirtual(t, w.factory, virtualInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)

	assert.Empty(t, w.log.onCluster("c-other"), "no request goes to a cluster that the annotations do not name")
	for _, r := range w.log.onCluster("c-host") {
		assert.Equal(t, "vcns", r.ns, "every request on the host cluster is in the namespace of the annotation: %+v", r)
	}
	assert.Len(t, w.log.withOp("delete"), 4)
}

// TestDeleteVirtualClusterGoesOnAfterAnObjectThatIsAlreadyGone asserts that an
// object that is gone at the preview gets no dry-run, that an object that is
// gone when its delete is sent (NOT_FOUND) is already gone, and that the
// command still deletes the objects after each of them.
func TestDeleteVirtualClusterGoesOnAfterAnObjectThatIsAlreadyGone(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	delete(w.host.objects, key("jobs", "vcns", "import-vc1"))
	w.host.deleteErrs[key("configmaps", "vcns", "import-vc1")] = notFound("configmaps", "import-vc1")

	eff, exec, err := planVirtual(t, w.factory, virtualInput())
	require.NoError(t, err)
	assert.Equal(t, []safety.Object{
		{Kind: "provisioning-cluster", Name: "fleet-default/vc1", Outcome: safety.OutcomeWillBeDeleted},
		{Kind: "job", Name: "vcns/import-vc1", Outcome: safety.OutcomeAlreadyGone},
		{Kind: "configmap", Name: "vcns/import-vc1", Outcome: safety.OutcomeWillBeDeleted},
		{Kind: "secret", Name: "vcns/import-vc1", Outcome: safety.OutcomeAlreadyGone},
		{Kind: "k3k-cluster", Name: "vcns/vc1", Outcome: safety.OutcomeWillBeDeleted},
	}, eff.Objects)
	for _, r := range w.log.withOp("dry-run") {
		assert.NotEqual(t, "jobs", r.resource, "an object that is gone gets no dry-run")
	}

	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []request{
		{op: "delete", cluster: engine.LocalCluster, resource: "clusters", ns: "fleet-default", name: "vc1", rv: "7"},
		{op: "delete", cluster: "c-host", resource: "configmaps", ns: "vcns", name: "import-vc1", rv: "12"},
		{op: "delete", cluster: "c-host", resource: "clusters", ns: "vcns", name: "vc1", rv: "13"},
	}, w.log.withOp("delete"))
	assert.Equal(t, virtualObjects(safety.OutcomeDeleted, safety.OutcomeAlreadyGone, safety.OutcomeAlreadyGone, safety.OutcomeDeleted), resultObjects(t, res))
	assert.Contains(t, res.Text, "virtual-cluster/vc1 deleted")
}

// TestDeleteVirtualClusterStopsAtAFailedDelete asserts that a delete that the
// server refuses stops the command with the code of the refusal: the objects
// after it are not deleted, and the details list the outcome of every object.
func TestDeleteVirtualClusterStopsAtAFailedDelete(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	denied := forbiddenErr("configmaps", "import-vc1")
	w.host.deleteErrs[key("configmaps", "vcns", "import-vc1")] = denied

	_, exec, err := planVirtual(t, w.factory, virtualInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.Error(t, err)

	ce, details := failureOf(t, err)
	assert.Equal(t, clierr.CodeRBAC, ce.Code)
	assert.Equal(t, clierr.From(denied).Message, ce.Message)
	want := virtualObjects(safety.OutcomeDeletionStarted, safety.OutcomeDeletionStarted, safety.OutcomeFailed, safety.OutcomeNotAttempted)
	want[2].Code, want[2].Message = clierr.CodeRBAC, clierr.From(denied).Message
	assert.Equal(t, want, details.Objects)
	assert.Nil(t, details.CommittedContextDetails)
	for _, r := range w.log.withOp("delete") {
		assert.False(t, r.resource == "clusters" && r.cluster == "c-host", "the k3k Cluster delete is not sent: %+v", r)
	}
}

// TestDeleteVirtualClusterWhoseDeleteResultIsUnknownListsItAsUnknown asserts
// that a delete whose response was lost is listed as unknown, with the
// objects deleted before it as started and the objects after it as not
// attempted, and that the error says the outcome is unknown.
func TestDeleteVirtualClusterWhoseDeleteResultIsUnknownListsItAsUnknown(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	lost := clierr.New(clierr.CodeGeneric, "the connection was reset")
	lost.OutcomeUnknown = true
	w.host.deleteErrs[key("jobs", "vcns", "import-vc1")] = lost

	_, exec, err := planVirtual(t, w.factory, virtualInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.Error(t, err)

	ce, details := failureOf(t, err)
	assert.True(t, ce.OutcomeUnknown)
	want := virtualObjects(safety.OutcomeDeletionStarted, safety.OutcomeUnknown, safety.OutcomeNotAttempted, safety.OutcomeNotAttempted)
	want[1].Code, want[1].Message = clierr.CodeGeneric, "the connection was reset"
	assert.Equal(t, want, details.Objects)
}

// TestDeleteVirtualClusterStopsAtAFailedProvisioningClusterDelete asserts that
// a refused delete of the provisioning cluster leaves the host objects alone.
func TestDeleteVirtualClusterStopsAtAFailedProvisioningClusterDelete(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	denied := forbiddenErr("clusters", "vc1")
	w.local.deleteErrs[key("clusters", "fleet-default", "vc1")] = denied

	_, exec, err := planVirtual(t, w.factory, virtualInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.Error(t, err)

	ce, details := failureOf(t, err)
	assert.Equal(t, clierr.CodeRBAC, ce.Code)
	want := virtualObjects(safety.OutcomeFailed, safety.OutcomeNotAttempted, safety.OutcomeNotAttempted, safety.OutcomeNotAttempted)
	want[0].Code, want[0].Message = clierr.CodeRBAC, clierr.From(denied).Message
	assert.Equal(t, want, details.Objects)
	assert.Len(t, w.log.withOp("delete"), 1, "only the delete of the provisioning cluster is sent")
}

// TestDeleteVirtualClusterRefusesAProvisioningClusterThatIsNotVirtual asserts
// that a provisioning cluster without the annotation ui.rancher/provider: k3k
// is refused before any request to a host cluster, with the command that
// deletes it.
func TestDeleteVirtualClusterRefusesAProvisioningClusterThatIsNotVirtual(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	w.local.put("clusters", object("provisioning.cattle.io/v1", "Cluster", "fleet-default", "vc1", "7", map[string]string{provisioning.AnnotationProvider: "other"}))

	_, exec, err := planVirtual(t, w.factory, virtualInput())
	require.ErrorContains(t, err, "provisioning cluster fleet-default/vc1 is not a virtual cluster: it has no annotation ui.rancher/provider: k3k; the command in the hint previews its delete")
	assert.Nil(t, exec)
	ce, _ := errors.AsType[*clierr.Error](err)
	require.NotNil(t, ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, ce.Hint, "delete provisioning-cluster")
	assert.Contains(t, ce.Hint, "--dry-run")
	assert.Empty(t, w.log.onCluster("c-host"))
	assert.Empty(t, w.log.withOp("dry-run"))
}

// TestDeleteVirtualClusterRefusesAProvisioningClusterWithoutTheHostAnnotations
// asserts that a virtual cluster whose annotations do not say the host cluster
// or the namespace is refused with the name of the missing annotation.
func TestDeleteVirtualClusterRefusesAProvisioningClusterWithoutTheHostAnnotations(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		host, ns, missing string
	}{
		"no host":      {"", "vcns", provisioning.AnnotationParentCluster},
		"no namespace": {"c-host", "", provisioning.AnnotationK3kNamespace},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newVirtualWorld()
			w.local.put("clusters", object("provisioning.cattle.io/v1", "Cluster", "fleet-default", "vc1", "7", virtualAnnotations(tc.host, tc.ns)))

			_, exec, err := planVirtual(t, w.factory, virtualInput())
			require.ErrorContains(t, err, "provisioning cluster fleet-default/vc1 has no annotation "+tc.missing+": the command cannot find the k3k Cluster and the import Job, ConfigMap and Secret on the host cluster")
			assert.Nil(t, exec)
			ce, _ := errors.AsType[*clierr.Error](err)
			require.NotNil(t, ce)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Hint, "delete provisioning-cluster")
			assert.Empty(t, w.log.onCluster("c-host"))
		})
	}
}

// TestDeleteVirtualClusterRefusesAProvisioningClusterThatDoesNotExist asserts
// NOT_FOUND with the namespace and name that the command read, and the get
// command as the hint.
func TestDeleteVirtualClusterRefusesAProvisioningClusterThatDoesNotExist(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	_, exec, err := planVirtual(t, w.factory, input{args: []string{"vc2"}})
	require.ErrorContains(t, err, "virtual cluster vc2 not found: provisioning cluster fleet-default/vc2 does not exist")
	assert.Nil(t, exec)
	ce, _ := errors.AsType[*clierr.Error](err)
	require.NotNil(t, ce)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	assert.Contains(t, ce.Hint, "get provisioning-cluster")
	assert.Empty(t, w.log.onCluster("c-host"))
}

// TestDeleteVirtualClusterRefusesAMissingName asserts the VALIDATION error of
// a command line without the name, before any request.
func TestDeleteVirtualClusterRefusesAMissingName(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	_, _, err := planVirtual(t, w.factory, input{})
	require.ErrorContains(t, err, "argument <name> is required")
	assert.Equal(t, clierr.CodeValidation, clierr.From(err).Code)
	assert.Empty(t, w.log.all())
}

// TestDeleteVirtualClusterStopsBeforeAnyDeleteWhenAHostObjectCannotBeRead
// asserts that a host object that the caller cannot get (403) stops the
// command with that error before any delete, a dry-run delete included.
func TestDeleteVirtualClusterStopsBeforeAnyDeleteWhenAHostObjectCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ resource, name string }{
		{"jobs", "import-vc1"}, {"configmaps", "import-vc1"}, {"secrets", "import-vc1"}, {"clusters", "vc1"},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			t.Parallel()
			w := newVirtualWorld()
			w.host.getErrs[key(tc.resource, "vcns", tc.name)] = forbiddenErr(tc.resource, tc.name)

			_, exec, err := planVirtual(t, w.factory, virtualInput())
			require.Error(t, err)
			assert.Nil(t, exec)
			assert.Equal(t, clierr.CodeRBAC, clierr.From(err).Code)
			assert.Empty(t, w.log.withOp("dry-run"))
			assert.Empty(t, w.log.withOp("delete"))
		})
	}
}

// TestDeleteVirtualClusterReturnsARefusedDryRun asserts that the refusal of a
// dry-run delete of a host object is returned as it is, and that no delete is
// sent.
func TestDeleteVirtualClusterReturnsARefusedDryRun(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	denied := forbiddenErr("configmaps", "import-vc1")
	w.host.dryRunErrs[key("configmaps", "vcns", "import-vc1")] = denied

	_, exec, err := planVirtual(t, w.factory, virtualInput())
	assert.Nil(t, exec)
	assert.Equal(t, denied, err)
	assert.Empty(t, w.log.withOp("delete"))
}

// TestDeleteVirtualClusterResolvesTheK3kRequirementOnTheHost asserts that the
// capability requirement is the one of the k3k-cluster row, read on the host
// cluster of the annotation.
func TestDeleteVirtualClusterResolvesTheK3kRequirementOnTheHost(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	cmd, ok := NewDeleteVirtualCluster(w.factory, w.roots).(runtime.CapabilityResolver)
	require.True(t, ok)
	req, err := cmd.ResolveCapability(t.Context(), virtualInput())
	require.NoError(t, err)

	want := clusterKind().Capability
	require.True(t, want.IsSet())
	want.Cluster = "c-host"
	assert.Equal(t, want, req)
	assert.Empty(t, w.log.onCluster("c-host"), "the resolver reads only the provisioning cluster")

	_, err = cmd.ResolveCapability(t.Context(), input{args: []string{"vc2"}})
	assert.Equal(t, clierr.CodeNotFound, clierr.From(err).Code)
}

// TestDeleteVirtualClusterDescribe asserts the descriptor: a destructive
// mutating command with the Prime gate, the name argument and the wait flags,
// and no static capability, which the resolver supplies.
func TestDeleteVirtualClusterDescribe(t *testing.T) {
	t.Parallel()
	d := NewDeleteVirtualCluster(delFactory{}, nil).Describe()
	assert.Equal(t, "delete virtual-cluster", d.Name)
	assert.Equal(t, runtime.Mutating, d.CommandType)
	assert.Equal(t, "true", d.Destructive)
	assert.True(t, d.Auth)
	assert.True(t, d.IsPrime())
	assert.Equal(t, runtime.EditionRequirement{Feature: VirtualClustersFeature}, d.Edition)
	assert.False(t, d.Capability.IsSet())
	require.Len(t, d.Args, 1)
	assert.Equal(t, "name", d.Args[0].Name)
	assert.True(t, d.Args[0].Required)
	var flags []string
	for _, f := range d.Flags {
		flags = append(flags, f.Name)
	}
	assert.Equal(t, []string{"wait", "timeout"}, flags)
}

// TestDeleteVirtualClusterWaitsUntilEveryObjectIsGone asserts that, with the
// wait on, the command sends every delete first and then reads each object it
// deleted until the server responds NOT_FOUND, in the order of the deletes.
func TestDeleteVirtualClusterWaitsUntilEveryObjectIsGone(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	_, exec, err := planVirtual(t, w.factory, virtualInput())
	require.NoError(t, err)
	before := len(w.log.all())
	res, err := exec(t.Context())
	require.NoError(t, err)

	var reads []string
	sentAll := false
	for i, r := range w.log.all()[before:] {
		switch r.op {
		case "delete":
			assert.False(t, sentAll, "no delete follows a read: request %d", i)
		case "get":
			sentAll = true
			if name := r.cluster + "/" + r.resource + "/" + r.name; len(reads) == 0 || reads[len(reads)-1] != name {
				reads = append(reads, name)
			}
		}
	}
	assert.Equal(t, []string{"local/clusters/vc1", "c-host/jobs/import-vc1", "c-host/configmaps/import-vc1", "c-host/clusters/vc1"}, reads)
	assert.Contains(t, res.Text, "virtual-cluster/vc1 deleted")
	assert.Equal(t, virtualObjects(safety.OutcomeDeleted, safety.OutcomeDeleted, safety.OutcomeDeleted, safety.OutcomeDeleted), resultObjects(t, res))
}

// TestDeleteVirtualClusterReturnsOnceTheServerAcceptsWithWaitOff asserts that
// --wait=false sends the deletes, reads nothing after them, and reports that
// the deletion started.
func TestDeleteVirtualClusterReturnsOnceTheServerAcceptsWithWaitOff(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	_, exec, err := planVirtual(t, w.factory, virtualInput().with("wait", false))
	require.NoError(t, err)
	before := len(w.log.all())
	res, err := exec(t.Context())
	require.NoError(t, err)

	for _, r := range w.log.all()[before:] {
		assert.Equal(t, "delete", r.op, "nothing but the deletes is sent")
	}
	assert.Contains(t, res.Text, "virtual-cluster/vc1 deletion started")
	assert.Equal(t, virtualObjects(safety.OutcomeDeletionStarted, safety.OutcomeDeletionStarted, safety.OutcomeDeletionStarted, safety.OutcomeDeletionStarted), resultObjects(t, res))
	data, _ := res.Data.(map[string]any)
	assert.Equal(t, false, data["waited"])
}

// TestDeleteVirtualClusterRefusesWaitOffWithATimeout asserts the refusal that
// the generated delete makes, before any request.
func TestDeleteVirtualClusterRefusesWaitOffWithATimeout(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	_, _, err := planVirtual(t, w.factory, virtualInput().with("wait", false).with("timeout", "1m"))
	require.ErrorContains(t, err, "--wait=false conflicts with --timeout")
	assert.Empty(t, w.log.all())
}

// TestDeleteVirtualClusterTimesOutWithTheOutcomeOfEveryObject asserts that an
// object that is still there at the time limit ends the command with the
// error of the wait, which says the deletion was requested, and that the
// details list what each object reached.
func TestDeleteVirtualClusterTimesOutWithTheOutcomeOfEveryObject(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	w.host.stuck[key("jobs", "vcns", "import-vc1")] = true

	_, exec, err := planVirtual(t, w.factory, virtualInput().with("timeout", "100ms"))
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.ErrorContains(t, err, "timed out after 100ms waiting for job import-vc1 to be deleted; the deletion was requested")

	_, details := failureOf(t, err)
	assert.Equal(t, virtualObjects(safety.OutcomeDeleted, safety.OutcomeDeletionStarted, safety.OutcomeDeletionStarted, safety.OutcomeDeletionStarted), details.Objects)
	require.NotNil(t, details.CommittedContextDetails)
	assert.True(t, details.Committed)
}

// TestVirtualClusterDeleteFailureMapsTheMessages asserts that MapText maps the
// message of every object and leaves the receiver as it was.
func TestVirtualClusterDeleteFailureMapsTheMessages(t *testing.T) {
	t.Parallel()
	committed := clierr.CommittedContextDetails{Committed: true, ResourceKind: "job", ResourceName: "import-vc1"}
	in := VirtualClusterDeleteFailure{
		Objects:                 []safety.Object{{Kind: "job", Name: "vcns/import-vc1", Outcome: safety.OutcomeFailed, Message: "m"}},
		CommittedContextDetails: &committed,
	}
	out, ok := in.MapText(func(s string) string { return s + "!" }).(VirtualClusterDeleteFailure)
	require.True(t, ok)
	assert.Equal(t, "m!", out.Objects[0].Message)
	assert.Equal(t, "m", in.Objects[0].Message)
	assert.NotEmpty(t, in.TextDetails())
}

// TestDeleteVirtualClusterRefusesAHostThatCreateRefuses asserts that a host
// annotation of the local cluster or of a virtual cluster stops the command
// before any request to a host.
func TestDeleteVirtualClusterRefusesAHostThatCreateRefuses(t *testing.T) {
	t.Parallel()
	w := newVirtualWorld()
	w.local.put("clusters", object("provisioning.cattle.io/v1", "Cluster", "fleet-default", "vc1", "7", virtualAnnotations("local", "vcns")))
	_, _, err := planVirtual(t, w.factory, virtualInput())
	require.ErrorContains(t, err, "a virtual cluster never runs on the local cluster")

	vw := newVCWorld()
	prod := vw.get("local", "clusters", "fleet-default", "prod")
	prod.SetAnnotations(map[string]string{"ui.rancher/provider": "k3k"})
	vc1 := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	vw.put("local", "clusters", "fleet-default", vc1)
	vw.errs["list "+vcKey("local", "clusters", "fleet-default", "")] = forbiddenErr("clusters", "")
	cmd, ok := NewDeleteVirtualCluster(vcFactory{w: vw}, vcFactory{w: vw}).(runtime.MutatingCommand)
	require.True(t, ok)
	_, _, err = cmd.Plan(t.Context(), input{args: []string{"vc1"}, strs: map[string]string{}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}})
	require.ErrorContains(t, err, "which is a virtual cluster")
	for _, c := range vw.writes() {
		assert.Fail(t, "a write after the refusal", c.String())
	}
}

// TestDeleteVirtualClusterStopsWhenTheProvisioningClustersCannotBeListed
// asserts that delete stops before any delete, dry-runs included, with the
// code of the refused read and the list that it refused, when neither the
// Kubernetes API nor Steve lets the caller list the provisioning clusters.
func TestDeleteVirtualClusterStopsWhenTheProvisioningClustersCannotBeListed(t *testing.T) {
	t.Parallel()
	vw := newVCWorld()
	vc1 := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	vw.put("local", "clusters", "fleet-default", vc1)
	vw.errs["list "+vcKey("local", "clusters", "fleet-default", "")] = forbiddenErr("clusters", "")
	vw.steveErrs[""] = forbiddenErr("clusters", "")
	cmd, ok := NewDeleteVirtualCluster(vcFactory{w: vw}, vcFactory{w: vw}).(runtime.MutatingCommand)
	require.True(t, ok)
	_, _, err := cmd.Plan(t.Context(), input{args: []string{"vc1"}, strs: map[string]string{}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}})
	require.ErrorContains(t, err, "cannot check whether cluster c-host is a virtual cluster: the list of the provisioning clusters (list on clusters.provisioning.cattle.io, in fleet-default through the Kubernetes API of the local cluster and, after a 403, in every namespace through the Steve API) failed")
	require.ErrorContains(t, err, "list on clusters.provisioning.cattle.io")
	require.ErrorContains(t, err, "nothing was deleted")
	assert.Equal(t, clierr.CodeRBAC, clierr.From(err).Code)
	for _, c := range vw.writes() {
		assert.Fail(t, "a write after the refusal", c.String())
	}
}

// TestDeleteVirtualClusterReadsTheProvisioningClusterOnce asserts that the
// read of ResolveCapability is the read the Plan of the same run uses.
func TestDeleteVirtualClusterReadsTheProvisioningClusterOnce(t *testing.T) {
	t.Parallel()
	vw := newVCWorld()
	vc1 := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	vw.put("local", "clusters", "fleet-default", vc1)
	cmd := NewDeleteVirtualCluster(vcFactory{w: vw}, vcFactory{w: vw})
	in := input{args: []string{"vc1"}, strs: map[string]string{}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}}
	_, err := cmd.(runtime.CapabilityResolver).ResolveCapability(t.Context(), in)
	require.NoError(t, err)
	_, _, err = cmd.(runtime.MutatingCommand).Plan(t.Context(), in)
	require.NoError(t, err)
	gets := 0
	for _, c := range vw.calls {
		if c.verb == "get" && c.cluster == "local" && c.resource == "clusters" && c.name == "vc1" {
			gets++
		}
	}
	assert.Equal(t, 1, gets)
}
