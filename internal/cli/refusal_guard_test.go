package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	verbPatch  = "patch"
	verbCreate = "create"
	verbDelete = "delete"
)

// refusalCase is one refused verb of one kind row, typed as a complete command
// line so that only the refusal can stop it.
type refusalCase struct {
	key  string
	verb string
	// name is the row's Name, the name the command line takes for the kind.
	name string
	// args is the command line after --config <dir>. A patch line carries a
	// valid inline patch and a create line carries a manifest of the kind; no
	// other check can refuse it first.
	args []string
	// manifest, when set, is the manifest file the create line reads; the
	// token {file} in args names it.
	manifest string
	// want is the whole message of the refusal, written out in full.
	want string
}

const refusalPatchBody = `[{"op":"add","path":"/metadata/labels/x","value":"y"}]`

func patchRefusal(key, name, want string, flags ...string) refusalCase {
	args := append([]string{verbPatch, name, "x", "--patch", refusalPatchBody}, flags...)
	return refusalCase{key: key, verb: verbPatch, name: name, args: args, want: want}
}

func createRefusal(key, name, manifest, want string) refusalCase {
	return refusalCase{
		key: key, verb: verbCreate, name: name, manifest: manifest, want: want,
		args: []string{"create", "resource", "-f", "{file}", "--cluster", "local", "--namespace", "default"},
	}
}

func deleteRefusal(key, name, want string) refusalCase {
	return refusalCase{
		key: key, verb: verbDelete, name: name, want: want,
		args: []string{"delete", name, "x"},
	}
}

func manifestOf(apiVersion, kind string, namespaced bool) string {
	m := "apiVersion: " + apiVersion + "\nkind: " + kind + "\nmetadata:\n  name: x\n"
	if namespaced {
		m += "  namespace: default\n"
	}
	return m
}

