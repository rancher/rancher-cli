package resources

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	kindscomplete "github.com/rancher/rancher-cli/internal/engine/kinds/complete"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// FlagDeleteNamespace is the delete project flag that takes the name of a
// namespace of the project to delete with the project; it is given once per
// namespace.
const FlagDeleteNamespace = "delete-namespace"

// namespaceHintLimit is the longest hint that lists namespace names, in
// characters. The Windows command line holds 32767; the rest is room for the
// path of the executable and the --config and --profile values that a printed
// hint carries.
const namespaceHintLimit = 30000

const (
	// creatorIDAnnotation marks a namespace Rancher deletes with its project;
	// Rancher keeps every namespace without it.
	creatorIDAnnotation = "field.cattle.io/creatorId"

	// projectRetries is how many times the project delete is retried after
	// a conflict that changed nothing but the project's used limit.
	projectRetries = 3

	namespaceKind = "namespace"
	projectKind   = "project"

	warningDeleteNamespaces = `deleting this project and its namespaces deletes everything in the namespaces marked "will be deleted". Namespaces marked "not deleted" are kept. The project's role bindings and project-scoped secrets are deleted. Before the project delete the command reads the namespaces again and stops, keeping the project, if it finds one that is not being deleted. It does not stop for one that it deleted or waited for, or one that Kubernetes or Rancher never deletes.`
)

// DeleteProjectPartialFailure is the details payload of a `delete project`
// run that stopped after it started: every namespace and the project with
// what happened to each. When the server accepted the project's delete and
// the wait after it ended with an error, the committed details sit beside
// the objects; nil otherwise.
type DeleteProjectPartialFailure struct {
	Objects []safety.Object `json:"objects"`
	*clierr.CommittedContextDetails
}

// TextDetails lists each outcome with the names that have it, then the
// committed lines.
func (p DeleteProjectPartialFailure) TextDetails() []clierr.DetailLine {
	lines := runtime.ObjectDetailLines(p.Objects, "")
	if p.CommittedContextDetails != nil {
		lines = append(lines, p.CommittedContextDetails.TextDetails()...)
	}
	return lines
}

