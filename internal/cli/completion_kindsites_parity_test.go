package cli

import (
	"slices"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newKindSitesServer serves every collection the shared --cluster,
// --project, --namespace and --node values and the kind positionals read:
// the management clusters and their steve collection in two pages, one
// cluster's projects, users, node drivers, OIDC clients and one client's
// secrets, provisioning clusters in two namespaces and one cluster's
// machine pools, and a downstream cluster's namespaces, nodes, pods and
// deployments.
func newKindSitesServer(t *testing.T) *pathCountingServer {
	t.Helper()
	return newPathCountingServer(t, map[string]string{
		mgmtClustersPath:  clustersBody,
		steveProjectsPath: projectsBody,
		mgmtUsersPath:     usersBody,
		nodeDriversPath: items(
			`{"metadata":{"name":"digitalocean"},"spec":{"displayName":"DigitalOcean","description":"Create machines on DigitalOcean"}}`,
			`{"metadata":{"name":"amazonec2"},"spec":{"displayName":"Amazon EC2"}}`),
		roleTemplatesPath: steveItems(
			`{"metadata":{"name":"project-owner"},"displayName":"Project Owner","description":"full control of a project","context":"project"}`,
			`{"metadata":{"name":"edit"},"displayName":"Kubernetes edit","hidden":true,"context":"cluster"}`,
			`{"metadata":{"name":"retired"},"displayName":"Retired","locked":true,"context":"project"}`,
			plain("no-display-name")),
		globalRolesPath: items(
			`{"metadata":{"name":"admin"},"displayName":"Administrator","description":"all rights","builtin":true}`,
			`{"metadata":{"name":"hidden-role"},"displayName":"Hidden","hidden":true,"locked":true}`),
		oidcClientsPath:    items(plain("other"), plain("my-client")),
		oidcClientPath:     `{"metadata":{"name":"my-client"},"status":{"clientSecrets":{"secret-2":{},"secret-1":{}}}}`,
		provDefaultPath:    steveItems(`{"metadata":{"name":"prod"},"spec":{"rkeConfig":{}}}`, plain("dev"), `{"metadata":{"name":"edge"},"spec":{"rkeConfig":null}}`),
		provTeamPath:       steveItems(`{"metadata":{"name":"team"},"spec":{"rkeConfig":{"machinePools":[]}}}`),
		provProdPath:       `{"metadata":{"name":"prod"},"spec":{"rkeConfig":{"machinePools":[{"name":"pool-b"},{"name":"pool-a"}]}}}`,
		snapDefaultPath:    steveItems(`{"metadata":{"name":"snap-1"},"spec":{"clusterName":"prod"}}`, `{"metadata":{"name":"snap-2"},"spec":{"clusterName":"other"}}`),
		snapTeamPath:       steveItems(`{"metadata":{"name":"snap-3"},"spec":{"clusterName":"team"}}`),
		downNamespacesPath: items(plain("kube-system"), plain("default")),
		downTeamNamespaces: items(plain("team")),
		downNodesPath:      items(plain("node-2"), plain("node-1")),
		downPodsPath:       items(plain("web-2"), plain("web-1")),
		downDeploysPath:    items(plain("web")),
		downAppsPath:       items(plain("other-app"), plain("my-app")),
	}, steveClustersPages)
}

// TestKindSitesFullCallback asserts, through the real TAB callback, the
// candidates and the requests of every site the shared flag and kind
// sources serve: the --cluster value on a generated command and on
// `access projects` (both the steve collection, two pages), the --namespace
// and --node values with the cluster typed by id, by display name, not
// at all, under a typed --project and with an unusable value; the name
// positional of every Completable kind on the generated verbs (management
// kinds, a cluster-namespaced kind, downstream kinds in and out of a
// namespace); the bespoke first positionals (three inspect leaves, the
// five cluster-family verbs, the three oidc-client secret verbs, create
// password-change-request, app uninstall's release); a kind that does not complete, a second
// positional, and a new-name positional. Two later sites fed by the typed
// first positional (the oidc-client secret name, the cluster-family
// --pool) stay in this table beside the positional that feeds them, so a
// change to that positional's answer shows here in the same run; the
// command-sites table holds them in full. Each row asserts the exact
// candidates and the exact requests per path. NOT
// parallel: t.Setenv mutates env globals, setStoredConfig mutates
// storedConfig.
func TestKindSitesFullCallback(t *testing.T) {
	s := newKindSitesServer(t)
	clusters := []string{"c-aaa11:prod", "c-bbb22:dup", "c-ccc33:dup", "c-ddd44:prod cluster", "local", "prod"}
	projects := []string{"Default", "System", "p-1:Default", "p-2:System"}
	projectIDs := []string{"p-1:Default", "p-2:System"}
	users := []string{"sameid:sameid (Same Id)", "u-alice:alice (Alice Smith)", "u-badname:bad name!", "u-bob:bob", "u-nopids:nopids"}
	provClusters := []string{"dev", "edge", "prod"}
	namespaces := []string{"default", "kube-system"}
	tests := []struct {
		name  string
		words []string
		cur   string
		want  []string
		hits  map[string]int
		noNet bool
	}{
		// the shared --cluster value
		{name: "--cluster on a generated command", words: []string{"get", "pod", "--cluster"}, want: clusters, hits: map[string]int{steveClustersPath: 2}},
		{name: "--cluster= equals form", words: []string{"get", "pod"}, cur: "--cluster=", want: []string{"--cluster=c-aaa11:prod", "--cluster=c-bbb22:dup", "--cluster=c-ccc33:dup", "--cluster=c-ddd44:prod cluster", "--cluster=local", "--cluster=prod"}, hits: map[string]int{steveClustersPath: 2}},
		{name: "--cluster on another command", words: []string{"get", "namespace", "--cluster"}, want: clusters, hits: map[string]int{steveClustersPath: 2}},
		{name: "--cluster with a typed partial offers every cluster", words: []string{"get", "pod", "--cluster"}, cur: "c-", want: clusters, hits: map[string]int{steveClustersPath: 2}},
		{name: "--cluster= with a typed partial offers every cluster", words: []string{"get", "pod"}, cur: "--cluster=c-", want: []string{"--cluster=c-aaa11:prod", "--cluster=c-bbb22:dup", "--cluster=c-ccc33:dup", "--cluster=c-ddd44:prod cluster", "--cluster=local", "--cluster=prod"}, hits: map[string]int{steveClustersPath: 2}},
		{name: "--project with a cluster id", words: []string{"get", "pod", "--cluster", "c-aaa11", "--project"}, want: projects, hits: map[string]int{steveProjectsPath: 1}},
		{name: "--project= equals form on a command that takes it", words: []string{"usage", "--cluster", "c-aaa11"}, cur: "--project=", want: []string{"--project=Default", "--project=System", "--project=p-1:Default", "--project=p-2:System"}, hits: map[string]int{steveProjectsPath: 1}},
		{name: "--project on a command that does not take it", words: []string{"get", "node", "--cluster", "c-aaa11", "--project"}, hits: map[string]int{}},
		{name: "--project= on a command that does not take it", words: []string{"inspect", "pod", "--cluster", "c-aaa11"}, cur: "--project=", hits: map[string]int{}},
		{name: "--project on project remove-namespace", words: []string{"project", "remove-namespace", "--cluster", "c-aaa11", "--project"}, hits: map[string]int{}},
		{name: "--cluster on access projects walks steve", words: []string{"access", "projects", "--cluster"}, want: clusters, hits: map[string]int{steveClustersPath: 2}},
		{name: "--cluster= on access projects", words: []string{"access", "projects"}, cur: "--cluster=", want: []string{"--cluster=c-aaa11:prod", "--cluster=c-bbb22:dup", "--cluster=c-ccc33:dup", "--cluster=c-ddd44:prod cluster", "--cluster=local", "--cluster=prod"}, hits: map[string]int{steveClustersPath: 2}},
		// the shared --namespace and --node values
		{name: "--namespace with a cluster id", words: []string{"get", "pod", "--cluster", "c-aaa11", "--namespace"}, want: namespaces, hits: map[string]int{downNamespacesPath: 1}},
		{name: "--namespace with a cluster display name resolves it first", words: []string{"get", "pod", "--cluster", "prod", "--namespace"}, want: namespaces, hits: map[string]int{steveClustersPath: 2, downNamespacesPath: 1}},
		{name: "--namespace= equals form", words: []string{"get", "pod", "--cluster", "c-aaa11"}, cur: "--namespace=", want: []string{"--namespace=default", "--namespace=kube-system"}, hits: map[string]int{downNamespacesPath: 1}},
		{name: "-n with a cluster id", words: []string{"get", "pod", "--cluster", "c-aaa11", "-n"}, want: namespaces, hits: map[string]int{downNamespacesPath: 1}},
		{name: "-n= equals form", words: []string{"get", "pod", "--cluster", "c-aaa11"}, cur: "-n=", want: []string{"-n=default", "-n=kube-system"}, hits: map[string]int{downNamespacesPath: 1}},
		{name: "-n without a cluster", words: []string{"get", "pod", "-n"}, hits: map[string]int{}},
		{name: "--namespace without a cluster", words: []string{"get", "pod", "--namespace"}, hits: map[string]int{}},
		{name: "--namespace under a typed project", words: []string{"get", "pod", "--cluster", "c-aaa11", "--project", "p-1", "--namespace"}, hits: map[string]int{}},
		{name: "--namespace with a display name nothing carries", words: []string{"get", "pod", "--cluster", "nope", "--namespace"}, hits: map[string]int{steveClustersPath: 2}},
		{name: "--namespace with a spaced display name resolves it first", words: []string{"get", "pod", "--cluster", "prod cluster", "--namespace"}, want: []string{"team"}, hits: map[string]int{steveClustersPath: 2, downTeamNamespaces: 1}},
		{name: "--node with a cluster id", words: []string{"usage", "--cluster", "c-aaa11", "--node"}, want: []string{"node-1", "node-2"}, hits: map[string]int{downNodesPath: 1}},
		{name: "--node without a cluster", words: []string{"usage", "--node"}, hits: map[string]int{}},
		// the generated verbs of a kind whose objects live in a project's backing
		// namespace complete --cluster and --project but no namespaces: the
		// namespace is on the local cluster, not on the typed cluster
		{name: "get projectroletemplatebinding --cluster", words: []string{"get", "projectroletemplatebinding", "--cluster"}, want: clusters, hits: map[string]int{steveClustersPath: 2}},
		{name: "get projectroletemplatebinding --project with a cluster id", words: []string{"get", "projectroletemplatebinding", "--cluster", "c-aaa11", "--project"}, want: projects, hits: map[string]int{steveProjectsPath: 1}},
		{name: "get projectroletemplatebinding --project without a cluster", words: []string{"get", "projectroletemplatebinding", "--project"}, hits: map[string]int{}},
		{name: "get projectroletemplatebinding --namespace without a cluster", words: []string{"get", "projectroletemplatebinding", "--namespace"}, hits: map[string]int{}},
		{name: "get projectroletemplatebinding --namespace with a cluster id", words: []string{"get", "projectroletemplatebinding", "--cluster", "c-aaa11", "--namespace"}, hits: map[string]int{}},
		{name: "get projectroletemplatebinding -n= with a cluster id", words: []string{"get", "projectroletemplatebinding", "--cluster", "c-aaa11"}, cur: "-n=", hits: map[string]int{}},
		{name: "patch projectroletemplatebinding --cluster", words: []string{"patch", "projectroletemplatebinding", "--cluster"}, want: clusters, hits: map[string]int{steveClustersPath: 2}},
		{name: "patch projectroletemplatebinding --project with a cluster id", words: []string{"patch", "projectroletemplatebinding", "--cluster", "c-aaa11", "--project"}, want: projects, hits: map[string]int{steveProjectsPath: 1}},
		{name: "patch projectroletemplatebinding --project without a cluster", words: []string{"patch", "projectroletemplatebinding", "--project"}, hits: map[string]int{}},
		{name: "patch projectroletemplatebinding --namespace without a cluster", words: []string{"patch", "projectroletemplatebinding", "--namespace"}, hits: map[string]int{}},
		{name: "patch projectroletemplatebinding --namespace with a cluster id", words: []string{"patch", "projectroletemplatebinding", "--cluster", "c-aaa11", "--namespace"}, hits: map[string]int{}},
		{name: "patch projectroletemplatebinding -n= with a cluster id", words: []string{"patch", "projectroletemplatebinding", "--cluster", "c-aaa11"}, cur: "-n=", hits: map[string]int{}},
		{name: "delete projectroletemplatebinding --cluster", words: []string{"delete", "projectroletemplatebinding", "--cluster"}, want: clusters, hits: map[string]int{steveClustersPath: 2}},
		{name: "delete projectroletemplatebinding --project with a cluster id", words: []string{"delete", "projectroletemplatebinding", "--cluster", "c-aaa11", "--project"}, want: projects, hits: map[string]int{steveProjectsPath: 1}},
		{name: "delete projectroletemplatebinding --project without a cluster", words: []string{"delete", "projectroletemplatebinding", "--project"}, hits: map[string]int{}},
		{name: "delete projectroletemplatebinding --namespace without a cluster", words: []string{"delete", "projectroletemplatebinding", "--namespace"}, hits: map[string]int{}},
		{name: "delete projectroletemplatebinding --namespace with a cluster id", words: []string{"delete", "projectroletemplatebinding", "--cluster", "c-aaa11", "--namespace"}, hits: map[string]int{}},
		{name: "delete projectroletemplatebinding -n= with a cluster id", words: []string{"delete", "projectroletemplatebinding", "--cluster", "c-aaa11"}, cur: "-n=", hits: map[string]int{}},
		// management kinds on the generated verbs
		{name: "get cluster", words: []string{"get", "cluster"}, want: clusters, hits: map[string]int{steveClustersPath: 2}},
		{name: "get cluster <cluster> after the display name of a cluster", words: []string{"get", "cluster", "prod"}, want: []string{"c-bbb22:dup", "c-ccc33:dup", "c-ddd44:prod cluster", "local"}, hits: map[string]int{steveClustersPath: 2}},
		{name: "get cluster <cluster> after the id of a cluster", words: []string{"get", "cluster", "c-aaa11"}, want: []string{"c-bbb22:dup", "c-ccc33:dup", "c-ddd44:prod cluster", "local"}, hits: map[string]int{steveClustersPath: 2}},
		{name: "patch cluster", words: []string{"patch", "cluster"}, want: clusters, hits: map[string]int{steveClustersPath: 2}},
		// The generated project verbs address a project by id only.
		{name: "get project with a cluster id", words: []string{"get", "project", "--cluster", "c-aaa11"}, want: projectIDs, hits: map[string]int{steveProjectsPath: 1}},
		{name: "get project with a cluster display name", words: []string{"get", "project", "--cluster", "prod"}, want: projectIDs, hits: map[string]int{steveClustersPath: 2, steveProjectsPath: 1}},
		{name: "delete project with a cluster id", words: []string{"delete", "project", "--cluster", "c-aaa11"}, want: projectIDs, hits: map[string]int{steveProjectsPath: 1}},
		{name: "get project without a cluster", words: []string{"get", "project"}, hits: map[string]int{}},
		{name: "get user", words: []string{"get", "user"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "delete user", words: []string{"delete", "user"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "patch user", words: []string{"patch", "user"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "get nodedriver", words: []string{"get", "nodedriver"}, want: []string{"amazonec2:Amazon EC2", "digitalocean:DigitalOcean"}, hits: map[string]int{nodeDriversPath: 1}},
		{name: "get roletemplate offers every id, hidden and locked included", words: []string{"get", "roletemplate"}, want: []string{"edit:Kubernetes edit", "no-display-name", "project-owner:Project Owner", "retired:Retired"}, hits: map[string]int{roleTemplatesPath: 1}},
		{name: "patch roletemplate", words: []string{"patch", "roletemplate"}, want: []string{"edit:Kubernetes edit", "no-display-name", "project-owner:Project Owner", "retired:Retired"}, hits: map[string]int{roleTemplatesPath: 1}},
		{name: "get globalrole offers every id, hidden and locked included", words: []string{"get", "globalrole"}, want: []string{"admin:Administrator", "hidden-role:Hidden"}, hits: map[string]int{globalRolesPath: 1}},
		{name: "patch globalrole", words: []string{"patch", "globalrole"}, want: []string{"admin:Administrator", "hidden-role:Hidden"}, hits: map[string]int{globalRolesPath: 1}},
		{name: "get oidcclient", words: []string{"get", "oidcclient"}, want: []string{"my-client", "other"}, hits: map[string]int{oidcClientsPath: 1}},
		{name: "get provisioning-cluster", words: []string{"get", "provisioning-cluster"}, want: provClusters, hits: map[string]int{provDefaultPath: 1}},
		{name: "get provisioning-cluster in a typed namespace", words: []string{"get", "provisioning-cluster", "--namespace", "team-a"}, want: []string{"team"}, hits: map[string]int{provTeamPath: 1}},
		{name: "delete provisioning-cluster", words: []string{"delete", "provisioning-cluster"}, want: provClusters, hits: map[string]int{provDefaultPath: 1}},
		// downstream kinds on the generated verbs
		{name: "get namespace with a cluster id", words: []string{"get", "namespace", "--cluster", "c-aaa11"}, want: namespaces, hits: map[string]int{downNamespacesPath: 1}},
		{name: "get namespace under a typed project", words: []string{"get", "namespace", "--cluster", "c-aaa11", "--project", "p-1"}, hits: map[string]int{}},
		{name: "get node with a cluster id", words: []string{"get", "node", "--cluster", "c-aaa11"}, want: []string{"node-1", "node-2"}, hits: map[string]int{downNodesPath: 1}},
		{name: "get pod in a namespace", words: []string{"get", "pod", "--cluster", "c-aaa11", "--namespace", "default"}, want: []string{"web-1", "web-2"}, hits: map[string]int{downPodsPath: 1}},
		{name: "get pod in a namespace typed as -n", words: []string{"get", "pod", "--cluster", "c-aaa11", "-n", "default"}, want: []string{"web-1", "web-2"}, hits: map[string]int{downPodsPath: 1}},
		{name: "get pod without a namespace", words: []string{"get", "pod", "--cluster", "c-aaa11"}, hits: map[string]int{}},
		{name: "get pod with an unusable namespace", words: []string{"get", "pod", "--cluster", "c-aaa11", "--namespace", "a/b"}, hits: map[string]int{}},
		{name: "get deployment in a namespace", words: []string{"get", "deployment", "--cluster", "c-aaa11", "--namespace", "default"}, want: []string{"web"}, hits: map[string]int{downDeploysPath: 1}},
		{name: "get secret does not complete", words: []string{"get", "secret", "--cluster", "c-aaa11", "--namespace", "default"}, hits: map[string]int{}},
		{name: "a second name completes without the name typed", words: []string{"get", "pod", "--cluster", "c-aaa11", "--namespace", "default", "web-1"}, want: []string{"web-2"}, hits: map[string]int{downPodsPath: 1}},
		{name: "a name typed twice completes nothing", words: []string{"get", "pod", "--cluster", "c-aaa11", "--namespace", "default", "web-1", "web-1"}, hits: map[string]int{}},
		{name: "a second positional of a command with one argument completes nothing", words: []string{"app", "uninstall", "--cluster", "c-aaa11", "--namespace", "default", "my-app"}, hits: map[string]int{}},
		// bespoke first positionals
		{name: "inspect cluster", words: []string{"inspect", "cluster"}, want: clusters, hits: map[string]int{steveClustersPath: 2}},
		{name: "inspect project with a cluster id", words: []string{"inspect", "project", "--cluster", "c-aaa11"}, want: projects, hits: map[string]int{steveProjectsPath: 1}},
		{name: "inspect user", words: []string{"inspect", "user"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "inspect pod does not complete", words: []string{"inspect", "pod", "--cluster", "c-aaa11", "--namespace", "default"}, hits: map[string]int{}},
		{name: "cluster scale", words: []string{"cluster", "scale"}, want: provClusters, hits: map[string]int{provDefaultPath: 1}},
		{name: "cluster scale in a typed namespace", words: []string{"cluster", "scale", "--namespace", "team-a"}, want: []string{"team"}, hits: map[string]int{provTeamPath: 1}},
		{name: "cluster set-autoscaling", words: []string{"cluster", "set-autoscaling"}, want: provClusters, hits: map[string]int{provDefaultPath: 1}},
		{name: "cluster clear-autoscaling", words: []string{"cluster", "clear-autoscaling"}, want: provClusters, hits: map[string]int{provDefaultPath: 1}},
		{name: "cluster pause-autoscaling", words: []string{"cluster", "pause-autoscaling"}, want: provClusters, hits: map[string]int{provDefaultPath: 1}},
		{name: "cluster resume-autoscaling", words: []string{"cluster", "resume-autoscaling"}, want: provClusters, hits: map[string]int{provDefaultPath: 1}},
		{name: "cluster save-etcd-snapshot offers only clusters with rkeConfig", words: []string{"cluster", "save-etcd-snapshot"}, want: []string{"prod"}, hits: map[string]int{provDefaultPath: 1}},
		{name: "cluster save-etcd-snapshot in a typed namespace", words: []string{"cluster", "save-etcd-snapshot", "--namespace", "team-a"}, want: []string{"team"}, hits: map[string]int{provTeamPath: 1}},
		{name: "cluster save-etcd-snapshot with the network off", words: []string{"cluster", "save-etcd-snapshot"}, noNet: true, hits: map[string]int{}},
		{name: "cluster restore-etcd-snapshot offers only clusters with rkeConfig", words: []string{"cluster", "restore-etcd-snapshot"}, want: []string{"prod"}, hits: map[string]int{provDefaultPath: 1}},
		{name: "cluster restore-etcd-snapshot in a typed namespace", words: []string{"cluster", "restore-etcd-snapshot", "--namespace", "team-a"}, want: []string{"team"}, hits: map[string]int{provTeamPath: 1}},
		{name: "cluster restore-etcd-snapshot with the network off", words: []string{"cluster", "restore-etcd-snapshot"}, noNet: true, hits: map[string]int{}},
		{name: "cluster rotate-certificates offers only clusters with rkeConfig", words: []string{"cluster", "rotate-certificates"}, want: []string{"prod"}, hits: map[string]int{provDefaultPath: 1}},
		{name: "cluster rotate-certificates in a typed namespace", words: []string{"cluster", "rotate-certificates", "--namespace", "team-a"}, want: []string{"team"}, hits: map[string]int{provTeamPath: 1}},
		{name: "cluster rotate-certificates with the network off", words: []string{"cluster", "rotate-certificates"}, noNet: true, hits: map[string]int{}},
		{name: "cluster rotate-encryption-keys offers only clusters with rkeConfig and an etcd snapshot", words: []string{"cluster", "rotate-encryption-keys"}, want: []string{"prod"}, hits: map[string]int{provDefaultPath: 1, snapDefaultPath: 1}},
		{name: "cluster rotate-encryption-keys in a typed namespace", words: []string{"cluster", "rotate-encryption-keys", "--namespace", "team-a"}, want: []string{"team"}, hits: map[string]int{provTeamPath: 1, snapTeamPath: 1}},
		{name: "cluster rotate-encryption-keys with the network off", words: []string{"cluster", "rotate-encryption-keys"}, noNet: true, hits: map[string]int{}},
		{name: "cluster set-upgrade-strategy offers the provisioned cluster", words: []string{"cluster", "set-upgrade-strategy"}, want: []string{"prod"}, hits: map[string]int{provDefaultPath: 1, steveClustersPath: 1}},
		{name: "cluster set-upgrade-strategy in a typed namespace", words: []string{"cluster", "set-upgrade-strategy", "--namespace", "team-a"}, want: []string{"team"}, hits: map[string]int{provTeamPath: 1, steveClustersPath: 1}},
		{name: "cluster set-upgrade-strategy with the network off", words: []string{"cluster", "set-upgrade-strategy"}, noNet: true, hits: map[string]int{}},
		{name: "oidc-client add-secret", words: []string{"oidc-client", "add-secret"}, want: []string{"my-client", "other"}, hits: map[string]int{oidcClientsPath: 1}},
		{name: "oidc-client rotate-secret", words: []string{"oidc-client", "rotate-secret"}, want: []string{"my-client", "other"}, hits: map[string]int{oidcClientsPath: 1}},
		{name: "oidc-client remove-secret", words: []string{"oidc-client", "remove-secret"}, want: []string{"my-client", "other"}, hits: map[string]int{oidcClientsPath: 1}},
		// app uninstall's release: the apps of --namespace in the typed cluster
		{name: "app uninstall release", words: []string{"app", "uninstall", "--cluster", "c-aaa11", "--namespace", "default"}, want: []string{"my-app", "other-app"}, hits: map[string]int{downAppsPath: 1}},
		{name: "app uninstall release in a namespace typed as -n", words: []string{"app", "uninstall", "--cluster", "c-aaa11", "-n", "default"}, want: []string{"my-app", "other-app"}, hits: map[string]int{downAppsPath: 1}},
		{name: "app uninstall release with a cluster display name resolves it first", words: []string{"app", "uninstall", "--cluster", "prod", "--namespace", "default"}, want: []string{"my-app", "other-app"}, hits: map[string]int{steveClustersPath: 2, downAppsPath: 1}},
		{name: "app uninstall release without a namespace", words: []string{"app", "uninstall", "--cluster", "c-aaa11"}, hits: map[string]int{}},
		{name: "app uninstall release without a cluster", words: []string{"app", "uninstall", "--namespace", "default"}, hits: map[string]int{}},
		{name: "app uninstall second positional completes nothing", words: []string{"app", "uninstall", "my-app", "--cluster", "c-aaa11", "--namespace", "default"}, hits: map[string]int{}},
		{name: "app uninstall release with the network off", words: []string{"app", "uninstall", "--cluster", "c-aaa11", "--namespace", "default"}, noNet: true, hits: map[string]int{}},
		{name: "app install release names a new release", words: []string{"app", "install", "--cluster", "c-aaa11", "--namespace", "default"}, hits: map[string]int{}},
		// app upgrade's release is answered by the command's own source, which
		// reads the ClusterRepos after the apps (this server serves none), not by
		// the app kind's name list
		{name: "app upgrade release is not the app kind's name list", words: []string{"app", "upgrade", "--cluster", "c-aaa11", "--namespace", "default"}, hits: map[string]int{downAppsPath: 1, downRepos: 1}},
		// Served by the user kind source: ids, system accounts left out, each
		// once - the same answer get, patch, delete and inspect user give.
		{name: "create password-change-request", words: []string{"create", "password-change-request"}, want: users, hits: map[string]int{mgmtUsersPath: 1}},
		{name: "create user names a new user", words: []string{"create", "user"}, hits: map[string]int{}},
		// later sites fed by the typed first positional, each with its own source
		{name: "oidc-client rotate-secret secret name", words: []string{"oidc-client", "rotate-secret", "my-client"}, want: []string{"secret-1", "secret-2"}, hits: map[string]int{oidcClientPath: 1}},
		{name: "cluster scale --pool", words: []string{"cluster", "scale", "prod", "--pool"}, want: []string{"pool-a", "pool-b"}, hits: map[string]int{provProdPath: 1}},
		// network off
		{name: "get cluster with the network off", words: []string{"get", "cluster"}, noNet: true, hits: map[string]int{}},
		{name: "--namespace with the network off", words: []string{"get", "pod", "--cluster", "c-aaa11", "--namespace"}, noNet: true, hits: map[string]int{}},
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
	for _, tt := range managementNamespaceSites(t) {
		t.Run(tt.name, func(t *testing.T) {
			completionFixture(t, s.srv.URL, true)
			s.reset()
			assert.Empty(t, runCompletion(t, tt.words, tt.cur))
			assert.Empty(t, s.reset(), "no request")
		})
	}
}

// managementNamespaceSite is one --namespace value site of a generated verb
// of a Management row.
type managementNamespaceSite struct {
	name  string
	words []string
	cur   string
}

// managementNamespaceSites lists, for every Management row with a plain or
// workspace namespace and each of its generated get, patch and delete the
// manifest has, the --namespace value sites in four spellings, with and
// without a typed --cluster. The value is a namespace of the local cluster,
// and the shared source lists the namespaces of the typed cluster instead.
// No site offers candidates.
func managementNamespaceSites(t *testing.T) []managementNamespaceSite {
	t.Helper()
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	commands := map[string]bool{}
	for _, c := range m.Commands {
		commands[c.Name] = true
	}
	var sites []managementNamespaceSite
	for _, k := range kinds.All() {
		if k.Scope != kinds.Management || (k.Policy != kinds.NSPlain && k.Policy != kinds.NSWorkspace) {
			continue
		}
		require.True(t, commands["get "+k.Name], "the manifest has no get %s", k.Name)
		for _, verb := range []string{"get", "patch", "delete"} {
			name := verb + " " + k.Name
			if !commands[name] {
				continue
			}
			for _, typed := range [][]string{{verb, k.Name}, {verb, k.Name, "--cluster", "c-aaa11"}} {
				suffix := ""
				if len(typed) > 2 {
					suffix = " with --cluster"
				}
				sites = append(sites,
					managementNamespaceSite{name: name + " --namespace" + suffix, words: append(slices.Clone(typed), "--namespace")},
					managementNamespaceSite{name: name + " -n" + suffix, words: append(slices.Clone(typed), "-n")},
					managementNamespaceSite{name: name + " --namespace=" + suffix, words: typed, cur: "--namespace="},
					managementNamespaceSite{name: name + " -n=" + suffix, words: typed, cur: "-n="},
				)
			}
		}
	}
	return sites
}

// TestKindSitesUnderAnExecCredentialOnlyToken asserts, through the real
// callback with the only credential an exec-credential cache entry for
// one cluster, that downstream listings through that cluster still
// answer while management listings answer nothing without a request.
// NOT parallel: t.Setenv mutates env globals, setStoredConfig mutates
// storedConfig.
func TestKindSitesUnderAnExecCredentialOnlyToken(t *testing.T) {
	s := newKindSitesServer(t)
	tests := []struct {
		name  string
		words []string
		want  []string
		hits  map[string]int
	}{
		{name: "get pod in a namespace", words: []string{"get", "pod", "--cluster", "c-aaa11", "--namespace", "default"}, want: []string{"web-1", "web-2"}, hits: map[string]int{downPodsPath: 1}},
		{name: "get namespace", words: []string{"get", "namespace", "--cluster", "c-aaa11"}, want: []string{"default", "kube-system"}, hits: map[string]int{downNamespacesPath: 1}},
		{name: "--namespace value", words: []string{"get", "pod", "--cluster", "c-aaa11", "--namespace"}, want: []string{"default", "kube-system"}, hits: map[string]int{downNamespacesPath: 1}},
		{name: "get cluster is refused", words: []string{"get", "cluster"}, hits: map[string]int{}},
		{name: "get project is refused", words: []string{"get", "project", "--cluster", "c-aaa11"}, hits: map[string]int{}},
		{name: "get user is refused", words: []string{"get", "user"}, hits: map[string]int{}},
		{name: "--cluster value is refused", words: []string{"get", "pod", "--cluster"}, hits: map[string]int{}},
		{name: "--project value is refused", words: []string{"get", "pod", "--cluster", "c-aaa11", "--project"}, hits: map[string]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idOnlyFixture(t, s.srv, "c-aaa11")
			s.reset()
			got := runCompletion(t, tt.words, "")
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.hits, s.reset())
		})
	}
}
