package k3k

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// tokenTimeLimit is how long create virtual-cluster waits for the cluster
// registration token of the new Rancher cluster. A package variable so tests
// can shrink it.
var tokenTimeLimit = 2 * time.Minute

// importSettings are the Rancher settings that the import reads, and the warnings
// of the reads that failed.
type importSettings struct {
	shellImage, registry, ca string
	warnings                 []string
}

// readImportSettings reads the settings shell-image, system-default-registry
// and cacerts of the Rancher server through the local cluster's Kubernetes API
// and, after a 403, through the Steve API. A setting that cannot be read is
// treated as one without a value, as the Rancher UI treats it, and a setting
// that does not exist gives no warning. For shell-image and
// system-default-registry the preview warns with the image that the Job uses;
// for cacerts it warns because the Job then verifies Rancher's certificate
// with the CA certificates of its image only.
func readImportSettings(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory) importSettings {
	var s importSettings
	read := func(name string) (string, error) {
		obj, err := resources.GetSetting(ctx, local, roots, name)
		if err != nil {
			return "", err
		}
		v, _, _ := unstructured.NestedString(obj.Object, "value")
		return v, nil
	}
	var shellErr, registryErr error
	s.shellImage, shellErr = read("shell-image")
	s.registry, registryErr = read("system-default-registry")
	for _, r := range []struct {
		name string
		err  error
	}{{"shell-image", shellErr}, {"system-default-registry", registryErr}} {
		if r.err != nil && !clierr.IsNotFound(r.err) {
			s.warnings = append(s.warnings, fmt.Sprintf("cannot read the setting %s (%s): the import Job uses the image %s",
				r.name, clierr.From(r.err).Message, shellImage(s.shellImage, s.registry)))
		}
	}
	ca, err := read("cacerts")
	if err != nil && !clierr.IsNotFound(err) {
		s.warnings = append(s.warnings, fmt.Sprintf("cannot read the setting cacerts (%s): the import Job verifies Rancher's certificate with the CA certificates of its image only",
			clierr.From(err).Message))
	}
	s.ca = strings.TrimSpace(ca)
	return s
}

// planObjectCreate is the preview and the executor of the create of obj in
// namespace ns of the cluster that client reaches: the server-side dry-run
// and the diff of the object, whose values the row of k hides.
func planObjectCreate(ctx context.Context, client engine.ClusterClient, k kinds.Kind, ns string, obj *unstructured.Unstructured, cluster string) (safety.Effect, runtime.ExecuteFunc, error) {
	return engine.PlanCreate(ctx, client, k.GVR, ns, obj, k.Redaction(), cluster, k.Name, k.K8sKind, false)
}

// planConfigMap is the preview of the import ConfigMap: created when there is
// none; an existing one that has the labels that b gives is kept when it has exactly
// the data that this CLI writes and is immutable, else replaced (a dry-run
// delete with its resourceVersion now, the delete bound by that
// resourceVersion and the create at apply): Kubernetes refuses an update of an
// immutable ConfigMap. An existing ConfigMap without those labels ends with
// CONFLICT before any write. It reports whether the ConfigMap is replaced.
func planConfigMap(ctx context.Context, hostClient engine.ClusterClient, imp importObjects, t virtualTarget, b binding) (plannedObject, bool, error) {
	k := kindRow("configmap")
	p := plannedObject{kind: k.Name, gvr: k.GVR, namespace: t.namespace, name: importName(t.name), body: imp.configMap}
	existing, err := hostClient.Get(ctx, k.GVR, t.namespace, p.name)
	switch {
	case clierr.IsNotFound(err):
		if _, _, err := planObjectCreate(ctx, hostClient, k, t.namespace, withBindingLabels(imp.configMap, b.labels()), t.host); err != nil {
			return plannedObject{}, false, err
		}
		p.outcome, p.create = safety.OutcomeWillBeCreated, createLater
		return p, false, nil
	case err != nil:
		return plannedObject{}, false, err
	}
	if err := b.refuseExisting(existing, "configmap", t); err != nil {
		return plannedObject{}, false, err
	}
	if sameData(existing, imp.configMap) && isImmutable(existing) {
		p.outcome = safety.OutcomeExists
		return p, false, nil
	}
	if err := previewReplace(ctx, hostClient, k.GVR, existing, &p); err != nil {
		return plannedObject{}, false, err
	}
	p.create = createLater
	return p, true, nil
}

