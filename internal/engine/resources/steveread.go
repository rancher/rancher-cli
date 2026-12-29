package resources

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// steveGetter returns the getter that reads Steve, and true. It returns false
// unless the Kubernetes API responded with 403 and the command's clients can
// read Rancher's root.
func (c getCmd) steveGetter(k8sErr error) (steve.Getter, bool) {
	if st, ok := clierr.HTTPStatus(k8sErr); !ok || st != http.StatusForbidden {
		return nil, false
	}
	roots, ok := c.clients.(engine.RootClientFactory)
	if !ok {
		return nil, false
	}
	return steve.RootFactoryGetter(roots), true
}

// steveRefused reports whether err is a 403 or 404 response from Steve.
func steveRefused(err error) bool {
	st, ok := clierr.HTTPStatus(err)
	return ok && (st == http.StatusForbidden || st == http.StatusNotFound)
}

// steveList reads through Steve, as the caller, the list that a Kubernetes
// List refused with k8sErr. It reads only for a row that sets
// SteveReadOnForbidden and only when k8sErr is a 403 from the Kubernetes API.
// cluster is the id of the cluster the Kubernetes API list was sent to; only
// the namespaces of that cluster are read. ns is the namespace of the list:
// the id of the cluster for projects and management nodes ("" for the
// projects or management nodes of every cluster), "" for settings, features
// and role templates, and the namespace of the objects for provisioning
// clusters and etcd snapshots. sel, nil for none, is applied here because Steve
// ignores a label selector, except for namespaces, whose items with a few
// fields only have labels the selector cannot judge: steveListAnswer applies
// it. In every other case, and when Steve responds with 403 or 404, the result
// is k8sErr.
func (c getCmd) steveList(ctx context.Context, cluster, ns string, sel labels.Selector, k8sErr error) ([]unstructured.Unstructured, error) {
	if !c.k.SteveReadOnForbidden {
		return nil, k8sErr
	}
	get, ok := c.steveGetter(k8sErr)
	if !ok {
		return nil, k8sErr
	}
	var items []unstructured.Unstructured
	var err error
	switch c.k.Key {
	case "managementcluster":
		items, err = steve.ClusterObjects(ctx, get)
	case "project":
		items, err = steve.ProjectObjects(ctx, get, ns)
	case "provisioningcluster", "etcdsnapshot", "managementnode", "setting", "feature", "roletemplate":
		items, err = steve.TypeObjects(ctx, get, c.k.SteveType(), ns)
	case "namespace":
		items, err = steve.NamespaceObjects(ctx, get, cluster)
	default:
		return nil, clierr.New(clierr.CodeGeneric, "internal error: the get command has no way to read a "+c.k.Name+" through the Steve API; report this as a defect in rancher-cli")
	}
	if err != nil {
		if steveRefused(err) {
			return nil, k8sErr
		}
		return nil, err
	}
	if sel != nil && c.k.Key != "namespace" {
		items = slices.DeleteFunc(items, func(item unstructured.Unstructured) bool {
			return !sel.Matches(labels.Set(item.GetLabels()))
		})
	}
	slices.SortFunc(items, func(a, b unstructured.Unstructured) int {
		if n := strings.Compare(a.GetNamespace(), b.GetNamespace()); n != 0 {
			return n
		}
		return strings.Compare(a.GetName(), b.GetName())
	})
	for i := range items {
		items[i] = unstructured.Unstructured{Object: steve.KubernetesObject(items[i].Object)}
	}
	return items, nil
}

