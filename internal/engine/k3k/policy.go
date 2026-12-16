package k3k

import (
	"context"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// policyCopies are the fields of a VirtualClusterPolicy's spec the Rancher UI
// copies into the spec of a new k3k Cluster when the policy is chosen, each
// with the field it replaces whole. A field that the policy does not set is
// not copied.
var policyCopies = []struct{ from, to string }{
	{"allowedMode", "mode"},
	{"sync", "sync"},
	{"defaultNodeSelector", "nodeSelector"},
	{"defaultServerAffinity", "serverAffinity"},
	{"defaultAgentAffinity", "agentAffinity"},
}

// policyHidden are the flags whose fields a policy replaces whole
// (spec.nodeSelector and spec.sync): the Rancher UI hides them when a
// policy is chosen, and the command refuses them in a namespace under a
// policy.
var policyHidden = []string{flagNodeSelector, flagSyncIngresses, flagSyncPriorityClasses, flagSyncStorageClasses}

// namespacePolicy is what the command read about the target namespace and
// its VirtualClusterPolicy.
type namespacePolicy struct {
	// name is the value of the namespace's PolicyLabel, "" when it has
	// none or the namespace could not be read.
	name string
	// policy is the VirtualClusterPolicy, nil when it could not be read.
	policy *unstructured.Unstructured
	// warning says what could not be read, "" when everything was.
	warning string
}

// readNamespacePolicy reads the target namespace on the host and, when it has
// the policy label, the VirtualClusterPolicy it gives. A namespace that does
// not exist is NOT_FOUND with the command that creates it. A namespace or a
// policy that the caller may not read (403), and a policy that does not exist,
// leave the policy unread with a warning: the k3k controller applies the
// policy after the create. Any other error is returned.
func readNamespacePolicy(ctx context.Context, client engine.ClusterClient, namespace, cluster string) (namespacePolicy, error) {
	ns, err := client.Get(ctx, kindRow("namespace").GVR, "", namespace)
	switch {
	case clierr.IsNotFound(err):
		return namespacePolicy{}, clierr.New(clierr.CodeNotFound,
			fmt.Sprintf("namespace %q does not exist on cluster %s; create it first", namespace, cluster)).
			WithHintCommand(clierr.NewCommand("create namespace").Arg(namespace).FlagValue("--cluster", cluster).Flag("--dry-run"))
	case forbidden(err):
		return namespacePolicy{warning: fmt.Sprintf("cannot read namespace %s on cluster %s (HTTP 403); the command cannot tell whether a VirtualClusterPolicy applies to it, "+
			"and the k3k controller applies a policy after the create and can refuse the mode then", namespace, cluster)}, nil
	case err != nil:
		return namespacePolicy{}, err
	}
	name := ns.GetLabels()[PolicyLabel]
	if name == "" {
		return namespacePolicy{}, nil
	}
	policy, err := client.Get(ctx, policyGVR, "", name)
	switch {
	case clierr.IsNotFound(err), forbidden(err):
		text := "VirtualClusterPolicy %s, the value of the label %s of namespace %s, does not exist"
		if forbidden(err) {
			text = "cannot read VirtualClusterPolicy %s (HTTP 403), the value of the label %s of namespace %s"
		}
		return namespacePolicy{name: name, warning: fmt.Sprintf(text+": its mode and defaults are not copied; "+
			"the k3k controller applies the policy after the create and can refuse the mode then", name, PolicyLabel, namespace)}, nil
	case err != nil:
		return namespacePolicy{}, err
	}
	return namespacePolicy{name: name, policy: policy}, nil
}

// forbidden reports whether err is the server's 403.
func forbidden(err error) bool {
	status, ok := clierr.HTTPStatus(err)
	return ok && status == 403
}

// applyPolicy applies the namespace's policy to the options as the Rancher UI
// does when the policy is chosen: it refuses the flags whose fields the
// policy replaces, refuses a --mode other than the policy's allowedMode (the
// controller refuses it only after the create, and the mode is immutable),
// and copies the fields of policyCopies that the policy sets. A namespace without
// the policy label leaves the options as they are; a policy that could not
// be read is only refused the hidden flags.
func (o *options) applyPolicy(p namespacePolicy, namespace string) error {
	if p.name == "" {
		return nil
	}
	for _, f := range policyHidden {
		if o.typedFlag(f) {
			return clierr.New(clierr.CodeValidation, fmt.Sprintf("namespace %s is under VirtualClusterPolicy %s (label %s), which replaces spec.sync and spec.nodeSelector of its k3k Clusters; remove --%s",
				namespace, p.name, PolicyLabel, f))
		}
	}
	if p.policy == nil {
		return nil
	}
	spec, _, _ := unstructured.NestedMap(p.policy.Object, "spec")
	if allowed, _ := spec["allowedMode"].(string); allowed != "" && o.typedFlag(flagMode) && o.mode() != allowed {
		return clierr.New(clierr.CodeValidation, fmt.Sprintf("namespace %s is under VirtualClusterPolicy %s, which allows mode %s only; remove --%s or give --%s %s",
			namespace, p.name, allowed, flagMode, flagMode, allowed))
	}
	for _, c := range policyCopies {
		v, ok := spec[c.from]
		if !ok || v == nil {
			continue
		}
		o.spec[c.to] = runtime.DeepCopyJSONValue(v)
	}
	return nil
}

// policyText is the part of a mode refusal that says where the mode came
// from: "" when it was typed or is the default, else the policy.
func policyText(p namespacePolicy, typedMode bool) string {
	if p.policy == nil || typedMode {
		return ""
	}
	return " (the mode VirtualClusterPolicy " + p.name + " allows)"
}
