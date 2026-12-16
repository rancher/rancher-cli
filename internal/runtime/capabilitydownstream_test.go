package runtime

import (
	"bytes"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func downstreamDesc(name string) Descriptor {
	return Descriptor{Name: name, CommandType: ReadOnly,
		Capability: CapabilityRequirement{Tier: CapabilityDiscovery, Group: "k3k.io", Version: "v1beta1", Feature: "clusters",
			Downstream: true, Unsupported: "k3k controller", Remedy: "install k3k on that cluster, e.g. rancher app install k3k --cluster <cluster> --dry-run"}}
}

// TestRunReadsADownstreamCapabilityOnTheTypedCluster asserts Run gives the
// checker the --cluster value as typed for a Downstream requirement, and
// nothing for a requirement read on the local cluster.
func TestRunReadsADownstreamCapabilityOnTheTypedCluster(t *testing.T) {
	t.Parallel()
	checker := &stubChecker{dec: CapabilityDecision{Outcome: CapabilityProceed}}
	var out bytes.Buffer
	in := mapInput{s: map[string]string{FlagCluster: "prod"}, is: map[string]bool{FlagCluster: true}}
	_, ce := Run(t.Context(), fakeRead{d: downstreamDesc("get k3k-cluster"), res: Result{Kind: "Cluster"}}, in,
		IO{Out: &out, Err: &out, Format: "json", Capability: checker}, safety.Binding{})
	require.Nil(t, ce)
	assert.Equal(t, 1, checker.calls)
	assert.Equal(t, "prod", checker.got.Cluster)

	local := &stubChecker{dec: CapabilityDecision{Outcome: CapabilityProceed}}
	d := downstreamDesc("get widget")
	d.Capability.Downstream, d.Capability.Remedy = false, ""
	_, ce = Run(t.Context(), fakeRead{d: d, res: Result{Kind: "Widget"}}, in,
		IO{Out: &out, Err: &out, Format: "json", Capability: local}, safety.Binding{})
	require.Nil(t, ce)
	assert.Empty(t, local.got.Cluster, "a requirement read on the local cluster gets no cluster")
}

// TestRunDownstreamCapabilityUnsupportedSaysWhatToInstall asserts the refusal
// of a cluster that does not serve the group: CAPABILITY_UNSUPPORTED with the
// cluster id that the checker read, the group and the requirement's remedy with
// that id in place of <cluster>, and the details of every
// CAPABILITY_UNSUPPORTED.
func TestRunDownstreamCapabilityUnsupportedSaysWhatToInstall(t *testing.T) {
	t.Parallel()
	cmd := refusingExecuteRead{d: downstreamDesc("get k3k-cluster"), t: t}
	checker := &stubChecker{dec: CapabilityDecision{Outcome: CapabilityUnsupported, Server: "https://rancher.example", Cluster: "c-abc"}}
	var out, errBuf bytes.Buffer
	in := mapInput{s: map[string]string{FlagCluster: "prod"}, is: map[string]bool{FlagCluster: true}}
	_, ce := Run(t.Context(), cmd, in, IO{Out: &out, Err: &errBuf, Format: "json", Capability: checker}, safety.Binding{})
	require.NotNil(t, ce)
	assert.Equal(t, clierr.CodeCapabilityUnsupported, ce.Code)
	assert.Equal(t, "cluster c-abc has no k3k controller (the k3k.io API is not served); install k3k on that cluster, e.g. rancher app install k3k --cluster c-abc --dry-run", ce.Message)
	details, ok := ce.Details.(clierr.CapabilityUnsupportedDetails)
	require.True(t, ok)
	assert.Equal(t, "clusters", details.Feature)
	assert.Equal(t, "https://rancher.example", details.Server)
}
