package provisioning

import (
	"context"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine/provisioning/clusterops"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// rotateInput is the input of a rotation command: the flags of mcInput and
// the values of --service.
type rotateInput struct {
	mcInput
	services []string
}

func (i rotateInput) Strings(k string) []string {
	if k == "service" {
		return i.services
	}
	return i.mcInput.Strings(k)
}

// certInput is the input of cluster rotate-certificates prod with the given
// --service values and the flags of saveInput.
func certInput(services []string, extra ...string) rotateInput {
	return rotateInput{mcInput: saveInput(extra...), services: services}
}

// certControlPlane is an RKEControlPlane whose certificateRotationGeneration
// is generation, absent when it is negative, and whose Ready condition is
// False with the message when there is one.
func certControlPlane(generation int64, message string) *unstructured.Unstructured {
	status := map[string]any{}
	if generation >= 0 {
		status["certificateRotationGeneration"] = generation
	}
	if message != "" {
		status["conditions"] = []any{map[string]any{"type": "Ready", "status": "False", "reason": "Waiting", "message": message}}
	}
	return &unstructured.Unstructured{Object: map[string]any{"status": status}}
}

func certRequest(generation int64, services ...any) map[string]any {
	request := map[string]any{"generation": generation}
	if services != nil {
		request["services"] = services
	}
	return map[string]any{"rotateCertificates": request}
}

func (f *upgradeFixture) certPlan(t *testing.T, in rotateInput) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	cmd := NewRotateCertificates(f.factory, fakeRootFactory{rc: classifiedRoot{srv: f.srv}}).(runtime.MutatingCommand)
	return cmd.Plan(t.Context(), in)
}

// certField returns spec.rkeConfig.rotateCertificates of an object.
func certField(obj *unstructured.Unstructured) (map[string]any, bool) {
	v, found, _ := unstructured.NestedMap(obj.Object, "spec", "rkeConfig", "rotateCertificates")
	return v, found
}

var certRecovery = clierr.NewCommand("cluster rotate-certificates").Arg("prod").Flag("--dry-run").Field()

const (
	dryRunWarning    = "the server-side dry-run checks the request; it does not run the certificate rotation"
	oneAtATimeNotice = "Rancher runs one operation at a time on a cluster; while one is in progress, Rancher does not apply an upgrade or a configuration change"
)

// TestRotateCertificatesDescribe asserts the surface shape: a destructive
// mutating command with a repeatable --service whose values are the services
// of both distributions without supervisor.
func TestRotateCertificatesDescribe(t *testing.T) {
	t.Parallel()
	d := NewRotateCertificates(nil, nil).Describe()
	assert.Equal(t, "cluster rotate-certificates", d.Name)
	assert.Equal(t, runtime.Mutating, d.CommandType)
	assert.Equal(t, "true", d.Destructive)
	assert.True(t, d.Auth)
	var service *runtime.ArgSpec
	for i := range d.Flags {
		if d.Flags[i].Name == "service" {
			service = &d.Flags[i]
		}
	}
	require.NotNil(t, service)
	assert.Equal(t, "stringSlice", service.Type)
	assert.Equal(t, []string{
		"admin", "api-server", "auth-proxy", "cloud-controller", "controller-manager", "etcd", "k3s-controller",
		"k3s-server", "kube-proxy", "kubelet", "rke2-controller", "rke2-server", "scheduler",
	}, service.Enum)
	live, ok := NewRotateCertificates(nil, nil).(interface{ LiveEnumFlags() []string })
	require.True(t, ok)
	assert.Equal(t, []string{"service"}, live.LiveEnumFlags())
}

// TestRotateCertificatesRefusalsMakeNoRequest asserts a service typed twice,
// --wait=false with --timeout and a bad --timeout are refused before any
// request.
func TestRotateCertificatesRefusalsMakeNoRequest(t *testing.T) {
	t.Parallel()
	rows := map[string]struct {
		in   rotateInput
		want string
	}{
		"service twice":         {certInput([]string{"etcd", "kubelet", "etcd"}), "--service etcd is given more than once; remove all but one"},
		"no wait with timeout":  {certInput(nil, "wait", "false", "timeout", "5m"), "--wait=false conflicts with --timeout; remove one"},
		"unparsable timeout":    {certInput(nil, "timeout", "soon"), "soon"},
		"service twice, 3 more": {certInput([]string{"a", "b", "b"}), "--service b is given more than once; remove all but one"},
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := saveFixture(t, map[string]any{})
			_, _, err := f.certPlan(t, tc.in)
			ce := asCode(t, err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Message, tc.want)
			assert.Empty(t, f.local.requests)
			assert.Empty(t, f.downstream.requests)
		})
	}
}

