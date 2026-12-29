package kubeconfig

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/rancher/rancher-cli/internal/ui"
)

// stubFactory is a minimal engine.ClusterClientFactory and
// engine.RootClientFactory for kubeconfig tests: ResolveCluster answers from
// resolved, Cluster hands out a stub local client whose management objects
// are objects, and Root hands out a stub root client that serves the
// management cluster from objects too (a cluster with the endpoint off is
// synthesized for any id not present, so the proxy-only tests need no
// fixtures).
type stubFactory struct {
	resolved   map[string]string
	resolveErr error
	objects    map[string]*unstructured.Unstructured
	lists      map[string]*unstructured.UnstructuredList
	// getErrs fails the GET of the named object with its error.
	getErrs map[string]error
	// rootErrs fails the root read of the named management cluster with its
	// error.
	rootErrs map[string]error
	// collections are the items of the Steve collections the root client
	// serves, by path; rootReads, when set, records every path it is asked
	// for.
	collections map[string][]map[string]any
	rootReads   *pathLog
	// pathErrs fails the root read of a path with its error.
	pathErrs map[string]error
	// listErrs fails the LIST of "resource|ns" with its error.
	listErrs map[string]error
	// identity is the Rancher user the token read of a run with no profile
	// answers, stubTokenUser when empty; identityErr fails that read, and
	// identityReads, when set, counts the reads.
	identity      string
	identityErr   error
	identityReads *atomic.Int32
}

// pathLog records the paths of the requests of a root client, in order.
type pathLog struct {
	mu    sync.Mutex
	paths []string
}

func (l *pathLog) add(path string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.paths = append(l.paths, path)
}

func (l *pathLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.paths)
}

// stubTokenUser is the user a stubFactory's token read answers by default.
const stubTokenUser = "u-env"

// newTestCommand builds the kubeconfig command with f serving both the
// local cluster client and the root client, and the token read: no test
// reaches the server's identity endpoint.
func newTestCommand(dir string, store config.CredStore, f stubFactory) runtime.Command {
	c := NewCommand(dir, store, f, f).(*kubeconfigCmd)
	c.identity = f.readIdentity
	return c
}

func (f stubFactory) readIdentity(context.Context, config.Effective) (string, error) {
	if f.identityReads != nil {
		f.identityReads.Add(1)
	}
	if f.identityErr != nil {
		return "", f.identityErr
	}
	return cmp.Or(f.identity, stubTokenUser), nil
}

func (f stubFactory) Root() (engine.RootClient, error) { return stubRoot{f: f}, nil }

var _ engine.RootClientFactory = stubFactory{}

// stubRoot is the root client of a stubFactory: GetJSON answers the steve
// read of one management cluster, /v1/management.cattle.io.clusters/<id>,
// from objects (a cluster absent from objects is synthesized with the
// endpoint off) and fails it with rootErrs; a Steve collection of
// collections is served by its path, and any other path is a 404.
type stubRoot struct{ f stubFactory }

func (r stubRoot) GetJSON(_ context.Context, path string) ([]byte, error) {
	if r.f.rootReads != nil {
		r.f.rootReads.add(path)
	}
	if err, ok := r.f.pathErrs[path]; ok {
		return nil, err
	}
	if items, ok := r.f.collections[path]; ok {
		return collectionBody(items)
	}
	id, ok := strings.CutPrefix(path, "/v1/"+steve.ClustersType+"/")
	if !ok {
		return nil, clierr.New(clierr.CodeNotFound, path+" not found").WithCause(clierr.ResponseError(http.MethodGet, 404, nil))
	}
	if err, ok := r.f.rootErrs[id]; ok {
		return nil, err
	}
	obj, ok := r.f.objects[id]
	if !ok {
		obj = &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": id}, "spec": map[string]any{}}}
	}
	return json.Marshal(obj.Object)
}

func (f stubFactory) Cluster(context.Context, string) (engine.ClusterClient, error) {
	return &stubClusterClient{objects: f.objects, lists: f.lists, getErrs: f.getErrs, listErrs: f.listErrs}, nil
}
func (f stubFactory) ResolveCluster(_ context.Context, nameOrID string) (string, error) {
	if f.resolveErr != nil {
		return "", f.resolveErr
	}
	if id, ok := f.resolved[nameOrID]; ok {
		return id, nil
	}
	return nameOrID, nil
}

var _ engine.ClusterClientFactory = stubFactory{}

