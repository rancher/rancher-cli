package kubeconfig

import (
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
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/steve"
)

// fakeClient answers GET and LIST from maps keyed "name" (cluster scope)
// or "ns/name", and "resource|ns" for lists; every other method is
// unreachable from this package.
type fakeClient struct {
	Objects   map[string]*unstructured.Unstructured
	Lists     map[string]*unstructured.UnstructuredList
	GetErrFor map[string]error
	ListErr   error
	Before    func(ctx context.Context) error
	// Gets records the resource of every Get, in order.
	Gets []string
}

func (f *fakeClient) Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	f.Gets = append(f.Gets, gvr.Resource)
	if f.Before != nil {
		if err := f.Before(ctx); err != nil {
			return nil, err
		}
	}
	key := name
	if ns != "" {
		key = ns + "/" + name
	}
	if err, ok := f.GetErrFor[key]; ok {
		return nil, err
	}
	obj, ok := f.Objects[key]
	if !ok {
		return nil, clierr.New(clierr.CodeNotFound, key+" not found")
	}
	return obj, nil
}

func (f *fakeClient) List(ctx context.Context, gvr schema.GroupVersionResource, ns, _ string) (*unstructured.UnstructuredList, error) {
	if f.Before != nil {
		if err := f.Before(ctx); err != nil {
			return nil, err
		}
	}
	if f.ListErr != nil {
		return nil, f.ListErr
	}
	if l, ok := f.Lists[gvr.Resource+"|"+ns]; ok {
		return l, nil
	}
	return &unstructured.UnstructuredList{}, nil
}

func (f *fakeClient) Create(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, errors.New("unreachable")
}
func (f *fakeClient) Update(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, errors.New("unreachable")
}
func (f *fakeClient) Delete(context.Context, schema.GroupVersionResource, string, string, string, bool) error {
	return errors.New("unreachable")
}
func (f *fakeClient) Logs(context.Context, string, string, engine.LogOptions) (string, error) {
	return "", errors.New("unreachable")
}
func (f *fakeClient) PostReview(context.Context, engine.ReviewRequest) (engine.ReviewResponse, error) {
	return engine.ReviewResponse{}, errors.New("unreachable")
}
func (f *fakeClient) ServerResources(context.Context) ([]engine.APIResource, error) {
	return nil, errors.New("unreachable")
}

var _ engine.ClusterClient = (*fakeClient)(nil)

// Paths of the Steve requests of the cluster c-1 that DirectEndpoints sends.
const (
	clusterPath  = "/v1/management.cattle.io.clusters/c-1"
	featuresPath = "/v1/management.cattle.io.features"
	nodesPath    = "/v1/management.cattle.io.nodes/c-1"
)

// fakeRoots is an engine.RootClientFactory and the engine.RootClient it hands
// out. It responds to a GET by path: the management cluster, as the JSON
// object Steve returns, from objs; a Steve collection from collections, each
// item with an id and Steve's additions; the raw body in bodies; and the error
// in errs. A path that it does not have is a not-found response shaped like the
// root client's 404. before, when set, runs first and may fail the read. Every
// path is recorded, in order, under mu; read them only after the reads
// finished.
type fakeRoots struct {
	objs        map[string]*unstructured.Unstructured
	collections map[string][]map[string]any
	bodies      map[string]string
	errs        map[string]error
	before      func(ctx context.Context, path string) error
	mu          sync.Mutex
	paths       []string
}

func newFakeRoots(clusters ...*unstructured.Unstructured) *fakeRoots {
	r := &fakeRoots{objs: map[string]*unstructured.Unstructured{}}
	for _, c := range clusters {
		r.objs[c.GetName()] = c
	}
	return r
}

func (r *fakeRoots) Root() (engine.RootClient, error) { return r, nil }

func (r *fakeRoots) GetJSON(ctx context.Context, path string) ([]byte, error) {
	r.mu.Lock()
	r.paths = append(r.paths, path)
	r.mu.Unlock()
	if r.before != nil {
		if err := r.before(ctx, path); err != nil {
			return nil, err
		}
	}
	if err, ok := r.errs[path]; ok {
		return nil, err
	}
	if body, ok := r.bodies[path]; ok {
		return []byte(body), nil
	}
	if items, ok := r.collections[path]; ok {
		return collectionBody(items)
	}
	if name, ok := strings.CutPrefix(path, "/v1/"+steve.ClustersType+"/"); ok {
		if obj, ok := r.objs[name]; ok {
			return json.Marshal(obj.Object)
		}
	}
	return nil, clierr.New(clierr.CodeNotFound, path+" not found").WithCause(clierr.ResponseError(http.MethodGet, 404, nil))
}

// requested returns the paths read so far, in order.
func (r *fakeRoots) requested() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.paths)
}