// TestRotateCertificatesPreview asserts the preview of a rotation of every
// service: a server-side dry-run of an update that is not reversible, one
// diff entry, the two common warnings and the certificate warning, and one
// dry-run PUT.
func TestRotateCertificatesPreview(t *testing.T) {
	t.Parallel()
	f := saveFixture(t, map[string]any{})
	eff, exec, err := f.certPlan(t, certInput(nil))
	require.NoError(t, err)
	require.NotNil(t, exec)
	assert.Equal(t, safety.PreviewServerDryRun, eff.PreviewSource)
	assert.Equal(t, safety.ActionUpdate, eff.Action)
	assert.False(t, eff.Reversible)
	assert.True(t, eff.Destructive)
	assert.True(t, eff.ConflictDetection)
	assert.Equal(t, "7", eff.ResourceVersion)
	assert.Equal(t, "provisioning-cluster", eff.DisplayKind)
	require.Len(t, eff.Diff, 1)
	assert.Contains(t, eff.Diff[0].Path, "rotateCertificates")
	assert.Equal(t, []string{
		dryRunWarning, oneAtATimeNotice,
		"Rancher rotates the certificates of every service one node at a time (etcd nodes, then control plane nodes, then workers): on etcd and control plane nodes it stops RKE2 or K3s, runs `rke2 certificate rotate`, and starts it again; on worker nodes it restarts the agent; Rancher pauses changes to the cluster's machines until the last node is done; a rotation cannot be undone",
	}, eff.Warnings)
	assert.Equal(t, []string{
		"GET clusters/fleet-default/prod",
		"GET rkecontrolplanes/fleet-default/prod",
		"PUT clusters/fleet-default/prod",
	}, f.local.requests)
	require.Len(t, f.local.updates, 1)
	assert.True(t, f.local.updates[0].dryRun)
	assert.Empty(t, f.downstream.requests)
}

// TestRotateCertificatesWarningNamesTheServicesAndTheRuntime asserts the
// warning lists the services typed and names the runtime of the cluster's
// distribution.
func TestRotateCertificatesWarningNamesTheServicesAndTheRuntime(t *testing.T) {
	t.Parallel()
	f := saveFixture(t, map[string]any{})
	f.local.put(provisioningClusterGVR, "fleet-default", "prod", provisionedObject("v1.31.4+k3s1", map[string]any{}))
	eff, _, err := f.certPlan(t, certInput([]string{"k3s-server", "kubelet"}))
	require.NoError(t, err)
	require.Len(t, eff.Warnings, 3)
	assert.Equal(t, "Rancher rotates the certificates of services k3s-server, kubelet one node at a time (etcd nodes, then control plane nodes, then workers): on etcd and control plane nodes it stops RKE2 or K3s, runs `k3s certificate rotate`, and starts it again; on worker nodes it restarts the agent; Rancher pauses changes to the cluster's machines until the last node is done; a rotation cannot be undone", eff.Warnings[2])
}

// TestRotateCertificatesBodyChangesOnlyTheOperationField asserts the dry-run
// and the real PUT have the object as read with only
// spec.rkeConfig.rotateCertificates set to the next generation and the
// services typed, an empty list for every service, whatever else the cluster
// carries, and that rotateEncryptionKeys is never set.
func TestRotateCertificatesBodyChangesOnlyTheOperationField(t *testing.T) {
	t.Parallel()
	rows := map[string]struct {
		rke      map[string]any
		services []string
		want     map[string]any
	}{
		"empty rkeConfig, every service": {map[string]any{}, nil, map[string]any{"generation": int64(1), "services": []any{}}},
		"with s3":                        {map[string]any{"etcd": map[string]any{"s3": map[string]any{"bucket": "b", "cloudCredentialName": "cc"}}}, nil, map[string]any{"generation": int64(1), "services": []any{}}},
		"two services": {map[string]any{}, []string{"kubelet", "api-server"},
			map[string]any{"generation": int64(1), "services": []any{"kubelet", "api-server"}}},
		"fields of other operations": {
			map[string]any{
				"rotateEncryptionKeys": map[string]any{"generation": int64(2)},
				"etcdSnapshotCreate":   map[string]any{"generation": int64(4)},
				"etcdSnapshotRestore":  map[string]any{"name": "old", "generation": int64(1), "restoreRKEConfig": "none"},
				"machinePools":         []any{map[string]any{"name": "pool1", "quantity": int64(3)}},
			}, []string{"etcd"}, map[string]any{"generation": int64(1), "services": []any{"etcd"}},
		},
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			status := map[string]any{
				"rotateEncryptionKeys": map[string]any{"generation": int64(2)}, "rotateEncryptionKeysPhase": "Done",
				"etcdSnapshotCreate": map[string]any{"generation": int64(4)}, "etcdSnapshotCreatePhase": phaseFinished,
				"etcdSnapshotRestore": map[string]any{"name": "old", "generation": int64(1), "restoreRKEConfig": "none"}, "etcdSnapshotRestorePhase": phaseFinished,
			}
			f := saveFixture(t, tc.rke, &unstructured.Unstructured{Object: map[string]any{"status": status}})
			read := provisionedObject("v1.31.4+rke2r1", tc.rke)
			_, exec, err := f.certPlan(t, certInput(tc.services, "wait", "false"))
			require.NoError(t, err)
			_, err = exec(t.Context())
			require.NoError(t, err)
			require.Len(t, f.local.updates, 2)
			for i, update := range f.local.updates {
				assert.Equal(t, i == 0, update.dryRun)
				field, found := certField(update.obj)
				require.True(t, found)
				assert.Equal(t, tc.want, field)
				want := read.DeepCopy()
				unstructured.RemoveNestedField(want.Object, "spec", "rkeConfig", "rotateCertificates")
				unstructured.RemoveNestedField(update.obj.Object, "spec", "rkeConfig", "rotateCertificates")
				assert.Equal(t, want.Object, update.obj.Object, "everything else is as read")
			}
		})
	}
}