// stubClusterClient answers GET from objects ("name" or "ns/name") and LIST
// from lists ("resource|ns"), and fails a LIST with listErrs.
type stubClusterClient struct {
	objects  map[string]*unstructured.Unstructured
	lists    map[string]*unstructured.UnstructuredList
	getErrs  map[string]error
	listErrs map[string]error
}

func (c *stubClusterClient) Get(_ context.Context, _ schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	key := name
	if ns != "" {
		key = ns + "/" + name
	}
	if err, ok := c.getErrs[key]; ok {
		return nil, err
	}
	if obj, ok := c.objects[key]; ok {
		return obj, nil
	}
	return nil, clierr.New(clierr.CodeNotFound, key+" not found")
}

func (c *stubClusterClient) List(_ context.Context, gvr schema.GroupVersionResource, ns, _ string) (*unstructured.UnstructuredList, error) {
	if err, ok := c.listErrs[gvr.Resource+"|"+ns]; ok {
		return nil, err
	}
	if l, ok := c.lists[gvr.Resource+"|"+ns]; ok {
		return l, nil
	}
	return &unstructured.UnstructuredList{}, nil
}

func (c *stubClusterClient) Create(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, errors.New("unreachable")
}
func (c *stubClusterClient) Update(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, errors.New("unreachable")
}
func (c *stubClusterClient) Delete(context.Context, schema.GroupVersionResource, string, string, string, bool) error {
	return errors.New("unreachable")
}
func (c *stubClusterClient) Logs(context.Context, string, string, engine.LogOptions) (string, error) {
	return "", errors.New("unreachable")
}
func (c *stubClusterClient) PostReview(context.Context, engine.ReviewRequest) (engine.ReviewResponse, error) {
	return engine.ReviewResponse{}, errors.New("unreachable")
}
func (c *stubClusterClient) ServerResources(context.Context) ([]engine.APIResource, error) {
	return nil, errors.New("unreachable")
}

// aceObjects builds the management objects of a cluster with the endpoint
// on and the feature on: an fqdn cluster when fqdn is set, else a cluster
// with status.caCert and the given management nodes in its namespace.
func aceObjects(id, fqdn string, caPEM []byte, nodes ...unstructured.Unstructured) (map[string]*unstructured.Unstructured, map[string]*unstructured.UnstructuredList) {
	endpoint := map[string]any{"enabled": true}
	cluster := map[string]any{"metadata": map[string]any{"name": id}, "spec": map[string]any{"localClusterAuthEndpoint": endpoint}}
	if fqdn != "" {
		endpoint["fqdn"] = fqdn
		endpoint["caCerts"] = string(caPEM)
	} else {
		cluster["status"] = map[string]any{"caCert": base64.StdEncoding.EncodeToString(caPEM)}
	}
	objects := map[string]*unstructured.Unstructured{
		id:                         {Object: cluster},
		"multi-cluster-management": {Object: map[string]any{"metadata": map[string]any{"name": "multi-cluster-management"}, "spec": map[string]any{"value": true}}},
	}
	lists := map[string]*unstructured.UnstructuredList{"nodes|" + id: {Items: nodes}}
	return objects, lists
}

// controlPlaneNode builds a management control-plane node with one
// InternalIP and the given Ready condition.
func controlPlaneNode(name, hostname, ip string, ready bool) unstructured.Unstructured {
	status := "False"
	if ready {
		status = "True"
	}
	return unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name},
		"spec":     map[string]any{"controlPlane": true, "requestedHostname": hostname},
		"status": map[string]any{"internalNodeStatus": map[string]any{
			"addresses":  []any{map[string]any{"type": "InternalIP", "address": ip}},
			"conditions": []any{map[string]any{"type": "Ready", "status": status}},
		}},
	}}
}

// testCAPEM is a self-signed certificate for the direct entries' CA fields.
func testCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ace-ca"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// loadKubeconfig decodes the command's output the way kubectl would.
func loadKubeconfig(t *testing.T, res runtime.Result) *clientcmdapi.Config {
	t.Helper()
	kc, err := clientcmd.Load(res.RawBytes)
	require.NoError(t, err)
	return kc
}

// loggedInOwner is the owner writeLoggedIn records for prod's login.
const loggedInOwner = "u-test"

