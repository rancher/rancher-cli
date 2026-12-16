package provisioning

import (
	"context"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// keysNow is the clock of the rotation tests: a day after the newest etcd
// snapshot of keysSnapshots, less a minute.
var keysNow = time.Date(2026, 12, 10, 9, 59, 0, 0, time.UTC)

const keysTaken = "2026-12-09T10:00:00Z"

// keyControlPlane is an RKEControlPlane whose status copy of the encryption
// key rotation is at the generation, absent when it is negative, with the
// phase and a Ready condition: True, or False with the message when there is
// one.
func keyControlPlane(generation int64, phase, message string) *unstructured.Unstructured {
	status := map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	if generation >= 0 {
		status["rotateEncryptionKeys"] = map[string]any{"generation": generation}
	}
	if phase != "" {
		status["rotateEncryptionKeysPhase"] = phase
	}
	if message != "" {
		status["conditions"] = []any{map[string]any{"type": "Ready", "status": "False", "reason": "Waiting", "message": message}}
	}
	return &unstructured.Unstructured{Object: map[string]any{"status": status}}
}

func keyRequest(generation int64) map[string]any {
	return map[string]any{"rotateEncryptionKeys": map[string]any{"generation": generation}}
}

// keysFixture is saveFixture with an etcd snapshot of the cluster taken at
// keysTaken.
func keysFixture(t *testing.T, rke map[string]any, states ...*unstructured.Unstructured) *upgradeFixture {
	t.Helper()
	if len(states) == 0 {
		states = []*unstructured.Unstructured{keyControlPlane(-1, "", "")}
	}
	f := saveFixture(t, rke, states...)
	f.local.putList(etcdSnapshotRow.GVR, "fleet-default", []unstructured.Unstructured{
		snapshotRecordOf("snap-old", "prod", "n1", "successful", "2026-12-01T10:00:00Z"),
		snapshotRecordOf("snap-new", "prod", "n1", "successful", keysTaken),
		snapshotRecordOf("other", "elsewhere", "n9", "successful", "2026-12-09T11:00:00Z"),
	})
	return f
}

func (f *upgradeFixture) keysPlan(t *testing.T, in mcInput) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	cmd := NewRotateEncryptionKeys(f.factory, fakeRootFactory{rc: classifiedRoot{srv: f.srv}}).(*rotateEncryptionKeysCmd)
	cmd.now = func() time.Time { return keysNow }
	return cmd.Plan(t.Context(), in)
}

// keysField returns spec.rkeConfig.rotateEncryptionKeys of an object.
func keysField(obj *unstructured.Unstructured) (map[string]any, bool) {
	v, found, _ := unstructured.NestedMap(obj.Object, "spec", "rkeConfig", "rotateEncryptionKeys")
	return v, found
}

var keysRecovery = clierr.NewCommand("cluster rotate-encryption-keys").Arg("prod").Flag("--dry-run").Field()

const (
	keysDryRunWarning = "the server-side dry-run checks the request; it does not run the encryption key rotation"
	keysWarning       = "Rancher creates a new secrets encryption key on a control plane node and re-encrypts every Secret with it, restarting the Kubernetes server on each etcd and control plane node, one node at a time, after each of the Prepare, Rotate and Reencrypt phases; Rancher pauses changes to the cluster's machines until the rotation ends; a rotation cannot be undone, and Rancher asks for an etcd restore when it fails: changes made after the newest etcd snapshot"
)

// TestRotateEncryptionKeysDescribe asserts the surface shape: a destructive
// mutating command with the cluster argument and no --service.
func TestRotateEncryptionKeysDescribe(t *testing.T) {
	t.Parallel()
	d := NewRotateEncryptionKeys(nil, nil).Describe()
	assert.Equal(t, "cluster rotate-encryption-keys", d.Name)
	assert.Equal(t, runtime.Mutating, d.CommandType)
	assert.Equal(t, "true", d.Destructive)
	assert.True(t, d.Auth)
	for _, flag := range d.Flags {
		assert.NotEqual(t, "service", flag.Name)
	}
}