// TestRotateCertificatesDiffHasOneEntryPerChangedLeaf asserts a cluster that
// already has the field gets one diff entry for each leaf that changes.
func TestRotateCertificatesDiffHasOneEntryPerChangedLeaf(t *testing.T) {
	t.Parallel()
	f := saveFixture(t, certRequest(2, "etcd"), certControlPlane(2, ""))
	eff, _, err := f.certPlan(t, certInput([]string{"kubelet"}))
	require.NoError(t, err)
	paths := make([]string, 0, len(eff.Diff))
	for _, d := range eff.Diff {
		paths = append(paths, d.Path)
	}
	assert.Len(t, paths, 2, "the generation and the first service: %v", paths)
}

// TestRotateCertificatesGeneration asserts the generation written is one more
// than the higher of the request's and the status copy's, an absent one
// counting as 0, and the request's plus one when the RKEControlPlane cannot
// be read.
func TestRotateCertificatesGeneration(t *testing.T) {
	t.Parallel()
	forbidden := clierr.New(clierr.CodeRBAC, "forbidden")
	rows := []struct {
		name  string
		rke   map[string]any
		cp    *unstructured.Unstructured
		cpErr error
		want  int64
	}{
		{"nothing written, no status copy", map[string]any{}, certControlPlane(-1, ""), nil, 1},
		{"nothing written, status copy 2", map[string]any{}, certControlPlane(2, ""), nil, 3},
		{"nothing written, status copy 3", map[string]any{}, certControlPlane(3, ""), nil, 4},
		{"nothing written, status copy 5", map[string]any{}, certControlPlane(5, ""), nil, 6},
		{"request 3 applied", certRequest(3), certControlPlane(3, ""), nil, 4},
		{"request 3 applied, other services", certRequest(3, "etcd"), certControlPlane(3, ""), nil, 4},
		{"RKEControlPlane forbidden, nothing written", map[string]any{}, nil, forbidden, 1},
		{"RKEControlPlane forbidden, request 3", certRequest(3), nil, forbidden, 4},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := saveFixture(t, tc.rke)
			if tc.cpErr != nil {
				f.local.errs["GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")] = tc.cpErr
			} else {
				f.local.put(rkeControlPlaneGVR, "fleet-default", "prod", tc.cp)
			}
			_, _, err := f.certPlan(t, certInput(nil))
			require.NoError(t, err)
			require.Len(t, f.local.updates, 1)
			field, _ := certField(f.local.updates[0].obj)
			assert.Equal(t, tc.want, field["generation"])
		})
	}
}

// TestRotateCertificatesNextGenerationReadsTheNumberStatus asserts the status
// copy of the generation is the number certificateRotationGeneration: a
// status.rotateCertificates map is not read.
func TestRotateCertificatesNextGenerationReadsTheNumberStatus(t *testing.T) {
	t.Parallel()
	target := &day2Target{
		prov:         provisionedObject("v1.31.4+rke2r1", map[string]any{}),
		controlPlane: &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"certificateRotationGeneration": int64(5), "rotateCertificates": gen(9)}}},
	}
	assert.Equal(t, int64(6), target.nextGeneration(certificateRotationOperation))
}