// refusalCases lists every refused verb of every row, by key. Each entry uses
// the row's Name, the name the command line takes for the kind, and holds the
// whole expected message written out in full, never built from the row's
// fields.
func refusalCases() []refusalCase {
	return []refusalCase{
		patchRefusal("clusterregistrationtoken", "clusterregistrationtoken",
			"clusterregistrationtoken is read-only: patching a cluster registration token is not supported; create a new one instead",
			"--namespace", "default"),
		patchRefusal("managementtoken", "management-token",
			"management-token: patch is not supported - Rancher sets these token fields itself (the key, a TTL within the server's maximum TTL, and the user the token belongs to); the CLI does not change them; use the Rancher API or UI to manage token fields"),

		patchRefusal("clusterrepo", "clusterrepo",
			"clusterrepo: patch is not supported - this CLI does not change repositories; read it with "+clierr.Rancher+" get 'clusterrepo' --cluster 'local'",
			"--cluster", "local"),
		patchRefusal("app", "app",
			"app: patch is not supported - Rancher creates and manages app objects from the Helm release; to change a release (<name> is its name, <c> the cluster and <ns> its namespace), run `"+clierr.Rancher+" app upgrade <name> --cluster <c> --namespace <ns> --dry-run` and add --apply --yes after reading the preview; read it with "+clierr.Rancher+" get 'app' --cluster 'local' --namespace 'default'",
			"--cluster", "local", "--namespace", "default"),
		patchRefusal("operation", "operation",
			"operation: patch is not supported - Rancher creates and manages operation objects; this CLI does not change them; read it with "+clierr.Rancher+" get 'operation' --cluster 'local' --namespace 'default'",
			"--cluster", "local", "--namespace", "default"),

		patchRefusal("etcdsnapshot", "etcd-snapshot",
			"etcd-snapshot: patch is not supported - Rancher creates and manages etcd snapshot objects from the snapshot files; this CLI does not change them; read it with "+clierr.Rancher+" get 'etcd-snapshot' --namespace 'default'",
			"--namespace", "default"),

		patchRefusal("uiplugin", "uiplugin",
			"uiplugin: patch is not supported - the chart of an extension creates the UIPlugin and Rancher sets its status; this CLI does not change a UIPlugin; read it with "+clierr.Rancher+" get 'uiplugin' --namespace 'default'",
			"--namespace", "default"),
		createRefusal("uiplugin", "uiplugin", manifestOf("catalog.cattle.io/v1", "UIPlugin", true),
			"cannot create a uiplugin from a manifest; this CLI does not load an extension from a URL"),
		deleteRefusal("uiplugin", "uiplugin",
			`unknown command "uiplugin"; uiplugin cannot be deleted - Helm deletes the UIPlugin of an extension chart when the extension is uninstalled, and the Rancher UI deletes the UIPlugin of an extension loaded from a URL when the extension is uninstalled there; to uninstall an extension chart, run `+"`"+clierr.Rancher+" extension uninstall <name> --dry-run`"+` and add --apply --yes after reading the preview`),

		patchRefusal("authconfig", "authconfig",
			"authconfig: patch is not supported - auth configs are read-only in this CLI for now: Rancher configures, enables and disables auth providers through its own test-and-apply flow, and changing them from the CLI is planned separately; read it with "+clierr.Rancher+" get 'authconfig'"),

		createRefusal("authconfig", "authconfig", manifestOf("management.cattle.io/v3", "AuthConfig", false),
			"cannot create an authconfig from a manifest; adding an auth config is not supported: Rancher adds and enables auth providers through its test-and-apply flow, which the CLI does not run yet"),

		deleteRefusal("authconfig", "authconfig",
			`unknown command "authconfig"; authconfig cannot be deleted - deleting an auth config is not supported: in Rancher, deleting one removes none of its users, tokens or role bindings, and disabling an auth provider is planned separately`),

		patchRefusal("role", "role",
			"role: patch is not supported - this CLI does not change Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant and revoke commands for access that Rancher grants; read it with "+clierr.Rancher+" get 'role' --cluster 'local' --namespace 'default'",
			"--cluster", "local", "--namespace", "default"),
		createRefusal("role", "role", manifestOf("rbac.authorization.k8s.io/v1", "Role", true),
			"cannot create a role from a manifest; this CLI does not create Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant command for access that Rancher grants"),
		deleteRefusal("role", "role",
			"unknown command \"role\"; role cannot be deleted - this CLI does not delete Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the revoke command for access that Rancher grants"),

		patchRefusal("rolebinding", "rolebinding",
			"rolebinding: patch is not supported - this CLI does not change Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant and revoke commands for access that Rancher grants; read it with "+clierr.Rancher+" get 'rolebinding' --cluster 'local' --namespace 'default'",
			"--cluster", "local", "--namespace", "default"),
		createRefusal("rolebinding", "rolebinding", manifestOf("rbac.authorization.k8s.io/v1", "RoleBinding", true),
			"cannot create a rolebinding from a manifest; this CLI does not create Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant command for access that Rancher grants"),
		deleteRefusal("rolebinding", "rolebinding",
			"unknown command \"rolebinding\"; rolebinding cannot be deleted - this CLI does not delete Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the revoke command for access that Rancher grants"),

		patchRefusal("clusterrole", "clusterrole",
			"clusterrole: patch is not supported - this CLI does not change Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant and revoke commands for access that Rancher grants; read it with "+clierr.Rancher+" get 'clusterrole' --cluster 'local'",
			"--cluster", "local"),
		createRefusal("clusterrole", "clusterrole", manifestOf("rbac.authorization.k8s.io/v1", "ClusterRole", false),
			"cannot create a clusterrole from a manifest; this CLI does not create Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant command for access that Rancher grants"),
		deleteRefusal("clusterrole", "clusterrole",
			"unknown command \"clusterrole\"; clusterrole cannot be deleted - this CLI does not delete Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the revoke command for access that Rancher grants"),

		patchRefusal("clusterrolebinding", "clusterrolebinding",
			"clusterrolebinding: patch is not supported - this CLI does not change Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant and revoke commands for access that Rancher grants; read it with "+clierr.Rancher+" get 'clusterrolebinding' --cluster 'local'",
			"--cluster", "local"),
		createRefusal("clusterrolebinding", "clusterrolebinding", manifestOf("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", false),
			"cannot create a clusterrolebinding from a manifest; this CLI does not create Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the grant command for access that Rancher grants"),
		deleteRefusal("clusterrolebinding", "clusterrolebinding",
			"unknown command \"clusterrolebinding\"; clusterrolebinding cannot be deleted - this CLI does not delete Kubernetes RBAC objects yet; use kubectl with a kubeconfig from `"+clierr.Rancher+" kubeconfig --cluster <cluster>` (<cluster> is the cluster's id or name), or the revoke command for access that Rancher grants"),

		patchRefusal("managementnode", "management-node",
			"management-node: patch is not supported - drain a node with `"+clierr.Rancher+" node drain <node> --cluster <cluster> --dry-run`, stop a drain with `"+clierr.Rancher+" node stop-drain <node> --cluster <cluster> --dry-run`, and cordon or uncordon it by setting spec.unschedulable on the node (<node> is the node's name, <cluster> its cluster); read it with "+clierr.Rancher+" get 'management-node'",
			"--cluster", "local"),
		createRefusal("managementnode", "management-node", manifestOf("management.cattle.io/v3", "Node", true),
			"cannot create a management-node from a manifest; Rancher creates a management node for each node of a cluster"),
		deleteRefusal("managementnode", "management-node",
			`unknown command "management-node"; management-node cannot be deleted - Rancher deletes a management node when its node leaves the cluster`),

		createRefusal("clusterrepo", "clusterrepo", manifestOf("catalog.cattle.io/v1", "ClusterRepo", false),
			"cannot create a clusterrepo from a manifest; this CLI adds only the Rancher extension repositories; to add one (<name> is partner-extensions, or rancher-ui-plugins on Rancher Prime), run `"+clierr.Rancher+" extension add-repository <name> --dry-run` and add --apply after reading the preview"),
		createRefusal("app", "app", manifestOf("catalog.cattle.io/v1", "App", true),
			"cannot create an app from a manifest; Rancher creates an app when it installs a chart; to install one (<release> is the Helm release name, <c> the cluster, <ns> the namespace, <repo> the ClusterRepo and <chart> the chart), run `"+clierr.Rancher+" app install <release> --cluster <c> --namespace <ns> --repo <repo> --chart <chart> --dry-run` and add --apply after reading the preview"),
		createRefusal("operation", "operation", manifestOf("catalog.cattle.io/v1", "Operation", true),
			"cannot create an operation from a manifest; Rancher creates an operation for each Helm command it runs"),

		createRefusal("etcdsnapshot", "etcd-snapshot", manifestOf("rke.cattle.io/v1", "ETCDSnapshot", true),
			"cannot create an etcd-snapshot from a manifest; Rancher creates an etcd snapshot object for each snapshot file; to take a snapshot of a cluster Rancher provisions (<cluster> is its name), preview it with `"+clierr.Rancher+" cluster save-etcd-snapshot <cluster> --dry-run` and add --apply --yes after reading the preview; to take a snapshot of an imported cluster, create an etcd-snapshot-save object from a manifest"),

		deleteRefusal("clusterrepo", "clusterrepo",
			`unknown command "clusterrepo"; clusterrepo cannot be deleted - this CLI does not delete repositories`),
		deleteRefusal("app", "app",
			"unknown command \"app\"; app cannot be deleted - deleting an app object leaves its Helm release installed; to uninstall it (<name> is its name, <c> the cluster and <ns> its namespace), run `rancher app uninstall <name> --cluster <c> --namespace <ns> --dry-run` and add --apply --yes after reading the preview"),
		deleteRefusal("operation", "operation",
			`unknown command "operation"; operation cannot be deleted - this CLI does not delete operations`),

		deleteRefusal("etcdsnapshot", "etcd-snapshot",
			`unknown command "etcd-snapshot"; etcd-snapshot cannot be deleted - an etcd snapshot object is only Rancher's record of a snapshot file on a node or in S3; deleting the object leaves the file in place`),

		createRefusal("token", "token", manifestOf("ext.cattle.io/v1", "Token", false),
			"cannot create a token from a manifest; create tokens with '"+clierr.Rancher+" create token --dry-run' and add --apply --yes after reading the preview (the token's value is printed once)"),
		createRefusal("managementtoken", "management-token", manifestOf("management.cattle.io/v3", "Token", false),
			"cannot create a management-token from a manifest; create tokens with '"+clierr.Rancher+" create token --dry-run' and add --apply --yes after reading the preview (it creates an ext.cattle.io Token)"),
		createRefusal("kubeconfig", "kubeconfig", manifestOf("ext.cattle.io/v1", "Kubeconfig", false),
			"cannot create a kubeconfig from a manifest; create kubeconfigs with '"+clierr.Rancher+" create kubeconfig --dry-run' and add --apply --yes after reading the preview (the kubeconfig is printed once)"),

		deleteRefusal("managementcluster", "cluster",
			"unknown command \"cluster\"; a management cluster cannot be deleted - to delete a provisioning cluster (<name> is its name), run `rancher delete provisioning-cluster <name> --dry-run` and add --apply --yes after reading the preview"),
		deleteRefusal("node", "node",
			"unknown command \"node\"; node cannot be deleted - nodes are created and deleted by the machine pools of a cluster that has them (<cluster> is the cluster, <pool> its machine pool and <nodes> the number of nodes; change a machine pool's number of nodes with `rancher cluster scale <cluster> --pool <pool> --nodes <nodes> --dry-run` and add --apply --yes after reading the preview), or outside Rancher for an imported, custom or local cluster"),
		deleteRefusal("persistentvolume", "persistentvolume",
			"unknown command \"persistentvolume\"; persistentvolume cannot be deleted - a persistent volume is released when its claim is deleted; delete the persistentvolumeclaim instead"),
		deleteRefusal("event", "event",
			"unknown command \"event\"; event cannot be deleted - an event is deleted when its TTL runs out"),
		deleteRefusal("bundle", "bundle",
			"unknown command \"bundle\"; bundle cannot be deleted - this CLI does not delete bundles; deleting a GitRepo deletes the bundles Fleet created from it"),
		deleteRefusal("bundledeployment", "bundledeployment",
			"unknown command \"bundledeployment\"; bundledeployment cannot be deleted - Fleet creates and manages it from a bundle; deleting a GitRepo deletes its bundles and their bundle deployments"),
		deleteRefusal("clustergroup", "clustergroup",
			"unknown command \"clustergroup\"; clustergroup cannot be deleted - this CLI does not delete cluster groups"),
		deleteRefusal("fleetcluster", "fleet-cluster",
			"unknown command \"fleet-cluster\"; fleet-cluster cannot be deleted - a controller creates and manages it; delete the object it was created from"),
		deleteRefusal("fleetworkspace", "fleet-workspace",
			"unknown command \"fleet-workspace\"; fleet-workspace cannot be deleted - this CLI does not delete Fleet workspaces; deleting one deletes its namespace and every Fleet and provisioning object in it; a workspace with the annotation provisioning.cattle.io/managed: \"false\" is the exception"),
		deleteRefusal("setting", "setting",
			"unknown command \"setting\"; setting cannot be deleted - a Rancher setting or feature flag is changed with patch, not deleted"),
		deleteRefusal("feature", "feature",
			"unknown command \"feature\"; feature cannot be deleted - a Rancher setting or feature flag is changed with patch, not deleted"),
		deleteRefusal("roletemplate", "roletemplate",
			"unknown command \"roletemplate\"; roletemplate cannot be deleted - role templates and global roles are the roles that grant gives and revoke takes away"),
		deleteRefusal("globalrole", "globalrole",
			"unknown command \"globalrole\"; globalrole cannot be deleted - role templates and global roles are the roles that grant gives and revoke takes away"),
		deleteRefusal("capicluster", "capi-cluster",
			"unknown command \"capi-cluster\"; capi-cluster cannot be deleted - a controller creates and manages it; delete the object it was created from"),
		deleteRefusal("capimachine", "machine",
			"unknown command \"machine\"; machine cannot be deleted - a controller creates and manages it; to delete a machine of a machine pool (<cluster> is the cluster, <pool> its machine pool and <nodes> the number of nodes), change the machine pool's number of nodes with `rancher cluster scale <cluster> --pool <pool> --nodes <nodes> --dry-run` and add --apply --yes after reading the preview"),
		deleteRefusal("capimachineset", "machineset",
			"unknown command \"machineset\"; machineset cannot be deleted - a controller creates and manages it from a machine pool of a provisioning cluster (<cluster> is the cluster, <pool> its machine pool and <nodes> the number of nodes); change the machine pool's number of nodes with `rancher cluster scale <cluster> --pool <pool> --nodes <nodes> --dry-run` and add --apply --yes after reading the preview"),
		deleteRefusal("capimachinedeployment", "machinedeployment",
			"unknown command \"machinedeployment\"; machinedeployment cannot be deleted - a controller creates and manages it from a machine pool of a provisioning cluster (<cluster> is the cluster, <pool> its machine pool and <nodes> the number of nodes); change the machine pool's number of nodes with `rancher cluster scale <cluster> --pool <pool> --nodes <nodes> --dry-run` and add --apply --yes after reading the preview"),
		deleteRefusal("nodedriver", "nodedriver",
			"unknown command \"nodedriver\"; nodedriver cannot be deleted - a node driver is deactivated by setting spec.active to false, not deleted; Rancher manages the built-in drivers"),
		deleteRefusal("clusterregistrationtoken", "clusterregistrationtoken",
			"unknown command \"clusterregistrationtoken\"; clusterregistrationtoken cannot be deleted - this CLI does not delete cluster registration tokens"),
	}
}

