package inspect

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	projectscomplete "github.com/rancher/rancher-cli/internal/engine/projects/complete"
	"github.com/rancher/rancher-cli/internal/engine/rbac"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/output/style"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type projectCmd struct {
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
}

// NewInspectProject builds `inspect project <name-or-id> --cluster <c>`: the
// project's identity, member namespaces with workload counts, members
// (prtbs), resourceQuota spec, and a usage summary, joined into one
// document. Only the project itself is required: every other collector
// degrades to a `degraded` entry and its warning rather than failing the
// command. resourceQuota absence is not a failure - null is enough, no
// warning. The positional resolves through the projects steve lists for
// the caller (roots), by id or display name.
func NewInspectProject(clients engine.ClusterClientFactory, roots engine.RootClientFactory) runtime.Command {
	return &projectCmd{clients: clients, roots: roots}
}

func (c *projectCmd) Describe() runtime.Descriptor {
	k, _ := kinds.Lookup("project")
	return runtime.Descriptor{
		Name:    "inspect project",
		Aliases: k.Aliases,
		Usage:   "Inspect a project: namespaces, members, resource quota, and usage",
		Desc: degradedContractDesc +
			"Finding the cluster (by id or name) and the project (by id, name or <cluster id>:<project id>), and reading the project, are required: " +
			"the command fails when any of them fails. " +
			"Sections that can degrade: namespaces (unavailable - a failure to connect to the downstream cluster, " +
			"to read the project's namespaces, or to list pods or deployments; the namespaces field is then null, " +
			"because the counts in its rows are numbers and cannot say \"unknown\"), " +
			"members (each row reports principal, displayName, role, binding " +
			"(the name of the ProjectRoleTemplateBinding), and system; unavailable - a failure to read " +
			"the project's role bindings from the local cluster; a failure reading the downstream cluster " +
			"does not affect it), usage (unavailable - a failure to connect to the downstream cluster, " +
			"to read the project's namespaces, or to list pods, " +
			"or a pod with a value this CLI cannot parse), metrics (unavailable - the CPU and memory " +
			"usage figures are left out; the request and limit totals are still shown). " +
			"If the project has zero namespaces, there is nothing more to read: no workload or usage read is made, " +
			"and namespaces, usage and metrics are not named in data.degraded.",
		CommandType: runtime.ReadOnly,
		Args:        []runtime.ArgSpec{{Name: "name", Type: "string", Required: true}},
		Flags:       []runtime.ArgSpec{engine.ClusterFlag(true, false)},
		Auth:        true,
		Shape:       runtime.ShapeText,
	}
}

// LiveSource hands the surface the command's positional source: project
// ids and unique display names, which the command resolves; the generated
// project verbs take ids only.
func (*projectCmd) LiveSource() completion.Source { return projectscomplete.ProjectPositionalSource() }

