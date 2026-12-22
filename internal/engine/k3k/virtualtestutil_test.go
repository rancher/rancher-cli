package k3k

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// vcCall is one request a vcWorld client was sent.
type vcCall struct {
	cluster, verb, resource, namespace, name string
	dryRun                                   bool
	rv                                       string
}

func (c vcCall) String() string {
	dry := ""
	if c.dryRun {
		dry = " (dry-run)"
	}
	return fmt.Sprintf("%s %s %s %s/%s%s", c.cluster, c.verb, c.resource, c.namespace, c.name, dry)
}

// vcBody is the body of one create request.
type vcBody struct {
	call vcCall
	body string
}

// vcWorld is an in-memory Rancher with the local cluster and the host
// cluster c-host: objects by cluster, resource, namespace and name; errors
// per call; every request recorded; the Steve state of each management
// cluster; and the default cluster registration token of each.
type vcWorld struct {
	mu      sync.Mutex
	objects map[string]*unstructured.Unstructured
	errs    map[string]error
	calls   []vcCall
	// states is the Steve state of a management cluster by id.
	states map[string]string
	// tokens is the manifest URL of the default cluster registration token of
	// a management cluster by id; tokenErrs the error of its first reads.
	tokens    map[string]string
	tokenErrs map[string][]error
	// bodies is the body of every create the world was sent, dry-runs
	// included.
	bodies []vcBody
	// steveErrs is the error of the Steve read of a provisioning cluster by
	// name, "" for the list.
	steveErrs map[string]error
	// stateErrs is the error of the Steve read of a management cluster by
	// id.
	stateErrs map[string]error
	// settingErrs is the error of the Steve read of a setting by name.
	settingErrs map[string]error
	// clusterName is the status.clusterName that a created provisioning
	// cluster gets.
	clusterName string
	// onCreate runs after each real create.
	onCreate func(w *vcWorld, cluster, resource string, obj *unstructured.Unstructured)
	rv       int
	// deleted keeps each object that a real delete removed, by the key of
	// objects.
	deleted map[string]*unstructured.Unstructured
	// unbound is every real delete of an object on a host cluster whose two
	// labels are not the status.clusterName and the metadata.uid of the
	// provisioning cluster of its name, as "<resource> <namespace>/<name>".
	unbound []string
	// noUID makes the response to the create of a provisioning cluster have
	// no metadata.uid; the stored object has one.
	noUID bool
}

func vcKey(cluster, resource, ns, name string) string {
	return cluster + "|" + resource + "|" + ns + "|" + name
}

// newVCWorld is a host c-host (display name prod) with the namespace vc, the
// k3k app, a provisioning cluster for it in fleet-default, and the settings
// with no value.
func newVCWorld() *vcWorld {
	w := &vcWorld{objects: map[string]*unstructured.Unstructured{}, deleted: map[string]*unstructured.Unstructured{}, errs: map[string]error{}, states: map[string]string{},
		tokens: map[string]string{}, tokenErrs: map[string][]error{}, steveErrs: map[string]error{}, stateErrs: map[string]error{}, settingErrs: map[string]error{}, clusterName: "c-vc"}
	w.put("c-host", "namespaces", "", obj("v1", "Namespace", "", "vc"))
	a := app("k3k", "v1.2.1")
	w.put("c-host", "apps", AppNamespace, &a)
	host := obj("provisioning.cattle.io/v1", "Cluster", "fleet-default", "prod")
	_ = unstructured.SetNestedField(host.Object, "c-host", "status", "clusterName")
	w.put("local", "clusters", "fleet-default", host)
	w.tokens["c-vc"] = "https://rancher.example.com/v3/import/secret-token-abc_c-vc.yaml"
	return w
}

func obj(apiVersion, kind, ns, name string) *unstructured.Unstructured {
	meta := map[string]any{"name": name}
	if ns != "" {
		meta["namespace"] = ns
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}}
}

func (w *vcWorld) put(cluster, resource, ns string, o *unstructured.Unstructured) {
	w.rv++
	o.SetResourceVersion(fmt.Sprint(w.rv))
	w.objects[vcKey(cluster, resource, ns, o.GetName())] = o
}

