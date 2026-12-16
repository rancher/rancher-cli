package complete

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/provisioning/clusterops"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/completion/completiontest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const k3sProvCluster = `{"metadata":{"name":"prod"},"spec":{"kubernetesVersion":"v1.31.4+k3s1","rkeConfig":{}}}`

// TestRotateCertificatesSourceClaims asserts the source claims the first
// argument and --service, each with one listing, and declines every other
// site.
func TestRotateCertificatesSourceClaims(t *testing.T) {
	t.Parallel()
	src := RotateCertificatesSource()
	for name, req := range map[string]completion.Request{
		"cluster":  {Index: 0},
		"services": {Flag: "service"},
	} {
		reqs, ok := src.Claim(req)
		require.True(t, ok, name)
		assert.Equal(t, completion.ManagementListing(), reqs, name)
	}
	for name, req := range map[string]completion.Request{
		"second positional": {Index: 1},
		"namespace flag":    {Flag: "namespace"},
		"timeout flag":      {Flag: "timeout"},
	} {
		_, ok := src.Claim(req)
		assert.False(t, ok, name)
	}
}

// TestRotateCertificatesSourceOffersTheClusters asserts the <cluster> argument
// is offered as the save's is: the clusters with spec.rkeConfig, from one
// request.
func TestRotateCertificatesSourceOffersTheClusters(t *testing.T) {
	t.Parallel()
	s := completiontest.New(t, map[string]string{clustersPath: `{"data":[
		{"metadata":{"name":"provisioned"},"spec":{"rkeConfig":{"machinePools":[{"name":"p"}]}}},
		{"metadata":{"name":"custom"},"spec":{"rkeConfig":{}}},
		{"metadata":{"name":"imported-absent"},"spec":{}},
		{"metadata":{"name":"imported-null"},"spec":{"rkeConfig":null}}
	]}`})
	conn := s.Conn(1)
	got := RotateCertificatesSource().Complete(t.Context(), conn, completion.Request{Index: 0})
	assert.Equal(t, []string{"provisioned", "custom"}, got.Names)
	assert.Equal(t, 1, conn.Used())
}

// TestRotateCertificatesSourceOffersTheServicesOfTheDistribution asserts
// --service offers the services of the distribution of the cluster typed, in
// alphabetical order and never supervisor, from one request, and that every
// value it offers is a value of the flag.
func TestRotateCertificatesSourceOffersTheServicesOfTheDistribution(t *testing.T) {
	t.Parallel()
	rows := map[string]struct {
		body   string
		distro string
	}{
		"RKE2": {restoreProvCluster, "rke2"},
		"K3s":  {k3sProvCluster, "k3s"},
	}
	for name, tc := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := completiontest.New(t, map[string]string{restoreClusterPath: tc.body})
			conn := s.Conn(1)
			got := RotateCertificatesSource().Complete(t.Context(), conn, completion.Request{Flag: "service", Positionals: []string{"prod"}})
			assert.Equal(t, clusterops.ProvisionedCertificateServices(tc.distro), got.Names)
			assert.NotContains(t, got.Names, "supervisor")
			assert.Subset(t, clusterops.ProvisionedServiceValues(), got.Names)
			assert.Equal(t, 1, conn.Used())
			assert.Equal(t, []string{restoreClusterPath}, s.Requested())
		})
	}
}

// TestRotateCertificatesSourceLeavesOutTheServicesTyped asserts a service
// already typed on the line, as "--service x" or "--service=x", is not
// offered again.
func TestRotateCertificatesSourceLeavesOutTheServicesTyped(t *testing.T) {
	t.Parallel()
	s := completiontest.New(t, map[string]string{restoreClusterPath: restoreProvCluster})
	got := RotateCertificatesSource().Complete(t.Context(), s.Conn(1), completion.Request{
		Flag: "service", Positionals: []string{"prod"},
		Tail: []string{"--service", "etcd", "--service=kubelet", "--dry-run", "--service", "api-server"},
	})
	assert.NotContains(t, got.Names, "etcd")
	assert.NotContains(t, got.Names, "kubelet")
	assert.NotContains(t, got.Names, "api-server")
	assert.Contains(t, got.Names, "scheduler")
	assert.Len(t, got.Names, len(clusterops.ProvisionedCertificateServices("rke2"))-3)
}

// TestRotateCertificatesSourceOffersNothingForServices asserts --service
// offers nothing when no cluster is typed, the cluster has no spec.rkeConfig,
// or its read is refused, fails or finds nothing.
func TestRotateCertificatesSourceOffersNothingForServices(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name   string
		server *completiontest.Server
		req    completion.Request
	}{
		{"no cluster typed", completiontest.New(t, map[string]string{restoreClusterPath: restoreProvCluster}), completion.Request{Flag: "service"}},
		{"no rkeConfig", completiontest.New(t, map[string]string{restoreClusterPath: `{"metadata":{"name":"prod"},"spec":{}}`}), completion.Request{Flag: "service", Positionals: []string{"prod"}}},
		{"null rkeConfig", completiontest.New(t, map[string]string{restoreClusterPath: `{"metadata":{"name":"prod"},"spec":{"rkeConfig":null}}`}), completion.Request{Flag: "service", Positionals: []string{"prod"}}},
		{"not found", completiontest.New(t, nil), completion.Request{Flag: "service", Positionals: []string{"prod"}}},
		{"refused", completiontest.NewStatus(t, 403), completion.Request{Flag: "service", Positionals: []string{"prod"}}},
		{"failed", completiontest.NewStatus(t, 500), completion.Request{Flag: "service", Positionals: []string{"prod"}}},
	}
	for _, tc := range rows {
		got := RotateCertificatesSource().Complete(t.Context(), tc.server.Conn(2), tc.req)
		assert.Empty(t, got.Names, tc.name)
	}
}

// TestTypedFlagValues asserts every value of a flag on a tail is read, in
// order, in both spellings, and a last flag with no value yet has none.
func TestTypedFlagValues(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		tail []string
		want []string
	}{
		{"none", nil, nil},
		{"two spellings", []string{"--service", "a", "--service=b"}, []string{"a", "b"}},
		{"other flags between", []string{"--namespace", "x", "--service", "a", "--wait=false"}, []string{"a"}},
		{"last has no value", []string{"--service", "a", "--service"}, []string{"a"}},
		{"next is a flag", []string{"--service", "--dry-run"}, nil},
	}
	for _, tc := range rows {
		assert.Equal(t, tc.want, typedFlagValues(tc.tail, "service"), tc.name)
	}
}
