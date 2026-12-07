package projects

import (
	"context"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The namespace annotations Rancher's resource quota controllers read and
// write: the namespace's own resource quota and its default container
// resource limits.
const (
	resourceQuotaKey                 = "field.cattle.io/resourceQuota"
	containerDefaultResourceLimitKey = "field.cattle.io/containerDefaultResourceLimit"
)

type moveNamespaceCmd struct {
	clients    engine.ClusterClientFactory
	namespaces completion.Source
}

// NewMoveNamespace builds `project move-namespace <namespace> --project <p>
// --cluster <c>` (mutating): one update that sets the project fields of an
// existing namespace to the target project, through SetMembership.
// namespaces is the live source of the namespace argument; the caller
// passes it because the package that declares it imports this one in its
// tests.
func NewMoveNamespace(clients engine.ClusterClientFactory, namespaces completion.Source) runtime.Command {
	return &moveNamespaceCmd{clients: clients, namespaces: namespaces}
}

func (moveNamespaceCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "project move-namespace",
		Usage: "Move a namespace to another project",
		Desc: "Moves a namespace to the project --project selects in one update of the namespace's `field.cattle.io/projectId` project fields, " +
			"as the Rancher UI's Move writes them. Rancher then creates the role bindings of the target project's members " +
			"in the namespace, deletes those of the old project's members, and replaces the copies of the old project's " +
			"project-scoped secrets with the target project's. It can change or delete the namespace's ResourceQuota " +
			"and change its LimitRange. Each is built from the target project's defaults (the default resource quota " +
			"for namespaces and the default container resource limits), and a value in the namespace's " +
			"`field.cattle.io/resourceQuota` or `field.cattle.io/containerDefaultResourceLimit` annotation, which can still contain " +
			"the defaults of a project the namespace was in, takes precedence. The ResourceQuota keeps only the resources " +
			"listed in the default resource quota for namespaces. When the target project's resource quota has no room left " +
			"for a resource, a new ResourceQuota gets 0 for it and an existing one is not changed. Rancher deletes the " +
			"ResourceQuota unless the target project sets a resource quota and a default resource quota for namespaces. " +
			"You need `manage-namespaces` on the target project. A namespace in no project is added to the target " +
			"project; a namespace already in it is not changed. To take a namespace out of its project, use `" + clierr.Rancher + " project remove-namespace`.",
		CommandType: runtime.Mutating,
		Args:        []runtime.ArgSpec{{Name: "namespace", Type: "string", Required: true}},
		Flags: []runtime.ArgSpec{
			runtime.ProjectFlag(true, "target project `id|name`"),
			clusterFlag("cluster `id|name` of the namespace"),
		},
		Examples:    []string{"rancher project move-namespace team-a --project p-y --cluster c-x --apply"},
		Destructive: "false",
		Auth:        true,
		Shape:       runtime.ShapeText,
	}
}

// LiveSource completes the namespace argument from the source the
// constructor was given.
func (c moveNamespaceCmd) LiveSource() completion.Source { return c.namespaces }

func (c moveNamespaceCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	nsName, err := membershipArgs(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	cluster, client, err := membershipCluster(ctx, c.clients, in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	target, ok, err := runtime.TypedProjectOn(ctx, in, cluster)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	if !ok {
		return safety.Effect{}, nil, clierr.New(clierr.CodeGeneric, "internal error: project move-namespace ran without --project")
	}
	before, err := getNamespace(ctx, client, nsName)
	if err != nil {
		return safety.Effect{}, nil, err
	}

	if isFleetNamespace(before) {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, fmt.Sprintf("%s is a Fleet namespace; project move-namespace does not move it", nsName))
	}

	after := before.DeepCopy()
	SetMembership(after, cluster, target.ID)

	old, inProject := projectOn(before, cluster)
	switch {
	case !inProject:
		eff, exec, err := planMembershipUpdate(ctx, client, before, after, cluster, func(res runtime.Result) runtime.Result {
			return withContextLine(res, clierr.Plain(fmt.Sprintf("added to project %s", target.ID)))
		})
		if err != nil {
			return eff, exec, err
		}
		if w, ok := resourceQuotaWarning(before, nsName, target); ok {
			eff.Warnings = append(eff.Warnings, w)
		}
		return eff, exec, nil
	case old == target.ID:
		return planMembershipUpdate(ctx, client, before, after, cluster, func(res runtime.Result) runtime.Result {
			return withContextLine(res, clierr.Plain(fmt.Sprintf("already in project %s", target.ID)))
		})
	}

	eff, exec, err := planMembershipUpdate(ctx, client, before, after, cluster, func(res runtime.Result) runtime.Result {
		return withContextLine(res, clierr.Sprintf("moved from project %s to project %s", output.FilterValue(old), output.FilterValue(target.ID)))
	})
	if err != nil {
		return eff, exec, err
	}
	eff.Warnings = append(eff.Warnings, moveWarnings(before, nsName, old, target)...)
	return eff, exec, nil
}

// moveWarnings are the preview warnings of a move of ns from project old to
// target: what Rancher changes in the namespace after the write. The
// pipeline writes each warning through the writer filter.
func moveWarnings(ns *unstructured.Unstructured, nsName, old string, target runtime.Project) []string {
	warnings := []string{fmt.Sprintf(
		"%s moves from project %s to project %s: Rancher creates the role bindings of %s's members in %s, deletes those of %s's members, and replaces the copies of %s's project-scoped secrets with %s's",
		nsName, old, target.ID, target.ID, nsName, old, old, target.ID)}
	if w, ok := resourceQuotaWarning(ns, nsName, target); ok {
		warnings = append(warnings, w)
	}
	return warnings
}

// resourceQuotaWarning is the preview warning of a move of ns into target
// when a resource quota or default container resource limits apply: the
// target project sets resourceQuota or containerDefaultResourceLimit, or the
// namespace carries its own resource quota or default container resource
// limit annotation. ok is false when none applies.
func resourceQuotaWarning(ns *unstructured.Unstructured, nsName string, target runtime.Project) (string, bool) {
	annotations := ns.GetAnnotations()
	_, ownQuota := annotations[resourceQuotaKey]
	_, ownLimit := annotations[containerDefaultResourceLimitKey]
	if !target.ResourceQuota && !target.ContainerDefaultResourceLimit && !ownQuota && !ownLimit {
		return "", false
	}
	return fmt.Sprintf(
		"Rancher can change or delete %s's ResourceQuota and can change its LimitRange: each is built from %s's defaults, and a value in %s's field.cattle.io/resourceQuota or field.cattle.io/containerDefaultResourceLimit annotation, which can still contain the defaults of a project %s was in, takes precedence; Rancher deletes the ResourceQuota unless %s sets a resource quota and a default resource quota for namespaces",
		nsName, target.ID, nsName, nsName, target.ID), true
}

// isFleetNamespace is the test Rancher's IsFleetNamespace applies
// (pkg/controllers/managementuser/rbac): the namespace is fleet-local,
// fleet-default or cattle-fleet-clusters-system, or carries the label
// fleet.cattle.io/managed with the value "true".
func isFleetNamespace(ns *unstructured.Unstructured) bool {
	switch ns.GetName() {
	case "fleet-local", "fleet-default", "cattle-fleet-clusters-system":
		return true
	}
	return ns.GetLabels()["fleet.cattle.io/managed"] == "true"
}
