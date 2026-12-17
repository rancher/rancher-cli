package k3k

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// plan runs Plan of create k3k-cluster against c.
func plan(t *testing.T, c *client, in input) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	return NewCreate(factory{c: c}).(runtime.MutatingCommand).Plan(t.Context(), in)
}

// created is the spec of the one k3k Cluster c was sent to create.
func created(t *testing.T, c *client) map[string]any {
	t.Helper()
	require.Len(t, c.creates, 1)
	spec, _ := c.creates[0].Object["spec"].(map[string]any)
	return spec
}

// TestCreateWritesOnlyTheFieldsOfTheFlagsGiven asserts a create with no field
// flag sends an empty spec, which leaves every field to k3k's defaults (the
// Rancher UI form's storage size and storage class sync included), and that
// --k8s-version is written in the image tag form.
func TestCreateWritesOnlyTheFieldsOfTheFlagsGiven(t *testing.T) {
	t.Parallel()
	c := newClient()
	eff, exec, err := plan(t, c, baseInput())
	require.NoError(t, err)
	assert.Equal(t, 1, c.dryRuns)
	assert.Empty(t, eff.Warnings)
	_, err = exec(t.Context())
	require.NoError(t, err)
	assert.Empty(t, created(t, c))
	assert.Equal(t, "vc", c.creates[0].GetNamespace())

	c = newClient()
	_, exec, err = plan(t, c, baseInput().with(flagVersion, "v1.35.10+k3s1"))
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"version": "v1.35.10-k3s1"}, created(t, c))
}

// TestCreateRefusesANamespaceThatDoesNotExist asserts a missing namespace is
// NOT_FOUND with the create namespace command, before any dry-run.
func TestCreateRefusesANamespaceThatDoesNotExist(t *testing.T) {
	t.Parallel()
	c := newClient()
	delete(c.objects, key("namespaces", "", "vc"))
	_, _, err := plan(t, c, baseInput())
	require.ErrorContains(t, err, `namespace "vc" does not exist on cluster c-host`)
	ce := clierr.From(err)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	assert.Contains(t, ce.Hint, "create namespace 'vc' --cluster 'c-host' --dry-run")
	assert.Zero(t, c.dryRuns)
}

// TestCreateUnderAPolicy asserts the policy rules of the namespace label:
// the policy's mode and fields are written, another --mode and the flags of
// the fields that the policy replaces are refused before any dry-run, and the
// mode copied from the policy decides the flags that the mode takes.
func TestCreateUnderAPolicy(t *testing.T) {
	t.Parallel()
	c := newClient()
	c.underPolicy("team", fullPolicy())
	_, exec, err := plan(t, c, baseInput().with(flagAgents, "2"))
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	spec := created(t, c)
	assert.Equal(t, "virtual", spec["mode"])
	assert.Equal(t, int64(2), spec["agents"])
	assert.Equal(t, map[string]any{"pool": "vc"}, spec["nodeSelector"])

	for _, refused := range []struct {
		in   input
		want string
	}{
		{baseInput().with(flagMode, "shared"), "which allows mode virtual only; remove --mode or give --mode virtual"},
		{baseInput().with(flagNodeSelector, []string{"a=b"}), "remove --node-selector"},
		{baseInput().with(flagSyncIngresses, true), "remove --sync-ingresses"},
		{baseInput().with(flagSyncPriorityClasses, false), "remove --sync-priority-classes"},
		{baseInput().with(flagSyncStorageClasses, true), "remove --sync-storage-classes"},
	} {
		c := newClient()
		c.underPolicy("team", fullPolicy())
		_, _, err := plan(t, c, refused.in)
		require.ErrorContains(t, err, refused.want)
		assert.Equal(t, clierr.CodeValidation, clierr.From(err).Code)
		assert.Zero(t, c.dryRuns)
	}

	c = newClient()
	c.underPolicy("shared-only", policy("shared-only", map[string]any{"allowedMode": "shared"}))
	_, _, err = plan(t, c, baseInput().with(flagAgents, "1"))
	require.ErrorContains(t, err, "--agents needs --mode virtual; the mode is shared (the mode VirtualClusterPolicy shared-only allows)")
}

