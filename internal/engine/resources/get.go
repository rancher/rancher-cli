// Package resources holds generic verbs (get, delete) driven by the kind
// table: one command implementation per verb, parameterized by a kinds.Kind.
package resources

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/projects"
	usercomplete "github.com/rancher/rancher-cli/internal/engine/user/complete"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Flag names shared across the generic verbs. Flag generation (getFlags),
// routing (Route), and the manifest namespace reconciliation (reconcile) must
// agree on these exact strings, so they are named once here.
const (
	FlagCluster   = engine.FlagCluster
	FlagNamespace = engine.FlagNamespace
	FlagProject   = runtime.FlagProject
	flagFilename  = "filename"
	flagPatch     = "patch"
	flagPatchFile = "patch-file"
	flagPatchType = "type"
	flagWait      = "wait"
	flagFor       = "for"
	flagTimeout   = "timeout"
	// flagIncludeSystem is generated only on kinds with a SystemFilter (get
	// path only; delete/patch reuse getFlags and must never see it).
	flagIncludeSystem = "include-system"
	// FlagSelector filters a list by a Kubernetes label selector, sent to the
	// server as the list's labelSelector. Get path only, for the same reason
	// as flagIncludeSystem: a delete or patch addresses one named object.
	// Exported for the bespoke get overrides that mirror this descriptor.
	FlagSelector = "selector"
	// FlagUser lists only the objects of one user. It is generated only on
	// kinds with a UserLabel, on the get path only.
	FlagUser = "user"
)

const defaultWaitTimeout = 120 * time.Second

type getCmd struct {
	k       kinds.Kind
	clients engine.ClusterClientFactory
	enrich  []GetEnricher
}

// GetEnricher inspects one rendered object and optionally returns a warning
// to attach to Result.Warnings - the read-path counterpart to NewPatch's
// EffectEnricher. It runs once per rendered object: once for a named get,
// once per item for a list.
type GetEnricher func(ctx context.Context, obj *unstructured.Unstructured) (string, bool)

// NewGet builds `get <kind> [name...]` (readOnly) from a Kind: the Descriptor,
// scope-based flags, and cluster/namespace routing all derive from the table
// row. enrich runs against every rendered object, named or listed.
//
// A ServerTable kind shows the cluster's own table, so an enricher, which
// reads whole objects, cannot apply: registering one is a programming error.
func NewGet(k kinds.Kind, clients engine.ClusterClientFactory, enrich ...GetEnricher) runtime.Command {
	if k.ServerTable && len(enrich) > 0 {
		panic("resources.NewGet: " + k.Key + " is a ServerTable kind and takes no enrichers")
	}
	c := getCmd{k: k, clients: clients, enrich: enrich}
	if k.UserLabel != "" {
		return &userGetCmd{c}
	}
	return &c
}

// enrichWarnings runs every enricher against obj, collecting every warning
// triggered - never just the first.
func (c getCmd) enrichWarnings(ctx context.Context, obj *unstructured.Unstructured) []string {
	var out []string
	for _, e := range c.enrich {
		if w, ok := e(ctx, obj); ok {
			out = append(out, w)
		}
	}
	return out
}

// userGetCmd is the generated get of a kind with a UserLabel: the get, and the
// live completion of its --user value.
type userGetCmd struct{ getCmd }

// LiveSource completes the --user value with the ids of the users. It claims no
// other site: the name positional and the other flags complete through the
// sources of the surface.
func (userGetCmd) LiveSource() completion.Source { return usercomplete.UserIDFlagSource() }

func (c getCmd) Describe() runtime.Descriptor {
	// --selector sits with the routing flags, ahead of the named-only wait
	// trio getFlags appends last, so help reads list flags then wait flags.
	flags := getFlags(c.k)
	flags = slices.Insert(flags, len(flags)-3, runtime.ArgSpec{Name: FlagSelector, Type: "string", Aliases: []string{"l"},
		Desc: "filter a list by Kubernetes label `selector`, e.g. app=web,tier!=cache (kubectl's -l)"})
	if c.k.UserLabel != "" {
		flags = slices.Insert(flags, len(flags)-3, runtime.ArgSpec{Name: FlagUser, Type: "string",
			Desc: "list only the " + kinds.Plural(c.k.Name) + " of the user with this `id`; omit for all users; " +
				"if you may not list another user's " + kinds.Plural(c.k.Name) + ", you get an empty list or a refusal"})
	}
	desc := c.k.GetDesc
	if c.k.SystemFilter != nil {
		flags = append(flags, runtime.ArgSpec{Name: flagIncludeSystem, Type: "bool",
			Desc: "include " + kinds.Plural(c.k.SystemFilter.Label) + " (hidden by default)"})
		system := "A list of " + kinds.Plural(c.k.Name) + " leaves out " + kinds.Plural(c.k.SystemFilter.Label) +
			" by default; pass --include-system to show them. Getting one " + c.k.Name +
			" always returns it, hidden or not."
		desc = strings.TrimSpace(system + " " + desc)
	}
	return runtime.Descriptor{
		Name:        "get " + c.k.Name,
		Aliases:     c.k.Aliases,
		Usage:       "List " + kinds.Plural(c.k.Name) + " or show the named ones",
		Desc:        desc,
		CommandType: runtime.ReadOnly,
		Args:        []runtime.ArgSpec{getArgSpec(c.k)},
		Flags:       flags,
		Auth:        true,
		Capability:  c.k.Capability,
		Shape:       runtime.ShapeTabular,
	}
}