func (w *vcWorld) get(cluster, resource, ns, name string) *unstructured.Unstructured {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.objects[vcKey(cluster, resource, ns, name)]
}

// writes is every create, update and delete the world was sent, dry-runs
// included.
func (w *vcWorld) writes() []vcCall {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []vcCall
	for _, c := range w.calls {
		if c.verb != "get" && c.verb != "list" && c.verb != "steve" {
			out = append(out, c)
		}
	}
	return out
}

// realWrites is writes without the dry-runs and the SelfUser request that
// reads who the caller is, as strings.
func (w *vcWorld) realWrites() []string {
	var out []string
	for _, c := range w.writes() {
		if !c.dryRun && c.resource != "selfusers" {
			out = append(out, c.String())
		}
	}
	return out
}

type vcClient struct {
	engine.ClusterClient
	w       *vcWorld
	cluster string
}

func (c vcClient) record(call vcCall) error {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.w.calls = append(c.w.calls, call)
	key := vcKey(call.cluster, call.resource, call.namespace, call.name)
	if err := c.w.errs[call.verb+" "+key]; err != nil {
		return err
	}
	if !call.dryRun {
		// "<verb>! <key>" fails only the request that is not a dry-run.
		return c.w.errs[call.verb+"! "+key]
	}
	return nil
}

func (c vcClient) Get(_ context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if err := c.record(vcCall{cluster: c.cluster, verb: "get", resource: gvr.Resource, namespace: ns, name: name}); err != nil {
		return nil, err
	}
	o := c.w.get(c.cluster, gvr.Resource, ns, name)
	if o == nil {
		return nil, notFound(gvr.Resource, name)
	}
	return o.DeepCopy(), nil
}

func (c vcClient) List(_ context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	if err := c.record(vcCall{cluster: c.cluster, verb: "list", resource: gvr.Resource, namespace: ns}); err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	prefix := vcKey(c.cluster, gvr.Resource, ns, "")
	var keys []string
	for k := range c.w.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	list := &unstructured.UnstructuredList{}
	for _, k := range keys {
		list.Items = append(list.Items, *c.w.objects[k].DeepCopy())
	}
	return list, nil
}

func (c vcClient) Create(_ context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	if err := c.record(vcCall{cluster: c.cluster, verb: "create", resource: gvr.Resource, namespace: ns, name: o.GetName(), dryRun: dryRun}); err != nil {
		return nil, err
	}
	body, _ := json.Marshal(o.Object)
	c.w.mu.Lock()
	c.w.bodies = append(c.w.bodies, vcBody{call: vcCall{cluster: c.cluster, verb: "create", resource: gvr.Resource, namespace: ns, name: o.GetName(), dryRun: dryRun}, body: string(body)})
	c.w.mu.Unlock()
	out := o.DeepCopy()
	if gvr.Resource == "selfusers" {
		_ = unstructured.SetNestedField(out.Object, "u-abc", "status", "userID")
		return out, nil
	}
	if dryRun {
		return out, nil
	}
	if out.GetUID() == "" {
		out.SetUID(types.UID("uid-" + o.GetName()))
	}
	if c.w.get(c.cluster, gvr.Resource, ns, o.GetName()) != nil {
		return nil, fmt.Errorf("%s %s/%s exists", gvr.Resource, ns, o.GetName())
	}
	c.w.mu.Lock()
	if gvr.Resource == "clusters" && gvr.Group == "provisioning.cattle.io" && c.w.clusterName != "" {
		_ = unstructured.SetNestedField(out.Object, c.w.clusterName, "status", "clusterName")
	}
	c.w.put(c.cluster, gvr.Resource, ns, out)
	onCreate := c.w.onCreate
	c.w.mu.Unlock()
	if onCreate != nil {
		onCreate(c.w, c.cluster, gvr.Resource, out)
	}
	resp := out.DeepCopy()
	if c.w.noUID && gvr.Resource == "clusters" && gvr.Group == "provisioning.cattle.io" {
		unstructured.RemoveNestedField(resp.Object, "metadata", "uid")
	}
	return resp, nil
}

