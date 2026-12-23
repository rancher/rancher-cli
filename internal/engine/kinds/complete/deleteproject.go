package complete

import (
	"context"
	"errors"
	"strings"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	// deleteProjectCommand and deleteNamespaceFlag are the command and the
	// flag whose value DeleteProjectNamespaceSource completes.
	deleteProjectCommand = "delete project"
	deleteNamespaceFlag  = "delete-namespace"

	// projectIDKey is the label that narrows the namespace list to one
	// project and the annotation, <cluster>:<project>, that makes a namespace
	// a member of the project.
	projectIDKey = "field.cattle.io/projectId"
)

// DeleteProjectNamespaceSource is the source of the --delete-namespace value
// of delete project: the namespaces of the project that the command deletes
// or waits for, except the names already given on the line. The project is
// the first positional, an id or <cluster>:<project> of the typed cluster; a
// project of another cluster and a value that is not a label value offer
// nothing. It reads the namespace list with the project's label selector and,
// after a 403, one page of the Steve namespace list, and keeps the namespaces
// whose annotation is the id of the project. When Steve lists a namespace of
// the project with a few fields only, and that namespace is neither being
// deleted nor one that Kubernetes or Rancher never deletes, the command
// refuses every list and the source offers nothing. After a 403 the source
// reads the first Steve page only, while the command reads up to
// steve.MaxPages, so a namespace on a later page that the caller cannot read in
// full does not stop the offer.
func DeleteProjectNamespaceSource() completion.Source {
	return completion.Source{Claim: claimDeleteProjectNamespace, Complete: completeDeleteProjectNamespace}
}

func claimDeleteProjectNamespace(req completion.Request) (completion.Requirements, bool) {
	if req.Command != deleteProjectCommand || req.Flag != deleteNamespaceFlag || len(req.Positionals) == 0 {
		return completion.Requirements{}, false
	}
	return completion.Requirements{Cluster: completion.ClusterResolved, Credential: completion.CredentialAny, Allowance: completion.AllowanceTwo}, true
}

func completeDeleteProjectNamespace(ctx context.Context, conn *completion.Connection, req completion.Request) completion.Result {
	if len(req.Positionals) == 0 || req.ClusterID == "" {
		return completion.Result{}
	}
	project, ok := lineProject(req.Positionals[0], req.ClusterID)
	if !ok {
		return completion.Result{}
	}
	items, viaSteve, ok := readProjectNamespaces(ctx, conn, req.ClusterID, project)
	if !ok {
		return completion.Result{}
	}
	given := givenNamespaces(req.Tail)
	var names []string
	for _, item := range items {
		name := completion.ItemName(item)
		switch {
		case name == "" || !projectMember(item, req.ClusterID, project):
		case namespaceBeingDeleted(item):
			names = append(names, name)
		case kinds.NeverDeletedReason(name, req.ClusterID) != "":
		case viaSteve && !listedInFull(item):
			return completion.Result{}
		default:
			names = append(names, name)
		}
	}
	var out []string
	for _, n := range names {
		if !given[n] {
			out = append(out, n)
		}
	}
	return completion.Result{Names: out}
}

// lineProject is the project id of the positional typed on the line: the
// value itself, or the part after the colon of <cluster>:<project> when the
// cluster part is clusterID. ok is false for another cluster and for an id
// that is not a valid label value, which the command refuses.
func lineProject(typed, clusterID string) (string, bool) {
	id := typed
	if cluster, project, found := strings.Cut(typed, ":"); found {
		if cluster != clusterID {
			return "", false
		}
		id = project
	}
	if id == "" || len(validation.IsValidLabelValue(id)) > 0 {
		return "", false
	}
	return id, true
}

// readProjectNamespaces reads the namespaces of the cluster that carry the
// project's label, or, after a 403, one page of the Steve namespace list;
// viaSteve is true for the Steve answer. Any other response, and a refusal
// from Steve, gives ok false.
func readProjectNamespaces(ctx context.Context, conn *completion.Connection, clusterID, project string) (items []map[string]any, viaSteve, ok bool) {
	k, known := kinds.ByKey("namespace")
	if !known {
		return nil, false, false
	}
	p, err := completion.ClusterPath(clusterID, k.GVR.Group, k.GVR.Version, k.GVR.Resource)
	if err != nil {
		return nil, false, false
	}
	var list completion.ItemList
	err = conn.GetJSON(ctx, p.WithQuery("labelSelector", projectIDKey+"="+project), "", &list)
	if err == nil {
		return list.Items, false, true
	}
	if status, isStatus := errors.AsType[*completion.StatusError](err); !isStatus || !status.Forbidden() {
		return nil, false, false
	}
	steve, err := completion.SteveClusterCollectionPath(clusterID, k.SteveType())
	if err != nil {
		return nil, false, false
	}
	page, ok := steveItems(ctx, conn, steve)
	return page.Items, true, ok
}

// projectMember reports whether the annotation of the namespace item is the id
// of the project on the cluster: the label only narrows the list.
func projectMember(item map[string]any, clusterID, project string) bool {
	meta, _ := item["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	value, _ := annotations[projectIDKey].(string)
	return value == clusterID+":"+project
}

// namespaceBeingDeleted reports whether the namespace item has a deletion
// timestamp or the phase Terminating.
func namespaceBeingDeleted(item map[string]any) bool {
	meta, _ := item["metadata"].(map[string]any)
	if ts, _ := meta["deletionTimestamp"].(string); ts != "" {
		return true
	}
	status, _ := item["status"].(map[string]any)
	phase, _ := status["phase"].(string)
	return phase == "Terminating"
}

// givenNamespaces is every --delete-namespace value already on the line, in
// each spelling the parser accepts: --delete-namespace v,
// --delete-namespace=v, -delete-namespace v and -delete-namespace=v.
func givenNamespaces(tail []string) map[string]bool {
	given := map[string]bool{}
	for i, word := range tail {
		for _, spelling := range []string{"--" + deleteNamespaceFlag, "-" + deleteNamespaceFlag} {
			if v, found := strings.CutPrefix(word, spelling+"="); found {
				given[v] = true
			} else if word == spelling && i+1 < len(tail) {
				given[tail[i+1]] = true
			}
		}
	}
	return given
}