// expectedRefusals derives, from the row table and the override table, the
// (key, verb) pairs that are refused: patch when the row sets NoPatchReason or
// the override lists a patch refusal, create when the row sets
// NoCreateViaManifest, delete when the row is not deletable and the override
// has no delete.
func expectedRefusals() map[string]bool {
	out := map[string]bool{}
	ov := kindOverrides()
	for _, k := range kinds.All() {
		o := ov[k.Key]
		if _, refused := o.refusals[verbPatch]; refused || k.NoPatchReason != "" {
			out[k.Key+" "+verbPatch] = true
		}
		if k.NoCreateViaManifest != "" {
			out[k.Key+" "+verbCreate] = true
		}
		if !k.Deletable && o.del == nil {
			out[k.Key+" "+verbDelete] = true
		}
	}
	return out
}

// TestRefusalListMatchesTheTables asserts that the list of refused verbs
// equals, both ways, the verbs expectedRefusals derives from the two tables:
// the test fails when a kind gains or loses a refusal until the list is
// updated.
func TestRefusalListMatchesTheTables(t *testing.T) {
	listed := map[string]bool{}
	for _, c := range refusalCases() {
		id := c.key + " " + c.verb
		assert.False(t, listed[id], "%s is listed twice", id)
		listed[id] = true
		row, ok := kinds.ByKey(c.key)
		require.True(t, ok, "%s is not a row key", c.key)
		assert.Equal(t, row.Name, c.name, "%s uses the row's Name", id)
	}
	assert.Equal(t, expectedRefusals(), listed)
}

