package k3k

import (
	"context"
	"fmt"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const virtualClusterKind = "virtual-cluster"

// VirtualClusterDeleteFailure is the details payload of a `delete
// virtual-cluster` that stopped after it started: the provisioning cluster and
// each object on the host cluster, with what happened to each. When the server
// accepted a delete and the wait after it ended with an error, the committed
// details sit beside the objects; nil otherwise.
type VirtualClusterDeleteFailure struct {
	Objects []safety.Object `json:"objects"`
	*clierr.CommittedContextDetails
}

// TextDetails lists each outcome with the names that have it, then the
// committed lines.
func (p VirtualClusterDeleteFailure) TextDetails() []clierr.DetailLine {
	lines := runtime.ObjectDetailLines(p.Objects, "")
	if p.CommittedContextDetails != nil {
		lines = append(lines, p.CommittedContextDetails.TextDetails()...)
	}
	return lines
}

// MapText maps the message of every object, which can have the text of the
// error that a delete failed with, and with it a remedy command, and the recovery of
// the committed details. The names are the server's, the kind, outcome and code are
// the CLI's own words. The committed details are mapped on a copy.
func (p VirtualClusterDeleteFailure) MapText(f func(string) string) clierr.TextDetails {
	objects := make([]safety.Object, len(p.Objects))
	for i, o := range p.Objects {
		o.Message = f(o.Message)
		objects[i] = o
	}
	p.Objects = objects
	if p.CommittedContextDetails != nil {
		if mapped, ok := p.CommittedContextDetails.MapText(f).(clierr.CommittedContextDetails); ok {
			p.CommittedContextDetails = &mapped
		}
	}
	return p
}

type deleteVirtualCmd struct {
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
	// memo is the read of ResolveCapability, which the Plan of the same run
	// takes: Run calls the two in that order, and one read binds the
	// capability check and the preview to the same object.
	memo *virtualClusterRead
}

// NewDeleteVirtualCluster builds `delete virtual-cluster <name>` (mutating):
// the provisioning cluster fleet-default/<name> on the local cluster, then the
// Job, the ConfigMap and the Secret import-<name> and the k3k Cluster <name>
// on the host cluster that have the labels of the provisioning cluster, each
// with a resourceVersion precondition from its read and a server-side dry-run
// preview. A host object without those labels is listed, not deleted.
func NewDeleteVirtualCluster(clients engine.ClusterClientFactory, roots engine.RootClientFactory) runtime.Command {
	return &deleteVirtualCmd{clients: clients, roots: roots}
}

var (
	_ runtime.MutatingCommand    = (*deleteVirtualCmd)(nil)
	_ runtime.CapabilityResolver = (*deleteVirtualCmd)(nil)
)

func (*deleteVirtualCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "delete virtual-cluster",
		Usage: "Delete a virtual cluster: its Rancher cluster and its objects on the host cluster that are labeled for it",
		Desc: "Deletes a virtual cluster in this order: the provisioning cluster fleet-default/<name>, which is its Rancher cluster, " +
			"then on the host cluster, in the namespace of its k3k Cluster, each of the Job, the ConfigMap and the Secret import-<name> and the k3k Cluster <name> that has the labels " +
			provisioning.LabelVirtualClusterID + " (the Rancher cluster id) and " + provisioning.LabelVirtualClusterUID + " (the uid of the provisioning cluster). `rancher create virtual-cluster` writes these labels. " +
			"A host object that does not have them, or has other values, is listed as not deleted, with the command that previews its delete. " +
			"The namespace stays. The host cluster and the namespace come from the annotations " + provisioning.AnnotationParentCluster + " and " +
			provisioning.AnnotationK3kNamespace + " of the provisioning cluster, which must have the annotation " +
			provisioning.AnnotationProvider + ": " + provisioning.ProviderK3k + ". " +
			"An object that is already gone is listed as already gone, and the command goes on with the next one. " +
			"Every delete carries a resourceVersion precondition from the command's read of the object, and the preview is a server-side dry-run of each delete. " +
			"A host object that you cannot get stops the command before any delete. " +
			"The command stops before any delete when it cannot read the management cluster of the host cluster through the Steve API. " +
			"By default the command waits until every object that it deleted is gone, within --timeout (a positive duration, default 5m) from the first delete; " +
			"--wait=false returns once the server accepts the requests. " +
			"When a delete fails, the command stops, and the error lists the outcome of every object.",
		Args:  []runtime.ArgSpec{{Name: "name", Type: "string", Required: true, Desc: "`name` of the virtual cluster, its provisioning cluster in " + provisioning.ClusterNamespace}},
		Flags: resources.DeleteWaitFlags("every object that it deleted is gone"),
		Examples: []string{
			"rancher delete virtual-cluster vc1 --dry-run",
			"rancher delete virtual-cluster vc1 --apply --yes",
		},
		CommandType: runtime.Mutating,
		Destructive: "true",
		Auth:        true,
		Edition:     runtime.EditionRequirement{Feature: VirtualClustersFeature},
		Shape:       runtime.ShapeText,
	}
}