func (c vcClient) Delete(_ context.Context, gvr schema.GroupVersionResource, ns, name, rv string, dryRun bool) error {
	if err := c.record(vcCall{cluster: c.cluster, verb: "delete", resource: gvr.Resource, namespace: ns, name: name, dryRun: dryRun, rv: rv}); err != nil {
		return err
	}
	o := c.w.get(c.cluster, gvr.Resource, ns, name)
	if o == nil {
		return notFound(gvr.Resource, name)
	}
	if rv != o.GetResourceVersion() {
		return fmt.Errorf("resourceVersion %s of %s/%s is not %s", rv, ns, name, o.GetResourceVersion())
	}
	if !dryRun {
		if err := c.w.checkBound(c.cluster, gvr, o); err != nil {
			return err
		}
		c.w.mu.Lock()
		k := vcKey(c.cluster, gvr.Resource, ns, name)
		c.w.deleted[k] = c.w.objects[k]
		delete(c.w.objects, k)
		c.w.mu.Unlock()
	}
	return nil
}

// checkBound fails a real delete of a k3k Cluster, ConfigMap, Secret or Job on
// a host cluster whose labels cli.rancher.io/virtual-cluster-id and
// cli.rancher.io/virtual-cluster-uid are not the status.clusterName and the
// metadata.uid of the provisioning cluster fleet-default/<name>, where <name>
// is the name of the object without its prefix import-. The provisioning
// cluster is read from the objects or, after its delete, from the deleted
// ones. The delete is recorded in unbound.
func (w *vcWorld) checkBound(cluster string, gvr schema.GroupVersionResource, o *unstructured.Unstructured) error {
	switch {
	case cluster == "local":
		return nil
	case gvr.Resource == "clusters" && gvr.Group == Group, gvr.Resource == "configmaps", gvr.Resource == "secrets", gvr.Resource == "jobs":
	default:
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	provKey := vcKey("local", "clusters", "fleet-default", strings.TrimPrefix(o.GetName(), "import-"))
	prov := w.objects[provKey]
	if prov == nil {
		prov = w.deleted[provKey]
	}
	if prov != nil {
		id, _, _ := unstructured.NestedString(prov.Object, "status", "clusterName")
		labels := o.GetLabels()
		if id != "" && string(prov.GetUID()) != "" && labels["cli.rancher.io/virtual-cluster-id"] == id && labels["cli.rancher.io/virtual-cluster-uid"] == string(prov.GetUID()) {
			return nil
		}
	}
	w.unbound = append(w.unbound, fmt.Sprintf("%s %s/%s", gvr.Resource, o.GetNamespace(), o.GetName()))
	return clierr.New(clierr.CodeGeneric, fmt.Sprintf("test server: DELETE of %s %s/%s whose labels do not match its provisioning cluster", gvr.Resource, o.GetNamespace(), o.GetName()))
}

// vcFactory hands out the clients of the world and its root client.
type vcFactory struct {
	engine.ClusterClientFactory
	w *vcWorld
}

func (f vcFactory) Cluster(_ context.Context, id string) (engine.ClusterClient, error) {
	if id != "local" && id != "c-host" && id != "c-other" {
		return nil, fmt.Errorf("unexpected cluster %q", id)
	}
	return vcClient{w: f.w, cluster: id}, nil
}

func (f vcFactory) ResolveCluster(_ context.Context, nameOrID string) (string, error) {
	switch nameOrID {
	case "c-host", "prod":
		return "c-host", nil
	case "local":
		return "local", nil
	}
	return "", fmt.Errorf("no cluster %s", nameOrID)
}

func (f vcFactory) Root() (engine.RootClient, error) { return vcRoot(f), nil }

type vcRoot vcFactory

// GetJSON serves the Steve management clusters, the settings of the local
// cluster and the default cluster registration tokens.
func (r vcRoot) GetJSON(_ context.Context, path string) ([]byte, error) {
	w := r.w
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, vcCall{cluster: "root", verb: "steve", name: path})
	if id, ok := strings.CutPrefix(path, "/v1/management.cattle.io.clusters/"); ok {
		if err := w.stateErrs[id]; err != nil {
			return nil, err
		}
		state, found := w.states[id]
		if !found && id != "c-host" {
			return nil, notFound("clusters", id)
		}
		return json.Marshal(map[string]any{"id": id, "metadata": map[string]any{"name": id, "state": map[string]any{"name": state}},
			"spec": map[string]any{"displayName": map[string]string{"c-host": "prod"}[id]}})
	}
	if name, ok := strings.CutPrefix(path, "/v1/management.cattle.io.settings/"); ok {
		if err := w.settingErrs[name]; err != nil {
			return nil, err
		}
		setting := w.objects[vcKey("local", "settings", "", name)]
		if setting == nil {
			return nil, notFound("settings", name)
		}
		body := setting.DeepCopy().Object
		body["id"] = name
		body["type"] = "management.cattle.io.setting"
		return json.Marshal(body)
	}
	if rest, ok := strings.CutPrefix(path, "/v1/management.cattle.io.clusterregistrationtokens/"); ok {
		id, _, _ := strings.Cut(rest, "/")
		if errs := w.tokenErrs[id]; len(errs) > 0 {
			w.tokenErrs[id] = errs[1:]
			return nil, errs[0]
		}
		url, ok := w.tokens[id]
		if !ok {
			return nil, notFound("clusterregistrationtokens", "default-token")
		}
		return json.Marshal(map[string]any{"id": id + "/default-token", "metadata": map[string]any{"namespace": id, "name": "default-token"},
			"spec": map[string]any{"clusterName": id}, "status": map[string]any{"manifestUrl": url, "token": "secret-token-abc"}})
	}
	if path == "/v1/provisioning.cattle.io.clusters" {
		return w.steveProvisioningClusters("")
	}
	if rest, ok := strings.CutPrefix(path, "/v1/provisioning.cattle.io.clusters/fleet-default/"); ok {
		return w.steveProvisioningClusters(rest)
	}
	return nil, fmt.Errorf("unexpected path %s", path)
}

