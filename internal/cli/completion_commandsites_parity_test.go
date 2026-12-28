package cli

import (
	"slices"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime/completion/completiontest"
	"github.com/stretchr/testify/assert"
)

// newCommandSitesServer serves every collection the command-shaped
// completion sites read: the amazonec2 machine configs of fleet-default,
// the cloud credential Secrets of cattle-global-data, the management
// users, global roles and clusters, one cluster's two aggregated discovery roots, the
// cattle-system pods of the local and of a downstream cluster, one
// provisioning cluster in two namespaces, and one OIDC client.
func newCommandSitesServer(t *testing.T) *pathCountingServer {
	t.Helper()
	return newPathCountingServer(t, addAppCompletionBodies(map[string]string{
		machineConfigsPath: items(plain("cfg-b"), plain("cfg-a"), plain("bad name!")),
		cloudCredsPath:     completiontest.CloudCredentialsSteveBody,
		mgmtUsersPath:      usersBody,
		globalRolesPath:    items(`{"metadata":{"name":"user-base"},"displayName":"User-Base"}`, `{"metadata":{"name":"admin"},"displayName":"Administrator"}`),
		mgmtClustersPath:   clustersBody,
		discoveryCorePath:  completiontest.DiscoveryCoreBody,
		discoveryGroupPath: completiontest.DiscoveryGroupsBody,
		localCattlePods:    items(plain("rancher-webhook-2"), plain("rancher-webhook-1")),
		downCattlePods:     items(plain("cattle-cluster-agent-1"), plain("cattle-cluster-agent-2")),
		provProdPath:       `{"metadata":{"name":"prod"},"spec":{"rkeConfig":{"machinePools":[{"name":"pool-b"},{"name":"pool-a"}]}}}`,
		provTeamProdPath:   `{"metadata":{"name":"prod"},"spec":{"rkeConfig":{"machinePools":[{"name":"team-pool"}]}}}`,
		oidcClientPath:     `{"metadata":{"name":"my-client"},"status":{"clientSecrets":{"secret-2":{},"secret-1":{}}}}`,
		localRepos:         reposBody,
		downRepos:          reposBody,
		steveNodeDrivers:   credentialDriversBody,
		kev2OperatorsPath:  `{"value":"[{\"name\":\"alibaba\",\"active\":false}]"}`,
		k3kStorageClasses:  items(plain("local-path"), plain("fast")),
		k3kIngressClasses:  items(plain("nginx")),
		k3sReleasesPath:    `{"data":[{"version":"v1.35.10+k3s1"},{"version":"v1.36.5+k3s1"}]}`,
		provVirtualPath: `{"data":[
			{"metadata":{"name":"local"},"status":{"clusterName":"local"}},
			{"metadata":{"name":"prod"},"status":{"clusterName":"c-aaa11"}},
			{"metadata":{"name":"c-bbb22"},"status":{"clusterName":"c-bbb22"}},
			{"metadata":{"name":"vc1","annotations":{"ui.rancher/provider":"k3k","ui.rancher/parent-cluster":"c-aaa11"}},"status":{"clusterName":"c-vc111"}},
			{"metadata":{"name":"imported-vc","annotations":{"ui.rancher/parent-cluster":"c-aaa11"}},"status":{"clusterName":"c-vc222"}},
			{"metadata":{"name":"pending"}}]}`,
	}), steveClustersPages)
}

const (
	// The reads of create cloud-credential's live source, both through Steve.
	steveNodeDrivers  = "/v1/management.cattle.io.nodedrivers"
	kev2OperatorsPath = "/v1/management.cattle.io.settings/kev2-operators"

	// The reads of create k3k-cluster's live source: the StorageClasses and
	// IngressClasses of the downstream cluster, and the K3s releases of the
	// Rancher server.
	k3kStorageClasses = "/k8s/clusters/c-aaa11/apis/storage.k8s.io/v1/storageclasses"
	k3kIngressClasses = "/k8s/clusters/c-aaa11/apis/networking.k8s.io/v1/ingressclasses"
	k3sReleasesPath   = "/v1-k3s-release/release"

	// provVirtualPath is the Steve list of the provisioning clusters in
	// fleet-default that the sources of create virtual-cluster and delete
	// virtual-cluster read.
	provVirtualPath = "/v1/provisioning.cattle.io.clusters/fleet-default"

	// credentialDriversBody has an active node driver with public and secret
	// credential fields, one that is inactive, and one with no credential field.
	credentialDriversBody = `{"data":[
		{"metadata":{"name":"amazonec2","annotations":{"publicCredentialFields":"accessKey,defaultRegion","privateCredentialFields":"secretKey","optionalCredentialFields":"defaultRegion"}},"spec":{"displayName":"amazonec2","active":true}},
		{"metadata":{"name":"linode","annotations":{"privateCredentialFields":"token"}},"spec":{"displayName":"linode","active":false}},
		{"metadata":{"name":"nofields"},"spec":{"displayName":"nofields","active":true}}]}`
)

// machineConfigPrefixes returns the `<kind>/` tokens of every
// machine-config kind, sorted, behind spelling ("" for the space form).
func machineConfigPrefixes(spelling string) []string {
	var out []string
	for _, k := range kinds.All() {
		if k.GVR.Group == kinds.MachineConfigGroup {
			out = append(out, spelling+k.Name+"/")
		}
	}
	slices.Sort(out)
	return out
}