// getFlags declares the routing flags a kind's namespace policy needs:
//   - NSCluster: --cluster (it becomes the namespace).
//   - NSWorkspace: --namespace only (client is always management). It is
//     described by the row's NamespaceDesc; when NamespaceDesc is empty, as a
//     Fleet workspace with the row's DefaultNamespace.
//   - NSPlain: --namespace, plus --cluster when the kind is Downstream; a
//     row with ProjectBackingNamespace takes an optional --cluster, which
//     names the cluster of --project, and a --namespace that names the
//     project's backing namespace directly. A Management row describes
//     --namespace with its NamespaceDesc; a Downstream row's value is an
//     ordinary namespace of the typed cluster.
//   - NSNone: --cluster only when the kind is Downstream; nothing otherwise.
//
// A project scopable kind takes --project. Every kind additionally gains
// --wait/--for/--timeout (named-get only; see Execute). --cluster comes from
// engine.ClusterFlag and is required for kinds that always route to a
// downstream cluster - the schema must never advertise an invocation Route
// would reject. NSCluster kinds declare it optional for get, which lists
// across clusters when the flag is omitted.
func getFlags(k kinds.Kind) []runtime.ArgSpec {
	var flags []runtime.ArgSpec
	switch k.Policy {
	case kinds.NSCluster:
		f := engine.ClusterFlag(false, false)
		f.Desc = "cluster `id|name`; required to get " + kinds.Plural(k.Name) + " by " + argName(k) + "; leave it out to list " + kinds.Plural(k.Name) + " in every cluster"
		flags = []runtime.ArgSpec{f}
	case kinds.NSWorkspace:
		namespace := engine.NamespaceFlag(false)
		namespace.Desc = k.NamespaceDesc
		if namespace.Desc == "" {
			namespace.Desc = "Fleet workspace (`namespace`) (default: " + k.DefaultNamespace + ")"
		}
		flags = []runtime.ArgSpec{namespace}
	case kinds.NSPlain:
		switch {
		case k.ProjectBackingNamespace:
			cluster := engine.ClusterFlag(false, true)
			cluster.Desc = "cluster `id|name` of the project (only with --project)"
			namespace := engine.NamespaceFlag(false)
			namespace.Desc = k.NamespaceDesc
			flags = []runtime.ArgSpec{cluster, namespace}
		case k.Scope == kinds.Downstream:
			flags = []runtime.ArgSpec{engine.ClusterFlag(true, true), engine.NamespaceFlag(false)}
		default:
			namespace := engine.NamespaceFlag(false)
			if k.NamespaceDesc != "" {
				namespace.Desc = k.NamespaceDesc
			}
			flags = []runtime.ArgSpec{namespace}
		}
	default: // NSNone
		if k.Scope == kinds.Downstream {
			flags = []runtime.ArgSpec{engine.ClusterFlag(true, false)}
		}
	}
	if kinds.ProjectScopable(k) {
		desc := "list only objects in the project's namespaces; an object you name must be in one of them"
		if k.Policy == kinds.NSNone {
			desc = "list only the project's namespaces; a namespace you name must be one of them"
		}
		if k.ProjectBackingNamespace {
			desc = "project `id|name` (with --cluster) the " + kinds.Plural(k.Name) + " are in"
		}
		flags = append(flags, runtime.ProjectFlag(false, desc))
	}
	return append(flags,
		runtime.ArgSpec{Name: flagWait, Type: "bool", Desc: "wait for the resource to reach its default wait condition, or --for, before returning"},
		runtime.ArgSpec{Name: flagFor, Type: "string", Desc: "wait for `condition`, e.g. state=active or condition=Ready (starts the wait)"},
		runtime.ArgSpec{Name: flagTimeout, Type: "string", Desc: "wait `timeout`, e.g. 5m (default 120s; starts the wait)"},
	)
}

// WaitFlagNames lists the flags that start or tune a get's wait.
var WaitFlagNames = []string{flagWait, flagFor, flagTimeout}

// WithoutWaitFlags removes the wait flags from flags in place and returns
// the shortened slice; callers pass a list they own.
func WithoutWaitFlags(flags []runtime.ArgSpec) []runtime.ArgSpec {
	return slices.DeleteFunc(flags, func(f runtime.ArgSpec) bool {
		return slices.Contains(WaitFlagNames, f.Name)
	})
}

// givenWaitFlag names the flag that starts a wait without --wait: --for when
// it has a value, else --timeout.
func givenWaitFlag(forExpr string) string {
	if forExpr != "" {
		return "--" + flagFor
	}
	return "--" + flagTimeout
}