// steveGet reads the object a Kubernetes Get refused with k8sErr through
// Steve, as the caller, under the same conditions as steveList. cluster is the
// id of the cluster the Kubernetes API request was sent to. ns is the
// namespace of the object: the id of its cluster for a project or a
// management node, "" for a cluster, a namespace, a setting, a feature or a
// role template, and the namespace of the object for a provisioning cluster or
// an etcd snapshot. When Steve responds with 403 or 404 the result is k8sErr,
// except while waiting: a Steve 404 there is NOT_FOUND, the object is gone, and
// the wait ends.
func (c getCmd) steveGet(ctx context.Context, cluster, ns, name string, waiting bool, k8sErr error) (*unstructured.Unstructured, error) {
	if !c.k.SteveReadOnForbidden {
		return nil, k8sErr
	}
	get, ok := c.steveGetter(k8sErr)
	if !ok {
		return nil, k8sErr
	}
	var obj *unstructured.Unstructured
	var err error
	switch c.k.Key {
	case "managementcluster":
		obj, err = steve.GetClusterObject(ctx, get, name)
	case "project":
		obj, err = steve.GetProject(ctx, get, ns, name)
	case "provisioningcluster", "etcdsnapshot", "managementnode", "setting", "feature", "roletemplate":
		obj, err = steve.GetTypeObject(ctx, get, c.k.SteveType(), ns, name)
	case "namespace":
		obj, err = steve.GetNamespaceObject(ctx, get, cluster, name)
	default:
		return nil, clierr.New(clierr.CodeGeneric, "internal error: the get command has no way to read a "+c.k.Name+" through the Steve API; report this as a defect in rancher-cli")
	}
	if err != nil {
		if st, ok := clierr.HTTPStatus(err); ok && st == http.StatusNotFound && waiting {
			return nil, c.steveNotFound(cluster, ns, name, err)
		}
		if steveRefused(err) {
			return nil, k8sErr
		}
		return nil, err
	}
	return &unstructured.Unstructured{Object: steve.KubernetesObject(obj.Object)}, nil
}

// NamespacesAfterForbidden lists the namespaces of cluster clusterID as the
// caller: the Kubernetes API's list across all namespaces, sent with the client
// that clients gives for that cluster, and, when the Kubernetes API refuses it (a 403
// with a Kubernetes Status), the namespaces the Steve API lists for the caller,
// read with the caller's credential through roots. viaSteve is true when the
// namespaces are the Steve API's; in them a namespace the caller cannot get has
// a few fields only (steve.ReadableInFull). When the Steve API responds with 403 or 404 the
// error is the Kubernetes API's. Only a 403 with a Kubernetes Status sends the
// request to the Steve API; steveGetter, which the generated get uses, sends it
// for any 403. The function takes the factories and the cluster
// id, not a client: no caller can hand it the client of another user.
func NamespacesAfterForbidden(ctx context.Context, clients engine.ClusterClientFactory, roots engine.RootClientFactory, clusterID string) (items []unstructured.Unstructured, viaSteve bool, err error) {
	client, err := clients.Cluster(ctx, clusterID)
	if err != nil {
		return nil, false, err
	}
	nsKind, _ := kinds.Lookup("namespace")
	list, err := client.List(ctx, nsKind.GVR, "", "")
	if err == nil {
		return list.Items, false, nil
	}
	items, err = steveNamespaces(ctx, roots, clusterID, err)
	if err != nil {
		return nil, false, err
	}
	return items, true, nil
}

// steveNamespaces reads the namespaces of cluster clusterID through the Steve
// API after the Kubernetes API's list failed with k8sErr, in the order of their
// names and in the Kubernetes shape. It reads only for a 403 with a Kubernetes
// Status. In every other case, and when the Steve API responds with 403 or 404,
// the result is k8sErr.
func steveNamespaces(ctx context.Context, roots engine.RootClientFactory, clusterID string, k8sErr error) ([]unstructured.Unstructured, error) {
	if !engine.RefusedByKubernetes(k8sErr) || roots == nil {
		return nil, k8sErr
	}
	items, err := steve.NamespaceObjects(ctx, steve.RootFactoryGetter(roots), clusterID)
	if err != nil {
		if steveRefused(err) {
			return nil, k8sErr
		}
		return nil, err
	}
	slices.SortFunc(items, func(a, b unstructured.Unstructured) int {
		return strings.Compare(a.GetName(), b.GetName())
	})
	for i := range items {
		items[i] = unstructured.Unstructured{Object: steve.KubernetesObject(items[i].Object)}
	}
	return items, nil
}

// steveNotFound is the NOT_FOUND error for an object when Steve responds with
// 404 to the request for it.
func (c getCmd) steveNotFound(cluster, ns, name string, cause error) error {
	hint := clierr.NewCommand("access clusters")
	switch c.k.Key {
	case "project":
		hint = clierr.NewCommand("access projects").FlagValue("--cluster", ns)
	case "provisioningcluster":
		hint = clierr.NewCommand("get provisioning-clusters").FlagValue("--namespace", ns)
	case "etcdsnapshot":
		hint = clierr.NewCommand("get etcd-snapshots").FlagValue("--namespace", ns)
	case "managementnode":
		hint = clierr.NewCommand("get management-nodes").FlagValue("--cluster", ns)
	case "setting":
		hint = clierr.NewCommand("get settings")
	case "feature":
		hint = clierr.NewCommand("get features")
	case "roletemplate":
		hint = clierr.NewCommand("get roletemplates")
	case "namespace":
		hint = clierr.NewCommand("get namespaces").FlagValue("--cluster", cluster)
	}
	return clierr.New(clierr.CodeNotFound, c.k.Name+" not found: "+clierr.ShellQuote(name)).
		WithHintCommand(hint).WithCause(cause)
}