// TestRotateEncryptionKeysFlagRefusalsMakeNoRequest asserts --wait=false with
// --timeout and a bad --timeout are refused before any request.
func TestRotateEncryptionKeysFlagRefusalsMakeNoRequest(t *testing.T) {
	t.Parallel()
	rows := map[string]struct {
		in   mcInput
		want string
	}{
		"no wait with timeout": {saveInput("wait", "false", "timeout", "5m"), "--wait=false conflicts with --timeout; remove one"},
		"unparsable timeout":   {saveInput("timeout", "soon"), "soon"},
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := keysFixture(t, map[string]any{})
			_, _, err := f.keysPlan(t, tc.in)
			ce := asCode(t, err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Message, tc.want)
			assert.Empty(t, f.local.requests)
		})
	}
}

// TestRotateEncryptionKeysPreview asserts the preview: a server-side dry-run
// of an update that is not reversible, one diff entry, the two common
// warnings and the key warning with the newest etcd snapshot, and one
// dry-run PUT after the list of etcd snapshots.
func TestRotateEncryptionKeysPreview(t *testing.T) {
	t.Parallel()
	f := keysFixture(t, map[string]any{})
	eff, exec, err := f.keysPlan(t, saveInput())
	require.NoError(t, err)
	require.NotNil(t, exec)
	assert.Equal(t, safety.PreviewServerDryRun, eff.PreviewSource)
	assert.Equal(t, safety.ActionUpdate, eff.Action)
	assert.False(t, eff.Reversible)
	assert.True(t, eff.Destructive)
	assert.True(t, eff.ConflictDetection)
	assert.Equal(t, "7", eff.ResourceVersion)
	require.Len(t, eff.Diff, 1)
	assert.Contains(t, eff.Diff[0].Path, "rotateEncryptionKeys")
	assert.Equal(t, []string{
		keysDryRunWarning, oneAtATimeNotice,
		keysWarning + " (snap-new, taken " + keysTaken + ") cannot be restored then",
	}, eff.Warnings)
	assert.Equal(t, []string{
		"GET clusters/fleet-default/prod",
		"GET rkecontrolplanes/fleet-default/prod",
		"LIST etcdsnapshots/fleet-default/",
		"PUT clusters/fleet-default/prod",
	}, f.local.requests)
	require.Len(t, f.local.updates, 1)
	assert.True(t, f.local.updates[0].dryRun)
	assert.Empty(t, f.downstream.requests)
}

// TestRotateEncryptionKeysSnapshotRule asserts the rule for the etcd
// snapshots: none of the cluster is a refusal with the save command as the
// hint and no dry-run, a snapshot of any status counts, one a day old or more
// is a warning with its age in days, a list that fails is a warning and the run
// goes on.
func TestRotateEncryptionKeysSnapshotRule(t *testing.T) {
	t.Parallel()
	const noSnapshot = "cluster prod has no etcd snapshot; take one and rotate the keys once it has completed, to be able to restore the cluster if rotation fails"
	rows := []struct {
		name     string
		records  []unstructured.Unstructured
		listErr  error
		refused  bool
		warnings []string
	}{
		{"none", nil, nil, true, nil},
		{"only of another cluster", []unstructured.Unstructured{snapshotRecordOf("x", "elsewhere", "n1", "successful", keysTaken)}, nil, true, nil},
		{"fresh", []unstructured.Unstructured{snapshotRecordOf("s", "prod", "n1", "successful", "2026-12-09T10:00:00Z")}, nil, false, nil},
		{"failed snapshot counts", []unstructured.Unstructured{snapshotRecordOf("s", "prod", "n1", "failed", "2026-12-09T10:00:00Z")}, nil, false, nil},
		{"a day old", []unstructured.Unstructured{snapshotRecordOf("s", "prod", "n1", "successful", "2026-12-09T09:00:00Z")}, nil, false,
			[]string{"the newest etcd snapshot of cluster prod is 1 day old; changes made since then cannot be restored if rotation fails"}},
		{"three days old, an older one ignored", []unstructured.Unstructured{
			snapshotRecordOf("old", "prod", "n1", "successful", "2026-11-01T10:00:00Z"), snapshotRecordOf("s", "prod", "n1", "successful", "2026-12-06T09:00:00Z")}, nil, false,
			[]string{"the newest etcd snapshot of cluster prod is 4 days old; changes made since then cannot be restored if rotation fails"}},
		{"no time", []unstructured.Unstructured{snapshotRecordOf("s", "prod", "n1", "successful", "")}, nil, false, nil},
		{"list fails", nil, clierr.New(clierr.CodeGeneric, "boom"), false,
			[]string{"cannot list the etcd snapshots of cluster prod (GENERIC); the command did not check that the cluster has an etcd snapshot"}},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := saveFixture(t, map[string]any{}, keyControlPlane(-1, "", ""))
			f.local.putList(etcdSnapshotRow.GVR, "fleet-default", tc.records)
			if tc.listErr != nil {
				f.local.errs["LIST "+objKey(etcdSnapshotRow.GVR, "fleet-default", "")] = tc.listErr
			}
			eff, _, err := f.keysPlan(t, saveInput())
			if tc.refused {
				ce := asCode(t, err)
				assert.Equal(t, clierr.CodeGeneric, ce.Code)
				assert.False(t, ce.Retryable)
				assert.Equal(t, noSnapshot, ce.Message)
				assert.Equal(t, saveRecovery, ce.Hint)
				assert.Empty(t, f.local.updates, "no dry-run")
				return
			}
			require.NoError(t, err)
			require.Len(t, f.local.updates, 1)
			require.GreaterOrEqual(t, len(eff.Warnings), 3)
			if middle := eff.Warnings[2 : len(eff.Warnings)-1]; len(tc.warnings) == 0 {
				assert.Empty(t, middle)
			} else {
				assert.Equal(t, tc.warnings, middle)
			}
			assert.Contains(t, eff.Warnings[len(eff.Warnings)-1], keysWarning)
		})
	}
}

