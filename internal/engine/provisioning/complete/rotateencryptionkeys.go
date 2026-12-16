package complete

import (
	"context"
	"errors"
	"slices"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/provisioning/clusterops"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
)

// RotateEncryptionKeysSource is `cluster rotate-encryption-keys`'s own source.
// It claims the <cluster> argument and offers the provisioning clusters that
// have spec.rkeConfig and at least one etcd snapshot object of any status,
// the clusters the command accepts: those of the --namespace typed on the
// line, or of the kind's default Fleet workspace. It reads one page of
// provisioning clusters and one page of etcd snapshot objects through Steve (a
// continuation is not followed). When the etcd snapshot page is refused (403)
// it offers every cluster that has spec.rkeConfig, since the command's own
// list is refused for the same caller and it goes on with a warning. Any other
// failure of either page offers nothing, and every other site is declined.
func RotateEncryptionKeysSource() completion.Source {
	return completion.Source{Claim: claimRotateEncryptionKeys, Complete: completeRotateEncryptionKeys}
}

func claimRotateEncryptionKeys(req completion.Request) (completion.Requirements, bool) {
	if req.Flag != "" || req.Index != 0 {
		return completion.Requirements{}, false
	}
	return completion.ManagementTwoListings(), true
}

func completeRotateEncryptionKeys(ctx context.Context, conn *completion.Connection, req completion.Request) completion.Result {
	clusters := completeSaveEtcdSnapshot(ctx, conn, req)
	if len(clusters.Names) == 0 {
		return completion.Result{}
	}
	ns, ok := namespaceOf(req)
	if !ok {
		return completion.Result{}
	}
	k, ok := kinds.ByKey("etcdsnapshot")
	if !ok {
		return completion.Result{}
	}
	p, err := completion.SteveNamespacedCollectionPath(k.SteveType(), ns)
	if err != nil {
		return completion.Result{}
	}
	var list struct {
		Items []map[string]any `json:"data"`
	}
	if err := conn.GetJSON(ctx, p, "", &list); err != nil {
		if status, ok := errors.AsType[*completion.StatusError](err); ok && status.Forbidden() {
			return clusters
		}
		return completion.Result{}
	}
	var names []string
	for _, name := range clusters.Names {
		if slices.ContainsFunc(list.Items, func(item map[string]any) bool { return clusterops.SnapshotOfCluster(item, name) }) {
			names = append(names, name)
		}
	}
	return completion.Result{Names: names}
}
