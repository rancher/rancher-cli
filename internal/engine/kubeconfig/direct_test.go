package kubeconfig

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
)

// TestDirectEndpointsOffIsSilent asserts a cluster without the endpoint
// yields no entries and no reasons.
func TestDirectEndpointsOffIsSilent(t *testing.T) {
	t.Parallel()
	for name, obj := range map[string]*unstructured.Unstructured{
		"disabled": mgmtCluster("c-1", false, "", "", ""),
		"absent":   {Object: map[string]any{"metadata": map[string]any{"name": "c-1"}, "spec": map[string]any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, err := DirectEndpoints(t.Context(), &fakeClient{}, newFakeRoots(obj), "c-1")
			require.NoError(t, err)
			assert.Empty(t, d.Endpoints)
			assert.Empty(t, d.Omitted)
		})
	}
}

// TestDirectEndpointsFQDN asserts the fqdn entry with and without caCerts,
// and that an unparsable caCerts is an omission.
func TestDirectEndpointsFQDN(t *testing.T) {
	t.Parallel()
	pem := testPEM(t)
	t.Run("with ca", func(t *testing.T) {
		t.Parallel()
		c := &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)}}
		get := newFakeRoots(mgmtCluster("c-1", true, "ace.example.test", string(pem), ""))
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		require.Len(t, d.Endpoints, 1)
		assert.Equal(t, Endpoint{Name: "fqdn", Server: "https://ace.example.test", CAData: pem, Ready: true}, d.Endpoints[0])
		assert.Empty(t, d.Omitted)
	})
	t.Run("without ca", func(t *testing.T) {
		t.Parallel()
		c := &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)}}
		get := newFakeRoots(mgmtCluster("c-1", true, "ace.example.test", "", ""))
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		require.Len(t, d.Endpoints, 1)
		assert.Nil(t, d.Endpoints[0].CAData)
	})
	t.Run("bad ca", func(t *testing.T) {
		t.Parallel()
		c := &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)}}
		get := newFakeRoots(mgmtCluster("c-1", true, "ace.example.test", "not a pem", ""))
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		assert.Empty(t, d.Endpoints)
		require.Len(t, d.Omitted, 1)
		assert.Contains(t, d.Omitted[0], "caCerts is not a PEM")
	})
	t.Run("fqdn with a path", func(t *testing.T) {
		t.Parallel()
		c := &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)}}
		get := newFakeRoots(mgmtCluster("c-1", true, "ace.example.test/k8s/clusters/local", "", ""))
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		assert.Empty(t, d.Endpoints)
		require.Len(t, d.Omitted, 1)
		assert.Contains(t, d.Omitted[0], "path in")
	})
}

// TestDirectEndpointsNodes asserts the per-node entries: the address
// precedence (ExternalIP, the status annotation gated on metadata
// annotations, the last InternalIP), IPv6 bracketing, the worker skipped,
// the decoded status CA, and Ready read from the condition.
func TestDirectEndpointsNodes(t *testing.T) {
	t.Parallel()
	pem := testPEM(t)
	nodes := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		mgmtNode("m-a", "c-1-cp1", true, true, true, "", [2]string{"InternalIP", "10.0.0.1"}, [2]string{"ExternalIP", "203.0.113.1"}),
		mgmtNode("m-b", "c-1-cp2", true, false, true, "198.51.100.2", [2]string{"InternalIP", "10.0.0.2"}),
		mgmtNode("m-c", "c-1-cp3", true, true, false, "198.51.100.3", [2]string{"InternalIP", "10.0.0.3"}, [2]string{"InternalIP", "10.0.0.33"}),
		mgmtNode("m-d", "c-1-cp6", true, true, true, "", [2]string{"InternalIP", "fd00::1"}),
		mgmtNode("m-w", "c-1-w1", false, true, true, "", [2]string{"InternalIP", "10.0.0.9"}),
	}}
	c := &fakeClient{
		Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)},
		Lists:   map[string]*unstructured.UnstructuredList{"nodes|c-1": nodes},
	}
	get := newFakeRoots(mgmtCluster("c-1", true, "", "", b64(pem)))
	d, err := DirectEndpoints(t.Context(), c, get, "c-1")
	require.NoError(t, err)
	assert.Empty(t, d.Omitted)
	require.Len(t, d.Endpoints, 4)
	assert.Equal(t, Endpoint{Name: "cp1", Server: "https://203.0.113.1:6443", CAData: pem, Ready: true}, d.Endpoints[0], "ExternalIP wins")
	assert.Equal(t, Endpoint{Name: "cp2", Server: "https://198.51.100.2:6443", CAData: pem, Ready: false}, d.Endpoints[1], "the status annotation when metadata annotations exist")
	assert.Equal(t, Endpoint{Name: "cp3", Server: "https://10.0.0.33:6443", CAData: pem, Ready: true}, d.Endpoints[2], "no metadata annotations: the annotation is ignored, the last InternalIP wins")
	assert.Equal(t, Endpoint{Name: "cp6", Server: "https://[fd00::1]:6443", CAData: pem, Ready: true}, d.Endpoints[3], "IPv6 is bracketed")
}