// planJob is the preview of the import Job: created when there is none; an
// existing one that has the labels that b gives is kept only when it has
// ImportScriptAnnotation with the hash of this CLI's script, its ConfigMap is
// kept and it has not failed, else replaced. An existing Job without those
// labels ends with CONFLICT before any write. The Job is created at apply,
// after the Secret.
func planJob(ctx context.Context, hostClient engine.ClusterClient, imp importObjects, t virtualTarget, cmReplaced bool, b binding) (plannedObject, error) {
	k := kindRow("job")
	p := plannedObject{kind: k.Name, gvr: k.GVR, namespace: t.namespace, name: importName(t.name), body: imp.job}
	existing, err := hostClient.Get(ctx, k.GVR, t.namespace, p.name)
	switch {
	case clierr.IsNotFound(err):
		if _, _, err := planObjectCreate(ctx, hostClient, k, t.namespace, withBindingLabels(imp.job, b.labels()), t.host); err != nil {
			return plannedObject{}, err
		}
		p.outcome = safety.OutcomeWillBeCreated
		p.create = createLater
		return p, nil
	case err != nil:
		return plannedObject{}, err
	}
	if err := b.refuseExisting(existing, "job", t); err != nil {
		return plannedObject{}, err
	}
	if keepJob(existing, imp.hash, cmReplaced) {
		p.outcome = safety.OutcomeExists
		return p, nil
	}
	if err := previewReplace(ctx, hostClient, k.GVR, existing, &p); err != nil {
		return plannedObject{}, err
	}
	p.create = createLater
	return p, nil
}

// planSecret is the preview of the import Secret: created when there is none
// (its dry-run has the placeholder in place of the manifest URL). An existing
// Secret without the labels that b gives ends with CONFLICT before any write, and so
// does one with them that does not carry ImportScriptAnnotation, which this CLI
// did not write: the command never replaces it. A Secret with the labels and
// the annotation is kept when the Job that reads it is kept, else replaced. The
// Secret is created at apply, with the manifest URL.
func planSecret(ctx context.Context, hostClient engine.ClusterClient, imp importObjects, t virtualTarget, jobKept bool, b binding) (plannedObject, error) {
	k := kindRow("secret")
	p := plannedObject{kind: k.Name, gvr: k.GVR, namespace: t.namespace, name: importName(t.name), body: imp.secret}
	existing, err := hostClient.Get(ctx, k.GVR, t.namespace, p.name)
	switch {
	case clierr.IsNotFound(err):
		if _, _, err := planObjectCreate(ctx, hostClient, k, t.namespace, withBindingLabels(imp.secret, b.labels()), t.host); err != nil {
			return plannedObject{}, err
		}
		p.outcome, p.create = safety.OutcomeWillBeCreated, createLater
		return p, nil
	case err != nil:
		return plannedObject{}, err
	}
	if err := b.refuseExisting(existing, "secret", t); err != nil {
		return plannedObject{}, err
	}
	switch {
	case existing.GetAnnotations()[ImportScriptAnnotation] == "":
		return plannedObject{}, clierr.New(clierr.CodeConflict, fmt.Sprintf("Secret %s/%s exists and this CLI did not write it (it has no annotation %s); the command does not delete it: delete it yourself or give the virtual cluster another name",
			t.namespace, p.name, ImportScriptAnnotation))
	case jobKept:
		p.outcome = safety.OutcomeExists
		return p, nil
	}
	if err := previewReplace(ctx, hostClient, k.GVR, existing, &p); err != nil {
		return plannedObject{}, err
	}
	p.create = createLater
	return p, nil
}

// createLater marks an object that execute creates once it has the Rancher
// cluster id, the uid and, for the Secret, the manifest URL.
func createLater(context.Context) (runtime.Result, error) { return runtime.Result{}, nil }

// keepJob reports whether an existing import Job is kept: it carries
// ImportScriptAnnotation with hash, which says it runs this CLI's script, its
// ConfigMap is not replaced, and its Failed condition is not True.
func keepJob(job *unstructured.Unstructured, hash string, cmReplaced bool) bool {
	if cmReplaced || job.GetAnnotations()[ImportScriptAnnotation] != hash {
		return false
	}
	failed := false
	engine.EachCondition(job.Object, func(typ, status, _, _ string) bool {
		if typ == "Failed" && status == "True" {
			failed = true
			return false
		}
		return true
	})
	return !failed
}