// TestRotateCertificatesRefusesAnotherRunningOperation asserts the command
// refuses while any operation but its own is in progress, with the hint of
// the operation's command, and writes nothing.
func TestRotateCertificatesRefusesAnotherRunningOperation(t *testing.T) {
	t.Parallel()
	restore := map[string]any{"name": "s1", "generation": int64(1)}
	rows := []struct {
		name    string
		rke     map[string]any
		status  map[string]any
		running string
		hint    string
	}{
		{"snapshot", map[string]any{"etcdSnapshotCreate": gen(1)}, map[string]any{}, "an etcd snapshot", clierr.NewCommand("cluster save-etcd-snapshot").Arg("prod").Flag("--dry-run").Field()},
		{"restore", map[string]any{"etcdSnapshotRestore": restore}, map[string]any{}, "an etcd snapshot restore", clierr.NewCommand("cluster restore-etcd-snapshot").Arg("prod").FlagValue("--snapshot", "s1").FlagValue("--restore-mode", "none").Flag("--dry-run").Field()},
		{"encryption key rotation", map[string]any{"rotateEncryptionKeys": gen(1)}, map[string]any{}, "an encryption key rotation", clierr.NewCommand("cluster rotate-encryption-keys").Arg("prod").Flag("--dry-run").Field()},
		{"upgrade", map[string]any{}, map[string]any{"appliedSpec": map[string]any{"kubernetesVersion": "v1.30.4+rke2r1"}}, "a Kubernetes upgrade", clierr.NewCommand("cluster upgrade").Arg("prod").FlagValue("--k8s-version", "v1.31.4+rke2r1").Flag("--dry-run").Field()},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := saveFixture(t, tc.rke, &unstructured.Unstructured{Object: map[string]any{"status": tc.status}})
			_, _, err := f.certPlan(t, certInput(nil))
			ce := asCode(t, err)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.Contains(t, ce.Message, "cluster prod has "+tc.running+" in progress")
			assert.Equal(t, tc.hint, ce.Hint)
			assert.Empty(t, f.local.updates, "no dry-run")
		})
	}
}

// TestRotateCertificatesWaitingRun asserts a run while its own rotation is in
// progress waits on it: the same set of services, in any order, with none
// typed matching a rotation of every service however Rancher has it (absent,
// null, empty). The object is written as read, the diff is empty, nothing is
// written, no service check and no readiness check happen.
func TestRotateCertificatesWaitingRun(t *testing.T) {
	t.Parallel()
	every := func(services any) map[string]any {
		return map[string]any{"rotateCertificates": map[string]any{"generation": int64(3), "services": services}}
	}
	rows := []struct {
		name    string
		rke     map[string]any
		typed   []string
		running []string
		warning string
	}{
		{"same services, other order", certRequest(3, "api-server", "etcd"), []string{"etcd", "api-server"}, []string{"api-server", "etcd"}, "; the rotation in progress is of services api-server, etcd"},
		{"none typed, services absent", certRequest(3), nil, []string{}, "; the rotation in progress is of every service"},
		{"none typed, services null", every(nil), nil, []string{}, "; the rotation in progress is of every service"},
		{"none typed, services empty", every([]any{}), nil, []string{}, "; the rotation in progress is of every service"},
		{"a service of the other distribution typed, as running", certRequest(3, "k3s-server"), []string{"k3s-server"}, []string{"k3s-server"}, "; the rotation in progress is of services k3s-server"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := saveFixture(t, tc.rke, certControlPlane(2, "waiting for node n1"))
			f.steve.set(managementWith("rke2", condition("Connected", "False", "agent offline")))
			read := provisionedObject("v1.31.4+rke2r1", tc.rke)
			eff, exec, err := f.certPlan(t, certInput(tc.typed, "wait", "false"))
			require.NoError(t, err)
			assert.Empty(t, eff.Diff)
			assert.False(t, eff.Reversible)
			assert.Equal(t, []string{
				dryRunWarning, oneAtATimeNotice,
				"a certificate rotation of cluster prod is in progress (waiting for node n1): nothing changes; the command does not wait for it" + tc.warning,
			}, eff.Warnings)
			res, err := exec(t.Context())
			require.NoError(t, err)
			require.Len(t, f.local.updates, 2)
			for _, update := range f.local.updates {
				assert.Equal(t, read.Object, update.obj.Object, "the object as read")
			}
			assert.Equal(t, "cluster/prod changed nothing; the certificate rotation already requested is in progress\n", res.Text)
			data := dataOf(t, res)
			assert.Equal(t, false, data["written"])
			assert.Equal(t, false, data["waited"])
			assert.Equal(t, int64(3), data["generation"])
			assert.NotContains(t, data, "phase")
			wantServices := []any{}
			for _, s := range tc.running {
				wantServices = append(wantServices, s)
			}
			assert.Equal(t, wantServices, data["services"])
			assert.Zero(t, f.local.requestsOf("LIST "), "no list")
		})
	}
}

// TestRotateCertificatesWaitingRunWarningWhenWaiting asserts the waiting-run
// warning says the command waits when it does, and leaves out the
// parenthesis when the RKEControlPlane has no Ready message.
func TestRotateCertificatesWaitingRunWarningWhenWaiting(t *testing.T) {
	t.Parallel()
	f := saveFixture(t, certRequest(3), certControlPlane(2, ""))
	eff, _, err := f.certPlan(t, certInput(nil))
	require.NoError(t, err)
	require.Len(t, eff.Warnings, 3)
	assert.Equal(t, "a certificate rotation of cluster prod is in progress: nothing changes; the command waits for it; the rotation in progress is of every service", eff.Warnings[2])
}