// MapText maps the message of every object, which can hold the text of the
// error a delete failed with and so a remedy command, and the recovery of
// the committed details. The names are the server's, the kind, outcome and
// code are the CLI's own words. The committed details are mapped on a copy.
func (p DeleteProjectPartialFailure) MapText(f func(string) string) clierr.TextDetails {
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

type deleteProjectCmd struct {
	k       kinds.Kind
	inner   deleteCmd
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
}

// NewDeleteProject builds `delete project <id> --cluster <c>`: the generic
// delete plus a read of the project's namespaces. A plain run lists what
// Rancher deletes and keeps; --delete-namespace deletes the namespaces that
// it lists, one at a time, before the project.
func NewDeleteProject(k kinds.Kind, clients engine.ClusterClientFactory, roots engine.RootClientFactory) runtime.Command {
	bare := k
	bare.DeleteCascadeWarning = ""
	return &deleteProjectCmd{k: k, inner: deleteCmd{k: bare, clients: clients}, clients: clients, roots: roots}
}

func (c *deleteProjectCmd) Describe() runtime.Descriptor {
	d := c.inner.Describe()
	d.Flags = append(d.Flags, runtime.ArgSpec{
		Name: FlagDeleteNamespace,
		Type: "stringSlice",
		Desc: "`name` of a namespace of the project to delete with everything in it; give it once per namespace",
	})
	return d
}

// namespaceRead is the project's namespaces as one run read them.
type namespaceRead struct {
	downstream engine.ClusterClient
	members    []unstructured.Unstructured
	// viaSteve is true when the namespace LIST was refused and steve's list
	// responded instead.
	viaSteve bool
	err      error
}

// LiveSource completes the --delete-namespace value.
func (c *deleteProjectCmd) LiveSource() completion.Source {
	return kindscomplete.DeleteProjectNamespaceSource()
}

func (c *deleteProjectCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	listed := in.Strings(FlagDeleteNamespace)
	seen := make(map[string]bool, len(listed))
	for _, n := range listed {
		if seen[n] {
			return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, fmt.Sprintf("delete project: --delete-namespace %s is given twice", clierr.ShellQuote(n))).
				WithHint(clierr.DirectoryFree("delete project --help"))
		}
		seen[n] = true
	}
	w, err := ParseDeleteWait(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	local, ns, name, project, effectCluster, err := c.inner.fetch(ctx, in)
	if err != nil {
		// The preview of the namespaces comes from the project object.
		return safety.Effect{}, nil, WithGetHint(c.inner.k, ns, name, err)
	}
	if w.mode == waitOn {
		if w, err = waitForBackingNamespace(ctx, local, project, w); err != nil {
			return safety.Effect{}, nil, err
		}
	}
	eff, innerExec, err := PlanFromFetched(ctx, local, c.inner.k, ns, name, project, effectCluster, w)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	rd := c.readNamespaces(ctx, effectCluster, name)
	if len(listed) > 0 {
		return c.planDeleteNamespaces(ctx, eff, rd, local, project, newDeleteTarget(c.inner.k, ns, name, project, effectCluster), w, listed)
	}
	return c.planKeep(ctx, eff, innerExec, rd)
}

// backingNamespace is the namespace on the local cluster that holds the
// project's objects, as Rancher names it: status.backingNamespace, else the
// project id.
func backingNamespace(project *unstructured.Unstructured) string {
	if bn, _, _ := unstructured.NestedString(project.Object, "status", "backingNamespace"); bn != "" {
		return bn
	}
	return project.GetName()
}

// waitForBackingNamespace reads the project's backing namespace before the
// delete, on the local cluster where Rancher deletes it with the project:
// one the caller can read is waited for too; one the caller cannot read is
// not, with a warning; one that is not there needs no wait. Any other
// response fails the Plan before anything that changes the server is sent.
func waitForBackingNamespace(ctx context.Context, local engine.ClusterClient, project *unstructured.Unstructured, w DeleteWait) (DeleteWait, error) {
	nsKind, _ := kinds.Lookup(namespaceKind)
	name := backingNamespace(project)
	obj, err := local.Get(ctx, nsKind.GVR, "", name)
	switch {
	case err == nil:
		return w.AlsoWaitFor(deleteTarget{gvr: nsKind.GVR, name: name, uid: string(obj.GetUID()), kind: namespaceKind,
			recovery: clierr.NewCommand("get").Word(nsKind.Word()).Arg(name).FlagValue("--cluster", engine.LocalCluster), readBefore: true}), nil
	case ReadRefused(err):
		return w.NotWaitedFor(fmt.Sprintf("you cannot get namespace %s (the project's backing namespace on the local cluster); the command does not wait for it", name)), nil
	case clierr.IsNotFound(err):
		return w, nil
	}
	return w, err
}

// readNamespaces reads the project's member namespaces on the cluster the
// project belongs to.
func (c *deleteProjectCmd) readNamespaces(ctx context.Context, cluster, project string) namespaceRead {
	downstream, err := c.clients.Cluster(ctx, cluster)
	if err != nil {
		return namespaceRead{err: err}
	}
	return readMembers(ctx, downstream, c.roots, cluster, project)
}

// readMembers reads the project's member namespaces through downstream, in
// name order.
func readMembers(ctx context.Context, downstream engine.ClusterClient, roots engine.RootClientFactory, cluster, project string) namespaceRead {
	items, viaSteve, err := steve.ProjectNamespaceObjects(ctx, downstream, steve.RootFactoryGetter(roots), cluster, project)
	if err != nil {
		return namespaceRead{downstream: downstream, err: err}
	}
	slices.SortFunc(items, func(a, b unstructured.Unstructured) int { return strings.Compare(a.GetName(), b.GetName()) })
	return namespaceRead{downstream: downstream, members: items, viaSteve: viaSteve}
}

func (rd namespaceRead) terminating(ns *unstructured.Unstructured) bool {
	phase, _, _ := unstructured.NestedString(ns.Object, "status", "phase")
	return ns.GetDeletionTimestamp() != nil || phase == "Terminating"
}

// unknown reports whether the run cannot tell what Rancher does with ns:
// steve responded with the few fields it shows for a namespace the caller
// cannot get.
func (rd namespaceRead) unknown(ns *unstructured.Unstructured) bool {
	return rd.viaSteve && !steve.ReadableInFull(ns)
}

// planKeep is the run without the flag: the namespaces are listed with what
// Rancher will do to each; the CLI deletes none.
func (c *deleteProjectCmd) planKeep(ctx context.Context, eff safety.Effect, innerExec runtime.ExecuteFunc, rd namespaceRead) (safety.Effect, runtime.ExecuteFunc, error) {
	eff.Warnings = append(eff.Warnings, c.k.DeleteCascadeWarning)
	if rd.err != nil {
		eff.Warnings = append(eff.Warnings, fmt.Sprintf(
			"could not read the project's namespaces: %s; Rancher deletes those with the field.cattle.io/creatorId annotation and keeps the rest",
			clierr.From(rd.err).Message))
		return eff, c.withObjects(innerExec, nil), nil
	}
	objs := make([]safety.Object, 0, len(rd.members))
	var kept []string
	for i := range rd.members {
		ns := &rd.members[i]
		o := safety.Object{Kind: namespaceKind, Name: ns.GetName()}
		_, hasCreator := ns.GetAnnotations()[creatorIDAnnotation]
		switch {
		case rd.terminating(ns):
			o.Outcome = safety.OutcomeBeingDeleted
		case kinds.NeverDeletedReason(o.Name, eff.Cluster) != "":
			// Kubernetes and Rancher refuse to delete these, whatever
			// annotations they carry.
			o.Outcome = safety.OutcomeRancherKeeps
			kept = append(kept, o.Name)
		case rd.unknown(ns):
			o.Outcome = safety.OutcomeUnknown
		case hasCreator:
			o.Outcome = safety.OutcomeRancherDeletes
		default:
			o.Outcome = safety.OutcomeRancherKeeps
			kept = append(kept, o.Name)
		}
		objs = append(objs, o)
	}
	eff.Objects = objs
	if len(kept) > 0 && c.cannotSeeOutsideProjects(ctx, rd.downstream) {
		eff.Warnings = append(eff.Warnings, fmt.Sprintf(
			"you cannot get namespaces outside projects; after this delete you will not be able to get the namespaces Rancher keeps: %s",
			runtime.NameList(kept)))
	}
	return eff, c.withObjects(innerExec, objs), nil
}

// withObjects wraps the generic delete's executor so the result lists
// objs: the namespaces in text and the "objects" array in the data. The
// result keeps the wait's outcome and warnings; an error after the server
// accepted the delete keeps its committed details beside objs.
func (c *deleteProjectCmd) withObjects(exec runtime.ExecuteFunc, objs []safety.Object) runtime.ExecuteFunc {
	return func(ctx context.Context) (runtime.Result, error) {
		res, err := exec(ctx)
		if err != nil {
			return res, withCommittedObjects(err, objs)
		}
		data, _ := res.Data.(map[string]any)
		name, _ := data["deleted"].(string)
		waited, _ := data["waited"].(bool)
		out := projectResult(c.k, name, objs, waited)
		out.Warnings = res.Warnings
		return out, nil
	}
}

// withCommittedObjects returns an error that carries committed details with
// objs beside them; any other error (a delete the server refused) is
// returned as it is.
func withCommittedObjects(err error, objs []safety.Object) error {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok {
		return err
	}
	committed, ok := ce.Details.(clierr.CommittedContextDetails)
	if !ok {
		return err
	}
	if objs == nil {
		objs = []safety.Object{}
	}
	return engine.CommittedPartialSuccess(err, committed).WithDetails(DeleteProjectPartialFailure{Objects: objs, CommittedContextDetails: &committed})
}

// projectResult is the result of a project delete: the project's line, the
// namespace lines, and the objects in the data. waited says whether the
// command saw the project and its backing namespace deleted.
func projectResult(k kinds.Kind, name string, objs []safety.Object, waited bool) runtime.Result {
	if objs == nil {
		objs = []safety.Object{}
	}
	verb := "deletion started"
	if waited {
		verb = "deleted"
	}
	res := runtime.MutationText(k.Name, name, verb, runtime.ObjectLines(objs, projectKind)...)
	res.Kind = resultKind(k) + "Delete"
	res.Data = map[string]any{"deleted": name, "waited": waited, "objects": objs}
	return res
}

// cannotSeeOutsideProjects asks the cluster whether the caller may get
// namespaces with no name given: a grant by name, which is all a project
// role carries, does not allow that. The response is advisory: a failed
// request returns false, and the caller adds no warning.
func (c *deleteProjectCmd) cannotSeeOutsideProjects(ctx context.Context, downstream engine.ClusterClient) bool {
	gvk, ok := engine.ReviewGVK(engine.ReviewSelfSubjectAccess)
	if !ok {
		return false
	}
	review := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": gvk.Group + "/" + gvk.Version, "kind": gvk.Kind,
		"spec": map[string]any{"resourceAttributes": map[string]any{
			"verb": "get", "group": "", "resource": "namespaces",
		}},
	}}
	resp, err := downstream.PostReview(ctx, engine.ReviewRequest{Kind: engine.ReviewSelfSubjectAccess, Object: review})
	if err != nil || resp.Status < 200 || resp.Status > 299 || resp.Object == nil {
		return false
	}
	allowed, found, _ := unstructured.NestedBool(resp.Object.Object, "status", "allowed")
	return found && !allowed
}