// TestDirectEndpointsNodeDefects asserts each defective node is skipped and
// named while the others are emitted, and that zero control-plane nodes,
// a bad status CA, and a refused node list are omissions.
func TestDirectEndpointsNodeDefects(t *testing.T) {
	t.Parallel()
	pem := testPEM(t)
	base := func() *fakeClient {
		return &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)}}
	}
	get := newFakeRoots(mgmtCluster("c-1", true, "", "", b64(pem)))
	t.Run("skipped nodes", func(t *testing.T) {
		t.Parallel()
		c := base()
		c.Lists = map[string]*unstructured.UnstructuredList{"nodes|c-1": {Items: []unstructured.Unstructured{
			mgmtNode("m-a", "c-1-cp1", true, true, true, "", [2]string{"InternalIP", "10.0.0.1"}),
			mgmtNode("m-b", "", true, true, true, "", [2]string{"InternalIP", "10.0.0.2"}),
			mgmtNode("m-c", "c-1-cp1", true, true, true, "", [2]string{"InternalIP", "10.0.0.3"}),
			mgmtNode("m-d", "c-1-cp4", true, true, true, ""),
		}}}
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		require.Len(t, d.Endpoints, 1)
		assert.Equal(t, "cp1", d.Endpoints[0].Name)
		require.Len(t, d.Omitted, 3)
		assert.Contains(t, d.Omitted[0], "m-b: empty requestedHostname")
		assert.Contains(t, d.Omitted[1], "m-c: duplicate context name cp1")
		assert.Contains(t, d.Omitted[2], "m-d: no address")
	})
	t.Run("no control-plane node", func(t *testing.T) {
		t.Parallel()
		c := base()
		c.Lists = map[string]*unstructured.UnstructuredList{"nodes|c-1": {Items: []unstructured.Unstructured{mgmtNode("m-w", "c-1-w1", false, true, true, "", [2]string{"InternalIP", "10.0.0.9"})}}}
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		assert.Empty(t, d.Endpoints)
		require.Len(t, d.Omitted, 1)
		assert.Contains(t, d.Omitted[0], "no control-plane node")
	})
	t.Run("bad status ca", func(t *testing.T) {
		t.Parallel()
		c := &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)}}
		get := newFakeRoots(mgmtCluster("c-1", true, "", "", "%%%not-base64"))
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		assert.Empty(t, d.Endpoints)
		require.Len(t, d.Omitted, 1)
		assert.Contains(t, d.Omitted[0], "status.caCert is not a base64 PEM")
	})
	t.Run("node list refused", func(t *testing.T) {
		t.Parallel()
		c := base()
		c.ListErr = clierr.New(clierr.CodeRBAC, "nodes is forbidden")
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		assert.Empty(t, d.Endpoints)
		require.Len(t, d.Omitted, 1)
		assert.Contains(t, d.Omitted[0], "not readable")
	})
}