// TestRotateCertificatesRefusesOtherServices asserts a rotation that is not
// the one in progress is refused while one runs, with the services in the
// hint in their order, and no hint when a running service is not one the
// flag accepts or one is repeated.
func TestRotateCertificatesRefusesOtherServices(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name    string
		rke     map[string]any
		typed   []string
		hint    string
		message string
	}{
		{"one service against every service", certRequest(3), []string{"etcd"},
			clierr.NewCommand("cluster rotate-certificates").Arg("prod").Flag("--dry-run").Field(), "cluster prod has a certificate rotation in progress"},
		{"one service against two", certRequest(3, "etcd", "kubelet"), []string{"etcd"},
			clierr.NewCommand("cluster rotate-certificates").Arg("prod").FlagValue("--service", "etcd").FlagValue("--service", "kubelet").Flag("--dry-run").Field(), "cluster prod has a certificate rotation in progress"},
		{"every service against one", certRequest(3, "etcd"), nil,
			clierr.NewCommand("cluster rotate-certificates").Arg("prod").FlagValue("--service", "etcd").Flag("--dry-run").Field(), "cluster prod has a certificate rotation in progress"},
		{"running supervisor", certRequest(3, "supervisor"), nil, "", "cluster prod has a certificate rotation in progress"},
		{"running a service twice", certRequest(3, "etcd", "etcd"), nil, "", "cluster prod has a certificate rotation in progress"},
		{"running a value that is not a string", certRequest(3, int64(4)), nil, "", "cluster prod has a certificate rotation in progress"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := saveFixture(t, tc.rke, certControlPlane(2, ""))
			_, _, err := f.certPlan(t, certInput(tc.typed))
			ce := asCode(t, err)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.True(t, ce.Retryable)
			assert.Contains(t, ce.Message, tc.message)
			assert.Equal(t, tc.hint, ce.Hint)
			if tc.hint == "" {
				assert.Contains(t, ce.Message, "try again after it ends")
			}
			assert.Empty(t, f.local.updates, "no dry-run")
		})
	}
}

// TestRotateCertificatesEndedRotationIsRequestedAgain asserts a rotation the
// status copy has applied is not in progress: the command writes the next
// generation.
func TestRotateCertificatesEndedRotationIsRequestedAgain(t *testing.T) {
	t.Parallel()
	f := saveFixture(t, certRequest(3, "etcd"), certControlPlane(3, ""))
	eff, _, err := f.certPlan(t, certInput([]string{"etcd"}))
	require.NoError(t, err)
	require.Len(t, f.local.updates, 1)
	field, _ := certField(f.local.updates[0].obj)
	assert.Equal(t, map[string]any{"generation": int64(4), "services": []any{"etcd"}}, field)
	assert.NotEmpty(t, eff.Diff)
}

// TestRotateCertificatesChecksTheServices asserts each service typed is one
// of the cluster's distribution, the first that is not is refused with the
// list of the distribution, and no dry-run is sent.
func TestRotateCertificatesChecksTheServices(t *testing.T) {
	t.Parallel()
	rke2 := "admin, api-server, auth-proxy, cloud-controller, controller-manager, etcd, kube-proxy, kubelet, rke2-controller, rke2-server, scheduler"
	k3s := "admin, api-server, auth-proxy, cloud-controller, controller-manager, etcd, k3s-controller, k3s-server, kube-proxy, kubelet, scheduler"
	rows := []struct {
		name    string
		version string
		typed   []string
		want    string
	}{
		{"k3s service on RKE2", "v1.31.4+rke2r1", []string{"etcd", "k3s-server", "k3s-controller"}, "cluster prod runs RKE2; it has no service k3s-server; its services are: " + rke2},
		{"RKE2 service on K3s", "v1.31.4+k3s1", []string{"kubelet", "rke2-server"}, "cluster prod runs K3s; it has no service rke2-server; its services are: " + k3s},
		{"supervisor on RKE2", "v1.31.4+rke2r1", []string{"supervisor"}, "cluster prod runs RKE2; it has no service supervisor; its services are: " + rke2},
		{"supervisor on K3s", "v1.31.4+k3s1", []string{"supervisor"}, "cluster prod runs K3s; it has no service supervisor; its services are: " + k3s},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := saveFixture(t, map[string]any{})
			f.local.put(provisioningClusterGVR, "fleet-default", "prod", provisionedObject(tc.version, map[string]any{}))
			_, _, err := f.certPlan(t, certInput(tc.typed))
			ce := asCode(t, err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, tc.want, ce.Message)
			assert.Empty(t, f.local.updates)
		})
	}
	for _, version := range []string{"v1.31.4+rke2r1", "v1.31.4+k3s1"} {
		distro := clusterops.ProvisionedDistribution(provisionedObject(version, nil).Object)
		for _, service := range clusterops.ProvisionedCertificateServices(distro) {
			t.Run("accepts "+distro+" "+service, func(t *testing.T) {
				t.Parallel()
				f := saveFixture(t, map[string]any{})
				f.local.put(provisioningClusterGVR, "fleet-default", "prod", provisionedObject(version, map[string]any{}))
				_, _, err := f.certPlan(t, certInput([]string{service}))
				require.NoError(t, err)
			})
		}
	}
}