// TestRotateEncryptionKeysWarningWithTheListUnread asserts the key warning
// leaves out the parenthesis with the snapshot when the list was not read.
func TestRotateEncryptionKeysWarningWithTheListUnread(t *testing.T) {
	t.Parallel()
	f := saveFixture(t, map[string]any{}, keyControlPlane(-1, "", ""))
	f.local.errs["LIST "+objKey(etcdSnapshotRow.GVR, "fleet-default", "")] = clierr.New(clierr.CodeGeneric, "boom")
	eff, _, err := f.keysPlan(t, saveInput())
	require.NoError(t, err)
	assert.Equal(t, keysWarning+" cannot be restored then", eff.Warnings[3])
}

// TestRotateEncryptionKeysListsThroughSteveAfterForbidden asserts a list that
// the Kubernetes API refuses with 403 is read again through Steve as the
// caller.
func TestRotateEncryptionKeysListsThroughSteveAfterForbidden(t *testing.T) {
	t.Parallel()
	f := saveFixture(t, map[string]any{}, keyControlPlane(-1, "", ""))
	f.local.errs["LIST "+objKey(etcdSnapshotRow.GVR, "fleet-default", "")] = snapshotListResponse(http.StatusForbidden)
	f.steve.setSnapshots("fleet-default", []unstructured.Unstructured{snapshotRecordOf("s", "prod", "n1", "successful", keysTaken)})
	eff, _, err := f.keysPlan(t, saveInput())
	require.NoError(t, err)
	assert.Equal(t, keysWarning+" (s, taken "+keysTaken+") cannot be restored then", eff.Warnings[2])
	assert.Equal(t, 1, f.steve.snapshotRequests())
}

// TestRotateEncryptionKeysReadyWarning asserts a RKEControlPlane whose Ready
// condition is not True gets a warning that Rancher starts the rotation only
// once it is, with the status and the message; a Ready condition that is True
// gets none.
func TestRotateEncryptionKeysReadyWarning(t *testing.T) {
	t.Parallel()
	ready := func(status, message string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": status, "message": message}}}}}
	}
	rows := []struct {
		name string
		cp   *unstructured.Unstructured
		want string
	}{
		{"false with a message", ready("False", "waiting for node n1"), "Rancher starts the rotation only once the RKEControlPlane of cluster prod reports Ready (condition Ready is False: waiting for node n1)"},
		{"unknown with no message", ready("Unknown", ""), "Rancher starts the rotation only once the RKEControlPlane of cluster prod reports Ready (condition Ready is Unknown)"},
		{"no Ready condition", &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{}}}, "Rancher starts the rotation only once the RKEControlPlane of cluster prod reports Ready (it reports no Ready condition)"},
		{"true", ready("True", ""), ""},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := keysFixture(t, map[string]any{}, tc.cp)
			eff, _, err := f.keysPlan(t, saveInput())
			require.NoError(t, err)
			if tc.want == "" {
				assert.Len(t, eff.Warnings, 3)
				return
			}
			require.Len(t, eff.Warnings, 4)
			assert.Equal(t, tc.want, eff.Warnings[3])
		})
	}
}

