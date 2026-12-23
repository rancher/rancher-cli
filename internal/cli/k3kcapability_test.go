package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine/k3k"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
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
	return k3kRecordedDiscoveryServer(t, hostServes, nil)
}

// k3kRecordedDiscoveryServer is k3kDiscoveryServer that passes every request
// to record first, when record is set.
func k3kRecordedDiscoveryServer(t *testing.T, hostServes bool, record func(*http.Request)) *httptest.Server {
	t.Helper()
	groups := func(withK3k bool) string {
		list := `{"name":"ext.cattle.io","versions":[{"groupVersion":"ext.cattle.io/v1","version":"v1"}],"preferredVersion":{"groupVersion":"ext.cattle.io/v1","version":"v1"}}`
		if withK3k {
			list += `,{"name":"k3k.io","versions":[{"groupVersion":"k3k.io/v1beta1","version":"v1beta1"}],"preferredVersion":{"groupVersion":"k3k.io/v1beta1","version":"v1beta1"}}`
		}
		return `{"kind":"APIGroupList","apiVersion":"v1","groups":[` + list + `]}`
	}
	resources := `{"kind":"APIResourceList","groupVersion":"k3k.io/v1beta1","resources":[{"name":"clusters"},{"name":"virtualclusterpolicies"}]}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if record != nil {
			record(r)
		}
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

// TestDeleteVirtualClusterOnAHostWithoutK3kIsUnsupported asserts, through the
// real CLI on a Rancher Prime server, that delete virtual-cluster of a
// provisioning cluster whose host cluster does not serve k3k.io fails with
// CAPABILITY_UNSUPPORTED at exit 11, with the host's id and the install text of
// create k3k-cluster, and that the command sends no DELETE and nothing to the
// host after reading its API groups.
func TestDeleteVirtualClusterOnAHostWithoutK3kIsUnsupported(t *testing.T) {
	keyring.MockInit()
	const bearer = "u-owner:secret"
	var mu sync.Mutex
	var requests, hostRequests []string
	record := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/k8s/clusters/c-") {
			hostRequests = append(hostRequests, r.Method+" "+r.URL.Path)
		}
	}
	const provisioningListPath = "/k8s/clusters/local/apis/provisioning.cattle.io/v1/namespaces/fleet-default/clusters"
	const provisioningPath = provisioningListPath + "/vc1"
	const provisioningCluster = `{"apiVersion":"provisioning.cattle.io/v1","kind":"Cluster","metadata":{"name":"vc1","namespace":"fleet-default","uid":"u-1","resourceVersion":"7",` +
		`"annotations":{"ui.rancher/provider":"k3k","ui.rancher/parent-cluster":"c-abc","ui.rancher/k3k-namespace":"team-a"}},"status":{"clusterName":"c-vc1"}}`
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/rancherversion":
			_, _ = w.Write([]byte(`{"Version":"v2.16.0","RancherPrime":"true"}`))
		case r.Method == http.MethodGet && r.URL.Path == provisioningPath:
			_, _ = w.Write([]byte(provisioningCluster))
		case r.Method == http.MethodGet && r.URL.Path == provisioningListPath:
			_, _ = w.Write([]byte(`{"apiVersion":"provisioning.cattle.io/v1","kind":"ClusterList","items":[` + provisioningCluster + `]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/k8s/clusters/c-abc/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"apps","versions":[{"groupVersion":"apps/v1","version":"v1"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	})
	f := testrancher.New(testrancher.Options{
		SeedToken: bearer,
		ClusterVisibility: func(b string) ([]testrancher.ClusterFixture, bool) {
			return []testrancher.ClusterFixture{{ID: "c-abc", DisplayName: "prod"}}, b == bearer
		},
		RequestHook: record,
		Fallthrough: handler,
	})
	hs := httptest.NewTLSServer(f)
	t.Cleanup(hs.Close)

	cfgDir, home := t.TempDir(), t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("KUBECONFIG", filepath.Join(home, "kubeconfig"))
	t.Setenv(config.EnvCredentialStore, "file")
	t.Setenv(config.EnvURL, "")
	t.Setenv(config.EnvToken, "")
	cfg := &config.Config{CredentialStore: "file", DefaultProfile: "x", Profiles: map[string]config.Server{"x": {URL: hs.URL, CA: string(pemFromServer(t, hs))}}}
	cfg.SetPath(config.FilePath(cfgDir))
	require.NoError(t, cfg.Write())
	require.NoError(t, config.NewFileStore(cfgDir).SetToken(config.ServerRef{Name: "x", URL: hs.URL}, bearer))

	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	var out, errOut bytes.Buffer
	root.Writer, root.ErrWriter = &out, &errOut
	root.Reader = strings.NewReader("")
	argv := []string{"delete", "virtual-cluster", "vc1", "--apply", "--yes", "-o", "json"}
	CaptureArgv(argv)
	t.Cleanup(func() { CaptureArgv(nil) })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	runErr := root.Run(ctx, append([]string{"rancher"}, argv...))
	status := exitCodeOf(root, runErr)

	i := strings.Index(errOut.String(), "{")
	require.GreaterOrEqual(t, i, 0, "no JSON in %q (stdout %q)", errOut.String(), out.String())
	var env struct {
		Data struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(errOut.String()[i:]), &env), errOut.String())
	e := env.Data.Error
	assert.Equal(t, 11, status)
	assert.Equal(t, "CAPABILITY_UNSUPPORTED", e.Code)
	for _, want := range []string{
		"cluster c-abc has no k3k controller (the k3k.io API is not served); install k3k on that cluster. ",
		"extension install virtual-clusters --dry-run`",
		"app install k3k --cluster c-abc --namespace k3k-system --repo <repo> --chart k3k --dry-run`",
	} {
		assert.Contains(t, e.Message, want)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, r := range requests {
		assert.False(t, strings.HasPrefix(r, "DELETE "), "no delete is sent: %s", r)
	}
	assert.Equal(t, []string{"GET /k8s/clusters/c-abc/apis"}, hostRequests, "the command reads the API groups of the host and sends nothing after")
}

// runVirtualClusterPolicyCommand runs the CLI against a host cluster that
// serves k3k.io only when hostServes is set, with a stored token, and returns
// the exit status, the code and message of the error envelope on standard
// error and the requests that reached the policy path of the host cluster.
func runVirtualClusterPolicyCommand(t *testing.T, hostServes bool, argv []string) (status int, code, message string, policyRequests []string) {
	t.Helper()
	keyring.MockInit()
	var mu sync.Mutex
	srv := k3kRecordedDiscoveryServer(t, hostServes, func(r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/k8s/clusters/c-abc/apis/k3k.io/v1beta1/virtualclusterpolicies") {
			mu.Lock()
			defer mu.Unlock()
			policyRequests = append(policyRequests, r.Method+" "+r.URL.Path)
		}
	})
	cfgDir, home := t.TempDir(), t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("KUBECONFIG", filepath.Join(home, "kubeconfig"))
	t.Setenv(config.EnvCredentialStore, "file")
	t.Setenv(config.EnvURL, "")
	t.Setenv(config.EnvToken, "")
	cfg := &config.Config{CredentialStore: "file", DefaultProfile: "x", Profiles: map[string]config.Server{"x": {URL: srv.URL, CA: string(pemFromServer(t, srv))}}}
	cfg.SetPath(config.FilePath(cfgDir))
	require.NoError(t, cfg.Write())
	require.NoError(t, config.NewFileStore(cfgDir).SetToken(config.ServerRef{Name: "x", URL: srv.URL}, "u-owner:secret"))

	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	var out, errOut bytes.Buffer
	root.Writer, root.ErrWriter = &out, &errOut
	root.Reader = strings.NewReader("")
	CaptureArgv(argv)
	t.Cleanup(func() { CaptureArgv(nil) })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	runErr := root.Run(ctx, append([]string{"rancher"}, argv...))
	status = exitCodeOf(root, runErr)

	i := strings.Index(errOut.String(), "{")
	require.GreaterOrEqual(t, i, 0, "no JSON in %q (stdout %q)", errOut.String(), out.String())
	var env struct {
		Data struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(errOut.String()[i:]), &env), errOut.String())
	mu.Lock()
	defer mu.Unlock()
	return status, env.Data.Error.Code, env.Data.Error.Message, slices.Clone(policyRequests)
}

