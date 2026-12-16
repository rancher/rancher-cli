package clusterops

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestProvisionedDistribution asserts a provisioned cluster runs k3s only when
// spec.kubernetesVersion contains "k3s", and rke2 otherwise, including when the
// version is absent.
func TestProvisionedDistribution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ version, want string }{
		{"v1.31.4+k3s1", "k3s"}, {"v1.31.4+rke2r1", "rke2"}, {"", "rke2"}, {"v1.31.4", "rke2"},
	} {
		spec := map[string]any{}
		if tc.version != "" {
			spec["kubernetesVersion"] = tc.version
		}
		assert.Equal(t, tc.want, ProvisionedDistribution(map[string]any{"spec": spec}), "version %q", tc.version)
	}
	assert.Equal(t, "rke2", ProvisionedDistribution(map[string]any{}), "no spec")
}

// TestProvisionedCertificateServices asserts the list of a provisioned cluster
// is alphabetical, has the controller and server service of its distribution
// only, and has no supervisor.
func TestProvisionedCertificateServices(t *testing.T) {
	t.Parallel()
	common := []string{"admin", "api-server", "auth-proxy", "cloud-controller", "controller-manager", "etcd", "kube-proxy", "kubelet", "scheduler"}
	assert.Equal(t, []string{"admin", "api-server", "auth-proxy", "cloud-controller", "controller-manager", "etcd", "k3s-controller", "k3s-server", "kube-proxy", "kubelet", "scheduler"}, ProvisionedCertificateServices("k3s"))
	assert.Equal(t, []string{"admin", "api-server", "auth-proxy", "cloud-controller", "controller-manager", "etcd", "kube-proxy", "kubelet", "rke2-controller", "rke2-server", "scheduler"}, ProvisionedCertificateServices("rke2"))
	assert.Equal(t, ProvisionedCertificateServices("rke2"), ProvisionedCertificateServices(""))
	for _, distro := range []string{"k3s", "rke2"} {
		got := ProvisionedCertificateServices(distro)
		assert.NotContains(t, got, "supervisor")
		assert.Subset(t, got, common)
	}
	assert.Contains(t, CertificateServices("k3s"), "supervisor", "the imported list keeps supervisor")
}

// TestProvisionedServiceValues asserts the values of the flag are the services
// of both distributions without supervisor, alphabetical, 13 in all.
func TestProvisionedServiceValues(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{
		"admin", "api-server", "auth-proxy", "cloud-controller", "controller-manager", "etcd",
		"k3s-controller", "k3s-server", "kube-proxy", "kubelet", "rke2-controller", "rke2-server", "scheduler",
	}, ProvisionedServiceValues())
}

// TestFirstUnknownProvisionedService asserts the first service the
// distribution does not have is returned, supervisor is unknown on both, and an
// empty or absent list names none.
func TestFirstUnknownProvisionedService(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		distro   string
		services []string
		want     string
		found    bool
	}{
		{"empty list rotates every service", "k3s", []string{}, "", false},
		{"nil list", "rke2", nil, "", false},
		{"every service of k3s", "k3s", ProvisionedCertificateServices("k3s"), "", false},
		{"supervisor on k3s", "k3s", []string{"supervisor"}, "supervisor", true},
		{"supervisor on rke2", "rke2", []string{"etcd", "supervisor"}, "supervisor", true},
		{"rke2 server on k3s", "k3s", []string{"admin", "rke2-server"}, "rke2-server", true},
		{"k3s server on rke2", "rke2", []string{"k3s-server", "nosuch"}, "k3s-server", true},
	} {
		got, found := FirstUnknownProvisionedService(tc.distro, tc.services)
		assert.Equal(t, tc.want, got, tc.name)
		assert.Equal(t, tc.found, found, tc.name)
	}
}
