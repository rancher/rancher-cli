package inspect

import (
	"cmp"
	"context"
	"slices"

	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/projects"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// collectByProject groups the pods of the cluster by the project that owns
// their namespace and calls aggregateUsage for each group. The project that
// owns a namespace is read from the namespaces of the cluster: the list of every
// namespace or, when the Kubernetes API refuses it, the namespaces the Steve
// API lists for the caller. Pods in unowned namespaces land in a "<none>" row.
// With --project, only that project's bucket is returned, with the display
// name of the project the pipeline resolved; without it, the projects the
// Steve API lists for the caller give the buckets. The pods come from one list
// across all namespaces or, when the Kubernetes API refuses it, from one list
// in each namespace of the project (--project) or in each namespace of the
// namespace list read above. --namespace narrows to that namespace's pods (a member check applies
// when --project is also set); --node narrows to pods on that node.
func (c *usageCmd) collectByProject(ctx context.Context, client engine.ClusterClient, clusterID string, sec *sections, in runtime.Input) (runtime.Result, error) {
	namespace := in.String(resources.FlagNamespace)
	nodeName := in.String("node")
	podKind, _ := kinds.Lookup("pod")
	nsKind, _ := kinds.Lookup("namespace")

	displayByID := map[string]string{}
	var filterID string
	p, scoped, err := runtime.TypedProjectOn(ctx, in, clusterID)
	if err != nil {
		return runtime.Result{}, err
	}
	if scoped {
		filterID = p.ID
		displayByID[p.ID] = cmp.Or(p.DisplayName, p.ID)
	} else {
		root, err := c.roots.Root()
		if err != nil {
			return runtime.Result{}, err
		}
		list, err := steve.Projects(ctx, steve.RootGetter(root), clusterID)
		if err != nil {
			return runtime.Result{}, err
		}
		for _, proj := range list {
			displayByID[proj.ID] = cmp.Or(proj.DisplayName, proj.ID)
		}
	}

	// The namespaces of the cluster tell each namespace's project: the list
	// across all namespaces, or, when the Kubernetes API refuses it, the
	// namespaces the Steve API lists for the caller.
	nsItems, viaSteve, err := resources.NamespacesAfterForbidden(ctx, c.clients, c.roots, clusterID)
	if err != nil {
		return runtime.Result{}, err
	}
	nsByProject := map[string]string{} // namespace name → project id
	for i := range nsItems {
		ns := nsItems[i].GetName()
		var pid string // empty string means unowned
		if nsCluster, nsProject, ok := projects.ProjectOf(&nsItems[i]); ok && nsCluster == clusterID {
			pid = nsProject
		}
		nsByProject[ns] = pid
	}

	// Without --project, a --namespace the cluster does not list is missing.
	// The namespace list read above answers it, so no extra request is made.
	if namespace != "" && filterID == "" {
		if _, listed := nsByProject[namespace]; !listed {
			return runtime.Result{}, kinds.NotFoundCurated(nsKind, namespace, clusterID)
		}
	}

	// The membership rule holds under this grouping too: --namespace with
	// --project must name a member namespace.
	if namespace != "" && filterID != "" && nsByProject[namespace] != filterID {
		return runtime.Result{}, projects.NotMemberError(namespace, filterID,
			"pass one of the project's namespaces, or omit --namespace to cover every namespace of the project")
	}

	// An ownership map the caller was authorized to read, showing the named
	// project owns no namespace, is a verified-empty scope: the bucket is a
	// verified zero, so no pod or metrics read is issued.
	if filterID != "" && !ownsAnyNamespace(nsByProject, filterID) {
		cpuReq, cpuLim, memReq, memLim, err := sumPodResources(nil)
		if err != nil {
			return runtime.Result{}, err
		}
		rows := usageRows{filterID: {
			CPURequest: cpuReq.String(), CPULimit: cpuLim.String(),
			MemoryRequest: memReq.String(), MemoryLimit: memLim.String(),
		}}
		return usageResult(byProject, rows, displayByID, sec), nil
	}

	// Pod List - in the one namespace --namespace gives; otherwise across all
	// namespaces, and, when the Kubernetes API refuses that list, in each
	// namespace the project owns (--project) or the namespaces listed above.
	var podItems []unstructured.Unstructured
	var namespaces []string
	if namespace != "" {
		namespaces = []string{namespace}
		pods, err := client.List(ctx, podKind.GVR, namespace, "")
		if err != nil {
			return runtime.Result{}, err
		}
		podItems = pods.Items
	} else {
		namespaces = namespacesOwnedBy(nsByProject, filterID)
		podItems, err = listInProject(ctx, client, podKind.GVR, namespaces, engine.NewNamespaceListLimiter())
		if err != nil {
			return runtime.Result{}, err
		}
	}

	grouped := map[string][]unstructured.Unstructured{}
	for _, pod := range filterPodsByNode(podItems, nodeName) {
		pid := nsByProject[pod.GetNamespace()]
		if filterID != "" && pid != filterID {
			continue
		}
		bucket := pid
		if bucket == "" {
			bucket = "<none>"
		}
		grouped[bucket] = append(grouped[bucket], pod)
	}

	// Ensure every known project has a row, even with zero pods - but only in
	// the unfiltered case. --namespace/--node narrow a set, so a project with
	// no matching pods is an empty set (absent row), while --project names a
	// bucket, which always gets its row.
	switch {
	case filterID != "":
		if _, ok := grouped[filterID]; !ok {
			grouped[filterID] = nil
		}
	case namespace == "" && nodeName == "":
		for id := range displayByID {
			if _, ok := grouped[id]; !ok {
				grouped[id] = nil
			}
		}
	}

	var checkNode string
	if noPods(grouped) {
		checkNode = nodeName
	}
	warnings, err := checkEmptyScope(ctx, client, "", checkNode)
	if err != nil {
		return runtime.Result{}, err
	}

	// The pod-metrics List is scoped to the one namespace when --namespace is
	// set (the rule fetchPodMetrics applies everywhere else), and, when the
	// Kubernetes API refuses the list across all namespaces, lists each of the
	// namespaces the pods were listed from.
	rows, err := aggregateUsage(ctx, client, sec, grouped, namespaces)
	if err != nil {
		return runtime.Result{}, err
	}
	// names makes the first table column show project display names while
	// JSON row keys stay project ids. "<none>" has no entry
	// and renders as-is.
	res := withCheckWarnings(usageResult(byProject, rows, displayByID, sec), warnings)
	if viaSteve && filterID == "" {
		res.Warnings = append([]string{resources.NamespaceListRefusedWarning(clusterID)}, res.Warnings...)
	}
	return res, nil
}

// namespacesOwnedBy returns, in the order of their names, the namespaces of
// nsByProject that projectID owns, or every namespace when projectID is empty.
func namespacesOwnedBy(nsByProject map[string]string, projectID string) []string {
	var names []string
	for ns, pid := range nsByProject {
		if projectID == "" || pid == projectID {
			names = append(names, ns)
		}
	}
	slices.Sort(names)
	return names
}

// ownsAnyNamespace reports whether the ownership map assigns at least one
// namespace to projectID.
func ownsAnyNamespace(nsByProject map[string]string, projectID string) bool {
	for _, pid := range nsByProject {
		if pid == projectID {
			return true
		}
	}
	return false
}
