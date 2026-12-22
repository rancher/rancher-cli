package k3k

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// flagFromK3kCluster is the flag of create virtual-cluster that imports an
// existing k3k Cluster instead of creating one.
const flagFromK3kCluster = "from-k3k-cluster"

// virtualTimeout is the default --timeout of create virtual-cluster: the
// start of the k3k Cluster, the import Job and the connection of the Rancher
// cluster agent.
const virtualTimeout = 15 * time.Minute

// The defaults of the Rancher UI form that differ from k3k's: create
// virtual-cluster writes them when no flag sets the field.
const (
	uiStorageRequestSize = "5Gi"
	uiSyncStorageClasses = true
)

type createVirtualCmd struct {
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
}

// NewCreateVirtualCluster builds `create virtual-cluster <name> --cluster <c>
// --namespace <ns>` (mutating, Rancher Prime): the provisioning cluster in
// fleet-default first, then on the host cluster the k3k Cluster and the import
// ConfigMap, Secret and Job, each with two labels whose values are the Rancher
// cluster id and the uid of the provisioning cluster, each with its own
// server-side dry-run in one preview, and a wait until the Rancher cluster is
// Active.
func NewCreateVirtualCluster(clients engine.ClusterClientFactory, roots engine.RootClientFactory) runtime.Command {
	return &createVirtualCmd{clients: clients, roots: roots}
}

var _ runtime.MutatingCommand = (*createVirtualCmd)(nil)

// virtualFieldFlags are the field flags of create k3k-cluster with the
// defaults that create virtual-cluster writes, the Rancher UI form's.
func virtualFieldFlags() []runtime.ArgSpec {
	flags := fieldFlags()
	for i := range flags {
		switch flags[i].Name {
		case flagStorageRequestSize:
			flags[i].Desc = "storage `size` of the server's PersistentVolumeClaim, a Kubernetes quantity; immutable (default " + uiStorageRequestSize + ")"
		case flagSyncStorageClasses:
			flags[i].Desc = "k3k's sync of StorageClasses; --" + flagSyncStorageClasses + "=false turns it off; refused in a namespace under a policy (default true)"
		}
	}
	return flags
}