// writeLoggedIn stores a login for "prod" in dir's file store, recording
// its owner as a login does, so the exec plugin's lookup answers with the
// session's own entry, the exec entry names that owner with --user-id,
// and the command prints no notice about which login kubectl uses.
func writeLoggedIn(t *testing.T, dir string) {
	t.Helper()
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	s := cfg.Entry("prod")
	s.User = config.UserByID(loggedInOwner)
	cmdtest.SetEntry(cfg, "prod", s)
	require.NoError(t, cfg.Write())
	require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "prod", URL: "https://r.example.com"}, "tok"))
}

// assertOnlyMachineNotice asserts the prompter printed the line naming
// what the file records of this machine, and nothing else.
func assertOnlyMachineNotice(t *testing.T, notices, dir string) {
	t.Helper()
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, machineNotice(config.CanonicalDir(dir), recordedStore(cfg), "rancher", false).Marked()+"\n", notices)
}

// writeTestConfig writes a config.yaml with server "prod" -> https://r.example.com
// (optionally with a CA) and current server set to "prod".
func writeTestConfig(t *testing.T, ca string) string {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		DefaultProfile: "prod",
		Profiles:       map[string]config.Server{"prod": {URL: "https://r.example.com", CA: ca, User: config.UserByID(loggedInOwner)}},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	return dir
}

func TestKubeconfigEmitsExecSection(t *testing.T) {
	t.Parallel()
	caPEM := "-----BEGIN CERTIFICATE-----\nabc\n-----END CERTIFICATE-----\n"
	dir := writeTestConfig(t, caPEM)
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{resolved: map[string]string{"webprod": "c-abc"}})
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "webprod"}}, nil)
	require.NoError(t, err)
	require.NotNil(t, res.RawBytes)

	cfg, err := clientcmd.Load(res.RawBytes) // NEVER string-match the YAML
	require.NoError(t, err)
	cluster := cfg.Clusters["prod-c-abc"]
	require.NotNil(t, cluster)
	assert.Equal(t, "https://r.example.com/k8s/clusters/c-abc", cluster.Server)
	assert.NotEmpty(t, cluster.CertificateAuthorityData)
	user := cfg.AuthInfos["prod-c-abc"]
	require.NotNil(t, user)
	require.NotNil(t, user.Exec)
	assert.Equal(t, "client.authentication.k8s.io/v1beta1", user.Exec.APIVersion)
	assert.Equal(t, "rancher", user.Exec.Command)
	assert.Equal(t, []string{
		"auth", "get-token", "--server", "https://r.example.com", "--cluster", "c-abc", "--name", "prod-c-abc",
		"--user-id", loggedInOwner, "--cacert", caPEM,
	}, user.Exec.Args)
	assert.Equal(t, "prod-c-abc", cfg.CurrentContext)
	// The directory and the store variable, in that order; the store
	// variable's value per declaration and session is asserted by
	// TestKubeconfigRecordsTheDirectoryAndTheStoreVariable.
	require.Len(t, user.Exec.Env, 2)
	assert.Equal(t, clientcmdapi.ExecEnvVar{Name: config.EnvConfigDir, Value: config.CanonicalDir(dir)}, user.Exec.Env[0])
	assert.Equal(t, config.EnvCredentialStore, user.Exec.Env[1].Name)
	assert.Equal(t, "install the rancher CLI: https://github.com/rancher/rancher-cli", user.Exec.InstallHint)
}

func TestKubeconfigExecArgsOmitCacertWhenNoCA(t *testing.T) {
	t.Parallel()
	dir := writeTestConfig(t, "")
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-ctx"}}, nil)
	require.NoError(t, err)
	cfg, err := clientcmd.Load(res.RawBytes)
	require.NoError(t, err)
	user := cfg.AuthInfos["prod-c-ctx"]
	require.NotNil(t, user)
	require.NotNil(t, user.Exec)
	assert.NotContains(t, user.Exec.Args, "--cacert")
}

// TestKubeconfigRequiresClusterFlag asserts a direct call of Execute with no
// --cluster, which bypasses the pipeline (it refuses a missing required flag
// first), is refused with the shared text and the hint that lists clusters.
func TestKubeconfigRequiresClusterFlag(t *testing.T) {
	t.Parallel()
	dir := writeTestConfig(t, "")
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	_, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{}, nil)
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, ce.Message, "--cluster is required")
	assert.Equal(t, clierr.Rancher+" access clusters", ce.Hint)
}