// TestRotateCertificatesControlPlaneReads asserts a missing RKEControlPlane is
// refused with no dry-run, and a refused or failed read is a note that skips
// the running-operation check and the wait.
func TestRotateCertificatesControlPlaneReads(t *testing.T) {
	t.Parallel()
	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		f := saveFixture(t, map[string]any{})
		f.local.errs["GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")] = clierr.New(clierr.CodeNotFound, "not found")
		_, _, err := f.certPlan(t, certInput(nil))
		ce := asCode(t, err)
		assert.Equal(t, clierr.CodeGeneric, ce.Code)
		assert.Empty(t, f.local.updates)
	})
	t.Run("refused: no wait", func(t *testing.T) {
		t.Parallel()
		f := saveFixture(t, certRequest(3))
		f.local.errs["GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")] = clierr.New(clierr.CodeRBAC, "forbidden")
		_, exec, err := f.certPlan(t, certInput(nil))
		require.NoError(t, err)
		res, err := exec(t.Context())
		require.NoError(t, err)
		assert.Equal(t, false, dataOf(t, res)["waited"])
		assert.Contains(t, res.Warnings[0], "cannot read the RKEControlPlane of cluster prod; the certificate rotation was requested and this CLI cannot wait for it")
	})
}

// TestRotateCertificatesRefusesAClusterThatIsNotReady asserts a cluster that
// is not ready is refused when the run would write, and the refusal comes
// after the check for a running operation and before the service check.
func TestRotateCertificatesRefusesAClusterThatIsNotReady(t *testing.T) {
	t.Parallel()
	f := saveFixture(t, map[string]any{})
	f.steve.set(managementWith("rke2", condition("Connected", "False", "agent offline")))
	_, _, err := f.certPlan(t, certInput([]string{"k3s-server"}))
	ce := asCode(t, err)
	assert.Contains(t, ce.Message, "not ready")
	assert.Empty(t, f.local.updates)
}

// TestRotateCertificatesRefusesAClusterWithNoRKEConfig asserts the cluster
// kinds that have no spec.rkeConfig are refused with the rotation's own texts,
// no dry-run and no read of the RKEControlPlane; a custom cluster with an
// empty spec.rkeConfig is accepted.
func TestRotateCertificatesRefusesAClusterWithNoRKEConfig(t *testing.T) {
	t.Parallel()
	label := func(driver string) *unstructured.Unstructured {
		return managementWith(driver, condition("Connected", "True", ""))
	}
	rows := []struct {
		name    string
		mgmt    *unstructured.Unstructured
		localID bool
		want    string
	}{
		{"local", label("rke2"), true, "this CLI does not rotate the certificates of the local cluster"},
		{"EKS", label("EKS"), false, "Rancher rotates certificates only on RKE2 and K3s clusters; cluster prod has driver EKS"},
		{"empty driver", label(""), false, "Rancher has not detected the distribution of cluster prod yet; try again later"},
		{"imported", label("rke2"), false, "cluster prod is an imported cluster; Rancher takes its etcd snapshots, restores and rotations through objects"},
	}
	for _, tc := range rows {
		for _, shape := range []string{"absent", "null"} {
			t.Run(tc.name+", rkeConfig "+shape, func(t *testing.T) {
				t.Parallel()
				f := newUpgradeFixture(t)
				prov := provisionedObject("v1.31.4+rke2r1", nil)
				if shape == "absent" {
					unstructured.RemoveNestedField(prov.Object, "spec", "rkeConfig")
				} else {
					prov.Object["spec"].(map[string]any)["rkeConfig"] = nil
				}
				mgmt := tc.mgmt.DeepCopy()
				if tc.localID {
					_ = unstructured.SetNestedField(prov.Object, "local", "status", "clusterName")
					mgmt.SetName("local")
				}
				f.local.put(provisioningClusterGVR, "fleet-default", "prod", prov)
				f.steve.set(mgmt)
				_, _, err := f.certPlan(t, certInput(nil))
				ce := asCode(t, err)
				assert.Contains(t, ce.Message, tc.want)
				assert.Empty(t, f.local.updates, "no dry-run")
				assert.Zero(t, f.local.requestsOf("GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")))
			})
		}
	}
	t.Run("custom cluster with an empty rkeConfig is accepted", func(t *testing.T) {
		t.Parallel()
		f := saveFixture(t, map[string]any{})
		_, _, err := f.certPlan(t, certInput(nil))
		require.NoError(t, err)
	})
}