// TestCreateWarnsWhenItCannotReadThePolicy asserts a namespace or a policy
// that the caller may not read, and a policy that does not exist, give a
// warning and a create that copies nothing; the flags that a policy replaces
// are still refused under the label.
func TestCreateWarnsWhenItCannotReadThePolicy(t *testing.T) {
	t.Parallel()
	c := newClient()
	c.getErrs[key("namespaces", "", "vc")] = forbiddenErr("namespaces", "vc")
	eff, _, err := plan(t, c, baseInput())
	require.NoError(t, err)
	require.Len(t, eff.Warnings, 1)
	assert.Contains(t, eff.Warnings[0], "cannot read namespace vc on cluster c-host (HTTP 403)")

	for reason, tc := range map[string]struct {
		setup func(c *client)
		want  string
	}{
		"403": {
			setup: func(c *client) {
				c.getErrs[key(policyGVR.Resource, "", "team")] = forbiddenErr(policyGVR.Resource, "team")
			},
			want: "cannot read VirtualClusterPolicy team (HTTP 403), the value of the label " + PolicyLabel + " of namespace vc: its mode and defaults are not copied",
		},
		"it does not exist": {
			setup: func(*client) {},
			want:  "VirtualClusterPolicy team, the value of the label " + PolicyLabel + " of namespace vc, does not exist: its mode and defaults are not copied",
		},
	} {
		setup := tc.setup
		c := newClient()
		c.underPolicy("team", nil)
		setup(c)
		eff, exec, err := plan(t, c, baseInput())
		require.NoError(t, err, reason)
		require.Len(t, eff.Warnings, 1, reason)
		assert.Contains(t, eff.Warnings[0], tc.want, reason)
		_, err = exec(t.Context())
		require.NoError(t, err)
		assert.Empty(t, created(t, c), reason)

		c = newClient()
		c.underPolicy("team", nil)
		setup(c)
		_, _, err = plan(t, c, baseInput().with(flagNodeSelector, []string{"a=b"}))
		require.ErrorContains(t, err, "remove --node-selector", reason)
	}
}

// TestCreateRefusesTheFlagsTheModeDoesNotTake asserts the agent flags need
// virtual mode, the Ingress and PriorityClass sync need shared mode, and hcp
// needs an exposure, each refused before any request.
func TestCreateRefusesTheFlagsTheModeDoesNotTake(t *testing.T) {
	t.Parallel()
	b := baseInput()
	for _, c := range []struct {
		in   input
		want string
	}{
		{b.with(flagAgents, "1"), "--agents needs --mode virtual; the mode is shared"},
		{b.with(flagMode, "hcp").with(flagExpose, "node-port").with(flagAgentArg, []string{"x"}), "--agent-arg needs --mode virtual; the mode is hcp"},
		{b.with(flagAgentEnv, []string{"A=1"}), "--agent-env needs --mode virtual"},
		{b.with(flagMode, "virtual").with(flagSyncIngresses, true), "--sync-ingresses needs --mode shared; the mode is virtual"},
		{b.with(flagMode, "virtual").with(flagSyncPriorityClasses, true), "--sync-priority-classes needs --mode shared"},
		{b.with(flagMode, "hcp"), "mode hcp needs an exposure of the API server"},
		{b.with(flagMode, "hcp").with(flagExpose, "none"), "mode hcp needs an exposure of the API server"},
	} {
		cl := newClient()
		_, _, err := plan(t, cl, c.in)
		require.ErrorContains(t, err, c.want)
		assert.Equal(t, clierr.CodeValidation, clierr.From(err).Code)
		assert.Zero(t, cl.dryRuns)
	}
}

