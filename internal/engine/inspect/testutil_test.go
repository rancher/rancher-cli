package inspect

// Deliberately plain-stdlib (no testify): shared test helpers without
// assertions, nothing to convert.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/secret"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// input is the runtime.Input fake shared across the inspect package's tests.
type input struct {
	args []string
	s    map[string]string
	b    map[string]bool
	ss   map[string][]string
	// set names the flags typed on the command line, for IsSet.
	set map[string]bool
}

func (i input) String(k string) string        { return i.s[k] }
func (i input) Bool(k string) bool            { return i.b[k] }
func (i input) Strings(k string) []string     { return i.ss[k] }
func (i input) IsSet(k string) bool           { return i.set[k] }
func (i input) Secrets(string) []secret.Value { return nil }
func (i input) Args() []string                { return i.args }

// registrationInput returns an input for a named cluster with --registration set.
func registrationInput(name string) input {
	return input{args: []string{name}, b: map[string]bool{"registration": true}}
}

// userAttrGVR keys a fake's UserAttribute objects and errors; the root fake
// serves them through steve.
var userAttrGVR = schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "userattributes"}

type objKey struct {
	gvr  schema.GroupVersionResource
	ns   string
	name string
}

// fakeClient is a table-driven engine.ClusterClient fake: objects keyed by
// GVR+ns+name serve Get; lists keyed by GVR serve List (the selector is
// recorded, not filtered - tests assert on the recorded selector directly).
// mu guards the recorded-call slices: the --all-clusters fan-out drives a
// distinct fakeClient per goroutine, but the shared management-cluster
// fakeClient and fakeFactory are still hit concurrently under -race.
type fakeClient struct {
	mu sync.Mutex

	objects  map[objKey]*unstructured.Unstructured
	getErrs  map[objKey]error
	getCalls []objKey

	lists          map[schema.GroupVersionResource]*unstructured.UnstructuredList
	listsByNS      map[objKey]*unstructured.UnstructuredList // key: {gvr, ns, ""} - takes precedence over lists
	listErrs       map[schema.GroupVersionResource]error
	listErrsByNS   map[objKey]error // key: {gvr, ns, ""} - takes precedence over listErrs
	listSelectors  []string
	listNamespaces []string                      // parallel to listSelectors: the ns each List call carried
	listGVRs       []schema.GroupVersionResource // parallel to listSelectors: the kind each List call asked for

	logs    map[string]string
	logErrs map[string]error

	// reviews are the scripted responses of PostReview by review kind; a kind
	// with none fails as an unscripted request. reviewCalls records each
	// request: its kind and its spec.
	reviews     map[engine.ReviewKind]reviewAnswer
	reviewCalls []reviewCall
}

// reviewAnswer is what a scripted PostReview returns: the response, or err.
type reviewAnswer struct {
	resp engine.ReviewResponse
	err  error
}

// reviewCall is one PostReview request the fake received.
type reviewCall struct {
	kind engine.ReviewKind
	spec map[string]any
}

func newFakeClient() *fakeClient {
	return &fakeClient{
		objects:      map[objKey]*unstructured.Unstructured{},
		getErrs:      map[objKey]error{},
		lists:        map[schema.GroupVersionResource]*unstructured.UnstructuredList{},
		listsByNS:    map[objKey]*unstructured.UnstructuredList{},
		listErrs:     map[schema.GroupVersionResource]error{},
		listErrsByNS: map[objKey]error{},
		logs:         map[string]string{},
		logErrs:      map[string]error{},
		reviews:      map[engine.ReviewKind]reviewAnswer{},
	}
}

// withReview scripts the response of every review of a kind.
func (f *fakeClient) withReview(kind engine.ReviewKind, resp engine.ReviewResponse, err error) *fakeClient {
	f.reviews[kind] = reviewAnswer{resp: resp, err: err}
	return f
}

// withCaller scripts the identity the server reports for the caller.
func (f *fakeClient) withCaller(username string) *fakeClient {
	return f.withReview(engine.ReviewSelfSubjectIdentity, engine.ReviewResponse{Status: 200, Object: &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"userInfo": map[string]any{"username": username}},
	}}}, nil)
}

// withListEveryResource scripts the response to the question whether the
// caller may list every resource.
func (f *fakeClient) withListEveryResource(allowed bool) *fakeClient {
	return f.withReview(engine.ReviewSelfSubjectAccess, engine.ReviewResponse{Status: 200, Object: &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"allowed": allowed},
	}}}, nil)
}

func (f *fakeClient) withObject(gvr schema.GroupVersionResource, ns, name string, obj *unstructured.Unstructured) *fakeClient {
	f.objects[objKey{gvr, ns, name}] = obj
	return f
}

func (f *fakeClient) withGetErr(gvr schema.GroupVersionResource, ns, name string, err error) *fakeClient {
	f.getErrs[objKey{gvr, ns, name}] = err
	return f
}

func (f *fakeClient) withList(gvr schema.GroupVersionResource, list *unstructured.UnstructuredList) *fakeClient {
	f.lists[gvr] = list
	return f
}

// withListNS serves list only for List(gvr, ns, ...) calls carrying that
// exact namespace, so tests can prove a caller scoped its List rather than
// fetching cluster-wide.
func (f *fakeClient) withListNS(gvr schema.GroupVersionResource, ns string, list *unstructured.UnstructuredList) *fakeClient {
	f.listsByNS[objKey{gvr, ns, ""}] = list
	return f
}

func (f *fakeClient) withListErr(gvr schema.GroupVersionResource, err error) *fakeClient {
	f.listErrs[gvr] = err
	return f
}