// readFailure is the refusal for a failed namespace read.
func readFailure(err error, project, cluster string) error {
	ce := clierr.From(err)
	hint := deleteProjectHint(project, cluster)
	return clierr.New(ce.Code, fmt.Sprintf(
		"could not read the project's namespaces: %s; --delete-namespace needs the full list before it deletes anything%s", ce.Message, deleteProjectHintNote(hint))).
		WithRetryable(ce.Retryable).
		WithHintCommand(hint).
		WithCause(err)
}

// deleteProjectHintNote says what the hint of a refusal does; a hint left out
// has nothing to say it about.
func deleteProjectHintNote(hint clierr.Command) string {
	if !hint.OK() {
		return ""
	}
	return "; the command in the hint previews deleting the project without its namespaces: add --apply --yes after reading the preview"
}

func deleteProjectHint(project, cluster string) clierr.Command {
	return clierr.NewCommand("delete project").Arg(project).FlagValue("--cluster", cluster).Flag("--dry-run")
}

// planDeleteNamespaces is the run with --delete-namespace: every namespace
// of the project that the CLI may delete is dry-run deleted with its own
// resourceVersion; the executor deletes them one at a time and the project
// after them. When w turns the wait on, it first waits until every namespace
// it deleted and every namespace of the project that was already being
// deleted is gone, and afterwards waits for the project and its backing
// namespace.
// projectTarget names the project for the namespace waits: their errors name
// it and give its get command.
func (c *deleteProjectCmd) planDeleteNamespaces(ctx context.Context, eff safety.Effect, rd namespaceRead, local engine.ClusterClient, project *unstructured.Unstructured, projectTarget deleteTarget, w DeleteWait, listed []string) (safety.Effect, runtime.ExecuteFunc, error) {
	name, cluster := eff.DisplayName, eff.Cluster
	if rd.err != nil {
		return safety.Effect{}, nil, readFailure(rd.err, name, cluster)
	}
	var objs []safety.Object
	var toDelete []unstructured.Unstructured
	nsKind, _ := kinds.Lookup(namespaceKind)
	waits := map[string]deleteTarget{}
	for i := range rd.members {
		ns := &rd.members[i]
		nsName := ns.GetName()
		o := safety.Object{Kind: namespaceKind, Name: nsName}
		switch reason := kinds.NeverDeletedReason(nsName, cluster); {
		case rd.terminating(ns):
			o.Outcome = safety.OutcomeBeingDeleted
			waits[nsName] = namespaceTarget(nsKind, ns, projectTarget)
		case reason != "":
			o.Outcome, o.Message = safety.OutcomeNotDeleted, reason
		case rd.unknown(ns):
			hint := deleteProjectHint(name, cluster)
			return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, fmt.Sprintf(
				"cannot read namespace %s in full; --delete-namespace needs to read each namespace it deletes in full%s", nsName, deleteProjectHintNote(hint))).
				WithHintCommand(hint)
		default:
			o.Outcome = safety.OutcomeWillBeDeleted
			toDelete = append(toDelete, *ns)
			waits[nsName] = namespaceTarget(nsKind, ns, projectTarget)
		}
		objs = append(objs, o)
	}
	if err := compareListed(listed, objs, name, cluster); err != nil {
		return safety.Effect{}, nil, err
	}
	for i := range toDelete {
		nsName := toDelete[i].GetName()
		if err := rd.downstream.Delete(ctx, nsKind.GVR, "", nsName, toDelete[i].GetResourceVersion(), true); err != nil {
			ce := clierr.From(err)
			return safety.Effect{}, nil, clierr.New(ce.Code, fmt.Sprintf(
				"deleting namespace %s was refused: %s; nothing was deleted", nsName, ce.Message)).
				WithRetryable(ce.Retryable).WithCause(err)
		}
	}
	objs = append(objs, safety.Object{Kind: projectKind, Name: name, Outcome: safety.OutcomeWillBeDeleted})
	eff.Objects = objs
	eff.Warnings = append(eff.Warnings, warningDeleteNamespaces)
	handledUIDs := map[string]bool{}
	for _, t := range waits {
		if t.uid != "" {
			handledUIDs[t.uid] = true
		}
	}
	return eff, c.execDeleteNamespaces(eff, namespaceRun{
		downstream: rd.downstream, local: local, ns: projectTarget.ns, project: project, toDelete: toDelete, waits: waits, w: w,
		handledUIDs: handledUIDs,
	}), nil
}