// wrapSteveWait returns client unchanged for a row that does not set
// SteveReadOnForbidden. For a row that does, it returns a client whose Get
// calls steveGet once the Kubernetes Get has responded with 403. List and
// watch go to client. The returned client implements engine.ObjectWatcher only
// when client does. cluster is the id of the cluster client sends to.
func wrapSteveWait(c getCmd, client engine.ClusterClient, cluster, ns string) engine.ClusterClient {
	if !c.k.SteveReadOnForbidden {
		return client
	}
	base := newSteveWaitClient(c, client, cluster, ns)
	if w, ok := client.(engine.ObjectWatcher); ok {
		return &steveWatchWaitClient{steveWaitClient: base, watcher: w}
	}
	return base
}

// steveWaitClient is the client of a wait on a row that reads through Steve.
// After the Kubernetes Get responds with 403 once, it sends no more Kubernetes
// Gets: each later Get calls steveGet with that first 403 as the Kubernetes
// error.
type steveWaitClient struct {
	engine.ClusterClient
	read    func(ctx context.Context, name string, k8sErr error) (*unstructured.Unstructured, error)
	refused error
}

// newSteveWaitClient is the wait client of the object in ns, the namespace
// engine.WaitObject passes to every Get, on cluster.
func newSteveWaitClient(c getCmd, client engine.ClusterClient, cluster, ns string) *steveWaitClient {
	return &steveWaitClient{ClusterClient: client, read: func(ctx context.Context, name string, k8sErr error) (*unstructured.Unstructured, error) {
		return c.steveGet(ctx, cluster, ns, name, true, k8sErr)
	}}
}

func (w *steveWaitClient) Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if w.refused == nil {
		obj, err := w.ClusterClient.Get(ctx, gvr, ns, name)
		if st, ok := clierr.HTTPStatus(err); err == nil || !ok || st != http.StatusForbidden {
			return obj, err
		}
		w.refused = err
	}
	return w.read(ctx, name, w.refused)
}

// readThroughSteve reports whether a Get has read its object through the Steve API.
func (w *steveWaitClient) readThroughSteve() bool { return w.refused != nil }

// steveWatchWaitClient is steveWaitClient over a client that lists and
// watches one object.
type steveWatchWaitClient struct {
	*steveWaitClient
	watcher engine.ObjectWatcher
}

func (w *steveWatchWaitClient) ListObject(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, string, error) {
	return w.watcher.ListObject(ctx, gvr, ns, name)
}

func (w *steveWatchWaitClient) WatchObject(ctx context.Context, gvr schema.GroupVersionResource, ns, name, resourceVersion string, timeout time.Duration) (<-chan engine.ObjectEvent, error) {
	return w.watcher.WatchObject(ctx, gvr, ns, name, resourceVersion, timeout)
}

// ManagementClusterThroughSteve reads the management Cluster id through Steve
// and returns it in the shape the Kubernetes API returns it, ready to be
// updated: a caller whose role lets it read the cluster only through Steve
// (Cluster Owner) gets the same object a Kubernetes read gives other callers.
// The errors are those of steve.GetClusterObject.
func ManagementClusterThroughSteve(ctx context.Context, roots engine.RootClientFactory, id string) (*unstructured.Unstructured, error) {
	obj, err := steve.GetClusterObject(ctx, steve.RootFactoryGetter(roots), id)
	if err != nil {
		return nil, err
	}
	return &unstructured.Unstructured{Object: steve.KubernetesObject(obj.Object)}, nil
}

// EtcdSnapshotsAfterForbidden lists the etcd snapshots in namespace ns through
// Steve, as the caller, after the Kubernetes List of them failed with k8sErr,
// and returns them in the shape the Kubernetes API returns them: a caller whose
// role lets it read an etcd snapshot only by name (Cluster Owner) lists the ones
// it may read. It reads only when k8sErr is a 403 from the Kubernetes API. In
// every other case, and when Steve responds with 403 or 404, the result is
// k8sErr; any other error is that of steve.TypeObjects. Like steveList, it
// reads only while the etcdsnapshot row sets SteveReadOnForbidden.
func EtcdSnapshotsAfterForbidden(ctx context.Context, roots engine.RootClientFactory, ns string, k8sErr error) ([]unstructured.Unstructured, error) {
	k, ok := kinds.ByKey("etcdsnapshot")
	if !ok {
		return nil, clierr.New(clierr.CodeGeneric, "internal error: the etcd-snapshot kind is missing; report this as a defect in rancher-cli")
	}
	return steveEtcdSnapshots(ctx, k, roots, ns, k8sErr)
}