func (c *projectCmd) Execute(ctx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	clusterID, err := engine.ResolveDownstreamCluster(ctx, c.clients, in, false)
	if err != nil {
		return runtime.Result{}, err
	}
	mgmtClient, err := c.clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return runtime.Result{}, err
	}
	root, err := c.roots.Root()
	if err != nil {
		return runtime.Result{}, err
	}
	get := steve.RootGetter(root)
	resolved, matchWarning, err := steve.ResolveProjectArgument(ctx, get, mgmtClient, clusterID, in.Args()[0])
	if err != nil {
		return runtime.Result{}, err
	}
	projectID := resolved.ID
	projectKind, _ := kinds.Lookup("project")
	project, err := mgmtClient.Get(ctx, projectKind.GVR, clusterID, projectID)
	if err != nil {
		return runtime.Result{}, err
	}
	displayName, _, _ := unstructured.NestedString(project.Object, "spec", "displayName")

	sec := newSections(ctx, sectionNamespaces, sectionMembers, sectionUsage, sectionMetrics)

	// nsRows stays nil until the namespace section is fully known: the row's
	// workload counts are non-pointer integers, so a failed workload list
	// cannot be reported without fabricating zeroes. null is the whole
	// section's unavailable shape; [] means verified empty.
	var nsRows []projectNamespace
	var usage *resourceTotals

	client, cerr := c.clients.Cluster(ctx, clusterID)
	if cerr != nil {
		// The management-plane document is already readable; only the
		// downstream sections are lost.
		if herr := sec.Unavailable(sectionNamespaces, cerr); herr != nil {
			return runtime.Result{}, herr
		}
		if herr := sec.Blocked(sectionUsage, sectionNamespaces, cerr); herr != nil {
			return runtime.Result{}, herr
		}
	} else {
		var derr error
		nsRows, usage, derr = c.downstreamSections(ctx, client, get, clusterID, projectID, sec)
		if derr != nil {
			return runtime.Result{}, derr
		}
	}

	memberRows, warnings, merr := projectMembers(ctx, mgmtClient, steve.NewUserAttributes(get, mgmtClient), project, sec)
	if merr != nil {
		return runtime.Result{}, merr
	}
	if matchWarning != "" {
		warnings = append([]string{matchWarning}, warnings...)
	}

	quota, _, _ := unstructured.NestedMap(project.Object, "spec", "resourceQuota")

	degraded, degradedWarnings := sec.Finalize()
	result := projectResult{
		ID:            projectID,
		DisplayName:   displayName,
		Cluster:       clusterID,
		Namespaces:    nsRows,
		Members:       memberRows,
		ResourceQuota: quota,
		Usage:         usage,
		Degraded:      degraded,
	}
	text := renderProjectText(result)
	return runtime.Result{
		Kind:       "ProjectInspection",
		Data:       result,
		Text:       text.Marked(),
		StyledText: func(s style.Style) string { return styleProjectText(text.WithoutMark(), s) },
		Warnings:   append(warnings, degradedWarnings...),
	}, nil
}

