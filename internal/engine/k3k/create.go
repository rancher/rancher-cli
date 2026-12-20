package k3k

import (
	"context"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type createCmd struct {
	clients engine.ClusterClientFactory
}

// NewCreate builds `create k3k-cluster <name> --cluster <c> --namespace <ns>`
// (mutating): one k3k Cluster object on the host cluster, from flags, with a
// server-side dry-run preview and a wait until the k3k controller reports
// it ready.
func NewCreate(clients engine.ClusterClientFactory) runtime.Command {
	return &createCmd{clients: clients}
}

var _ runtime.MutatingCommand = (*createCmd)(nil)

func (createCmd) Describe() runtime.Descriptor {
	k := clusterKind()
	ns := engine.NamespaceFlag(true)
	ns.Desc = "existing `namespace` of the host cluster for the k3k Cluster"
	flags := []runtime.ArgSpec{engine.ClusterFlag(true, true), ns}
	flags = append(flags, fieldFlags()...)
	flags = append(flags, waitFlags()...)
	return runtime.Descriptor{
		Name:  "create k3k-cluster",
		Usage: "Create a k3k Cluster that Rancher does not import: a virtual cluster that k3k runs on a host cluster",
		Desc: "Creates one k3k Cluster object (k3k.io) in an existing namespace of the host cluster (--cluster), " +
			"with a server-side dry-run preview, then waits until the k3k controller reports it ready. " +
			"A field that is not set by a flag keeps k3k's default. The Rancher UI form also sets storageRequestSize to 5Gi and turns on the sync of StorageClasses; " +
			"--storage-request-size 5Gi --sync-storage-classes write the same. " +
			"When the namespace has the label " + PolicyLabel + ", the command reads that VirtualClusterPolicy and, as the Rancher UI does, " +
			"writes its allowed mode, sync settings, default node selector and default affinities into the new object. " +
			"It refuses a --mode other than the policy's, and refuses --node-selector and the --sync flags, whose fields the policy replaces. " +
			"The host cluster must serve the k3k.io API (the k3k chart installs its CRDs); the preview warns when no app is installed in the namespace " +
			AppNamespace + ". The command creates only the k3k Cluster object. Rancher does not import it: it has no row in get cluster and no Rancher kubeconfig. " +
			"For a virtual cluster that Rancher manages, use `rancher create virtual-cluster` (Rancher Prime), which creates the k3k Cluster and imports it; " +
			"`rancher create virtual-cluster <name> --cluster <c> --from-k3k-cluster <ns>/<name>` imports a k3k Cluster that this command created. " +
			"On Rancher Prime, with the SUSE Virtual Clusters extension installed, the Rancher UI creates a virtual cluster and imports it in one step: " + UIRoute + ". " +
			"To install the extension, run `rancher extension add-repository rancher-ui-plugins --dry-run` (skip it when the repository is added) and add --apply after reading the preview, then run `rancher extension install virtual-clusters --dry-run` and add --apply after reading the preview. " +
			"Secret mounts, affinities, annotations, the load balancer class, the token Secret, custom CAs and resources are set from a manifest " +
			"with `rancher create resource -f <file> --cluster <c> --namespace <ns>`.",
		CommandType: runtime.Mutating,
		Args:        []runtime.ArgSpec{{Name: "name", Type: "string", Required: true, Desc: "`name` of the new k3k Cluster"}},
		Flags:       flags,
		Examples: []string{
			"rancher create k3k-cluster vc1 --cluster c-abc12 --namespace vc1 --dry-run",
			"rancher create k3k-cluster vc1 --cluster c-abc12 --namespace vc1 --storage-request-size 5Gi --sync-storage-classes --apply",
			"rancher create k3k-cluster vc2 --cluster c-abc12 --namespace vc2 --mode virtual --agents 1 --expose node-port --apply",
		},
		Destructive: "false",
		Auth:        true,
		Capability:  k.Capability,
		Shape:       runtime.ShapeText,
	}
}

// UIRoute is the route in the Rancher UI of Rancher Prime that creates a virtual
// cluster and imports it in one step. The route exists only when the SUSE
// Virtual Clusters extension is installed. The Descriptor and the warning of the
// result write it from this constant; the documents write it as this exact
// string, and a test checks each of them.
const UIRoute = "Cluster Management > Create > K3K"

// NotImportedWarning is the warning of the result of a created k3k Cluster.
// The preview does not carry it: Effect.Warnings reports conditions of the
// run, and this fact is the same for every run.
var NotImportedWarning = clierr.Text(
	"the k3k Cluster is not imported into Rancher: it has no row in get cluster and no Rancher kubeconfig. "+
		"On Rancher Prime, with the SUSE Virtual Clusters extension installed, the Rancher UI creates a virtual cluster and imports it in one step: "+UIRoute+". ",
	clierr.Lead("To install the extension, run `"), clierr.NewCommand("extension add-repository").Placeholder("rancher-ui-plugins").Flag("--dry-run"),
	clierr.Lead("` (skip it when the repository is added) and add --apply after reading the preview, then run `"), clierr.NewCommand("extension install").Placeholder("virtual-clusters").Flag("--dry-run"),
	"` and add --apply after reading the preview")

func (c *createCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	args := in.Args()
	if len(args) == 0 || args[0] == "" {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, "argument <name> is required")
	}
	name := args[0]
	namespace := in.String(engine.FlagNamespace)
	if namespace == "" {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, "--namespace is required: the existing namespace of the host cluster for the k3k Cluster")
	}
	o, err := readOptions(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	w, err := readWait(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	typed := in.String(engine.FlagCluster)
	cluster, err := engine.ResolveDownstreamCluster(ctx, c.clients, in, true)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	client, err := c.clients.Cluster(ctx, cluster)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	policy, err := readNamespacePolicy(ctx, client, namespace, typed)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	if err := o.applyPolicy(policy, namespace); err != nil {
		return safety.Effect{}, nil, err
	}
	if err := o.checkMode(policyText(policy, o.typedFlag(flagMode))); err != nil {
		return safety.Effect{}, nil, err
	}
	apps := readHostApps(ctx, client)
	if err := checkServerPort(o, apps, typed); err != nil {
		return safety.Effect{}, nil, err
	}

	k := clusterKind()
	obj := build(name, namespace, o.spec)
	eff, exec, err := engine.PlanCreate(ctx, client, k.GVR, namespace, obj, k.Redaction(), cluster, k.Name, k.K8sKind, k.Sensitive)
	if err != nil {
		return eff, exec, err
	}
	for _, warning := range append([]string{policy.warning, apps.warning(typed)}, o.warnings...) {
		if warning != "" {
			eff.Warnings = append(eff.Warnings, warning)
		}
	}
	importLine := importHint(name, namespace, typed)
	return eff, func(ctx context.Context) (runtime.Result, error) {
		res, err := exec(ctx)
		if err != nil {
			return res, err
		}
		lines := []string{importLine}
		if w.on {
			if err := waitReady(ctx, client, namespace, name, typed, w); err != nil {
				return runtime.Result{}, err
			}
			lines = []string{"ready: the Ready condition of the k3k Cluster is True", importLine}
		}
		text := runtime.MutationText(k.Name, name, "created", lines...)
		res.Text, res.StyledText = text.Text, text.StyledText
		res.Warnings = append(res.Warnings, NotImportedWarning)
		return res, nil
	}, nil
}

// importHint is the result line of create k3k-cluster that gives the command
// that imports the k3k Cluster into Rancher, a Rancher Prime command. It is
// written on every edition, without a read of the edition; NotImportedWarning
// says that Rancher does not import the k3k Cluster.
func importHint(name, namespace, cluster string) string {
	return clierr.Text(clierr.Lead("to import it on Rancher Prime, run: "),
		clierr.NewCommand("create virtual-cluster").Arg(name).FlagValue("--cluster", cluster).FlagValue("--"+flagFromK3kCluster, namespace+"/"+name).Flag("--dry-run"))
}

// checkServerPort refuses --server-port with --expose load-balancer on a host
// whose k3k is older than LoadBalancerServerPortSince, read from the app
// AppName in AppNamespace. A version that cannot be read allows it.
func checkServerPort(o options, apps hostApps, cluster string) error {
	if o.expose != "load-balancer" || !o.typedFlag(flagServerPort) || apps.version == "" || atLeast(apps.version, LoadBalancerServerPortSince) {
		return nil
	}
	return clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s with --%s load-balancer needs k3k %s or later; cluster %s has k3k %s (app %s/%s); remove --%s or upgrade k3k",
		flagServerPort, flagExpose, LoadBalancerServerPortSince, cluster, apps.version, AppNamespace, AppName, flagServerPort))
}

// build is the k3k Cluster object of the options' spec.
func build(name, namespace string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": Group + "/" + Version,
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": name, "namespace": namespace},
		"spec":       spec,
	}}
}