// steveEtcdSnapshots is EtcdSnapshotsAfterForbidden for the row k.
func steveEtcdSnapshots(ctx context.Context, k kinds.Kind, roots engine.RootClientFactory, ns string, k8sErr error) ([]unstructured.Unstructured, error) {
	if !k.SteveReadOnForbidden {
		return nil, k8sErr
	}
	if st, ok := clierr.HTTPStatus(k8sErr); !ok || st != http.StatusForbidden {
		return nil, k8sErr
	}
	items, err := steve.TypeObjects(ctx, steve.RootFactoryGetter(roots), k.SteveType(), ns)
	if err != nil {
		if steveRefused(err) {
			return nil, k8sErr
		}
		return nil, err
	}
	out := make([]unstructured.Unstructured, 0, len(items))
	for _, item := range items {
		out = append(out, unstructured.Unstructured{Object: steve.KubernetesObject(item.Object)})
	}
	return out, nil
}

// ManagementClustersAfterForbidden lists the management clusters through
// Steve, as the caller, after the Kubernetes List of them failed with k8sErr,
// and returns them in the shape the Kubernetes API returns them: a caller who
// cannot list the clusters through the Kubernetes API lists the ones its role
// lets it read. It reads only when k8sErr is a 403 from the Kubernetes API and
// the managementcluster row sets SteveReadOnForbidden. In every other case,
// and when Steve responds with 403 or 404, the result is k8sErr; any other
// error is that of steve.ClusterObjects.
func ManagementClustersAfterForbidden(ctx context.Context, roots engine.RootClientFactory, k8sErr error) ([]unstructured.Unstructured, error) {
	k, ok := kinds.ByKey("managementcluster")
	if !ok {
		return nil, clierr.New(clierr.CodeGeneric, "internal error: the cluster kind is missing; report this as a defect in rancher-cli")
	}
	return steveListAfterForbidden(k, roots, k8sErr, func(get steve.Getter) ([]unstructured.Unstructured, error) {
		return steve.ClusterObjects(ctx, get)
	})
}

// ProvisioningClustersAfterForbidden lists the provisioning clusters of every
// namespace through Steve, as the caller, after the Kubernetes List of them
// failed with k8sErr, under the conditions and with the results of
// ManagementClustersAfterForbidden; any other error is that of
// steve.TypeObjects.
func ProvisioningClustersAfterForbidden(ctx context.Context, roots engine.RootClientFactory, k8sErr error) ([]unstructured.Unstructured, error) {
	k, ok := kinds.ByKey("provisioningcluster")
	if !ok {
		return nil, clierr.New(clierr.CodeGeneric, "internal error: the provisioning-cluster kind is missing; report this as a defect in rancher-cli")
	}
	return steveListAfterForbidden(k, roots, k8sErr, func(get steve.Getter) ([]unstructured.Unstructured, error) {
		return steve.TypeObjects(ctx, get, k.SteveType(), "")
	})
}

// ProvisioningClusterAfterForbidden reads the provisioning cluster ns/name
// through Steve, as the caller, after the Kubernetes Get of it failed with
// k8sErr, under the conditions and with the results of
// ManagementClustersAfterForbidden: Rancher gives a cluster's owner and
// members get on its provisioning cluster through Steve only. A Steve 403 or
// 404 returns k8sErr; any other error is that of steve.GetTypeObject.
func ProvisioningClusterAfterForbidden(ctx context.Context, roots engine.RootClientFactory, ns, name string, k8sErr error) (*unstructured.Unstructured, error) {
	k, ok := kinds.ByKey("provisioningcluster")
	if !ok {
		return nil, clierr.New(clierr.CodeGeneric, "internal error: the provisioning-cluster kind is missing; report this as a defect in rancher-cli")
	}
	items, err := steveListAfterForbidden(k, roots, k8sErr, func(get steve.Getter) ([]unstructured.Unstructured, error) {
		obj, err := steve.GetTypeObject(ctx, get, k.SteveType(), ns, name)
		if err != nil {
			return nil, err
		}
		return []unstructured.Unstructured{*obj}, nil
	})
	if err != nil {
		return nil, err
	}
	return &items[0], nil
}