func (createVirtualCmd) Describe() runtime.Descriptor {
	ns := engine.NamespaceFlag(false)
	ns.Desc = "existing `namespace` of the host cluster for the k3k Cluster; required without --" + flagFromK3kCluster
	host := engine.ClusterFlag(true, true)
	host.Desc = "host cluster `id|name`, a downstream cluster that is not a virtual cluster"
	flags := []runtime.ArgSpec{host, ns,
		{Name: flagFromK3kCluster, Type: "string", Desc: "import this existing k3k Cluster, `namespace/name`, instead of creating one; its name is the virtual cluster's"},
	}
	flags = append(flags, virtualFieldFlags()...)
	flags = append(flags,
		runtime.ArgSpec{Name: flagWait, Type: "bool", Desc: "wait until the Rancher cluster is Active (default true; --wait=false returns once the objects are created)"},
		runtime.ArgSpec{Name: flagTimeout, Type: "string", Desc: "wait `timeout`, a positive duration, e.g. 30m (default 15m)"},
	)
	return runtime.Descriptor{
		Name:  "create virtual-cluster",
		Usage: "Create a virtual cluster that Rancher manages: a k3k Cluster on a host cluster, imported into Rancher",
		Desc: "Creates a virtual cluster on Rancher Prime: a k3k Cluster (k3k.io) in an existing namespace of the host cluster (--cluster), " +
			"a provisioning cluster of the same name in " + provisioning.ClusterNamespace + " with the annotations that the Rancher UI writes, and on the host the ConfigMap, Secret and Job import-<name> (the Secret has the manifest URL of the Rancher cluster agent, which the Job reads from it), " +
			"which install the Rancher cluster agent in the virtual cluster. In the Rancher UI, Create a Virtual Cluster (K3K) needs the SUSE Virtual Clusters extension; this command needs no extension. Each object has its own server-side dry-run in the preview; " +
			"--apply creates the provisioning cluster first, waits for its Rancher cluster id, then creates the objects on the host, each with the labels " +
			provisioning.LabelVirtualClusterID + " (the Rancher cluster id) and " + provisioning.LabelVirtualClusterUID + " (the uid of the provisioning cluster), " +
			"and waits until the k3k Cluster is ready, the Job is complete and the Rancher cluster is Active. " +
			"The fields of the k3k Cluster come from the flags of `rancher create k3k-cluster`, with the Rancher UI form's defaults: storageRequestSize 5Gi and the sync of StorageClasses on. " +
			"A namespace under a VirtualClusterPolicy works as for `rancher create k3k-cluster`. " +
			"--" + flagFromK3kCluster + " <namespace>/<name> imports an existing k3k Cluster instead, takes no field flag and does not label it. " +
			"The Job verifies Rancher's certificate (with the CA certificates of the setting cacerts when it has a value). " +
			"When the command runs again after a failure, it keeps the objects that exist and creates the rest. It ends with CONFLICT before any write when the ConfigMap, Secret or Job import-<name> exists without those labels, and when a k3k Cluster exists without them and --" + flagFromK3kCluster + " is not given. " +
			"It replaces an import Job or ConfigMap that has those labels and differs from the one that this CLI writes; writing the Secret or replacing an object requires --yes. A virtual cluster of that name whose Rancher cluster is Active ends with CONFLICT; when the command cannot read that Rancher cluster, it stops with the error of the read before any write. " +
			"Use `rancher create k3k-cluster` for a k3k Cluster that is not imported into Rancher. " +
			"`rancher delete virtual-cluster` deletes the provisioning cluster and the objects on the host that have those labels; a kubeconfig of the virtual cluster comes from `rancher kubeconfig --cluster <name>`.",
		CommandType: runtime.Mutating,
		Args:        []runtime.ArgSpec{{Name: "name", Type: "string", Required: true, Desc: "`name` of the new virtual cluster, its k3k Cluster and its provisioning cluster"}},
		Flags:       flags,
		Examples: []string{
			"rancher create virtual-cluster vc1 --cluster c-abc12 --namespace vc1 --dry-run",
			"rancher create virtual-cluster vc1 --cluster c-abc12 --namespace vc1 --mode virtual --agents 1 --apply",
			"rancher create virtual-cluster vc2 --cluster c-abc12 --from-k3k-cluster vc2/vc2 --dry-run",
		},
		Destructive: "dependsOnInput",
		Auth:        true,
		Capability:  clusterKind().Capability,
		Edition:     runtime.EditionRequirement{Feature: VirtualClustersFeature},
		Shape:       runtime.ShapeText,
	}
}

// virtualTarget is what one run of create virtual-cluster acts on.
type virtualTarget struct {
	name, namespace string
	// host is the id of the host cluster, typed its value of --cluster, and
	// hostDisplay its display name for the annotation.
	host, typed, hostDisplay string
	from                     bool
	// existingRefused is true when neither the Kubernetes API nor Steve let
	// the caller read the provisioning cluster of the name.
	existingRefused bool
}

// k3kClusterRef is the value of --from-k3k-cluster that imports the k3k Cluster
// of the run: its namespace and name.
func (t virtualTarget) k3kClusterRef() string { return t.namespace + "/" + t.name }

// plannedObject is one object of the preview: its kind row name, its
// namespace and name, what the run does with it, and how.
type plannedObject struct {
	kind, namespace, name string
	outcome               string
	// gvr is the resource of the object.
	gvr schema.GroupVersionResource
	// body is what execute creates on the host cluster, without the labels
	// and, for the Secret, without the manifest URL; nil for the provisioning
	// cluster and for an object that exists.
	body *unstructured.Unstructured
	// create creates the provisioning cluster; execute creates every host
	// object from its body. Nil for an object that exists.
	create runtime.ExecuteFunc
	// replace deletes the existing object first, with its resourceVersion.
	replace func(ctx context.Context) error
	// uid is the uid of the provisioning cluster that the run reads or
	// creates; the read of its cluster registration token checks it.
	uid string
}