// downstreamSections collects the namespace rows and the usage summary from
// the downstream cluster. Membership defines both domains, so a membership
// failure degrades them together; a pod-list failure additionally blocks
// usage (it aggregates pods), while a deployment-list failure leaves usage
// intact. A pod with a value this CLI cannot parse leaves usage unavailable
// and keeps the namespace rows, because the pod list was read. A membership
// set proven empty short-circuits both workload lists: the caller established
// the scope, and reads that could not have contributed rows must not turn a
// verified-empty project into an RBAC failure.
func (c *projectCmd) downstreamSections(ctx context.Context, client engine.ClusterClient, get steve.Getter, clusterID, projectID string, sec *sections) ([]projectNamespace, *resourceTotals, error) {
	members, err := steve.ProjectNamespaces(ctx, client, get, clusterID, projectID)
	if err != nil {
		if herr := sec.Unavailable(sectionNamespaces, err); herr != nil {
			return nil, nil, herr
		}
		if herr := sec.Blocked(sectionUsage, sectionNamespaces, err); herr != nil {
			return nil, nil, herr
		}
		return nil, nil, nil
	}
	namespaces := slices.Sorted(maps.Keys(members))
	if len(namespaces) == 0 {
		return []projectNamespace{}, nil, nil
	}

	podKind, _ := kinds.Lookup("pod")
	depKind, _ := kinds.Lookup("deployment")

	// One list across all namespaces per kind, kept to the project's
	// namespaces on the client: one request per kind. When the Kubernetes API
	// refuses that list (403), the kind is listed in each namespace of the
	// project instead. The two kinds are independent reads feeding disjoint
	// outputs. They run concurrently and share one limit on the lists of a
	// single namespace. The degrade DECISIONS stay sequential after the join -
	// recording both failures would hit the accumulator's duplicate-namespaces
	// rule.
	inFlight := make(chan struct{}, namespaceListLimit)
	var (
		pods, deps     []unstructured.Unstructured
		podErr, depErr error
	)
	var wg sync.WaitGroup
	wg.Go(func() { pods, podErr = listInProject(ctx, client, podKind.GVR, namespaces, inFlight) })
	wg.Go(func() { deps, depErr = listInProject(ctx, client, depKind.GVR, namespaces, inFlight) })
	wg.Wait()
	if podErr != nil {
		if herr := sec.Unavailable(sectionNamespaces, podErr); herr != nil {
			return nil, nil, herr
		}
		if herr := sec.Blocked(sectionUsage, sectionPods, podErr); herr != nil {
			return nil, nil, herr
		}
		return nil, nil, nil
	}
	podCounts := map[string]int{}
	allPods := map[string][]unstructured.Unstructured{}
	// Seed before the loop so aggregateUsage produces verified-zero totals when
	// there are namespaces but no matching pods. append-to-nil is safe.
	allPods[projectID] = nil
	for i := range pods {
		ns := pods[i].GetNamespace()
		if !members[ns] {
			continue
		}
		podCounts[ns]++
		allPods[projectID] = append(allPods[projectID], pods[i])
	}

	var nsRows []projectNamespace
	if depErr != nil {
		if herr := sec.Unavailable(sectionNamespaces, depErr); herr != nil {
			return nil, nil, herr
		}
	} else {
		depCounts := map[string]int{}
		for i := range deps {
			ns := deps[i].GetNamespace()
			if members[ns] {
				depCounts[ns]++
			}
		}
		nsRows = make([]projectNamespace, 0, len(members))
		for ns := range members {
			nsRows = append(nsRows, projectNamespace{
				Name:      ns,
				Workloads: projectWorkloads{Pods: podCounts[ns], Deployments: depCounts[ns]},
			})
		}
		sort.Slice(nsRows, func(i, j int) bool { return nsRows[i].Name < nsRows[j].Name })
	}

	rows, err := sumUsage(sec, allPods, func() (map[string]*unstructured.Unstructured, error) {
		return projectPodMetrics(ctx, client, namespaces, inFlight)
	})
	if err != nil {
		// A pod with a value this CLI cannot parse leaves the usage totals
		// unknown: usage is recorded as unavailable, and the namespaces and
		// members stay, because the pod list was read. A canceled caller is
		// still an error.
		if herr := sec.Unavailable(sectionUsage, err); herr != nil {
			return nil, nil, herr
		}
		return nsRows, nil, nil
	}
	var usage *resourceTotals
	if totals, ok := rows[projectID]; ok {
		usage = &totals
	}
	return nsRows, usage, nil
}

// namespaceListLimit is the most lists of one namespace inspect project sends
// at a time, for all kinds together, after the Kubernetes API refuses a list
// across all namespaces.
const namespaceListLimit = 5

// listInProject lists gvr across all namespaces; the caller keeps the items of
// the project's namespaces. When the Kubernetes API refuses that list (a 403
// whose body is a Kubernetes Status), listInProject lists gvr in each of
// namespaces instead. Each of those requests first waits for room in inFlight
// and leaves it when it ends; at most cap(inFlight) of them run at a time. The
// items are joined in the order of namespaces. Any other error of the list
// across all namespaces, including a 403 with any other body, is returned as
// it is, and no namespace is listed. When the list of a namespace fails for any
// reason, the error of the first such namespace in the order of namespaces is
// returned.
func listInProject(ctx context.Context, client engine.ClusterClient, gvr schema.GroupVersionResource, namespaces []string, inFlight chan struct{}) ([]unstructured.Unstructured, error) {
	list, err := client.List(ctx, gvr, "", "")
	if err == nil {
		return list.Items, nil
	}
	if !refusedByKubernetes(err) {
		return nil, err
	}
	lists := make([]*unstructured.UnstructuredList, len(namespaces))
	errs := make([]error, len(namespaces))
	var wg sync.WaitGroup
	for i, ns := range namespaces {
		wg.Go(func() {
			select {
			case inFlight <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-inFlight }()
			lists[i], errs[i] = client.List(ctx, gvr, ns, "")
		})
	}
	wg.Wait()
	var items []unstructured.Unstructured
	for i := range namespaces {
		if errs[i] != nil {
			return nil, errs[i]
		}
		items = append(items, lists[i].Items...)
	}
	return items, nil
}