// TestDirectEndpointsMalformedNodeFields asserts a present node field of
// the wrong shape skips that node and names it, and never emits a context
// picked past the defect: a scalar address entry, a non-string address
// field, a non-string-map nodeAnnotations, a non-object condition, and a
// non-string condition status.
func TestDirectEndpointsMalformedNodeFields(t *testing.T) {
	t.Parallel()
	pem := testPEM(t)
	good := mgmtNode("m-ok", "c-1-ok", true, true, true, "", [2]string{"InternalIP", "10.0.0.1"})
	scalarAddress := mgmtNode("m-a", "c-1-a", true, true, true, "", [2]string{"InternalIP", "10.0.0.2"})
	scalarAddress.Object["status"].(map[string]any)["internalNodeStatus"].(map[string]any)["addresses"] = []any{"10.0.0.2"}
	badAddressField := mgmtNode("m-b", "c-1-b", true, true, true, "", [2]string{"InternalIP", "10.0.0.3"})
	badAddressField.Object["status"].(map[string]any)["internalNodeStatus"].(map[string]any)["addresses"] = []any{map[string]any{"type": "InternalIP", "address": int64(3)}}
	badAnnotations := mgmtNode("m-c", "c-1-c", true, true, true, "", [2]string{"InternalIP", "10.0.0.4"})
	badAnnotations.Object["status"].(map[string]any)["nodeAnnotations"] = "not a map"
	badCondition := mgmtNode("m-d", "c-1-d", true, true, true, "", [2]string{"InternalIP", "10.0.0.5"})
	badCondition.Object["status"].(map[string]any)["internalNodeStatus"].(map[string]any)["conditions"] = []any{"Ready"}
	badStatus := mgmtNode("m-e", "c-1-e", true, true, true, "", [2]string{"InternalIP", "10.0.0.6"})
	badStatus.Object["status"].(map[string]any)["internalNodeStatus"].(map[string]any)["conditions"] = []any{map[string]any{"type": "Ready", "status": true}}
	// Defects past an otherwise usable value: an ExternalIP followed by a
	// scalar entry, a Ready condition followed by a scalar entry, and a
	// metadata annotation whose value is not a string.
	lateAddress := mgmtNode("m-f", "c-1-f", true, true, true, "", [2]string{"ExternalIP", "203.0.113.6"})
	lateAddress.Object["status"].(map[string]any)["internalNodeStatus"].(map[string]any)["addresses"] = []any{map[string]any{"type": "ExternalIP", "address": "203.0.113.6"}, "garbage"}
	lateCondition := mgmtNode("m-g", "c-1-g", true, true, true, "", [2]string{"InternalIP", "10.0.0.7"})
	lateCondition.Object["status"].(map[string]any)["internalNodeStatus"].(map[string]any)["conditions"] = []any{map[string]any{"type": "Ready", "status": "True"}, "garbage"}
	badMetaAnnotations := mgmtNode("m-h", "c-1-h", true, true, true, "", [2]string{"InternalIP", "10.0.0.8"})
	badMetaAnnotations.Object["metadata"].(map[string]any)["annotations"] = map[string]any{"a": int64(1)}
	c := &fakeClient{
		Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)},
		Lists:   map[string]*unstructured.UnstructuredList{"nodes|c-1": {Items: []unstructured.Unstructured{good, scalarAddress, badAddressField, badAnnotations, badCondition, badStatus, lateAddress, lateCondition, badMetaAnnotations}}},
	}
	get := newFakeRoots(mgmtCluster("c-1", true, "", "", b64(pem)))
	d, err := DirectEndpoints(t.Context(), c, get, "c-1")
	require.NoError(t, err)
	require.Len(t, d.Endpoints, 1)
	assert.Equal(t, "ok", d.Endpoints[0].Name)
	require.Len(t, d.Omitted, 8)
	assert.Contains(t, d.Omitted[0], "m-a: status.internalNodeStatus.addresses[0] is not an object")
	assert.Contains(t, d.Omitted[1], "m-b: status.internalNodeStatus.addresses[0]: address is not a string")
	assert.Contains(t, d.Omitted[2], "m-c: status.nodeAnnotations is not a string map")
	assert.Contains(t, d.Omitted[3], "m-d: status.internalNodeStatus.conditions[0] is not an object")
	assert.Contains(t, d.Omitted[4], "m-e: status.internalNodeStatus.conditions[0]: status is not a string")
	assert.Contains(t, d.Omitted[5], "m-f: status.internalNodeStatus.addresses[1] is not an object", "a defect after a usable ExternalIP still skips the node")
	assert.Contains(t, d.Omitted[6], "m-g: status.internalNodeStatus.conditions[1] is not an object", "a defect after the Ready condition still skips the node")
	assert.Contains(t, d.Omitted[7], "m-h: metadata.annotations is not a string map")
}

// TestDirectEndpointsOrderFollowsNodeName asserts the entries, and so the
// current-context choice, follow the node name whatever order the list
// arrived in: Rancher's generator walks an informer cache with no defined
// order, and two runs against one cluster must agree.
func TestDirectEndpointsOrderFollowsNodeName(t *testing.T) {
	t.Parallel()
	pem := testPEM(t)
	c := &fakeClient{
		Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)},
		Lists: map[string]*unstructured.UnstructuredList{"nodes|c-1": {Items: []unstructured.Unstructured{
			mgmtNode("m-b", "c-1-cp2", true, true, true, "", [2]string{"InternalIP", "10.0.0.2"}),
			mgmtNode("m-a", "c-1-cp1", true, true, true, "", [2]string{"InternalIP", "10.0.0.1"}),
		}}},
	}
	get := newFakeRoots(mgmtCluster("c-1", true, "", "", b64(pem)))
	d, err := DirectEndpoints(t.Context(), c, get, "c-1")
	require.NoError(t, err)
	require.Len(t, d.Endpoints, 2)
	assert.Equal(t, "cp1", d.Endpoints[0].Name, "the first Ready entry by node name, not by list order")
	assert.Equal(t, "cp2", d.Endpoints[1].Name)
}