// namespaceRun is what the executor of a run with --delete-namespace needs
// beyond the Effect: the client of the cluster the namespaces are on, the
// client of the local cluster, the project as the Plan read it and its
// metadata.namespace, the namespaces to delete, the wait for each namespace
// of the project that the command deletes or that is already being deleted
// (by namespace name), how the run waits, and the uids of the namespaces in
// waits.
type namespaceRun struct {
	downstream, local engine.ClusterClient
	ns                string
	project           *unstructured.Unstructured
	toDelete          []unstructured.Unstructured
	waits             map[string]deleteTarget
	w                 DeleteWait
	handledUIDs       map[string]bool
}

// namespaceTarget is the wait for a namespace of the project that the command
// read before it deletes the project. An error that ends the wait names the
// project, which the command does not delete, and its get command.
func namespaceTarget(nsKind kinds.Kind, ns *unstructured.Unstructured, project deleteTarget) deleteTarget {
	return deleteTarget{gvr: nsKind.GVR, name: ns.GetName(), uid: string(ns.GetUID()), kind: namespaceKind,
		recovery: project.recovery, readBefore: true, subjectKind: project.kind, subjectName: project.name}
}

// waitKey names an object on a cluster.
type waitKey struct {
	cluster string
	gvr     schema.GroupVersionResource
	ns      string
	name    string
}

// runWaits is what every wait of one project delete shares: the one time
// limit, which starts when the server accepts the first delete of the run,
// and the objects already waited for.
type runWaits struct {
	timeout  time.Duration
	deadline time.Time
	waited   map[waitKey]bool
}

// start sets the time limit unless it is set.
func (r *runWaits) start() {
	if r.deadline.IsZero() {
		r.deadline = time.Now().Add(r.timeout)
	}
}

// mark records t, an object on cluster, as waited for.
func (r *runWaits) mark(cluster string, t deleteTarget) {
	r.waited[waitKey{cluster, t.gvr, t.ns, t.name}] = true
}

// seen reports whether t, an object on cluster, was waited for.
func (r *runWaits) seen(cluster string, t deleteTarget) bool {
	return r.waited[waitKey{cluster, t.gvr, t.ns, t.name}]
}

// execDeleteNamespaces deletes the namespaces one at a time in name order,
// each with the resourceVersion it was read with, then, with the wait on,
// waits until each namespace it deleted and each namespace of the project
// that was being deleted is gone, then reads the namespaces again, deletes the
// project and waits for it and its backing namespace. All the waits share one
// time limit. A failed
// namespace delete or a wait for a namespace that ends with an error stops
// the run and the project is not deleted; a wait that stops because the
// server refused a read gives a warning and the run goes on.
func (c *deleteProjectCmd) execDeleteNamespaces(eff safety.Effect, run namespaceRun) runtime.ExecuteFunc {
	rvByName := make(map[string]string, len(run.toDelete))
	for i := range run.toDelete {
		rvByName[run.toDelete[i].GetName()] = run.toDelete[i].GetResourceVersion()
	}
	return func(ctx context.Context) (runtime.Result, error) {
		objs := slices.Clone(eff.Objects)
		nsKind, _ := kinds.Lookup(namespaceKind)
		rw := &runWaits{timeout: run.w.timeout, waited: map[waitKey]bool{}}
		var failure error
		var read clierr.Command
		for i := range objs {
			o := &objs[i]
			if failure != nil {
				if o.Outcome == safety.OutcomeWillBeDeleted {
					o.Outcome = safety.OutcomeNotAttempted
				}
				continue
			}
			if o.Kind != namespaceKind || o.Outcome != safety.OutcomeWillBeDeleted {
				continue
			}
			err := run.downstream.Delete(ctx, nsKind.GVR, "", o.Name, rvByName[o.Name], false)
			switch {
			case err == nil:
				o.Outcome = safety.OutcomeDeletionStarted
				rw.start()
			case clierr.IsNotFound(err):
				o.Outcome = safety.OutcomeAlreadyGone
			default:
				ce := clierr.From(err)
				o.Outcome, o.Code, o.Message = failedOutcome(ce), ce.Code, ce.Message
				failure = ce
				read = kinds.ReadCommand(nsKind, "", o.Name, eff.Cluster)
			}
		}
		if failure != nil {
			return runtime.Result{}, namespaceFailure(failure, objs, read, eff.DisplayName, eff.Cluster)
		}
		end := deleteEnd{waited: run.w.mode == waitOn}
		if run.w.mode == waitOn {
			for i := range objs {
				o := &objs[i]
				if o.Kind != namespaceKind || (o.Outcome != safety.OutcomeDeletionStarted && o.Outcome != safety.OutcomeBeingDeleted) {
					continue
				}
				rw.start()
				nsEnd, err := waitDeleted(ctx, run.downstream, []deleteTarget{run.waits[o.Name]}, rw.deadline, run.w.timeoutText)
				if err != nil {
					return runtime.Result{}, namespaceWaitFailure(err, objs, i, eff.DisplayName, eff.Cluster)
				}
				rw.mark(eff.Cluster, run.waits[o.Name])
				if nsEnd.waited && o.Outcome == safety.OutcomeDeletionStarted {
					o.Outcome = safety.OutcomeDeleted
				}
				end.waited = end.waited && nsEnd.waited
				end.warnings = append(end.warnings, nsEnd.warnings...)
			}
		}
		if err := c.readNamespacesAgain(ctx, eff, run, objs); err != nil {
			return runtime.Result{}, err
		}
		projectEnd, err := c.deleteProject(ctx, run.local, eff, run.ns, run.project, &objs[len(objs)-1], run.w, rw, changedText(eff, objs, run.w))
		if err != nil {
			return runtime.Result{}, afterProjectDelete(err, objs)
		}
		end.waited = end.waited && projectEnd.waited
		end.warnings = append(end.warnings, projectEnd.warnings...)
		if len(run.w.notWaited) > 0 {
			end.waited = false
			end.warnings = append(slices.Clip(run.w.notWaited), end.warnings...)
		}
		res := projectResult(c.k, eff.DisplayName, objs, end.waited)
		res.Warnings = end.warnings
		return res, nil
	}
}