// refusedByKubernetes reports whether err is the Kubernetes API's own refusal
// of a request: a 403 whose body is a Kubernetes Status. The Status reason is
// not checked; the code 403 is enough. A 403 from Rancher or a proxy, whose
// body is not a Kubernetes Status, is not one.
func refusedByKubernetes(err error) bool {
	code, ok := clierr.HTTPStatus(err)
	return ok && code == http.StatusForbidden && !clierr.NotAKubernetesStatus(err)
}

// projectPodMetrics reads the pod metrics of the project's namespaces. A
// project with one namespace lists them in that namespace only, as
// fetchPodMetrics does, and sends no list across all namespaces. A project with
// more namespaces uses listInProject, which lists each namespace after the
// Kubernetes API refuses the list across all namespaces.
func projectPodMetrics(ctx context.Context, client engine.ClusterClient, namespaces []string, inFlight chan struct{}) (map[string]*unstructured.Unstructured, error) {
	if len(namespaces) == 1 {
		return fetchPodMetrics(ctx, client, namespaces)
	}
	items, err := listInProject(ctx, client, podMetricsGVR, namespaces, inFlight)
	if err != nil {
		return nil, err
	}
	return podMetricsByKey(items), nil
}

// projectMembers lists the project's prtbs from status.backingNamespace
// (falling back to the project id namespace when absent), resolves display
// names via rbac.ResolveMembers, and degrades a listing failure (typically
// RBAC) to a warning plus a nil member slice (serializes "members":null -
// the pre-existing non-omitempty contract; [] means verified empty).
func projectMembers(ctx context.Context, mgmtClient engine.ClusterClient, attrs *steve.UserAttributes, project *unstructured.Unstructured, sec *sections) ([]rbac.MemberRow, []string, error) {
	backingNS, found, _ := unstructured.NestedString(project.Object, "status", "backingNamespace")
	if !found || backingNS == "" {
		backingNS = project.GetName()
	}
	prtbKind, _ := kinds.Lookup("projectroletemplatebinding")
	list, err := mgmtClient.List(ctx, prtbKind.GVR, backingNS, "")
	if err != nil {
		// nil (not empty) on unavailability: serializes "members":null - the
		// pre-existing non-omitempty contract; [] means verified empty.
		if herr := sec.Unavailable(sectionMembers, err); herr != nil {
			return nil, nil, herr
		}
		return nil, nil, nil
	}
	rows, warnings, err := rbac.ResolveMembers(ctx, mgmtClient, attrs, list.Items)
	if err != nil {
		return nil, nil, err
	}
	return rows, warnings, nil
}

type projectWorkloads struct {
	Pods        int `json:"pods"`
	Deployments int `json:"deployments"`
}

type projectNamespace struct {
	Name      string           `json:"name"`
	Workloads projectWorkloads `json:"workloads"`
}

// projectResult is `inspect project`'s payload; the default rendering is the
// sectioned text card produced by renderProjectText.
type projectResult struct {
	ID            string             `json:"id"`
	DisplayName   string             `json:"displayName"`
	Cluster       string             `json:"cluster"`
	Namespaces    []projectNamespace `json:"namespaces"`
	Members       []rbac.MemberRow   `json:"members"`
	ResourceQuota map[string]any     `json:"resourceQuota"`
	Usage         *resourceTotals    `json:"usage"`
	// Degraded names the sections this run could not read in full. Absent
	// when every collector succeeded.
	Degraded []sectionOutcome `json:"degraded,omitempty"`
}