// ResolveCapability is the requirement of the k3k-cluster row, read on the host
// cluster of the annotation of the provisioning cluster: the host serves the k3k.io API.
func (c *deleteVirtualCmd) ResolveCapability(ctx context.Context, in runtime.Input) (runtime.CapabilityRequirement, error) {
	t, err := c.read(ctx, in)
	if err != nil {
		return runtime.CapabilityRequirement{}, err
	}
	c.memo = &t
	req := kindRow("k3kcluster").Capability
	req.Cluster = t.vc.Host
	return req, nil
}

// virtualClusterRead is the provisioning cluster of a virtual cluster as the
// command read it.
type virtualClusterRead struct {
	local engine.ClusterClient
	obj   *unstructured.Unstructured
	vc    provisioning.VirtualCluster
}

// read reads the provisioning cluster fleet-default/<name> on the local
// cluster and the host and namespace of its annotations. It refuses a
// provisioning cluster that is not a virtual cluster, and one whose
// annotations do not say where its host objects are. It then reads the
// management cluster of the host through the Steve API, after the refusals of
// checkDeleteHost, and stops with the code of the read when it fails: no delete
// is sent.
func (c *deleteVirtualCmd) read(ctx context.Context, in runtime.Input) (virtualClusterRead, error) {
	args := in.Args()
	if len(args) == 0 || args[0] == "" {
		return virtualClusterRead{}, clierr.New(clierr.CodeValidation, "argument <name> is required")
	}
	name := args[0]
	local, err := c.clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return virtualClusterRead{}, err
	}
	k := kindRow("provisioningcluster")
	obj, err := readProvisioningCluster(ctx, local, c.roots, name)
	if err != nil {
		if clierr.IsNotFound(err) {
			return virtualClusterRead{}, clierr.New(clierr.CodeNotFound, fmt.Sprintf("virtual cluster %s not found: provisioning cluster %s/%s does not exist",
				name, provisioning.ClusterNamespace, name)).WithHintCommand(clierr.NewCommand("get provisioning-cluster"))
		}
		return virtualClusterRead{}, resources.WithGetHint(k, provisioning.ClusterNamespace, name, err)
	}
	instead := clierr.NewCommand("delete provisioning-cluster").Arg(name).Flag("--dry-run")
	vc, ok := provisioning.ReadVirtualCluster(obj)
	if !ok {
		return virtualClusterRead{}, clierr.New(clierr.CodeValidation, fmt.Sprintf("provisioning cluster %s/%s is not a virtual cluster: it has no annotation %s: %s; the command in the hint previews its delete",
			provisioning.ClusterNamespace, name, provisioning.AnnotationProvider, provisioning.ProviderK3k)).WithHintCommand(instead)
	}
	for _, missing := range []struct{ annotation, value string }{
		{provisioning.AnnotationParentCluster, vc.Host},
		{provisioning.AnnotationK3kNamespace, vc.Namespace},
	} {
		if missing.value == "" {
			return virtualClusterRead{}, clierr.New(clierr.CodeValidation, fmt.Sprintf("provisioning cluster %s/%s has no annotation %s: the command cannot find the k3k Cluster and the import Job, ConfigMap and Secret on the host cluster; the command in the hint previews the delete of the Rancher cluster",
				provisioning.ClusterNamespace, name, missing.annotation)).WithHintCommand(instead)
		}
	}
	if err := checkDeleteHost(ctx, local, c.roots, name, vc.Host); err != nil {
		return virtualClusterRead{}, err
	}
	if _, err := steve.GetCluster(ctx, steve.RootFactoryGetter(c.roots), vc.Host); err != nil {
		return virtualClusterRead{}, clierr.Wrap(err, fmt.Sprintf("cannot read host cluster %s of virtual cluster %s (annotation %s of provisioning cluster %s/%s): %s; nothing was deleted; the command in the hint previews the delete of the provisioning cluster alone",
			vc.Host, name, provisioning.AnnotationParentCluster, provisioning.ClusterNamespace, name, clierr.From(err).Message)).WithHintCommand(instead)
	}
	return virtualClusterRead{local: local, obj: obj, vc: vc}, nil
}