// TestDirectEndpointsFeatureAndClusterReads asserts the feature gate and
// the management cluster read: off, unreadable, and a refused cluster GET
// are omissions; a missing cluster is the error; a cancelled context is
// returned as its own error from every read.
func TestDirectEndpointsFeatureAndClusterReads(t *testing.T) {
	t.Parallel()
	pem := testPEM(t)
	t.Run("feature off", func(t *testing.T) {
		t.Parallel()
		c := &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(false)}}
		get := newFakeRoots(mgmtCluster("c-1", true, "ace.example.test", string(pem), ""))
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		assert.Empty(t, d.Endpoints)
		require.Len(t, d.Omitted, 1)
		assert.Contains(t, d.Omitted[0], "feature is off")
	})
	t.Run("feature unreadable", func(t *testing.T) {
		t.Parallel()
		c := &fakeClient{GetErrFor: map[string]error{mcmFeature: clierr.New(clierr.CodeRBAC, "features is forbidden")}}
		get := newFakeRoots(mgmtCluster("c-1", true, "ace.example.test", string(pem), ""))
		d, err := DirectEndpoints(t.Context(), c, get, "c-1")
		require.NoError(t, err)
		require.Len(t, d.Omitted, 1)
		assert.Contains(t, d.Omitted[0], "feature is not readable")
	})
	t.Run("cluster get refused", func(t *testing.T) {
		t.Parallel()
		get := newFakeRoots()
		get.errs = map[string]error{clusterPath: clierr.New(clierr.CodeRBAC, "clusters is forbidden")}
		d, err := DirectEndpoints(t.Context(), &fakeClient{}, get, "c-1")
		require.NoError(t, err)
		require.Len(t, d.Omitted, 1)
		assert.Contains(t, d.Omitted[0], "not readable")
	})
	t.Run("cluster not found", func(t *testing.T) {
		t.Parallel()
		_, err := DirectEndpoints(t.Context(), &fakeClient{}, newFakeRoots(), "c-1")
		require.Error(t, err)
		assert.True(t, clierr.IsNotFound(err))
	})
	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		get := newFakeRoots(mgmtCluster("c-1", true, "ace.example.test", "", ""))
		get.before = func(ctx context.Context, _ string) error { return ctx.Err() }
		c := &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)}}
		_, err := DirectEndpoints(ctx, c, get, "c-1")
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("wrong field type", func(t *testing.T) {
		t.Parallel()
		obj := mgmtCluster("c-1", true, "", "", "")
		obj.Object["spec"].(map[string]any)["localClusterAuthEndpoint"].(map[string]any)["enabled"] = "yes"
		d, err := DirectEndpoints(t.Context(), &fakeClient{}, newFakeRoots(obj), "c-1")
		require.NoError(t, err)
		require.Len(t, d.Omitted, 1)
		assert.Contains(t, d.Omitted[0], "enabled is not a bool")
	})
}

// TestDirectEndpointsReadsTheClusterOnlyThroughSteve asserts the
// management cluster is read once, as the Steve request for that cluster,
// and never through the management client: the client holds a decoy cluster
// that would change the result, and records no Get of the clusters resource
// on either the fqdn or the node path. Its reads of the Feature and the
// nodes respond with 200. The only Steve request is the cluster's.
func TestDirectEndpointsReadsTheClusterOnlyThroughSteve(t *testing.T) {
	t.Parallel()
	pem := testPEM(t)
	decoy := mgmtCluster("c-1", false, "", "", "")
	for name, tc := range map[string]struct {
		cluster *unstructured.Unstructured
		want    Endpoint
	}{
		"fqdn": {mgmtCluster("c-1", true, "ace.example.test", string(pem), ""), Endpoint{Name: "fqdn", Server: "https://ace.example.test", CAData: pem, Ready: true}},
		"node": {mgmtCluster("c-1", true, "", "", b64(pem)), Endpoint{Name: "cp1", Server: "https://10.0.0.1:6443", CAData: pem, Ready: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &fakeClient{
				Objects: map[string]*unstructured.Unstructured{"c-1": decoy, mcmFeature: feature(true)},
				Lists: map[string]*unstructured.UnstructuredList{"nodes|c-1": {Items: []unstructured.Unstructured{
					mgmtNode("m-a", "c-1-cp1", true, true, true, "", [2]string{"InternalIP", "10.0.0.1"}),
				}}},
			}
			get := newFakeRoots(tc.cluster)
			d, err := DirectEndpoints(t.Context(), c, get, "c-1")
			require.NoError(t, err)
			assert.Empty(t, d.Omitted)
			assert.Equal(t, []Endpoint{tc.want}, d.Endpoints)
			assert.Equal(t, []string{clusterPath}, get.requested())
			assert.NotContains(t, c.Gets, "clusters")
			assert.Equal(t, []string{"features"}, c.Gets, "the Feature is still read through the management client")
		})
	}
}