// A RANCHER_CLI_URL override of a stored context's server must not pair the
// NEW url with the STORED server's CA and entry name.
// Overriding only RANCHER_CLI_URL against a stored context must fall back to
// RANCHER_CLI_CACERT (or none) and a host-derived name - never a stored CA
// against a URL it was never issued for.
func TestKubeconfigEnvURLOverrideDropsStoredCAAndName(t *testing.T) {
	prodCA := "-----BEGIN CERTIFICATE-----\nprod\n-----END CERTIFICATE-----\n"
	dir := writeTestConfig(t, prodCA) // stored "prod" -> https://r.example.com, CA=prodCA
	t.Setenv("RANCHER_CLI_URL", "https://staging.example.com")

	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-ctx"}}, nil)
	require.NoError(t, err)

	kc, err := clientcmd.Load(res.RawBytes)
	require.NoError(t, err)
	cluster := kc.Clusters["staging.example.com-c-ctx"]
	require.NotNil(t, cluster, "entry name must derive from the override host, not the stored server name, got %v", kc.Clusters)
	assert.Equal(t, "https://staging.example.com/k8s/clusters/c-ctx", cluster.Server)
	assert.Empty(t, cluster.CertificateAuthorityData, "must never pair the stored CA with a different server's URL")
	assert.Equal(t, "staging.example.com-c-ctx", kc.CurrentContext)
}

// The env override matching the stored server's own URL exactly is not a
// mismatch - the stored CA/name still apply.
func TestKubeconfigEnvURLMatchingStoredServerKeepsStoredCAAndName(t *testing.T) {
	prodCA := "-----BEGIN CERTIFICATE-----\nprod\n-----END CERTIFICATE-----\n"
	dir := writeTestConfig(t, prodCA) // stored "prod" -> https://r.example.com, CA=prodCA
	t.Setenv("RANCHER_CLI_URL", "https://r.example.com")

	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-ctx"}}, nil)
	require.NoError(t, err)

	kc, err := clientcmd.Load(res.RawBytes)
	require.NoError(t, err)
	cluster := kc.Clusters["prod-c-ctx"]
	require.NotNil(t, cluster, "got %v", kc.Clusters)
	assert.Equal(t, []byte(prodCA), cluster.CertificateAuthorityData, "same URL is not a mismatch - the stored CA still applies")
}

// kubeconfig resolves via Effective like every other command, so an env-only
// session (RANCHER_CLI_URL/RANCHER_CLI_CACERT, no stored context) works instead
// of failing with CONTEXT_NOT_SET. It synthesizes an entry name from the
// server host since no stored server name exists.
func TestKubeconfigEnvOnlySession(t *testing.T) {
	caPEM := "-----BEGIN CERTIFICATE-----\nabc\n-----END CERTIFICATE-----\n"
	t.Setenv("RANCHER_CLI_URL", "https://env.example.com")
	t.Setenv("RANCHER_CLI_CACERT", caPEM)
	dir := t.TempDir() // no config.yaml at all - no stored context, no stored server

	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	var notices bytes.Buffer
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-env"}}, ui.New(&notices, nil, true, false))
	require.NoError(t, err)
	// Nothing stored answers for the file: the notice names the ways to get
	// a login (the prompter here expands no remedy, so they read plain).
	assert.Contains(t, notices.String(), "no stored login in "+config.CanonicalDir(dir)+" answers for this kubeconfig")

	kc, err := clientcmd.Load(res.RawBytes)
	require.NoError(t, err)
	cluster := kc.Clusters["env.example.com-c-env"]
	require.NotNil(t, cluster, "entry name must synthesize from the server host, got %v", kc.Clusters)
	assert.Equal(t, "https://env.example.com/k8s/clusters/c-env", cluster.Server)
	assert.Equal(t, []byte(caPEM), cluster.CertificateAuthorityData, "RANCHER_CLI_CACERT must be baked in for an env-only session")
	assert.Equal(t, "env.example.com-c-env", kc.CurrentContext)
}

func TestKubeconfigWarnsOnHTTPServer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{
		DefaultProfile: "prod",
		Profiles:       map[string]config.Server{"prod": {URL: "http://r.example.com", User: config.UserByID(loggedInOwner)}},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())

	var errBuf bytes.Buffer
	p := ui.New(&errBuf, strings.NewReader(""), true, false)
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-ctx"}}, p)
	require.NoError(t, err)
	assert.Contains(t, errBuf.String(), "not https",
		"the non-https server notice must reach the prompter's stderr writer")

	kc, err := clientcmd.Load(res.RawBytes)
	require.NoError(t, err)
	assert.NotEmpty(t, kc.CurrentContext, "stdout must still be exactly the bare kubeconfig YAML")
}