// certWaitingFixture serves a cluster with no rotation written and a status
// copy of 2, which makes a run write generation 3; the RKEControlPlane then
// returns the given states to the wait. It returns the fixture and the
// executor.
func certWaitingFixture(t *testing.T, states []*unstructured.Unstructured, services []string, extra ...string) (*upgradeFixture, runtime.ExecuteFunc) {
	t.Helper()
	f := saveFixture(t, map[string]any{}, append([]*unstructured.Unstructured{certControlPlane(2, "")}, states...)...)
	_, exec, err := f.certPlan(t, certInput(services, extra...))
	require.NoError(t, err)
	return f, exec
}

// TestRotateCertificatesNoWait asserts --wait=false returns once the update
// is accepted: the request text and data with the services, no phase, no read
// after the update.
func TestRotateCertificatesNoWait(t *testing.T) {
	t.Parallel()
	f, exec := certWaitingFixture(t, nil, []string{"etcd"}, "wait", "false")
	before := f.local.requestsOf("GET ")
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "cluster/prod certificate rotation requested\n", res.Text)
	assert.Equal(t, map[string]any{
		"cluster": "prod", "namespace": "fleet-default", "clusterId": "c-m-prod1",
		"field": "spec.rkeConfig.rotateCertificates", "generation": int64(3), "waited": false, "written": true,
		"services": []any{"etcd"},
	}, dataOf(t, res))
	assert.Equal(t, before, f.local.requestsOf("GET "), "no read after the update")
	assert.Empty(t, res.Warnings)
}

// TestRotateCertificatesEveryServiceDataIsAnEmptyList asserts the data of a
// rotation of every service has an empty list of services, never null.
func TestRotateCertificatesEveryServiceDataIsAnEmptyList(t *testing.T) {
	t.Parallel()
	_, exec := certWaitingFixture(t, nil, nil, "wait", "false")
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []any{}, dataOf(t, res)["services"])
}

// TestRotateCertificatesWaitEndsOnTheWrittenGeneration asserts every state of
// the wait has one end: it goes on while the status copy is absent or lags,
// whatever the Ready condition says, and ends when the status copy equals the
// generation written, with no phase in the data.
func TestRotateCertificatesWaitEndsOnTheWrittenGeneration(t *testing.T) {
	t.Parallel()
	done := certControlPlane(3, "")
	rows := map[string][]*unstructured.Unstructured{
		"done at once":                   {done},
		"status copy absent":             {certControlPlane(-1, ""), done},
		"status copy lagging":            {certControlPlane(2, ""), done},
		"status copy lagging, not ready": {certControlPlane(2, "waiting for node n1"), certControlPlane(2, "restarting"), done},
		"an earlier number":              {certControlPlane(1, ""), done},
	}
	for name, states := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, exec := certWaitingFixture(t, states, nil)
			res, err := exec(t.Context())
			require.NoError(t, err)
			assert.Equal(t, "cluster/prod certificates rotated\n", res.Text)
			data := dataOf(t, res)
			assert.Equal(t, true, data["waited"])
			assert.Equal(t, true, data["written"])
			assert.Equal(t, int64(3), data["generation"])
			assert.NotContains(t, data, "phase")
			assert.Equal(t, 1+len(states), f.local.requestsOf("GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")))
		})
	}
}

// TestRotateCertificatesWaitEndsWhenTheRequestIsReplaced asserts a status
// copy of a later generation than the one written ends the wait at once with
// a committed error that names no phase.
func TestRotateCertificatesWaitEndsWhenTheRequestIsReplaced(t *testing.T) {
	t.Parallel()
	later := func(state string) string {
		return "certificate rotation of cluster prod: Rancher reports generation 4 of the request, later than generation 3, which this run waits for; last state: " + state +
			"; the certificate rotation this run asked for may not have been taken"
	}
	rows := map[string]struct {
		state *unstructured.Unstructured
		want  string
	}{
		"ready":     {certControlPlane(4, ""), later("Rancher reports certificate rotation generation 4; this run waits for generation 3")},
		"not ready": {certControlPlane(4, "restarting"), later("Rancher reports certificate rotation generation 4; this run waits for generation 3, restarting")},
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, exec := certWaitingFixture(t, []*unstructured.Unstructured{tc.state, certControlPlane(3, "")}, nil)
			_, err := exec(t.Context())
			checkCommitted(t, err, tc.want, certRecovery)
			assert.Equal(t, 2, f.local.requestsOf("GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")), "no read after the end")
		})
	}
}