// TestRotateEncryptionKeysBodyChangesOnlyTheOperationField asserts the
// dry-run and the real PUT have the object as read with only
// spec.rkeConfig.rotateEncryptionKeys set to the next generation, whatever
// else the cluster carries, and that rotateCertificates is never set.
func TestRotateEncryptionKeysBodyChangesOnlyTheOperationField(t *testing.T) {
	t.Parallel()
	done := map[string]any{"rotateEncryptionKeys": gen(2), "rotateEncryptionKeysPhase": "Done"}
	rows := map[string]struct {
		rke map[string]any
	}{
		"empty rkeConfig": {map[string]any{}},
		"with s3":         {map[string]any{"etcd": map[string]any{"s3": map[string]any{"bucket": "b", "cloudCredentialName": "cc"}}}},
		"fields of other operations": {map[string]any{
			"rotateCertificates":  map[string]any{"generation": int64(2), "services": []any{"etcd"}},
			"etcdSnapshotRestore": map[string]any{"name": "old", "generation": int64(1), "restoreRKEConfig": "none"},
			"machinePools":        []any{map[string]any{"name": "pool1", "quantity": int64(3)}},
		}},
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			status := map[string]any{"certificateRotationGeneration": int64(2), "etcdSnapshotRestore": map[string]any{"name": "old", "generation": int64(1), "restoreRKEConfig": "none"}, "etcdSnapshotRestorePhase": phaseFinished}
			maps.Copy(status, done)
			f := keysFixture(t, tc.rke, &unstructured.Unstructured{Object: map[string]any{"status": status}})
			read := provisionedObject("v1.31.4+rke2r1", tc.rke)
			_, exec, err := f.keysPlan(t, saveInput("wait", "false"))
			require.NoError(t, err)
			_, err = exec(t.Context())
			require.NoError(t, err)
			require.Len(t, f.local.updates, 2)
			for i, update := range f.local.updates {
				assert.Equal(t, i == 0, update.dryRun)
				field, found := keysField(update.obj)
				require.True(t, found)
				assert.Equal(t, map[string]any{"generation": int64(3)}, field, "only the generation")
				want := read.DeepCopy()
				unstructured.RemoveNestedField(want.Object, "spec", "rkeConfig", "rotateEncryptionKeys")
				unstructured.RemoveNestedField(update.obj.Object, "spec", "rkeConfig", "rotateEncryptionKeys")
				assert.Equal(t, want.Object, update.obj.Object, "everything else is as read")
			}
		})
	}
}

// TestRotateEncryptionKeysGeneration asserts the generation written is one
// more than the higher of the request's and the status copy's, an absent one
// counting as 0, and the request's plus one when the RKEControlPlane cannot be
// read.
func TestRotateEncryptionKeysGeneration(t *testing.T) {
	t.Parallel()
	forbidden := clierr.New(clierr.CodeRBAC, "forbidden")
	rows := []struct {
		name  string
		rke   map[string]any
		cp    *unstructured.Unstructured
		cpErr error
		want  int64
	}{
		{"nothing written, no status copy", map[string]any{}, keyControlPlane(-1, "", ""), nil, 1},
		{"nothing written, status copy 2", map[string]any{}, keyControlPlane(2, "Done", ""), nil, 3},
		{"nothing written, status copy 3", map[string]any{}, keyControlPlane(3, "Done", ""), nil, 4},
		{"nothing written, status copy 5", map[string]any{}, keyControlPlane(5, "Done", ""), nil, 6},
		{"request 3 done", keyRequest(3), keyControlPlane(3, "Done", ""), nil, 4},
		{"request 3 failed", keyRequest(3), keyControlPlane(3, phaseFailed, ""), nil, 4},
		{"RKEControlPlane forbidden, nothing written", map[string]any{}, nil, forbidden, 1},
		{"RKEControlPlane forbidden, request 3", keyRequest(3), nil, forbidden, 4},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := keysFixture(t, tc.rke)
			if tc.cpErr != nil {
				f.local.errs["GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")] = tc.cpErr
			} else {
				f.local.put(rkeControlPlaneGVR, "fleet-default", "prod", tc.cp)
			}
			_, _, err := f.keysPlan(t, saveInput())
			require.NoError(t, err)
			require.Len(t, f.local.updates, 1)
			field, _ := keysField(f.local.updates[0].obj)
			assert.Equal(t, tc.want, field["generation"])
		})
	}
}

