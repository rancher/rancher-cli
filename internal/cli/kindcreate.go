package cli

import (
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// createCommandKinds maps each command that creates objects of a kind row,
// other than `create resource`, to the keys of those rows; a key is in one row
// at most. The create note of each of these rows gives the command this table
// has for it, before the `create resource` command.
// TestEveryCreatingCommandDeclaresItsKinds fails on a registered create
// command, or grant, that is in neither this table nor
// createCommandsWithoutAKind.
var createCommandKinds = map[clierr.CommandWord][]string{
	"create cluster":        {"provisioningcluster"},
	"create k3k-cluster":    {"k3kcluster"},
	"create kubeconfig":     {"kubeconfig"},
	"create machine-config": {"amazonec2config", "azureconfig", "digitaloceanconfig", "harvesterconfig", "vmwarevsphereconfig"},
	"create namespace":      {"namespace"},
	"create oidc-client":    {"oidcclient"},
	"create project":        {"project"},
	"create secret":         {"secret"},
	"create token":          {"token"},
	"create user":           {"user"},
	"grant":                 {"globalrolebinding", "clusterroletemplatebinding", "projectroletemplatebinding"},
}

// createCommandsWithoutAKind maps each create command that creates objects of
// no kind row, or only of rows whose create command is another command, to
// the reason.
var createCommandsWithoutAKind = map[clierr.CommandWord]string{
	"create virtual-cluster":         "it creates a k3k Cluster, a provisioning cluster, an import ConfigMap, an import Secret and an import Job, whose kinds have other create commands",
	"create resource":                "it creates an object of any kind row from a manifest; the create note of every row that accepts a manifest gives it",
	"create cloud-credential":        "no kind row: cloud credentials have commands of their own (get, patch and delete cloud-credential)",
	"create password-change-request": "no kind row: a PasswordChangeRequest completes when it is created",
}

// manifestCreatesOnlyTheObject maps the key of a row whose create command does
// more than create the object to what that command does beyond it: a
// manifest given to `create resource` creates only the object, and the create
// note of the row says so.
var manifestCreatesOnlyTheObject = map[string]string{
	"user":       "creates a same-named Secret with the password in cattle-local-user-passwords and a GlobalRoleBinding for each global role it binds",
	"oidcclient": "waits for the server to provision the client, reads its initial client secret once and prints the clientID, clientSecret, issuer and endpoints",
}

// kindCreateCommand returns the command of createCommandKinds that creates
// objects of the row with this key.
func kindCreateCommand(key string) (clierr.CommandWord, bool) {
	for cmd, keys := range createCommandKinds {
		if slices.Contains(keys, key) {
			return cmd, true
		}
	}
	return "", false
}

// kindVerbs returns the verb entries of k's row in the schema manifest, from
// the same two sources buildEntries generates commands from: the row and its
// override. Every row has the four verbs create, get, patch and delete.
func kindVerbs(k kinds.Kind, ov kindOverride) map[string]runtime.VerbState {
	return map[string]runtime.VerbState{
		"create": createVerbState(k),
		"get":    registeredVerbState(k, "get", ov),
		"patch":  registeredVerbState(k, "patch", ov),
		"delete": deleteVerbState(k, ov),
	}
}

// createVerbState is the create entry of k. A row with NoCreateViaManifest is
// refused: `create resource` refuses its manifest, and the note says what
// creates one. Every other row is available, and the note says how to create
// one (createNote). Contract and stability are the row's Binding.
func createVerbState(k kinds.Kind) runtime.VerbState {
	vs := runtime.VerbState{
		Contract:  string(k.Binding.Contract),
		Stability: string(k.Binding.Stability),
	}
	if k.NoCreateViaManifest != "" {
		vs.State = runtime.VerbRefused
		vs.Note = k.NoCreateViaManifest
		vs.NoCommandDetail = resources.CreateRefusal(k)
		vs.HintCommand = "rancher schema --kind " + k.Name
		return vs
	}
	vs.State = runtime.VerbAvailable
	vs.Note = createNote(k)
	cmd, ok := kindCreateCommand(k.Key)
	noun := k.Name + " has no create command"
	if ok || hasCreateCommandNamed(k.Name) {
		noun = "no create command has that name"
	}
	if other, creates, found := createCommandOfAnotherKind(k); found {
		noun = clierr.Text("the "+k.Name+" kind ("+kindDescription(k)+") has no create command of that name (",
			clierr.Lead("`"), clierr.NewCommand(other), "` creates "+creates+")")
	}
	vs.NoCommandDetail = noun + " - " + vs.Note
	vs.HintCommand = "rancher schema create resource"
	if ok {
		vs.HintCommand = "rancher schema " + string(cmd)
	}
	return vs
}

// hasCreateCommandNamed reports whether `create <name>` is a create command
// of createCommandKinds, whatever it creates (`create cluster` creates a
// provisioning cluster, not a management cluster).
func hasCreateCommandNamed(name string) bool {
	for cmd := range createCommandKinds {
		if string(cmd) == "create "+name {
			return true
		}
	}
	return false
}

// kindPlainNames maps the key of a row whose name alone reads as another kind
// to what the row is: the management cluster row is named cluster, which a
// reader takes for the provisioning cluster that `create cluster` creates.
var kindPlainNames = map[string]string{
	"managementcluster": "management cluster",
}

// kindDescription says what a row of k is, in a text that must not leave it
// to its name: the row's entry in kindPlainNames, else its name.
func kindDescription(k kinds.Kind) string {
	if plain, ok := kindPlainNames[k.Key]; ok {
		return "a " + plain
	}
	return "a " + k.Name
}

// createCommandOfAnotherKind returns `create <k.Name>` when it is a command of
// createCommandKinds that creates objects of other rows, with what it creates
// (`create cluster` creates a provisioning cluster, and `rancher create
// clusters` resolves to the management cluster row).
func createCommandOfAnotherKind(k kinds.Kind) (clierr.CommandWord, string, bool) {
	for cmd, keys := range createCommandKinds {
		if string(cmd) != "create "+k.Name || slices.Contains(keys, k.Key) {
			continue
		}
		other, ok := kinds.ByKey(keys[0])
		if !ok {
			return "", "", false
		}
		return cmd, "a " + strings.ReplaceAll(other.Name, "-", " "), true
	}
	return "", "", false
}

// deleteVerbState is the delete entry of k: available, or refused by its
// override, when a delete command is registered for the row; else absent with
// the row's NoDeleteReason.
func deleteVerbState(k kinds.Kind, ov kindOverride) runtime.VerbState {
	if k.Deletable || delOverrideOnNonDeletable(k, ov) {
		vs := registeredVerbState(k, "delete", ov)
		vs.NoCommandDetail = "delete " + k.Name + " is a command: to see it, run: rancher schema delete " + k.Name
		vs.HintCommand = "rancher schema delete " + k.Name
		return vs
	}
	vs := runtime.VerbState{State: runtime.VerbAbsent, Note: k.NoDeleteReason}
	subject := k.Name
	if _, ok := kindPlainNames[k.Key]; ok {
		subject = kindDescription(k)
	}
	vs.NoCommandDetail = subject + " cannot be deleted"
	if k.NoDeleteReason != "" {
		vs.NoCommandDetail += " - " + k.NoDeleteReason
	}
	vs.HintCommand = "rancher schema --kind " + k.Name
	return vs
}

// createNote is the note of the available create entry of k: what creates
// the objects of the kind (CreatedBy), the command that creates one, the
// `create resource` command for a manifest, then the row's CreateWarning.
func createNote(k kinds.Kind) string {
	before, after := "", ""
	if k.CreatedBy != "" {
		before = k.CreatedBy + "; "
	}
	if also, ok := manifestCreatesOnlyTheObject[k.Key]; ok {
		after = "; a manifest creates only the " + k.K8sKind + ", while the command also " + also
	}
	if k.CreateWarning != "" {
		after += "; " + k.CreateWarning
	}
	gates := " and add --apply after reading the preview"
	if k.Sensitive {
		gates = " and add --apply --yes after reading the preview"
	}
	if cmd, ok := kindCreateCommand(k.Key); ok {
		return clierr.Text(before+"use ", clierr.Lead("`"), clierr.NewCommand(cmd),
			"` (to see its arguments and flags", clierr.Lead(", run: `"), clierr.NewCommand("schema").Word(cmd),
			"`), or a manifest "+manifestPlaceholders(k), clierr.Lead(": run `"), manifestCreate(k), "`"+gates+after)
	}
	return clierr.Text(before+"to create one from a manifest "+manifestPlaceholders(k),
		clierr.Lead(", run `"), manifestCreate(k), "`"+gates+after)
}

// manifestCreate is the `create resource` command for a manifest of k that
// sets no metadata.namespace, with the routing flags the row needs then:
// --cluster for a downstream row or a row whose namespace is a cluster id,
// --namespace for a row with a plain namespace. A row with a default
// namespace, or with none, needs no --namespace.
func manifestCreate(k kinds.Kind) clierr.Command {
	c := clierr.NewCommand("create resource").FlagText(" -f <file>")
	if k.Scope == kinds.Downstream || k.Policy == kinds.NSCluster {
		c = c.FlagText(" --cluster <cluster>")
	}
	if k.Policy == kinds.NSPlain {
		c = c.FlagText(" --namespace <namespace>")
	}
	return c.Flag("--dry-run")
}

// manifestPlaceholders says, in parentheses, what each placeholder of
// manifestCreate(k) stands for.
func manifestPlaceholders(k kinds.Kind) string {
	text := "(<file> is the manifest file, or - for stdin"
	if k.Scope == kinds.Downstream || k.Policy == kinds.NSCluster {
		text += "; <cluster> is the cluster's id or name"
	}
	if k.Policy == kinds.NSPlain {
		text += "; <namespace> is " + namespaceMeaning(k) + "; --namespace can be left out when the manifest sets metadata.namespace"
	}
	return text + ")"
}

// namespaceMeaning is what <namespace> stands for in a create note: the first
// part of the row's NamespaceDesc (the description of its --namespace flag)
// without the backticks, with "the " in front when it starts with no article;
// "the namespace of the object" when the row has no NamespaceDesc.
func namespaceMeaning(k kinds.Kind) string {
	if k.NamespaceDesc == "" {
		return "the namespace of the object"
	}
	first, _, _ := strings.Cut(k.NamespaceDesc, ";")
	first = strings.ReplaceAll(first, "`", "")
	if !strings.HasPrefix(first, "the ") && !strings.HasPrefix(first, "a ") && !strings.HasPrefix(first, "an ") {
		first = "the " + first
	}
	return first
}