// TestCreateRefusesValuesK3kCannotTake asserts the checks of the flag values
// and combinations that need no request.
func TestCreateRefusesValuesK3kCannotTake(t *testing.T) {
	t.Parallel()
	b := baseInput()
	for _, c := range []struct {
		in   input
		want string
	}{
		{b.with(flagServers, "0"), `--servers "0" is not a whole number of at least 1`},
		{b.with(flagAgents, "-1").with(flagMode, "virtual"), `--agents "-1" is not a whole number of at least 0`},
		{b.with(flagServers, "two"), "is not a whole number"},
		{b.with(flagServerPort, "6443"), "--server-port needs --expose load-balancer or --expose node-port"},
		{b.with(flagEtcdPort, "2379").with(flagExpose, "ingress").with(flagTLSSAN, []string{"vc.example.com"}), "--etcd-port needs --expose load-balancer"},
		{b.with(flagExpose, "node-port").with(flagServerPort, "70000"), "is not a port number from 1 to 65535"},
		{b.with(flagIngressClassName, "nginx"), "--ingress-class-name needs --expose ingress"},
		{b.with(flagExpose, "ingress"), "--expose ingress needs the host name of the Ingress in --tls-san"},
		{b.with(flagExpose, "ingress").with(flagTLSSAN, []string{"10.0.0.5"}), "--expose ingress needs the host name"},
		{b.with(flagPersistenceType, "ephemeral").with(flagStorageClassName, "local-path"), "--storage-class-name conflicts with --persistence-type ephemeral"},
		{b.with(flagPersistenceType, "ephemeral").with(flagStorageRequestSize, "5Gi"), "--storage-request-size conflicts with --persistence-type ephemeral"},
		{b.with(flagStorageRequestSize, "five"), "is not a positive Kubernetes quantity"},
		{b.with(flagStorageRequestSize, "0"), "is not a positive Kubernetes quantity"},
		{b.with(flagClusterCIDR, "10.52.0.0"), "--cluster-cidr \"10.52.0.0\" is not a CIDR"},
		{b.with(flagServiceCIDR, "x"), "--service-cidr \"x\" is not a CIDR"},
		{b.with(flagClusterDNS, "10.53.0.0/16"), "is not an IP address"},
		{b.with(flagServerEnv, []string{"A"}), `--server-env "A" is not key=value`},
		{b.with(flagServerEnv, []string{"A=1", "A=2"}), "the variable \"A\" is given twice in --server-env"},
		{b.with(flagNodeSelector, []string{"=x"}), "is not key=value"},
		{b.with(flagNodeSelector, []string{"a=1", "a=2"}), "the label \"a\" is given twice in --node-selector"},
		{b.with(flagTimeout, "5m").with(flagWait, false), "--wait=false conflicts with --timeout"},
		{b.with(flagWait, true).with(flagTimeout, "soon"), "is not a valid duration"},
	} {
		cl := newClient()
		_, _, err := plan(t, cl, c.in)
		require.ErrorContains(t, err, c.want)
		assert.Equal(t, clierr.CodeValidation, clierr.From(err).Code)
		assert.Zero(t, cl.dryRuns)
	}
}