func (p plannedObject) object() safety.Object {
	name := p.name
	if p.namespace != "" {
		name = p.namespace + "/" + p.name
	}
	return safety.Object{Kind: p.kind, Name: name, Outcome: p.outcome}
}

func (c *createVirtualCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	args := in.Args()
	if len(args) == 0 || args[0] == "" {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, "argument <name> is required")
	}
	t := virtualTarget{name: args[0], typed: in.String(engine.FlagCluster)}
	var o options
	if from := in.String(flagFromK3kCluster); from != "" {
		ns, err := readFromK3kCluster(in, from, t.name)
		if err != nil {
			return safety.Effect{}, nil, err
		}
		t.namespace, t.from = ns, true
	} else {
		t.namespace = in.String(engine.FlagNamespace)
		if t.namespace == "" {
			return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, "--namespace is required without --"+flagFromK3kCluster+": the existing namespace of the host cluster for the k3k Cluster")
		}
		var err error
		if o, err = readOptions(in); err != nil {
			return safety.Effect{}, nil, err
		}
	}
	w, err := readWaitWith(in, virtualTimeout, "15m")
	if err != nil {
		return safety.Effect{}, nil, err
	}
	if t.host, err = engine.ResolveDownstreamCluster(ctx, c.clients, in, true); err != nil {
		return safety.Effect{}, nil, err
	}
	if t.host == engine.LocalCluster {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation,
			"--cluster local: a virtual cluster runs on a downstream cluster, and the Rancher UI does not offer the local cluster as a host; give another cluster")
	}
	local, err := c.clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	if err := c.checkHost(ctx, local, &t); err != nil {
		return safety.Effect{}, nil, err
	}
	hostClient, err := c.clients.Cluster(ctx, t.host)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	existing, refused, err := readExistingVirtualCluster(ctx, local, c.roots, t)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	t.existingRefused = refused
	if existing != nil {
		if id, _, _ := unstructured.NestedString(existing.Object, "status", "clusterName"); id != "" {
			active, err := c.active(ctx, id)
			if err != nil {
				return safety.Effect{}, nil, err
			}
			if active {
				return safety.Effect{}, nil, clierr.New(clierr.CodeConflict, fmt.Sprintf("virtual cluster %s exists and is imported", t.name))
			}
		}
	}
	return c.plan(ctx, local, hostClient, t, o, existing, w)
}

// readFromK3kCluster reads --from-k3k-cluster, <namespace>/<name>: the name
// part must be the virtual cluster's name, and --namespace and every field
// flag are refused with it. It returns the namespace.
func readFromK3kCluster(in runtime.Input, from, name string) (string, error) {
	ns, k3kName, ok := strings.Cut(from, "/")
	if !ok || ns == "" || k3kName == "" || strings.Contains(k3kName, "/") {
		return "", clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s %q is not namespace/name, e.g. vc1/vc1", flagFromK3kCluster, from))
	}
	if k3kName != name {
		return "", clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s %s: the k3k Cluster's name %s differs from the virtual cluster's name %s; "+
			"the Rancher UI gives both one name, and delete virtual-cluster finds the k3k Cluster by it; give %s as the name", flagFromK3kCluster, from, k3kName, name, k3kName))
	}
	if in.IsSet(engine.FlagNamespace) {
		return "", clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s conflicts with --namespace: the namespace is the part of --%s before the slash; remove --namespace", flagFromK3kCluster, flagFromK3kCluster))
	}
	for _, f := range fieldFlags() {
		if in.IsSet(f.Name) {
			return "", clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s imports the k3k Cluster as it is and takes no flag that sets one of its fields; remove --%s", flagFromK3kCluster, f.Name))
		}
	}
	return ns, nil
}