// SettingAfterForbidden reads the Rancher setting name through the Steve API,
// as the caller, after the Kubernetes Get of it failed with k8sErr, and returns
// it in the shape that the Kubernetes API returns it. Rancher's RBAC lets a
// standard user get settings, but Rancher's proxy to the local cluster refuses
// them to a caller who cannot get the local cluster. It reads only when k8sErr
// has HTTP status 403 and roots is not nil; the body of k8sErr can be a
// Kubernetes Status or not, because the proxy's refusal can have none. A Steve
// 403 or 404 returns k8sErr; any other error is that of steve.GetTypeObject.
func SettingAfterForbidden(ctx context.Context, roots engine.RootClientFactory, name string, k8sErr error) (*unstructured.Unstructured, error) {
	k, err := settingRow()
	if err != nil {
		return nil, err
	}
	if st, ok := clierr.HTTPStatus(k8sErr); !ok || st != http.StatusForbidden || roots == nil {
		return nil, k8sErr
	}
	obj, err := steve.GetTypeObject(ctx, steve.RootFactoryGetter(roots), k.SteveType(), "", name)
	if err != nil {
		if steveRefused(err) {
			return nil, k8sErr
		}
		return nil, err
	}
	return &unstructured.Unstructured{Object: steve.KubernetesObject(obj.Object)}, nil
}

// GetSetting reads the Rancher setting name through the Kubernetes API with the
// client local and, after a 403, as SettingAfterForbidden reads it. Its errors
// are those of the Kubernetes Get, or of SettingAfterForbidden after a 403.
func GetSetting(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory, name string) (*unstructured.Unstructured, error) {
	k, err := settingRow()
	if err != nil {
		return nil, err
	}
	obj, err := local.Get(ctx, k.GVR, "", name)
	if err == nil {
		return obj, nil
	}
	return SettingAfterForbidden(ctx, roots, name, err)
}

// settingRow is the row of the Rancher setting.
func settingRow() (kinds.Kind, error) {
	k, ok := kinds.ByKey("setting")
	if !ok {
		return kinds.Kind{}, clierr.New(clierr.CodeGeneric, "internal error: the setting kind is missing; report this as a defect in rancher-cli")
	}
	return k, nil
}

// NodeDriversAfterForbidden lists the Rancher node drivers through the Steve
// API, as the caller, after the Kubernetes List of them failed with k8sErr, and
// returns them in the shape that the Kubernetes API returns them, in the order
// of their names. Rancher's RBAC lets the User global role, and any global role
// with a rule for node drivers, get and list them, but Rancher's proxy to the
// local cluster refuses them to a caller who cannot get the local cluster. It
// reads only when k8sErr has HTTP status 403 and roots is not nil; the body of
// k8sErr can be a Kubernetes Status or not, because the proxy's refusal can
// have none. A Steve 403 or 404 returns k8sErr; any other error is that of
// steve.TypeObjects.
func NodeDriversAfterForbidden(ctx context.Context, roots engine.RootClientFactory, k8sErr error) (*unstructured.UnstructuredList, error) {
	k, err := nodeDriverRow()
	if err != nil {
		return nil, err
	}
	if st, ok := clierr.HTTPStatus(k8sErr); !ok || st != http.StatusForbidden || roots == nil {
		return nil, k8sErr
	}
	items, err := steve.TypeObjects(ctx, steve.RootFactoryGetter(roots), k.SteveType(), "")
	if err != nil {
		if steveRefused(err) {
			return nil, k8sErr
		}
		return nil, err
	}
	out := &unstructured.UnstructuredList{Items: make([]unstructured.Unstructured, 0, len(items))}
	for _, item := range items {
		out.Items = append(out.Items, unstructured.Unstructured{Object: steve.KubernetesObject(item.Object)})
	}
	slices.SortFunc(out.Items, func(a, b unstructured.Unstructured) int {
		return strings.Compare(a.GetName(), b.GetName())
	})
	return out, nil
}

