package kinds

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const listableAcrossTheCluster = "every project role and cluster member may list it across the cluster"

// downstreamKindsWithNoNamespace maps each downstream row with no namespace
// that does not read the Steve API after a 403 (SteveReadOnForbidden) to why a
// caller who may not list the kind across the cluster needs no Steve read of
// it.
var downstreamKindsWithNoNamespace = map[string]string{
	"persistentvolume":     listableAcrossTheCluster,
	"storageclass":         listableAcrossTheCluster,
	"clusterrepo":          listableAcrossTheCluster,
	"node":                 "project owners and cluster members may list it across the cluster; Rancher gives no other role permission to get a node by name",
	"clusterrole":          "no project role or cluster member has a rule on it, and the Steve API would list none",
	"virtualclusterpolicy": "no project role or cluster member has a rule on it, and the Steve API would list none",
	"clusterrolebinding":   "no project role or cluster member has a rule on it, and the Steve API would list none",
}

// TestEveryDownstreamKindSaysHowACallerWithoutAClusterListReadsIt asserts that
// every downstream row is classified: a row with no namespace either sets
// SteveReadOnForbidden (the namespace row) or is a key of
// downstreamKindsWithNoNamespace with a reason; a row with a plain namespace
// needs no entry, because `get <kind> --project <p>` without --namespace lists
// each namespace of the project after a 403 for every such row (the table test
// of package resources runs every one); each key is a downstream row with no
// namespace. A downstream row with another namespace policy fails until it is
// classified.
func TestEveryDownstreamKindSaysHowACallerWithoutAClusterListReadsIt(t *testing.T) {
	t.Parallel()
	noNamespace := map[string]bool{}
	for _, k := range All() {
		if k.Scope != Downstream {
			continue
		}
		switch k.Policy {
		case NSNone:
			noNamespace[k.Key] = true
			reason, listed := downstreamKindsWithNoNamespace[k.Key]
			if k.SteveReadOnForbidden {
				assert.False(t, listed, "row %s reads the Steve API after a 403 and is also listed as needing none", k.Key)
				continue
			}
			assert.True(t, listed, "downstream row %s has no namespace: set SteveReadOnForbidden, or list it in downstreamKindsWithNoNamespace with a reason", k.Key)
			assert.NotEmpty(t, reason, k.Key)
		case NSPlain:
		default:
			assert.Fail(t, "a downstream row has a namespace policy no table classifies", "row %s has policy %q", k.Key, k.Policy)
		}
	}
	for key := range downstreamKindsWithNoNamespace {
		assert.True(t, noNamespace[key], "downstreamKindsWithNoNamespace lists %q, which is no downstream row with no namespace", key)
	}
}