// checkHost refuses a host cluster that is a virtual cluster, as the Rancher
// UI leaves them out of its host list, and reads the host's display name for
// the annotation ui.rancher/parent-cluster-display, which the Rancher UI shows
// as the parent cluster of the virtual cluster. A host with no display name is
// shown by its id; a read of the host that fails stops the command before any
// write, with the error of the read. The provisioning clusters are listed
// through the Kubernetes API and, after a 403, through Steve, which lists what
// the caller can get. The command stops before any write (hostListError,
// hostNotListedError) when neither lets the caller list them, and when the
// Kubernetes API refused the list and the list of Steve has no provisioning
// cluster of the host.
func (c *createVirtualCmd) checkHost(ctx context.Context, local engine.ClusterClient, t *virtualTarget) error {
	t.hostDisplay = t.host
	obj, err := steve.GetCluster(ctx, steve.RootFactoryGetter(c.roots), t.host)
	if err != nil {
		return err
	}
	if display, _, _ := unstructured.NestedString(obj.Object, "spec", "displayName"); display != "" {
		t.hostDisplay = display
	}
	items, refused, err := listProvisioningClusters(ctx, local, c.roots)
	if err != nil {
		return hostListError(t.typed, err, "nothing was written")
	}
	virtual, err := checkProvisioningClusterOfHost(items, refused, t.host, t.typed, "nothing was written")
	if err != nil {
		return err
	}
	if virtual != nil {
		return clierr.New(clierr.CodeValidation, fmt.Sprintf("cluster %s is a virtual cluster (provisioning cluster %s/%s has the annotation %s or %s), and a virtual cluster cannot be the host of another; give another --cluster",
			t.typed, virtual.GetNamespace(), virtual.GetName(), provisioning.AnnotationProvider, provisioning.AnnotationParentCluster))
	}
	return nil
}

// readExistingVirtualCluster reads the provisioning cluster of the virtual
// cluster: nil when there is none, or when neither the Kubernetes API nor
// Steve lets the caller get it (a caller who may create clusters gets the
// ones that it owns only): the server-side dry-run of the create then decides,
// and its 409 is CONFLICT. One that is not a virtual cluster of this host and
// namespace is refused with CONFLICT and the annotation that differs.
func readExistingVirtualCluster(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory, t virtualTarget) (obj *unstructured.Unstructured, refused bool, err error) {
	obj, err = readProvisioningCluster(ctx, local, roots, t.name)
	switch {
	case clierr.IsNotFound(err):
		return nil, false, nil
	case forbidden(err):
		return nil, true, nil
	case err != nil:
		return nil, false, err
	}
	vc, ok := provisioning.ReadVirtualCluster(obj)
	if !ok {
		return nil, false, clierr.New(clierr.CodeConflict, fmt.Sprintf("provisioning cluster %s/%s exists and is not a virtual cluster (its annotation %s is not %s); give the virtual cluster another name",
			provisioning.ClusterNamespace, t.name, provisioning.AnnotationProvider, provisioning.ProviderK3k))
	}
	for _, d := range []struct{ annotation, have, want string }{
		{provisioning.AnnotationParentCluster, vc.Host, t.host},
		{provisioning.AnnotationK3kNamespace, vc.Namespace, t.namespace},
	} {
		if d.have != d.want {
			return nil, false, clierr.New(clierr.CodeConflict, fmt.Sprintf("virtual cluster %s exists with the annotation %s %q, not %q; give the virtual cluster another name",
				t.name, d.annotation, d.have, d.want))
		}
	}
	return obj, false, nil
}

// active reports whether the management cluster id is Active: the state
// Steve serves for it, which the Rancher UI shows for an imported cluster.
// A read that fails returns its error: when the command runs again and cannot
// tell whether the import is done, it stops before any write.
func (c *createVirtualCmd) active(ctx context.Context, id string) (bool, error) {
	obj, err := steve.GetCluster(ctx, steve.RootFactoryGetter(c.roots), id)
	if err != nil {
		return false, err
	}
	return steve.ObjectState(obj) == "active", nil
}