// ListNodeDrivers lists the Rancher node drivers through the Kubernetes API
// with the client local and, after a 403, as NodeDriversAfterForbidden reads
// them. refused is the Kubernetes error of that 403 when the list came from the
// Steve API, and nil when the Kubernetes API listed the drivers. The Steve API
// lists only the node drivers that the caller may get, so a driver that is not
// in that list may exist, and a caller that needs a driver by name returns
// refused when it is missing. err is the error of the Kubernetes List, or of
// NodeDriversAfterForbidden after a 403.
func ListNodeDrivers(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory) (list *unstructured.UnstructuredList, refused error, err error) {
	k, err := nodeDriverRow()
	if err != nil {
		return nil, nil, err
	}
	list, err = local.List(ctx, k.GVR, "", "")
	if err == nil {
		return list, nil, nil
	}
	k8sErr := err
	list, err = NodeDriversAfterForbidden(ctx, roots, k8sErr)
	if err != nil {
		return nil, nil, err
	}
	return list, k8sErr, nil
}

// ListManagementNodes lists the management nodes of the cluster clusterID
// through the Kubernetes API with the client local and, after a 403, through
// the Steve API as the caller, in the shape that the Kubernetes API returns
// them and in the order of their names. Rancher's RBAC lets a Cluster Owner, a
// Cluster Member and the View Nodes and Manage Nodes roles list the management
// nodes of a cluster, but Rancher's proxy to the local cluster refuses them to
// a caller who cannot get the local cluster. It reads Steve only when the
// Kubernetes error has HTTP status 403 and roots is not nil; the body of that
// error can be a Kubernetes Status or not, because the proxy's refusal can have
// none. refused is the Kubernetes error of that 403 when the list came from the
// Steve API, and nil when the Kubernetes API listed the nodes. The Steve API
// lists only the nodes that the caller may get. A node that is not in that
// list may exist. err is the error of the Kubernetes List, which is returned
// unchanged for any status but 403, or of the Steve list: a Steve 403 or 404
// returns the Kubernetes error and any other error is that of
// steve.TypeObjects. An empty clusterID is refused before any request, because
// the reader never lists the nodes of every cluster.
func ListManagementNodes(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory, clusterID string) (list *unstructured.UnstructuredList, refused error, err error) {
	if clusterID == "" {
		return nil, nil, clierr.New(clierr.CodeGeneric, "internal error: the management nodes are listed for one cluster at a time; report this as a defect in rancher-cli")
	}
	k, err := managementNodeRow()
	if err != nil {
		return nil, nil, err
	}
	list, err = local.List(ctx, k.GVR, clusterID, "")
	if err == nil {
		return list, nil, nil
	}
	k8sErr := err
	items, err := managementNodesAfterForbidden(ctx, roots, clusterID, k8sErr)
	if err != nil {
		return nil, nil, err
	}
	slices.SortFunc(items, func(a, b unstructured.Unstructured) int {
		return strings.Compare(a.GetName(), b.GetName())
	})
	return &unstructured.UnstructuredList{Items: items}, k8sErr, nil
}

// managementNodesAfterForbidden lists the management nodes of the cluster
// clusterID through the Steve API, as the caller, after the Kubernetes List of
// them failed with k8sErr, as ListManagementNodes describes.
func managementNodesAfterForbidden(ctx context.Context, roots engine.RootClientFactory, clusterID string, k8sErr error) ([]unstructured.Unstructured, error) {
	k, err := managementNodeRow()
	if err != nil {
		return nil, err
	}
	if roots == nil {
		return nil, k8sErr
	}
	return steveListAfterForbidden(k, roots, k8sErr, func(get steve.Getter) ([]unstructured.Unstructured, error) {
		return steve.TypeObjects(ctx, get, k.SteveType(), clusterID)
	})
}

// ListFeatures lists the Rancher features through the Kubernetes API with the
// client local and, after a 403, through the Steve API as the caller, in the
// shape that the Kubernetes API returns them and in the order of their names.
// Rancher's RBAC lets every standard user get and list features, but Rancher's
// proxy to the local cluster refuses them to a caller who cannot get the local
// cluster. It reads Steve only when the Kubernetes error has HTTP status 403
// and roots is not nil; the body of that error can be a Kubernetes Status or
// not, because the proxy's refusal can have none. A Steve 403 or 404 returns the
// Kubernetes error; any other error is that of steve.TypeObjects.
func ListFeatures(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory) (*unstructured.UnstructuredList, error) {
	k, err := featureRow()
	if err != nil {
		return nil, err
	}
	list, err := local.List(ctx, k.GVR, "", "")
	if err == nil {
		return list, nil
	}
	return FeaturesAfterForbidden(ctx, roots, err)
}