// TestRotateEncryptionKeysRefusesAnotherRunningOperation asserts the command
// refuses while any operation but its own is in progress, with the hint of
// the operation's command, and sends no dry-run and no list of snapshots.
func TestRotateEncryptionKeysRefusesAnotherRunningOperation(t *testing.T) {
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
		{"certificate rotation", certRequest(1, "etcd"), map[string]any{}, "a certificate rotation", clierr.NewCommand("cluster rotate-certificates").Arg("prod").FlagValue("--service", "etcd").Flag("--dry-run").Field()},
		{"upgrade", map[string]any{}, map[string]any{"appliedSpec": map[string]any{"kubernetesVersion": "v1.30.4+rke2r1"}}, "a Kubernetes upgrade", clierr.NewCommand("cluster upgrade").Arg("prod").FlagValue("--k8s-version", "v1.31.4+rke2r1").Flag("--dry-run").Field()},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := keysFixture(t, tc.rke, &unstructured.Unstructured{Object: map[string]any{"status": tc.status}})
			_, _, err := f.keysPlan(t, saveInput())
			ce := asCode(t, err)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.Contains(t, ce.Message, "cluster prod has "+tc.running+" in progress")
			assert.Equal(t, tc.hint, ce.Hint)
			assert.Empty(t, f.local.updates, "no dry-run")
			assert.Zero(t, f.local.requestsOf("LIST "), "no list of etcd snapshots")
		})
	}
}

// TestRotateEncryptionKeysWaitingRun asserts a run while its own rotation is
// in progress, in every phase, writes the object as read, previews no change,
// lists no etcd snapshots and checks no readiness, and reports that it changed
// nothing.
func TestRotateEncryptionKeysWaitingRun(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		cp    *unstructured.Unstructured
		phase string
	}{
		{"status copy absent", keyControlPlane(-1, "", ""), notStartedPhase},
		{"status copy earlier", keyControlPlane(2, "Done", ""), "Done"},
		{"status copy later", keyControlPlane(5, "Done", ""), "Done"},
		{"copy equal, no phase", keyControlPlane(3, "", ""), notStartedPhase},
		{"prepare", keyControlPlane(3, "Prepare", ""), "Prepare"},
		{"rotate", keyControlPlane(3, "Rotate", ""), "Rotate"},
		{"reencrypt", keyControlPlane(3, "Reencrypt", ""), "Reencrypt"},
		{"post reencrypt restart", keyControlPlane(3, "PostReencryptRestart", ""), "PostReencryptRestart"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := keysFixture(t, keyRequest(3), tc.cp)
			f.steve.set(managementWith("rke2", condition("Connected", "False", "agent offline")))
			read := provisionedObject("v1.31.4+rke2r1", keyRequest(3))
			eff, exec, err := f.keysPlan(t, saveInput("wait", "false"))
			require.NoError(t, err)
			assert.Empty(t, eff.Diff)
			assert.Equal(t, []string{
				keysDryRunWarning, oneAtATimeNotice,
				"an encryption key rotation of cluster prod is in progress (phase " + tc.phase + "): nothing changes; the command does not wait for it",
			}, eff.Warnings)
			res, err := exec(t.Context())
			require.NoError(t, err)
			require.Len(t, f.local.updates, 2)
			for _, update := range f.local.updates {
				assert.Equal(t, read.Object, update.obj.Object, "the object as read")
			}
			assert.Equal(t, "cluster/prod changed nothing; the encryption key rotation already requested is in progress\n", res.Text)
			data := dataOf(t, res)
			assert.Equal(t, false, data["written"])
			assert.Equal(t, false, data["waited"])
			assert.Equal(t, int64(3), data["generation"])
			assert.Zero(t, f.local.requestsOf("LIST "), "no list of etcd snapshots")
		})
	}
}

