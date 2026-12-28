package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The warnings of the Norman path that come before the command's own.
const (
	normanClusterNoDryRun  = "Rancher's Norman API has no dry-run and takes no resourceVersion. The preview is built from reads; Rancher checks the request only when it is sent."
	normanClusterReadAgain = "--apply reads the cluster again and stops if it changed. A change made after that read, or missing from it because Steve's cache was behind, is not detected. The request can then overwrite it, a rename or a Kubernetes version change included."
)

// normanClusterInput is what the Norman path of an imported cluster update
// needs from the command after its dry-run update failed.
type normanClusterInput struct {
	// local is the client of the local cluster, which the access review goes
	// through.
	local   engine.ClusterClient
	clients engine.NormanClusterClientFactory
	roots   engine.RootClientFactory
	// dryRunErr is the error of the dry-run update through the local cluster.
	dryRunErr error
	// read is the management Cluster as Plan read it through Steve.
	read *unstructured.Unstructured
	// name is the cluster as the user typed it; distro is k3s or rke2.
	name, distro string
	row          kinds.Kind
	// diff is the diff of the update, not yet redacted.
	diff        []safety.DiffEntry
	destructive bool
}

// normanCluster is the planned update of an imported cluster's management
// Cluster through Rancher's Norman API, for a caller whose dry-run update the
// local cluster's proxy refused: what Execute needs to read the cluster again
// and send one PUT.
type normanCluster struct {
	client engine.NormanClusterClient
	roots  engine.RootClientFactory
	row    kinds.Kind
	// id is the management Cluster id; name is the cluster as the user typed
	// it.
	id, name, distro string
	// resourceVersion is the resourceVersion of the management Cluster as
	// Plan read it.
	resourceVersion string
	// diff is the diff of the update before any redaction: the body is
	// built from it, and it never reaches the Effect.
	diff []safety.DiffEntry
}

// planNorman takes the Norman path for an imported cluster whose dry-run
// update failed with in.dryRunErr, or returns the error the command ends
// with. The path is taken only when the local cluster's proxy refused the
// dry-run with no reason and the local cluster's access review allows update
// on the management Cluster. The Effect is built from the Steve read; nothing
// is sent to Norman.
func planNorman(ctx context.Context, in normanClusterInput) (safety.Effect, *normanCluster, error) {
	if !clierr.LocalProxyRefused(in.dryRunErr) {
		return safety.Effect{}, nil, in.dryRunErr
	}
	id := in.read.GetName()
	allowed, err := reviewClusterUpdate(ctx, in.local, id)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	if !allowed {
		ce, ok := errors.AsType[*clierr.Error](in.dryRunErr)
		if !ok {
			return safety.Effect{}, nil, in.dryRunErr
		}
		return safety.Effect{}, nil, ce.WithMessage(ce.Message + ". " + reviewRefusal(id))
	}
	if in.clients == nil {
		return safety.Effect{}, nil, clierr.New(clierr.CodeGeneric, "internal error: the Norman cluster client is missing")
	}
	client, err := in.clients.NormanClusters()
	if err != nil {
		return safety.Effect{}, nil, err
	}
	n := &normanCluster{
		client: client, roots: in.roots, row: in.row,
		id: id, name: in.name, distro: in.distro,
		resourceVersion: in.read.GetResourceVersion(),
		diff:            slices.Clone(in.diff),
	}
	eff := safety.Effect{
		PreviewSource:     safety.PreviewServerReads,
		WriteVia:          safety.WriteViaNormanAPI,
		Action:            safety.ActionUpdate,
		Target:            in.row.GVR.Resource + "/" + id,
		DisplayKind:       in.row.Name,
		DisplayName:       id,
		Cluster:           engine.LocalCluster,
		Diff:              engine.RedactDiff(in.diff, in.row.Redaction()),
		ResourceVersion:   n.resourceVersion,
		ConflictDetection: false,
		Reversible:        true,
		Destructive:       in.destructive,
		Warnings:          n.warnings(),
	}
	return eff, n, nil
}