// vcInput is create virtual-cluster vc1 --cluster c-host --namespace vc --wait=false.
func vcInput() input {
	return input{args: []string{"vc1"}, strs: map[string]string{"cluster": "c-host", "namespace": "vc"},
		slices: map[string][]string{}, bools: map[string]bool{"wait": false}}
}

func vcCmd(w *vcWorld) *createVirtualCmd {
	f := vcFactory{w: w}
	return &createVirtualCmd{clients: f, roots: f}
}

// k3kReady makes every created k3k Cluster ready, every import Job complete
// and the created management cluster active.
func k3kReady(w *vcWorld, _ string, resource string, o *unstructured.Unstructured) {
	switch resource {
	case "clusters":
		if o.GetAPIVersion() == Group+"/"+Version {
			_ = unstructured.SetNestedSlice(o.Object, []any{map[string]any{"type": "Ready", "status": "True", "reason": "Provisioned"}}, "status", "conditions")
		}
	case "jobs":
		_ = unstructured.SetNestedSlice(o.Object, []any{map[string]any{"type": "Complete", "status": "True"}}, "status", "conditions")
		w.mu.Lock()
		w.states[w.clusterName] = "active"
		w.mu.Unlock()
	}
}

// steveProvisioningClusters serves the provisioning clusters of the local
// cluster as Steve serves them: the collection of every namespace when name is
// "", else the object in fleet-default, or the error of steveErrs. The caller
// holds w.mu.
func (w *vcWorld) steveProvisioningClusters(name string) ([]byte, error) {
	if err := w.steveErrs[name]; err != nil {
		return nil, err
	}
	steveObject := func(o *unstructured.Unstructured) map[string]any {
		out := o.DeepCopy().Object
		out["id"] = o.GetNamespace() + "/" + o.GetName()
		out["type"] = "provisioning.cattle.io.cluster"
		return out
	}
	prefix := strings.TrimSuffix(vcKey("local", "clusters", "", ""), "|")
	if name != "" {
		o := w.objects[vcKey("local", "clusters", "fleet-default", name)]
		if o == nil {
			return nil, notFound("clusters", name)
		}
		return json.Marshal(steveObject(o))
	}
	var keys []string
	for k := range w.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	data := []any{}
	for _, k := range keys {
		data = append(data, steveObject(w.objects[k]))
	}
	n := len(data)
	return json.Marshal(map[string]any{"data": data, "count": n, "revision": "1"})
}
