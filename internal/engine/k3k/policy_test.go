package k3k

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// uiPolicyCopies are the fields that the Rancher UI copies from the chosen
// VirtualClusterPolicy's spec into the new k3k Cluster's spec, written here
// apart from policyCopies.
var uiPolicyCopies = []struct{ from, to string }{
	{"allowedMode", "mode"},
	{"sync", "sync"},
	{"defaultNodeSelector", "nodeSelector"},
	{"defaultServerAffinity", "serverAffinity"},
	{"defaultAgentAffinity", "agentAffinity"},
}

// fullPolicy sets every field of uiPolicyCopies.
func fullPolicy() *unstructured.Unstructured {
	return policy("team", map[string]any{
		"allowedMode":           "virtual",
		"sync":                  map[string]any{"ingresses": map[string]any{"enabled": true}},
		"defaultNodeSelector":   map[string]any{"pool": "vc"},
		"defaultServerAffinity": map[string]any{"nodeAffinity": map[string]any{"preferredDuringSchedulingIgnoredDuringExecution": []any{}}},
		"defaultAgentAffinity":  map[string]any{"podAntiAffinity": map[string]any{"preferredDuringSchedulingIgnoredDuringExecution": []any{}}},
		"disableNetworkPolicy":  true,
	})
}

// TestEveryFieldTheRancherUICopiesFromAPolicyIsCopied asserts the command
// copies each field that the Rancher UI copies from the namespace's policy into
// the field that the UI writes, and copies nothing else of the policy.
func TestEveryFieldTheRancherUICopiesFromAPolicyIsCopied(t *testing.T) {
	t.Parallel()
	p := fullPolicy()
	o, err := readOptions(baseInput())
	require.NoError(t, err)
	require.NoError(t, o.applyPolicy(namespacePolicy{name: "team", policy: p}, "vc"))
	spec := p.Object["spec"].(map[string]any)
	for _, c := range uiPolicyCopies {
		assert.Equal(t, spec[c.from], o.spec[c.to], "spec.%s of the policy is copied to spec.%s", c.from, c.to)
	}
	assert.Len(t, o.spec, len(uiPolicyCopies), "only the fields that the Rancher UI copies: %v", o.spec)
}

// TestAPolicyFieldThatIsNotSetIsNotCopied asserts a policy that sets only its
// allowed mode writes only spec.mode.
func TestAPolicyFieldThatIsNotSetIsNotCopied(t *testing.T) {
	t.Parallel()
	o, err := readOptions(baseInput())
	require.NoError(t, err)
	require.NoError(t, o.applyPolicy(namespacePolicy{name: "team", policy: policy("team", map[string]any{"allowedMode": "shared"})}, "vc"))
	assert.Equal(t, map[string]any{"mode": "shared"}, o.spec)
}