// reviewRefusal is the text added to the RBAC error of the dry-run when the
// access review does not allow the update either.
func reviewRefusal(id string) string {
	return "The local cluster's access review does not allow update on clusters.management.cattle.io " + id + " either. The Cluster Owner role grants it."
}

// reviewClusterUpdate asks the local cluster whether the caller may update
// management Cluster id. A review the server refuses is its error.
func reviewClusterUpdate(ctx context.Context, local engine.ClusterClient, id string) (bool, error) {
	gvk, ok := engine.ReviewGVK(engine.ReviewSelfSubjectAccess)
	if !ok {
		return false, clierr.New(clierr.CodeGeneric, "internal error: the access review kind is missing")
	}
	review := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": gvk.Group + "/" + gvk.Version,
		"kind":       gvk.Kind,
		"spec": map[string]any{"resourceAttributes": map[string]any{
			"group": "management.cattle.io", "resource": "clusters", "verb": "update", "name": id,
		}},
	}}
	resp, err := local.PostReview(ctx, engine.ReviewRequest{Kind: engine.ReviewSelfSubjectAccess, Object: review})
	if err != nil {
		return false, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		if resp.Mapped != nil {
			return false, resp.Mapped
		}
		return false, clierr.New(clierr.CodeGeneric, fmt.Sprintf("the local cluster responded to the access review with HTTP %d", resp.Status))
	}
	if resp.Object == nil {
		return false, nil
	}
	allowed, _, _ := unstructured.NestedBool(resp.Object.Object, "status", "allowed")
	return allowed, nil
}

// warnings are the warnings of the Norman path that come before the
// command's own.
func (n *normanCluster) warnings() []string {
	out := []string{
		"you have no access to Rancher's local cluster; the command writes cluster " + n.name + " through Rancher's Norman API, the API that the Rancher UI uses",
		normanClusterNoDryRun,
		normanClusterReadAgain,
	}
	if n.setsAnnotation() {
		out = append(out, "The request carries every annotation of cluster "+n.name+" as read. "+
			"Rancher's Norman API then removes each annotation that is not in it, except keys that contain cattle.io/. "+
			"An annotation added after the read, or missing from the read because Steve's cache was behind, is removed.")
	}
	return out
}

// versionManagementPointer is the diff path of the version management
// annotation.
var versionManagementPointer = engine.PointerFor([]string{"metadata", "annotations", versionManagementAnnotation})

// setsAnnotation reports whether the update sets an annotation; the body then
// carries every annotation of the cluster.
func (n *normanCluster) setsAnnotation() bool {
	return slices.ContainsFunc(n.diff, func(e safety.DiffEntry) bool { return e.Path == versionManagementPointer })
}

