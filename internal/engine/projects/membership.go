package projects

import (
	"context"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type addNamespaceCmd struct {
	clients engine.ClusterClientFactory
}

// NewAddNamespace builds `project add-namespace <namespace> --project <p>
// --cluster <c>` (mutating): sets the membership label and annotation on an
// existing namespace. It refuses a Fleet namespace (kinds.IsFleetNamespace) after it
// reads the namespace and before it checks whether the namespace is in another
// project.
func NewAddNamespace(clients engine.ClusterClientFactory) runtime.Command {
	return &addNamespaceCmd{clients: clients}
}

func (addNamespaceCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:        "project add-namespace",
		Usage:       "Add a namespace to a project",
		CommandType: runtime.Mutating,
		Args:        []runtime.ArgSpec{{Name: "namespace", Type: "string", Required: true}},
		Flags: []runtime.ArgSpec{
			runtime.ProjectFlag(true, "target project `id|name`"),
			clusterFlag("cluster `id|name` of the project"),
		},
		Examples:    []string{"rancher project add-namespace team-a --project p-x --cluster c-x --apply"},
		Destructive: "false",
		Auth:        true,
		Shape:       runtime.ShapeText,
	}
}

func (c addNamespaceCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	nsName, err := membershipArgs(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	cluster, client, err := membershipCluster(ctx, c.clients, in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	p, ok, err := runtime.TypedProjectOn(ctx, in, cluster)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	if !ok {
		return safety.Effect{}, nil, clierr.New(clierr.CodeGeneric, "internal error: project add-namespace ran without --project")
	}
	projectID := p.ID
	before, err := getNamespace(ctx, client, nsName)
	if err != nil {
		return safety.Effect{}, nil, err
	}

	if kinds.IsFleetNamespace(before) {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, fmt.Sprintf("%s is a Fleet namespace; project add-namespace does not add it", nsName))
	}

	current, inProject := projectOn(before, cluster)
	if inProject && current != projectID {
		hint := moveNamespaceHint(nsName, projectID, cluster)
		msg := fmt.Sprintf("namespace %q belongs to project %q; move it to project %q in one write instead of adding it", nsName, current, projectID)
		if hint.OK() {
			msg += "; the command in the hint previews the move: add --apply after reading the preview"
		}
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, msg).WithHintCommand(hint)
	}

	after := before.DeepCopy()
	SetMembership(after, cluster, projectID)

	eff, exec, err := planMembershipUpdate(ctx, client, before, after, cluster, func(res runtime.Result) runtime.Result {
		return withContextLine(res, clierr.Plain(fmt.Sprintf("added to project %s", projectID)))
	})
	if err != nil {
		return eff, exec, err
	}
	if !inProject {
		if w, ok := resourceQuotaWarning(before, nsName, p); ok {
			eff.Warnings = append(eff.Warnings, w)
		}
	}
	return eff, exec, nil
}

type removeNamespaceCmd struct {
	clients engine.ClusterClientFactory
}

// NewRemoveNamespace builds `project remove-namespace <namespace> --cluster
// <c>` (mutating): clears the membership label and annotation from an
// existing namespace. The namespace's own project annotation names the
// project it leaves, so the command takes no --project. A namespace with the
// project label and no annotation is in no project; the command removes its
// label.
func NewRemoveNamespace(clients engine.ClusterClientFactory) runtime.Command {
	return &removeNamespaceCmd{clients: clients}
}

func (removeNamespaceCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:        "project remove-namespace",
		Usage:       "Remove a namespace from its project and remove its project label",
		CommandType: runtime.Mutating,
		Args:        []runtime.ArgSpec{{Name: "namespace", Type: "string", Required: true}},
		Flags: []runtime.ArgSpec{
			clusterFlag("cluster `id|name` of the namespace"),
		},
		Examples:    []string{"rancher project remove-namespace team-a --cluster c-x --apply"},
		Destructive: "false",
		Auth:        true,
		Shape:       runtime.ShapeText,
	}
}

// ProjectRefusalHint is the command to run instead of a typed --project:
// the same removal without it, previewed, when the namespace and --cluster
// are typed.
func (removeNamespaceCmd) ProjectRefusalHint(in runtime.Input) clierr.Command {
	args := in.Args()
	cluster := in.String(engine.FlagCluster)
	if len(args) == 0 || args[0] == "" || cluster == "" {
		return clierr.Command{}
	}
	return removeNamespaceHint(args[0], cluster)
}

// moveNamespaceHint is the preview of moving the namespace to projectID, the
// id of the project the caller typed.
func moveNamespaceHint(nsName, projectID, cluster string) clierr.Command {
	return clierr.NewCommand("project move-namespace").Arg(nsName).FlagValue("--project", projectID).FlagValue("--cluster", cluster).Flag("--dry-run")
}

// removeNamespaceHint is the preview of removing the namespace from its project.
func removeNamespaceHint(nsName, cluster string) clierr.Command {
	return clierr.NewCommand("project remove-namespace").Arg(nsName).FlagValue("--cluster", cluster).Flag("--dry-run")
}

