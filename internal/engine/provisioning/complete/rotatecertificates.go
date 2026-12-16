package complete

import (
	"context"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/engine/provisioning/clusterops"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
)

// rotateServiceFlag is the flag of `cluster rotate-certificates` this source
// completes.
const rotateServiceFlag = "service"

// RotateCertificatesSource is `cluster rotate-certificates`'s own source. It
// claims the <cluster> argument, which it completes as cluster
// save-etcd-snapshot does (one page of provisioning clusters that have
// spec.rkeConfig), and --service, which it completes with the services of the
// distribution of the cluster typed first and not yet typed after --service.
// --service reads the provisioning Cluster by name, and offers nothing when
// no cluster is typed, when the cluster has no spec.rkeConfig or when the read
// fails or is refused. Every other site is declined.
func RotateCertificatesSource() completion.Source {
	return completion.Source{Claim: claimRotateCertificates, Complete: completeRotateCertificates}
}

func claimRotateCertificates(req completion.Request) (completion.Requirements, bool) {
	switch {
	case req.Flag == "" && req.Index == 0:
		return completion.ManagementListing(), true
	case req.Flag == rotateServiceFlag:
		return completion.ManagementListing(), true
	}
	return completion.Requirements{}, false
}

func completeRotateCertificates(ctx context.Context, conn *completion.Connection, req completion.Request) completion.Result {
	if req.Flag != rotateServiceFlag {
		return completeSaveEtcdSnapshot(ctx, conn, req)
	}
	ns, ok := namespaceOf(req)
	if !ok {
		return completion.Result{}
	}
	prov, ok := readRestoreCluster(ctx, conn, req, ns)
	if !ok {
		return completion.Result{}
	}
	typed := typedFlagValues(req.Tail, rotateServiceFlag)
	var names []string
	for _, s := range clusterops.ProvisionedCertificateServices(clusterops.ProvisionedDistribution(prov)) {
		if !slices.Contains(typed, s) {
			names = append(names, s)
		}
	}
	return completion.Result{Names: names}
}

// typedFlagValues returns every value of --name on an arg tail, in order: the
// token after each bare --name and the text after each --name=. A last --name
// with no token after it has no value yet.
func typedFlagValues(tail []string, name string) []string {
	long := "--" + name
	var values []string
	for i, a := range tail {
		if v, ok := strings.CutPrefix(a, long+"="); ok {
			values = append(values, v)
			continue
		}
		if a == long && i+1 < len(tail) && !strings.HasPrefix(tail[i+1], "--") {
			values = append(values, tail[i+1])
		}
	}
	return values
}