// normanClusterBody builds the Norman request body from diff (the update's
// diff, before any redaction) and read (the management Cluster, read just
// before the request). The body has the display name of read. It has the
// fields that the diff sets under the distribution's config, nested as in the
// object. When the diff sets fields there but not kubernetesVersion, it has
// the kubernetesVersion of read too. Only when the diff sets the version
// management annotation, it has every annotation of read, with that one set.
// A diff entry on any other path, or one that removes a field, is refused
// before any request. So are a cluster with no display name and a config
// change of a cluster with no kubernetesVersion.
func normanClusterBody(diff []safety.DiffEntry, distro string, read *unstructured.Unstructured) (engine.NormanClusterBody, error) {
	id := read.GetName()
	name, _, _ := unstructured.NestedString(read.Object, "spec", "displayName")
	if name == "" {
		return engine.NormanClusterBody{}, clierr.New(clierr.CodeGeneric,
			fmt.Sprintf("internal error: cluster %s has no spec.displayName, which the update through Rancher's Norman API needs", id)).WithRetryable(false)
	}
	configKey := distro + "Config"
	body := engine.NormanClusterBody{Name: name, ConfigKey: configKey}
	refuse := func(path string) error {
		return clierr.New(clierr.CodeGeneric,
			fmt.Sprintf("internal error: the update of cluster %s changes %s, which the update through Rancher's Norman API does not send", id, path)).WithRetryable(false)
	}
	for _, e := range diff {
		keys := engine.SplitPointer(e.Path)
		switch {
		case e.To == nil:
			return engine.NormanClusterBody{}, refuse(e.Path)
		case e.Path == versionManagementPointer:
			value, ok := e.To.(string)
			if !ok {
				return engine.NormanClusterBody{}, refuse(e.Path)
			}
			body.Annotations = maps.Clone(read.GetAnnotations())
			if body.Annotations == nil {
				body.Annotations = map[string]string{}
			}
			body.Annotations[versionManagementAnnotation] = value
		case len(keys) > 2 && keys[0] == "spec" && keys[1] == configKey:
			if body.Changes == nil {
				body.Changes = map[string]any{}
			}
			if !setNested(body.Changes, keys[2:], e.To) {
				return engine.NormanClusterBody{}, refuse(e.Path)
			}
		default:
			return engine.NormanClusterBody{}, refuse(e.Path)
		}
	}
	if _, set := body.Changes["kubernetesVersion"]; len(body.Changes) > 0 && !set {
		// Rancher responds with 409 to a config without a kubernetesVersion: it
		// checks the request, not the object that the request is merged into.
		version, _, _ := unstructured.NestedString(read.Object, "spec", configKey, "kubernetesVersion")
		if version == "" {
			return engine.NormanClusterBody{}, clierr.New(clierr.CodeGeneric,
				fmt.Sprintf("internal error: cluster %s has no spec.%s.kubernetesVersion, which the update through Rancher's Norman API needs", id, configKey)).WithRetryable(false)
		}
		body.Changes["kubernetesVersion"] = version
	}
	return body, nil
}

// setNested sets value at keys in m, making the maps on the way. It reports
// false when a value on the way is not a map.
func setNested(m map[string]any, keys []string, value any) bool {
	for _, k := range keys[:len(keys)-1] {
		next, ok := m[k]
		if !ok {
			child := map[string]any{}
			m[k] = child
			m = child
			continue
		}
		if m, ok = next.(map[string]any); !ok {
			return false
		}
	}
	m[keys[len(keys)-1]] = value
	return true
}

// send reads the management Cluster through Steve again, stops when it is gone
// or changed since Plan read it, then sends the update once. An empty diff
// sends nothing. It returns the cluster as read again and whether the request
// was sent.
func (n *normanCluster) send(ctx context.Context) (*unstructured.Unstructured, bool, error) {
	read, err := resources.ManagementClusterThroughSteve(ctx, n.roots, n.id)
	switch {
	case clierr.IsNotFound(err):
		return nil, false, clierr.New(clierr.CodeNotFound, "cluster "+n.name+" was deleted since the preview").WithCause(err)
	case err != nil:
		return nil, false, err
	case read.GetResourceVersion() != n.resourceVersion:
		return nil, false, clierr.Retryable(clierr.CodeConflict, "cluster "+n.name+" changed since the preview; run the command again")
	}
	if len(n.diff) == 0 {
		return read, false, nil
	}
	body, err := normanClusterBody(n.diff, n.distro, read)
	if err != nil {
		return nil, false, err
	}
	if err := n.client.UpdateCluster(ctx, n.id, body); err != nil {
		return nil, false, n.putError(err)
	}
	return read, true, nil
}