// differingFlags is the warning for the typed field flags whose fields differ
// from the fields of an existing k3k Cluster, "" when none differ.
func differingFlags(o options, existing *unstructured.Unstructured, t virtualTarget) string {
	spec, _, _ := unstructured.NestedMap(existing.Object, "spec")
	var differ []string
	for _, f := range o.typed {
		field, ok := flagField(f)
		if !ok {
			continue
		}
		want, _, _ := unstructured.NestedFieldNoCopy(o.spec, field...)
		have, _, _ := unstructured.NestedFieldNoCopy(spec, field...)
		if !reflect.DeepEqual(normalize(want), normalize(have)) {
			differ = append(differ, "--"+f)
		}
	}
	if len(differ) == 0 {
		return ""
	}
	return clierr.Text(fmt.Sprintf("k3k Cluster %s/%s exists and the command keeps it as it is; these flags differ from its spec: %s", t.namespace, t.name, strings.Join(differ, ", ")),
		clierr.Lead("; to change it, run: "),
		clierr.NewCommand("patch k3k-cluster").Arg(t.name).FlagValue("--cluster", t.typed).FlagValue("--namespace", t.namespace).FlagText(" --patch <patch>").Flag("--dry-run"))
}

// normalize makes the numbers of a flag value and of a server's object
// comparable: JSON numbers decode as int64 or float64.
func normalize(v any) any {
	switch n := v.(type) {
	case int64:
		return float64(n)
	case int:
		return float64(n)
	}
	return v
}