// planRead is the read of ResolveCapability when it read the name typed now,
// else a new read. The read is taken once.
func (c *deleteVirtualCmd) planRead(ctx context.Context, in runtime.Input) (virtualClusterRead, error) {
	memo := c.memo
	c.memo = nil
	if args := in.Args(); memo != nil && len(args) > 0 && memo.vc.Name == args[0] {
		return *memo, nil
	}
	return c.read(ctx, in)
}

// checkDeleteHost refuses a host annotation that create virtual-cluster
// refuses as --cluster: the local cluster, and a cluster that is itself a
// virtual cluster. The provisioning clusters are listed through the
// Kubernetes API and, after a 403, through Steve, which lists what the caller
// can get. The command stops before any delete (hostListError,
// hostNotListedError) when neither lets the caller list them, and when the
// Kubernetes API refused the list and the list of Steve has no provisioning
// cluster of the host. The preview shows the host and namespace that the
// deletes go to.
func checkDeleteHost(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory, name, host string) error {
	instead := clierr.NewCommand("delete provisioning-cluster").Arg(name).Flag("--dry-run")
	if host == engine.LocalCluster {
		return clierr.New(clierr.CodeValidation, fmt.Sprintf("provisioning cluster %s/%s has the annotation %s local, and a virtual cluster never runs on the local cluster; the command in the hint previews the delete of the Rancher cluster",
			provisioning.ClusterNamespace, name, provisioning.AnnotationParentCluster)).WithHintCommand(instead)
	}
	items, refused, err := listProvisioningClusters(ctx, local, roots)
	if err != nil {
		return hostListError(host, err, "nothing was deleted")
	}
	virtual, err := checkProvisioningClusterOfHost(items, refused, host, host, "nothing was deleted")
	if err != nil {
		return err
	}
	if virtual != nil {
		return clierr.New(clierr.CodeValidation, fmt.Sprintf("provisioning cluster %s/%s has the annotation %s %s, which is a virtual cluster, and a virtual cluster cannot host another; the command in the hint previews the delete of the Rancher cluster",
			provisioning.ClusterNamespace, name, provisioning.AnnotationParentCluster, host)).WithHintCommand(instead)
	}
	return nil
}

// step is one delete of the command: the provisioning cluster, or an object on
// the host cluster. obj is nil for an object that was gone at the preview.
type step struct {
	client  engine.ClusterClient
	k       kinds.Kind
	ns      string
	name    string
	obj     *unstructured.Unstructured
	cluster string
	// left is the message of an object that the command does not delete
	// because its labels are not those of the provisioning cluster; "" for an
	// object that it deletes or that is gone.
	left string
}

// object is the item of s in the preview and the result, with outcome.
func (s step) object(outcome string) safety.Object {
	return safety.Object{Kind: s.k.Name, Name: s.ns + "/" + s.name, Outcome: outcome}
}