// TestCreateWarnsAboutANodePortThatK3kDoesNotExpose asserts that --server-port
// and --etcd-port with --expose node-port take any port from 1 to 65535, as the
// Rancher UI does, and that a port outside 30000-32767 gives one warning and
// is still written, while a port inside it, at either end, gives none.
func TestCreateWarnsAboutANodePortThatK3kDoesNotExpose(t *testing.T) {
	t.Parallel()
	for _, f := range []struct{ flag, field, what string }{
		{flagServerPort, "serverPort", "the API server"},
		{flagEtcdPort, "etcdPort", "etcd"},
	} {
		for _, port := range []struct {
			text string
			n    int64
			warn bool
		}{{"29999", 29999, true}, {"30000", 30000, false}, {"32767", 32767, false}, {"32768", 32768, true}, {"6443", 6443, true}, {"1", 1, true}, {"65535", 65535, true}} {
			c := newClient()
			eff, exec, err := plan(t, c, baseInput().with(flagExpose, "node-port").with(f.flag, port.text))
			require.NoError(t, err, f.flag+" "+port.text)
			if port.warn {
				require.Len(t, eff.Warnings, 1, f.flag+" "+port.text)
				assert.Equal(t, "--"+f.flag+" "+port.text+" is outside 30000-32767: k3k does not expose "+f.what+" on a node port", eff.Warnings[0])
			} else {
				assert.Empty(t, eff.Warnings, f.flag+" "+port.text)
			}
			_, err = exec(t.Context())
			require.NoError(t, err)
			expose, _ := created(t, c)["expose"].(map[string]any)
			nodePort, _ := expose["nodePort"].(map[string]any)
			assert.Equal(t, port.n, nodePort[f.field], f.flag+" "+port.text)
		}
	}

	c := newClient()
	eff, _, err := plan(t, c, baseInput().with(flagExpose, "node-port").with(flagServerPort, "6443").with(flagEtcdPort, "2379"))
	require.NoError(t, err)
	assert.Len(t, eff.Warnings, 2, "one warning for each flag")

	eff, _, err = plan(t, newClient(), baseInput().with(flagExpose, "load-balancer").with(flagServerPort, "6443"))
	require.NoError(t, err)
	assert.Empty(t, eff.Warnings, "a load balancer port has no range")
}

// TestCreateWarnsWhenNoAppIsInstalled asserts the preview warns when the host
// lists no app in k3k-system, and not when it lists one or the list fails.
func TestCreateWarnsWhenNoAppIsInstalled(t *testing.T) {
	t.Parallel()
	c := newClient()
	c.apps = nil
	eff, _, err := plan(t, c, baseInput())
	require.NoError(t, err)
	require.Len(t, eff.Warnings, 1)
	assert.Contains(t, eff.Warnings[0], "cluster c-host serves the k3k.io API, but no app is installed in the namespace k3k-system")

	c = newClient()
	c.appsErr = forbiddenErr("apps", "")
	eff, _, err = plan(t, c, baseInput())
	require.NoError(t, err)
	assert.Empty(t, eff.Warnings)
}

// TestCreateReadsTheK3kVersionOfTheRancherApp asserts the version gate of
// --server-port reads the appVersion of the app that the Rancher UI installs and
// allows the flag when that app is absent.
func TestCreateReadsTheK3kVersionOfTheRancherApp(t *testing.T) {
	t.Parallel()
	lb := baseInput().with(flagExpose, "load-balancer").with(flagServerPort, "6443")
	c := newClient()
	c.apps = []unstructured.Unstructured{app(AppName, "v1.2.1")}
	_, _, err := plan(t, c, lb)
	require.ErrorContains(t, err, "--server-port with --expose load-balancer needs k3k 1.3.0 or later; cluster c-host has k3k v1.2.1 (app k3k-system/suse-virtual-cluster-engine)")
	assert.Zero(t, c.dryRuns)

	for _, apps := range [][]unstructured.Unstructured{{app(AppName, "v1.3.0")}, {app("k3k", "v1.2.1")}} {
		c := newClient()
		c.apps = apps
		_, _, err := plan(t, c, lb)
		require.NoError(t, err)
	}
}

// TestCreateWaitsUntilTheClusterIsReady asserts the wait ends when Ready is
// True and the result says so.
func TestCreateWaitsUntilTheClusterIsReady(t *testing.T) {
	t.Parallel()
	c := newClient()
	c.onCreate = func(obj *unstructured.Unstructured) {
		obj.Object["status"] = map[string]any{"phase": "Ready", "conditions": []any{
			map[string]any{"type": "Ready", "status": "True", "reason": "Provisioned"}}}
	}
	in := baseInput()
	delete(in.bools, flagWait)
	_, exec, err := plan(t, c, in)
	require.NoError(t, err)
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Contains(t, res.Text, "k3k-cluster/vc1 created")
	assert.Contains(t, res.Text, "ready")
}