// renderProjectText is the default rendering: the same multi-section card
// pattern as renderClusterText. Omitted sections render a concise
// availability marker; detailed causes live in Result.Warnings (stderr).
func renderProjectText(r projectResult) clierr.Filtered {
	var b clierr.Builder
	b.Printf("PROJECT\n  id: %s\n  displayName: %s\n  cluster: %s\n", r.ID, output.FilterValue(r.DisplayName), r.Cluster)

	b.WriteString("\nNAMESPACES\n")
	switch {
	case r.Namespaces == nil:
		b.WriteString("  namespaces: unavailable\n")
	case len(r.Namespaces) == 0:
		b.WriteString("  none\n")
	default:
		for _, ns := range r.Namespaces {
			b.Printf("  %s (pods: %d, deployments: %d)\n", ns.Name, ns.Workloads.Pods, ns.Workloads.Deployments)
		}
	}

	b.WriteString("\nMEMBERS\n")
	switch {
	case r.Members == nil:
		b.WriteString("  members: unavailable\n")
	case len(r.Members) == 0:
		b.WriteString("  none\n")
	default:
		for _, m := range r.Members {
			suffix := ""
			if m.System {
				suffix = " [system]"
			}
			if m.DisplayName != "" {
				b.Printf("  %s (%s)  %s%s\n", output.FilterValue(m.DisplayName), output.FilterValue(m.Principal), output.FilterValue(m.Role), suffix)
			} else {
				b.Printf("  %s  %s%s\n", output.FilterValue(m.Principal), output.FilterValue(m.Role), suffix)
			}
		}
	}

	b.WriteString("\nRESOURCE QUOTA\n")
	if len(r.ResourceQuota) == 0 {
		b.WriteString("  none\n")
	} else {
		writeSortedMap(&b, r.ResourceQuota, 1)
	}

	b.WriteString("\nUSAGE\n")
	switch {
	case r.Usage != nil:
		cpu := clierr.Sprintf("  cpu: request=%s limit=%s", output.FilterValue(cpuCell(r.Usage.CPURequest)), output.FilterValue(cpuCell(r.Usage.CPULimit)))
		if r.Usage.CPUUsage != "" {
			cpu = cpu.AppendString(" usage=").Append(output.FilterValue(cpuCell(r.Usage.CPUUsage)))
		}
		b.Write(cpu.AppendString("\n"))
		mem := clierr.Sprintf("  memory: request=%s limit=%s", output.FilterValue(memoryCell(r.Usage.MemoryRequest)), output.FilterValue(memoryCell(r.Usage.MemoryLimit)))
		if r.Usage.MemoryUsage != "" {
			mem = mem.AppendString(" usage=").Append(output.FilterValue(memoryCell(r.Usage.MemoryUsage)))
		}
		b.Write(mem.AppendString("\n"))
	case r.Namespaces != nil && len(r.Namespaces) == 0:
		// A project with zero namespaces has nothing to measure - a
		// verified-empty state, not an unavailable one. Namespaces null is a
		// failed read, which says nothing about usage.
		b.WriteString("  none (no namespaces)\n")
	default:
		b.WriteString("  usage: unavailable\n")
	}
	return b.Filtered()
}

// projectSectionHeaders is the fixed, always-present section header set
// renderProjectText emits - every one of them, every call, regardless of
// which sub-objects came back unavailable.
var projectSectionHeaders = map[string]bool{
	"PROJECT": true, "NAMESPACES": true, "MEMBERS": true, "RESOURCE QUOTA": true, "USAGE": true,
}

// styleProjectText applies inspect project's bold spans to text, the plain
// rendering renderProjectText already produced: every section header, bold,
// whole line. Nothing inside a section is styled.
func styleProjectText(text string, s style.Style) string {
	return runtime.BoldExactLines(text, projectSectionHeaders, s)
}

// writeSortedMap renders a nested map with recursively sorted keys -
// canonical order, never Go map iteration order.
func writeSortedMap(b *clierr.Builder, m map[string]any, depth int) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	indent := strings.Repeat("  ", depth)
	for _, k := range keys {
		if child, ok := m[k].(map[string]any); ok {
			b.Printf("%s%s:\n", indent, output.FilterValue(k))
			writeSortedMap(b, child, depth+1)
			continue
		}
		b.Printf("%s%s: %s\n", indent, output.FilterValue(k), output.FilterValue(fmt.Sprint(m[k])))
	}
}
