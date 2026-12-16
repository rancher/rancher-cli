package cli

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/k3k"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// k3kOps returns, for every kind row of the k3k.io group, the ops any
// capability coverage source maps to it: the generated get, patch and delete,
// the derived ops, the extra ops and create resource.
func k3kOps(t *testing.T) (rows []kinds.Kind, ops map[string]kinds.Kind) {
	t.Helper()
	ops = map[string]kinds.Kind{}
	for _, k := range kinds.All() {
		if k.GVR.Group != k3k.Group {
			continue
		}
		rows = append(rows, k)
		ops["get "+k.Name] = k
		ops["patch "+k.Name] = k
		if k.Deletable {
			ops["delete "+k.Name] = k
		}
		ops["create resource"] = k
		for op, key := range derivedOpKinds {
			if key == k.Key {
				ops[op] = k
			}
		}
		for op, keys := range capabilityCoverageExtraOps {
			if slices.Contains(keys, k.Key) {
				ops[op] = k
			}
		}
	}
	return rows, ops
}

// TestEveryK3kRowAndCommandReadsTheControllerOnTheTargetCluster asserts that
// every kind row of the k3k.io group carries a discovery requirement for its
// own resource, read on the cluster that the command targets, and that every op
// the capability coverage sources map to such a row carries that same
// requirement in its descriptor, or is a capability resolver (create
// resource), which returns the row's requirement.
func TestEveryK3kRowAndCommandReadsTheControllerOnTheTargetCluster(t *testing.T) {
	t.Parallel()
	rows, ops := k3kOps(t)
	require.NotEmpty(t, rows)
	for _, k := range rows {
		c := k.Capability
		assert.Equal(t, runtime.CapabilityDiscovery, c.Tier, k.Key)
		assert.Equal(t, k.GVR.Group, c.Group, k.Key)
		assert.Equal(t, k.GVR.Resource, c.Feature, k.Key)
		assert.True(t, c.Downstream, "%s: the requirement is read on the cluster that the command targets", k.Key)
		assert.Equal(t, kinds.Downstream, k.Scope, k.Key)
	}
	assert.Contains(t, ops, "create k3k-cluster")
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	registered := map[string]runtime.Command{}
	for _, c := range wr.reg.Commands() {
		registered[c.Describe().Name] = c
	}
	for op, k := range ops {
		cmd, ok := registered[op]
		if !assert.True(t, ok, "%s is mapped to %s but is not registered", op, k.Key) {
			continue
		}
		if _, resolver := cmd.(runtime.CapabilityResolver); resolver && !cmd.Describe().Capability.IsSet() {
			continue
		}
		assert.Equal(t, k.Capability, cmd.Describe().Capability, "%s carries the requirement of %s", op, k.Key)
	}
}

// k3kDiscoveryServer responds with the cluster list (c-abc, display name prod) and
// the discovery of the local cluster, which serves k3k.io, and of c-abc,
// which serves k3k.io only when hostServes is set.
func k3kDiscoveryServer(t *testing.T, hostServes bool) *httptest.Server {
	t.Helper()
	groups := func(withK3k bool) string {
		list := `{"name":"ext.cattle.io","versions":[{"groupVersion":"ext.cattle.io/v1","version":"v1"}],"preferredVersion":{"groupVersion":"ext.cattle.io/v1","version":"v1"}}`
		if withK3k {
			list += `,{"name":"k3k.io","versions":[{"groupVersion":"k3k.io/v1beta1","version":"v1beta1"}],"preferredVersion":{"groupVersion":"k3k.io/v1beta1","version":"v1beta1"}}`
		}
		return `{"kind":"APIGroupList","apiVersion":"v1","groups":[` + list + `]}`
	}
	resources := `{"kind":"APIResourceList","groupVersion":"k3k.io/v1beta1","resources":[{"name":"clusters"}]}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/management.cattle.io.clusters":
			_, _ = w.Write([]byte(`{"type":"collection","revision":"1","count":1,"data":[{"id":"c-abc","type":"management.cattle.io.cluster","metadata":{"name":"c-abc"},"spec":{"displayName":"prod"}}]}`))
		case "/k8s/clusters/local/apis":
			_, _ = w.Write([]byte(groups(true)))
		case "/k8s/clusters/c-abc/apis":
			_, _ = w.Write([]byte(groups(hostServes)))
		case "/k8s/clusters/local/apis/k3k.io/v1beta1", "/k8s/clusters/c-abc/apis/k3k.io/v1beta1":
			_, _ = w.Write([]byte(resources))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestTheK3kRequirementIsReadOnTheTypedCluster asserts the checker reads a
// Downstream requirement on the cluster as typed (an id or a display name),
// never on the local cluster, which serves k3k.io here: a host without the
// group is unsupported, a host with it proceeds, and a cluster that is empty or
// matches no cluster is unknown.
func TestTheK3kRequirementIsReadOnTheTypedCluster(t *testing.T) {
	t.Parallel()
	k, ok := kinds.ByKey("k3kcluster")
	require.True(t, ok)
	for _, c := range []struct {
		name       string
		hostServes bool
		cluster    string
		want       runtime.CapabilityOutcome
		wantID     string
	}{
		{"an id of a host without the group", false, "c-abc", runtime.CapabilityUnsupported, "c-abc"},
		{"a display name of a host without the group", false, "prod", runtime.CapabilityUnsupported, "c-abc"},
		{"a host with the group", true, "prod", runtime.CapabilityProceed, "c-abc"},
		{"no cluster", false, "", runtime.CapabilityUnknown, ""},
		{"a cluster that matches none", false, "nowhere", runtime.CapabilityUnknown, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			checker := checkerFor(t, k3kDiscoveryServer(t, c.hostServes))
			req := k.Capability
			req.Cluster = c.cluster
			dec := checker.Check(t.Context(), req)
			assert.Equal(t, c.want, dec.Outcome)
			assert.Equal(t, c.wantID, dec.Cluster)
		})
	}
}