var (
	_ engine.RootClientFactory = (*fakeRoots)(nil)
	_ engine.RootClient        = (*fakeRoots)(nil)
)

// steveItem is obj as a Steve collection item of the given type: the object
// plus the id, type, links and state that Steve adds. A namespaced object
// gets its namespace in the metadata and in the id.
func steveItem(typ, namespace string, obj unstructured.Unstructured) map[string]any {
	item := obj.DeepCopy().Object
	meta := item["metadata"].(map[string]any)
	id := obj.GetName()
	if namespace != "" {
		meta["namespace"] = namespace
		id = namespace + "/" + id
	}
	meta["state"] = map[string]any{"name": "active"}
	meta["relationships"] = nil
	item["id"] = id
	item["type"] = typ
	item["links"] = map[string]any{"self": "x"}
	return item
}

// steveFeatureItem is the Feature name with value as a Steve item.
func steveFeatureItem(name string, value any) map[string]any {
	f := feature(value)
	f.SetName(name)
	return steveItem("management.cattle.io.feature", "", *f)
}

// collectionBody is the JSON body of a Steve collection of items, with the
// revision and the count that Steve sends.
func collectionBody(items []map[string]any) ([]byte, error) {
	data := make([]any, len(items))
	for i, item := range items {
		data[i] = item
	}
	return json.Marshal(map[string]any{"type": "collection", "revision": "1", "count": len(items), "data": data})
}

// steveNodeItems are the management nodes of the cluster clusterID as Steve
// items.
func steveNodeItems(clusterID string, nodes ...unstructured.Unstructured) []map[string]any {
	items := make([]map[string]any, len(nodes))
	for i, n := range nodes {
		items[i] = steveItem("management.cattle.io.node", clusterID, n)
	}
	return items
}

// failingRoots is a factory whose root client fails every read with err.
type failingRoots struct{ err error }

func (f failingRoots) Root() (engine.RootClient, error) { return failingRoot(f), nil }

var _ engine.RootClientFactory = failingRoots{}

// failingRoot is an engine.RootClient whose every read fails with err.
type failingRoot struct{ err error }

func (r failingRoot) GetJSON(context.Context, string) ([]byte, error) { return nil, r.err }

// testPEM is a self-signed certificate in PEM, the shape every CA field
// carries.
func testPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// mgmtCluster builds a management Cluster with the endpoint fields set.
func mgmtCluster(id string, enabled bool, fqdn, caCerts, statusCA string) *unstructured.Unstructured {
	spec := map[string]any{"displayName": id, "localClusterAuthEndpoint": map[string]any{"enabled": enabled}}
	if fqdn != "" {
		spec["localClusterAuthEndpoint"].(map[string]any)["fqdn"] = fqdn
	}
	if caCerts != "" {
		spec["localClusterAuthEndpoint"].(map[string]any)["caCerts"] = caCerts
	}
	obj := map[string]any{"apiVersion": "management.cattle.io/v3", "kind": "Cluster", "metadata": map[string]any{"name": id}, "spec": spec}
	if statusCA != "" {
		obj["status"] = map[string]any{"caCert": statusCA}
	}
	return &unstructured.Unstructured{Object: obj}
}

// feature builds the multi-cluster-management Feature with spec.value.
func feature(value any) *unstructured.Unstructured {
	obj := map[string]any{"apiVersion": "management.cattle.io/v3", "kind": "Feature", "metadata": map[string]any{"name": mcmFeature}, "spec": map[string]any{}}
	if value != nil {
		obj["spec"].(map[string]any)["value"] = value
	}
	return &unstructured.Unstructured{Object: obj}
}

// mgmtNode builds a management Node; addresses are (type, address) pairs.
func mgmtNode(name, hostname string, controlPlane, ready bool, withAnnotations bool, externalIPAnnotationValue string, addresses ...[2]string) unstructured.Unstructured {
	var addrs []any
	for _, a := range addresses {
		addrs = append(addrs, map[string]any{"type": a[0], "address": a[1]})
	}
	readyStatus := "False"
	if ready {
		readyStatus = "True"
	}
	meta := map[string]any{"name": name}
	if withAnnotations {
		meta["annotations"] = map[string]any{"a": "b"}
	}
	status := map[string]any{"internalNodeStatus": map[string]any{"addresses": addrs, "conditions": []any{map[string]any{"type": "Ready", "status": readyStatus}}}}
	if externalIPAnnotationValue != "" {
		status["nodeAnnotations"] = map[string]any{externalIPAnnotation: externalIPAnnotationValue}
	}
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "Node", "metadata": meta,
		"spec":   map[string]any{"controlPlane": controlPlane, "requestedHostname": hostname},
		"status": status,
	}}
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