// TestVirtualClusterPolicyCommandsOnAHostWithoutK3kAreUnsupported asserts,
// through the real CLI, that get, patch and delete of a virtual-cluster-policy
// and create resource of a policy manifest on a host cluster that does not
// serve k3k.io end with CAPABILITY_UNSUPPORTED and send no request to the
// policy path, and that on a host that serves it the request reaches that path.
func TestVirtualClusterPolicyCommandsOnAHostWithoutK3kAreUnsupported(t *testing.T) {
	manifest := filepath.Join(t.TempDir(), "policy.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte("apiVersion: k3k.io/v1beta1\nkind: VirtualClusterPolicy\nmetadata:\n  name: p1\nspec:\n  allowedMode: virtual\n"), 0o600))
	commands := []struct {
		name string
		argv []string
	}{
		{"get", []string{"get", "virtual-cluster-policy", "p1", "--cluster", "prod", "-o", "json"}},
		{"patch", []string{"patch", "virtual-cluster-policy", "p1", "--cluster", "prod", "--patch", `[{"op":"add","path":"/metadata/labels","value":{"a":"b"}}]`, "--dry-run", "-o", "json"}},
		{"delete", []string{"delete", "virtual-cluster-policy", "p1", "--cluster", "prod", "--dry-run", "-o", "json"}},
		{"create resource", []string{"create", "resource", "-f", manifest, "--cluster", "prod", "--dry-run", "-o", "json"}},
	}
	for _, c := range commands {
		t.Run("without k3k "+c.name, func(t *testing.T) {
			status, code, message, requests := runVirtualClusterPolicyCommand(t, false, c.argv)
			assert.Equal(t, 11, status)
			assert.Equal(t, "CAPABILITY_UNSUPPORTED", code)
			assert.Contains(t, message, "cluster c-abc has no k3k controller (the k3k.io API is not served)")
			assert.Empty(t, requests)
		})
		t.Run("with k3k "+c.name, func(t *testing.T) {
			_, code, _, requests := runVirtualClusterPolicyCommand(t, true, c.argv)
			assert.NotEqual(t, "CAPABILITY_UNSUPPORTED", code)
			assert.NotEmpty(t, requests, "the request reaches the policy path")
			if c.name != "create resource" {
				assert.Equal(t, "NOT_FOUND", code)
			}
		})
	}
}