// plan is the run that writes: the provisioning cluster is created first, and
// what exists on the host is kept when it has the labels of the provisioning
// cluster, else the run ends with CONFLICT before any write. The rest is
// created with the two labels, and an import ConfigMap or Job that has the
// labels and differs from this CLI's is replaced. The dry-runs are in the order
// provisioning cluster, k3k Cluster, ConfigMap, Job, Secret.
func (c *createVirtualCmd) plan(ctx context.Context, local, hostClient engine.ClusterClient, t virtualTarget, o options, existing *unstructured.Unstructured, w wait) (safety.Effect, runtime.ExecuteFunc, error) {
	var warnings []string
	var planned []plannedObject
	var diff []safety.DiffEntry
	mode := ""

	k := clusterKind()
	k3kObj, err := hostClient.Get(ctx, k.GVR, t.namespace, t.name)
	var k3kBody *unstructured.Unstructured
	switch {
	case err == nil:
		mode, _, _ = unstructured.NestedString(k3kObj.Object, "spec", "mode")
		if !t.from {
			if w := differingFlags(o, k3kObj, t); w != "" {
				warnings = append(warnings, w)
			}
		}
		if status, reason, _, ok := readyCondition(k3kObj); !ok || status != "True" {
			warnings = append(warnings, fmt.Sprintf("k3k Cluster %s/%s is not ready (Ready %s%s): the import Job cannot reach a virtual cluster that is not running, and the Job waits for it",
				t.namespace, t.name, orNone(status), parens(reason)))
		}
	case clierr.IsNotFound(err) && t.from:
		return safety.Effect{}, nil, clierr.New(clierr.CodeNotFound, fmt.Sprintf("k3k Cluster %s/%s does not exist on cluster %s", t.namespace, t.name, t.typed)).
			WithHintCommand(clierr.NewCommand("get").Word(k.Word()).FlagValue("--cluster", t.typed).FlagValue("--namespace", t.namespace))
	case clierr.IsNotFound(err):
		policy, err := readNamespacePolicy(ctx, hostClient, t.namespace, t.typed)
		if err != nil {
			return safety.Effect{}, nil, err
		}
		o.applyUIDefaults()
		if err := o.applyPolicy(policy, t.namespace); err != nil {
			return safety.Effect{}, nil, err
		}
		if err := o.checkMode(policyText(policy, o.typedFlag(flagMode))); err != nil {
			return safety.Effect{}, nil, err
		}
		apps := readHostApps(ctx, hostClient)
		if err := checkServerPort(o, apps, t.typed); err != nil {
			return safety.Effect{}, nil, err
		}
		for _, warning := range append([]string{policy.warning, apps.warning(t.typed)}, o.warnings...) {
			if warning != "" {
				warnings = append(warnings, warning)
			}
		}
		k3kBody = build(t.name, t.namespace, o.spec)
		mode = o.mode()
	default:
		return safety.Effect{}, nil, err
	}
	if mode == "" {
		mode = "shared"
	}

	pk := kindRow("provisioningcluster")
	b := binding{newCluster: existing == nil}
	if existing != nil {
		if err := checkCreator(ctx, local, existing); err != nil {
			return safety.Effect{}, nil, err
		}
		b.id, _, _ = unstructured.NestedString(existing.Object, "status", "clusterName")
		b.uid = string(existing.GetUID())
		planned = append(planned, plannedObject{kind: pk.Name, gvr: pk.GVR, namespace: provisioning.ClusterNamespace, name: t.name, outcome: safety.OutcomeExists, uid: b.uid})
	} else {
		obj := provisioningCluster(t, mode)
		if warning := provisioning.SetCreatorID(ctx, local, obj); warning != "" {
			warnings = append(warnings, warning)
		}
		eff, exec, err := planObjectCreate(ctx, local, pk, provisioning.ClusterNamespace, obj, engine.LocalCluster)
		if err != nil {
			if ce := clierr.From(err); ce.Code == clierr.CodeConflict && t.existingRefused {
				return safety.Effect{}, nil, ce.WithMessage(ce.Message + "; a provisioning cluster " + provisioning.ClusterNamespace + "/" + t.name +
					" exists that you cannot read; give the virtual cluster another name")
			}
			return safety.Effect{}, nil, err
		}
		diff = append(diff, prefixed(pk.Name, eff.Diff)...)
		planned = append(planned, plannedObject{kind: pk.Name, gvr: pk.GVR, namespace: provisioning.ClusterNamespace, name: t.name, outcome: safety.OutcomeWillBeCreated, create: exec})
	}

	k3kPlan := plannedObject{kind: k.Name, gvr: k.GVR, namespace: t.namespace, name: t.name, body: k3kBody}
	switch {
	case k3kBody != nil:
		eff, _, err := planObjectCreate(ctx, hostClient, k, t.namespace, withBindingLabels(k3kBody, b.labels()), t.host)
		if err != nil {
			return safety.Effect{}, nil, err
		}
		diff = append(diff, prefixed(k.Name, eff.Diff)...)
		k3kPlan.outcome, k3kPlan.create = safety.OutcomeWillBeCreated, createLater
	case t.from:
		k3kPlan.outcome = safety.OutcomeExists
		if !b.matches(k3kObj) {
			warnings = append(warnings, clierr.Text(fmt.Sprintf("k3k Cluster %s/%s is imported as it is, without the labels %s and %s, which have the Rancher cluster id and the uid of provisioning cluster %s/%s as their values: the command delete virtual-cluster deletes the Rancher cluster and the import objects that have those labels, and leaves this k3k Cluster",
				t.namespace, t.name, provisioning.LabelVirtualClusterID, provisioning.LabelVirtualClusterUID, provisioning.ClusterNamespace, t.name),
				clierr.Lead("; to preview its delete, run: "), previewDeleteCommand("k3kcluster", t.typed, t.namespace, t.name)))
		}
	default:
		if err := b.refuseExisting(k3kObj, "k3kcluster", t); err != nil {
			return safety.Effect{}, nil, err
		}
		k3kPlan.outcome = safety.OutcomeExists
	}
	planned = append(planned, k3kPlan)

	settings := readImportSettings(ctx, local, c.roots)
	warnings = append(warnings, settings.warnings...)
	imp := buildImport(t.name, t.namespace, shellImage(settings.shellImage, settings.registry), settings.ca, importURLPlaceholder)
	cmPlan, cmReplaced, err := planConfigMap(ctx, hostClient, imp, t, b)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	jobPlan, err := planJob(ctx, hostClient, imp, t, cmReplaced, b)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	secretPlan, err := planSecret(ctx, hostClient, imp, t, jobPlan.outcome == safety.OutcomeExists, b)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	planned = append(planned, cmPlan, secretPlan, jobPlan)
	image, _, _ := unstructured.NestedSlice(imp.job.Object, "spec", "template", "spec", "containers")
	if jobPlan.outcome != safety.OutcomeExists && len(image) > 0 {
		diff = append(diff, safety.DiffEntry{Path: kindRow("job").Name + ":spec.template.spec.containers[0].image", To: image[0].(map[string]any)["image"]})
	}
	if warning := previewWarning(t, b, secretPlan.create != nil); warning != "" {
		warnings = append(warnings, warning)
	}
	warnings = append(warnings, fmt.Sprintf("the k3k Cluster, the ConfigMap, the Secret and the Job are on host cluster %s in namespace %s", t.typed, t.namespace))

	// A Secret that the run writes makes the change destructive, as
	// create secret is.
	destructive := cmPlan.replace != nil || jobPlan.replace != nil || secretPlan.create != nil
	objs := make([]safety.Object, 0, len(planned))
	for _, p := range planned {
		objs = append(objs, p.object())
	}
	eff := safety.Effect{
		Action: safety.ActionCreate, PreviewSource: safety.PreviewServerDryRun,
		Target: pk.GVR.Resource + "/" + t.name, DisplayKind: pk.Name, DisplayName: t.name,
		Cluster: engine.LocalCluster, Diff: diff, ConflictDetection: true, Reversible: true,
		Destructive: destructive, Objects: objs, Warnings: warnings,
	}
	return eff, c.execute(local, hostClient, t, planned, imp, w), nil
}