func (c removeNamespaceCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	nsName, err := membershipArgs(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	cluster, client, err := membershipCluster(ctx, c.clients, in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	before, err := getNamespace(ctx, client, nsName)
	if err != nil {
		return safety.Effect{}, nil, err
	}

	current, inProject := projectOn(before, cluster)
	if !inProject {
		if !hasProjectLabelWithoutAnnotation(before) {
			return safety.Effect{}, nil, clierr.New(clierr.CodeValidation,
				fmt.Sprintf("namespace %s is in no project; there is nothing to remove", clierr.ShellQuote(nsName)))
		}
		after := before.DeepCopy()
		ClearMembership(after)
		eff, exec, err := planMembershipUpdate(ctx, client, before, after, cluster, func(res runtime.Result) runtime.Result {
			tr := runtime.MutationText("namespace", nsName, "project label removed")
			res.Text, res.StyledText = tr.Text, tr.StyledText
			return res
		})
		if err != nil {
			return eff, exec, err
		}
		eff.Warnings = append(eff.Warnings, fmt.Sprintf("%s is in no project; removing its project label", nsName))
		return eff, exec, nil
	}

	after := before.DeepCopy()
	ClearMembership(after)

	return planMembershipUpdate(ctx, client, before, after, cluster, func(res runtime.Result) runtime.Result {
		return withContextLine(res, clierr.Sprintf("removed from project %s", output.FilterValue(current)))
	})
}

// membershipArgs validates the shared add/remove-namespace input shape: a
// required positional namespace name.
func membershipArgs(in runtime.Input) (nsName string, err error) {
	args := in.Args()
	if len(args) == 0 || args[0] == "" {
		return "", clierr.New(clierr.CodeValidation, "argument <namespace> is required")
	}
	return args[0], nil
}

// membershipCluster resolves the cluster add/remove-namespace act on and its
// client.
func membershipCluster(ctx context.Context, clients engine.ClusterClientFactory, in runtime.Input) (string, engine.ClusterClient, error) {
	cluster, err := engine.ResolveDownstreamCluster(ctx, clients, in, false)
	if err != nil {
		return "", nil, err
	}
	client, err := clients.Cluster(ctx, cluster)
	if err != nil {
		return "", nil, err
	}
	return cluster, client, nil
}

// getNamespace fetches the live namespace object add/remove-namespace
// mutate.
func getNamespace(ctx context.Context, client engine.ClusterClient, nsName string) (*unstructured.Unstructured, error) {
	nsKind, _ := kinds.Lookup("namespace")
	obj, err := client.Get(ctx, nsKind.GVR, "", nsName)
	if err != nil {
		return nil, engine.WithMissingGetHint(err, "command", nsKind.Name, nsKind.GVR, "", nsName, "update")
	}
	return obj, nil
}

// projectOn is the project a namespace belongs to on cluster, from its
// annotation. A namespace whose annotation names another cluster is in no
// project here.
func projectOn(ns *unstructured.Unstructured, cluster string) (projectID string, ok bool) {
	c, p, found := ProjectOf(ns)
	if !found || c != cluster {
		return "", false
	}
	return p, true
}

// hasProjectLabelWithoutAnnotation reports whether ns has the project
// label and no project annotation: Rancher no longer counts it in a
// project.
func hasProjectLabelWithoutAnnotation(ns *unstructured.Unstructured) bool {
	_, hasAnnotation := ns.GetAnnotations()[projectKey]
	return ns.GetLabels()[projectKey] != "" && !hasAnnotation
}

// withContextLine appends the bespoke, already-worded detail line,
// indented, below the shared "namespace/<ns> patched" text.
func withContextLine(res runtime.Result, contextLine clierr.Filtered) runtime.Result {
	tr := runtime.TextLinesOf(clierr.Plain(res.Text).TrimSuffix("\n"), contextLine)
	res.Text, res.StyledText = tr.Text, tr.StyledText
	return res
}

// planMembershipUpdate diffs before/after and previews the update through the
// shared PlanUpdate. An unchanged namespace (re-adding to its own project)
// yields an empty diff rather than an error. finish rewrites the result text
// once the mutation commits.
func planMembershipUpdate(ctx context.Context, client engine.ClusterClient, before, after *unstructured.Unstructured, cluster string, finish func(runtime.Result) runtime.Result) (safety.Effect, runtime.ExecuteFunc, error) {
	diff := engine.DiffObjects(before.Object, after.Object)
	rv := before.GetResourceVersion()
	after.SetResourceVersion(rv)
	nsKind, _ := kinds.Lookup("namespace")
	eff, exec, err := engine.PlanUpdate(ctx, client, nsKind.GVR, "", after, nsKind.Redaction(), cluster, nsKind.Name, "Namespace", diff, false)
	if err != nil {
		return eff, exec, err
	}
	wrapped := func(ctx context.Context) (runtime.Result, error) {
		res, err := exec(ctx)
		if err != nil {
			return res, err
		}
		return finish(res), nil
	}
	return eff, wrapped, nil
}

// clusterFlag is the required --cluster of a command that takes no
// --namespace, with its own description.
func clusterFlag(desc string) runtime.ArgSpec {
	f := engine.ClusterFlag(true, false)
	f.Desc = desc
	return f
}