func (c getCmd) Execute(ctx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	wait := in.Bool(flagWait)
	forExpr := in.String(flagFor)
	timeoutStr := in.String(flagTimeout)
	names := TypedNames(in)
	named := len(names) > 0

	if named && c.k.SystemFilter != nil && in.IsSet(flagIncludeSystem) {
		subject, those := describeGetOfNames(c.k.Name, len(names))
		if len(names) > 1 {
			return runtime.Result{}, getUsageError(c.Describe().Name, "--include-system does not apply to "+subject+"; it always returns "+those)
		}
		return runtime.Result{}, clierr.New(clierr.CodeValidation,
			"--include-system does not apply to "+subject+"; it always returns the object")
	}
	labelSelector := in.String(FlagSelector)
	listSelector, err := ParseListSelector(c.Describe().Name, c.k.Name, len(names), labelSelector)
	if err != nil {
		return runtime.Result{}, err
	}
	userID, userNotID, err := c.userFilter(in, len(names))
	if err != nil {
		return runtime.Result{}, err
	}
	if userID != "" && !userNotID {
		labelSelector = joinSelectors(c.k.UserLabel+"="+userID, labelSelector)
		if listSelector, err = ParseListSelector(c.Describe().Name, c.k.Name, 0, labelSelector); err != nil {
			return runtime.Result{}, err
		}
	}
	if !wait && in.IsSet(flagWait) && (forExpr != "" || timeoutStr != "") {
		return runtime.Result{}, clierr.New(clierr.CodeValidation,
			"--wait=false conflicts with "+givenWaitFlag(forExpr)+"; remove one")
	}
	// --for and --timeout start the wait, as --wait does.
	if forExpr != "" || timeoutStr != "" {
		wait = true
	}
	first := "--wait"
	if !in.Bool(flagWait) {
		first = givenWaitFlag(forExpr)
	}
	if wait && !named {
		return runtime.Result{}, clierr.New(clierr.CodeValidation, first+" requires the "+argName(c.k)+" argument")
	}
	if wait && len(names) > 1 {
		verb := "waits for"
		if first != "--wait" {
			verb = "starts a wait for"
		}
		return runtime.Result{}, getUsageError(c.Describe().Name,
			fmt.Sprintf("%s %s one %s; give one %s, or run the command once for each %s", first, verb, c.k.Name, argName(c.k), argName(c.k)))
	}
	if wait && c.k.WaitDefault == "" && forExpr == "" {
		return runtime.Result{}, clierr.New(clierr.CodeValidation,
			fmt.Sprintf("%s has no default wait condition; pass --for state=<value> or --for condition=<Type>[=<Status>]", c.k.Name))
	}
	if len(names) > 1 {
		return c.getSeveral(ctx, in, names)
	}
	if named {
		return c.getOne(ctx, in, names[0], wait, forExpr)
	}

	clusterID, ns, _, scope, err := Route(ctx, c.clients, c.k, in, OpList, "")
	if err != nil {
		return runtime.Result{}, err
	}
	client, err := c.clients.Cluster(ctx, clusterID)
	if err != nil {
		return runtime.Result{}, err
	}
	if userNotID {
		return runtime.Result{}, c.userNotFound(ctx, client, userID)
	}
	tables, err := c.tableReader(in, client)
	if err != nil {
		return runtime.Result{}, err
	}
	title := resultKind(c.k)
	selector := labelSelector
	if scope != nil {
		selector = joinSelectors(scope.Selector, labelSelector)
	}
	if tables != nil {
		ans, lerr := tables.ListTable(ctx, c.k.GVR, ns, selector)
		var steveWarnings []string
		if members, each := c.inEachNamespace(scope, ns, lerr); each {
			if len(members) == 0 {
				return runtime.Result{Kind: title + "List", Data: newTable(c.k, nil, false)}, nil
			}
			if ans, lerr = tableInEachNamespace(ctx, tables, c.k.GVR, members, selector); lerr != nil {
				return runtime.Result{}, lerr
			}
		} else if lerr != nil {
			items, serr := c.steveList(ctx, clusterID, ns, listSelector, lerr)
			if serr != nil {
				return runtime.Result{}, serr
			}
			items, steveWarnings = c.steveListAnswer(inScopeItems(items, scope), listSelector, clusterID, scope)
			ans, scope = c.steveTableAnswer(items), nil
		}
		data, tableWarnings, derr := tableData(c.k, ans, false, scope, ns == "" && c.k.Policy == kinds.NSPlain)
		if derr != nil {
			return runtime.Result{}, derr
		}
		return runtime.Result{Kind: title + "List", Data: data, Warnings: append(steveWarnings, tableWarnings...)}, nil
	}
	var listed []unstructured.Unstructured
	viaSteve := false
	list, lerr := client.List(ctx, c.k.GVR, ns, selector)
	members, each := c.inEachNamespace(scope, ns, lerr)
	switch {
	case lerr == nil:
		listed = list.Items
	case each:
		if listed, lerr = listInEachNamespace(ctx, client, c.k.GVR, members, selector); lerr != nil {
			return runtime.Result{}, lerr
		}
	default:
		if listed, lerr = c.steveList(ctx, clusterID, ns, listSelector, lerr); lerr != nil {
			return runtime.Result{}, lerr
		}
		viaSteve = true
	}
	items := inScopeItems(listed, scope)
	if userID != "" && len(items) == 0 {
		if err := c.requireUser(ctx, client, userID); err != nil {
			return runtime.Result{}, err
		}
	}
	var warnings []string
	if viaSteve {
		items, warnings = c.steveListAnswer(items, listSelector, clusterID, scope)
	}
	if c.k.SystemFilter != nil && !in.Bool(flagIncludeSystem) {
		var hidden int
		items, hidden = hideSystemManaged(items, c.k.SystemFilter)
		if hidden > 0 {
			warnings = append(warnings, systemHiddenWarning(hidden, c.k.SystemFilter.Label))
		}
	}
	for i := range items {
		warnings = append(warnings, c.enrichWarnings(ctx, &items[i])...)
	}
	return runtime.Result{Kind: title + "List", Data: newTable(c.k, items, false), Warnings: warnings}, nil
}

// tableReader returns the client's table reader when the command prints the
// cluster's own table: a ServerTable kind in a text table. It is nil
// otherwise.
func (c getCmd) tableReader(in runtime.Input, client engine.ClusterClient) (engine.TableReader, error) {
	tt, ok := in.(runtime.TextTableInput)
	if !ok || !c.k.ServerTable || !tt.TextTable() {
		return nil, nil
	}
	tables, ok := client.(engine.TableReader)
	if !ok {
		return nil, clierr.New(clierr.CodeGeneric,
			"internal error: the client for this cluster cannot read tables, which "+c.k.Name+" needs for a text table")
	}
	return tables, nil
}

// namedTarget is where the get of one typed name reads: the cluster and
// namespace Route chose for that name, the cluster's client, and the table
// reader when the command prints the cluster's own table.
type namedTarget struct {
	clusterID, ns string
	client        engine.ClusterClient
	tables        engine.TableReader
}

