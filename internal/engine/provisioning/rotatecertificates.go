// rotatecertificates.go implements `cluster rotate-certificates <cluster>`: a
// certificate rotation of a provisioned RKE2 or K3s cluster, requested the way
// the Rancher UI requests it, after the UI's check of the services, with a
// server-side dry-run preview and a wait until Rancher reports the rotation
// done.
package provisioning

import (
	"context"
	"fmt"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning/clusterops"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
)

// rotateServiceFlag is the flag that names the services of a certificate
// rotation.
const rotateServiceFlag = "service"

// certificateRotationOperation is the certificate rotation as Rancher runs it:
// requested by spec.rkeConfig.rotateCertificates and copied into
// status.certificateRotationGeneration of the RKEControlPlane, which has no
// phase.
var certificateRotationOperation = day2Operation{
	kind:            clusterops.OperationCertificateRotation,
	field:           "rotateCertificates",
	generationField: "certificateRotationGeneration",
	requested:       "certificate rotation requested",
	done:            "certificates rotated",
}

type rotateCertificatesCmd struct {
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
}

// NewRotateCertificates builds `cluster rotate-certificates <cluster>`
// (mutating): rotates the certificates of a provisioned RKE2 or K3s cluster,
// of every service or of the services given, and waits until Rancher reports
// the rotation done.
func NewRotateCertificates(clients engine.ClusterClientFactory, roots engine.RootClientFactory) runtime.Command {
	return &rotateCertificatesCmd{clients: clients, roots: roots}
}

func (rotateCertificatesCmd) Describe() runtime.Descriptor {
	flags := []runtime.ArgSpec{
		{Name: rotateServiceFlag, Type: "stringSlice", Enum: clusterops.ProvisionedServiceValues(),
			Desc: "service whose certificates to rotate; repeat for several (default: every service)"},
		clusterNamespaceFlag(),
	}
	flags = append(flags, clusterWaitFlags()...)
	return runtime.Descriptor{
		Name:  "cluster rotate-certificates",
		Usage: "Rotate the certificates of an RKE2 or K3s cluster",
		Desc: "Rotates the certificates of a provisioned cluster by writing the next generation of " +
			"spec.rkeConfig.rotateCertificates on its provisioning cluster, as the Rancher UI does, then waits until Rancher " +
			"reports the rotation done. Without --service every service is rotated; each --service names one service of the " +
			"cluster's distribution and is written to spec.rkeConfig.rotateCertificates.services. Rancher rotates one node " +
			"at a time, etcd nodes first, then control plane nodes, then workers: on etcd and control plane nodes it stops " +
			"RKE2 or K3s, runs rke2 certificate rotate or k3s certificate rotate, and starts RKE2 or K3s again, and on worker nodes it restarts the agent. " +
			"A rotation cannot be undone. The command refuses a service the cluster's distribution does not have. It also refuses while " +
			"another operation is in progress on the cluster, because Rancher runs one operation at a time, and while the " +
			"cluster is not ready. Running the command again with the same services while its own rotation is in progress " +
			"changes nothing and waits for that rotation. --wait=false returns once the server accepts the request. Imported " +
			"clusters, hosted clusters and the local cluster are refused.",
		CommandType: runtime.Mutating,
		Args:        []runtime.ArgSpec{{Name: "cluster", Type: "string", Required: true, Desc: "provisioning cluster `name`"}},
		Flags:       flags,
		Examples: []string{
			"rancher cluster rotate-certificates my-cluster --dry-run",
			"rancher cluster rotate-certificates my-cluster --service api-server --service kubelet --dry-run",
			"rancher cluster rotate-certificates my-cluster --apply --yes",
		},
		Destructive: "true",
		Auth:        true,
		Shape:       runtime.ShapeText,
	}
}

var _ runtime.MutatingCommand = (*rotateCertificatesCmd)(nil)

// LiveEnumFlags names the flags whose values the command's live source returns
// in place of the flag's static enum: the services offered depend on the
// cluster's distribution.
func (rotateCertificatesCmd) LiveEnumFlags() []string { return []string{rotateServiceFlag} }

func (c *rotateCertificatesCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	services := in.Strings(rotateServiceFlag)
	if twice, ok := firstRepeated(services); ok {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s %s is given more than once; remove all but one", rotateServiceFlag, twice))
	}
	wait, err := readClusterWait(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	target, err := readDay2Target(ctx, c.clients, c.roots, in, certificateRotationOperation, day2Match{certificates: true, services: services})
	if err != nil {
		return safety.Effect{}, nil, err
	}
	p := &day2Plan{op: certificateRotationOperation, target: target, wait: wait, services: services}

	if target.waiting {
		running, _ := runningServices(target.running)
		p.data = map[string]any{"services": servicesData(running)}
		warning := p.waitingRunWarning() + "; the rotation in progress is of " + servicesText(running)
		return p.buildEffect(ctx, []string{warning}, nil)
	}

	distro := clusterops.ProvisionedDistribution(target.prov.Object)
	if unknown, found := clusterops.FirstUnknownProvisionedService(distro, services); found {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, fmt.Sprintf("cluster %s runs %s; it has no service %s; its services are: %s",
			target.name, clusterops.DistroName(distro), unknown, strings.Join(clusterops.ProvisionedCertificateServices(distro), ", ")))
	}
	p.data = map[string]any{"services": servicesData(services)}
	return p.buildEffect(ctx, []string{rotateCertificatesWarning(distro, services)}, map[string]any{"services": servicesData(services)})
}

// firstRepeated returns the first value that appears a second time.
func firstRepeated(values []string) (string, bool) {
	seen := map[string]bool{}
	for _, v := range values {
		if seen[v] {
			return v, true
		}
		seen[v] = true
	}
	return "", false
}

// servicesData is the list of services as the request and the result write it:
// a list that is empty, never null, for every service.
func servicesData(services []string) []any {
	list := make([]any, 0, len(services))
	for _, s := range services {
		list = append(list, s)
	}
	return list
}

// servicesText names the services of a rotation for a warning.
func servicesText(services []string) string {
	if len(services) == 0 {
		return "every service"
	}
	return "services " + strings.Join(services, ", ")
}

// rotateCertificatesRecovery is the command that previews the request again:
// the same command with --dry-run, in the same namespace, with the services as
// typed.
func rotateCertificatesRecovery(name, ns string, services []string) clierr.Command {
	cmd := clierr.NewCommand("cluster rotate-certificates").Arg(name)
	for _, s := range services {
		cmd = cmd.FlagValue("--"+rotateServiceFlag, s)
	}
	if ns != clusterNamespace {
		cmd = cmd.FlagValue("--namespace", ns)
	}
	return cmd.Flag("--dry-run")
}

// rotateCertificatesWarning says what Rancher does for the request, in the
// order it does it.
func rotateCertificatesWarning(distro string, services []string) string {
	return fmt.Sprintf("Rancher rotates the certificates of %s one node at a time (etcd nodes, then control plane nodes, then workers): "+
		"on etcd and control plane nodes it stops RKE2 or K3s, runs `%s certificate rotate`, and starts it again; "+
		"on worker nodes it restarts the agent; Rancher pauses changes to the cluster's machines until the last node is done; "+
		"a rotation cannot be undone", servicesText(services), distro)
}
