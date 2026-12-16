// rotateencryptionkeys.go implements `cluster rotate-encryption-keys
// <cluster>`: a rotation of the secrets encryption key of a provisioned RKE2
// or K3s cluster, requested the way the Rancher UI requests it, after the UI's
// check for an etcd snapshot, with a server-side dry-run preview and a wait
// until Rancher reports the rotation done.
package provisioning

import (
	"context"
	"fmt"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning/clusterops"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// encryptionKeyRotationOperation is the encryption key rotation as Rancher
// runs it: requested by spec.rkeConfig.rotateEncryptionKeys, copied into the
// status of the RKEControlPlane, with its phase in rotateEncryptionKeysPhase.
var encryptionKeyRotationOperation = day2Operation{
	kind:       clusterops.OperationEncryptionKeyRotation,
	field:      "rotateEncryptionKeys",
	phaseField: "rotateEncryptionKeysPhase",
	doneAt:     "Done",
	requested:  "encryption key rotation requested",
	done:       "encryption keys rotated",
}

type rotateEncryptionKeysCmd struct {
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
	// now is the clock of the one-day rule for the newest etcd snapshot.
	now func() time.Time
}

// NewRotateEncryptionKeys builds `cluster rotate-encryption-keys <cluster>`
// (mutating): rotates the secrets encryption key of a provisioned RKE2 or K3s
// cluster and waits until Rancher reports the rotation done.
func NewRotateEncryptionKeys(clients engine.ClusterClientFactory, roots engine.RootClientFactory) runtime.Command {
	return &rotateEncryptionKeysCmd{clients: clients, roots: roots, now: time.Now}
}

func (rotateEncryptionKeysCmd) Describe() runtime.Descriptor {
	flags := []runtime.ArgSpec{clusterNamespaceFlag()}
	flags = append(flags, clusterWaitFlags()...)
	return runtime.Descriptor{
		Name:  "cluster rotate-encryption-keys",
		Usage: "Rotate the secrets encryption key of an RKE2 or K3s cluster",
		Desc: "Rotates the secrets encryption key of a provisioned cluster by writing the next generation of " +
			"spec.rkeConfig.rotateEncryptionKeys on its provisioning cluster, as the Rancher UI does, then waits until Rancher " +
			"reports the rotation done. Rancher creates a new key on a control plane node and re-encrypts every Secret with it, " +
			"restarting the Kubernetes server on each etcd and control plane node, one node at a time, after each of the Prepare, Rotate and Reencrypt phases. A rotation " +
			"cannot be undone, and when it fails Rancher asks for an etcd restore. The command refuses a cluster with no etcd " +
			"snapshot, as the Rancher UI does, and warns when the newest is a day old or more. It also refuses while another " +
			"operation is in progress on the cluster, because Rancher runs one operation at a time, and while the cluster is " +
			"not ready. Running the command again while its own rotation is in progress changes nothing and waits for that " +
			"rotation. --wait=false returns once the server accepts the request. Imported clusters, hosted clusters and the " +
			"local cluster are refused.",
		CommandType: runtime.Mutating,
		Args:        []runtime.ArgSpec{{Name: "cluster", Type: "string", Required: true, Desc: "provisioning cluster `name`"}},
		Flags:       flags,
		Examples: []string{
			"rancher cluster rotate-encryption-keys my-cluster --dry-run",
			"rancher cluster rotate-encryption-keys my-cluster --apply --yes",
		},
		Destructive: "true",
		Auth:        true,
		Shape:       runtime.ShapeText,
	}
}

var _ runtime.MutatingCommand = (*rotateEncryptionKeysCmd)(nil)

func (c *rotateEncryptionKeysCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	wait, err := readClusterWait(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	target, err := readDay2Target(ctx, c.clients, c.roots, in, encryptionKeyRotationOperation, day2Match{})
	if err != nil {
		return safety.Effect{}, nil, err
	}
	p := &day2Plan{op: encryptionKeyRotationOperation, target: target, wait: wait}
	if target.waiting {
		return p.buildEffect(ctx, []string{p.waitingRunWarning()}, nil)
	}

	var warnings []string
	newest := ""
	items, err := listEtcdSnapshots(ctx, target)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("cannot list the etcd snapshots of cluster %s (%s); the command did not check that the cluster has an etcd snapshot", target.name, clierr.From(err).Code))
	} else {
		own := make([]map[string]any, 0, len(items))
		for _, item := range items {
			own = append(own, item.Object)
		}
		age := clusterops.NewestSnapshotAge(own, target.name, c.now())
		if age.Count == 0 {
			return safety.Effect{}, nil, clierr.New(clierr.CodeGeneric, fmt.Sprintf(
				"cluster %s has no etcd snapshot; take one and rotate the keys once it has completed, to be able to restore the cluster if rotation fails", target.name)).
				WithHintCommand(saveEtcdSnapshotRecovery(target.name, target.ns))
		}
		newest = newestSnapshotText(own, target.name)
		if age.Dated && age.Days >= 1 {
			old := fmt.Sprintf("%d days old", age.Days)
			if age.Days == 1 {
				old = "1 day old"
			}
			warnings = append(warnings, fmt.Sprintf("the newest etcd snapshot of cluster %s is %s; changes made since then cannot be restored if rotation fails", target.name, old))
		}
	}
	warnings = append(warnings, rotateEncryptionKeysWarning(newest))
	if warning := notReadyControlPlaneWarning(target); warning != "" {
		warnings = append(warnings, warning)
	}
	return p.buildEffect(ctx, warnings, nil)
}