// namespaceWaitKeptHintClause ends the message of a namespace wait that ended
// with AUTH or TLS_TRUST: those errors keep their own hint, which does not list
// the namespaces that remain, so the message says how to list them.
const namespaceWaitKeptHintClause = "; the project was kept; once that is fixed, the plain --dry-run lists the namespaces that remain"

// namespaceWaitFailure is the error for the wait for the namespace at index
// failedAt of objs that ended with an error: the wait's error and code; its
// details are the project that was not deleted and the outcome of every
// object. Its hint is the dry-run with the namespaces from that one on that
// are not known to be gone, except for AUTH and TLS_TRUST, which keep their
// own hint.
func namespaceWaitFailure(err error, objs []safety.Object, failedAt int, project, cluster string) error {
	ce := clierr.From(err)
	objs[len(objs)-1].Outcome = safety.OutcomeNotAttempted
	var remain []string
	for _, o := range objs[failedAt:] {
		if o.Kind == namespaceKind && (o.Outcome == safety.OutcomeDeletionStarted || o.Outcome == safety.OutcomeBeingDeleted) {
			remain = append(remain, o.Name)
		}
	}
	if ce.Code == clierr.CodeAuth || ce.Code == clierr.CodeTLSTrust {
		return withCommittedObjects(ce.WithMessage(ce.Message+namespaceWaitKeptHintClause), objs)
	}
	text, hint, hinted := namedHint(ce.Message, "; the project was kept; the command in the hint previews the delete of the namespaces that remain", project, cluster, remain)
	out := ce.WithMessage(text).WithHint("")
	return withCommittedObjects(withNamedHint(out, hint, hinted), objs)
}

