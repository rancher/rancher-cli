package k3k

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"k8s.io/apimachinery/pkg/api/resource"
)

// The flags of create k3k-cluster that set a field of the k3k Cluster.
const (
	flagMode                = "mode"
	flagServers             = "servers"
	flagAgents              = "agents"
	flagVersion             = "k8s-version"
	flagPersistenceType     = "persistence-type"
	flagStorageClassName    = "storage-class-name"
	flagStorageRequestSize  = "storage-request-size"
	flagClusterCIDR         = "cluster-cidr"
	flagServiceCIDR         = "service-cidr"
	flagClusterDNS          = "cluster-dns"
	flagTLSSAN              = "tls-san"
	flagExpose              = "expose"
	flagServerPort          = "server-port"
	flagEtcdPort            = "etcd-port"
	flagIngressClassName    = "ingress-class-name"
	flagServerArg           = "server-arg"
	flagAgentArg            = "agent-arg"
	flagServerEnv           = "server-env"
	flagAgentEnv            = "agent-env"
	flagNodeSelector        = "node-selector"
	flagSyncIngresses       = "sync-ingresses"
	flagSyncPriorityClasses = "sync-priority-classes"
	flagSyncStorageClasses  = "sync-storage-classes"
)

// The wait flags of create k3k-cluster.
const (
	flagWait    = "wait"
	flagTimeout = "timeout"
)

// defaultTimeout is the default --timeout of create k3k-cluster: the first
// start of a virtual cluster pulls the K3s server image on the host.
const defaultTimeout = 10 * time.Minute

// fieldFlags are the flags that set a field of the k3k Cluster, in the order
// help lists them.
func fieldFlags() []runtime.ArgSpec {
	return []runtime.ArgSpec{
		{Name: flagMode, Type: "string", Enum: Modes, Desc: "virtual cluster `mode`; immutable (default: shared, or the mode that the namespace's policy allows)"},
		{Name: flagServers, Type: "string", Desc: "`number` of K3s server pods, at least 1 (default 1)"},
		{Name: flagAgents, Type: "string", Desc: "`number` of K3s agent pods; only with --mode virtual (default 0)"},
		{Name: flagVersion, Type: "string", Desc: "K3s `version`, e.g. v1.35.10-k3s1 or v1.35.10+k3s1 (default: the version of the host cluster)"},
		{Name: flagPersistenceType, Type: "string", Enum: PersistenceTypes, Desc: "server storage `type`: dynamic (a PersistentVolumeClaim) or ephemeral (default dynamic)"},
		{Name: flagStorageClassName, Type: "string", Desc: "StorageClass `name` of the server's PersistentVolumeClaim; omit for the default StorageClass"},
		{Name: flagStorageRequestSize, Type: "string", Desc: "storage `size` of the server's PersistentVolumeClaim, a Kubernetes quantity; immutable (default 2G)"},
		{Name: flagClusterCIDR, Type: "string", Desc: "pod network `cidr` of the virtual cluster; immutable"},
		{Name: flagServiceCIDR, Type: "string", Desc: "service network `cidr` of the virtual cluster; immutable"},
		{Name: flagClusterDNS, Type: "string", Desc: "IP `address` of the DNS service of the virtual cluster; immutable"},
		{Name: flagTLSSAN, Type: "stringSlice", Desc: "extra `host` name or IP address that the API server's certificate is valid for (repeatable)"},
		{Name: flagExpose, Type: "string", Enum: ExposeTypes, Desc: "exposure `type` of the API server outside the host cluster (default none)"},
		{Name: flagServerPort, Type: "string", Desc: "port `number` that the API server is exposed on; only with --expose load-balancer or node-port"},
		{Name: flagEtcdPort, Type: "string", Desc: "port `number` that etcd is exposed on; only with --expose load-balancer or node-port"},
		{Name: flagIngressClassName, Type: "string", Desc: "IngressClass `name` of the API server's Ingress; only with --expose ingress"},
		{Name: flagServerArg, Type: "stringSlice", Desc: "extra K3s server argument `text` (repeatable)"},
		{Name: flagAgentArg, Type: "stringSlice", Desc: "extra K3s agent argument `text`; only with --mode virtual (repeatable)"},
		{Name: flagServerEnv, Type: "stringSlice", Desc: "environment variable `key=value` of the server pods (repeatable)"},
		{Name: flagAgentEnv, Type: "stringSlice", Desc: "environment variable `key=value` of the agent pods; only with --mode virtual (repeatable)"},
		{Name: flagNodeSelector, Type: "stringSlice", Desc: "host node label `key=value` that the pods are scheduled on (repeatable); refused in a namespace under a policy"},
		{Name: flagSyncIngresses, Type: "bool", Desc: "turn on k3k's sync of Ingresses; only in shared mode; refused in a namespace under a policy"},
		{Name: flagSyncPriorityClasses, Type: "bool", Desc: "turn on k3k's sync of PriorityClasses; only in shared mode; refused in a namespace under a policy"},
		{Name: flagSyncStorageClasses, Type: "bool", Desc: "turn on k3k's sync of StorageClasses; refused in a namespace under a policy"},
	}
}

