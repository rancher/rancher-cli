package complete

import (
	"context"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/runtime/completion"
)

// SteveClusterSource is the shared --cluster source, the positional source
// of `inspect cluster` and the name source of every generated verb on the
// management cluster kind: the clusters the caller can read, as the
// commands resolve the value against them, every id plus each display name
// that is unique and is not itself an id; each id is described by its
// display name. It needs a management token and one walk of the steve
// clusters collection; a typed cluster on the line never concerns it.
// Every other site is declined.
func SteveClusterSource() completion.Source {
	return completion.Source{Claim: claimSteveCluster, Complete: completeReadableClusters}
}

func claimSteveCluster(req completion.Request) (completion.Requirements, bool) {
	if req.Flag != "cluster" && (req.Flag != "" || req.Index != 0) {
		return completion.Requirements{}, false
	}
	return steveClusterRequirements(), true
}

func steveClusterRequirements() completion.Requirements {
	return completion.Requirements{
		Cluster:    completion.ClusterNone,
		Credential: completion.CredentialManagement,
		Allowance:  completion.AllowanceSteveClusterPages,
	}
}

func completeReadableClusters(ctx context.Context, conn *completion.Connection, _ completion.Request) completion.Result {
	list, err := conn.Clusters(ctx)
	if err != nil {
		return completion.Result{}
	}
	names, displayNames := completion.IDsWithDisplayNames(clusterItems(list))
	return completion.Result{Names: names, Descriptions: displayNames, Spellings: clusterSpellings(list, names, displayNames)}
}

// clusterSpellings gives, for each cluster whose display name is offered as a
// value of its own, the display name and the id as the other whole value that
// names it. A command line that has one leaves out the other, whatever the
// length of the description that shows the display name beside the id. A
// display name that is also the id of a cluster is not offered as a value of
// its own, because it names that cluster; it is not a spelling.
func clusterSpellings(list []completion.ClusterItem, names []string, displayNames map[string]string) map[string][]string {
	offered := map[string]bool{}
	for _, n := range names {
		offered[n] = true
	}
	ids := map[string]bool{}
	for _, c := range list {
		ids[c.ID] = true
	}
	spellings := map[string][]string{}
	for id, display := range displayNames {
		if display != id && offered[display] && !ids[display] {
			spellings[id] = []string{display}
			spellings[display] = []string{id}
		}
	}
	return spellings
}

func clusterItems(list []completion.ClusterItem) []map[string]any {
	items := make([]map[string]any, 0, len(list))
	for _, c := range list {
		items = append(items, map[string]any{
			"metadata": map[string]any{"name": c.ID},
			"spec":     map[string]any{"displayName": c.DisplayName},
		})
	}
	return items
}

// localClusterRow is the steve id of the management cluster, the row the
// caller's cluster set always carries.
const localClusterRow = "local"

// ProjectsClusterSource is `access projects`' own --cluster source: the
// clusters the caller can read, as the command resolves the flag against
// them, plus the management cluster's row the command always carries.
// Every other site of the command is declined.
func ProjectsClusterSource() completion.Source {
	return completion.Source{Claim: claimProjectsCluster, Complete: completeSteveClusters}
}

func claimProjectsCluster(req completion.Request) (completion.Requirements, bool) {
	if req.Flag != "cluster" {
		return completion.Requirements{}, false
	}
	return steveClusterRequirements(), true
}

// completeSteveClusters reads the clusters through the connection's
// lister, in one walk: any disagreement in the collection answers nothing,
// since a collection that moves under a TAB is not worth a second walk.
// The management cluster is a row whether or not the collection listed it.
// Rows are ordered by id and projected to ids plus unique display names.
func completeSteveClusters(ctx context.Context, conn *completion.Connection, _ completion.Request) completion.Result {
	list, err := conn.Clusters(ctx)
	if err != nil {
		return completion.Result{}
	}
	if !slices.ContainsFunc(list, func(c completion.ClusterItem) bool { return c.ID == localClusterRow }) {
		list = append(list, completion.ClusterItem{ID: localClusterRow, DisplayName: localClusterRow})
	}
	slices.SortFunc(list, func(a, b completion.ClusterItem) int { return strings.Compare(a.ID, b.ID) })
	names, displayNames := completion.IDsWithDisplayNames(clusterItems(list))
	return completion.Result{Names: names, Descriptions: displayNames}
}
