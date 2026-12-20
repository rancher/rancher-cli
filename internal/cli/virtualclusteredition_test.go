package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// editionRefusal is the error envelope of a refused command, with the
// retryable flag and the keys of its details.
type editionRefusal struct {
	Data struct {
		Error struct {
			Code      string          `json:"code"`
			Message   string          `json:"message"`
			Hint      string          `json:"hint"`
			Retryable bool            `json:"retryable"`
			Details   json.RawMessage `json:"details"`
		} `json:"error"`
	} `json:"data"`
}

// editionServer serves /rancherversion with status and body, the
// oidc-provider Feature of a community server, and records every other path
// it is sent.
func editionServer(t *testing.T, status int, body string) (*httptest.Server, func() []string) {
	t.Helper()
	srv, other, _ := editionServerCounted(t, status, body)
	return srv, other
}

// editionServerCounted is editionServer with the number of requests the
// server was sent for a path, the two that it serves included.
func editionServerCounted(t *testing.T, status int, body string) (*httptest.Server, func() []string, func(path string) int) {
	t.Helper()
	var mu sync.Mutex
	var other []string
	counts := map[string]int{}
	count := func(path string) {
		mu.Lock()
		counts[path]++
		mu.Unlock()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/rancherversion", func(w http.ResponseWriter, _ *http.Request) {
		count("/rancherversion")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	mux.HandleFunc("/k8s/clusters/local/apis/management.cattle.io/v3/features/oidc-provider", func(w http.ResponseWriter, r *http.Request) {
		count(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(oidcFeatureObj(true, false)))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		other = append(other, r.Method+" "+r.URL.Path)
		counts[r.URL.Path]++
		mu.Unlock()
		http.NotFound(w, r)
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), other...)
		}, func(path string) int {
			mu.Lock()
			defer mu.Unlock()
			return counts[path]
		}
}

func decodeRefusal(t *testing.T, stdout, stderr []byte) editionRefusal {
	t.Helper()
	body := stderr
	if len(body) == 0 {
		body = stdout
	}
	var env editionRefusal
	require.NoError(t, json.Unmarshal(body, &env), "response: %s", body)
	return env
}

// TestTheVirtualClusterCommandsAreRefusedAsEveryPrimeCommandIs asserts that,
// on a community server, create virtual-cluster (with and without
// --from-k3k-cluster) and delete virtual-cluster end with PRIME_REQUIRED in
// the shape of the refusal of a command whose kind needs Rancher Prime (get
// oidcclient): the message "<command> requires Rancher Prime; the connected
// server does not have Rancher Prime; <learn-more link>", the details keys
// feature and server, no hint and no other command in the message; and that
// the server is sent no request but the edition read.
func TestTheVirtualClusterCommandsAreRefusedAsEveryPrimeCommandIs(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	srv, other := editionServer(t, http.StatusOK, `{"Version":"v2.16.0","RancherPrime":"false"}`)
	dir := grConfigDir(t, srv)

	stdout, stderr, err := grRun(t, root, dir, "get", "oidcclient", "-o", "json")
	require.Error(t, err)
	want := decodeRefusal(t, stdout, stderr)
	require.Equal(t, clierr.CodePrimeRequired, want.Data.Error.Code)
	var wantKeys map[string]any
	require.NoError(t, json.Unmarshal(want.Data.Error.Details, &wantKeys))

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"create virtual-cluster", []string{"create", "virtual-cluster", "vc1", "--cluster", "c-abc", "--namespace", "team-a", "--mode", "virtual", "--tls-san", "a.example.com", "--dry-run", "-o", "json"}},
		{"create virtual-cluster", []string{"create", "virtual-cluster", "vc1", "--cluster", "c-abc", "--from-k3k-cluster", "team-a/vc1", "--dry-run", "-o", "json"}},
		{"delete virtual-cluster", []string{"delete", "virtual-cluster", "vc1", "--dry-run", "-o", "json"}},
	} {
		stdout, stderr, err := grRun(t, root, dir, tc.args...)
		require.Error(t, err, "%v", tc.args)
		got := decodeRefusal(t, stdout, stderr)
		assert.Equal(t, clierr.CodePrimeRequired, got.Data.Error.Code, "%v", tc.args)
		assert.Equal(t, tc.name+" requires Rancher Prime; the connected server does not have Rancher Prime; "+clierr.LearnMorePrimeURL,
			got.Data.Error.Message, "%v", tc.args)
		assert.Equal(t, strings.Replace(want.Data.Error.Message, "get oidcclient", tc.name, 1), got.Data.Error.Message,
			"the message of get oidcclient's refusal with the command name: %v", tc.args)
		assert.Empty(t, got.Data.Error.Hint, "no hint: %v", tc.args)
		assert.NotContains(t, got.Data.Error.Message, "k3k-cluster", "%v", tc.args)
		assert.NotContains(t, got.Data.Error.Message, "provisioning-cluster", "%v", tc.args)
		var keys map[string]any
		require.NoError(t, json.Unmarshal(got.Data.Error.Details, &keys))
		assert.Equal(t, "virtual-clusters", keys["feature"], "%v", tc.args)
		assert.Equal(t, srv.URL, keys["server"], "%v", tc.args)
		for k := range wantKeys {
			assert.Contains(t, keys, k, "the details keys of get oidcclient's refusal: %v", tc.args)
		}
		assert.Len(t, keys, len(wantKeys), "%v", tc.args)
	}
	assert.Empty(t, other(), "no request but the edition read and the Feature of get oidcclient")
}