// TestCommandSitesFullCallback asserts, through the real TAB callback,
// the candidates and the requests of every command-shaped completion
// site: create cluster's --machine-config (the static `<kind>/` prefixes
// with the network on and off, the live `<kind>/name` tokens, an unknown
// kind) and --cloud-credential; the access questions' resource
// positional, --group and --subresource under the command's own
// resolution rules, with the cluster typed by id and by display name,
// absent, and beside --non-resource-url; --as on every access command
// that declares it; the cluster-family verbs' --pool from the typed
// cluster in the default and a typed namespace, and the two verbs that
// declare no --pool; logs --pod for a local-only target, a
// downstream-only target by cluster id and display name, a target
// without a static namespace and an unknown one; the oidc-client secret
// name of the typed client; charts --repo and app install's --repo, --chart and
// --version (the ClusterRepo and index reads, the charts the index allows, the
// versions that are not deprecated); create user's --global-role; create
// cloud-credential's <driver>, --set and --from-file (the node drivers and
// the operator setting, the fields of the typed driver, with the network
// off, for an inactive driver and before a driver); get cloud-credential's
// <credential>; patch cloud-credential's <credential>, --set and --from-file
// (the fields of the driver the typed credential stores, by id and by display
// name, with the credential and the node drivers read once each); delete
// cloud-credential's <credential> and its --timeout ladder; create secret's
// --from-file, which offers nothing for a value; create k3k-cluster's live
// flags (the host's StorageClasses and IngressClasses, the K3s releases in
// the image tag form), the values it would refuse left out, and its static
// sites. Each row asserts the exact candidates and the exact requests per
// path. NOT parallel: t.Setenv mutates env globals, setStoredConfig mutates
// storedConfig.
func TestCommandSitesFullCallback(t *testing.T) {
	s := newCommandSitesServer(t)
	globalRoles := []string{"admin:Administrator", "user-base:User-Base"}
	users := []string{"alice", "bob", "sameid:sameid (Same Id)", "u-alice:alice (Alice Smith)", "u-badname:bad name!", "u-bob:bob"}
	userIDs := []string{"sameid:sameid (Same Id)", "u-alice:alice (Alice Smith)", "u-badname:bad name!", "u-bob:bob", "u-nopids:nopids"}
	// The values get cloud-credential accepts: each id and display name of one
	// credential describes the other.
	credentials := []string{"aws-prod:cc-abc12", "cc-abc12:aws-prod", "cc-collide", "cc-dup1", "cc-dup2", "cc-hostile:bad name!", "cc-noannotation", "marker-only"}
	// The ids a mutation that takes a cloud credential accepts, with the
	// display name as the description: cc-abc12 is left out, because it is
	// also the display name of cc-collide.
	credentialIDs := []string{"cc-collide:cc-abc12", "cc-dup1:dup", "cc-dup2:dup", "cc-hostile:bad name!", "cc-noannotation", "marker-only"}
	resources := []string{"deployments", "gauges", "ingresses", "nodes", "pods", "services"}
	groups := []string{"apps", "gateway.example.io", "metrics.example.io", "networking.k8s.io"}
	podSubresources := []string{"exec", "log", "status"}
	discovery := map[string]int{discoveryCorePath: 1, discoveryGroupPath: 1}
	webhookPods := []string{"rancher-webhook-1", "rancher-webhook-2"}
	agentPods := []string{"cattle-cluster-agent-1", "cattle-cluster-agent-2"}
	tests := []struct {
		name  string
		words []string
		cur   string
		want  []string
		hits  map[string]int
		noNet bool
	}{
		// create cluster --machine-config: the static half
		{name: "--machine-config bare offers the kind prefixes", words: []string{"create", "cluster", "node-1", "--machine-config"}, want: machineConfigPrefixes(""), hits: map[string]int{}},
		{name: "--machine-config bare offers the kind prefixes with the network off", words: []string{"create", "cluster", "node-1", "--machine-config"}, noNet: true, want: machineConfigPrefixes(""), hits: map[string]int{}},
		{name: "--machine-config= bare offers the kind prefixes", words: []string{"create", "cluster", "node-1"}, cur: "--machine-config=", want: machineConfigPrefixes("--machine-config="), hits: map[string]int{}},
		{name: "--machine-config partial kind offers every prefix", words: []string{"create", "cluster", "node-1", "--machine-config"}, cur: "ama", want: machineConfigPrefixes(""), hits: map[string]int{}},
		// create cluster --machine-config: the live half
		{name: "--machine-config kind prefix lists the kind", words: []string{"create", "cluster", "node-1", "--machine-config"}, cur: "amazonec2config/", want: []string{"amazonec2config/cfg-a", "amazonec2config/cfg-b"}, hits: map[string]int{machineConfigsPath: 1}},
		{name: "--machine-config kind prefix and a partial name", words: []string{"create", "cluster", "node-1", "--machine-config"}, cur: "amazonec2config/cf", want: []string{"amazonec2config/cfg-a", "amazonec2config/cfg-b"}, hits: map[string]int{machineConfigsPath: 1}},
		{name: "--machine-config= kind prefix equals form", words: []string{"create", "cluster", "node-1"}, cur: "--machine-config=amazonec2config/", want: []string{"--machine-config=amazonec2config/cfg-a", "--machine-config=amazonec2config/cfg-b"}, hits: map[string]int{machineConfigsPath: 1}},
		{name: "--machine-config kind alias prefix answers the kind name", words: []string{"create", "cluster", "node-1", "--machine-config"}, cur: "amazonec2configs/", want: []string{"amazonec2config/cfg-a", "amazonec2config/cfg-b"}, hits: map[string]int{machineConfigsPath: 1}},
		{name: "--machine-config kind prefix with the network off", words: []string{"create", "cluster", "node-1", "--machine-config"}, cur: "amazonec2config/", noNet: true, hits: map[string]int{}},
		{name: "--machine-config unknown kind", words: []string{"create", "cluster", "node-1", "--machine-config"}, cur: "nonesuch/x", hits: map[string]int{}},
		{name: "--machine-config kind outside the group", words: []string{"create", "cluster", "node-1", "--machine-config"}, cur: "pod/x", hits: map[string]int{}},
		// create cluster --cloud-credential
		{name: "--cloud-credential", words: []string{"create", "cluster", "node-1", "--cloud-credential"}, want: credentialIDs, hits: map[string]int{cloudCredsPath: 1}},
		{name: "--cloud-credential= equals form", words: []string{"create", "cluster", "node-1"}, cur: "--cloud-credential=", want: []string{"--cloud-credential=cc-collide:cc-abc12", "--cloud-credential=cc-dup1:dup", "--cloud-credential=cc-dup2:dup", "--cloud-credential=cc-hostile:bad name!", "--cloud-credential=cc-noannotation", "--cloud-credential=marker-only"}, hits: map[string]int{cloudCredsPath: 1}},
		{name: "--cloud-credential with the network off", words: []string{"create", "cluster", "node-1", "--cloud-credential"}, noNet: true, hits: map[string]int{}},
		// create cloud-credential and get cloud-credential
		{name: "create cloud-credential <driver>", words: []string{"create", "cloud-credential"}, want: []string{"amazonec2", "s3"}, hits: map[string]int{steveNodeDrivers: 1, kev2OperatorsPath: 1}},
		{name: "create cloud-credential <driver> with the network off", words: []string{"create", "cloud-credential"}, noNet: true, hits: map[string]int{}},
		{name: "create cloud-credential --set", words: []string{"create", "cloud-credential", "amazonec2", "--set"}, want: []string{"accessKey=", "defaultRegion="}, hits: map[string]int{steveNodeDrivers: 1}},
		{name: "create cloud-credential --set= equals form", words: []string{"create", "cloud-credential", "amazonec2"}, cur: "--set=", want: []string{"--set=accessKey=", "--set=defaultRegion="}, hits: map[string]int{steveNodeDrivers: 1}},
		{name: "create cloud-credential --set after a typed field", words: []string{"create", "cloud-credential", "amazonec2", "--set", "accessKey=AKIAEXAMPLE", "--set"}, want: []string{"defaultRegion="}, hits: map[string]int{steveNodeDrivers: 1}},
		{name: "create cloud-credential --set offers nothing for a value", words: []string{"create", "cloud-credential", "amazonec2", "--set"}, cur: "accessKey=", hits: map[string]int{}},
		{name: "create cloud-credential --from-file", words: []string{"create", "cloud-credential", "amazonec2", "--from-file"}, want: []string{"secretKey="}, hits: map[string]int{steveNodeDrivers: 1}},
		{name: "create cloud-credential --from-file offers nothing for a value", words: []string{"create", "cloud-credential", "amazonec2", "--from-file"}, cur: "secretKey=", hits: map[string]int{}},
		{name: "create cloud-credential --from-file of s3 makes no request", words: []string{"create", "cloud-credential", "s3", "--from-file"}, want: []string{"defaultEndpointCA=", "secretKey="}, hits: map[string]int{}},
		{name: "create secret --from-file offers nothing for an empty value", words: []string{"create", "secret", "s", "--from-file"}, hits: map[string]int{}},
		{name: "create secret --from-file offers nothing for a path", words: []string{"create", "secret", "s", "--from-file"}, cur: "./a", hits: map[string]int{}},
		{name: "create secret --from-file offers nothing for a key and a path", words: []string{"create", "secret", "s", "--from-file"}, cur: "k=./a", hits: map[string]int{}},
		{name: "create secret --from-env-file offers nothing for an empty value", words: []string{"create", "secret", "s", "--from-env-file"}, hits: map[string]int{}},
		{name: "create secret --from-env-file offers nothing for a path", words: []string{"create", "secret", "s", "--from-env-file"}, cur: "./a", hits: map[string]int{}},
		{name: "create cloud-credential --set of an inactive driver", words: []string{"create", "cloud-credential", "linode", "--set"}, hits: map[string]int{steveNodeDrivers: 1}},
		{name: "create cloud-credential --set before a driver", words: []string{"create", "cloud-credential", "--set"}, hits: map[string]int{}},
		{name: "create cloud-credential --set with the network off", words: []string{"create", "cloud-credential", "amazonec2", "--set"}, noNet: true, hits: map[string]int{}},
		{name: "create cloud-credential offers nothing for the display name", words: []string{"create", "cloud-credential", "amazonec2"}, hits: map[string]int{}},
		{name: "get cloud-credential <credential>", words: []string{"get", "cloud-credential"}, want: credentials, hits: map[string]int{cloudCredsPath: 1}},
		{name: "get cloud-credential <credential> after the id of a credential", words: []string{"get", "cloud-credential", "cc-abc12"}, want: []string{"cc-collide", "cc-dup1", "cc-dup2", "cc-hostile:bad name!", "cc-noannotation", "marker-only"}, hits: map[string]int{cloudCredsPath: 1}},
		{name: "get cloud-credential <credential> after the display name of a credential", words: []string{"get", "cloud-credential", "aws-prod"}, want: []string{"cc-collide", "cc-dup1", "cc-dup2", "cc-hostile:bad name!", "cc-noannotation", "marker-only"}, hits: map[string]int{cloudCredsPath: 1}},
		{name: "get cloud-credential <credential> after the display name with its prefix", words: []string{"get", "cloud-credential", "cattle-global-data:aws-prod"}, want: []string{"cc-collide", "cc-dup1", "cc-dup2", "cc-hostile:bad name!", "cc-noannotation", "marker-only"}, hits: map[string]int{cloudCredsPath: 1}},
		{name: "get cloud-credential <credential> after the id with its prefix", words: []string{"get", "cloud-credential", "cattle-global-data:cc-abc12"}, want: []string{"cc-collide", "cc-dup1", "cc-dup2", "cc-hostile:bad name!", "cc-noannotation", "marker-only"}, hits: map[string]int{cloudCredsPath: 1}},
		{name: "get cloud-credential <credential> with the network off", words: []string{"get", "cloud-credential"}, noNet: true, hits: map[string]int{}},
		// patch cloud-credential and delete cloud-credential
		{name: "patch cloud-credential <credential>", words: []string{"patch", "cloud-credential"}, want: credentialIDs, hits: map[string]int{cloudCredsPath: 1}},
		{name: "patch cloud-credential <credential> with the network off", words: []string{"patch", "cloud-credential"}, noNet: true, hits: map[string]int{}},
		{name: "patch cloud-credential --set by the prefixed id", words: []string{"patch", "cloud-credential", "cattle-global-data:cc-abc12", "--set"}, want: []string{"accessKey=", "defaultRegion="}, hits: map[string]int{cloudCredsPath: 1, steveNodeDrivers: 1}},
		{name: "patch cloud-credential --set by display name offers none", words: []string{"patch", "cloud-credential", "aws-prod", "--set"}, hits: map[string]int{cloudCredsPath: 1}},
		{name: "patch cloud-credential --set by an id that is another credential's display name offers none", words: []string{"patch", "cloud-credential", "cc-abc12", "--set"}, hits: map[string]int{cloudCredsPath: 1}},
		{name: "patch cloud-credential --set= equals form", words: []string{"patch", "cloud-credential", "cattle-global-data:cc-abc12"}, cur: "--set=", want: []string{"--set=accessKey=", "--set=defaultRegion="}, hits: map[string]int{cloudCredsPath: 1, steveNodeDrivers: 1}},
		{name: "patch cloud-credential --set after a typed field", words: []string{"patch", "cloud-credential", "cattle-global-data:cc-abc12", "--set", "accessKey=AKIAEXAMPLE", "--set"}, want: []string{"defaultRegion="}, hits: map[string]int{cloudCredsPath: 1, steveNodeDrivers: 1}},
		{name: "patch cloud-credential --set offers nothing for a value", words: []string{"patch", "cloud-credential", "cattle-global-data:cc-abc12", "--set"}, cur: "accessKey=", hits: map[string]int{}},
		{name: "patch cloud-credential --from-file", words: []string{"patch", "cloud-credential", "cattle-global-data:cc-abc12", "--from-file"}, want: []string{"secretKey="}, hits: map[string]int{cloudCredsPath: 1, steveNodeDrivers: 1}},
		{name: "patch cloud-credential --from-file offers nothing for a value", words: []string{"patch", "cloud-credential", "cattle-global-data:cc-abc12", "--from-file"}, cur: "secretKey=", hits: map[string]int{}},
		{name: "patch cloud-credential --set of a driver the server does not offer", words: []string{"patch", "cloud-credential", "marker-only", "--set"}, hits: map[string]int{cloudCredsPath: 1, steveNodeDrivers: 1}},
		{name: "patch cloud-credential --set of a name that is no credential", words: []string{"patch", "cloud-credential", "nonesuch", "--set"}, hits: map[string]int{cloudCredsPath: 1}},
		{name: "patch cloud-credential --set of a display name on two credentials", words: []string{"patch", "cloud-credential", "dup", "--set"}, hits: map[string]int{cloudCredsPath: 1}},
		{name: "patch cloud-credential --set before a credential", words: []string{"patch", "cloud-credential", "--set"}, hits: map[string]int{}},
		{name: "patch cloud-credential --set with the network off", words: []string{"patch", "cloud-credential", "cattle-global-data:cc-abc12", "--set"}, noNet: true, hits: map[string]int{}},
		{name: "patch cloud-credential offers nothing for the display name", words: []string{"patch", "cloud-credential", "cc-abc12", "--display-name"}, hits: map[string]int{}},
		{name: "patch cloud-credential offers nothing for the description", words: []string{"patch", "cloud-credential", "cc-abc12", "--description"}, hits: map[string]int{}},
		{name: "delete cloud-credential <credential>", words: []string{"delete", "cloud-credential"}, want: credentialIDs, hits: map[string]int{cloudCredsPath: 1}},
		{name: "delete cloud-credential <credential> with the network off", words: []string{"delete", "cloud-credential"}, noNet: true, hits: map[string]int{}},
		{name: "delete cloud-credential --timeout", words: []string{"delete", "cloud-credential", "cc-abc12", "--timeout"}, want: []string{"10m", "1m", "2m", "30s", "5m"}, hits: map[string]int{}},
		{name: "delete cloud-credential --wait= offers what every delete offers", words: []string{"delete", "cloud-credential", "cc-abc12"}, cur: "--wait=", hits: map[string]int{}},
		{name: "delete pod --wait= offers the same", words: []string{"delete", "pod", "x"}, cur: "--wait=", hits: map[string]int{}},
		{name: "delete cloud-credential --timeout after --wait=false", words: []string{"delete", "cloud-credential", "cc-abc12", "--wait=false", "--timeout"}, hits: map[string]int{}},
		// create k3k-cluster
		{name: "create k3k-cluster --storage-class-name", words: []string{"create", "k3k-cluster", "vc1", "--cluster", "c-aaa11", "--namespace", "vc", "--storage-class-name"}, want: []string{"fast", "local-path"}, hits: map[string]int{k3kStorageClasses: 1}},
		{name: "create k3k-cluster --storage-class-name after --persistence-type ephemeral", words: []string{"create", "k3k-cluster", "vc1", "--cluster", "c-aaa11", "--persistence-type", "ephemeral", "--storage-class-name"}, hits: map[string]int{}},
		{name: "create k3k-cluster --storage-class-name without a cluster", words: []string{"create", "k3k-cluster", "vc1", "--storage-class-name"}, hits: map[string]int{}},
		{name: "create k3k-cluster --storage-class-name with the network off", words: []string{"create", "k3k-cluster", "vc1", "--cluster", "c-aaa11", "--storage-class-name"}, noNet: true, hits: map[string]int{}},
		{name: "create k3k-cluster --ingress-class-name with --expose ingress", words: []string{"create", "k3k-cluster", "vc1", "--cluster", "c-aaa11", "--expose", "ingress", "--ingress-class-name"}, want: []string{"nginx"}, hits: map[string]int{k3kIngressClasses: 1}},
		{name: "create k3k-cluster --ingress-class-name without --expose ingress", words: []string{"create", "k3k-cluster", "vc1", "--cluster", "c-aaa11", "--ingress-class-name"}, hits: map[string]int{}},
		{name: "create k3k-cluster offers nothing for --node-selector", words: []string{"create", "k3k-cluster", "vc1", "--cluster", "c-aaa11", "--node-selector"}, hits: map[string]int{}},
		{name: "create k3k-cluster --k8s-version", words: []string{"create", "k3k-cluster", "vc1", "--cluster", "c-aaa11", "--k8s-version"}, want: []string{"v1.35.10-k3s1", "v1.36.5-k3s1"}, hits: map[string]int{k3sReleasesPath: 1}},
		{name: "create k3k-cluster --storage-request-size", words: []string{"create", "k3k-cluster", "vc1", "--storage-request-size"}, want: []string{"10Gi", "2G", "5Gi"}, hits: map[string]int{}},
		{name: "create k3k-cluster --timeout", words: []string{"create", "k3k-cluster", "vc1", "--timeout"}, want: []string{"10m", "15m", "30m", "5m"}, hits: map[string]int{}},
		{name: "create k3k-cluster --timeout after --wait=false", words: []string{"create", "k3k-cluster", "vc1", "--wait=false", "--timeout"}, hits: map[string]int{}},
		{name: "create k3k-cluster --mode", words: []string{"create", "k3k-cluster", "vc1", "--mode"}, want: []string{"hcp", "shared", "virtual"}, hits: map[string]int{}},
		{name: "create k3k-cluster --expose", words: []string{"create", "k3k-cluster", "vc1", "--expose"}, want: []string{"ingress", "load-balancer", "node-port", "none"}, hits: map[string]int{}},
		{name: "create k3k-cluster --persistence-type", words: []string{"create", "k3k-cluster", "vc1", "--persistence-type"}, want: []string{"dynamic", "ephemeral"}, hits: map[string]int{}},
		{name: "create k3k-cluster offers nothing for --server-arg", words: []string{"create", "k3k-cluster", "vc1", "--server-arg"}, hits: map[string]int{}},
		// create virtual-cluster and delete virtual-cluster
		{name: "create virtual-cluster --cluster", words: []string{"create", "virtual-cluster", "vc1", "--cluster"}, want: []string{"c-aaa11:prod", "c-bbb22"}, hits: map[string]int{provVirtualPath: 1}},
		{name: "create virtual-cluster --cluster with the network off", words: []string{"create", "virtual-cluster", "vc1", "--cluster"}, noNet: true, hits: map[string]int{}},
		{name: "create virtual-cluster name after --from-k3k-cluster", words: []string{"create", "virtual-cluster", "--from-k3k-cluster", "vc/vc1"}, want: []string{"vc1"}, hits: map[string]int{}},
		{name: "create virtual-cluster name without --from-k3k-cluster", words: []string{"create", "virtual-cluster"}, hits: map[string]int{}},
		{name: "create virtual-cluster name after a --from-k3k-cluster without a slash", words: []string{"create", "virtual-cluster", "--from-k3k-cluster", "vc"}, hits: map[string]int{}},
		{name: "create virtual-cluster offers nothing for --from-k3k-cluster", words: []string{"create", "virtual-cluster", "vc1", "--from-k3k-cluster"}, hits: map[string]int{}},
		{name: "create virtual-cluster --storage-request-size", words: []string{"create", "virtual-cluster", "vc1", "--storage-request-size"}, want: []string{"10Gi", "2G", "5Gi"}, hits: map[string]int{}},
		{name: "create virtual-cluster --timeout", words: []string{"create", "virtual-cluster", "vc1", "--timeout"}, want: []string{"10m", "15m", "1h", "30m"}, hits: map[string]int{}},
		{name: "create virtual-cluster --timeout after --wait=false", words: []string{"create", "virtual-cluster", "vc1", "--wait=false", "--timeout"}, hits: map[string]int{}},
		{name: "create virtual-cluster --mode", words: []string{"create", "virtual-cluster", "vc1", "--mode"}, want: []string{"hcp", "shared", "virtual"}, hits: map[string]int{}},
		{name: "delete virtual-cluster <name>", words: []string{"delete", "virtual-cluster"}, want: []string{"vc1"}, hits: map[string]int{provVirtualPath: 1}},
		{name: "delete virtual-cluster <name> with the network off", words: []string{"delete", "virtual-cluster"}, noNet: true, hits: map[string]int{}},
		// delete project's --delete-namespace
		{name: "delete project --delete-namespace without a cluster", words: []string{"delete", "project", "p-1", "--delete-namespace"}, hits: map[string]int{}},
		{name: "delete project --delete-namespace with the network off", words: []string{"delete", "project", "p-1", "--cluster", "c-aaa11", "--delete-namespace"}, noNet: true, hits: map[string]int{}},
		// the access questions' resource positional
		{name: "access can resource with a cluster id", words: []string{"access", "can", "get", "--cluster", "c-aaa11"}, want: resources, hits: discovery},
		{name: "access can resource with a cluster display name resolves it first", words: []string{"access", "can", "get", "--cluster", "prod"}, want: resources, hits: map[string]int{steveClustersPath: 2, discoveryCorePath: 1, discoveryGroupPath: 1}},
		{name: "access can resource with a partial", words: []string{"access", "can", "get", "--cluster", "c-aaa11"}, cur: "po", want: resources, hits: discovery},
		{name: "access can resource without a cluster", words: []string{"access", "can", "get"}, hits: map[string]int{}},
		{name: "access can resource beside --non-resource-url", words: []string{"access", "can", "get", "--cluster", "c-aaa11", "--non-resource-url", "/healthz"}, hits: map[string]int{}},
		{name: "access can resource with the network off", words: []string{"access", "can", "get", "--cluster", "c-aaa11"}, noNet: true, hits: map[string]int{}},
		{name: "access who-can resource", words: []string{"access", "who-can", "get", "--cluster", "c-aaa11"}, want: resources, hits: discovery},
		{name: "access explain resource", words: []string{"access", "explain", "get", "--cluster", "c-aaa11"}, want: resources, hits: discovery},
		// the access questions' --group
		{name: "access can --group", words: []string{"access", "can", "get", "pods", "--cluster", "c-aaa11", "--group"}, want: groups, hits: discovery},
		{name: "access can --group= equals form", words: []string{"access", "can", "get", "pods", "--cluster", "c-aaa11"}, cur: "--group=", want: []string{"--group=apps", "--group=gateway.example.io", "--group=metrics.example.io", "--group=networking.k8s.io"}, hits: discovery},
		{name: "access can --group with a display name resolves it first", words: []string{"access", "can", "get", "pods", "--cluster", "prod", "--group"}, want: groups, hits: map[string]int{steveClustersPath: 2, discoveryCorePath: 1, discoveryGroupPath: 1}},
		{name: "access can --group without a cluster", words: []string{"access", "can", "get", "pods", "--group"}, hits: map[string]int{}},
		// The question source declines --group and --subresource beside
		// --non-resource-url, a combination the command rejects; the
		// surface's own path answered them.
		{name: "access can --group beside --non-resource-url", words: []string{"access", "can", "get", "--cluster", "c-aaa11", "--non-resource-url", "/healthz", "--group"}, hits: map[string]int{}},
		{name: "access can --subresource beside --non-resource-url", words: []string{"access", "can", "get", "pods", "--cluster", "c-aaa11", "--non-resource-url", "/healthz", "--subresource"}, hits: map[string]int{}},
		{name: "access who-can --group", words: []string{"access", "who-can", "get", "pods", "--cluster", "c-aaa11", "--group"}, want: groups, hits: discovery},
		{name: "access explain --group", words: []string{"access", "explain", "get", "pods", "--cluster", "c-aaa11", "--group"}, want: groups, hits: discovery},
		// the access questions' --subresource, resolved by the command's rules
		{name: "access can --subresource of a plural", words: []string{"access", "can", "get", "pods", "--cluster", "c-aaa11", "--subresource"}, want: podSubresources, hits: discovery},
		{name: "access can --subresource of a singular", words: []string{"access", "can", "get", "pod", "--cluster", "c-aaa11", "--subresource"}, want: podSubresources, hits: discovery},
		{name: "access can --subresource of a short name", words: []string{"access", "can", "get", "po", "--cluster", "c-aaa11", "--subresource"}, want: podSubresources, hits: discovery},
		{name: "access can --subresource= equals form", words: []string{"access", "can", "get", "pods", "--cluster", "c-aaa11"}, cur: "--subresource=", want: []string{"--subresource=exec", "--subresource=log", "--subresource=status"}, hits: discovery},
		{name: "access can --subresource with the cluster before the verb", words: []string{"access", "can", "--cluster", "c-aaa11", "get", "pods", "--subresource"}, want: podSubresources, hits: discovery},
		{name: "access can --subresource with a boolean flag between", words: []string{"access", "can", "get", "--no-input", "pods", "--cluster", "c-aaa11", "--subresource"}, want: podSubresources, hits: discovery},
		{name: "access can --subresource of a cluster-scoped resource", words: []string{"access", "can", "get", "nodes", "--cluster", "c-aaa11", "--subresource"}, want: []string{"proxy", "status"}, hits: discovery},
		{name: "access can --subresource of a qualified name", words: []string{"access", "can", "get", "deployments.apps", "--cluster", "c-aaa11", "--subresource"}, want: []string{"scale", "status"}, hits: discovery},
		{name: "access can --subresource under --group", words: []string{"access", "can", "get", "deployments", "--group", "apps", "--cluster", "c-aaa11", "--subresource"}, want: []string{"scale", "status"}, hits: discovery},
		{name: "access can --subresource of an ambiguous bare name", words: []string{"access", "can", "get", "ingresses", "--cluster", "c-aaa11", "--subresource"}, hits: discovery},
		{name: "access can --subresource of a qualified ambiguous name", words: []string{"access", "can", "get", "ingresses.networking.k8s.io", "--cluster", "c-aaa11", "--subresource"}, want: []string{"status"}, hits: discovery},
		{name: "access can --subresource of a stale group's resource", words: []string{"access", "can", "get", "widgets", "--cluster", "c-aaa11", "--subresource"}, hits: discovery},
		{name: "access can --subresource of a partly stale group's resource", words: []string{"access", "can", "get", "gauges", "--cluster", "c-aaa11", "--subresource"}, want: []string{"status"}, hits: discovery},
		{name: "access can --subresource without a resource typed", words: []string{"access", "can", "get", "--cluster", "c-aaa11", "--subresource"}, hits: map[string]int{}},
		// The command reads <resource>/<name> and resolves the resource, as
		// the question source does; the surface's own path resolved the
		// whole token and found nothing.
		{name: "access can --subresource of a resource with a name", words: []string{"access", "can", "get", "pods/web", "--cluster", "c-aaa11", "--subresource"}, want: podSubresources, hits: discovery},
		{name: "access can --subresource with a display name resolves it first", words: []string{"access", "can", "get", "pods", "--cluster", "prod", "--subresource"}, want: podSubresources, hits: map[string]int{steveClustersPath: 2, discoveryCorePath: 1, discoveryGroupPath: 1}},
		{name: "access who-can --subresource", words: []string{"access", "who-can", "get", "pods", "--cluster", "c-aaa11", "--subresource"}, want: podSubresources, hits: discovery},
		{name: "access explain --subresource", words: []string{"access", "explain", "get", "pods", "--cluster", "c-aaa11", "--subresource"}, want: podSubresources, hits: discovery},
		// --as on the access commands that declare it
		{name: "access can --as", words: []string{"access", "can", "get", "pods", "--as"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "access can --as= equals form", words: []string{"access", "can", "get", "pods"}, cur: "--as=", want: []string{"--as=alice", "--as=bob", "--as=sameid:sameid (Same Id)", "--as=u-alice:alice (Alice Smith)", "--as=u-badname:bad name!", "--as=u-bob:bob"}, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "access can --as with an unusable cluster value still answers", words: []string{"access", "can", "get", "pods", "--cluster", "prod cluster", "--as"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "access can --as with the network off", words: []string{"access", "can", "get", "pods", "--as"}, noNet: true, hits: map[string]int{}},
		// Under --type group a bare --as value is a Kubernetes group, which
		// no collection lists; the surface's own path offered users there.
		{name: "access can --as under --type group", words: []string{"access", "can", "get", "pods", "--type", "group", "--as"}, hits: map[string]int{}},
		// A flag typed twice takes its last spelling, as the command reads it.
		{name: "access can --as under --type group then --type user", words: []string{"access", "can", "get", "pods", "--type", "group", "--type", "user", "--as"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "access can --as under --type user then --type group", words: []string{"access", "can", "get", "pods", "--type", "user", "--type", "group", "--as"}, hits: map[string]int{}},
		{name: "access list --as", words: []string{"access", "list", "--as"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "access explain --as", words: []string{"access", "explain", "get", "pods", "--as"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "access clusters --as", words: []string{"access", "clusters", "--as"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "access projects --as", words: []string{"access", "projects", "--as"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		// the cluster-family verbs' --pool
		{name: "cluster scale --pool", words: []string{"cluster", "scale", "prod", "--pool"}, want: []string{"pool-a", "pool-b"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster scale --pool= equals form", words: []string{"cluster", "scale", "prod"}, cur: "--pool=", want: []string{"--pool=pool-a", "--pool=pool-b"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster scale --pool in a typed namespace", words: []string{"cluster", "scale", "prod", "--namespace", "team-a", "--pool"}, want: []string{"team-pool"}, hits: map[string]int{provTeamProdPath: 1}},
		{name: "cluster scale --pool in a namespace typed as -n", words: []string{"cluster", "scale", "prod", "-n", "team-a", "--pool"}, want: []string{"team-pool"}, hits: map[string]int{provTeamProdPath: 1}},
		{name: "cluster scale --pool with the cluster after the flag", words: []string{"cluster", "scale", "--nodes", "3", "prod", "--pool"}, want: []string{"pool-a", "pool-b"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster scale --pool without a cluster typed", words: []string{"cluster", "scale", "--pool"}, hits: map[string]int{}},
		{name: "cluster scale --pool with an unusable cluster name", words: []string{"cluster", "scale", "a/b", "--pool"}, hits: map[string]int{}},
		{name: "cluster scale --pool with the network off", words: []string{"cluster", "scale", "prod", "--pool"}, noNet: true, hits: map[string]int{}},
		{name: "cluster set-autoscaling --pool", words: []string{"cluster", "set-autoscaling", "prod", "--pool"}, want: []string{"pool-a", "pool-b"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster clear-autoscaling --pool", words: []string{"cluster", "clear-autoscaling", "prod", "--pool"}, want: []string{"pool-a", "pool-b"}, hits: map[string]int{provProdPath: 1}},
		// pause-autoscaling and resume-autoscaling act on the whole cluster
		// and declare no --pool: the token is no flag-value site.
		{name: "cluster pause-autoscaling has no --pool", words: []string{"cluster", "pause-autoscaling", "prod", "--pool"}, hits: map[string]int{}},
		{name: "cluster resume-autoscaling has no --pool", words: []string{"cluster", "resume-autoscaling", "prod", "--pool"}, hits: map[string]int{}},
		{name: "cluster save-etcd-snapshot has no --pool", words: []string{"cluster", "save-etcd-snapshot", "prod", "--pool"}, hits: map[string]int{}},
		{name: "cluster restore-etcd-snapshot has no --pool", words: []string{"cluster", "restore-etcd-snapshot", "prod", "--pool"}, hits: map[string]int{}},
		// the cluster commands' --timeout ladder
		{name: "cluster save-etcd-snapshot --timeout", words: []string{"cluster", "save-etcd-snapshot", "prod", "--timeout"}, want: []string{"10m", "1h", "2h", "30m"}, hits: map[string]int{}},
		{name: "cluster save-etcd-snapshot --timeout after --wait=false", words: []string{"cluster", "save-etcd-snapshot", "prod", "--wait=false", "--timeout"}, hits: map[string]int{}},
		{name: "cluster save-etcd-snapshot --timeout after --wait=true", words: []string{"cluster", "save-etcd-snapshot", "prod", "--wait=true", "--timeout"}, want: []string{"10m", "1h", "2h", "30m"}, hits: map[string]int{}},
		{name: "cluster restore-etcd-snapshot --timeout", words: []string{"cluster", "restore-etcd-snapshot", "prod", "--timeout"}, want: []string{"10m", "1h", "2h", "30m"}, hits: map[string]int{}},
		{name: "cluster restore-etcd-snapshot --timeout after --wait=false", words: []string{"cluster", "restore-etcd-snapshot", "prod", "--wait=false", "--timeout"}, hits: map[string]int{}},
		{name: "cluster restore-etcd-snapshot --timeout after --wait=true", words: []string{"cluster", "restore-etcd-snapshot", "prod", "--wait=true", "--timeout"}, want: []string{"10m", "1h", "2h", "30m"}, hits: map[string]int{}},
		{name: "cluster rotate-certificates has no --pool", words: []string{"cluster", "rotate-certificates", "prod", "--pool"}, hits: map[string]int{}},
		{name: "cluster rotate-encryption-keys has no --pool", words: []string{"cluster", "rotate-encryption-keys", "prod", "--pool"}, hits: map[string]int{}},
		{name: "cluster rotate-certificates --timeout", words: []string{"cluster", "rotate-certificates", "prod", "--timeout"}, want: []string{"10m", "1h", "2h", "30m"}, hits: map[string]int{}},
		{name: "cluster rotate-certificates --timeout after --wait=false", words: []string{"cluster", "rotate-certificates", "prod", "--wait=false", "--timeout"}, hits: map[string]int{}},
		{name: "cluster rotate-certificates --timeout after --wait=true", words: []string{"cluster", "rotate-certificates", "prod", "--wait=true", "--timeout"}, want: []string{"10m", "1h", "2h", "30m"}, hits: map[string]int{}},
		{name: "cluster rotate-encryption-keys --timeout", words: []string{"cluster", "rotate-encryption-keys", "prod", "--timeout"}, want: []string{"10m", "1h", "2h", "30m"}, hits: map[string]int{}},
		{name: "cluster rotate-encryption-keys --timeout after --wait=false", words: []string{"cluster", "rotate-encryption-keys", "prod", "--wait=false", "--timeout"}, hits: map[string]int{}},
		{name: "cluster rotate-encryption-keys --timeout after --wait=true", words: []string{"cluster", "rotate-encryption-keys", "prod", "--wait=true", "--timeout"}, want: []string{"10m", "1h", "2h", "30m"}, hits: map[string]int{}},
		{name: "cluster rotate-certificates --service", words: []string{"cluster", "rotate-certificates", "prod", "--service"}, want: []string{"admin", "api-server", "auth-proxy", "cloud-controller", "controller-manager", "etcd", "kube-proxy", "kubelet", "rke2-controller", "rke2-server", "scheduler"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster rotate-certificates --service= equals form", words: []string{"cluster", "rotate-certificates", "prod"}, cur: "--service=", want: []string{"--service=admin", "--service=api-server", "--service=auth-proxy", "--service=cloud-controller", "--service=controller-manager", "--service=etcd", "--service=kube-proxy", "--service=kubelet", "--service=rke2-controller", "--service=rke2-server", "--service=scheduler"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster rotate-certificates --service leaves out a value typed", words: []string{"cluster", "rotate-certificates", "prod", "--service", "etcd", "--service"}, want: []string{"admin", "api-server", "auth-proxy", "cloud-controller", "controller-manager", "kube-proxy", "kubelet", "rke2-controller", "rke2-server", "scheduler"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster rotate-certificates --service in a typed namespace", words: []string{"cluster", "rotate-certificates", "prod", "--namespace", "team-a", "--service"}, want: []string{"admin", "api-server", "auth-proxy", "cloud-controller", "controller-manager", "etcd", "kube-proxy", "kubelet", "rke2-controller", "rke2-server", "scheduler"}, hits: map[string]int{provTeamProdPath: 1}},
		{name: "cluster rotate-certificates --service without a cluster", words: []string{"cluster", "rotate-certificates", "--service"}, hits: map[string]int{}},
		{name: "cluster rotate-certificates --service with the network off", words: []string{"cluster", "rotate-certificates", "prod", "--service"}, noNet: true, hits: map[string]int{}},
		// cluster set-upgrade-strategy: the concurrency flags offer static
		// values, the grace period and drain timeout flags read the typed cluster
		{name: "cluster set-upgrade-strategy --control-plane-concurrency", words: []string{"cluster", "set-upgrade-strategy", "prod", "--control-plane-concurrency"}, want: []string{"1", "2", "3"}, hits: map[string]int{}},
		{name: "cluster set-upgrade-strategy --worker-concurrency without a cluster", words: []string{"cluster", "set-upgrade-strategy", "--worker-concurrency"}, want: []string{"1", "2", "3"}, hits: map[string]int{}},
		{name: "cluster set-upgrade-strategy --worker-drain-force has no values", words: []string{"cluster", "set-upgrade-strategy", "prod", "--worker-drain-force"}, hits: map[string]int{}},
		{name: "cluster set-upgrade-strategy --worker-grace-period", words: []string{"cluster", "set-upgrade-strategy", "prod", "--worker-grace-period"}, want: []string{"120", "30", "300", "60"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster set-upgrade-strategy --control-plane-drain-timeout", words: []string{"cluster", "set-upgrade-strategy", "prod", "--control-plane-drain-timeout"}, want: []string{"10m", "1m", "2m", "30s", "5m"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster set-upgrade-strategy --worker-grace-period after its own drain=false", words: []string{"cluster", "set-upgrade-strategy", "prod", "--worker-drain=false", "--worker-grace-period"}, hits: map[string]int{}},
		{name: "cluster set-upgrade-strategy --worker-grace-period after the other group's drain=false", words: []string{"cluster", "set-upgrade-strategy", "prod", "--control-plane-drain=false", "--worker-grace-period"}, want: []string{"120", "30", "300", "60"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster set-upgrade-strategy --worker-grace-period after a bare drain", words: []string{"cluster", "set-upgrade-strategy", "prod", "--worker-drain", "--worker-grace-period"}, want: []string{"120", "30", "300", "60"}, hits: map[string]int{provProdPath: 1}},
		{name: "cluster set-upgrade-strategy --worker-grace-period without a cluster", words: []string{"cluster", "set-upgrade-strategy", "--worker-grace-period"}, hits: map[string]int{}},
		{name: "cluster set-upgrade-strategy --worker-grace-period in a typed namespace", words: []string{"cluster", "set-upgrade-strategy", "prod", "--namespace", "team-a", "--worker-grace-period"}, want: []string{"120", "30", "300", "60"}, hits: map[string]int{provTeamProdPath: 1}},
		{name: "cluster set-upgrade-strategy --worker-grace-period with the network off", words: []string{"cluster", "set-upgrade-strategy", "prod", "--worker-grace-period"}, noNet: true, hits: map[string]int{}},
		// logs --pod
		{name: "logs --pod of a local-only target", words: []string{"logs", "webhook", "--pod"}, want: webhookPods, hits: map[string]int{localCattlePods: 1}},
		{name: "logs --pod= equals form", words: []string{"logs", "webhook"}, cur: "--pod=", want: []string{"--pod=rancher-webhook-1", "--pod=rancher-webhook-2"}, hits: map[string]int{localCattlePods: 1}},
		{name: "logs --pod of a local-only target ignores a typed cluster", words: []string{"logs", "webhook", "--cluster", "prod cluster", "--pod"}, want: webhookPods, hits: map[string]int{localCattlePods: 1}},
		// Served by the pod source: an id-shaped cluster costs no resolution
		// request, and a display name nothing carries stops before the
		// listing (the surface's own path resolved every downstream cluster
		// and listed under the unresolved name).
		{name: "logs --pod of a downstream-only target with a cluster id", words: []string{"logs", "agent", "--cluster", "c-aaa11", "--pod"}, want: agentPods, hits: map[string]int{downCattlePods: 1}},
		{name: "logs --pod of a downstream-only target with a display name resolves it first", words: []string{"logs", "agent", "--cluster", "prod", "--pod"}, want: agentPods, hits: map[string]int{steveClustersPath: 2, downCattlePods: 1}},
		{name: "logs --pod of a downstream-only target with a display name nothing carries", words: []string{"logs", "agent", "--cluster", "nope", "--pod"}, hits: map[string]int{steveClustersPath: 2}},
		{name: "logs --pod of a downstream-only target without a cluster", words: []string{"logs", "agent", "--pod"}, hits: map[string]int{}},
		{name: "logs --pod of a target without a static namespace", words: []string{"logs", "fleet-agent", "--pod"}, hits: map[string]int{}},
		{name: "logs --pod of an unknown target", words: []string{"logs", "nope", "--pod"}, hits: map[string]int{}},
		{name: "logs --pod without a target", words: []string{"logs", "--pod"}, hits: map[string]int{}},
		{name: "logs --pod with the network off", words: []string{"logs", "webhook", "--pod"}, noNet: true, hits: map[string]int{}},
		// charts --repo: the enabled ClusterRepos of the typed cluster
		{name: "charts --repo offers the enabled repositories and not the disabled one", words: []string{"charts", "--cluster", "c-aaa11", "--repo"}, want: []string{"no-enabled-field", "rancher-charts"}, hits: map[string]int{downRepos: 1}},
		{name: "charts --repo= equals form", words: []string{"charts", "--cluster", "c-aaa11"}, cur: "--repo=", want: []string{"--repo=no-enabled-field", "--repo=rancher-charts"}, hits: map[string]int{downRepos: 1}},
		{name: "charts --repo of the local cluster", words: []string{"charts", "--cluster", "local", "--repo"}, want: []string{"no-enabled-field", "rancher-charts"}, hits: map[string]int{localRepos: 1}},
		{name: "charts --repo with a display name resolves it first", words: []string{"charts", "--cluster", "prod", "--repo"}, want: []string{"no-enabled-field", "rancher-charts"}, hits: map[string]int{steveClustersPath: 2, downRepos: 1}},
		{name: "charts --repo without --cluster offers no names", words: []string{"charts", "--repo"}, hits: map[string]int{}},
		{name: "charts --repo with the network off", words: []string{"charts", "--cluster", "c-aaa11", "--repo"}, noNet: true, hits: map[string]int{}},
		// app install --repo: the same enabled ClusterRepos charts offers
		{name: "app install --repo offers the enabled repositories and not the disabled one", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11", "--repo"}, want: []string{"no-enabled-field", "rancher-charts"}, hits: map[string]int{downRepos: 1}},
		{name: "app install --repo= equals form", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11"}, cur: "--repo=", want: []string{"--repo=no-enabled-field", "--repo=rancher-charts"}, hits: map[string]int{downRepos: 1}},
		{name: "app install --repo of the local cluster", words: []string{"app", "install", "my-rel", "--cluster", "local", "--repo"}, want: []string{"no-enabled-field", "rancher-charts"}, hits: map[string]int{localRepos: 1}},
		{name: "app install --repo without --cluster offers no names", words: []string{"app", "install", "my-rel", "--repo"}, hits: map[string]int{}},
		{name: "app install --repo with the network off", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11", "--repo"}, noNet: true, hits: map[string]int{}},
		// app install --chart: the charts the index allows, one read of the
		// ClusterRepo and one of its index per TAB
		{name: "app install --chart offers the charts the index allows and not a hidden, auto-install or all-deprecated chart", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart"}, want: []string{"fixed-namespace-chart", "fixed-release-chart", "nginx"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --chart= equals form", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts"}, cur: "--chart=", want: []string{"--chart=fixed-namespace-chart", "--chart=fixed-release-chart", "--chart=nginx"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --chart does not offer a fixed namespace that differs from --namespace", words: []string{"app", "install", "--cluster", "c-aaa11", "--namespace", "default", "--repo", "rancher-charts", "--chart"}, want: []string{"fixed-release-chart", "nginx"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --chart offers a fixed namespace that matches --namespace", words: []string{"app", "install", "--cluster", "c-aaa11", "--namespace", "cattle-monitoring-system", "--repo", "rancher-charts", "--chart"}, want: []string{"fixed-namespace-chart", "fixed-release-chart", "nginx"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --chart does not offer a fixed release name that differs from the release", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart"}, want: []string{"fixed-namespace-chart", "nginx"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --chart offers a fixed release name that matches the release", words: []string{"app", "install", "fleet", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart"}, want: []string{"fixed-namespace-chart", "fixed-release-chart", "nginx"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --chart of the local cluster", words: []string{"app", "install", "--cluster", "local", "--repo", "rancher-charts", "--chart"}, want: []string{"fixed-namespace-chart", "fixed-release-chart", "nginx"}, hits: map[string]int{localRepoObject: 1, localRepoIndex: 1}},
		{name: "app install --chart with a display name resolves it first", words: []string{"app", "install", "--cluster", "prod", "--repo", "rancher-charts", "--chart"}, want: []string{"fixed-namespace-chart", "fixed-release-chart", "nginx"}, hits: map[string]int{steveClustersPath: 2, downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --chart without --repo offers no names", words: []string{"app", "install", "--cluster", "c-aaa11", "--chart"}, hits: map[string]int{}},
		{name: "app install --chart without --cluster offers no names", words: []string{"app", "install", "--repo", "rancher-charts", "--chart"}, hits: map[string]int{}},
		{name: "app install --chart of a disabled repository offers no names and reads no index", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "disabled-charts", "--chart"}, hits: map[string]int{downDisabledRepoObject: 1}},
		{name: "app install --chart of an unknown repository", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "nope", "--chart"}, hits: map[string]int{"/k8s/clusters/c-aaa11/apis/catalog.cattle.io/v1/clusterrepos/nope": 1}},
		{name: "app install --chart with the network off", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart"}, noNet: true, hits: map[string]int{}},
		// app install --version: the versions of --chart in the index, the
		// surface sorts the answer, so the order Rancher serves is asserted
		// in the source's own tests
		{name: "app install --version offers a prerelease and not a deprecated version", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart", "nginx", "--version"}, want: []string{"0.8.0", "1.1.0", "2.0.0-rc.1"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --version= equals form", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart", "nginx"}, cur: "--version=", want: []string{"--version=0.8.0", "--version=1.1.0", "--version=2.0.0-rc.1"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --version without --chart offers no versions", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--version"}, hits: map[string]int{}},
		{name: "app install --version without --repo offers no versions", words: []string{"app", "install", "--cluster", "c-aaa11", "--chart", "nginx", "--version"}, hits: map[string]int{}},
		{name: "app install --version of a chart the index lacks", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart", "nope", "--version"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --version of a chart with only deprecated versions", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart", "deprecated-chart", "--version"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --version of a disabled repository", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "disabled-charts", "--chart", "nginx", "--version"}, hits: map[string]int{downDisabledRepoObject: 1}},
		{name: "app install --version with the network off", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart", "nginx", "--version"}, noNet: true, hits: map[string]int{}},
		// the rest of app install and app uninstall
		{name: "app install --values is left to the shell", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11", "--values"}, hits: map[string]int{}},
		{name: "app install --helm-timeout offers nothing", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11", "--helm-timeout"}, hits: map[string]int{}},
		{name: "app install --timeout offers nothing", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11", "--timeout"}, hits: map[string]int{}},
		{name: "app install --description offers nothing", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11", "--description"}, hits: map[string]int{}},
		{name: "app install --system-default-registry offers nothing", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11", "--system-default-registry"}, hits: map[string]int{}},
		{name: "app install release names a new release", words: []string{"app", "install"}, hits: map[string]int{}},
		{name: "app uninstall --helm-timeout offers nothing", words: []string{"app", "uninstall", "my-app", "--cluster", "c-aaa11", "--helm-timeout"}, hits: map[string]int{}},
		{name: "app uninstall --timeout offers nothing", words: []string{"app", "uninstall", "my-app", "--cluster", "c-aaa11", "--timeout"}, hits: map[string]int{}},
		// app upgrade: the app's own values, from the app and its repository
		{name: "app upgrade release offers the upgradable apps of the namespace", words: []string{"app", "upgrade", "--cluster", "c-aaa11", "--namespace", "web"}, want: []string{"my-up"}, hits: map[string]int{downUpgradeAppsPath: 1, downRepos: 1}},
		{name: "app upgrade release with a display name resolves it first", words: []string{"app", "upgrade", "--cluster", "prod", "--namespace", "web"}, want: []string{"my-up"}, hits: map[string]int{steveClustersPath: 2, downUpgradeAppsPath: 1, downRepos: 1}},
		{name: "app upgrade release without a namespace", words: []string{"app", "upgrade", "--cluster", "c-aaa11"}, hits: map[string]int{}},
		{name: "app upgrade release without a cluster", words: []string{"app", "upgrade", "--namespace", "web"}, hits: map[string]int{}},
		{name: "app upgrade release with the network off", words: []string{"app", "upgrade", "--cluster", "c-aaa11", "--namespace", "web"}, noNet: true, hits: map[string]int{}},
		{name: "app upgrade second positional completes nothing", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web"}, hits: map[string]int{}},
		{name: "app upgrade --repo offers the app's source repository", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web", "--repo"}, want: []string{"rancher-charts"}, hits: map[string]int{downUpgradeAppPath: 1, downRepoObject: 1}},
		{name: "app upgrade --repo= equals form", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web"}, cur: "--repo=", want: []string{"--repo=rancher-charts"}, hits: map[string]int{downUpgradeAppPath: 1, downRepoObject: 1}},
		{name: "app upgrade --repo without a namespace offers no names", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--repo"}, hits: map[string]int{}},
		{name: "app upgrade --repo with the network off", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web", "--repo"}, noNet: true, hits: map[string]int{}},
		{name: "app upgrade --chart offers the app's chart", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web", "--chart"}, want: []string{"nginx"}, hits: map[string]int{downUpgradeAppPath: 1}},
		{name: "app upgrade --chart= equals form", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web"}, cur: "--chart=", want: []string{"--chart=nginx"}, hits: map[string]int{downUpgradeAppPath: 1}},
		{name: "app upgrade --chart of an app that does not exist", words: []string{"app", "upgrade", "nope", "--cluster", "c-aaa11", "--namespace", "web", "--chart"}, hits: map[string]int{downUpgradeAppsPath + "/nope": 1}},
		{name: "app upgrade --chart without a release offers no names", words: []string{"app", "upgrade", "--cluster", "c-aaa11", "--namespace", "web", "--chart"}, hits: map[string]int{}},
		{name: "app upgrade --chart with the network off", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web", "--chart"}, noNet: true, hits: map[string]int{}},
		{name: "app upgrade --version offers the index's versions and the version the app runs", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web", "--version"}, want: []string{"0.8.0", "0.9.0", "1.0.0", "1.1.0", "2.0.0-rc.1"}, hits: map[string]int{downUpgradeAppPath: 1, downRepoObject: 1, downRepoIndex: 1}},
		{name: "app upgrade --version= equals form", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web"}, cur: "--version=", want: []string{"--version=0.8.0", "--version=0.9.0", "--version=1.0.0", "--version=1.1.0", "--version=2.0.0-rc.1"}, hits: map[string]int{downUpgradeAppPath: 1, downRepoObject: 1, downRepoIndex: 1}},
		{name: "app upgrade --version of an app the local cluster does not have offers nothing", words: []string{"app", "upgrade", "my-up", "--cluster", "local", "--namespace", "web", "--version"}, hits: map[string]int{"/k8s/clusters/local/apis/catalog.cattle.io/v1/namespaces/web/apps/my-up": 1}},
		{name: "app upgrade --version of a disabled repository reads no index", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web", "--repo", "disabled-charts", "--version"}, hits: map[string]int{downUpgradeAppPath: 1, downDisabledRepoObject: 1}},
		{name: "app upgrade --version with the network off", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web", "--version"}, noNet: true, hits: map[string]int{}},
		{name: "app upgrade --values is left to the shell", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--values"}, hits: map[string]int{}},
		{name: "app upgrade --history-max offers nothing", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--history-max"}, hits: map[string]int{}},
		{name: "app upgrade --helm-timeout offers nothing", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--helm-timeout"}, hits: map[string]int{}},
		{name: "app upgrade --timeout offers nothing", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--timeout"}, hits: map[string]int{}},
		{name: "app upgrade --description offers nothing", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--description"}, hits: map[string]int{}},
		{name: "app upgrade --system-default-registry offers nothing", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--system-default-registry"}, hits: map[string]int{}},
		// create user --global-role
		{name: "create user --global-role", words: []string{"create", "user", "alice", "--global-role"}, want: globalRoles, hits: map[string]int{globalRolesPath: 1}},
		{name: "create user --global-role= equals form", words: []string{"create", "user", "alice"}, cur: "--global-role=", want: []string{"--global-role=admin:Administrator", "--global-role=user-base:User-Base"}, hits: map[string]int{globalRolesPath: 1}},
		{name: "create user --global-role repeated", words: []string{"create", "user", "alice", "--global-role", "admin", "--global-role"}, want: globalRoles, hits: map[string]int{globalRolesPath: 1}},
		{name: "create user --global-role with the network off", words: []string{"create", "user", "alice", "--global-role"}, noNet: true, hits: map[string]int{}},
		// get token and get management-token --user
		{name: "get token --user", words: []string{"get", "token", "--user"}, want: userIDs, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "get management-token --user", words: []string{"get", "management-token", "--user"}, want: userIDs, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "get tokens --user= equals form", words: []string{"get", "tokens"}, cur: "--user=", want: []string{"--user=sameid:sameid (Same Id)", "--user=u-alice:alice (Alice Smith)", "--user=u-badname:bad name!", "--user=u-bob:bob", "--user=u-nopids:nopids"}, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "get token --user with the network off", words: []string{"get", "token", "--user"}, noNet: true, hits: map[string]int{}},
		{name: "token --user offers nothing", words: []string{"token", "--user"}, hits: map[string]int{}},
		{name: "auth get-token --user-id offers nothing", words: []string{"auth", "get-token", "--user-id"}, hits: map[string]int{}},
		{name: "create user --description is no global role site", words: []string{"create", "user", "alice", "--description"}, hits: map[string]int{}},
		{name: "create user username is no completion site", words: []string{"create", "user"}, hits: map[string]int{}},
		// the oidc-client secret name
		{name: "oidc-client rotate-secret secret name", words: []string{"oidc-client", "rotate-secret", "my-client"}, want: []string{"secret-1", "secret-2"}, hits: map[string]int{oidcClientPath: 1}},
		{name: "oidc-client remove-secret secret name", words: []string{"oidc-client", "remove-secret", "my-client"}, want: []string{"secret-1", "secret-2"}, hits: map[string]int{oidcClientPath: 1}},
		{name: "oidc-client rotate-secret secret name with a partial", words: []string{"oidc-client", "rotate-secret", "my-client"}, cur: "sec", want: []string{"secret-1", "secret-2"}, hits: map[string]int{oidcClientPath: 1}},
		{name: "oidc-client rotate-secret secret name of an unusable client", words: []string{"oidc-client", "rotate-secret", "a/b"}, hits: map[string]int{}},
		{name: "oidc-client rotate-secret secret name with the network off", words: []string{"oidc-client", "rotate-secret", "my-client"}, noNet: true, hits: map[string]int{}},
		// add-secret declares one positional and implements no source; the
		// surface's own path used to offer the client's existing secret names
		// for a second one, a site the verb does not have.
		{name: "oidc-client add-secret second positional", words: []string{"oidc-client", "add-secret", "my-client"}, hits: map[string]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			completionFixture(t, s.srv.URL, !tt.noNet)
			s.reset()
			got := runCompletion(t, tt.words, tt.cur)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.hits, s.reset())
		})
	}
}

// TestCommandSitesUnderAnExecCredentialOnlyToken asserts, through the
// real callback with the only credentials exec-credential cache entries
// for the local and one downstream cluster, that logs --pod still lists
// through the cluster its target names while every management-backed
// command site answers nothing without a request. NOT parallel: t.Setenv
// mutates env globals, setStoredConfig mutates storedConfig.
func TestCommandSitesUnderAnExecCredentialOnlyToken(t *testing.T) {
	s := newCommandSitesServer(t)
	tests := []struct {
		name  string
		words []string
		cur   string
		want  []string
		hits  map[string]int
	}{
		{name: "logs --pod of a local-only target", words: []string{"logs", "webhook", "--pod"}, want: []string{"rancher-webhook-1", "rancher-webhook-2"}, hits: map[string]int{localCattlePods: 1}},
		{name: "logs --pod of a downstream-only target with a cluster id", words: []string{"logs", "agent", "--cluster", "c-aaa11", "--pod"}, want: []string{"cattle-cluster-agent-1", "cattle-cluster-agent-2"}, hits: map[string]int{downCattlePods: 1}},
		{name: "charts --repo of a cluster id", words: []string{"charts", "--cluster", "c-aaa11", "--repo"}, want: []string{"no-enabled-field", "rancher-charts"}, hits: map[string]int{downRepos: 1}},
		{name: "app install --repo of a cluster id", words: []string{"app", "install", "my-rel", "--cluster", "c-aaa11", "--repo"}, want: []string{"no-enabled-field", "rancher-charts"}, hits: map[string]int{downRepos: 1}},
		{name: "app install --chart of a cluster id", words: []string{"app", "install", "--cluster", "c-aaa11", "--repo", "rancher-charts", "--chart"}, want: []string{"fixed-namespace-chart", "fixed-release-chart", "nginx"}, hits: map[string]int{downRepoObject: 1, downRepoIndex: 1}},
		{name: "app install --chart of a display name is refused", words: []string{"app", "install", "--cluster", "prod", "--repo", "rancher-charts", "--chart"}, hits: map[string]int{}},
		{name: "app upgrade release of a cluster id", words: []string{"app", "upgrade", "--cluster", "c-aaa11", "--namespace", "web"}, want: []string{"my-up"}, hits: map[string]int{downUpgradeAppsPath: 1, downRepos: 1}},
		{name: "app upgrade --version of a cluster id", words: []string{"app", "upgrade", "my-up", "--cluster", "c-aaa11", "--namespace", "web", "--version"}, want: []string{"0.8.0", "0.9.0", "1.0.0", "1.1.0", "2.0.0-rc.1"}, hits: map[string]int{downUpgradeAppPath: 1, downRepoObject: 1, downRepoIndex: 1}},
		{name: "app upgrade release of a display name is refused", words: []string{"app", "upgrade", "--cluster", "prod", "--namespace", "web"}, hits: map[string]int{}},
		{name: "logs --pod of a downstream-only target with a display name is refused", words: []string{"logs", "agent", "--cluster", "prod", "--pod"}, hits: map[string]int{}},
		{name: "--machine-config kind prefix is refused", words: []string{"create", "cluster", "node-1", "--machine-config"}, cur: "amazonec2config/", hits: map[string]int{}},
		{name: "--cloud-credential is refused", words: []string{"create", "cluster", "node-1", "--cloud-credential"}, hits: map[string]int{}},
		{name: "create cloud-credential <driver> is refused", words: []string{"create", "cloud-credential"}, hits: map[string]int{}},
		{name: "create cloud-credential --set is refused", words: []string{"create", "cloud-credential", "amazonec2", "--set"}, hits: map[string]int{}},
		{name: "get cloud-credential <credential> is refused", words: []string{"get", "cloud-credential"}, hits: map[string]int{}},
		{name: "patch cloud-credential <credential> is refused", words: []string{"patch", "cloud-credential"}, hits: map[string]int{}},
		{name: "patch cloud-credential --set is refused", words: []string{"patch", "cloud-credential", "cattle-global-data:cc-abc12", "--set"}, hits: map[string]int{}},
		{name: "delete cloud-credential <credential> is refused", words: []string{"delete", "cloud-credential"}, hits: map[string]int{}},
		{name: "access can resource is refused", words: []string{"access", "can", "get", "--cluster", "c-aaa11"}, hits: map[string]int{}},
		{name: "access can --group is refused", words: []string{"access", "can", "get", "pods", "--cluster", "c-aaa11", "--group"}, hits: map[string]int{}},
		{name: "access can --as is refused", words: []string{"access", "can", "get", "pods", "--as"}, hits: map[string]int{}},
		{name: "cluster scale --pool is refused", words: []string{"cluster", "scale", "prod", "--pool"}, hits: map[string]int{}},
		{name: "oidc-client rotate-secret secret name is refused", words: []string{"oidc-client", "rotate-secret", "my-client"}, hits: map[string]int{}},
		{name: "create user --global-role is refused", words: []string{"create", "user", "alice", "--global-role"}, hits: map[string]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idOnlyFixture(t, s.srv, "local", "c-aaa11")
			s.reset()
			got := runCompletion(t, tt.words, tt.cur)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.hits, s.reset())
		})
	}
}
