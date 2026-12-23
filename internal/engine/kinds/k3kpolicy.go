package kinds

import (
	"bytes"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// virtualClusterPolicyPatchWarning is what the k3k controller does when the
// spec of a VirtualClusterPolicy changes. The policy has no condition that
// shows it, and the server's dry-run does not run the controller.
const virtualClusterPolicyPatchWarning = "the k3k controller applies the changed spec to each namespace of the host cluster that has the label policy.k3k.io/policy-name " +
	"with the policy's name, and to the k3k Clusters there, and it can recreate their server and agent pods; " +
	"with no controller running, this happens when it starts"

// virtualClusterPolicyPatchCheck warns when a patch changes the spec of a
// VirtualClusterPolicy and gives no warning for a patch of the metadata alone.
// The specs compare as JSON: a number is the same as an integer or as a float.
func virtualClusterPolicyPatchCheck(orig, patched *unstructured.Unstructured) Verdict {
	before, _, _ := unstructured.NestedFieldNoCopy(orig.Object, "spec")
	after, _, _ := unstructured.NestedFieldNoCopy(patched.Object, "spec")
	if bytes.Equal(marshalLeaf(before), marshalLeaf(after)) {
		return Verdict{}
	}
	return Verdict{Warnings: []string{virtualClusterPolicyPatchWarning}}
}