// previewWarning is the one warning of a preview about what differs between
// the dry-run bodies and the objects that --apply creates: the labels that
// have a placeholder, and the key url of the Secret. It is "" when neither
// applies.
func previewWarning(t virtualTarget, b binding, secret bool) string {
	var parts []string
	if b.placeholders() {
		text := fmt.Sprintf("the objects that --apply creates on host cluster %s get the labels %s and %s; the dry-runs of the preview have the placeholder %s in place of the Rancher cluster id",
			t.typed, provisioning.LabelVirtualClusterID, provisioning.LabelVirtualClusterUID, provisioning.PlaceholderRancherClusterID)
		if b.newCluster {
			text += fmt.Sprintf(" and %s in place of the uid of provisioning cluster %s/%s, which --apply creates first",
				provisioning.PlaceholderProvisioningClusterUID, provisioning.ClusterNamespace, t.name)
		} else {
			text += fmt.Sprintf(": provisioning cluster %s/%s has no status.clusterName yet, and --apply waits until Rancher sets it", provisioning.ClusterNamespace, t.name)
		}
		parts = append(parts, text)
	}
	if secret {
		parts = append(parts, fmt.Sprintf("the Secret %s/%s that --apply creates has in its key %s the manifest URL of the Rancher cluster agent, which the command reads during --apply and never shows; the Job reads it into %s",
			t.namespace, importName(t.name), urlKey, importURLVariable))
	}
	return strings.Join(parts, "; ")
}

// checkCreator refuses to import into a provisioning cluster that another
// user created: the import installs the agent of that Rancher cluster in the
// virtual cluster, and the creator of a Rancher cluster is its owner. The
// provisioning cluster is used only when its creatorId annotation is the
// caller's user ID.
func checkCreator(ctx context.Context, local engine.ClusterClient, existing *unstructured.Unstructured) error {
	creator := provisioning.CreatorID(existing)
	caller, err := provisioning.CallerID(ctx, local)
	if err != nil {
		ce := clierr.From(err)
		return clierr.New(ce.Code, fmt.Sprintf("cannot read your user ID to compare it with the creator of provisioning cluster %s/%s: %s",
			provisioning.ClusterNamespace, existing.GetName(), ce.Message)).WithRetryable(ce.Retryable)
	}
	if creator != caller {
		if creator == "" {
			creator = "no creator"
		}
		return clierr.New(clierr.CodeConflict, fmt.Sprintf("provisioning cluster %s/%s exists and its field.cattle.io/creatorId is %s, not your user ID %s: "+
			"the command imports only into a Rancher cluster that you created; give the virtual cluster another name",
			provisioning.ClusterNamespace, existing.GetName(), clierr.IDText(creator), caller))
	}
	return nil
}

