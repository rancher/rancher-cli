package complete

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/stretchr/testify/assert"
)

const provisioningClustersBody = `{"data":[
	{"metadata":{"name":"local"},"status":{"clusterName":"local"}},
	{"metadata":{"name":"prod"},"status":{"clusterName":"c-aaa11"}},
	{"metadata":{"name":"c-bbb22"},"status":{"clusterName":"c-bbb22"}},
	{"metadata":{"name":"vc1","annotations":{"ui.rancher/provider":"k3k","ui.rancher/parent-cluster":"c-aaa11"}},"status":{"clusterName":"c-vc111"}},
	{"metadata":{"name":"imported-vc","annotations":{"ui.rancher/parent-cluster":"c-aaa11"}},"status":{"clusterName":"c-vc222"}},
	{"metadata":{"name":"vc-noparent","annotations":{"ui.rancher/provider":"k3k"}},"status":{"clusterName":"c-vc333"}},
	{"metadata":{"name":"pending"}}]}`

// provisioningServer serves the Steve list of the provisioning clusters in
// fleet-default and records the paths that it is sent.
func provisioningServer(t *testing.T) (*completion.Connection, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.URL.Path != "/v1/provisioning.cattle.io.clusters/fleet-default" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(provisioningClustersBody))
	}))
	t.Cleanup(srv.Close)
	return completion.NewConnection(srv.Client(), "token", srv.URL, false, 10), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), paths...)
	}
}

// TestTheHostClustersAreTheClustersThatCanHostAVirtualCluster asserts that
// --cluster of create virtual-cluster offers the id of every cluster that has
// a status.clusterName, except local and the virtual clusters (a provisioning
// cluster with ui.rancher/provider k3k or ui.rancher/parent-cluster), each
// described by the name of its provisioning cluster when that differs, from
// one request.
func TestTheHostClustersAreTheClustersThatCanHostAVirtualCluster(t *testing.T) {
	t.Parallel()
	conn, paths := provisioningServer(t)
	got := completeCreateVirtualCluster(t.Context(), conn, completion.Request{Command: "create virtual-cluster", Flag: flagCluster})
	assert.Equal(t, []string{"c-aaa11", "c-bbb22"}, got.Names)
	assert.Equal(t, map[string]string{"c-aaa11": "prod"}, got.Descriptions)
	assert.Equal(t, []string{"/v1/provisioning.cattle.io.clusters/fleet-default"}, paths())
}

// TestTheDeleteSourceOffersTheVirtualClustersOnly asserts that the name of
// delete virtual-cluster offers the provisioning clusters with the annotation
// ui.rancher/provider k3k and no other, from one request.
func TestTheDeleteSourceOffersTheVirtualClustersOnly(t *testing.T) {
	t.Parallel()
	conn, paths := provisioningServer(t)
	got := completeDeleteVirtualCluster(t.Context(), conn, completion.Request{Command: "delete virtual-cluster"})
	assert.Equal(t, []string{"vc1", "vc-noparent"}, got.Names)
	assert.Len(t, paths(), 1)
}

// TestTheNameOfCreateVirtualClusterIsOfferedAfterFromK3kCluster asserts that
// the name argument offers the name part of a typed --from-k3k-cluster and
// nothing otherwise, and that --from-k3k-cluster itself is not claimed.
func TestTheNameOfCreateVirtualClusterIsOfferedAfterFromK3kCluster(t *testing.T) {
	t.Parallel()
	src := CreateVirtualClusterSource()
	name := func(tail ...string) (completion.Requirements, bool) {
		return src.Claim(completion.Request{Command: "create virtual-cluster", Tail: tail})
	}
	req, ok := name("--from-k3k-cluster", "vc/vc1")
	assert.True(t, ok)
	assert.Equal(t, completion.ManagementListing(), req, "the source needs a credential: the command has no completion target")
	got := src.Complete(t.Context(), nil, completion.Request{Command: "create virtual-cluster", Tail: []string{"--from-k3k-cluster", "vc/vc1"}})
	assert.Equal(t, []string{"vc1"}, got.Names)
	_, ok = name("--from-k3k-cluster=vc/vc1")
	assert.True(t, ok, "the equals spelling")
	for _, tail := range [][]string{nil, {"--from-k3k-cluster", "vc"}, {"--from-k3k-cluster", "a/b/c"}, {"--from-k3k-cluster", "vc/"}} {
		_, ok = name(tail...)
		assert.False(t, ok, "%v", tail)
	}
	_, ok = src.Claim(completion.Request{Command: "create virtual-cluster", Flag: flagFromK3kCluster})
	assert.False(t, ok, "--from-k3k-cluster completes nothing")
}

// TestTheClaimsOfTheDeleteSource asserts that delete virtual-cluster claims
// its name argument only.
func TestTheClaimsOfTheDeleteSource(t *testing.T) {
	t.Parallel()
	src := DeleteVirtualClusterSource()
	_, ok := src.Claim(completion.Request{Command: "delete virtual-cluster"})
	assert.True(t, ok)
	_, ok = src.Claim(completion.Request{Command: "delete virtual-cluster", Index: 1})
	assert.False(t, ok)
	_, ok = src.Claim(completion.Request{Command: "delete virtual-cluster", Flag: "timeout"})
	assert.False(t, ok)
}
