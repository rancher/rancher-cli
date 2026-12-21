package k3k

import (
	"fmt"
	"maps"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The labels of the objects that create virtual-cluster creates on the host
// cluster tie each of them to its provisioning cluster: the Rancher cluster id
// (status.clusterName) and the uid (metadata.uid) of the provisioning cluster.
// delete virtual-cluster deletes a host object only when both labels equal the
// values of the provisioning cluster that it read, and create virtual-cluster
// keeps or replaces an existing host object only when they do.

// bindingKind is how an object compares with the labels of a provisioning
// cluster.
type bindingKind int

const (
	// bindingMatch: both labels equal the values.
	bindingMatch bindingKind = iota
	// bindingMissing: a label is missing, empty or has a value other than the
	// one that the provisioning cluster has.
	bindingMissing
	// bindingOtherUID: the id label equals the id and the uid label is another
	// value.
	bindingOtherUID
	// bindingNoID: the provisioning cluster has no Rancher cluster id; no object
	// can have its label.
	bindingNoID
)

// bindingResult is the outcome of checkBinding. haveUID is the value of the uid
// label of the object.
type bindingResult struct {
	kind    bindingKind
	haveUID string
}

func (r bindingResult) matches() bool { return r.kind == bindingMatch }

// checkBinding compares the labels of obj with the Rancher cluster id and the
// uid that the command read from the provisioning cluster. An empty id or an
// empty uid never matches. It compares the two labels with the values that it
// is given and nothing else.
func checkBinding(obj *unstructured.Unstructured, id, uid string) bindingResult {
	if id == "" {
		return bindingResult{kind: bindingNoID}
	}
	labels := obj.GetLabels()
	haveID, haveUID := labels[provisioning.LabelVirtualClusterID], labels[provisioning.LabelVirtualClusterUID]
	switch {
	case uid != "" && haveID == id && haveUID == uid:
		return bindingResult{kind: bindingMatch, haveUID: haveUID}
	case uid != "" && haveID == id && haveUID != "" && haveUID != uid:
		return bindingResult{kind: bindingOtherUID, haveUID: haveUID}
	}
	return bindingResult{kind: bindingMissing, haveUID: haveUID}
}

// bindingLabels is the two labels with the Rancher cluster id and the uid.
func bindingLabels(id, uid string) map[string]string {
	return map[string]string{
		provisioning.LabelVirtualClusterID:  id,
		provisioning.LabelVirtualClusterUID: uid,
	}
}

// withBindingLabels is a copy of obj with labels added to metadata.labels, and
// nothing else changed: the pod template of a Job has no labels of its own.
func withBindingLabels(obj *unstructured.Unstructured, labels map[string]string) *unstructured.Unstructured {
	out := obj.DeepCopy()
	merged := out.GetLabels()
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, labels)
	out.SetLabels(merged)
	return out
}

// binding is what create virtual-cluster knows of the two labels in one run:
// the Rancher cluster id and the uid that it read from an existing provisioning
// cluster, each empty when the run has not read it, and whether the run creates
// the provisioning cluster.
type binding struct {
	id, uid    string
	newCluster bool
}

// labels are the two labels for the preview bodies: the values that the run
// read, and the placeholders of provisioning for the values that it has not
// read. execute never uses them.
func (b binding) labels() map[string]string {
	id, uid := b.id, b.uid
	if id == "" {
		id = provisioning.PlaceholderRancherClusterID
	}
	if uid == "" {
		uid = provisioning.PlaceholderProvisioningClusterUID
	}
	return bindingLabels(id, uid)
}

// placeholders reports whether a preview body has a placeholder.
func (b binding) placeholders() bool { return b.newCluster || b.id == "" }

// matches reports whether obj, an object that exists, has the labels of the
// provisioning cluster that the run read. A run that creates the provisioning
// cluster has read none: no existing object matches.
func (b binding) matches(obj *unstructured.Unstructured) bool {
	return !b.newCluster && checkBinding(obj, b.id, b.uid).matches()
}