// rotateEncryptionKeysRecovery is the command that previews the request again:
// the same command with --dry-run, in the same namespace.
func rotateEncryptionKeysRecovery(name, ns string) clierr.Command {
	cmd := clierr.NewCommand("cluster rotate-encryption-keys").Arg(name)
	if ns != clusterNamespace {
		cmd = cmd.FlagValue("--namespace", ns)
	}
	return cmd.Flag("--dry-run")
}

// newestSnapshotText names the newest etcd snapshot of the cluster and when it
// was taken, as the parenthesis of the warning.
func newestSnapshotText(items []map[string]any, cluster string) string {
	var own []map[string]any
	for _, item := range items {
		if clusterops.SnapshotOfCluster(item, cluster) {
			own = append(own, item)
		}
	}
	clusterops.SortSnapshotsNewestFirst(own)
	name, _, _ := unstructured.NestedString(own[0], "metadata", "name")
	created, _, _ := unstructured.NestedString(own[0], "snapshotFile", "createdAt")
	if created == "" {
		return name
	}
	return fmt.Sprintf("%s, taken %s", name, created)
}

// rotateEncryptionKeysWarning says what Rancher does for the request. newest
// is the newest etcd snapshot, "" when the list was not read.
func rotateEncryptionKeysWarning(newest string) string {
	msg := "Rancher creates a new secrets encryption key on a control plane node and re-encrypts every Secret with it, " +
		"restarting the Kubernetes server on each etcd and control plane node, one node at a time, after each of the Prepare, Rotate and Reencrypt phases; " +
		"Rancher pauses changes to the cluster's machines until the rotation ends; a rotation cannot be undone, and Rancher asks " +
		"for an etcd restore when it fails: changes made after the newest etcd snapshot"
	if newest != "" {
		msg += " (" + newest + ")"
	}
	return msg + " cannot be restored then"
}

// notReadyControlPlaneWarning is the warning for an RKEControlPlane whose Ready
// condition is not True: Rancher starts the rotation only once it is. It is
// empty when the RKEControlPlane is Ready or could not be read.
func notReadyControlPlaneWarning(t *day2Target) string {
	if t.controlPlane == nil {
		return ""
	}
	found := false
	var status, message string
	engine.EachCondition(t.controlPlane.Object, func(typ, s, _, m string) bool {
		if typ != "Ready" {
			return true
		}
		found, status, message = true, s, m
		return false
	})
	state := "it reports no Ready condition"
	if found {
		if status == "True" {
			return ""
		}
		state = "condition Ready is " + status
		if message != "" {
			state += ": " + message
		}
	}
	return fmt.Sprintf("Rancher starts the rotation only once the RKEControlPlane of cluster %s reports Ready (%s)", t.name, state)
}
