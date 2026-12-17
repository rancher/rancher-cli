package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// TestCreateK3kClusterOnAHostWithoutK3kIsUnsupported asserts, through the real
// CLI, that create k3k-cluster on a cluster whose Kubernetes API does not
// serve k3k.io fails with CAPABILITY_UNSUPPORTED at exit 11, with the cluster
// id in the message and in both install commands, with no hint, and that the
// command sends no request to the cluster after reading its API groups.
func TestCreateK3kClusterOnAHostWithoutK3kIsUnsupported(t *testing.T) {
	keyring.MockInit()
	const bearer = "u-owner:secret"
	var mu sync.Mutex
	var hostRequests []string
	record := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/k8s/clusters/") {
			hostRequests = append(hostRequests, r.Method+" "+r.URL.Path)
		}
	}
	groups := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/k8s/clusters/c-abc/apis" {
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"apps","versions":[{"groupVersion":"apps/v1","version":"v1"}]}]}`))
			return
		}
		http.NotFound(w, r)
	})
	f := testrancher.New(testrancher.Options{
		SeedToken: bearer,
		ClusterVisibility: func(b string) ([]testrancher.ClusterFixture, bool) {
			return []testrancher.ClusterFixture{{ID: "c-abc", DisplayName: "prod"}}, b == bearer
		},
		RequestHook: record,
		Fallthrough: groups,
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
	argv := []string{"create", "k3k-cluster", "vc1", "--cluster", "prod", "--namespace", "team-a", "--dry-run", "-o", "json"}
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
				Hint    string `json:"hint"`
				Details struct {
					Feature string `json:"feature"`
				} `json:"details"`
			} `json:"error"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(errOut.String()[i:]), &env), errOut.String())
	e := env.Data.Error
	assert.Equal(t, 11, status)
	assert.Equal(t, "CAPABILITY_UNSUPPORTED", e.Code)
	assert.Equal(t, "clusters", e.Details.Feature)
	assert.Empty(t, e.Hint)
	for _, want := range []string{
		"cluster c-abc has no k3k controller (the k3k.io API is not served); install k3k on that cluster. ",
		"On Rancher Prime, with the SUSE Virtual Clusters extension installed, use the Install K3K button on the Virtual Clusters page of the cluster",
		"To install the extension, run `",
		"extension add-repository rancher-ui-plugins --dry-run`",
		"(skip it when the repository is added) and add --apply after reading the preview, then run `",
		"extension install virtual-clusters --dry-run` and add --apply after reading the preview. ",
		"create namespace k3k-system --cluster c-abc --dry-run`",
		"(skip it when the namespace k3k-system exists) and add --apply after reading the preview, then run `",
		"--dry-run` and add --apply after reading the preview, where <repo>",
		"app install k3k --cluster c-abc --namespace k3k-system --repo <repo> --chart k3k --dry-run`",
		"where <repo> is a ClusterRepo that offers the k3k chart",
	} {
		assert.Contains(t, e.Message, want)
	}
	assert.NotContains(t, e.Message, "<cluster>")

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"GET /k8s/clusters/c-abc/apis"}, hostRequests, "the command reads the API groups of the cluster and sends nothing after")
}