// applyUIDefaults writes the defaults of the Rancher UI form for the fields
// that no flag sets: storageRequestSize 5Gi, unless the persistence is
// ephemeral, and the sync of StorageClasses on. A namespace's policy that sets
// spec.sync replaces the second (applyPolicy runs after).
func (o *options) applyUIDefaults() {
	persistence, _ := o.spec["persistence"].(map[string]any)
	if !o.typedFlag(flagStorageRequestSize) && persistence["type"] != "ephemeral" {
		setNested(o.spec, uiStorageRequestSize, "persistence", "storageRequestSize")
	}
	if !o.typedFlag(flagSyncStorageClasses) {
		setNested(o.spec, uiSyncStorageClasses, "sync", "storageClasses", "enabled")
	}
}

// provisioningCluster is the provisioning cluster of the virtual cluster, with
// no spec and the annotations of the Rancher UI.
func provisioningCluster(t virtualTarget, mode string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "provisioning.cattle.io/v1",
		"kind":       "Cluster",
		"metadata": map[string]any{
			"name":      t.name,
			"namespace": provisioning.ClusterNamespace,
			"annotations": map[string]any{
				provisioning.AnnotationProvider:                  provisioning.ProviderK3k,
				provisioning.AnnotationParentCluster:             t.host,
				provisioning.AnnotationParentClusterDisplay:      t.hostDisplay,
				provisioning.AnnotationK3kNamespace:              t.namespace,
				provisioning.AnnotationK3kMode:                   mode,
				provisioning.AnnotationImportedVersionManagement: "false",
			},
		},
	}}
}

// prefixed puts the kind in front of each path of an object's diff: the
// preview lists the fields of several objects.
func prefixed(kind string, diff []safety.DiffEntry) []safety.DiffEntry {
	out := make([]safety.DiffEntry, len(diff))
	for i, d := range diff {
		d.Path = kind + ":" + d.Path
		out[i] = d
	}
	return out
}

func orNone(s string) string {
	if s == "" {
		return "not set"
	}
	return s
}

func parens(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// flagField is the path under spec that a field flag writes, for the
// comparison with an existing k3k Cluster.
func flagField(flag string) ([]string, bool) {
	paths := map[string][]string{
		flagMode: {"mode"}, flagServers: {"servers"}, flagAgents: {"agents"}, flagVersion: {"version"},
		flagPersistenceType: {"persistence", "type"}, flagStorageClassName: {"persistence", "storageClassName"},
		flagStorageRequestSize: {"persistence", "storageRequestSize"}, flagClusterCIDR: {"clusterCIDR"},
		flagServiceCIDR: {"serviceCIDR"}, flagClusterDNS: {"clusterDNS"}, flagTLSSAN: {"tlsSANs"},
		flagServerArg: {"serverArgs"}, flagAgentArg: {"agentArgs"}, flagServerEnv: {"serverEnvs"},
		flagAgentEnv: {"agentEnvs"}, flagNodeSelector: {"nodeSelector"},
		flagSyncIngresses: {"sync", "ingresses", "enabled"}, flagSyncPriorityClasses: {"sync", "priorityClasses", "enabled"},
		flagSyncStorageClasses: {"sync", "storageClasses", "enabled"},
		flagExpose:             {"expose"}, flagServerPort: {"expose"}, flagEtcdPort: {"expose"}, flagIngressClassName: {"expose"},
	}
	p, ok := paths[flag]
	return p, ok
}
