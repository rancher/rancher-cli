package complete

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/stretchr/testify/assert"
)

// TestK3sVersionsAreImageTags asserts --k8s-version candidates are the K3s
// releases with - in place of +, each once, in the reverse of the server's
// order, as the Rancher UI lists them.
func TestK3sVersionsAreImageTags(t *testing.T) {
	t.Parallel()
	releases := []struct {
		Version string `json:"version"`
	}{{"v1.35.10+k3s1"}, {"v1.36.5+k3s1"}, {"v1.35.10+k3s1"}, {""}, {"v1.37.2+k3s1"}}
	assert.Equal(t, []string{"v1.37.2-k3s1", "v1.36.5-k3s1", "v1.35.10-k3s1"}, imageTags(releases))
}

// TestTheSourceDeclinesWhatTheCommandRefuses asserts --storage-class-name is
// declined after --persistence-type ephemeral and --ingress-class-name
// without --expose ingress, in both spellings of the typed flag.
func TestTheSourceDeclinesWhatTheCommandRefuses(t *testing.T) {
	t.Parallel()
	src := CreateK3kClusterSource()
	claim := func(flag string, tail ...string) bool {
		_, ok := src.Claim(completion.Request{Command: "create k3k-cluster", Flag: flag, Tail: tail})
		return ok
	}
	assert.True(t, claim(flagStorageClassName))
	assert.True(t, claim(flagStorageClassName, "--persistence-type", "dynamic"))
	assert.False(t, claim(flagStorageClassName, "--persistence-type", "ephemeral"))
	assert.False(t, claim(flagStorageClassName, "--persistence-type=ephemeral"))
	assert.False(t, claim(flagIngressClassName))
	assert.False(t, claim(flagIngressClassName, "--expose", "node-port"))
	assert.True(t, claim(flagIngressClassName, "--expose", "ingress"))
	assert.True(t, claim(flagIngressClassName, "--expose=ingress"))
}

// TestTheSourceClaimsOnlyItsFlags asserts the source claims the three flags it
// completes, makes one request for each, resolves the cluster for the two that
// read the host cluster, and declines every other site.
func TestTheSourceClaimsOnlyItsFlags(t *testing.T) {
	t.Parallel()
	src := CreateK3kClusterSource()
	for _, flag := range []string{flagStorageClassName, flagIngressClassName} {
		req, ok := src.Claim(completion.Request{Command: "create k3k-cluster", Flag: flag, Tail: []string{"--expose", "ingress"}})
		assert.True(t, ok, flag)
		assert.Equal(t, completion.ClusterResolved, req.Cluster, flag)
		assert.Equal(t, completion.AllowanceOne, req.Allowance, flag)
	}
	req, ok := src.Claim(completion.Request{Command: "create k3k-cluster", Flag: flagVersion})
	assert.True(t, ok)
	assert.Equal(t, completion.ManagementListing(), req)
	for _, flag := range []string{"", "cluster", "namespace", "mode", "storage-request-size", "node-selector"} {
		_, ok := src.Claim(completion.Request{Command: "create k3k-cluster", Flag: flag})
		assert.False(t, ok, flag)
	}
}
