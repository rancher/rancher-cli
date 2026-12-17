package complete

import (
	"context"
	"strings"

	"github.com/rancher/rancher-cli/internal/runtime/completion"
)

// The flag and annotations that the sources of the virtual cluster commands
// read.
const (
	flagCluster        = "cluster"
	flagFromK3kCluster = "from-k3k-cluster"
	// annotationProvider and annotationParentCluster are the annotations of
	// the provisioning cluster of a virtual cluster.
	annotationProvider      = "ui.rancher/provider"
	annotationParentCluster = "ui.rancher/parent-cluster"
	providerK3k             = "k3k"
	localCluster            = "local"
)

// CreateVirtualClusterSource is the source of create virtual-cluster. It
// completes the field flags as CreateK3kClusterSource does; --cluster with
// the ids of the clusters that can host a virtual cluster, from one list of
// the provisioning clusters in fleet-default: every cluster but local and
// the virtual clusters (a provisioning cluster with the annotation
// ui.rancher/provider k3k or ui.rancher/parent-cluster), each described by
// its provisioning cluster's name; and the name argument, after
// --from-k3k-cluster, with the name part of its value, the only name the
// command takes then; that name comes from the typed words and makes no
// request, and it is offered only with the credential of the other sites of
// this command, because a source that needs no credential needs a completion
// target that the command does not have. --from-k3k-cluster completes
// nothing: a namespace/name value is outside the characters the surface
// offers. Without --from-k3k-cluster the name is a new name, and nothing is
// offered.
func CreateVirtualClusterSource() completion.Source {
	return completion.Source{Claim: claimCreateVirtualCluster, Complete: completeCreateVirtualCluster}
}

func claimCreateVirtualCluster(req completion.Request) (completion.Requirements, bool) {
	switch {
	case req.Flag == flagCluster:
		return completion.ManagementListing(), true
	case req.Flag == "" && req.Index == 0:
		if fromName(req.Tail) == "" {
			return completion.Requirements{}, false
		}
		return completion.ManagementListing(), true
	}
	return claimCreateK3kCluster(req)
}

func completeCreateVirtualCluster(ctx context.Context, conn *completion.Connection, req completion.Request) completion.Result {
	switch {
	case req.Flag == flagCluster:
		return hostClusters(ctx, conn)
	case req.Flag == "" && req.Index == 0:
		return completion.Result{Names: []string{fromName(req.Tail)}}
	}
	return completeCreateK3kCluster(ctx, conn, req)
}

// fromName is the name part of the typed --from-k3k-cluster, "" when it is
// not typed or is not namespace/name.
func fromName(tail []string) string {
	_, name, ok := strings.Cut(completion.TailFlag(tail, flagFromK3kCluster), "/")
	if !ok || strings.Contains(name, "/") {
		return ""
	}
	return name
}

// DeleteVirtualClusterSource is the source of delete virtual-cluster: the
// name argument completes with the names of the provisioning clusters in
// fleet-default whose annotation ui.rancher/provider is k3k, from one list.
func DeleteVirtualClusterSource() completion.Source {
	return completion.Source{Claim: claimDeleteVirtualCluster, Complete: completeDeleteVirtualCluster}
}

func claimDeleteVirtualCluster(req completion.Request) (completion.Requirements, bool) {
	if req.Flag != "" || req.Index != 0 {
		return completion.Requirements{}, false
	}
	return completion.ManagementListing(), true
}

func completeDeleteVirtualCluster(ctx context.Context, conn *completion.Connection, _ completion.Request) completion.Result {
	list, ok := provisioningClusters(ctx, conn)
	if !ok {
		return completion.Result{}
	}
	var names []string
	for _, c := range list.Items {
		if c.Metadata.Annotations[annotationProvider] == providerK3k {
			names = append(names, c.Metadata.Name)
		}
	}
	return completion.Result{Names: names}
}

// provisioningList is the part of the Steve list of provisioning clusters that
// the sources read.
type provisioningList struct {
	Items []struct {
		Metadata struct {
			Name        string            `json:"name"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Status struct {
			ClusterName string `json:"clusterName"`
		} `json:"status"`
	} `json:"data"`
}

// provisioningClusters lists the provisioning clusters in fleet-default
// through the Steve API: the Kubernetes API refuses that list to a caller who
// is a member or owner of a cluster and has no role on the local cluster.
func provisioningClusters(ctx context.Context, conn *completion.Connection) (provisioningList, bool) {
	p, err := completion.SteveNamespacedCollectionPath("provisioning.cattle.io.clusters", "fleet-default")
	if err != nil {
		return provisioningList{}, false
	}
	var list provisioningList
	if err := conn.GetJSON(ctx, p, "", &list); err != nil {
		return provisioningList{}, false
	}
	return list, true
}

// hostClusters is the ids of the clusters that can host a virtual cluster,
// each described by its provisioning cluster's name.
func hostClusters(ctx context.Context, conn *completion.Connection) completion.Result {
	list, ok := provisioningClusters(ctx, conn)
	if !ok {
		return completion.Result{}
	}
	var names []string
	descriptions := map[string]string{}
	for _, c := range list.Items {
		id := c.Status.ClusterName
		ann := c.Metadata.Annotations
		if id == "" || id == localCluster || ann[annotationProvider] == providerK3k || ann[annotationParentCluster] != "" {
			continue
		}
		names = append(names, id)
		if c.Metadata.Name != id {
			descriptions[id] = c.Metadata.Name
		}
	}
	return completion.Result{Names: names, Descriptions: descriptions}
}