// route routes the get of the typed name: Route for that name (a namespace
// under --project must be one of the project's), the client and the table
// reader. Its failures are about the flags, not the name.
func (c getCmd) route(ctx context.Context, in runtime.Input, typed string) (namedTarget, error) {
	clusterID, ns, _, _, err := Route(ctx, c.clients, c.k, in, OpNamed, typed)
	if err != nil {
		return namedTarget{}, err
	}
	client, err := c.clients.Cluster(ctx, clusterID)
	if err != nil {
		return namedTarget{}, err
	}
	tables, err := c.tableReader(in, client)
	if err != nil {
		return namedTarget{}, err
	}
	return namedTarget{clusterID: clusterID, ns: ns, client: client, tables: tables}, nil
}

// sentName is the name a read in the namespace ns sends for the typed name:
// for a management cluster the id its typed id or display name resolves to,
// for a project possibly the id after the colon (handleName), else the name
// as typed.
func (c getCmd) sentName(ctx context.Context, ns, typed string) (string, error) {
	name := typed
	if c.k.Key == "managementcluster" {
		resolved, err := engine.ResolveClusterArgument(ctx, c.clients, name)
		if err != nil {
			return "", err
		}
		name = resolved
	}
	return handleName(ctx, c.clients, c.k, ns, name), nil
}

// read reads the object called name where t points, without a wait: the
// cluster's table of it when t has a table reader, else the object, each
// through the Steve API when the Kubernetes API refuses the read. viaSteve
// reports that it did.
func (c getCmd) read(ctx context.Context, t namedTarget, name string) (one *unstructured.Unstructured, ans engine.TableAnswer, viaSteve bool, err error) {
	if t.tables != nil {
		ans, err = t.tables.GetTable(ctx, c.k.GVR, t.ns, name)
		if err != nil {
			if one, err = c.steveGet(ctx, t.clusterID, t.ns, name, false, err); err == nil {
				ans, viaSteve = c.steveTableAnswer([]unstructured.Unstructured{*one}), true
			}
		}
		return one, ans, viaSteve, err
	}
	one, err = t.client.Get(ctx, c.k.GVR, t.ns, name)
	if err != nil {
		if one, err = c.steveGet(ctx, t.clusterID, t.ns, name, false, err); err == nil {
			viaSteve = true
		}
	}
	return one, ans, viaSteve, err
}

// getOne is the get of one typed name: the object, or with wait the object
// once it meets the wait condition.
func (c getCmd) getOne(ctx context.Context, in runtime.Input, typed string, wait bool, forExpr string) (runtime.Result, error) {
	t, err := c.route(ctx, in, typed)
	if err != nil {
		return runtime.Result{}, err
	}
	name, err := c.sentName(ctx, t.ns, typed)
	if err != nil {
		return runtime.Result{}, err
	}
	title := resultKind(c.k)
	var one *unstructured.Unstructured
	var ans engine.TableAnswer
	var waitSummary string
	var waitWarnings []string
	// viaSteve is true when the object was read through the Steve API
	// after the Kubernetes API refused the read.
	var viaSteve bool
	if wait {
		expr := forExpr
		if expr == "" {
			expr = c.k.WaitDefault
		}
		cond, cerr := parseWaitCondition(expr)
		if cerr != nil {
			return runtime.Result{}, cerr
		}
		timeout, terr := parseWaitTimeout(in)
		if terr != nil {
			return runtime.Result{}, terr
		}
		start := time.Now()
		waited := wrapSteveWait(c, t.client, t.clusterID, t.ns)
		one, err = waitFor(ctx, waited, c.k.GVR, t.ns, name, cond, timeout, stalledRule{fail: c.k.WaitFailsOnStalled, remedy: c.k.StalledRemedy, cluster: in.String(FlagCluster), failsOn: c.k.WaitFailsOn})
		if err == nil {
			viaSteve = readThroughSteve(waited)
			waitSummary = fmt.Sprintf("wait: %s satisfied after %s", expr, waitElapsed(time.Since(start)))
			if c.k.WaitFailsOnStalled && !cond.isStalledTarget() {
				if w := freshSuccessWarning(one, c.k.Word(), name, t.ns); w != "" {
					waitWarnings = append(waitWarnings, w)
				}
			}
		}
	} else {
		one, ans, viaSteve, err = c.read(ctx, t, name)
	}
	if err != nil {
		// A wait polls through a refusal as transient; only a miss
		// looks the typed text up there.
		if !wait || clierr.IsNotFound(err) {
			err = lookupHandle(ctx, c.clients, t.client, c.k, t.ns, typed, err)
		}
		return runtime.Result{}, err
	}
	if t.tables != nil {
		if wait && viaSteve {
			ans = c.steveTableAnswer([]unstructured.Unstructured{*one})
		} else if wait {
			var terr error
			if ans, terr = t.tables.GetTable(ctx, c.k.GVR, t.ns, name); terr != nil {
				return runtime.Result{Kind: title, Data: newTable(c.k, []unstructured.Unstructured{*one}, true),
					Summary: waitSummary, Warnings: append(waitWarnings, waitTableWarning(terr))}, nil
			}
		}
		data, tableWarnings, derr := tableData(c.k, ans, true, nil, false)
		if derr != nil {
			return runtime.Result{}, derr
		}
		return runtime.Result{Kind: title, Data: data, Summary: waitSummary,
			Warnings: append(waitWarnings, tableWarnings...)}, nil
	}
	warnings := append(waitWarnings, c.enrichWarnings(ctx, one)...)
	return runtime.Result{Kind: title, Data: newTable(c.k, []unstructured.Unstructured{*one}, true),
		Summary: waitSummary, Warnings: warnings}, nil
}