// A server URL whose scheme is upper case keeps it as written through
// kube.BaseURL - the warning must still fire (case-insensitive, not-https
// rather than a literal "http://" match) instead of silently skipping it.
func TestKubeconfigWarnsOnUppercaseHTTPServer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{
		DefaultProfile: "prod",
		Profiles:       map[string]config.Server{"prod": {URL: "HTTP://foo.example.com/v3", User: config.UserByID(loggedInOwner)}},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())

	var errBuf bytes.Buffer
	p := ui.New(&errBuf, strings.NewReader(""), true, false)
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	_, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-ctx"}}, p)
	require.NoError(t, err)
	assert.Contains(t, errBuf.String(), "not https")
}

// TestKubeconfigRefusesAMalformedServerURL asserts that a current server
// entry whose URL does not parse is refused as VALIDATION, naming the entry
// and never the URL.
func TestKubeconfigRefusesAMalformedServerURL(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{
		DefaultProfile: "prod",
		Profiles:       map[string]config.Server{"prod": {URL: "HTTP://foo%zz.example.com/v3"}},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())

	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	_, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-ctx"}}, ui.Discard())
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, ce.Message, "the server URL in profile 'prod' cannot be used: ")
	assert.NotContains(t, ce.Message, "foo")
}

func TestKubeconfigNoWarningOnHTTPSServer(t *testing.T) {
	t.Parallel()
	dir := writeTestConfig(t, "")
	writeLoggedIn(t, dir)
	var errBuf bytes.Buffer
	p := ui.New(&errBuf, strings.NewReader(""), true, false)
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	_, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-ctx"}}, p)
	require.NoError(t, err)
	assertOnlyMachineNotice(t, errBuf.String(), dir)
}

func TestKubeconfigOmitsCADataWhenUnconfigured(t *testing.T) {
	t.Parallel()
	dir := writeTestConfig(t, "")
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-ctx"}}, nil)
	require.NoError(t, err)
	cfg, err := clientcmd.Load(res.RawBytes)
	require.NoError(t, err)
	cluster := cfg.Clusters["prod-c-ctx"]
	require.NotNil(t, cluster)
	assert.Empty(t, cluster.CertificateAuthorityData)
	assert.False(t, cluster.InsecureSkipTLSVerify)
}

func (f stubFactory) ImpersonatedCluster(ctx context.Context, id string, _ engine.Impersonation) (engine.ClusterClient, error) {
	return f.Cluster(ctx, id)
}

// TestKubeconfigDirectFQDNContextIsCurrent asserts the fqdn direct context:
// one extra cluster and context named <profile>-fqdn with the endpoint's CA,
// current, sharing the one exec user entry, and provideClusterInfo set.
func TestKubeconfigDirectFQDNContextIsCurrent(t *testing.T) {
	t.Parallel()
	dir := writeTestConfig(t, "")
	writeLoggedIn(t, dir)
	ca := testCAPEM(t)
	objects, lists := aceObjects("c-abc", "ace.example.test", ca)
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{resolved: map[string]string{"webprod": "c-abc"}, objects: objects, lists: lists})
	var notices bytes.Buffer
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "webprod"}}, ui.New(&notices, nil, true, false))
	require.NoError(t, err)
	kc := loadKubeconfig(t, res)
	require.Len(t, kc.AuthInfos, 1, "one exec user entry shared by every context")
	require.Contains(t, kc.Clusters, "prod-c-abc-fqdn")
	assert.Equal(t, "https://ace.example.test", kc.Clusters["prod-c-abc-fqdn"].Server)
	assert.Equal(t, ca, kc.Clusters["prod-c-abc-fqdn"].CertificateAuthorityData)
	assert.Equal(t, "prod-c-abc", kc.Contexts["prod-c-abc-fqdn"].AuthInfo)
	assert.Equal(t, "prod-c-abc-fqdn", kc.CurrentContext)
	assert.True(t, kc.AuthInfos["prod-c-abc"].Exec.ProvideClusterInfo)
	assert.Equal(t, "https://r.example.com/k8s/clusters/c-abc", kc.Clusters["prod-c-abc"].Server, "the proxy context is still present")
	assertOnlyMachineNotice(t, notices.String(), dir)
}