// TestRotateEncryptionKeysEndedRotationIsRequestedAgain asserts a rotation
// that is Done or Failed is not in progress: the command writes the next
// generation.
func TestRotateEncryptionKeysEndedRotationIsRequestedAgain(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"Done", phaseFailed} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			f := keysFixture(t, keyRequest(3), keyControlPlane(3, phase, ""))
			eff, _, err := f.keysPlan(t, saveInput())
			require.NoError(t, err)
			require.Len(t, f.local.updates, 1)
			field, _ := keysField(f.local.updates[0].obj)
			assert.Equal(t, map[string]any{"generation": int64(4)}, field)
			assert.NotEmpty(t, eff.Diff)
		})
	}
}

// TestRotateEncryptionKeysRefusesAClusterWithNoRKEConfig asserts the cluster
// kinds that have no spec.rkeConfig are refused with the rotation's own
// texts and no dry-run, and no list of etcd snapshots; a custom cluster with
// an empty spec.rkeConfig is accepted.
func TestRotateEncryptionKeysRefusesAClusterWithNoRKEConfig(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name    string
		driver  string
		localID bool
		want    string
	}{
		{"local", "rke2", true, "this CLI does not rotate the encryption keys of the local cluster"},
		{"EKS", "EKS", false, "Rancher rotates encryption keys only on RKE2 and K3s clusters; cluster prod has driver EKS"},
		{"empty driver", "", false, "Rancher has not detected the distribution of cluster prod yet; try again later"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUpgradeFixture(t)
			prov := provisionedObject("v1.31.4+rke2r1", nil)
			unstructured.RemoveNestedField(prov.Object, "spec", "rkeConfig")
			mgmt := managementWith(tc.driver, condition("Connected", "True", ""))
			if tc.localID {
				_ = unstructured.SetNestedField(prov.Object, "local", "status", "clusterName")
				mgmt.SetName("local")
			}
			f.local.put(provisioningClusterGVR, "fleet-default", "prod", prov)
			f.steve.set(mgmt)
			_, _, err := f.keysPlan(t, saveInput())
			ce := asCode(t, err)
			assert.Equal(t, tc.want, ce.Message)
			assert.Empty(t, f.local.updates)
			assert.Zero(t, f.local.requestsOf("LIST "))
		})
	}
	t.Run("custom cluster with an empty rkeConfig is accepted", func(t *testing.T) {
		t.Parallel()
		f := keysFixture(t, map[string]any{})
		_, _, err := f.keysPlan(t, saveInput())
		require.NoError(t, err)
	})
}

// TestRotateEncryptionKeysRefusesAClusterThatIsNotReady asserts a cluster that
// is not ready is refused when the run would write.
func TestRotateEncryptionKeysRefusesAClusterThatIsNotReady(t *testing.T) {
	t.Parallel()
	f := keysFixture(t, map[string]any{})
	f.steve.set(managementWith("rke2", condition("Connected", "False", "agent offline")))
	_, _, err := f.keysPlan(t, saveInput())
	assert.Contains(t, asCode(t, err).Message, "not ready")
	assert.Empty(t, f.local.updates)
}

// keysWaitingFixture serves a cluster whose rotation was last requested at
// generation 2 and is Done, which makes a run write generation 3; the
// RKEControlPlane then returns the given states to the wait.
func keysWaitingFixture(t *testing.T, states []*unstructured.Unstructured, extra ...string) (*upgradeFixture, runtime.ExecuteFunc) {
	t.Helper()
	f := keysFixture(t, map[string]any{}, append([]*unstructured.Unstructured{keyControlPlane(2, "Done", "")}, states...)...)
	_, exec, err := f.keysPlan(t, saveInput(extra...))
	require.NoError(t, err)
	return f, exec
}

