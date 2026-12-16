package k3k

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/secret"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestMain(m *testing.M) {
	pollInterval = time.Millisecond
	os.Exit(m.Run())
}

// input is a runtime.Input of typed values: a key in strs, slices or bools
// is a flag given on the command line.
type input struct {
	args   []string
	strs   map[string]string
	slices map[string][]string
	bools  map[string]bool
}

func (i input) String(name string) string     { return i.strs[name] }
func (i input) Bool(name string) bool         { return i.bools[name] }
func (i input) Strings(name string) []string  { return i.slices[name] }
func (i input) Secrets(string) []secret.Value { return nil }
func (i input) Args() []string                { return i.args }
func (i input) IsSet(name string) bool {
	_, s := i.strs[name]
	_, l := i.slices[name]
	_, b := i.bools[name]
	return s || l || b
}

// with returns a copy of i with the flag set: a string, a []string or a bool.
func (i input) with(flag string, value any) input {
	out := input{args: i.args, strs: map[string]string{}, slices: map[string][]string{}, bools: map[string]bool{}}
	maps.Copy(out.strs, i.strs)
	maps.Copy(out.slices, i.slices)
	maps.Copy(out.bools, i.bools)
	switch v := value.(type) {
	case string:
		out.strs[flag] = v
	case []string:
		out.slices[flag] = v
	case bool:
		out.bools[flag] = v
	default:
		panic(fmt.Sprintf("unsupported value %T", value))
	}
	return out
}

// baseInput is create k3k-cluster vc1 --cluster c-host --namespace vc --wait=false.
func baseInput() input {
	return input{args: []string{"vc1"}, strs: map[string]string{"cluster": "c-host", "namespace": "vc"},
		slices: map[string][]string{}, bools: map[string]bool{"wait": false}}
}

// client is an in-memory engine.ClusterClient: objects by resource, namespace
// and name; an error per object key for Get; the apps of AppNamespace or an
// error for their list; the creates it was sent.
type client struct {
	engine.ClusterClient
	mu       sync.Mutex
	objects  map[string]*unstructured.Unstructured
	getErrs  map[string]error
	apps     []unstructured.Unstructured
	appsErr  error
	creates  []*unstructured.Unstructured
	dryRuns  int
	onCreate func(obj *unstructured.Unstructured)
}

func key(resource, ns, name string) string { return resource + "/" + ns + "/" + name }

func newClient() *client {
	c := &client{objects: map[string]*unstructured.Unstructured{}, getErrs: map[string]error{}}
	c.objects[key("namespaces", "", "vc")] = &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "vc"}}}
	c.apps = []unstructured.Unstructured{app("k3k", "v1.2.1")}
	return c
}

func app(name, appVersion string) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "catalog.cattle.io/v1", "kind": "App",
		"metadata": map[string]any{"name": name, "namespace": AppNamespace},
		"spec":     map[string]any{"chart": map[string]any{"metadata": map[string]any{"appVersion": appVersion}}},
	}}
}

func (c *client) Get(_ context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := key(gvr.Resource, ns, name)
	if err := c.getErrs[k]; err != nil {
		return nil, err
	}
	obj, ok := c.objects[k]
	if !ok {
		return nil, notFound(gvr.Resource, name)
	}
	return obj.DeepCopy(), nil
}

func (c *client) List(_ context.Context, gvr schema.GroupVersionResource, ns, _ string) (*unstructured.UnstructuredList, error) {
	if gvr.Resource != "apps" || ns != AppNamespace {
		return nil, fmt.Errorf("unexpected list of %s in %q", gvr.Resource, ns)
	}
	if c.appsErr != nil {
		return nil, c.appsErr
	}
	return &unstructured.UnstructuredList{Items: slices.Clone(c.apps)}, nil
}

func (c *client) Create(_ context.Context, gvr schema.GroupVersionResource, ns string, obj *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := obj.DeepCopy()
	if dryRun {
		c.dryRuns++
		return out, nil
	}
	c.creates = append(c.creates, out.DeepCopy())
	if c.onCreate != nil {
		c.onCreate(out)
	}
	c.objects[key(gvr.Resource, ns, out.GetName())] = out
	return out.DeepCopy(), nil
}

func notFound(resource, name string) error {
	return clierr.FromStatus(apierrors.NewNotFound(schema.GroupResource{Resource: resource}, name), nil)
}

func forbiddenErr(resource, name string) error {
	return clierr.FromStatus(apierrors.NewForbidden(schema.GroupResource{Resource: resource}, name, fmt.Errorf("denied")), nil)
}

// factory hands out one client for the cluster c-host.
type factory struct {
	engine.ClusterClientFactory
	c *client
}

func (f factory) Cluster(_ context.Context, id string) (engine.ClusterClient, error) {
	if id != "c-host" {
		return nil, fmt.Errorf("unexpected cluster %q", id)
	}
	return f.c, nil
}

func (f factory) ResolveCluster(_ context.Context, nameOrID string) (string, error) {
	if nameOrID != "c-host" {
		return "", clierr.New(clierr.CodeNotFound, "no cluster "+nameOrID)
	}
	return nameOrID, nil
}

// policy is a VirtualClusterPolicy with spec.
func policy(name string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": Group + "/" + Version, "kind": "VirtualClusterPolicy",
		"metadata": map[string]any{"name": name}, "spec": spec,
	}}
}

// underPolicy labels the namespace vc with the policy label and stores the
// policy, when it is not nil.
func (c *client) underPolicy(name string, p *unstructured.Unstructured) {
	c.objects[key("namespaces", "", "vc")].SetLabels(map[string]string{PolicyLabel: name})
	if p != nil {
		c.objects[key(policyGVR.Resource, "", name)] = p
	}
}