// TestRotateCertificatesWaitEnds asserts the other ends are committed errors:
// a timeout that names the generation Rancher reports and the Ready message, a
// stopped command and a provisioning Cluster that was deleted; the recovery
// has the services typed.
func TestRotateCertificatesWaitEnds(t *testing.T) {
	t.Parallel()
	recovery := clierr.NewCommand("cluster rotate-certificates").Arg("prod").FlagValue("--service", "etcd").FlagValue("--service", "kubelet").Flag("--dry-run").Field()
	services := []string{"etcd", "kubelet"}
	t.Run("timeout names the generation and the Ready message", func(t *testing.T) {
		t.Parallel()
		_, exec := certWaitingFixture(t, []*unstructured.Unstructured{certControlPlane(2, "waiting for node n1")}, services, "timeout", "1s")
		_, err := exec(t.Context())
		ce := asCode(t, err)
		assert.Equal(t, recovery, ce.Hint)
		assert.Contains(t, ce.Message, "timed out after 1s waiting for the certificate rotation of cluster prod; it was requested and goes on; last state: Rancher reports certificate rotation generation 2; this run waits for generation 3, waiting for node n1; to wait again")
		assert.NotContains(t, ce.Message, "phase")
	})
	t.Run("timeout with no Ready message", func(t *testing.T) {
		t.Parallel()
		_, exec := certWaitingFixture(t, []*unstructured.Unstructured{certControlPlane(-1, "")}, services, "timeout", "1s")
		_, err := exec(t.Context())
		require.ErrorContains(t, err, "last state: Rancher reports certificate rotation generation 0; this run waits for generation 3; to wait again")
	})
	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		_, exec := certWaitingFixture(t, []*unstructured.Unstructured{certControlPlane(2, "")}, services)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(50*time.Millisecond, cancel)
		_, err := exec(ctx)
		checkCommitted(t, err, "stopped waiting for the certificate rotation of cluster prod; it was requested and goes on", recovery)
	})
	t.Run("deleted", func(t *testing.T) {
		t.Parallel()
		f, exec := certWaitingFixture(t, []*unstructured.Unstructured{certControlPlane(2, "")}, services)
		f.local.errSeq["GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")] = []error{clierr.New(clierr.CodeNotFound, "gone")}
		_, err := exec(t.Context())
		checkCommitted(t, err, "cluster prod was deleted during the wait", clierr.NewCommand("get provisioning-clusters").Field())
	})
}

// TestRotateCertificatesWaitRefusedRead asserts a 403 on the RKEControlPlane
// during the wait ends it with exit 0, the request text, waited false and a
// warning.
func TestRotateCertificatesWaitRefusedRead(t *testing.T) {
	t.Parallel()
	f, exec := certWaitingFixture(t, []*unstructured.Unstructured{certControlPlane(2, "")}, nil)
	f.local.errSeq["GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")] = []error{clierr.New(clierr.CodeRBAC, "forbidden")}
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "cluster/prod certificate rotation requested\n", res.Text)
	assert.Equal(t, false, dataOf(t, res)["waited"])
	assert.Equal(t, []string{"your access to the RKEControlPlane of cluster prod ended after the certificate rotation request; the certificate rotation was requested and not confirmed"}, res.Warnings)
}

// TestRotateCertificatesWaitingRunWaits asserts a run while its own rotation
// is in progress waits on the generation read and reports it changed nothing.
func TestRotateCertificatesWaitingRunWaits(t *testing.T) {
	t.Parallel()
	f := saveFixture(t, certRequest(3, "etcd"), certControlPlane(2, ""), certControlPlane(3, ""))
	_, exec, err := f.certPlan(t, certInput([]string{"etcd"}))
	require.NoError(t, err)
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "cluster/prod changed nothing; waiting for the certificate rotation already requested\ncluster/prod certificates rotated\n", res.Text)
	data := dataOf(t, res)
	assert.Equal(t, false, data["written"])
	assert.Equal(t, true, data["waited"])
	assert.Equal(t, int64(3), data["generation"])
	assert.Equal(t, []any{"etcd"}, data["services"])
}

// TestRotateCertificatesNeverReadsASecret asserts the Plan and the wait send
// no request for a Secret, for a cluster whose spec.rkeConfig.etcd.s3 names a
// cloud credential.
func TestRotateCertificatesNeverReadsASecret(t *testing.T) {
	t.Parallel()
	rke := map[string]any{"etcd": map[string]any{"s3": map[string]any{"bucket": "b", "cloudCredentialName": "cattle-global-data:cc-1"}}}
	f := saveFixture(t, rke, certControlPlane(2, ""), certControlPlane(3, ""))
	_, exec, err := f.certPlan(t, certInput(nil))
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	for _, request := range f.local.requests {
		assert.NotContains(t, request, "secrets")
	}
}