func (c *deleteVirtualCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	w, err := resources.ParseDeleteWait(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	t, err := c.planRead(ctx, in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	name, vc := t.vc.Name, t.vc
	host, err := c.clients.Cluster(ctx, vc.Host)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	hostNames := []struct{ key, name string }{{"job", importName(name)}, {"configmap", importName(name)}, {"secret", importName(name)}, {"k3kcluster", name}}
	clusterID, _, _ := unstructured.NestedString(t.obj.Object, "status", "clusterName")
	clusterUID := string(t.obj.GetUID())
	steps := []step{{client: t.local, k: kindRow("provisioningcluster"), ns: provisioning.ClusterNamespace, name: name, obj: t.obj, cluster: engine.LocalCluster}}
	for _, h := range hostNames {
		s := step{client: host, k: kindRow(h.key), ns: vc.Namespace, name: h.name, cluster: vc.Host}
		s.obj, err = host.Get(ctx, s.k.GVR, s.ns, s.name)
		if err != nil {
			if !clierr.IsNotFound(err) {
				return safety.Effect{}, nil, resources.WithGetHint(s.k, s.ns, s.name, err)
			}
			s.obj = nil
		}
		if s.obj != nil {
			if res := checkBinding(s.obj, clusterID, clusterUID); !res.matches() {
				// The command deletes a host object only when its labels are those
				// of the provisioning cluster; it lists any other as not deleted.
				s.left = leftMessage(res, h.key, vc.Host, s.ns, s.name, name, clusterID, clusterUID)
				s.obj = nil
			}
		}
		steps = append(steps, s)
	}

	objects := []safety.Object{steps[0].object(safety.OutcomeWillBeDeleted)}
	left := 0
	for _, s := range steps[1:] {
		o := s.object(safety.OutcomeAlreadyGone)
		switch {
		case s.left != "":
			o.Outcome, o.Message = safety.OutcomeNotDeleted, s.left
			left++
		case s.obj != nil:
			o.Outcome = safety.OutcomeWillBeDeleted
			if err := dryRunDelete(ctx, s); err != nil {
				return safety.Effect{}, nil, err
			}
		}
		objects = append(objects, o)
	}
	if err := dryRunDelete(ctx, steps[0]); err != nil {
		return safety.Effect{}, nil, err
	}
	warnings := []string{
		fmt.Sprintf("the Job, ConfigMap, Secret and k3k Cluster are on host cluster %s in namespace %s (annotations %s and %s of provisioning cluster %s/%s); the namespace stays",
			vc.Host, vc.Namespace, provisioning.AnnotationParentCluster, provisioning.AnnotationK3kNamespace, provisioning.ClusterNamespace, name),
		provisioning.CascadeWarning,
	}
	if left > 0 {
		warnings = append(warnings, leftWarning(left, vc.Host, vc.Namespace, name))
	}
	eff := safety.Effect{
		PreviewSource:     safety.PreviewServerDryRun,
		Action:            safety.ActionDelete,
		Target:            "clusters/" + name,
		DisplayKind:       "provisioning-cluster",
		DisplayName:       name,
		Cluster:           engine.LocalCluster,
		ResourceVersion:   t.obj.GetResourceVersion(),
		ConflictDetection: true,
		Destructive:       true,
		Objects:           objects,
		Warnings:          warnings,
	}
	return eff, func(ctx context.Context) (runtime.Result, error) { return execDeleteVirtual(ctx, name, steps, w) }, nil
}

// leftWarning is the warning of a delete that leaves n host objects because
// their labels are not those of the provisioning cluster.
func leftWarning(n int, host, namespace, name string) string {
	if n == 1 {
		return fmt.Sprintf("1 object on host cluster %s in namespace %s does not have the labels of provisioning cluster %s/%s and stays; its message gives the command that previews its delete",
			host, namespace, provisioning.ClusterNamespace, name)
	}
	return fmt.Sprintf("%d objects on host cluster %s in namespace %s do not have the labels of provisioning cluster %s/%s and stay; the message of each gives the command that previews its delete",
		n, host, namespace, provisioning.ClusterNamespace, name)
}

// dryRunDelete sends the dry-run delete of the object s read, with its
// resourceVersion.
func dryRunDelete(ctx context.Context, s step) error {
	rv := s.obj.GetResourceVersion()
	if rv == "" {
		return clierr.New(clierr.CodeGeneric, "internal error: the server's response for "+s.k.Name+" "+s.name+" has no resourceVersion; the delete was not sent")
	}
	return s.client.Delete(ctx, s.k.GVR, s.ns, s.name, rv, true)
}

// execDeleteVirtual deletes the objects of steps in order, each with the
// resourceVersion of its read, except an object that has a left message,
// which it lists as not deleted, and then, when w waits, waits until each
// object that it deleted is gone within one time limit that starts at the first
// delete that the server accepted. An object that is gone when its delete is sent is
// already gone, and the command goes on. Any other error stops the command: the
// objects after the failed one are not attempted.
func execDeleteVirtual(ctx context.Context, name string, steps []step, w resources.DeleteWait) (runtime.Result, error) {
	objs := make([]safety.Object, len(steps))
	deleted := make([]bool, len(steps))
	var deadline time.Time
	for i, s := range steps {
		switch {
		case s.left != "":
			objs[i] = s.object(safety.OutcomeNotDeleted)
			objs[i].Message = s.left
			continue
		case s.obj == nil:
			objs[i] = s.object(safety.OutcomeAlreadyGone)
			continue
		}
		objs[i] = s.object(safety.OutcomeNotAttempted)
	}
	for i, s := range steps {
		if s.obj == nil {
			continue
		}
		err := s.client.Delete(ctx, s.k.GVR, s.ns, s.name, s.obj.GetResourceVersion(), false)
		switch {
		case err == nil:
			objs[i].Outcome = safety.OutcomeDeletionStarted
			deleted[i] = true
			if deadline.IsZero() {
				deadline = time.Now().Add(w.Timeout())
			}
		case clierr.IsNotFound(err):
			objs[i].Outcome = safety.OutcomeAlreadyGone
		default:
			ce := clierr.From(err)
			objs[i].Outcome, objs[i].Code, objs[i].Message = failedOutcome(ce), ce.Code, ce.Message
			return runtime.Result{}, withObjects(err, objs)
		}
	}
	waited := w.On()
	var warnings []string
	if w.On() {
		for i, s := range steps {
			if !deleted[i] {
				continue
			}
			ok, warns, err := resources.WaitDeleted(ctx, s.client, s.k, s.ns, s.name, s.obj, s.cluster, deadline, w.TimeoutText())
			if err != nil {
				return runtime.Result{}, withObjects(err, objs)
			}
			if ok {
				objs[i].Outcome = safety.OutcomeDeleted
			}
			waited = waited && ok
			warnings = append(warnings, warns...)
		}
	}
	verb := "deletion started"
	if waited {
		verb = "deleted"
	}
	res := runtime.MutationText(virtualClusterKind, name, verb, runtime.ObjectLines(objs, "")...)
	res.Kind = "VirtualClusterDelete"
	res.Data = map[string]any{"deleted": name, "waited": waited, "objects": objs}
	res.Warnings = warnings
	return res, nil
}

// failedOutcome is the outcome of an object whose delete ended with ce:
// unknown when the request was sent and the server did not say whether it
// deleted the object, failed otherwise.
func failedOutcome(ce *clierr.Error) string {
	if ce.OutcomeUnknown {
		return safety.OutcomeUnknown
	}
	return safety.OutcomeFailed
}

// withObjects attaches the outcome of every object to the error of a delete or
// of the wait after it, keeping its code, message and committed details.
func withObjects(err error, objs []safety.Object) error {
	ce := clierr.From(err)
	if committed, ok := ce.Details.(clierr.CommittedContextDetails); ok {
		return engine.CommittedPartialSuccess(err, committed).WithDetails(VirtualClusterDeleteFailure{Objects: objs, CommittedContextDetails: &committed})
	}
	return ce.WithDetails(VirtualClusterDeleteFailure{Objects: objs})
}