// previewReplace previews the delete of an object that the run replaces: a
// dry-run delete with the resourceVersion that the read returned, which the
// delete at apply sends too.
func previewReplace(ctx context.Context, client engine.ClusterClient, gvr schema.GroupVersionResource, existing *unstructured.Unstructured, p *plannedObject) error {
	rv := existing.GetResourceVersion()
	if rv == "" {
		return clierr.New(clierr.CodeGeneric, "internal error: the server's response for "+p.kind+" "+p.name+" has no resourceVersion; nothing was sent")
	}
	if err := client.Delete(ctx, gvr, p.namespace, p.name, rv, true); err != nil {
		return err
	}
	p.outcome = safety.OutcomeWillBeReplaced
	p.replace = func(ctx context.Context) error { return client.Delete(ctx, gvr, p.namespace, p.name, rv, false) }
	return nil
}

// execute is the apply: the provisioning cluster first, then the Rancher
// cluster id (status.clusterName) and the manifest URL, and then each object on
// the host in the order of the preview (the k3k Cluster, the ConfigMap, the
// Secret, the Job), each created from its body with two labels whose values
// are the Rancher cluster id and the uid of the provisioning cluster. No host
// object is created without the id and the uid. With the wait on, it waits for
// the k3k Cluster's Ready, the Job's Complete and the Rancher cluster's Active
// state.
func (c *createVirtualCmd) execute(local, hostClient engine.ClusterClient, t virtualTarget, planned []plannedObject, imp importObjects, w wait) runtime.ExecuteFunc {
	return func(ctx context.Context) (runtime.Result, error) {
		objs := make([]safety.Object, len(planned))
		for i, p := range planned {
			objs[i] = p.object()
			if p.outcome != safety.OutcomeExists {
				objs[i].Outcome = safety.OutcomeNotAttempted
			}
		}
		wrote := false
		fail := func(i int, err error) error {
			if i >= 0 {
				objs[i].Outcome = safety.OutcomeFailed
				if clierr.From(err).OutcomeUnknown {
					// The write may have been applied: its response was
					// lost.
					objs[i].Outcome = safety.OutcomeUnknown
				}
			}
			if !wrote {
				return err
			}
			return stopped(err, t, objs)
		}
		uid := ""
		for _, p := range planned {
			if p.uid != "" {
				uid = p.uid
			}
		}
		for i, p := range planned {
			if p.kind != kindRow("provisioningcluster").Name || p.outcome == safety.OutcomeExists {
				continue
			}
			res, err := p.create(ctx)
			if err != nil {
				return runtime.Result{}, fail(i, err)
			}
			wrote = true
			objs[i].Outcome = done(p.outcome)
			if data, ok := res.Data.(map[string]any); ok {
				uid, _, _ = unstructured.NestedString(data, "metadata", "uid")
			}
		}
		url, id, err := c.manifestURL(ctx, local, t.name, uid)
		if err != nil {
			return runtime.Result{}, fail(-1, err)
		}
		if uid == "" || id == "" {
			missing := fmt.Sprintf("the response to the create of provisioning cluster %s/%s has no metadata.uid", provisioning.ClusterNamespace, t.name)
			if uid != "" {
				missing = fmt.Sprintf("provisioning cluster %s/%s has no Rancher cluster id (status.clusterName)", provisioning.ClusterNamespace, t.name)
			}
			return runtime.Result{}, fail(-1, clierr.New(clierr.CodeGeneric, fmt.Sprintf("%s: the command creates no object on host cluster %s without it, and nothing was created there", missing, t.typed)))
		}
		labels := bindingLabels(id, uid)
		for i, p := range planned {
			if p.kind == kindRow("provisioningcluster").Name || p.outcome == safety.OutcomeExists {
				continue
			}
			body := withBindingLabels(p.body, labels)
			if p.kind == kindRow("secret").Name {
				body = withURL(body, url)
			}
			if p.kind == kindRow("job").Name {
				if err := checkConfigMapUnchanged(ctx, hostClient, imp, t); err != nil {
					return runtime.Result{}, fail(i, err)
				}
			}
			if p.replace != nil {
				if err := p.replace(ctx); err != nil && !clierr.IsNotFound(err) {
					return runtime.Result{}, fail(i, err)
				}
				wrote = true
			}
			if _, err := hostClient.Create(ctx, p.gvr, t.namespace, body, false); err != nil {
				if p.kind == kindRow("secret").Name {
					err = withoutURL(err, url)
				}
				return runtime.Result{}, fail(i, err)
			}
			wrote = true
			objs[i].Outcome = done(p.outcome)
		}
		if w.on {
			if err := c.waitImported(ctx, hostClient, t, id, imp.hash, w); err != nil {
				return runtime.Result{}, stopped(err, t, objs)
			}
		}
		return virtualResult(t, id, objs, w.on), nil
	}
}