// TestRotateEncryptionKeysNoWait asserts --wait=false returns once the update
// is accepted: the request text and data, no read after the update.
func TestRotateEncryptionKeysNoWait(t *testing.T) {
	t.Parallel()
	f, exec := keysWaitingFixture(t, nil, "wait", "false")
	before := f.local.requestsOf("GET ")
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "cluster/prod encryption key rotation requested\n", res.Text)
	assert.Equal(t, map[string]any{
		"cluster": "prod", "namespace": "fleet-default", "clusterId": "c-m-prod1",
		"field": "spec.rkeConfig.rotateEncryptionKeys", "generation": int64(3), "waited": false, "written": true,
	}, dataOf(t, res))
	assert.Equal(t, before, f.local.requestsOf("GET "))
	assert.Empty(t, res.Warnings)
}

// TestRotateEncryptionKeysWaitEndsOnTheWrittenGenerationBeingDone asserts the
// wait goes on while the status copy lags, is an earlier generation's Done or
// is in any phase before Done, and ends when the status copy equals the
// generation written and the phase is Done.
func TestRotateEncryptionKeysWaitEndsOnTheWrittenGenerationBeingDone(t *testing.T) {
	t.Parallel()
	done := keyControlPlane(3, "Done", "")
	rows := map[string][]*unstructured.Unstructured{
		"done at once":              {done},
		"status copy absent":        {keyControlPlane(-1, "", ""), done},
		"earlier generation's Done": {keyControlPlane(2, "Done", ""), done},
		"earlier generation failed": {keyControlPlane(2, phaseFailed, ""), done},
		"prepare":                   {keyControlPlane(3, "Prepare", ""), done},
		"post prepare restart":      {keyControlPlane(3, "PostPrepareRestart", ""), done},
		"rotate":                    {keyControlPlane(3, "Rotate", "waiting for node n1"), done},
		"post rotate restart":       {keyControlPlane(3, "PostRotateRestart", ""), done},
		"reencrypt":                 {keyControlPlane(3, "Reencrypt", ""), done},
		"post reencrypt restart":    {keyControlPlane(3, "PostReencryptRestart", ""), done},
		"empty phase":               {keyControlPlane(3, "", ""), done},
		"every phase in turn": {keyControlPlane(3, "Prepare", ""), keyControlPlane(3, "PostPrepareRestart", ""), keyControlPlane(3, "Rotate", ""),
			keyControlPlane(3, "PostRotateRestart", ""), keyControlPlane(3, "Reencrypt", ""), keyControlPlane(3, "PostReencryptRestart", ""), done},
	}
	for name, states := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, exec := keysWaitingFixture(t, states)
			res, err := exec(t.Context())
			require.NoError(t, err)
			assert.Equal(t, "cluster/prod encryption keys rotated\n", res.Text)
			data := dataOf(t, res)
			assert.Equal(t, true, data["waited"])
			assert.Equal(t, "Done", data["phase"])
			assert.Equal(t, 1+len(states), f.local.requestsOf("GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")))
		})
	}
}

// TestRotateEncryptionKeysWaitFailed asserts a phase Failed of the generation
// written ends the wait with the Ready condition's message, and a Failed phase
// of an earlier generation does not.
func TestRotateEncryptionKeysWaitFailed(t *testing.T) {
	t.Parallel()
	rows := map[string]struct {
		state *unstructured.Unstructured
		want  string
	}{
		"with a message": {keyControlPlane(3, phaseFailed, "encryption key rotation failed, please perform an etcd restore"),
			"encryption key rotation of cluster prod failed: Waiting: encryption key rotation failed, please perform an etcd restore"},
		"with no message": {keyControlPlane(3, phaseFailed, ""), "encryption key rotation of cluster prod failed: Rancher reported no message"},
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, exec := keysWaitingFixture(t, []*unstructured.Unstructured{tc.state})
			_, err := exec(t.Context())
			checkCommitted(t, err, tc.want, keysRecovery)
		})
	}
}

// TestRotateEncryptionKeysWaitEndsWhenTheRequestIsReplaced asserts a status
// copy of a later generation ends the wait at once with a committed error.
func TestRotateEncryptionKeysWaitEndsWhenTheRequestIsReplaced(t *testing.T) {
	t.Parallel()
	f, exec := keysWaitingFixture(t, []*unstructured.Unstructured{keyControlPlane(4, "Rotate", ""), keyControlPlane(3, "Done", "")})
	_, err := exec(t.Context())
	checkCommitted(t, err, "encryption key rotation of cluster prod: Rancher reports generation 4 of the request, later than generation 3, which this run waits for; last state: Rotate; the encryption key rotation this run asked for may not have been taken", keysRecovery)
	assert.Equal(t, 2, f.local.requestsOf("GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")))
}