// afterProjectDelete attaches every object's outcome to an error of the
// project's delete or of the wait after it, keeping its code, message and
// committed details.
func afterProjectDelete(err error, objs []safety.Object) error {
	if ce, ok := errors.AsType[*clierr.Error](err); ok {
		if _, committed := ce.Details.(clierr.CommittedContextDetails); committed {
			return withCommittedObjects(err, objs)
		}
	}
	return withProjectOutcome(err, objs)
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

// namespaceFailure is the error for a namespace delete that failed: the
// failing call's code, every object's outcome in the details. A delete whose
// result is unknown is not counted as started, and the message does not call
// it failed: the error is GENERIC with OutcomeUnknown set, the message says
// the namespace may be deleted and ends with read, the get of that namespace,
// which is also the hint.
func namespaceFailure(failure error, objs []safety.Object, read clierr.Command, project, cluster string) error {
	ce := clierr.From(failure)
	var started, notAttempted int
	var failed string
	for _, o := range objs {
		switch {
		case o.Kind != namespaceKind:
		case o.Outcome == safety.OutcomeDeletionStarted:
			started++
		case o.Outcome == safety.OutcomeNotAttempted:
			notAttempted++
		case o.Outcome == safety.OutcomeFailed, o.Outcome == safety.OutcomeUnknown:
			failed = o.Name
		}
	}
	if ce.OutcomeUnknown {
		out := clierr.New(clierr.CodeGeneric, clierr.Text(fmt.Sprintf(
			"delete project stopped: deletion started for %d namespaces, %d not attempted, and whether the server deleted namespace %s is unknown; the project was kept; once you know, list the namespaces that remain with the plain --dry-run, then preview the delete for them; to find out, read the namespace",
			started, notAttempted, failed), clierr.Lead(" with: "), read)).
			WithHintCommand(read).
			WithCause(failure).
			WithDetails(DeleteProjectPartialFailure{Objects: objs})
		out.OutcomeUnknown = true
		return out
	}
	var remain []string
	for _, o := range objs {
		if o.Kind == namespaceKind && (o.Outcome == safety.OutcomeNotAttempted || o.Name == failed) {
			remain = append(remain, o.Name)
		}
	}
	text, hint, hinted := namedHint(fmt.Sprintf(
		"delete project partially applied: deletion started for %d namespaces, failed on %s, %d not attempted; the project was kept",
		started, failed, notAttempted), "; the command in the hint previews the delete of the namespaces that remain; the delete also waits for the namespaces that are being deleted", project, cluster, remain)
	return withNamedHint(clierr.New(ce.Code, text).WithRetryable(ce.Retryable), hint, hinted).
		WithDetails(DeleteProjectPartialFailure{Objects: objs})
}

// withProjectOutcome attaches every object's outcome to a project delete
// failure, keeping its code and message.
func withProjectOutcome(err error, objs []safety.Object) error {
	ce := clierr.From(err)
	return ce.WithDetails(DeleteProjectPartialFailure{Objects: objs})
}

// deleteProject deletes the project once its namespaces are deleted, then
// waits for it and for the other objects w carries (its backing namespace),
// when the wait is on: the project's outcome is `deleted` when the command saw
// the project gone. The namespace deletes can make Rancher update the project
// (its used quota), which moves its resourceVersion: a conflict is retried
// with the newer resourceVersion when nothing but the used quota and the
// status changed since the project was read, and is otherwise the named
// partial state. ns is the project's metadata.namespace, which is its cluster
// id; the wait reads the project there. item is the project's item in the
// result objects.
func (c *deleteProjectCmd) deleteProject(ctx context.Context, local engine.ClusterClient, eff safety.Effect, ns string, read *unstructured.Unstructured, item *safety.Object, w DeleteWait, rw *runWaits, changed projectChangedText) (deleteEnd, error) {
	name, cluster, rv := eff.DisplayName, eff.Cluster, eff.ResourceVersion
	for attempt := 0; ; attempt++ {
		err := local.Delete(ctx, c.k.GVR, cluster, name, rv, false)
		if err == nil {
			item.Outcome = safety.OutcomeDeletionStarted
			rw.start()
			if w.mode != waitOn {
				return deleteEnd{}, nil
			}
			end, werr := waitDeleted(ctx, local, []deleteTarget{newDeleteTarget(c.inner.k, ns, name, read, cluster)}, rw.deadline, w.timeoutText)
			if werr != nil {
				return deleteEnd{}, werr
			}
			if end.waited {
				item.Outcome = safety.OutcomeDeleted
			}
			for _, t := range w.also {
				if rw.seen(engine.LocalCluster, t) {
					continue
				}
				more, werr := waitDeleted(ctx, local, []deleteTarget{t}, rw.deadline, w.timeoutText)
				if werr != nil {
					return deleteEnd{}, werr
				}
				end.waited = end.waited && more.waited
				end.warnings = append(end.warnings, more.warnings...)
			}
			return end, nil
		}
		if ce := clierr.From(err); ce.Code != clierr.CodeConflict || !ce.Retryable {
			return deleteEnd{}, c.projectFailed(item, err)
		}
		if attempt == projectRetries {
			return deleteEnd{}, c.projectChanged(item, err, changed)
		}
		current, gerr := local.Get(ctx, c.k.GVR, cluster, name)
		if gerr != nil {
			return deleteEnd{}, c.projectFailed(item, gerr)
		}
		if projectSpecChanged(read, current) {
			return deleteEnd{}, c.projectChanged(item, err, changed)
		}
		rv = current.GetResourceVersion()
	}
}

func (c *deleteProjectCmd) projectFailed(item *safety.Object, err error) error {
	ce := clierr.From(err)
	item.Outcome, item.Code, item.Message = failedOutcome(ce), ce.Code, ce.Message
	return ce
}

// projectChangedText is the message and the hint of the error for a project
// that changed after the run read it; the run builds it before the project
// delete.
type projectChangedText struct {
	message string
	hint    clierr.Command
}

// changedText is the text of the error for a project that changed. With the
// wait on, every namespace is gone and the hint is the plain dry-run. With
// --wait=false it is the dry-run with the namespaces whose deletion started or
// that were being deleted, unless there are none or the command with them is
// too long.
func changedText(eff safety.Effect, objs []safety.Object, w DeleteWait) projectChangedText {
	project, cluster := eff.DisplayName, eff.Cluster
	plain := projectChangedText{
		message: fmt.Sprintf("project %s changed after it was read; its namespaces were deleted or are being deleted; the project was kept; the command in the hint previews the delete of the project", project),
		hint:    deleteProjectHint(project, cluster),
	}
	if w.mode == waitOn {
		return plain
	}
	var names []string
	for _, o := range objs {
		if o.Kind == namespaceKind && (o.Outcome == safety.OutcomeDeletionStarted || o.Outcome == safety.OutcomeBeingDeleted) {
			names = append(names, o.Name)
		}
	}
	if len(names) == 0 {
		return plain
	}
	cmd, fits := namedPreview(project, cluster, names)
	if !fits {
		return plain
	}
	return projectChangedText{
		message: fmt.Sprintf("project %s changed after it was read; the deletion of its namespaces started; the project was kept; the command in the hint previews the delete with the namespaces that are being deleted", project),
		hint:    cmd,
	}
}

func (c *deleteProjectCmd) projectChanged(item *safety.Object, err error, changed projectChangedText) error {
	ce := clierr.From(err)
	item.Outcome, item.Code, item.Message = safety.OutcomeFailed, ce.Code, ce.Message
	return clierr.New(clierr.CodeConflict, changed.message).WithHintCommand(changed.hint).WithCause(err)
}

// projectSpecChanged reports whether the project differs from the one the
// run read in anything but its status, its used quota and the bookkeeping
// the server keeps on every write.
func projectSpecChanged(before, after *unstructured.Unstructured) bool {
	strip := func(o *unstructured.Unstructured) map[string]any {
		m := o.DeepCopy().Object
		unstructured.RemoveNestedField(m, "status")
		unstructured.RemoveNestedField(m, "spec", "resourceQuota", "usedLimit")
		for _, f := range []string{"resourceVersion", "generation", "managedFields"} {
			unstructured.RemoveNestedField(m, "metadata", f)
		}
		return m
	}
	return !reflect.DeepEqual(strip(before), strip(after))
}

var _ runtime.MutatingCommand = (*deleteProjectCmd)(nil)

// DeleteNamespacesDifference is the details payload of a delete project run
// whose --delete-namespace list differs from the namespaces it deletes: the
// namespaces the list lacks and the listed names it does not delete, each
// sorted and cut to clierr.CandidateLimit, with the totals.
type DeleteNamespacesDifference struct {
	NotGiven             []string          `json:"notGiven"`
	NotGivenTotal        int               `json:"notGivenTotal"`
	GivenNotDeleted      []GivenNotDeleted `json:"givenNotDeleted"`
	GivenNotDeletedTotal int               `json:"givenNotDeletedTotal"`
}

// GivenNotDeleted is a listed name that the run does not delete, and why.
type GivenNotDeleted struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// TextDetails lists the missing names, then each listed name that the run
// does not delete with its reason, five of each at most.
func (d DeleteNamespacesDifference) TextDetails() []clierr.DetailLine {
	var lines []clierr.DetailLine
	if len(d.NotGiven) > 0 {
		parts := []clierr.DetailPart{clierr.LabelPart("missing")}
		for i, n := range d.NotGiven[:min(len(d.NotGiven), 5)] {
			sep := ", "
			if i == 0 {
				sep = ": "
			}
			parts = append(parts, clierr.ValuePart(sep, n))
		}
		if d.NotGivenTotal > 5 {
			parts = append(parts, clierr.LabelPart(fmt.Sprintf(" and %d more", d.NotGivenTotal-5)))
		}
		lines = append(lines, clierr.Line(parts...))
	}
	for _, g := range d.GivenNotDeleted[:min(len(d.GivenNotDeleted), 5)] {
		lines = append(lines, clierr.Line(clierr.ValuePart("given, not deleted: ", g.Name), clierr.ValuePart(" (", g.Reason), clierr.LabelPart(")")))
	}
	if d.GivenNotDeletedTotal > 5 {
		lines = append(lines, clierr.Line(clierr.LabelPart(fmt.Sprintf("given, not deleted: %d more", d.GivenNotDeletedTotal-5))))
	}
	return lines
}

// reasonNotAMember is why the run does not delete a listed name that is not a
// namespace of the project.
const reasonNotAMember = "not a namespace of the project (a mistyped name, or a namespace that is gone or in another project)"

// compareListed refuses a list that differs from the namespaces that objs
// deletes: a namespace that the run deletes and that the list lacks, or a
// listed name that the run neither deletes nor waits for.
func compareListed(listed []string, objs []safety.Object, project, cluster string) error {
	listedSet := make(map[string]bool, len(listed))
	for _, n := range listed {
		listedSet[n] = true
	}
	covered := map[string]bool{}
	reasons := map[string]string{}
	var notGiven, hintNames []string
	for _, o := range objs {
		switch o.Outcome {
		case safety.OutcomeWillBeDeleted:
			covered[o.Name] = true
			hintNames = append(hintNames, o.Name)
			if !listedSet[o.Name] {
				notGiven = append(notGiven, o.Name)
			}
		case safety.OutcomeBeingDeleted:
			covered[o.Name] = true
			hintNames = append(hintNames, o.Name)
		case safety.OutcomeNotDeleted:
			reasons[o.Name] = o.Message
		}
	}
	var given []GivenNotDeleted
	for _, n := range slices.Sorted(maps.Keys(listedSet)) {
		if covered[n] {
			continue
		}
		given = append(given, GivenNotDeleted{Name: n, Reason: cmp.Or(reasons[n], reasonNotAMember)})
	}
	if len(notGiven) == 0 && len(given) == 0 {
		return nil
	}
	details := DeleteNamespacesDifference{
		NotGiven: []string{}, NotGivenTotal: len(notGiven), GivenNotDeleted: []GivenNotDeleted{}, GivenNotDeletedTotal: len(given),
	}
	details.NotGiven = append(details.NotGiven, notGiven[:min(len(notGiven), clierr.CandidateLimit)]...)
	details.GivenNotDeleted = append(details.GivenNotDeleted, given[:min(len(given), clierr.CandidateLimit)]...)
	text, hint, hinted := namedHint(fmt.Sprintf(
		"the --delete-namespace names differ from the namespaces that this command deletes: %d missing from the list, %d in the list that it does not delete; a name may be mistyped, or the project's namespaces changed; nothing was deleted",
		len(notGiven), len(given)), "; the command in the hint previews the delete with the project's namespaces now", project, cluster, hintNames)
	return withNamedHint(clierr.New(clierr.CodeConflict, text), hint, hinted).WithDetails(details)
}

// namedPreview is the dry-run of the delete with each of names as a
// --delete-namespace value, in the order given, or the plain dry-run when
// names is empty. fits is false when a name cannot be written in the command
// or the command is longer than namespaceHintLimit.
func namedPreview(project, cluster string, names []string) (cmd clierr.Command, fits bool) {
	cmd = clierr.NewCommand("delete project").Arg(project).FlagValue("--cluster", cluster)
	for _, n := range names {
		cmd = cmd.FlagValue("--delete-namespace", n)
	}
	full := cmd.Flag("--dry-run")
	return full, full.OK() && len(full.String()) <= namespaceHintLimit
}

// namedHint is the message and the hint of a refusal that lists namespace
// names. The message ends with clause and the hint is the dry-run with names.
// With no names the message says so and the hint is the plain dry-run. When
// the hint cannot hold the names the message says how to read them and
// hinted is false. The caller builds the error and keeps its own code.
func namedHint(message, clause, project, cluster string, names []string) (text string, hint clierr.Command, hinted bool) {
	if len(names) == 0 {
		return message + "; the project has no namespace that this command deletes or waits for; delete it without --delete-namespace, as the command in the hint previews",
			deleteProjectHint(project, cluster), true
	}
	cmd, fits := namedPreview(project, cluster, names)
	if !fits {
		read := deleteProjectHint(project, cluster).FlagText(" -o json")
		return clierr.Text(fmt.Sprintf(
			"%s; this message has no hint because the command for the %d namespaces would be too long; delete the project without --delete-namespace, or delete the namespaces one by one first; list them", message, len(names)),
			clierr.Lead(" with: "), read), clierr.Command{}, false
	}
	return message + clause, cmd, true
}

// withNamedHint sets the hint of e from the result of namedHint.
func withNamedHint(e *clierr.Error, hint clierr.Command, hinted bool) *clierr.Error {
	if !hinted {
		return e
	}
	return e.WithHintCommand(hint)
}

// readNamespacesAgain reads the project's namespaces again before the project
// delete, as the first read did. A namespace whose uid is one that the run
// deleted or waited for is skipped, whatever its state. So is one that is being
// deleted, since it is deleted whatever the project delete does, and one that
// Kubernetes or Rancher never deletes. Any other namespace stops the run, one
// that the caller cannot read in full included, whether it has a listed name or
// not.
func (c *deleteProjectCmd) readNamespacesAgain(ctx context.Context, eff safety.Effect, run namespaceRun, objs []safety.Object) error {
	rd := readMembers(ctx, run.downstream, c.roots, eff.Cluster, eff.DisplayName)
	if rd.err != nil {
		return secondReadFailure(rd.err, objs, eff.DisplayName, eff.Cluster)
	}
	var found, hintNames []string
	var unknownName string
	for i := range rd.members {
		ns := &rd.members[i]
		name := ns.GetName()
		protected := kinds.NeverDeletedReason(name, eff.Cluster) != ""
		switch {
		case rd.terminating(ns):
			hintNames = append(hintNames, name)
		case protected:
		case rd.unknown(ns):
			if unknownName == "" {
				unknownName = name
			}
		default:
			hintNames = append(hintNames, name)
		}
		switch {
		case run.handledUIDs[string(ns.GetUID())], rd.terminating(ns), protected:
		default:
			found = append(found, name)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return namespacesFound(found, objs, hintNames, unknownName, eff.DisplayName, eff.Cluster)
}

// namespacesFound is the stop of a run whose second read found namespaces
// that it did not delete or wait for: each is an item of the details before
// the project, which was not attempted. unknownName is the first namespace that
// the caller cannot read in full, or empty.
func namespacesFound(found []string, objs []safety.Object, hintNames []string, unknownName string, project, cluster string) error {
	objs[len(objs)-1].Outcome = safety.OutcomeNotAttempted
	items := make([]safety.Object, 0, len(found))
	for _, n := range found {
		items = append(items, safety.Object{Kind: namespaceKind, Name: n, Outcome: safety.OutcomeNotDeleted, Message: "in the project, and this command did not delete or wait for it"})
	}
	all := slices.Concat(objs[:len(objs)-1], items, objs[len(objs)-1:])
	more := ""
	if len(found) > 1 {
		more = fmt.Sprintf(" (and %d more)", len(found)-1)
	}
	message := fmt.Sprintf(
		"delete project stopped: namespace %s%s is in the project, and this command neither deleted nor waited for it; the project was kept",
		found[0], more)
	if unknownName != "" {
		return clierr.New(clierr.CodeConflict, message+"; you cannot read namespace "+unknownName+" in full, and --delete-namespace needs to read each namespace in full; the command in the hint previews the delete of the project").
			WithHintCommand(deleteProjectHint(project, cluster)).
			WithDetails(DeleteProjectPartialFailure{Objects: all})
	}
	text, hint, hinted := namedHint(message, "; the command in the hint previews the delete with the project's namespaces now", project, cluster, hintNames)
	return withNamedHint(clierr.New(clierr.CodeConflict, text), hint, hinted).
		WithDetails(DeleteProjectPartialFailure{Objects: all})
}

// secondReadFailure is the stop of a run whose second read of the namespaces
// failed: the read's code, the project not attempted.
func secondReadFailure(err error, objs []safety.Object, project, cluster string) error {
	ce := clierr.From(err)
	objs[len(objs)-1].Outcome = safety.OutcomeNotAttempted
	return clierr.New(ce.Code, fmt.Sprintf(
		"could not read the project's namespaces again: %s; the project was kept; the command in the hint previews the delete of the project", ce.Message)).
		WithRetryable(ce.Retryable).
		WithHintCommand(deleteProjectHint(project, cluster)).
		WithCause(err).
		WithDetails(DeleteProjectPartialFailure{Objects: objs})
}