// TestDirectEndpointsForbiddenClusterIsOmitted asserts a 403 from the
// root client lands in Omitted naming the cluster and the refused request,
// reads nothing through the management client, and returns no error: first
// with the status error clierr.ResponseError builds, then with the error the
// root client builds for a 403 (clierr.FromResponse, RBAC).
func TestDirectEndpointsForbiddenClusterIsOmitted(t *testing.T) {
	t.Parallel()
	forbiddenRoot := clierr.FromResponse("rancher root GET /v1/management.cattle.io.clusters/c-1", http.MethodGet, http.StatusForbidden, nil, &clierr.Request{})
	for name, get := range map[string]engine.RootClientFactory{
		"status error": failingRoots{err: clierr.ResponseError(http.MethodGet, 403, nil)},
		"root client":  failingRoots{err: forbiddenRoot},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &fakeClient{}
			d, err := DirectEndpoints(t.Context(), c, get, "c-1")
			require.NoError(t, err)
			assert.Empty(t, d.Endpoints)
			require.Len(t, d.Omitted, 1)
			assert.Contains(t, d.Omitted[0], "management cluster c-1 not readable")
			assert.Contains(t, d.Omitted[0], "you cannot read cluster 'c-1'")
			assert.Contains(t, d.Omitted[0], "/v1/management.cattle.io.clusters/c-1 answered 403")
			assert.Empty(t, c.Gets)
		})
	}
}

// TestDirectEndpointsRefusedCredentialIsAnError asserts a 401 at any of the
// three reads (the management cluster, the Feature, the nodes) is returned
// as AUTH with the status readable and no omission, while a 403 at the same
// read stays an omission with no error. The Feature and the nodes are read
// through Steve after a Kubernetes 403. A 401 of that Steve read is an
// error too.
func TestDirectEndpointsRefusedCredentialIsAnError(t *testing.T) {
	t.Parallel()
	refusal := func(status int) error {
		return clierr.FromResponse("refused", http.MethodGet, status, nil, &clierr.Request{})
	}
	// run reads the cluster that has no fqdn, so the nodes are read, with
	// the refusal placed at one of the reads. The Steve reads follow a
	// Kubernetes 403 that has no reason.
	run := func(read string, err error) (Direct, error) {
		c := &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(true)}}
		get := newFakeRoots(mgmtCluster("c-1", true, "", "", ""))
		switch read {
		case "cluster":
			get.errs = map[string]error{clusterPath: err}
		case "feature":
			c.GetErrFor = map[string]error{mcmFeature: err}
		case "nodes":
			c.ListErr = err
		case "feature through Steve":
			c.GetErrFor = map[string]error{mcmFeature: refusal(http.StatusForbidden)}
			get.errs = map[string]error{featuresPath: err}
		case "nodes through Steve":
			c.ListErr = refusal(http.StatusForbidden)
			get.errs = map[string]error{nodesPath: err}
		}
		return DirectEndpoints(t.Context(), c, get, "c-1")
	}
	for _, read := range []string{"cluster", "feature", "nodes", "feature through Steve", "nodes through Steve"} {
		t.Run(read+" 401", func(t *testing.T) {
			t.Parallel()
			d, err := run(read, refusal(http.StatusUnauthorized))
			require.Error(t, err)
			ce := clierr.From(err)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			st, ok := clierr.HTTPStatus(err)
			assert.True(t, ok)
			assert.Equal(t, http.StatusUnauthorized, st)
			assert.Empty(t, d.Omitted)
			assert.Empty(t, d.Endpoints)
		})
		t.Run(read+" 403", func(t *testing.T) {
			t.Parallel()
			d, err := run(read, refusal(http.StatusForbidden))
			require.NoError(t, err)
			assert.Empty(t, d.Endpoints)
			assert.Len(t, d.Omitted, 1)
		})
	}
}

// TestDirectEndpointsRootNotFoundIsAnError asserts a 404 through the root
// client getter is returned as a not-found error, not an omission.
func TestDirectEndpointsRootNotFoundIsAnError(t *testing.T) {
	t.Parallel()
	notFound := clierr.FromResponse("rancher root GET /v1/management.cattle.io.clusters/c-1", http.MethodGet, http.StatusNotFound, nil, &clierr.Request{})
	d, err := DirectEndpoints(t.Context(), &fakeClient{}, failingRoots{err: notFound}, "c-1")
	require.Error(t, err)
	assert.True(t, clierr.IsNotFound(err))
	assert.Empty(t, d.Omitted)
}

// proxyRefusal is the error of the Kubernetes API for a 403 with no reason, as
// Rancher's proxy to the local cluster responds to a caller who cannot get
// the local cluster.
func proxyRefusal(verb, resource, name string) error {
	return clierr.FromResponse("kubernetes request", http.MethodGet, http.StatusForbidden, nil,
		&clierr.Request{Verb: verb, Group: "management.cattle.io", Resource: resource, Name: name, Cluster: "local"})
}

