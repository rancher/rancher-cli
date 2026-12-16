// Package complete is the live completion of create k3k-cluster: the values
// the host cluster and the Rancher server offer for its flags.
package complete

import (
	"context"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/runtime/completion"
)

// The flags this source completes.
const (
	flagStorageClassName = "storage-class-name"
	flagIngressClassName = "ingress-class-name"
	flagVersion          = "k8s-version"
)

// CreateK3kClusterSource is the source of create k3k-cluster. It completes
// --storage-class-name with the StorageClasses of the typed cluster and
// --ingress-class-name with its IngressClasses, each with one request
// through the cluster's proxy, and --k8s-version with the K3s releases of
// the Rancher server in the image tag form (- in place of +), in the reverse
// of the server's order, as the Rancher UI lists them; the surface sorts what
// it offers. Every other site is declined: --cluster and --namespace
// complete through the shared sources, and --node-selector completes
// nothing, because a key=value label is outside the characters the surface
// offers. --storage-class-name after --persistence-type ephemeral and
// --ingress-class-name without --expose ingress are declined too: the
// command refuses them.
func CreateK3kClusterSource() completion.Source {
	return completion.Source{Claim: claimCreateK3kCluster, Complete: completeCreateK3kCluster}
}

func claimCreateK3kCluster(req completion.Request) (completion.Requirements, bool) {
	switch {
	case req.Flag == flagStorageClassName && completion.TailFlag(req.Tail, "persistence-type") == "ephemeral",
		req.Flag == flagIngressClassName && completion.TailFlag(req.Tail, "expose") != "ingress":
		return completion.Requirements{}, false
	}
	switch req.Flag {
	case flagStorageClassName, flagIngressClassName:
		return completion.Requirements{Cluster: completion.ClusterResolved, Credential: completion.CredentialAny, Allowance: completion.AllowanceOne}, true
	case flagVersion:
		return completion.ManagementListing(), true
	}
	return completion.Requirements{}, false
}

func completeCreateK3kCluster(ctx context.Context, conn *completion.Connection, req completion.Request) completion.Result {
	switch req.Flag {
	case flagStorageClassName:
		return clusterNames(ctx, conn, req.ClusterID, "storage.k8s.io", "storageclasses")
	case flagIngressClassName:
		return clusterNames(ctx, conn, req.ClusterID, "networking.k8s.io", "ingressclasses")
	case flagVersion:
		return k3sVersions(ctx, conn)
	}
	return completion.Result{}
}

// clusterNames lists one cluster-scoped collection of the cluster and returns
// the names of its objects.
func clusterNames(ctx context.Context, conn *completion.Connection, clusterID, group, resource string) completion.Result {
	p, err := completion.ClusterPath(clusterID, group, "v1", resource)
	if err != nil {
		return completion.Result{}
	}
	var list completion.ItemList
	if err := conn.GetJSON(ctx, p, "", &list); err != nil {
		return completion.Result{}
	}
	return completion.Result{Names: list.Names()}
}

// k3sVersions reads the K3s release list of the Rancher server and returns
// each version with - in place of +, the form of a K3s image tag.
func k3sVersions(ctx context.Context, conn *completion.Connection) completion.Result {
	p, err := completion.ReleaseListPath("k3s")
	if err != nil {
		return completion.Result{}
	}
	var list struct {
		Data []struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	if err := conn.GetJSON(ctx, p, "", &list); err != nil {
		return completion.Result{}
	}
	return completion.Result{Names: imageTags(list.Data)}
}

// imageTags converts release versions to image tags, each once, in the
// reverse of the server's order, as the Rancher UI lists them; the surface
// sorts the candidates it offers.
func imageTags(releases []struct {
	Version string `json:"version"`
}) []string {
	var out []string
	for _, r := range releases {
		if tag := strings.ReplaceAll(r.Version, "+", "-"); tag != "" && !slices.Contains(out, tag) {
			out = append(out, tag)
		}
	}
	slices.Reverse(out)
	return out
}
