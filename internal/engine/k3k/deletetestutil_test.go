package k3k

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// request is one request that a client of the delete tests received: op is
// get, list, dry-run or delete, and rv is the resourceVersion that a delete
// carried.
type request struct {
	op, cluster, resource, ns, name, rv string
}

// requestLog is the ordered record of the requests of every client of one
// factory.
type requestLog struct {
	mu   sync.Mutex
	reqs []request
}

func (l *requestLog) add(r request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reqs = append(l.reqs, r)
}

// all returns a copy of the requests.
func (l *requestLog) all() []request {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]request(nil), l.reqs...)
}

// withOp returns the requests with op, in order.
func (l *requestLog) withOp(op string) []request {
	var out []request
	for _, r := range l.all() {
		if r.op == op {
			out = append(out, r)
		}
	}
	return out
}

// onCluster returns the requests sent to the cluster, in order.
func (l *requestLog) onCluster(id string) []request {
	var out []request
	for _, r := range l.all() {
		if r.cluster == id {
			out = append(out, r)
		}
	}
	return out
}

// delClient is an in-memory engine.ClusterClient for the delete tests: objects
// by resource, namespace and name, with an error per object key for each of
// Get, a dry-run delete and a delete, and the objects that stay after a
// delete. A delete that the client accepts removes the object: the next Get
// responds NOT_FOUND, unless the key is in stuck.
type delClient struct {
	engine.ClusterClient
	id      string
	log     *requestLog
	mu      sync.Mutex
	objects map[string]*unstructured.Unstructured
	gone    map[string]bool

	getErrs, dryRunErrs, deleteErrs map[string]error
	stuck                           map[string]bool
	listErr                         error
}

func newDelClient(id string, log *requestLog) *delClient {
	return &delClient{id: id, log: log, objects: map[string]*unstructured.Unstructured{}, gone: map[string]bool{},
		getErrs: map[string]error{}, dryRunErrs: map[string]error{}, deleteErrs: map[string]error{}, stuck: map[string]bool{}}
}

func (c *delClient) put(resource string, obj *unstructured.Unstructured) {
	c.objects[key(resource, obj.GetNamespace(), obj.GetName())] = obj
}

func (c *delClient) Get(_ context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	c.log.add(request{op: "get", cluster: c.id, resource: gvr.Resource, ns: ns, name: name})
	c.mu.Lock()
	defer c.mu.Unlock()
	k := key(gvr.Resource, ns, name)
	if err := c.getErrs[k]; err != nil {
		return nil, err
	}
	obj, ok := c.objects[k]
	if !ok || c.gone[k] {
		return nil, notFound(gvr.Resource, name)
	}
	return obj.DeepCopy(), nil
}

func (c *delClient) List(_ context.Context, gvr schema.GroupVersionResource, ns, _ string) (*unstructured.UnstructuredList, error) {
	c.log.add(request{op: "list", cluster: c.id, resource: gvr.Resource, ns: ns})
	if c.listErr != nil {
		return nil, c.listErr
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	list := &unstructured.UnstructuredList{}
	for k, obj := range c.objects {
		if strings.HasPrefix(k, gvr.Resource+"/"+ns+"/") && !c.gone[k] {
			list.Items = append(list.Items, *obj.DeepCopy())
		}
	}
	return list, nil
}

func (c *delClient) Delete(_ context.Context, gvr schema.GroupVersionResource, ns, name, rv string, dryRun bool) error {
	op := "delete"
	if dryRun {
		op = "dry-run"
	}
	c.log.add(request{op: op, cluster: c.id, resource: gvr.Resource, ns: ns, name: name, rv: rv})
	c.mu.Lock()
	defer c.mu.Unlock()
	k := key(gvr.Resource, ns, name)
	if dryRun {
		return c.dryRunErrs[k]
	}
	if err := c.deleteErrs[k]; err != nil {
		return err
	}
	if !c.stuck[k] {
		c.gone[k] = true
	}
	return nil
}

// delFactory hands out the clients by cluster id, and resolves a cluster name
// to the id in resolve.
type delFactory struct {
	engine.ClusterClientFactory
	clients map[string]*delClient
	resolve map[string]string
}

func (f delFactory) Cluster(_ context.Context, id string) (engine.ClusterClient, error) {
	c, ok := f.clients[id]
	if !ok {
		return nil, fmt.Errorf("unexpected cluster %q", id)
	}
	return c, nil
}

func (f delFactory) ResolveCluster(_ context.Context, nameOrID string) (string, error) {
	if id, ok := f.resolve[nameOrID]; ok {
		return id, nil
	}
	if _, ok := f.clients[nameOrID]; ok {
		return nameOrID, nil
	}
	return "", clierr.New(clierr.CodeNotFound, "no cluster "+nameOrID)
}

// editionFactory is a delFactory that reports the edition of the server, or
// the error of a failed read.
type editionFactory struct {
	delFactory
	edition engine.Edition
	err     error
}

func (f editionFactory) ServerEdition(context.Context) (engine.Edition, error) {
	return f.edition, f.err
}

// object is an object with the resourceVersion rv.
func object(apiVersion, kind, ns, name, rv string, annotations map[string]string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": ns, "resourceVersion": rv},
	}}
	if annotations != nil {
		obj.SetAnnotations(annotations)
	}
	return obj
}

// virtualAnnotations are the annotations of the provisioning cluster of a
// virtual cluster on the host cluster host, with its k3k Cluster in ns.
func virtualAnnotations(host, ns string) map[string]string {
	return map[string]string{
		provisioning.AnnotationProvider:      provisioning.ProviderK3k,
		provisioning.AnnotationParentCluster: host,
		provisioning.AnnotationK3kNamespace:  ns,
	}
}

// virtualWorld is a Rancher server with the virtual cluster vc1 on the host
// cluster c-host, in the namespace vcns: the provisioning cluster
// fleet-default/vc1 on the local cluster (resourceVersion 7), and on the host
// the Job (11) and the ConfigMap (12) import-vc1 and the k3k Cluster vc1 (13).
type virtualWorld struct {
	log         *requestLog
	local, host *delClient
	factory     delFactory
}

func newVirtualWorld() *virtualWorld {
	log := &requestLog{}
	w := &virtualWorld{log: log, local: newDelClient(engine.LocalCluster, log), host: newDelClient("c-host", log)}
	w.local.put("clusters", object("provisioning.cattle.io/v1", "Cluster", provisioning.ClusterNamespace, "vc1", "7", virtualAnnotations("c-host", "vcns")))
	w.host.put("jobs", object("batch/v1", "Job", "vcns", "import-vc1", "11", nil))
	w.host.put("configmaps", object("v1", "ConfigMap", "vcns", "import-vc1", "12", nil))
	w.host.put("clusters", object("k3k.io/v1beta1", "Cluster", "vcns", "vc1", "13", nil))
	w.factory = delFactory{clients: map[string]*delClient{engine.LocalCluster: w.local, "c-host": w.host}, resolve: map[string]string{"host-name": "c-host"}}
	return w
}

// virtualInput is delete virtual-cluster vc1.
func virtualInput() input { return input{args: []string{"vc1"}} }