// getSeveral is the get of two or more typed names: one read per name, in
// the order typed, and a list of the objects in that order (NameReads says
// which failure the command returns). Two names that resolve to one object
// are refused as one name given twice. When exactly one name is missing, the
// lookup by another field (lookupHandle) runs once for it; with more missing
// names it does not run, because the one NOT_FOUND error for them would not
// show its result.
func (c getCmd) getSeveral(ctx context.Context, in runtime.Input, names []string) (runtime.Result, error) {
	var last, firstMiss namedTarget
	missFromRead := false
	reads := NewNameReads(kinds.Plural(c.k.Name), func() clierr.Command { return kinds.ListCommand(c.k, last.clusterID) })
	var items []unstructured.Unstructured
	var answers []engine.TableAnswer
	sent := map[string]string{}
	for _, typed := range names {
		r := c.readNamed(ctx, in, typed, sent)
		if r.target.client != nil {
			last = r.target
		}
		if r.sameAs != "" {
			return runtime.Result{}, SameObjectError(c.k.Name, r.sameAs, typed)
		}
		if failure := reads.Add(typed, r.err); failure != nil {
			if r.readFailed {
				failure = lookupHandle(ctx, c.clients, r.target.client, c.k, r.target.ns, typed, failure)
			}
			return runtime.Result{}, failure
		}
		if r.err != nil {
			if len(reads.missing) == 1 {
				firstMiss, missFromRead = r.target, r.readFailed
			}
			continue
		}
		answers = append(answers, r.ans)
		if r.one != nil {
			items = append(items, *r.one)
		}
	}
	if err := reads.Err(); err != nil {
		if len(reads.missing) == 1 && missFromRead {
			err = lookupHandle(ctx, c.clients, firstMiss.client, c.k, firstMiss.ns, reads.missing[0], err)
		}
		return runtime.Result{}, err
	}
	title := resultKind(c.k) + "List"
	if last.tables != nil {
		data, warnings, derr := tableData(c.k, mergeTableAnswers(answers), false, nil, false)
		if derr != nil {
			return runtime.Result{}, derr
		}
		return runtime.Result{Kind: title, Data: data, Warnings: warnings}, nil
	}
	var warnings []string
	for i := range items {
		warnings = append(warnings, c.enrichWarnings(ctx, &items[i])...)
	}
	return runtime.Result{Kind: title, Data: newTable(c.k, items, false), Warnings: warnings}, nil
}

// namedRead is the outcome of reading one typed name for getSeveral: the
// object or the TableAnswer, where it was read, and the failure. readFailed is
// true when the failure came from the read itself, the kind a lookup by
// another field can explain. sameAs is the earlier typed name that resolved to
// the same object as this one, "" when none did; nothing was read then.
type namedRead struct {
	one        *unstructured.Unstructured
	ans        engine.TableAnswer
	target     namedTarget
	err        error
	readFailed bool
	sameAs     string
}

// readNamed reads the object that the typed name names, without a wait, for
// getSeveral. A failure of routing is marked with stop. sent maps each object
// already read (its cluster, namespace and the name sent) to the name typed
// for it.
func (c getCmd) readNamed(ctx context.Context, in runtime.Input, typed string, sent map[string]string) namedRead {
	t, err := c.route(ctx, in, typed)
	if err != nil {
		return namedRead{err: stop(err)}
	}
	name, err := c.sentName(ctx, t.ns, typed)
	if err != nil {
		return namedRead{target: t, err: err}
	}
	where := t.clusterID + "/" + t.ns + "/" + name
	if first, ok := sent[where]; ok {
		return namedRead{target: t, sameAs: first}
	}
	sent[where] = typed
	one, ans, _, err := c.read(ctx, t, name)
	if err != nil {
		return namedRead{target: t, err: err, readFailed: true}
	}
	return namedRead{one: one, ans: ans, target: t}
}

// userFilter reads --user of a kind with a UserLabel and returns the user
// id to list by, or "" when the flag is not typed. It refuses the flag on a get
// of one or more named objects. It also refuses a value with a comma, an equals sign or an
// exclamation mark, which would add requirements of its own to the selector.
// A value that is not a label value for any other reason (a username with an
// at sign or a space) can never be a user id. For it the second result is true,
// the command sends no list, and Execute returns NOT_FOUND, and names the user
// when one has that username. An empty value never gets here: the pipeline
// refuses it first.
func (c getCmd) userFilter(in runtime.Input, names int) (string, bool, error) {
	if c.k.UserLabel == "" || !in.IsSet(FlagUser) {
		return "", false, nil
	}
	if names > 0 {
		subject, those := describeGetOfNames(c.k.Name, names)
		what := "--" + FlagUser + " does not apply to " + subject + "; it returns " + those + ", and the flag filters a list"
		if names > 1 {
			return "", false, getUsageError(c.Describe().Name, what)
		}
		return "", false, clierr.New(clierr.CodeValidation, what)
	}
	id := in.String(FlagUser)
	if strings.ContainsAny(id, ",=!") {
		return "", false, clierr.New(clierr.CodeValidation,
			clierr.Text(fmt.Sprintf("--%s %q is not a user id; it has a comma, an equals sign or an exclamation mark", FlagUser, id),
				clierr.Lead("; the id is the NAME column of: "), clierr.NewCommand("get users")))
	}
	return id, len(validation.IsValidLabelValue(id)) > 0, nil
}

// requireUser turns the empty list of a --user into NOT_FOUND when no user
// has that id. Without this a typo would read as a user with no objects. When
// the typed text is the username or display name of a user, the error names
// that user's id. When the user exists, or the read is refused or fails, the
// empty list is the result, except that a read stopped because the caller
// canceled or the deadline passed is the command's error.
func (c getCmd) requireUser(ctx context.Context, client engine.ClusterClient, id string) error {
	userKind, ok := kinds.Lookup("user")
	if !ok {
		return nil
	}
	_, err := client.Get(ctx, userKind.GVR, "", id)
	if err != nil && (ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return err
	}
	if clierr.AsNotFound(err) == nil {
		return nil
	}
	return c.userNotFound(ctx, client, id)
}