// checkConfigMapUnchanged reads the import ConfigMap right before the Job that
// mounts it is created and refuses a ConfigMap whose data is not the data this
// CLI writes: the Job runs the script of the ConfigMap that it finds by name.
func checkConfigMapUnchanged(ctx context.Context, hostClient engine.ClusterClient, imp importObjects, t virtualTarget) error {
	cm, err := hostClient.Get(ctx, kindRow("configmap").GVR, t.namespace, importName(t.name))
	if err != nil {
		return err
	}
	if !sameData(cm, imp.configMap) {
		return clierr.New(clierr.CodeConflict, fmt.Sprintf("the ConfigMap %s/%s changed while this command ran, and the Job that runs its script was not created; run the same command again, which replaces it",
			t.namespace, importName(t.name)))
	}
	return nil
}

// done is the outcome of an object once the command wrote it.
func done(planned string) string {
	if planned == safety.OutcomeWillBeReplaced {
		return safety.OutcomeReplaced
	}
	return safety.OutcomeCreated
}

// withoutURL is err rebuilt from its code and message alone, with every copy
// of the manifest URL, of its last path segment and of the token in that
// segment replaced: a server's refusal of the Secret can quote the value of a
// field whole or in part, and the details of the server's error are not
// kept.
func withoutURL(err error, url string) error {
	ce := clierr.From(err)
	msg := ce.Message
	if url != "" {
		segment := url[strings.LastIndex(url, "/")+1:]
		token, _, _ := strings.Cut(segment, "_")
		msg = strings.ReplaceAll(msg, url, "<the manifest URL>")
		for _, part := range []string{segment, token} {
			if len(part) >= 8 {
				msg = strings.ReplaceAll(msg, part, "<the cluster registration token>")
			}
		}
	}
	out := clierr.New(ce.Code, msg).WithRetryable(ce.Retryable)
	out.OutcomeUnknown = ce.OutcomeUnknown
	return out
}

// manifestURL waits, within tokenTimeLimit, for the management cluster id of
// the new provisioning cluster (status.clusterName) and for the manifest URL
// of its default cluster registration token, which Rancher creates a moment after
// the cluster and lets its creator read a moment after that: a refused (403)
// or missing (404) token is read again. The provisioning cluster is read as
// readProvisioningCluster reads it; a refused (403) or missing (404) read is
// read again too, because the creator's access to it comes from a Rancher
// controller a moment after the create. A provisioning cluster whose uid is
// not wantUID, the one that this run read or created, is refused with CONFLICT:
// another Rancher cluster of the name would get the virtual cluster. The
// command never creates a token.
func (c *createVirtualCmd) manifestURL(ctx context.Context, local engine.ClusterClient, name, wantUID string) (url, id string, err error) {
	root, err := c.roots.Root()
	if err != nil {
		return "", "", err
	}
	deadline := time.Now().Add(tokenTimeLimit)
	for {
		obj, err := readProvisioningCluster(ctx, local, c.roots, name)
		if err != nil && !clierr.IsNotFound(err) && !forbidden(err) {
			return "", "", err
		}
		refused := forbidden(err)
		if obj != nil {
			if wantUID != "" && string(obj.GetUID()) != wantUID {
				return "", "", clierr.New(clierr.CodeConflict, fmt.Sprintf("provisioning cluster %s/%s was deleted and created again while this command ran (its uid was %s and is now %s); the import is not done, and the Job was not created",
					provisioning.ClusterNamespace, name, wantUID, obj.GetUID()))
			}
			id, _, _ = unstructured.NestedString(obj.Object, "status", "clusterName")
		}
		if id != "" {
			crt, err := provisioning.FetchDefaultCRT(ctx, root, id)
			switch {
			case err == nil && crt.ManifestURL != "":
				return crt.ManifestURL, id, nil
			case err != nil && !forbidden(err) && !clierr.IsNotFound(err):
				return "", id, err
			}
		}
		if !time.Now().Before(deadline) {
			what := "the provisioning cluster has no status.clusterName yet"
			if refused {
				what = fmt.Sprintf("you cannot get provisioning cluster %s/%s yet (HTTP 403)", provisioning.ClusterNamespace, name)
			}
			if id != "" {
				what = "the default cluster registration token of cluster " + id + " has no manifest URL yet"
			}
			return "", id, clierr.Retryable(clierr.CodeGeneric, fmt.Sprintf("no cluster registration token after %s: %s; the import is not done", tokenTimeLimit, what))
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return "", id, err
		}
	}
}