// TestKubeconfigDirectNodeContexts asserts one context per control-plane
// node, the first Ready node current, the decoded status CA on each, and
// the proxy staying current when no node is Ready.
func TestKubeconfigDirectNodeContexts(t *testing.T) {
	t.Parallel()
	ca := testCAPEM(t)
	t.Run("first ready node is current", func(t *testing.T) {
		t.Parallel()
		dir := writeTestConfig(t, "")
		objects, lists := aceObjects("c-abc", "", ca,
			controlPlaneNode("m-1", "c-abc-cp1", "10.0.0.1", false),
			controlPlaneNode("m-2", "c-abc-cp2", "10.0.0.2", true))
		cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{objects: objects, lists: lists})
		res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-abc"}}, ui.New(&bytes.Buffer{}, nil, true, false))
		require.NoError(t, err)
		kc := loadKubeconfig(t, res)
		require.Len(t, kc.Contexts, 3)
		assert.Equal(t, "https://10.0.0.1:6443", kc.Clusters["prod-c-abc-cp1"].Server)
		assert.Equal(t, ca, kc.Clusters["prod-c-abc-cp2"].CertificateAuthorityData)
		assert.Equal(t, "prod-c-abc-cp2", kc.CurrentContext)
		for name, c := range kc.Contexts {
			assert.Equal(t, "prod-c-abc", c.AuthInfo, name)
		}
		assert.True(t, kc.AuthInfos["prod-c-abc"].Exec.ProvideClusterInfo)
	})
	t.Run("no ready node keeps the proxy current", func(t *testing.T) {
		t.Parallel()
		dir := writeTestConfig(t, "")
		objects, lists := aceObjects("c-abc", "", ca, controlPlaneNode("m-1", "c-abc-cp1", "10.0.0.1", false))
		cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{objects: objects, lists: lists})
		res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-abc"}}, ui.New(&bytes.Buffer{}, nil, true, false))
		require.NoError(t, err)
		kc := loadKubeconfig(t, res)
		require.Len(t, kc.Contexts, 2)
		assert.Equal(t, "prod-c-abc", kc.CurrentContext)
		assert.True(t, kc.AuthInfos["prod-c-abc"].Exec.ProvideClusterInfo, "a direct context exists even though the proxy stays current")
	})
}

// TestKubeconfigDirectContextsWithoutLocalClusterAccess asserts a caller
// whose Kubernetes reads of the Feature and the management nodes through the
// local cluster respond with 403 and no reason gets, from the Steve API, the
// file that an administrator gets: the proxy context, one context per
// control-plane node in the order of the node names, the first Ready node
// current, provideClusterInfo set and no omission notice. The administrator's
// run sends no Steve request but the cluster's.
func TestKubeconfigDirectContextsWithoutLocalClusterAccess(t *testing.T) {
	t.Parallel()
	ca := testCAPEM(t)
	nodes := []unstructured.Unstructured{
		controlPlaneNode("m-2", "c-abc-cp2", "10.0.0.2", true),
		controlPlaneNode("m-1", "c-abc-cp1", "10.0.0.1", false),
	}
	objects, lists := aceObjects("c-abc", "", ca, nodes...)
	clusterReads := []string{"/v1/management.cattle.io.clusters/c-abc"}
	run := func(t *testing.T, f stubFactory) (*clientcmdapi.Config, string) {
		t.Helper()
		dir := writeTestConfig(t, "")
		cmd := newTestCommand(dir, config.NewFileStore(dir), f)
		var notices bytes.Buffer
		res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-abc"}}, ui.New(&notices, nil, true, false))
		require.NoError(t, err)
		return loadKubeconfig(t, res), notices.String()
	}

	adminReads := &pathLog{}
	admin, adminNotices := run(t, stubFactory{objects: objects, lists: lists, rootReads: adminReads})
	assert.Equal(t, clusterReads, adminReads.all(), "an administrator reads only the cluster through Steve")
	assert.NotContains(t, adminNotices, "direct endpoint contexts omitted")

	callerReads := &pathLog{}
	caller, callerNotices := run(t, stubFactory{
		objects: objects, lists: lists, rootReads: callerReads,
		getErrs:  map[string]error{mcmFeature: proxyRefusal("get", "features", mcmFeature)},
		listErrs: map[string]error{"nodes|c-abc": proxyRefusal("list", "nodes", "")},
		collections: map[string][]map[string]any{
			"/v1/management.cattle.io.features":    {steveFeatureItem("other", false), steveFeatureItem(mcmFeature, true)},
			"/v1/management.cattle.io.nodes/c-abc": steveNodeItems("c-abc", nodes...),
		},
	})
	assert.Equal(t, append(slices.Clone(clusterReads), "/v1/management.cattle.io.features", "/v1/management.cattle.io.nodes/c-abc"), callerReads.all())
	assert.NotContains(t, callerNotices, "direct endpoint contexts omitted")

	require.Len(t, caller.Contexts, 3)
	assert.Equal(t, "https://10.0.0.1:6443", caller.Clusters["prod-c-abc-cp1"].Server)
	assert.Equal(t, "https://10.0.0.2:6443", caller.Clusters["prod-c-abc-cp2"].Server)
	assert.Equal(t, ca, caller.Clusters["prod-c-abc-cp2"].CertificateAuthorityData)
	assert.Equal(t, "prod-c-abc-cp2", caller.CurrentContext, "the first Ready node is current")
	assert.True(t, caller.AuthInfos["prod-c-abc"].Exec.ProvideClusterInfo)
	assert.Equal(t, admin.Clusters, caller.Clusters)
	assert.Equal(t, admin.Contexts, caller.Contexts)
	assert.Equal(t, admin.CurrentContext, caller.CurrentContext)
}