// TestCreateSaysTheK3kClusterIsNotImported asserts that, with the wait on and
// off, the result of a created k3k Cluster has one warning that says Rancher
// does not import it, gives the Rancher UI route that creates a virtual cluster
// and imports it, and gives the two commands that install the extension, and
// that the preview has no such warning.
func TestCreateSaysTheK3kClusterIsNotImported(t *testing.T) {
	t.Parallel()
	for _, wait := range []bool{false, true} {
		c := newClient()
		c.onCreate = func(obj *unstructured.Unstructured) {
			obj.Object["status"] = map[string]any{"phase": "Ready", "conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "reason": "Provisioned"}}}
		}
		in := baseInput()
		if wait {
			delete(in.bools, flagWait)
		}
		eff, exec, err := plan(t, c, in)
		require.NoError(t, err)
		assert.Empty(t, eff.Warnings)
		res, err := exec(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{NotImportedWarning}, res.Warnings, "wait %v", wait)
		text := clierr.ExpandRemedies(res.Warnings[0], "")
		assert.Contains(t, text, "is not imported into Rancher")
		assert.Contains(t, text, "with the SUSE Virtual Clusters extension installed")
		assert.Contains(t, text, UIRoute)
		assert.Contains(t, text, "rancher extension add-repository rancher-ui-plugins --dry-run")
		assert.Contains(t, text, "rancher extension install virtual-clusters --dry-run")
	}
}

// TestCreateWaitEndsWhenTheControllerRefusesTheSpec asserts Ready False with
// reason ValidationFailed ends the wait at once with the condition's message,
// the committed details and the command that reads the k3k Cluster.
func TestCreateWaitEndsWhenTheControllerRefusesTheSpec(t *testing.T) {
	t.Parallel()
	c := newClient()
	c.onCreate = func(obj *unstructured.Unstructured) {
		obj.Object["status"] = map[string]any{"phase": "Pending", "conditions": []any{
			map[string]any{"type": "Ready", "status": "False", "reason": "ValidationFailed", "message": "mode virtual is not allowed by the policy"}}}
	}
	in := baseInput().with(flagTimeout, "1m")
	delete(in.bools, flagWait)
	_, exec, err := plan(t, c, in)
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.ErrorContains(t, err, "the k3k controller refused k3k Cluster vc/vc1: mode virtual is not allowed by the policy")
	ce := clierr.From(err)
	assert.False(t, ce.Retryable)
	assert.Contains(t, ce.Hint, "get k3k-cluster 'vc1' --cluster 'c-host' --namespace 'vc'")
	details, ok := ce.Details.(clierr.CommittedContextDetails)
	require.True(t, ok)
	assert.True(t, details.Committed)
	assert.Equal(t, "vc/vc1", details.ResourceName)
}

// TestCreateWaitTimesOutWithTheLastState asserts a wait that runs out of time
// is retryable, gives the last phase and Ready condition, and the get command
// that waits again.
func TestCreateWaitTimesOutWithTheLastState(t *testing.T) {
	t.Parallel()
	c := newClient()
	c.onCreate = func(obj *unstructured.Unstructured) {
		obj.Object["status"] = map[string]any{"phase": "Provisioning", "conditions": []any{
			map[string]any{"type": "Ready", "status": "False", "reason": "Provisioning", "message": "waiting for the server pod"}}}
	}
	in := baseInput().with(flagTimeout, "30ms")
	delete(in.bools, flagWait)
	_, exec, err := plan(t, c, in)
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.ErrorContains(t, err, "timed out after 30ms waiting for k3k Cluster vc/vc1 to be ready; last state: phase Provisioning, Ready False (Provisioning): waiting for the server pod")
	ce := clierr.From(err)
	assert.True(t, ce.Retryable)
	assert.Contains(t, ce.Hint, "get k3k-cluster 'vc1' --cluster 'c-host' --namespace 'vc' --wait --timeout '30ms'")
}