// sleep waits for d or the end of ctx.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// waitImported waits, within one --timeout, for the k3k Cluster's Ready,
// the import Job's Complete and the Rancher cluster's Active state.
func (c *createVirtualCmd) waitImported(ctx context.Context, hostClient engine.ClusterClient, t virtualTarget, id, hash string, w wait) error {
	deadline := time.Now().Add(w.timeout)
	left := func() wait { return wait{on: true, timeout: max(time.Until(deadline), time.Millisecond), text: w.text} }
	if err := waitReady(ctx, hostClient, t.namespace, t.name, t.typed, left()); err != nil {
		return err
	}
	if err := waitJob(ctx, hostClient, t, hash, left()); err != nil {
		return err
	}
	return c.waitActive(ctx, id, left())
}

// waitJob waits until the import Job's Complete condition is True. It ends
// at once when its Failed condition is True, with the condition's message
// and, for a Job that runs this CLI's script, how to read its log. At the
// timeout it gives the waiting reason of the Job's pod.
func waitJob(ctx context.Context, hostClient engine.ClusterClient, t virtualTarget, hash string, w wait) error {
	k := kindRow("job")
	name := importName(t.name)
	return engine.WaitObject(ctx, hostClient, engine.WaitParams{
		GVR: k.GVR, Namespace: t.namespace, Name: name,
		Timeout: w.timeout, Interval: pollInterval, SpacingFrom: engine.SpacingFromReturn,
		Observe: func(_ context.Context, obj *unstructured.Unstructured, _ engine.WaitSource) (engine.WaitOutcome, error) {
			var complete, failed bool
			var message string
			engine.EachCondition(obj.Object, func(typ, status, _, msg string) bool {
				switch {
				case typ == "Complete" && status == "True":
					complete = true
				case typ == "Failed" && status == "True":
					failed, message = true, msg
				}
				return true
			})
			switch {
			case complete:
				return engine.WaitDone, nil
			case failed:
				return engine.WaitContinue, jobFailed(obj, t, message, hash)
			}
			return engine.WaitContinue, nil
		},
		RecordErr: func(ctx context.Context, err error) bool {
			_, hasStatus := clierr.HTTPStatus(err)
			return ctx.Err() == nil || hasStatus
		},
		OnAbort:  func(err error) error { return err },
		OnCancel: func(ctx context.Context, _ *unstructured.Unstructured, _ *clierr.Error) error { return ctx.Err() },
		OnTimeout: func(_ *unstructured.Unstructured, lastErr *clierr.Error) error {
			msg := fmt.Sprintf("timed out after %s waiting for the import Job %s/%s to complete", w.text, t.namespace, name)
			if reason := podWaitingReason(ctx, hostClient, t.namespace, name); reason != "" {
				msg += "; its pod is waiting: " + reason
			}
			if lastErr != nil {
				msg += fmt.Sprintf("; last error: %s: %s", lastErr.Code, lastErr.Message)
			}
			return clierr.Retryable(clierr.CodeGeneric, msg)
		},
	})
}

// jobFailed is the error of an import Job whose Failed condition is True. A
// Job whose ImportScriptAnnotation is hash, the hash of this CLI's script,
// runs that script, and the error says how to read its log; the remedy is
// given for a Job that this CLI wrote only.
func jobFailed(job *unstructured.Unstructured, t virtualTarget, message, hash string) error {
	text := fmt.Sprintf("the import Job %s/%s failed: %s", t.namespace, job.GetName(), message)
	if hash != "" && job.GetAnnotations()[ImportScriptAnnotation] == hash {
		text = clierr.Text(text+fmt.Sprintf("; its log is read with kubectl logs job/%s -n %s on host cluster %s", job.GetName(), t.namespace, t.typed),
			clierr.Lead(", whose kubeconfig comes from: "), clierr.NewCommand("kubeconfig").FlagValue("--cluster", t.typed))
	}
	return clierr.New(clierr.CodeGeneric, text).WithRetryable(false)
}