// TestTheEditionGateReadsTheVersionOnceAndNoFeature asserts that each run of
// create virtual-cluster (with and without --from-k3k-cluster) and delete
// virtual-cluster sends /rancherversion once, on a server that is not Rancher
// Prime (the refusal) and on one that is (the command goes on), and never
// reads a Feature for its gate.
func TestTheEditionGateReadsTheVersionOnceAndNoFeature(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	for _, prime := range []string{"false", "true"} {
		srv, other, count := editionServerCounted(t, http.StatusOK, `{"Version":"v2.16.0","RancherPrime":"`+prime+`"}`)
		dir := grConfigDir(t, srv)
		for _, args := range [][]string{
			{"create", "virtual-cluster", "vc1", "--cluster", "c-abc", "--namespace", "team-a", "--dry-run", "-o", "json"},
			{"create", "virtual-cluster", "vc1", "--cluster", "c-abc", "--from-k3k-cluster", "team-a/vc1", "--dry-run", "-o", "json"},
			{"delete", "virtual-cluster", "vc1", "--dry-run", "-o", "json"},
		} {
			before := count("/rancherversion")
			root, err := BuildRoot("v-test")
			require.NoError(t, err)
			_, _, _ = grRun(t, root, dir, args...)
			assert.Equal(t, 1, count("/rancherversion")-before, "one read of the version: RancherPrime %s, %v", prime, args)
		}
		assert.Zero(t, count("/k8s/clusters/local/apis/management.cattle.io/v3/features/oidc-provider"), "no Feature is read for the gate: RancherPrime %s", prime)
		for _, r := range other() {
			assert.NotContains(t, r, "/features/", "no Feature is read for the gate: RancherPrime %s", prime)
		}
	}
}

// TestTheEditionReadOfAServerErrorIsRetryable asserts, through the CLI's
// capability checker, that a 503 from /rancherversion refuses create
// virtual-cluster with GENERIC, retryable, the read's error in the message
// and no hint, before any other request.
func TestTheEditionReadOfAServerErrorIsRetryable(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	srv, other := editionServer(t, http.StatusServiceUnavailable, `{"message":"unavailable"}`)
	dir := grConfigDir(t, srv)
	stdout, stderr, err := grRun(t, root, dir, "create", "virtual-cluster", "vc1", "--cluster", "c-abc", "--namespace", "team-a", "--dry-run", "-o", "json")
	require.Error(t, err)
	got := decodeRefusal(t, stdout, stderr)
	assert.Equal(t, clierr.CodeGeneric, got.Data.Error.Code)
	assert.True(t, got.Data.Error.Retryable, "a 5xx of the edition read is retryable")
	assert.Contains(t, got.Data.Error.Message, "the edition of this server could not be read (")
	assert.Contains(t, got.Data.Error.Message, "/rancherversion: the server is currently unable to handle the request")
	assert.Contains(t, got.Data.Error.Message, "create virtual-cluster requires Rancher Prime; "+clierr.LearnMorePrimeURL)
	assert.Empty(t, got.Data.Error.Hint)
	assert.Empty(t, other(), "no request but the edition read")
}