// waitFlags are --wait and --timeout.
func waitFlags() []runtime.ArgSpec {
	return []runtime.ArgSpec{
		{Name: flagWait, Type: "bool", Desc: "wait until the k3k Cluster is ready (default true; --wait=false returns once it is created)"},
		{Name: flagTimeout, Type: "string", Desc: "wait `timeout`, a positive duration, e.g. 15m (default 10m)"},
	}
}

// syncFlags maps each sync flag to its field under spec.sync.
var syncFlags = []struct{ flag, field string }{
	{flagSyncIngresses, "ingresses"},
	{flagSyncPriorityClasses, "priorityClasses"},
	{flagSyncStorageClasses, "storageClasses"},
}

// options is what the flags ask for: the spec they write, and what the
// checks that need the namespace's policy or the host's k3k version read.
type options struct {
	spec map[string]any
	// typed lists the field flags given on the command line.
	typed []string
	// expose is --expose as typed, "" when not given.
	expose string
	// warnings are the preview warnings of the flag values: a node port that
	// k3k does not expose.
	warnings []string
}

// wait is what --wait and --timeout ask for.
type wait struct {
	on      bool
	timeout time.Duration
	text    string
}

// readWait reads --wait and --timeout of create k3k-cluster: the wait is on
// unless --wait=false is given, --timeout is a positive duration (default
// 10m), and --wait=false with --timeout is refused.
func readWait(in runtime.Input) (wait, error) {
	return readWaitWith(in, defaultTimeout, "10m")
}

// readWaitWith is readWait with the default timeout and its text.
func readWaitWith(in runtime.Input, def time.Duration, defText string) (wait, error) {
	if in.IsSet(flagWait) && !in.Bool(flagWait) {
		if in.String(flagTimeout) != "" {
			return wait{}, clierr.New(clierr.CodeValidation, "--wait=false conflicts with --timeout; remove one")
		}
		return wait{}, nil
	}
	d, err := runtime.DurationFlag(in, flagTimeout, def, "15m")
	if err != nil {
		return wait{}, err
	}
	text := in.String(flagTimeout)
	if text == "" {
		text = defText
	}
	return wait{on: true, timeout: d, text: text}, nil
}

// readOptions reads the field flags and refuses, before any request, a value
// k3k cannot take and a combination that does not depend on the namespace's
// policy. A flag that is not given sets no field: the server's default
// applies.
func readOptions(in runtime.Input) (options, error) {
	o := options{spec: map[string]any{}}
	for _, f := range fieldFlags() {
		if in.IsSet(f.Name) {
			o.typed = append(o.typed, f.Name)
		}
	}
	if v := in.String(flagMode); v != "" {
		o.spec["mode"] = v
	}
	if err := readCount(flagServers, in.String(flagServers), 1, o.spec, "servers"); err != nil {
		return options{}, err
	}
	if err := readCount(flagAgents, in.String(flagAgents), 0, o.spec, "agents"); err != nil {
		return options{}, err
	}
	if v := in.String(flagVersion); v != "" {
		// The image tag of the K3s server: Rancher's release list and
		// create cluster write the + form, the tag has - in its place.
		o.spec["version"] = strings.ReplaceAll(v, "+", "-")
	}
	if err := readPersistence(in, o.spec); err != nil {
		return options{}, err
	}
	for _, c := range []struct{ flag, field, value string }{
		{flagClusterCIDR, "clusterCIDR", in.String(flagClusterCIDR)},
		{flagServiceCIDR, "serviceCIDR", in.String(flagServiceCIDR)},
	} {
		if v := c.value; v != "" {
			if _, err := netip.ParsePrefix(v); err != nil {
				return options{}, clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s %q is not a CIDR, e.g. 10.52.0.0/16", c.flag, v))
			}
			o.spec[c.field] = v
		}
	}
	if v := in.String(flagClusterDNS); v != "" {
		if _, err := netip.ParseAddr(v); err != nil {
			return options{}, clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s %q is not an IP address, e.g. 10.53.0.10", flagClusterDNS, v))
		}
		o.spec["clusterDNS"] = v
	}
	if sans := in.Strings(flagTLSSAN); len(sans) > 0 {
		o.spec["tlsSANs"] = stringList(sans)
	}
	if err := o.readExpose(in, in.Strings(flagTLSSAN)); err != nil {
		return options{}, err
	}
	for _, c := range []struct {
		field  string
		values []string
	}{{"serverArgs", in.Strings(flagServerArg)}, {"agentArgs", in.Strings(flagAgentArg)}} {
		if len(c.values) > 0 {
			o.spec[c.field] = stringList(c.values)
		}
	}
	for _, c := range []struct {
		flag, field string
		values      []string
	}{{flagServerEnv, "serverEnvs", in.Strings(flagServerEnv)}, {flagAgentEnv, "agentEnvs", in.Strings(flagAgentEnv)}} {
		envs, err := readEnvs(c.flag, c.values)
		if err != nil {
			return options{}, err
		}
		if len(envs) > 0 {
			o.spec[c.field] = envs
		}
	}
	if pairs := in.Strings(flagNodeSelector); len(pairs) > 0 {
		sel := map[string]any{}
		for _, p := range pairs {
			key, value, err := keyValue(flagNodeSelector, p)
			if err != nil {
				return options{}, err
			}
			if _, dup := sel[key]; dup {
				return options{}, clierr.New(clierr.CodeValidation, fmt.Sprintf("the label %q is given twice in --%s; give each label once", key, flagNodeSelector))
			}
			sel[key] = value
		}
		o.spec["nodeSelector"] = sel
	}
	for _, s := range syncFlags {
		if in.IsSet(s.flag) {
			setNested(o.spec, in.Bool(s.flag), "sync", s.field, "enabled")
		}
	}
	return o, nil
}