// TestEveryRefusedVerbIsATypedValidationError asserts that each refused verb of
// each row, run as a complete command line, ends with a VALIDATION error whose
// message equals the entry's expected message and contains the note the schema
// manifest has for that kind and verb, and that no request reaches the server.
// Not parallel: run sets the captured command line and the test sets the
// process environment.
func TestEveryRefusedVerbIsATypedValidationError(t *testing.T) {
	exitEnv(t)
	var requests atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.NotFound(w, nil)
	}))
	defer srv.Close()
	dir := grConfigDir(t, srv)
	notes := map[string]string{}
	for _, k := range schemaManifest(t).Kinds {
		for verb, vs := range k.Verbs {
			notes[k.Key+" "+verb] = vs.Note
		}
	}

	for _, c := range refusalCases() {
		t.Run(c.key+" "+c.verb, func(t *testing.T) {
			before := requests.Load()
			args := slices.Clone(c.args)
			if c.manifest != "" {
				file := filepath.Join(t.TempDir(), "manifest.yaml")
				require.NoError(t, os.WriteFile(file, []byte(c.manifest), 0o600))
				if i := slices.Index(args, "{file}"); i >= 0 {
					args[i] = file
				}
			}
			var out, errOut bytes.Buffer
			root := grRoot(t)
			root.Writer, root.ErrWriter = &out, &errOut
			got := run(t.Context(), root, append([]string{"rancher", "--config", dir}, args...))

			require.NotNil(t, got.err, "stderr: %s", errOut.String())
			assert.Equal(t, clierr.CodeValidation, got.err.Code)
			assert.Equal(t, c.want, got.err.Message)
			assert.Contains(t, got.err.Message, notes[c.key+" "+c.verb], "the refusal has the note of the schema manifest")
			assert.Equal(t, before, requests.Load(), "the refusal must come before any request")
		})
	}
}