// refuseExisting is the CONFLICT of a run that finds an existing host object
// of kind key that does not have the labels of its provisioning cluster; nil
// when it has them. The command in the hint previews the delete of the
// object. Nothing was written.
func (b binding) refuseExisting(obj *unstructured.Unstructured, key string, t virtualTarget) error {
	if b.matches(obj) {
		return nil
	}
	vc := fmt.Sprintf("provisioning cluster %s/%s", provisioning.ClusterNamespace, t.name)
	subject := fmt.Sprintf("%s %s/%s exists on host cluster %s", hostKindText(key), obj.GetNamespace(), obj.GetName(), t.typed)
	var why string
	switch {
	case b.newCluster:
		why = fmt.Sprintf(", and this run creates %s; no object that exists now can have the labels %s and %s with the Rancher cluster id and the uid of that new cluster", vc, provisioning.LabelVirtualClusterID, provisioning.LabelVirtualClusterUID)
	case b.id == "":
		why = fmt.Sprintf(", and %s has no Rancher cluster id yet; no object can have its label %s", vc, provisioning.LabelVirtualClusterID)
	default:
		why = fmt.Sprintf(" and does not have the labels %s, the Rancher cluster id and the uid of %s", labelsText(b.id, b.uid), vc)
	}
	var msg string
	if key == "k3kcluster" {
		msg = clierr.Text(subject+why+"; nothing was written", clierr.Lead("; to import an existing k3k Cluster, run: "),
			clierr.NewCommand("create virtual-cluster").Arg(t.name).FlagValue("--cluster", t.typed).FlagValue("--"+flagFromK3kCluster, t.k3kClusterRef()).Flag("--dry-run"),
			"; the command in the hint previews its delete")
	} else {
		msg = subject + why + "; the command does not replace it; nothing was written; the command in the hint previews its delete"
	}
	return clierr.New(clierr.CodeConflict, msg).WithHintCommand(previewDeleteCommand(key, t.typed, obj.GetNamespace(), obj.GetName()))
}

// hostKindText is the kind of a host object as the messages write it.
func hostKindText(key string) string {
	switch key {
	case "job":
		return "Job"
	case "configmap":
		return "ConfigMap"
	case "secret":
		return "Secret"
	}
	return "k3k Cluster"
}

// previewDeleteCommand is the command that previews the delete of the host
// object of kind key (a row of the host kinds) with this namespace and name on
// the host cluster.
func previewDeleteCommand(key, cluster, namespace, name string) clierr.Command {
	var c clierr.Command
	switch key {
	case "job":
		c = clierr.NewCommand("delete job")
	case "configmap":
		c = clierr.NewCommand("delete configmap")
	case "secret":
		c = clierr.NewCommand("delete secret")
	default:
		c = clierr.NewCommand("delete k3k-cluster")
	}
	return c.Arg(name).FlagValue("--cluster", cluster).FlagValue("--namespace", namespace).Flag("--dry-run")
}

// labelsText writes the two labels with the values of the provisioning
// cluster.
func labelsText(id, uid string) string {
	return fmt.Sprintf("%s: %s and %s: %s", provisioning.LabelVirtualClusterID, id, provisioning.LabelVirtualClusterUID, uid)
}

// leftMessage is the message of a host object that delete virtual-cluster does
// not delete because its labels are not those of the provisioning cluster.
func leftMessage(res bindingResult, key, host, ns, name, vcName, id, uid string) string {
	object := fmt.Sprintf("%s %s/%s on host cluster %s", hostKindText(key), ns, name, host)
	command := previewDeleteCommand(key, host, ns, name)
	vc := fmt.Sprintf("provisioning cluster %s/%s", provisioning.ClusterNamespace, vcName)
	switch res.kind {
	case bindingNoID:
		return clierr.Text(fmt.Sprintf("%s has no Rancher cluster id yet; no host object can have its label %s, and the command does not delete %s", vc, provisioning.LabelVirtualClusterID, object),
			clierr.Lead("; to preview its delete, run: "), command)
	case bindingOtherUID:
		return clierr.Text(fmt.Sprintf("%s has the labels %s, and %s has this Rancher cluster id and the uid %s; the command does not delete it",
			object, labelsText(id, res.haveUID), vc, uid),
			clierr.Lead("; to preview its delete, run: "), command)
	}
	return clierr.Text(fmt.Sprintf("%s does not have the labels %s, the Rancher cluster id and the uid of %s; the command does not delete it", object, labelsText(id, uid), vc),
		clierr.Lead("; to preview its delete, run: "), command)
}