// steveFailure is the error of the root client for a Steve response with
// status.
func steveFailure(path string, status int) error {
	return clierr.FromResponse("rancher root GET "+path, http.MethodGet, status, nil, &clierr.Request{})
}

// TestDirectEndpointsWithoutLocalClusterAccessReadsSteve asserts, for each
// response of the Kubernetes API and of the Steve API to the read of the
// multi-cluster-management Feature and of the cluster's nodes, the entries,
// the reasons that land in Omitted, the error and the paths that the Steve API
// receives. The Kubernetes 403 has no reason, as the proxy of the local
// cluster responds to a caller who cannot get that cluster.
func TestDirectEndpointsWithoutLocalClusterAccessReadsSteve(t *testing.T) {
	t.Parallel()
	pem := testPEM(t)
	featureRefused := proxyRefusal("get", "features", mcmFeature)
	nodesRefused := proxyRefusal("list", "nodes", "")
	cp1 := mgmtNode("m-a", "c-1-cp1", true, true, true, "", [2]string{"InternalIP", "10.0.0.1"})
	cp2 := mgmtNode("m-b", "c-1-cp2", true, false, true, "", [2]string{"InternalIP", "10.0.0.2"})
	worker := mgmtNode("m-w", "c-1-w1", false, true, true, "", [2]string{"InternalIP", "10.0.0.9"})
	featureItems := []map[string]any{steveFeatureItem("other", true), steveFeatureItem(mcmFeature, true)}
	notReadable := func(err error) string { return "the " + mcmFeature + " feature is not readable: " + err.Error() }
	nodesNotReadable := func(err error) string { return "management nodes of c-1 not readable: " + err.Error() }
	transport := errors.New("connection reset by peer")
	otherNamespace := steveNodeItems("c-1", cp1)
	otherNamespace[0]["metadata"].(map[string]any)["namespace"] = "c-2"
	status500 := steveFailure(featuresPath, http.StatusInternalServerError)
	nodes500 := steveFailure(nodesPath, http.StatusInternalServerError)

	tests := []struct {
		name string
		// fqdn selects the cluster: with it the nodes are not read.
		fqdn bool
		// featureErr and nodesErr fail the Kubernetes reads; the objects
		// serve them otherwise.
		featureErr error
		featureOff bool
		nodesErr   error
		nodes      []unstructured.Unstructured
		steve      func(r *fakeRoots)
		wantNames  []string
		wantOmit   []string
		wantStatus int
		wantPaths  []string
		// wantServers are the servers of wantNames, when set.
		wantServers []string
	}{
		{name: "feature 200 and fqdn", fqdn: true, wantNames: []string{"fqdn"}, wantPaths: []string{clusterPath}},
		{name: "feature 200 off", fqdn: true, featureOff: true, wantOmit: []string{"the " + mcmFeature + " feature is off"}, wantPaths: []string{clusterPath}},
		{name: "feature 401", fqdn: true, featureErr: steveFailure("x", 401), wantStatus: http.StatusUnauthorized, wantPaths: []string{clusterPath}},
		{name: "feature 403 and Steve lists it", fqdn: true, featureErr: featureRefused,
			steve:     func(r *fakeRoots) { r.collections = map[string][]map[string]any{featuresPath: featureItems} },
			wantNames: []string{"fqdn"}, wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 403 and Steve lists it off", fqdn: true, featureErr: featureRefused,
			steve: func(r *fakeRoots) {
				r.collections = map[string][]map[string]any{featuresPath: {steveFeatureItem(mcmFeature, false)}}
			},
			wantOmit: []string{"the " + mcmFeature + " feature is off"}, wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 403 and Steve lists others", fqdn: true, featureErr: featureRefused,
			steve: func(r *fakeRoots) {
				r.collections = map[string][]map[string]any{featuresPath: {steveFeatureItem("other", true)}}
			},
			wantOmit:  []string{"the " + mcmFeature + " feature is not readable: feature not found: 'multi-cluster-management'"},
			wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 403 and Steve lists none", fqdn: true, featureErr: featureRefused,
			steve:    func(r *fakeRoots) { r.collections = map[string][]map[string]any{featuresPath: {}} },
			wantOmit: []string{notReadable(featureRefused)}, wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 403 and Steve 401", fqdn: true, featureErr: featureRefused,
			steve:      func(r *fakeRoots) { r.errs = map[string]error{featuresPath: steveFailure(featuresPath, 401)} },
			wantStatus: http.StatusUnauthorized, wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 403 and Steve 403", fqdn: true, featureErr: featureRefused,
			steve:    func(r *fakeRoots) { r.errs = map[string]error{featuresPath: steveFailure(featuresPath, 403)} },
			wantOmit: []string{notReadable(featureRefused)}, wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 403 and Steve 404", fqdn: true, featureErr: featureRefused,
			wantOmit: []string{notReadable(featureRefused)}, wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 403 and Steve 500", fqdn: true, featureErr: featureRefused,
			steve:    func(r *fakeRoots) { r.errs = map[string]error{featuresPath: status500} },
			wantOmit: []string{notReadable(status500)}, wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 403 and a Steve transport error", fqdn: true, featureErr: featureRefused,
			steve:    func(r *fakeRoots) { r.errs = map[string]error{featuresPath: transport} },
			wantOmit: []string{notReadable(transport)}, wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 403 and a Steve body that is not JSON", fqdn: true, featureErr: featureRefused,
			steve:     func(r *fakeRoots) { r.bodies = map[string]string{featuresPath: "<html>"} },
			wantOmit:  []string{"the " + mcmFeature + " feature is not readable: unexpected response from " + featuresPath + ": not a steve collection: the body is not valid JSON"},
			wantPaths: []string{clusterPath, featuresPath}},
		{name: "feature 404", fqdn: true, featureErr: steveFailure("x", 404), wantOmit: []string{notReadable(steveFailure("x", 404))}, wantPaths: []string{clusterPath}},
		{name: "feature 500", fqdn: true, featureErr: steveFailure("x", 500), wantOmit: []string{notReadable(steveFailure("x", 500))}, wantPaths: []string{clusterPath}},

		{name: "nodes 200", nodes: []unstructured.Unstructured{cp1, cp2, worker}, wantNames: []string{"cp1", "cp2"}, wantPaths: []string{clusterPath}},
		{name: "nodes 200 and no control-plane node", nodes: []unstructured.Unstructured{worker},
			wantOmit: []string{"no control-plane node in the management nodes of c-1"}, wantPaths: []string{clusterPath}},
		{name: "nodes 401", nodesErr: steveFailure("x", 401), wantStatus: http.StatusUnauthorized, wantPaths: []string{clusterPath}},
		{name: "nodes 403 and Steve lists control-plane nodes", nodesErr: nodesRefused,
			steve: func(r *fakeRoots) {
				r.collections = map[string][]map[string]any{nodesPath: steveNodeItems("c-1", cp2, worker, cp1)}
			},
			wantNames: []string{"cp1", "cp2"}, wantServers: []string{"https://10.0.0.1:6443", "https://10.0.0.2:6443"},
			wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 403 and Steve lists a worker only", nodesErr: nodesRefused,
			steve: func(r *fakeRoots) {
				r.collections = map[string][]map[string]any{nodesPath: steveNodeItems("c-1", worker)}
			},
			wantOmit:  []string{"no control-plane node among the management nodes of c-1 that you have permission to get"},
			wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 403 and Steve lists none", nodesErr: nodesRefused,
			steve:     func(r *fakeRoots) { r.collections = map[string][]map[string]any{nodesPath: {}} },
			wantOmit:  []string{"no control-plane node among the management nodes of c-1 that you have permission to get"},
			wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 403 and Steve 401", nodesErr: nodesRefused,
			steve:      func(r *fakeRoots) { r.errs = map[string]error{nodesPath: steveFailure(nodesPath, 401)} },
			wantStatus: http.StatusUnauthorized, wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 403 and Steve 403", nodesErr: nodesRefused,
			steve:    func(r *fakeRoots) { r.errs = map[string]error{nodesPath: steveFailure(nodesPath, 403)} },
			wantOmit: []string{nodesNotReadable(nodesRefused)}, wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 403 and Steve 404", nodesErr: nodesRefused,
			wantOmit: []string{nodesNotReadable(nodesRefused)}, wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 403 and Steve 500", nodesErr: nodesRefused,
			steve:    func(r *fakeRoots) { r.errs = map[string]error{nodesPath: nodes500} },
			wantOmit: []string{nodesNotReadable(nodes500)}, wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 403 and a Steve transport error", nodesErr: nodesRefused,
			steve:    func(r *fakeRoots) { r.errs = map[string]error{nodesPath: transport} },
			wantOmit: []string{nodesNotReadable(transport)}, wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 403 and a Steve body that is not JSON", nodesErr: nodesRefused,
			steve:     func(r *fakeRoots) { r.bodies = map[string]string{nodesPath: "<html>"} },
			wantOmit:  []string{"management nodes of c-1 not readable: unexpected response from " + nodesPath + ": not a steve collection: the body is not valid JSON"},
			wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 403 and a Steve item of another namespace", nodesErr: nodesRefused,
			steve:     func(r *fakeRoots) { r.collections = map[string][]map[string]any{nodesPath: otherNamespace} },
			wantOmit:  []string{"management nodes of c-1 not readable: unexpected response from " + nodesPath + ": item \"c-1/m-a\" is in namespace \"c-2\", not \"c-1\""},
			wantPaths: []string{clusterPath, nodesPath}},
		{name: "nodes 404", nodesErr: steveFailure("x", 404), wantOmit: []string{nodesNotReadable(steveFailure("x", 404))}, wantPaths: []string{clusterPath}},
		{name: "nodes 500", nodesErr: steveFailure("x", 500), wantOmit: []string{nodesNotReadable(steveFailure("x", 500))}, wantPaths: []string{clusterPath}},
		{name: "feature 403 and nodes 403 and Steve lists both", featureErr: featureRefused, nodesErr: nodesRefused,
			steve: func(r *fakeRoots) {
				r.collections = map[string][]map[string]any{featuresPath: featureItems, nodesPath: steveNodeItems("c-1", cp1, cp2, worker)}
			},
			wantNames: []string{"cp1", "cp2"}, wantServers: []string{"https://10.0.0.1:6443", "https://10.0.0.2:6443"},
			wantPaths: []string{clusterPath, featuresPath, nodesPath}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fqdn, status := "", b64(pem)
			if tc.fqdn {
				fqdn, status = "ace.example.test", ""
			}
			roots := newFakeRoots(mgmtCluster("c-1", true, fqdn, "", status))
			if tc.steve != nil {
				tc.steve(roots)
			}
			c := &fakeClient{Objects: map[string]*unstructured.Unstructured{mcmFeature: feature(!tc.featureOff)}}
			if tc.featureErr != nil {
				c.GetErrFor = map[string]error{mcmFeature: tc.featureErr}
			}
			c.ListErr = tc.nodesErr
			c.Lists = map[string]*unstructured.UnstructuredList{"nodes|c-1": {Items: tc.nodes}}
			d, err := DirectEndpoints(t.Context(), c, roots, "c-1")
			assert.Equal(t, tc.wantPaths, roots.requested())
			if tc.wantStatus != 0 {
				require.Error(t, err)
				assert.Equal(t, clierr.CodeAuth, clierr.From(err).Code)
				st, ok := clierr.HTTPStatus(err)
				assert.True(t, ok)
				assert.Equal(t, tc.wantStatus, st)
				assert.Empty(t, d.Omitted)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantOmit, d.Omitted)
			names := make([]string, len(d.Endpoints))
			servers := make([]string, len(d.Endpoints))
			for i, ep := range d.Endpoints {
				names[i], servers[i] = ep.Name, ep.Server
			}
			if len(tc.wantNames) == 0 {
				assert.Empty(t, names)
			} else {
				assert.Equal(t, tc.wantNames, names)
			}
			if tc.wantServers != nil {
				assert.Equal(t, tc.wantServers, servers)
			}
		})
	}
}