// TestRotateEncryptionKeysWaitEnds asserts the other ends are committed
// errors: a timeout naming the last phase and the Ready message, a stopped
// command and a provisioning Cluster that was deleted; a 403 on the
// RKEControlPlane ends with exit 0 and a warning.
func TestRotateEncryptionKeysWaitEnds(t *testing.T) {
	t.Parallel()
	t.Run("timeout names the phase and the Ready message", func(t *testing.T) {
		t.Parallel()
		_, exec := keysWaitingFixture(t, []*unstructured.Unstructured{keyControlPlane(3, "Rotate", "waiting for node n1")}, "timeout", "1s")
		_, err := exec(t.Context())
		ce := asCode(t, err)
		assert.Equal(t, keysRecovery, ce.Hint)
		assert.Contains(t, ce.Message, "timed out after 1s waiting for the encryption key rotation of cluster prod; it was requested and goes on; last state: Rotate, waiting for node n1; to wait again")
	})
	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		_, exec := keysWaitingFixture(t, []*unstructured.Unstructured{keyControlPlane(3, "Rotate", "")})
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(50*time.Millisecond, cancel)
		_, err := exec(ctx)
		checkCommitted(t, err, "stopped waiting for the encryption key rotation of cluster prod; it was requested and goes on", keysRecovery)
	})
	t.Run("deleted", func(t *testing.T) {
		t.Parallel()
		f, exec := keysWaitingFixture(t, []*unstructured.Unstructured{keyControlPlane(3, "Rotate", "")})
		f.local.errSeq["GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")] = []error{clierr.New(clierr.CodeNotFound, "gone")}
		_, err := exec(t.Context())
		checkCommitted(t, err, "cluster prod was deleted during the wait", clierr.NewCommand("get provisioning-clusters").Field())
	})
	t.Run("refused read", func(t *testing.T) {
		t.Parallel()
		f, exec := keysWaitingFixture(t, []*unstructured.Unstructured{keyControlPlane(3, "Rotate", "")})
		f.local.errSeq["GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")] = []error{clierr.New(clierr.CodeRBAC, "forbidden")}
		res, err := exec(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "cluster/prod encryption key rotation requested\n", res.Text)
		assert.Equal(t, false, dataOf(t, res)["waited"])
		assert.Equal(t, []string{"your access to the RKEControlPlane of cluster prod ended after the encryption key rotation request; the encryption key rotation was requested and not confirmed"}, res.Warnings)
	})
}

// TestRotateEncryptionKeysUnreadableControlPlaneDoesNotWait asserts a run
// with an RKEControlPlane that cannot be read writes, does not wait and says
// so.
func TestRotateEncryptionKeysUnreadableControlPlaneDoesNotWait(t *testing.T) {
	t.Parallel()
	f := keysFixture(t, map[string]any{})
	f.local.errs["GET "+objKey(rkeControlPlaneGVR, "fleet-default", "prod")] = clierr.New(clierr.CodeRBAC, "forbidden")
	_, exec, err := f.keysPlan(t, saveInput())
	require.NoError(t, err)
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, false, dataOf(t, res)["waited"])
	require.NotEmpty(t, res.Warnings)
	assert.Contains(t, res.Warnings[0], "cannot read the RKEControlPlane of cluster prod; the encryption key rotation was requested and this CLI cannot wait for it")
}

// TestRotateEncryptionKeysNeverReadsASecret asserts the Plan and the wait send
// no request for a Secret, for a cluster whose spec.rkeConfig.etcd.s3 names a
// cloud credential.
func TestRotateEncryptionKeysNeverReadsASecret(t *testing.T) {
	t.Parallel()
	rke := map[string]any{"etcd": map[string]any{"s3": map[string]any{"bucket": "b", "cloudCredentialName": "cattle-global-data:cc-1"}}}
	f := keysFixture(t, rke, keyControlPlane(2, "Done", ""), keyControlPlane(3, "Done", ""))
	_, exec, err := f.keysPlan(t, saveInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	for _, request := range f.local.requests {
		assert.NotContains(t, request, "secrets")
	}
}
