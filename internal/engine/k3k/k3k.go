// Package k3k implements create k3k-cluster: one k3k Cluster object on a host
// cluster, written from flags with a server-side dry-run preview, and a wait
// until the k3k controller reports it ready.
package k3k

import (
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The k3k API that this package writes and reads.
const (
	// Group and Version are the API group and the only version of the
	// k3k CRDs.
	Group   = "k3k.io"
	Version = "v1beta1"
	// PolicyLabel is the namespace label that puts the k3k Clusters of a
	// namespace under a VirtualClusterPolicy; its value is the policy's
	// name. A Cluster has no policy field of its own.
	PolicyLabel = "policy.k3k.io/policy-name"
	// AppNamespace and AppName are where the Rancher UI looks for the app of
	// the k3k controller, and the name of the app that its Install K3K button
	// installs, whose chart's appVersion is the k3k version.
	AppNamespace = "k3k-system"
	AppName      = "suse-virtual-cluster-engine"
)

// policyGVR is the cluster-scoped VirtualClusterPolicy.
var policyGVR = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "virtualclusterpolicies"}

// clusterKind is the k3k-cluster row of the kind table.
func clusterKind() kinds.Kind {
	k, _ := kinds.ByKey("k3kcluster")
	return k
}

// kindRow is the row of the kind table with key.
func kindRow(key string) kinds.Kind {
	k, _ := kinds.ByKey(key)
	return k
}

// Modes are the values of spec.mode: the enum of the CRD, whose default
// is shared.
var Modes = []string{"shared", "virtual", "hcp"}

// PersistenceTypes are the values of spec.persistence.type: k3k's
// PersistenceMode constants. The CRD has no enum for the field and a
// dry-run accepts any value, which makes this list the only check before
// the controller.
var PersistenceTypes = []string{"dynamic", "ephemeral"}

// ExposeTypes are the values of --expose, as the Rancher UI offers them:
// "Not Exposed", "Ingress", "Load Balancer" and "Node Port".
var ExposeTypes = []string{"none", "ingress", "load-balancer", "node-port"}

// exposeFields maps an --expose value other than none to its field under
// spec.expose.
var exposeFields = map[string]string{
	"ingress":       "ingress",
	"load-balancer": "loadBalancer",
	"node-port":     "nodePort",
}

// NodePortFirst and NodePortLast are the range of the node ports that k3k
// allocates when none is given. k3k does not expose a node port outside the
// range, and the command warns about one.
const (
	NodePortFirst = 30000
	NodePortLast  = 32767
)

// LoadBalancerServerPortSince is the first k3k release whose controller
// reads spec.expose.loadBalancer.serverPort. The Rancher UI disables the
// field for an older k3k and keeps it when the version cannot be read.
const LoadBalancerServerPortSince = "1.3.0"