// TestKubeconfigDirectSteveCredentialRefusedIsAnError asserts that a 401 of
// the Steve API after a Kubernetes 403 without a Status, at the read of the
// feature and at the read of the nodes, ends the command with AUTH (exit 3)
// and no file.
func TestKubeconfigDirectSteveCredentialRefusedIsAnError(t *testing.T) {
	t.Parallel()
	ca := testCAPEM(t)
	objects, lists := aceObjects("c-abc", "", ca, controlPlaneNode("m-1", "c-abc-cp1", "10.0.0.1", true))
	const (
		steveFeaturesPath = "/v1/management.cattle.io.features"
		steveNodesPath    = "/v1/management.cattle.io.nodes/c-abc"
	)
	for name, tc := range map[string]struct {
		factory func() stubFactory
		want    []string
	}{
		"feature read": {
			factory: func() stubFactory {
				return stubFactory{
					getErrs:  map[string]error{mcmFeature: proxyRefusal("get", "features", mcmFeature)},
					pathErrs: map[string]error{steveFeaturesPath: steveFailure(steveFeaturesPath, http.StatusUnauthorized)},
				}
			},
			want: []string{"/v1/management.cattle.io.clusters/c-abc", steveFeaturesPath},
		},
		"node read": {
			factory: func() stubFactory {
				return stubFactory{
					listErrs: map[string]error{"nodes|c-abc": proxyRefusal("list", "nodes", "")},
					pathErrs: map[string]error{steveNodesPath: steveFailure(steveNodesPath, http.StatusUnauthorized)},
				}
			},
			want: []string{"/v1/management.cattle.io.clusters/c-abc", steveNodesPath},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := tc.factory()
			f.objects, f.lists = objects, lists
			reads := &pathLog{}
			f.rootReads = reads
			dir := writeTestConfig(t, "")
			cmd := newTestCommand(dir, config.NewFileStore(dir), f)
			res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-abc"}}, ui.New(&bytes.Buffer{}, nil, true, false))
			require.Error(t, err)
			ce := clierr.From(err)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			assert.Equal(t, 3, ce.ExitCode())
			assert.Empty(t, res.RawBytes, "no file is printed")
			assert.Equal(t, tc.want, reads.all())
		})
	}
}

// TestKubeconfigDirectOmittedIsOneNotice asserts the proxy-only fallback:
// the endpoint enabled but no control-plane node yields today's file, no
// provideClusterInfo, and exactly one stderr notice with the reason, with a
// node name that carries a control character shown in its printable form.
func TestKubeconfigDirectOmittedIsOneNotice(t *testing.T) {
	t.Parallel()
	dir := writeTestConfig(t, "")
	ca := testCAPEM(t)
	worker := controlPlaneNode("m-w", "c-abc-w1", "10.0.0.9", true)
	worker.Object["spec"].(map[string]any)["controlPlane"] = false
	noAddress := controlPlaneNode("m-\x1b[31mred", "c-abc-cp2", "", true)
	noAddress.Object["status"].(map[string]any)["internalNodeStatus"].(map[string]any)["addresses"] = []any{}
	objects, lists := aceObjects("c-abc", "", ca, worker, noAddress)
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{objects: objects, lists: lists})
	var notices bytes.Buffer
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-abc"}}, ui.New(&notices, nil, true, false))
	require.NoError(t, err)
	kc := loadKubeconfig(t, res)
	require.Len(t, kc.Contexts, 1)
	assert.Equal(t, "prod-c-abc", kc.CurrentContext)
	assert.False(t, kc.AuthInfos["prod-c-abc"].Exec.ProvideClusterInfo)
	out := notices.String()
	assert.Equal(t, 1, strings.Count(out, "direct endpoint contexts omitted"), out)
	assert.Contains(t, out, "no address")
	assert.NotContains(t, out, "\x1b", "control characters never reach the terminal")
}