// userNotFound is the NOT_FOUND of an id that no user has. The users whose
// username or display name is the typed text are its candidates (lookupHandle),
// and the message names the user when the text is a username.
func (c getCmd) userNotFound(ctx context.Context, client engine.ClusterClient, id string) error {
	userKind, ok := kinds.Lookup("user")
	if !ok {
		return clierr.New(clierr.CodeNotFound, fmt.Sprintf("no user has the id %q", id))
	}
	notFound := clierr.New(clierr.CodeNotFound, fmt.Sprintf("no user has the id %q", id)).
		WithHintCommand(clierr.NewCommand("get users"))
	return lookupHandle(ctx, c.clients, client, userKind, "", id, notFound)
}

// inScope reports whether obj belongs to the project scope, nil meaning
// none. A Downstream NSPlain kind listed under a project without --namespace
// carries the member set: the object's namespace must be in it. The
// namespace kind carries the project instead: the namespace's annotation
// must name it. A scope with a selector alone, which only narrows the server's
// list, keeps every object. It reads the object's metadata alone, so the
// listed objects and a table's rows share it.
func inScope(scope *ProjectScope, obj metav1.Object) bool {
	switch {
	case scope == nil:
		return true
	case scope.Members != nil:
		return scope.Members[obj.GetNamespace()]
	case scope.Project != "":
		return projects.IsMember(obj, scope.Cluster, scope.Project)
	}
	return true
}

// hideSystemManaged drops objects matching f, returning the kept objects and
// the count hidden. Matching is the filter's own, per element: a non-string
// element is skipped, never fatal, matching Rancher's own transformer.
func hideSystemManaged(items []unstructured.Unstructured, f *kinds.PrefixFilter) ([]unstructured.Unstructured, int) {
	kept := make([]unstructured.Unstructured, 0, len(items))
	hidden := 0
	for _, item := range items {
		if f.Matches(item.Object) {
			hidden++
			continue
		}
		kept = append(kept, item)
	}
	return kept, hidden
}

// systemHiddenWarning renders the announced-filtering warning, pluralized
// from Label with no literal "(s)": "1 system account hidden - pass
// --include-system to show it" / "4 system accounts hidden - pass
// --include-system to show them".
func systemHiddenWarning(count int, label string) string {
	noun, pronoun := label, "it"
	if count != 1 {
		noun, pronoun = kinds.Plural(label), "them"
	}
	return fmt.Sprintf("%d %s hidden - pass --include-system to show %s", count, noun, pronoun)
}

// waitElapsed renders the wait summary's elapsed display: Go's
// second-rounded duration format at or above one second (1m35s, 2h15m30s -
// full seconds precision, never truncated to a coarser unit). This
// deliberately diverges from the AGE-column short form (hours-only for long
// durations) which is the k8s table idiom; wait summaries warrant the full
// breakdown. Below one second: milliseconds, floored at 1ms so an instant
// wait never prints "0s".
func waitElapsed(elapsed time.Duration) string {
	if elapsed < time.Second {
		ms := elapsed.Round(time.Millisecond)
		if ms == 0 {
			ms = time.Millisecond
		}
		return ms.String()
	}
	return elapsed.Round(time.Second).String()
}

// parseWaitTimeout reads --timeout, defaulting to 120s; a value that is
// not a positive duration is a VALIDATION error rather than a fallback to
// the default or an already-expired wait.
func parseWaitTimeout(in runtime.Input) (time.Duration, error) {
	return runtime.DurationFlag(in, flagTimeout, defaultWaitTimeout, "5m")
}

// TypedNames returns the names typed for a get, nil when the command lists:
// no argument, or one empty argument. The pipeline refuses an empty name
// among several, and a name given twice.
func TypedNames(in runtime.Input) []string {
	args := in.Args()
	if len(args) == 0 || (len(args) == 1 && args[0] == "") {
		return nil
	}
	return args
}

// ProjectScope carries the effective --project scope a routing decision
// resolved: nil means no project filter - also for a kind whose objects live
// in a project's backing namespace, because that namespace already limits the
// objects to the project. Members is the project's member namespace set, used
// for caller-side membership validation and list filtering (the generic
// Downstream NSPlain path). Selector is a server-side label selector that
// only narrows a list, used only by the namespace-kind special case (Members
// is nil there); Cluster and Project name the project whose annotation the
// namespaces it returns must carry.
type ProjectScope struct {
	Members  map[string]bool
	Selector string
	Cluster  string
	Project  string
}

// Operation is what a routed command does with its kind: list it, address
// one object by name, or create one from a manifest.
type Operation int

const (
	OpList Operation = iota
	OpNamed
	OpCreate
)

// ProjectRefusal is the refusal of a typed --project for an operation on
// k that --project does not apply to, nil when it applies: every kind
// that is not project scopable, creating an object of a kind whose objects
// live in a project's backing namespace (create resource takes its namespace
// from the manifest), and creating a namespace, which create resource cannot
// place in a project. One rule for the command's check before the project is
// resolved and for Route.
func ProjectRefusal(k kinds.Kind, op Operation, name, cluster, project string) error {
	if !kinds.ProjectScopable(k) || (op == OpCreate && k.ProjectBackingNamespace) {
		return clierr.New(clierr.CodeValidation, "--project does not apply to "+k.Name)
	}
	if op == OpCreate && k.Policy == kinds.NSNone {
		ce := clierr.New(clierr.CodeValidation,
			"--project does not place a namespace created from a manifest in a project; <name> is the namespace, <cluster> its cluster and <project> the project; add --apply after reading the preview: "+clierr.Rancher+" create namespace <name> --cluster <cluster> --project <project> --dry-run")
		if name != "" && cluster != "" {
			ce = ce.WithHintCommand(clierr.NewCommand("create namespace").Arg(name).
				FlagValue("--cluster", cluster).FlagValue("--project", project).Flag("--dry-run"))
		}
		return ce
	}
	return nil
}