// withListErrNS makes the List of gvr in ns fail with err; the lists of the
// other namespaces are not changed.
func (f *fakeClient) withListErrNS(gvr schema.GroupVersionResource, ns string, err error) *fakeClient {
	f.listErrsByNS[objKey{gvr, ns, ""}] = err
	return f
}

func (f *fakeClient) withLog(container, out string) *fakeClient {
	f.logs[container] = out
	return f
}

func (f *fakeClient) withLogErr(container string, err error) *fakeClient {
	f.logErrs[container] = err
	return f
}

func (f *fakeClient) Get(_ context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	k := objKey{gvr, ns, name}
	f.mu.Lock()
	f.getCalls = append(f.getCalls, k)
	f.mu.Unlock()
	if err, ok := f.getErrs[k]; ok {
		return nil, err
	}
	if obj, ok := f.objects[k]; ok {
		return obj, nil
	}
	return nil, fmt.Errorf("fakeClient: no object for %+v", k)
}

func (f *fakeClient) List(_ context.Context, gvr schema.GroupVersionResource, ns string, selector string) (*unstructured.UnstructuredList, error) {
	f.mu.Lock()
	f.listSelectors = append(f.listSelectors, selector)
	f.listNamespaces = append(f.listNamespaces, ns)
	f.listGVRs = append(f.listGVRs, gvr)
	f.mu.Unlock()
	if err, ok := f.listErrsByNS[objKey{gvr, ns, ""}]; ok {
		return nil, err
	}
	if err, ok := f.listErrs[gvr]; ok {
		return nil, err
	}
	if l, ok := f.listsByNS[objKey{gvr, ns, ""}]; ok {
		return l, nil
	}
	if l, ok := f.lists[gvr]; ok {
		return l, nil
	}
	return &unstructured.UnstructuredList{}, nil
}

// listed reports whether any List call asked for that kind - the seam for
// short-circuit tests, which must fail when a skipped read is issued.
func (f *fakeClient) listed(gvr schema.GroupVersionResource) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.listGVRs, gvr)
}

func (f *fakeClient) Create(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, nil
}

func (f *fakeClient) Update(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, nil
}

func (f *fakeClient) Delete(context.Context, schema.GroupVersionResource, string, string, string, bool) error {
	return nil
}

func (f *fakeClient) Logs(_ context.Context, _ string, _ string, opts engine.LogOptions) (string, error) {
	if err, ok := f.logErrs[opts.Container]; ok {
		return "", err
	}
	return f.logs[opts.Container], nil
}

var _ engine.ClusterClient = (*fakeClient)(nil)

// fakeFactory hands back a fixed (or per-cluster) client for any cluster id.
// mu guards clusterCalls and resolveCalls: the --all-clusters fan-out calls Cluster()
// concurrently from multiple goroutines.
type fakeFactory struct {
	mu sync.Mutex

	client        engine.ClusterClient
	perCluster    map[string]engine.ClusterClient
	perClusterErr map[string]error
	resolve       map[string]string
	resolveErr    error

	clusterCalls []string
	resolveCalls []string

	// serverVersion and serverVersionErr are what ServerVersion returns; the
	// method makes the fake an engine.ServerVersionProvider; versionCalls
	// counts the calls.
	serverVersion    string
	serverVersionErr error
	versionCalls     int
}

func (f *fakeFactory) ServerVersion(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versionCalls++
	return f.serverVersion, f.serverVersionErr
}

func (f *fakeFactory) Cluster(_ context.Context, id string) (engine.ClusterClient, error) {
	f.mu.Lock()
	f.clusterCalls = append(f.clusterCalls, id)
	f.mu.Unlock()
	if err, ok := f.perClusterErr[id]; ok {
		return nil, err
	}
	if f.perCluster != nil {
		if c, ok := f.perCluster[id]; ok {
			return c, nil
		}
	}
	return f.client, nil
}

func (f *fakeFactory) ResolveCluster(_ context.Context, nameOrID string) (string, error) {
	f.mu.Lock()
	f.resolveCalls = append(f.resolveCalls, nameOrID)
	f.mu.Unlock()
	if f.resolveErr != nil {
		return "", f.resolveErr
	}
	if id, ok := f.resolve[nameOrID]; ok {
		return id, nil
	}
	return nameOrID, nil
}

var (
	_ engine.ClusterClientFactory  = (*fakeFactory)(nil)
	_ engine.ServerVersionProvider = (*fakeFactory)(nil)
)

func (f *fakeClient) PostReview(_ context.Context, req engine.ReviewRequest) (engine.ReviewResponse, error) {
	spec, _, _ := unstructured.NestedMap(req.Object.Object, "spec")
	f.mu.Lock()
	f.reviewCalls = append(f.reviewCalls, reviewCall{kind: req.Kind, spec: spec})
	f.mu.Unlock()
	if a, ok := f.reviews[req.Kind]; ok {
		return a.resp, a.err
	}
	return engine.ReviewResponse{}, errors.New("PostReview not scripted in this fake")
}

func (*fakeClient) ServerResources(context.Context) ([]engine.APIResource, error) {
	return nil, errors.New("ServerResources not scripted in this fake")
}

func (f *fakeFactory) ImpersonatedCluster(ctx context.Context, id string, _ engine.Impersonation) (engine.ClusterClient, error) {
	return f.Cluster(ctx, id)
}

// unusedAttrs is a UserAttribute reader whose every read fails: for a test
// whose bindings name no group, so nothing may ask.
func unusedAttrs() *steve.UserAttributes {
	return steve.NewUserAttributes(func(context.Context, steve.Request) ([]byte, error) {
		return nil, errors.New("unexpected UserAttribute read")
	}, &fakeClient{})
}