// readCount reads the value v of a count flag into spec[field]: a whole
// number of at least lowest.
func readCount(flag, v string, lowest int64, spec map[string]any, field string) error {
	if v == "" {
		return nil
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil || n < lowest {
		return clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s %q is not a whole number of at least %d", flag, v, lowest))
	}
	spec[field] = n
	return nil
}

// readPort reads the value v of a port flag: a whole number from 1 to 65535.
func readPort(flag, v string) (int64, bool, error) {
	if v == "" {
		return 0, false, nil
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil || n < 1 || n > 65535 {
		return 0, false, clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s %q is not a port number from 1 to 65535", flag, v))
	}
	return n, true, nil
}

// readPersistence reads --persistence-type, --storage-class-name and
// --storage-request-size into spec.persistence. The last two set the
// PersistentVolumeClaim of dynamic persistence and are refused with
// ephemeral.
func readPersistence(in runtime.Input, spec map[string]any) error {
	typ := in.String(flagPersistenceType)
	class := in.String(flagStorageClassName)
	size := in.String(flagStorageRequestSize)
	if typ == "ephemeral" {
		for _, f := range []struct{ flag, value string }{{flagStorageClassName, class}, {flagStorageRequestSize, size}} {
			if f.value != "" {
				return clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s conflicts with --%s ephemeral, which has no PersistentVolumeClaim; remove --%s or --%s", f.flag, flagPersistenceType, f.flag, flagPersistenceType))
			}
		}
	}
	if typ != "" {
		setNested(spec, typ, "persistence", "type")
	}
	if class != "" {
		setNested(spec, class, "persistence", "storageClassName")
	}
	if size != "" {
		q, err := resource.ParseQuantity(size)
		if err != nil || q.Sign() <= 0 {
			return clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s %q is not a positive Kubernetes quantity, e.g. 5Gi", flagStorageRequestSize, size))
		}
		setNested(spec, size, "persistence", "storageRequestSize")
	}
	return nil
}

// readExpose reads --expose and the flags of each exposure into spec.expose.
// --server-port and --etcd-port need load-balancer or node-port,
// --ingress-class-name needs ingress, a node port outside NodePortFirst to
// NodePortLast gets a warning (k3k does not expose such a port, as the
// Rancher UI says), and ingress needs a DNS name among the
// --tls-san values: the Ingress routes by host name, and the controller
// refuses an Ingress exposure without one only after the create.
func (o *options) readExpose(in runtime.Input, sans []string) error {
	o.expose = in.String(flagExpose)
	serverPort, hasServerPort, err := readPort(flagServerPort, in.String(flagServerPort))
	if err != nil {
		return err
	}
	etcdPort, hasEtcdPort, err := readPort(flagEtcdPort, in.String(flagEtcdPort))
	if err != nil {
		return err
	}
	ports := o.expose == "load-balancer" || o.expose == "node-port"
	for _, f := range []struct {
		flag string
		set  bool
	}{{flagServerPort, hasServerPort}, {flagEtcdPort, hasEtcdPort}} {
		if f.set && !ports {
			return clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s needs --%s load-balancer or --%s node-port", f.flag, flagExpose, flagExpose))
		}
	}
	if o.expose == "node-port" {
		for _, f := range []struct {
			flag, what string
			port       int64
			set        bool
		}{{flagServerPort, "the API server", serverPort, hasServerPort}, {flagEtcdPort, "etcd", etcdPort, hasEtcdPort}} {
			if f.set && (f.port < NodePortFirst || f.port > NodePortLast) {
				o.warnings = append(o.warnings, fmt.Sprintf("--%s %d is outside %d-%d: k3k does not expose %s on a node port",
					f.flag, f.port, NodePortFirst, NodePortLast, f.what))
			}
		}
	}
	class := in.String(flagIngressClassName)
	if class != "" && o.expose != "ingress" {
		return clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s needs --%s ingress", flagIngressClassName, flagExpose))
	}
	field, ok := exposeFields[o.expose]
	if !ok {
		return nil
	}
	if o.expose == "ingress" && !slices.ContainsFunc(sans, isDNSName) {
		return clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s ingress needs the host name of the Ingress in --%s, e.g. --%s vc.example.com", flagExpose, flagTLSSAN, flagTLSSAN))
	}
	exposure := map[string]any{}
	if hasServerPort {
		exposure["serverPort"] = serverPort
	}
	if hasEtcdPort {
		exposure["etcdPort"] = etcdPort
	}
	if class != "" {
		exposure["ingressClassName"] = class
	}
	setNested(o.spec, exposure, "expose", field)
	return nil
}

// isDNSName reports whether a --tls-san value is a host name, not an IP
// address.
func isDNSName(s string) bool {
	_, err := netip.ParseAddr(s)
	return err != nil && s != ""
}

// readEnvs reads the values of a repeatable key=value flag into the
// {name, value} list of an environment field.
func readEnvs(flag string, values []string) ([]any, error) {
	var envs []any
	seen := map[string]bool{}
	for _, p := range values {
		key, value, err := keyValue(flag, p)
		if err != nil {
			return nil, err
		}
		if seen[key] {
			return nil, clierr.New(clierr.CodeValidation, fmt.Sprintf("the variable %q is given twice in --%s; give each variable once", key, flag))
		}
		seen[key] = true
		envs = append(envs, map[string]any{"name": key, "value": value})
	}
	return envs, nil
}

// keyValue splits one key=value entry; the key is required, the value may
// be empty.
func keyValue(flag, entry string) (string, string, error) {
	key, value, ok := strings.Cut(entry, "=")
	if !ok || key == "" {
		return "", "", clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s %q is not key=value", flag, entry))
	}
	return key, value, nil
}

// stringList converts flag values to the list form of an unstructured
// object.
func stringList(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// setNested sets value at path in m, creating the maps on the way.
func setNested(m map[string]any, value any, path ...string) {
	for _, p := range path[:len(path)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[p] = next
		}
		m = next
	}
	m[path[len(path)-1]] = value
}

// typedFlag reports whether the flag was given.
func (o options) typedFlag(flag string) bool { return slices.Contains(o.typed, flag) }

// mode is the mode that the k3k Cluster gets: the mode that the options write,
// or the CRD's default.
func (o options) mode() string {
	if m, ok := o.spec["mode"].(string); ok && m != "" {
		return m
	}
	return "shared"
}

// checkMode refuses the flags that the mode does not take, once the mode is
// known (typed, or copied from the namespace's policy): the agent flags
// outside virtual mode, where k3k ignores spec.agents; the Ingress and
// PriorityClass sync outside shared mode, as the Rancher UI shows them; and
// the hcp mode without an exposure of the API server, which the Rancher UI
// requires because the worker nodes of an hcp cluster run outside the host
// cluster.
func (o options) checkMode(from string) error {
	mode := o.mode()
	if mode != "virtual" {
		for _, f := range []string{flagAgents, flagAgentArg, flagAgentEnv} {
			if o.typedFlag(f) {
				return clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s needs --%s virtual; the mode is %s%s", f, flagMode, mode, from))
			}
		}
	}
	if mode != "shared" {
		for _, f := range []string{flagSyncIngresses, flagSyncPriorityClasses} {
			if o.typedFlag(f) {
				return clierr.New(clierr.CodeValidation, fmt.Sprintf("--%s needs --%s shared; the mode is %s%s", f, flagMode, mode, from))
			}
		}
	}
	if mode == "hcp" && (o.expose == "" || o.expose == "none") {
		return clierr.New(clierr.CodeValidation, fmt.Sprintf("mode hcp needs an exposure of the API server: add --%s ingress, load-balancer or node-port", flagExpose))
	}
	return nil
}