// Route maps a kind's NamespacePolicy and the input to the client cluster
// id, the namespace, the Effect's target cluster (the identity a mutation
// lands on, which differs from the client cluster for management namespaced
// kinds), and the project scope (nil when unscoped). name is the object
// name for OpNamed and OpCreate:
//
//	NSNone:      client per scope,     ns "",                 effect = client
//	NSCluster:   client "local",       ns = resolved --cluster, effect that cluster
//	NSWorkspace: client "local",       ns = --namespace|Default, effect "local"
//	NSPlain:     client per scope,     ns = --namespace,      effect = client
//
// An NSPlain row with ProjectBackingNamespace is the exception for a get,
// patch or delete with --project: client "local", ns = the project's
// backing namespace, effect "local".
//
// "per scope" (NSNone, NSPlain): a Management kind is served by the local proxy
// ("local"); a Downstream kind resolves --cluster (name-or-id) via
// ResolveCluster - the flag is required, a VALIDATION error when absent.
//
// SAFETY - for NSCluster kinds an empty --cluster must NEVER
// silently become "local" (ResolveCluster("") returns LocalCluster, which as a
// namespace targets the local cluster's own resources): an empty --cluster is
// allowed only for a nameless list (namespace "" = across all clusters);
// addressing a resource by name requires --cluster. NSPlain applies the same
// fail-fast rule to --namespace before any network resolution.
//
// The project is the one the pipeline resolved for --project; a kind or
// operation it does not apply to is refused (ProjectRefusal).
func Route(ctx context.Context, clients engine.ClusterClientFactory, k kinds.Kind, in runtime.Input, op Operation, name string) (clientCluster, ns, effectCluster string, scope *ProjectScope, err error) {
	typed := in.String(FlagProject)
	if typed != "" {
		if err := ProjectRefusal(k, op, name, in.String(FlagCluster), typed); err != nil {
			return "", "", "", nil, err
		}
	}
	named := op != OpList
	switch k.Policy {
	case kinds.NSCluster:
		clusterFlag := in.String(FlagCluster)
		if clusterFlag == "" {
			if named {
				return "", "", "", nil, engine.ClusterRequiredError(engine.NamedClusterRequiredMessage(argName(k), k.Name))
			}
			return engine.LocalCluster, "", "", nil, nil // list across all clusters
		}
		id, rerr := clients.ResolveCluster(ctx, clusterFlag)
		if rerr != nil {
			return "", "", "", nil, rerr
		}
		// The namespace IS the cluster id; the Effect targets that cluster.
		return engine.LocalCluster, id, id, nil, nil
	case kinds.NSWorkspace:
		// A management-plane namespace with a default; --cluster is never
		// consulted and a missing --namespace falls back to the default, so a
		// named op never fails validation here.
		nspace := in.String(FlagNamespace)
		if nspace == "" {
			nspace = k.DefaultNamespace
		}
		return engine.LocalCluster, nspace, engine.LocalCluster, nil, nil
	case kinds.NSPlain:
		if k.ProjectBackingNamespace && op != OpCreate {
			return routeProjectBackingNamespace(ctx, clients, k, in, op)
		}
		// Namespace is a pure input requirement - check it before any network
		// resolution so a missing --namespace fails fast. A named op with an
		// empty --namespace would pass ns="" to the API and 404 opaquely; a
		// nameless list keeps ns="" (all-namespaces), which is valid and useful.
		nspace := in.String(FlagNamespace)
		if named && nspace == "" {
			return "", "", "", nil, clierr.New(clierr.CodeValidation,
				"--namespace is required when you give "+k.Name+" names")
		}
		clientCluster, ns, effectCluster, err = routeCluster(ctx, clients, k, in, nspace)
		if err != nil {
			return "", "", "", nil, err
		}
		p, ok, perr := runtime.TypedProjectOn(ctx, in, clientCluster)
		if perr != nil {
			return "", "", "", nil, perr
		}
		if !ok {
			return clientCluster, ns, effectCluster, nil, nil
		}
		members, merr := p.Namespaces(ctx)
		if merr != nil {
			return "", "", "", nil, merr
		}
		if nspace != "" && !members[nspace] {
			return "", "", "", nil, projects.NotMemberError(nspace, p.ID,
				"pass one of the project's namespaces, or omit --namespace to include every namespace of the project")
		}
		return clientCluster, ns, effectCluster, &ProjectScope{Members: members}, nil
	default: // NSNone
		clientCluster, ns, effectCluster, err = routeCluster(ctx, clients, k, in, "")
		if err != nil || !kinds.ProjectScopable(k) {
			return clientCluster, ns, effectCluster, nil, err
		}
		return routeNamespaceKind(ctx, in, clientCluster, op, name)
	}
}