// TestDirectEndpointsWithoutLocalClusterAccessKeepsTheCancelledContext
// asserts a context that is cancelled during the Steve read of the Feature, or
// of the nodes, is returned as context.Canceled and not as an omission.
func TestDirectEndpointsWithoutLocalClusterAccessKeepsTheCancelledContext(t *testing.T) {
	t.Parallel()
	pem := testPEM(t)
	for name, tc := range map[string]struct {
		path string
		fqdn string
		ca   string
	}{
		"feature": {path: featuresPath, fqdn: "ace.example.test"},
		"nodes":   {path: nodesPath, ca: b64(pem)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			roots := newFakeRoots(mgmtCluster("c-1", true, tc.fqdn, "", tc.ca))
			roots.before = func(ctx context.Context, path string) error {
				if path == tc.path {
					cancel()
					return ctx.Err()
				}
				return nil
			}
			c := &fakeClient{
				Objects:   map[string]*unstructured.Unstructured{mcmFeature: feature(true)},
				GetErrFor: map[string]error{mcmFeature: proxyRefusal("get", "features", mcmFeature)},
			}
			if name == "nodes" {
				c.GetErrFor = nil
				c.ListErr = proxyRefusal("list", "nodes", "")
			}
			_, err := DirectEndpoints(ctx, c, roots, "c-1")
			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, []string{clusterPath, tc.path}, roots.requested())
		})
	}
}

// TestValidEndpointURL asserts the accepted and rejected shapes.
func TestValidEndpointURL(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"https://ace.example.test", "https://ace.example.test/", "https://[fd00::1]:6443", "https://10.0.0.1:6443"} {
		require.NoError(t, validEndpointURL(ok), ok)
	}
	for _, bad := range []string{"http://ace.example.test", "https://", "https://u:p@ace.example.test", "https://ace.example.test?x=1", "https://ace.example.test#f", "https://ace.example.test/k8s"} {
		require.Error(t, validEndpointURL(bad), bad)
	}
}
