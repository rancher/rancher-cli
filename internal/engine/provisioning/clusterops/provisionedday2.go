package clusterops

import (
	"slices"
	"strings"
)

// ProvisionedDistribution is the distribution Rancher runs a provisioned
// cluster with: k3s when spec.kubernetesVersion of the provisioning Cluster
// contains "k3s", else rke2.
func ProvisionedDistribution(cluster map[string]any) string {
	if strings.Contains(nestedString(cluster, "spec", "kubernetesVersion"), "k3s") {
		return distroK3s
	}
	return distroRKE2
}

// ProvisionedCertificateServices are the services whose certificates a
// certificate rotation of a provisioned cluster of the distribution can name,
// in alphabetical order, as the Rancher UI lists them: the services every
// cluster has and the controller and server service of the distribution. Unlike
// the list of an imported cluster, it has no supervisor service. Any
// distribution other than k3s is read as rke2.
func ProvisionedCertificateServices(distro string) []string {
	services := slices.DeleteFunc(CertificateServices(distro), func(s string) bool { return s == "supervisor" })
	slices.Sort(services)
	return services
}

// ProvisionedServiceValues are the services of both distributions, without
// supervisor, in alphabetical order: every value a certificate rotation of a
// provisioned cluster accepts for some distribution.
func ProvisionedServiceValues() []string {
	all := slices.Concat(ProvisionedCertificateServices(distroRKE2), ProvisionedCertificateServices(distroK3s))
	slices.Sort(all)
	return slices.Compact(all)
}

// FirstUnknownProvisionedService returns the first of services that is not a
// service of the distribution (ProvisionedCertificateServices), and false when
// every one is.
func FirstUnknownProvisionedService(distro string, services []string) (string, bool) {
	known := ProvisionedCertificateServices(distro)
	for _, s := range services {
		if !slices.Contains(known, s) {
			return s, true
		}
	}
	return "", false
}