// routeProjectBackingNamespace routes a get, patch or delete of a row whose
// objects live in a project's backing namespace on the local cluster. With
// --project the namespace is read from the project (--cluster names its
// cluster) and no project scope is returned: every object in that namespace
// belongs to the project. Without --project the typed --namespace is used as
// given, and --cluster, which only names the cluster of a project, is refused.
func routeProjectBackingNamespace(ctx context.Context, clients engine.ClusterClientFactory, k kinds.Kind, in runtime.Input, op Operation) (clientCluster, ns, effectCluster string, scope *ProjectScope, err error) {
	typedNamespace := in.String(FlagNamespace)
	if in.String(FlagProject) == "" {
		if typedCluster := in.String(FlagCluster); typedCluster != "" {
			return "", "", "", nil, clierr.New(clierr.CodeValidation,
				"--cluster applies to a "+k.Name+" only with --project, where it names the cluster the project is in; pass --project or remove --cluster").
				WithHintCommand(clierr.NewCommand("access projects").FlagValue("--cluster", typedCluster))
		}
		if op == OpNamed && typedNamespace == "" {
			return "", "", "", nil, clierr.New(clierr.CodeValidation,
				"--namespace, or --project with --cluster, is required when you give "+k.Name+" names").
				WithHintCommand(clierr.NewCommand("access projects"))
		}
		return engine.LocalCluster, typedNamespace, engine.LocalCluster, nil, nil
	}
	cluster, err := engine.ResolveDownstreamCluster(ctx, clients, in, true)
	if err != nil {
		return "", "", "", nil, err
	}
	p, _, err := runtime.TypedProjectOn(ctx, in, cluster)
	if err != nil {
		return "", "", "", nil, err
	}
	backing, _, err := projects.BackingNamespace(ctx, clients, cluster, p.ID)
	if err != nil {
		return "", "", "", nil, err
	}
	if typedNamespace != "" && typedNamespace != backing {
		return "", "", "", nil, clierr.New(clierr.CodeValidation,
			fmt.Sprintf("--namespace %s is not the backing namespace of project %s in cluster %s; the backing namespace is %s",
				clierr.ShellQuote(typedNamespace), clierr.ShellQuote(p.ID), clierr.ShellQuote(cluster), clierr.ShellQuote(backing)))
	}
	return engine.LocalCluster, backing, engine.LocalCluster, nil, nil
}

// routeNamespaceKind scopes the namespace kind by its own membership: a
// list becomes a server-side label-selector query; a named namespace must
// be one of the project's.
func routeNamespaceKind(ctx context.Context, in runtime.Input, clusterID string, op Operation, name string) (clientCluster, ns, effectCluster string, scope *ProjectScope, err error) {
	p, ok, err := runtime.TypedProjectOn(ctx, in, clusterID)
	if err != nil {
		return "", "", "", nil, err
	}
	if !ok {
		return clusterID, "", clusterID, nil, nil
	}
	if op == OpNamed {
		members, merr := p.Namespaces(ctx)
		if merr != nil {
			return "", "", "", nil, merr
		}
		if !members[name] {
			return "", "", "", nil, projects.NotMemberError(name, p.ID, "pass one of the project's namespaces")
		}
		return clusterID, "", clusterID, nil, nil
	}
	selector, err := projects.MemberSelector(p.ID)
	if err != nil {
		return "", "", "", nil, err
	}
	return clusterID, "", clusterID, &ProjectScope{Selector: selector, Cluster: clusterID, Project: p.ID}, nil
}

// routeCluster picks the serving cluster for the scope-driven policies (NSNone,
// NSPlain): a Management kind is served by the local proxy; a Downstream kind
// requires an explicit --cluster (VALIDATION when absent; the text follows
// the kind's namespace policy, not the command's flags: the namespace text
// for NSPlain, the plain text for the other kinds).
// ns passes through unchanged and the Effect targets the serving cluster.
func routeCluster(ctx context.Context, clients engine.ClusterClientFactory, k kinds.Kind, in runtime.Input, ns string) (clientCluster, nsOut, effectCluster string, err error) {
	if k.Scope == kinds.Management {
		return engine.LocalCluster, ns, engine.LocalCluster, nil
	}
	id, err := engine.ResolveDownstreamCluster(ctx, clients, in, k.Policy == kinds.NSPlain)
	if err != nil {
		return "", "", "", err
	}
	return id, ns, id, nil
}

// resultKind is the Result envelope's Kind for a kind table row: the
// manifest's proper Kubernetes casing (k.K8sKind, e.g. "RoleTemplate").
// Non-empty K8sKind is a table invariant enforced by kinds validation. This
// keeps get/patch/delete's envelope kind consistent with create's, which
// already echoes k.K8sKind.
func resultKind(k kinds.Kind) string {
	return k.K8sKind
}

// getUsageError is a usage error of the get command called command, in the
// form SURFACE.md rule 20 states: the command, then what is wrong, and the
// hint that shows the command's help.
func getUsageError(command, what string) *clierr.Error {
	return clierr.New(clierr.CodeValidation, command+": "+what).WithHint(clierr.DirectoryFree(command + " --help"))
}

// describeGetOfNames describes a get of the typed names for the refusal of a
// flag that only a list takes: the subject is "a get of one pod", or "a get
// of named pods" for two or more names, and the objects are what that get
// returns.
func describeGetOfNames(kindName string, names int) (subject, objects string) {
	if names > 1 {
		return "a get of named " + kinds.Plural(kindName), "those objects"
	}
	return "a get of one " + kindName, "that object"
}

// ParseListSelector validates a --selector value for a get: it does not
// apply to a get of named objects (it returns those objects, a selector
// filters a list), and a malformed value is a VALIDATION error with the
// parser's reason before any request, not a generic 400 from the server. An
// empty value returns a nil selector. Shared by the generic get and the
// dedicated get commands that inherit its descriptor. command is the name of
// the get, which a refusal for several names starts with.
func ParseListSelector(command, kindName string, names int, raw string) (labels.Selector, error) {
	if raw == "" {
		return nil, nil
	}
	if names > 0 {
		subject, those := describeGetOfNames(kindName, names)
		what := "--selector does not apply to " + subject + "; it returns " + those + ", and a selector filters a list"
		if names > 1 {
			return nil, getUsageError(command, what)
		}
		return nil, clierr.New(clierr.CodeValidation, what)
	}
	sel, err := labels.Parse(raw)
	if err != nil {
		return nil, clierr.New(clierr.CodeValidation,
			fmt.Sprintf("--selector %q is not a valid label selector: %v", raw, err))
	}
	return sel, nil
}

// joinSelectors combines the project scope's selector with the caller's
// --selector as one conjunction: a Kubernetes label selector is a
// comma-separated list of requirements that must all hold.
func joinSelectors(scope, flag string) string {
	switch {
	case scope == "":
		return flag
	case flag == "":
		return scope
	}
	return scope + "," + flag
}