// podWaitingReason is the waiting reason of the container of the import Job's
// pod, such as ImagePullBackOff, "" when there is none or the pods cannot
// be listed.
func podWaitingReason(ctx context.Context, hostClient engine.ClusterClient, namespace, job string) string {
	list, err := hostClient.List(ctx, kindRow("pod").GVR, namespace, "batch.kubernetes.io/job-name="+job)
	if err != nil {
		return ""
	}
	var reasons []string
	for _, pod := range list.Items {
		statuses, _, _ := unstructured.NestedSlice(pod.Object, "status", "containerStatuses")
		for _, s := range statuses {
			m, _ := s.(map[string]any)
			if reason, _, _ := unstructured.NestedString(m, "state", "waiting", "reason"); reason != "" && !slices.Contains(reasons, reason) {
				reasons = append(reasons, reason)
			}
		}
	}
	return strings.Join(reasons, ", ")
}

// waitActive waits until Steve serves the state active for the management
// cluster id, the state that the Rancher UI shows for an imported cluster.
func (c *createVirtualCmd) waitActive(ctx context.Context, id string, w wait) error {
	deadline := time.Now().Add(w.timeout)
	last := ""
	for {
		obj, err := steve.GetCluster(ctx, steve.RootFactoryGetter(c.roots), id)
		if err == nil {
			last = steve.ObjectState(obj)
			if last == "active" {
				return nil
			}
		} else if ctx.Err() != nil {
			return ctx.Err()
		}
		if !time.Now().Before(deadline) {
			if last == "" {
				last = "not read"
			}
			return clierr.Retryable(clierr.CodeGeneric, fmt.Sprintf("timed out after %s waiting for Rancher cluster %s to be Active; last state: %s", w.text, id, last))
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return err
		}
	}
}

// VirtualClusterObjects is the details payload of a create virtual-cluster
// run that stopped after it wrote: every object with what happened to it.
type VirtualClusterObjects struct {
	Objects []safety.Object `json:"objects"`
}

// TextDetails lists each outcome with the objects that have it.
func (d VirtualClusterObjects) TextDetails() []clierr.DetailLine {
	return runtime.ObjectDetailLines(d.Objects, "")
}

// MapText maps the message of every object.
func (d VirtualClusterObjects) MapText(f func(string) string) clierr.TextDetails {
	objects := make([]safety.Object, len(d.Objects))
	for i, o := range d.Objects {
		o.Message = f(o.Message)
		objects[i] = o
	}
	d.Objects = objects
	return d
}

// stopped is the error of a run that stopped after it wrote: the cause's code
// and message, what the objects that exist mean, and the delete as the hint.
func stopped(err error, t virtualTarget, objs []safety.Object) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	ce := clierr.From(err)
	out := clierr.New(ce.Code, ce.Message+"; create virtual-cluster stopped, and the objects that it created stay: run the same command again to finish the import, "+
		"or preview the delete of them with the hint").
		WithRetryable(ce.Retryable).
		WithHintCommand(clierr.NewCommand("delete virtual-cluster").Arg(t.name).Flag("--dry-run")).
		WithDetails(VirtualClusterObjects{Objects: slices.Clone(objs)})
	out.OutcomeUnknown = ce.OutcomeUnknown
	return out
}

// virtualResult is the result of a run that wrote: the objects with their
// outcomes, and how to get a kubeconfig of the virtual cluster.
func virtualResult(t virtualTarget, id string, objs []safety.Object, waited bool) runtime.Result {
	verb := "created"
	lines := runtime.ObjectLines(objs, "")
	if waited {
		lines = append(lines, clierr.Text("imported: Rancher cluster "+id+" is Active", clierr.Lead("; a kubeconfig of it comes from: "), clierr.NewCommand("kubeconfig").FlagValue("--cluster", id)))
	} else {
		lines = append(lines, "Rancher cluster "+id+" exists; the command did not wait for the import to finish")
	}
	res := runtime.MutationText("virtual-cluster", t.name, verb, lines...)
	res.Kind = "VirtualCluster"
	res.Data = map[string]any{"name": t.name, "cluster": id, "host": t.host, "namespace": t.namespace, "objects": objs, "waited": waited}
	return res
}