// FeaturesAfterForbidden lists the Rancher features through the Steve API, as
// the caller, after the Kubernetes List of them failed with k8sErr, as
// ListFeatures describes.
func FeaturesAfterForbidden(ctx context.Context, roots engine.RootClientFactory, k8sErr error) (*unstructured.UnstructuredList, error) {
	k, err := featureRow()
	if err != nil {
		return nil, err
	}
	if roots == nil {
		return nil, k8sErr
	}
	items, err := steveListAfterForbidden(k, roots, k8sErr, func(get steve.Getter) ([]unstructured.Unstructured, error) {
		return steve.TypeObjects(ctx, get, k.SteveType(), "")
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(items, func(a, b unstructured.Unstructured) int {
		return strings.Compare(a.GetName(), b.GetName())
	})
	return &unstructured.UnstructuredList{Items: items}, nil
}

// GetFeature gets the Rancher feature name through the Kubernetes API with the
// client local. After a 403 it reads the Steve API as the caller and returns
// the feature in the Kubernetes shape. Any other Kubernetes error, a nil roots,
// a Steve 403 or 404 and an empty Steve list return the Kubernetes error. Any
// other Steve error is returned. A get through Steve can respond with 404 for a
// feature that does not exist and for one that the caller may not get. A list
// tells the two apart. The User and User Base global roles may get every
// feature. A name that is not in a list with items is NOT_FOUND.
func GetFeature(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory, name string) (*unstructured.Unstructured, error) {
	k, err := featureRow()
	if err != nil {
		return nil, err
	}
	obj, err := local.Get(ctx, k.GVR, "", name)
	if err == nil {
		return obj, nil
	}
	k8sErr := err
	list, err := FeaturesAfterForbidden(ctx, roots, k8sErr)
	if err != nil {
		return nil, err
	}
	if len(list.Items) == 0 {
		return nil, k8sErr
	}
	for i := range list.Items {
		if list.Items[i].GetName() == name {
			return &list.Items[i], nil
		}
	}
	return nil, clierr.New(clierr.CodeNotFound, "feature not found: "+clierr.ShellQuote(name)).
		WithHintCommand(clierr.NewCommand("get features"))
}

// RoleTemplateAfterForbidden reads the role template name through the Steve
// API, as the caller, after the Kubernetes Get of it failed with k8sErr, and
// returns it in the shape that the Kubernetes API returns it. Rancher's RBAC
// lets the User global role get role templates, but Rancher's proxy to the
// local cluster refuses them to a caller who cannot get the local cluster. It
// reads only when k8sErr has HTTP status 403 and roots is not nil; the body of
// k8sErr can be a Kubernetes Status or not, because the proxy's refusal can
// have none. A Steve 403 or 404 returns k8sErr, and a Steve 404 is never
// NOT_FOUND: Steve can respond with 404 for a role template that the caller
// may not get, and a caller that checks a role before a write must not refuse
// one that the server would accept. Any other error is that of
// steve.GetTypeObject.
func RoleTemplateAfterForbidden(ctx context.Context, roots engine.RootClientFactory, name string, k8sErr error) (*unstructured.Unstructured, error) {
	k, err := roleTemplateRow()
	if err != nil {
		return nil, err
	}
	if roots == nil {
		return nil, k8sErr
	}
	items, err := steveListAfterForbidden(k, roots, k8sErr, func(get steve.Getter) ([]unstructured.Unstructured, error) {
		obj, err := steve.GetTypeObject(ctx, get, k.SteveType(), "", name)
		if err != nil {
			return nil, err
		}
		return []unstructured.Unstructured{*obj}, nil
	})
	if err != nil {
		return nil, err
	}
	return &items[0], nil
}

// GetRoleTemplate gets the role template name through the Kubernetes API with
// the client local and, after a 403, as RoleTemplateAfterForbidden reads it.
// Its errors are those of the Kubernetes Get, or of RoleTemplateAfterForbidden
// after a 403.
func GetRoleTemplate(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory, name string) (*unstructured.Unstructured, error) {
	k, err := roleTemplateRow()
	if err != nil {
		return nil, err
	}
	obj, err := local.Get(ctx, k.GVR, "", name)
	if err == nil {
		return obj, nil
	}
	return RoleTemplateAfterForbidden(ctx, roots, name, err)
}

// ListRoleTemplates lists the role templates through the Kubernetes API with
// the client local and, after a 403, through the Steve API as the caller, in
// the shape that the Kubernetes API returns them and in the order of their
// names. Rancher's RBAC lets the User global role list role templates, but
// Rancher's proxy to the local cluster refuses them to a caller who cannot get
// the local cluster. It reads Steve only when the Kubernetes error has HTTP
// status 403 and roots is not nil; the body of that error can be a Kubernetes
// Status or not, because the proxy's refusal can have none. A Steve 403 or 404
// returns the Kubernetes error; any other error is that of steve.TypeObjects.
// The Steve API lists only the role templates that the caller may get. A role
// template that is not in that list may exist.
func ListRoleTemplates(ctx context.Context, local engine.ClusterClient, roots engine.RootClientFactory) (*unstructured.UnstructuredList, error) {
	k, err := roleTemplateRow()
	if err != nil {
		return nil, err
	}
	list, err := local.List(ctx, k.GVR, "", "")
	if err == nil {
		return list, nil
	}
	return RoleTemplatesAfterForbidden(ctx, roots, err)
}

// RoleTemplatesAfterForbidden lists the role templates through the Steve API,
// as the caller, after the Kubernetes List of them failed with k8sErr, as
// ListRoleTemplates describes, with the same limit: the list has only the role
// templates that the caller may get.
func RoleTemplatesAfterForbidden(ctx context.Context, roots engine.RootClientFactory, k8sErr error) (*unstructured.UnstructuredList, error) {
	k, err := roleTemplateRow()
	if err != nil {
		return nil, err
	}
	if roots == nil {
		return nil, k8sErr
	}
	items, err := steveListAfterForbidden(k, roots, k8sErr, func(get steve.Getter) ([]unstructured.Unstructured, error) {
		return steve.TypeObjects(ctx, get, k.SteveType(), "")
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(items, func(a, b unstructured.Unstructured) int {
		return strings.Compare(a.GetName(), b.GetName())
	})
	return &unstructured.UnstructuredList{Items: items}, nil
}

// roleTemplateRow is the row of the Rancher role template.
func roleTemplateRow() (kinds.Kind, error) {
	k, ok := kinds.ByKey("roletemplate")
	if !ok {
		return kinds.Kind{}, clierr.New(clierr.CodeGeneric, "internal error: the role template kind is missing; report this as a defect in rancher-cli")
	}
	return k, nil
}

// featureRow is the row of the Rancher feature.
func featureRow() (kinds.Kind, error) {
	k, ok := kinds.ByKey("feature")
	if !ok {
		return kinds.Kind{}, clierr.New(clierr.CodeGeneric, "internal error: the feature kind is missing; report this as a defect in rancher-cli")
	}
	return k, nil
}

// nodeDriverRow is the row of the Rancher node driver.
func nodeDriverRow() (kinds.Kind, error) {
	k, ok := kinds.ByKey("nodedriver")
	if !ok {
		return kinds.Kind{}, clierr.New(clierr.CodeGeneric, "internal error: the node driver kind is missing; report this as a defect in rancher-cli")
	}
	return k, nil
}

// managementNodeRow is the row of the Rancher management node.
func managementNodeRow() (kinds.Kind, error) {
	k, ok := kinds.ByKey("managementnode")
	if !ok {
		return kinds.Kind{}, clierr.New(clierr.CodeGeneric, "internal error: the management node kind is missing; report this as a defect in rancher-cli")
	}
	return k, nil
}

// steveListAfterForbidden is the common part of the readers above for the row
// k: it calls read with the Steve getter only after a Kubernetes 403 and while
// the row sets SteveReadOnForbidden, and returns the objects in the Kubernetes
// shape.
func steveListAfterForbidden(k kinds.Kind, roots engine.RootClientFactory, k8sErr error, read func(steve.Getter) ([]unstructured.Unstructured, error)) ([]unstructured.Unstructured, error) {
	if !k.SteveReadOnForbidden {
		return nil, k8sErr
	}
	if st, ok := clierr.HTTPStatus(k8sErr); !ok || st != http.StatusForbidden {
		return nil, k8sErr
	}
	items, err := read(steve.RootFactoryGetter(roots))
	if err != nil {
		if steveRefused(err) {
			return nil, k8sErr
		}
		return nil, err
	}
	out := make([]unstructured.Unstructured, 0, len(items))
	for _, item := range items {
		out = append(out, unstructured.Unstructured{Object: steve.KubernetesObject(item.Object)})
	}
	return out, nil
}