// TestKubeconfigDirectClusterReadRefusedIsOneNotice asserts a refused read
// of the management cluster through the root client keeps the proxy-only
// file and puts one notice with the reason on stderr, without failing the
// command.
func TestKubeconfigDirectClusterReadRefusedIsOneNotice(t *testing.T) {
	t.Parallel()
	dir := writeTestConfig(t, "")
	forbidden := clierr.New(clierr.CodeAuth, "forbidden").WithCause(clierr.ResponseError(http.MethodGet, 403, nil))
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{rootErrs: map[string]error{"c-abc": forbidden}})
	var notices bytes.Buffer
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-abc"}}, ui.New(&notices, nil, true, false))
	require.NoError(t, err)
	kc := loadKubeconfig(t, res)
	require.Len(t, kc.Contexts, 1)
	assert.False(t, kc.AuthInfos["prod-c-abc"].Exec.ProvideClusterInfo)
	out := notices.String()
	assert.Equal(t, 1, strings.Count(out, "direct endpoint contexts omitted"), out)
	assert.Contains(t, out, "management cluster c-abc not readable")
	assert.Contains(t, out, "you cannot read cluster 'c-abc'")
}

// TestKubeconfigDirectEndpointOffIsUnchanged asserts a cluster without the
// endpoint yields today's file: one context, no provideClusterInfo, no
// notice but the one naming what the file records of this machine.
func TestKubeconfigDirectEndpointOffIsUnchanged(t *testing.T) {
	t.Parallel()
	dir := writeTestConfig(t, "")
	writeLoggedIn(t, dir)
	cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
	var notices bytes.Buffer
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-abc"}}, ui.New(&notices, nil, true, false))
	require.NoError(t, err)
	kc := loadKubeconfig(t, res)
	require.Len(t, kc.Contexts, 1)
	assert.False(t, kc.AuthInfos["prod-c-abc"].Exec.ProvideClusterInfo)
	assertOnlyMachineNotice(t, notices.String(), dir)
}

// caReader is the key of the row of this command in caReaders, in
// test/conformance/careads_test.go.
const caReader = "internal/engine/kubeconfig/command.go:Execute"

// TestKubeconfigSaysTheSourceOfACAFileItCannotRead asserts a CA that is the
// path of a file that cannot be read, from RANCHER_CLI_CACERT or from the CA a
// profile saves, is refused with VALIDATION and a text that says where the CA
// came from, the reason the operating system gives and what to change, and the
// path is in no part of the error. The reader is `caReader`.
func TestKubeconfigSaysTheSourceOfACAFileItCannotRead(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "s3cretpath9")
	reason := testfs.ReadReason(t, missing)
	for _, tc := range []struct {
		name string
		set  func(t *testing.T) string
		want string
	}{
		{"the variable", func(t *testing.T) string {
			t.Helper()
			t.Setenv("RANCHER_CLI_URL", "https://env.example.com")
			t.Setenv("RANCHER_CLI_CACERT", missing)
			return t.TempDir()
		}, "RANCHER_CLI_CACERT cannot be read: " + reason + "; unset it, or set it to the path of a file with the server's CA certificate"},
		{"a profile", func(t *testing.T) string {
			t.Helper()
			t.Setenv("RANCHER_CLI_CACERT", "")
			dir := writeTestConfig(t, missing)
			writeLoggedIn(t, dir)
			return dir
		}, "the CA of profile 'prod' cannot be read: " + reason +
			"; restore the file, or replace the CA saved for the profiles at its server; " + config.CAFileMeaning + "; run: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := tc.set(t)
			cmd := newTestCommand(dir, config.NewFileStore(dir), stubFactory{})
			_, err := cmd.(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cluster": "c-abc"}}, nil)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.True(t, strings.HasPrefix(ce.Message, tc.want), "the reader is %s: %s", caReader, ce.Message)
			assert.NotContains(t, fmt.Sprintf("%v %+v", err, err), "s3cretpath9")
		})
	}
}