// putError is the error of the PUT. A response that does not say whether
// Rancher stored the update is clierr.UnknownOutcome, with the command that
// reads the cluster to check with. A 409 is a retryable CONFLICT, with
// Rancher's message when it sent one, and a 404 is NOT_FOUND: Norman stored
// nothing. Every other refusal keeps the code of the status table.
func (n *normanCluster) putError(err error) error {
	if u, ok := errors.AsType[*engine.ActionOutcomeUnknown](err); ok {
		return clierr.UnknownOutcome("the update of cluster "+n.name+" through Rancher's Norman API", clierr.OutcomeCause(u.Err), u.Err, clierr.NewCommand("get cluster").Arg(n.id))
	}
	if r, ok := errors.AsType[*engine.ActionRefused](err); ok {
		switch status, _ := clierr.HTTPStatus(r.Err); status {
		case http.StatusConflict:
			msg := "Rancher reported a conflict (HTTP 409) on cluster " + n.name + ". Nothing was written. Run the command again."
			if said := engine.ServerText(r.Body); said != "" {
				msg += " Rancher's message: " + said
			}
			return clierr.Retryable(clierr.CodeConflict, msg).WithCause(r.Err)
		case http.StatusNotFound:
			return clierr.New(clierr.CodeNotFound, "Rancher's Norman API responded with 404 for cluster "+n.name+", which the Steve API served just before; nothing was written").WithCause(r.Err)
		}
		return r.Err
	}
	return err
}

// upgradeExec is the executor of cluster upgrade on the Norman path. The
// command's own executor reports or waits after it.
func (n *normanCluster) upgradeExec() runtime.ExecuteFunc {
	return func(ctx context.Context) (runtime.Result, error) {
		if _, _, err := n.send(ctx); err != nil {
			return runtime.Result{}, err
		}
		return runtime.Result{Kind: "Cluster"}, nil
	}
}

// strategyExec is the executor of cluster set-upgrade-strategy on the Norman
// path. After the request it reads the cluster through Steve once and returns
// it as the result data; Steve serves from a cache, which a warning says when
// the read does not have the new value of each diff entry at its path. A
// failed read after an accepted request is a warning. When nothing was sent,
// the data is the cluster as read before.
func (n *normanCluster) strategyExec() runtime.ExecuteFunc {
	return func(ctx context.Context) (runtime.Result, error) {
		before, sent, err := n.send(ctx)
		if err != nil {
			return runtime.Result{}, err
		}
		out := runtime.MutationText("cluster", n.name, "upgrade strategy set")
		out.Kind = "Cluster"
		if !sent {
			out.Data = engine.ScrubObject(before.Object, n.row.Redaction())
			return out, nil
		}
		after, err := resources.ManagementClusterThroughSteve(ctx, n.roots, n.id)
		if err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("the change was accepted; reading cluster %s after it failed (%s)", n.name, clierr.From(err).Code))
			return out, nil
		}
		if !n.showsDiff(after) {
			out.Warnings = append(out.Warnings, "the cluster as Steve served it after the request may not show the change yet")
		}
		out.Data = engine.ScrubObject(after.Object, n.row.Redaction())
		return out, nil
	}
}

// showsDiff reports whether obj has, at the path of each diff entry, that
// entry's To value. Values are compared as JSON, since a number read from a
// server and one the command set can differ in Go type.
func (n *normanCluster) showsDiff(obj *unstructured.Unstructured) bool {
	for _, e := range n.diff {
		got, found, err := unstructured.NestedFieldNoCopy(obj.Object, engine.SplitPointer(e.Path)...)
		if err != nil || !found || !sameJSON(got, e.To) {
			return false
		}
	}
	return true
}

// sameJSON reports whether a and b encode to the same JSON.
func sameJSON(a, b any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

// waitClient is the client of cluster upgrade --wait on the Norman path.
func (n *normanCluster) waitClient(local engine.ClusterClient) engine.ClusterClient {
	return steveClusterWaitClient{ClusterClient: local, roots: n.roots}
}

// steveClusterWaitClient is the client of a wait on the Norman path: its Get
// reads the management Cluster through the Steve API, which serves it to a
// Cluster Owner. It embeds the local client only to be an
// engine.ClusterClient: the wait calls nothing else, and the embedded
// interface offers no watch; the wait polls.
type steveClusterWaitClient struct {
	engine.ClusterClient
	roots engine.RootClientFactory
}

func (c steveClusterWaitClient) Get(ctx context.Context, _ schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
	return resources.ManagementClusterThroughSteve(ctx, c.roots, name)
}
