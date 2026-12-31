package cli

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// namespaceWriterHandling is, for each command that creates or updates a
// Namespace, how it treats a Fleet namespace: create namespace --project,
// project add-namespace and project move-namespace refuse it, project
// remove-namespace accepts it, and the two generic writers warn through the
// object checks of the namespace row. A delete is outside the rule: it writes no project field.
var namespaceWriterHandling = map[string]string{
	"create namespace":         "refuses a Fleet name with --project",
	"project add-namespace":    "refuses a Fleet namespace",
	"project move-namespace":   "refuses a Fleet namespace",
	"project remove-namespace": "sets no project field; it clears them, and accepts a Fleet namespace in a project",
	"patch namespace":          "warns through ObjectChecks.Patch of the namespace row",
	"create resource":          "warns through ObjectChecks.Create of the namespace row",
}

// namespaceWriters returns the sorted names of the commands that can create
// or update a Namespace: the commands that derivedOps binds to the namespace
// row, the generated patch of that row, and every mutating command that
// reads a manifest of any kind from a file.
func namespaceWriters(cmds []runtime.Descriptor, derivedOps map[string]string, rows []kinds.Kind) []string {
	var writers []string
	for op, key := range derivedOps {
		if key == "namespace" {
			writers = append(writers, op)
		}
	}
	for _, k := range rows {
		if k.Key == "namespace" && k.NoPatchReason == "" {
			writers = append(writers, "patch "+k.Name)
		}
	}
	for _, d := range cmds {
		if d.CommandType != runtime.Mutating {
			continue
		}
		for _, f := range d.Flags {
			if f.Name == "filename" {
				writers = append(writers, d.Name)
				break
			}
		}
	}
	slices.Sort(writers)
	return slices.Compact(writers)
}

// namespaceWriterProblems lists each writer that has no row in handling, and
// each row of handling that is not a writer or has no handling text.
func namespaceWriterProblems(writers []string, handling map[string]string) []string {
	var problems []string
	for _, w := range writers {
		if _, ok := handling[w]; !ok {
			problems = append(problems, fmt.Sprintf("%s can create or update a Namespace and has no row in namespaceWriterHandling", w))
		}
	}
	for cmd, how := range handling {
		if !slices.Contains(writers, cmd) {
			problems = append(problems, fmt.Sprintf("%s has a row in namespaceWriterHandling and is not a command that creates or updates a Namespace", cmd))
		}
		if how == "" {
			problems = append(problems, fmt.Sprintf("%s has no handling text", cmd))
		}
	}
	slices.Sort(problems)
	return problems
}

// TestEveryCommandThatWritesAFleetNamespaceIsListed asserts that each
// command that can create or update a Namespace has a row in
// namespaceWriterHandling, and that each row is such a command. The writers
// are the commands bound to the namespace row, the generated patch of that
// row and every mutating command that reads a manifest from a file. A new
// command of any of those kinds fails until it has a row. The namespace row
// runs the Fleet checks on a create and on a patch and none on a delete.
func TestEveryCommandThatWritesAFleetNamespaceIsListed(t *testing.T) {
	t.Parallel()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	var cmds []runtime.Descriptor
	registered := map[string]bool{}
	for _, c := range wr.reg.Commands() {
		d := c.Describe()
		cmds = append(cmds, d)
		registered[d.Name] = true
	}
	writers := namespaceWriters(cmds, derivedOpKinds, kinds.All())
	assert.Empty(t, namespaceWriterProblems(writers, namespaceWriterHandling))
	for cmd := range namespaceWriterHandling {
		assert.True(t, registered[cmd], "%s is not a registered command", cmd)
	}

	k, ok := kinds.ByKey("namespace")
	require.True(t, ok)
	require.NotNil(t, k.ObjectChecks)
	assert.NotNil(t, k.ObjectChecks.Create)
	assert.NotNil(t, k.ObjectChecks.Patch)
	assert.Nil(t, k.ObjectChecks.Delete)
}

// TestTheNamespaceWriterGuardFailsForAWriterOutsideTheTable asserts the
// guard reports a mutating command that reads a manifest and is not in the
// table, a command that is bound to the namespace row and is not in the
// table, a row without a command and a row without handling text.
func TestTheNamespaceWriterGuardFailsForAWriterOutsideTheTable(t *testing.T) {
	t.Parallel()
	manifestCmd := func(name string, ct runtime.CommandType) runtime.Descriptor {
		return runtime.Descriptor{Name: name, CommandType: ct, Flags: []runtime.ArgSpec{{Name: "filename"}}}
	}
	cmds := []runtime.Descriptor{
		manifestCmd("create resource", runtime.Mutating),
		manifestCmd("apply", runtime.Mutating),
		manifestCmd("validate", runtime.ReadOnly),
	}
	derived := map[string]string{"create namespace": "namespace", "project rename-namespace": "namespace", "create secret": "secret"}
	rows := kinds.All()

	writers := namespaceWriters(cmds, derived, rows)
	assert.Equal(t, []string{"apply", "create namespace", "create resource", "patch namespace", "project rename-namespace"}, writers)

	problems := namespaceWriterProblems(writers, map[string]string{
		"create namespace": "refuses a Fleet name with --project",
		"create resource":  "warns",
		"patch namespace":  "warns",
		"retired command":  "refuses",
	})
	assert.Equal(t, []string{
		"apply can create or update a Namespace and has no row in namespaceWriterHandling",
		"project rename-namespace can create or update a Namespace and has no row in namespaceWriterHandling",
		"retired command has a row in namespaceWriterHandling and is not a command that creates or updates a Namespace",
	}, problems)

	problems = namespaceWriterProblems([]string{"create resource"}, map[string]string{"create resource": ""})
	assert.Equal(t, []string{"create resource has no handling text"}, problems)
}

// kubernetesWriteSites is, for each function that creates or updates an
// object through the cluster client or the shared preview functions, the
// destination of the write: its key is the file below internal/, the
// function and the text of its resource argument. A row starts with its
// class: "namespace" for a write of a Namespace (the project commands: each
// refuses a Fleet namespace or sets no project field), "any kind" for a
// write whose kind comes from the input (the namespace row runs its object
// checks), "one kind" for another kind, and "seam" for the shared functions
// that take the resource from their caller. A function that calls a function
// without a receiver of the class "namespace" (a shared Namespace writer) has
// a row of the class "namespace caller", and its key ends with "calls" and the
// name of that function. A delete is outside the rule.
//
// The guard reads names, not types: it finds a call by the name of the
// function and a Create or Update call only when its resource argument is
// written with GVR in its name. A write through a resource that the scan
// cannot read, a call through a function value, and a call of a method of a
// shared writer are not found; the row of the function that makes the call
// lists them.
var kubernetesWriteSites = map[string]string{
	"engine/catalog/extensionadd.go addRepositoryCmd.Plan k.GVR":                                                "one kind: the ClusterRepo row",
	"engine/effect.go PlanCreate gvr":                                                                           "seam: the shared create preview; the destination is the caller's",
	"engine/effect.go PlanCreateObserved gvr":                                                                   "seam: the shared create preview; the destination is the caller's",
	"engine/effect.go PlanUpdate gvr":                                                                           "seam: the shared update preview; the destination is the caller's",
	"engine/effect.go PlanUpdateObserved gvr":                                                                   "seam: the shared update preview; the destination is the caller's",
	"engine/extres/create.go createTokenCmd.Plan tokenKind.GVR":                                                 "one kind: Token",
	"engine/extres/createpasswordchangerequest.go createPasswordChangeRequestCmd.Plan passwordChangeRequestGVR": "one kind: PasswordChangeRequest",
	"engine/extres/kubeconfig.go createKubeconfigCmd.Plan kubeconfigKind.GVR":                                   "one kind: Kubeconfig",
	"engine/k3k/create.go createCmd.Plan k.GVR":                                                                 "one kind: the k3k cluster row",
	"engine/k3k/virtualapply.go createVirtualCmd.execute p.gvr":                                                 "one kind: creates the objects that planObjectCreate planned for the k3k rows",
	"engine/k3k/virtualapply.go planObjectCreate k.GVR":                                                         "one kind: a k3k row",
	"engine/nodes/plan.go found.update f.row.GVR":                                                               "one kind: a node row",
	"engine/oidcclient/addsecret.go addSecretCmd.execute k.GVR":                                                 "one kind: the OIDCClient row",
	"engine/oidcclient/create.go createCmd.Plan k.GVR":                                                          "one kind: the OIDCClient row",
	"engine/oidcclient/create.go createCmd.execute k.GVR":                                                       "one kind: the OIDCClient row",
	"engine/oidcclient/lifecycle.go planAnnotationUpdate k.GVR":                                                 "one kind: the OIDCClient row",
	"engine/oidcclient/removesecret.go removeSecretCmd.execute k.GVR":                                           "one kind: the OIDCClient row",
	"engine/oidcclient/rotatesecret.go rotateSecretCmd.execute k.GVR":                                           "one kind: the OIDCClient row",
	"engine/projects/creatorid.go callerUserID selfuser.GVR":                                                    "one kind: SelfUser review, no object is stored",
	"engine/projects/membership.go addNamespaceCmd.Plan calls planMembershipUpdate":                             "namespace caller: project add-namespace refuses a Fleet namespace",
	"engine/projects/membership.go removeNamespaceCmd.Plan calls planMembershipUpdate":                          "namespace caller: project remove-namespace clears the fields and sets none",
	"engine/projects/move.go moveNamespaceCmd.Plan calls planMembershipUpdate":                                  "namespace caller: project move-namespace refuses a Fleet namespace",
	"engine/projects/membership.go planMembershipUpdate nsKind.GVR":                                             "namespace: add-namespace, move-namespace and remove-namespace; the first two refuse a Fleet namespace, remove-namespace clears the fields",
	"engine/projects/namespace.go createNamespaceCmd.Plan nsKind.GVR":                                           "namespace: create namespace refuses a Fleet name with --project",
	"engine/projects/projects.go createCmd.Plan gvr":                                                            "one kind: Project",
	"engine/projects/secret.go createSecretCmd.Plan secretKind.GVR":                                             "one kind: Secret",
	"engine/provisioning/createcluster.go createClusterCmd.Plan provisioningClusterGVR":                         "one kind: the provisioning Cluster",
	"engine/provisioning/createcluster.go stampCreatorID selfuser.GVR":                                          "one kind: SelfUser review, no object is stored",
	"engine/provisioning/createmachineconfig.go createMachineConfigCmd.Plan k.GVR":                              "one kind: a machine config row",
	"engine/provisioning/day2ops.go day2Plan.buildEffect provisioningClusterGVR":                                "one kind: the provisioning Cluster",
	"engine/provisioning/pause.go planAutoscalerPause provisioningClusterGVR":                                   "one kind: the provisioning Cluster",
	"engine/provisioning/pools.go planClusterFamilyMutation provisioningClusterGVR":                             "one kind: the provisioning Cluster",
	"engine/provisioning/upgrade.go upgradeCmd.Plan gvr":                                                        "one kind: the provisioning Cluster",
	"engine/provisioning/upgradestrategy.go upgradeStrategyCmd.Plan gvr":                                        "one kind: the provisioning Cluster",
	"engine/provisioning/virtualcluster.go CallerID selfuser.GVR":                                               "one kind: SelfUser review, no object is stored",
	"engine/rbac/deleteuser.go guardSelfDelete selfuser.GVR":                                                    "one kind: SelfUser review, no object is stored",
	"engine/rbac/grant.go grantCmd.Plan bindKind.GVR":                                                           "one kind: a role binding row",
	"engine/resources/create.go createCmd.Plan k.GVR":                                                           "any kind: the kind of the manifest; the namespace row runs ObjectChecks.Create",
	"engine/resources/patch.go patchCmd.Plan c.k.GVR":                                                           "any kind: the kind of the row; the namespace row runs ObjectChecks.Patch",
	"engine/user/create.go createCmd.Plan bk.GVR":                                                               "one kind: a global role binding row",
	"engine/user/create.go createCmd.Plan k.GVR":                                                                "one kind: User",
	"engine/user/create.go createCmd.Plan secretGVR":                                                            "one kind: Secret",
	"engine/user/create.go createCmd.execute bk.GVR":                                                            "one kind: a global role binding row",
	"engine/user/create.go createCmd.execute k.GVR":                                                             "one kind: User",
	"engine/user/create.go createCmd.execute secretGVR":                                                         "one kind: Secret",
}

// kubernetesWriteSitesOf returns the sorted keys of the writes in the Go
// source src of file name: a call of PlanCreate, PlanCreateObserved,
// PlanUpdate or PlanUpdateObserved, and a call of Create or Update with a
// context, a resource that is written as GVR, and at least two more
// arguments. It also returns, for each call of a function in shared, a key
// that ends with "calls" and the name of that function. A call in a function
// literal belongs to the function around it.
func kubernetesWriteSitesOf(name string, src any, shared []string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, decl := range f.Decls {
		fn := "(package level)"
		if fd, ok := decl.(*ast.FuncDecl); ok {
			fn = fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) > 0 {
				fn = strings.TrimPrefix(types.ExprString(fd.Recv.List[0].Type), "*") + "." + fn
			}
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var callee string
			switch c := call.Fun.(type) {
			case *ast.SelectorExpr:
				callee = c.Sel.Name
			case *ast.Ident:
				callee = c.Name
			}
			if slices.Contains(shared, callee) {
				seen[name+" "+fn+" calls "+callee] = true
				return true
			}
			resource := -1
			switch callee {
			case "PlanCreate", "PlanCreateObserved", "PlanUpdate", "PlanUpdateObserved":
				resource = 2
			case "Create", "Update":
				resource = 1
			}
			if resource < 0 || len(call.Args) < resource+3 {
				return true
			}
			gvr := types.ExprString(call.Args[resource])
			if (callee == "Create" || callee == "Update") && !strings.Contains(strings.ToLower(gvr), "gvr") {
				return true
			}
			seen[name+" "+fn+" "+gvr] = true
			return true
		})
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// sharedNamespaceWriters returns the functions without a receiver that have a
// row of the class "namespace" in table: the function of a key without a
// receiver.
func sharedNamespaceWriters(table map[string]string) []string {
	var shared []string
	for key, row := range table {
		if !strings.HasPrefix(row, "namespace:") {
			continue
		}
		fields := strings.Fields(key)
		if len(fields) == 3 && !strings.Contains(fields[1], ".") {
			shared = append(shared, fields[1])
		}
	}
	slices.Sort(shared)
	return shared
}

// kubernetesWriteSitesOfTree returns the writes of every Go file below
// internal/ that is not a test and is not in internal/testrancher, and the
// calls of the functions in shared.
func kubernetesWriteSitesOfTree(t *testing.T, shared []string) []string {
	t.Helper()
	root := os.DirFS("..")
	var sites []string
	err := fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == "testrancher" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := fs.ReadFile(root, path)
		if err != nil {
			return err
		}
		found, err := kubernetesWriteSitesOf(path, src, shared)
		sites = append(sites, found...)
		return err
	})
	require.NoError(t, err)
	slices.Sort(sites)
	return sites
}

// kubernetesWriteSiteProblems lists each write that has no row in table, each
// row that is not a write, each row with a class that is not listed, each
// write of the namespace row's resource whose row is not of the class
// "namespace", each row of that class for another resource, and each call of a
// shared Namespace writer whose row is not of the class "namespace caller".
func kubernetesWriteSiteProblems(sites []string, table map[string]string) []string {
	var problems []string
	isNamespace := func(site string) bool {
		_, gvr, _ := strings.Cut(strings.TrimSpace(site[strings.Index(site, " ")+1:]), " ")
		return strings.Contains(gvr, "nsKind")
	}
	for _, s := range sites {
		row, ok := table[s]
		isCaller := strings.Contains(s, " calls ")
		if !ok && isCaller {
			problems = append(problems, fmt.Sprintf("%s is a call of a shared Namespace writer and has no row in kubernetesWriteSites", s))
			continue
		}
		if !ok {
			problems = append(problems, fmt.Sprintf("%s writes an object and has no row in kubernetesWriteSites", s))
			continue
		}
		class, _, _ := strings.Cut(row, ":")
		if isCaller {
			if class != "namespace caller" {
				problems = append(problems, fmt.Sprintf("%s is a call of a shared Namespace writer and its row is of the class %q", s, class))
			}
			continue
		}
		if !slices.Contains([]string{"namespace", "any kind", "one kind", "seam"}, class) {
			problems = append(problems, fmt.Sprintf("%s has the class %q, not a listed one", s, class))
		}
		if isNamespace(s) && class != "namespace" {
			problems = append(problems, fmt.Sprintf("%s writes a Namespace and its row is of the class %q", s, class))
		}
		if !isNamespace(s) && class == "namespace" {
			problems = append(problems, fmt.Sprintf("%s has a row of the class \"namespace\" and does not write a Namespace", s))
		}
	}
	for s := range table {
		if !slices.Contains(sites, s) {
			problems = append(problems, fmt.Sprintf("%s has a row in kubernetesWriteSites and is not a write", s))
		}
	}
	slices.Sort(problems)
	return problems
}

// TestEveryWriteOfAnObjectIsClassified asserts each function that creates or
// updates an object has a row in kubernetesWriteSites, and each row is such a
// function. A command that began to write a Namespace, whatever its binding
// or flags, fails until its row says how it treats a Fleet namespace. The
// two writes of any kind run the object checks of the namespace row.
func TestEveryWriteOfAnObjectIsClassified(t *testing.T) {
	t.Parallel()
	sites := kubernetesWriteSitesOfTree(t, sharedNamespaceWriters(kubernetesWriteSites))
	require.NotEmpty(t, sites)
	require.Equal(t, []string{"planMembershipUpdate"}, sharedNamespaceWriters(kubernetesWriteSites))
	assert.Empty(t, kubernetesWriteSiteProblems(sites, kubernetesWriteSites))

	var anyKind []string
	for s, row := range kubernetesWriteSites {
		if strings.HasPrefix(row, "any kind:") {
			anyKind = append(anyKind, s)
		}
	}
	slices.Sort(anyKind)
	assert.Equal(t, []string{
		"engine/resources/create.go createCmd.Plan k.GVR",
		"engine/resources/patch.go patchCmd.Plan c.k.GVR",
	}, anyKind)
}

// TestTheWriteGuardFailsForAWriterOutsideTheTable asserts the guard reports a
// command that writes a Namespace in a function with other writes and no
// manifest flag, a writer of any kind that is not in the table, a row of the
// class "namespace" for another resource, a write of a Namespace in another
// class, a row that is not a write, a new caller of the shared Namespace
// writer, and a caller whose row is of another class.
func TestTheWriteGuardFailsForAWriterOutsideTheTable(t *testing.T) {
	t.Parallel()
	src := `package projects

func (c *createSecretCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	eff, exec, err := engine.PlanCreate(ctx, client, secretKind.GVR, ns, obj, secretKind.Redaction(), cluster, "secret", "Secret", true)
	_, _, _ = engine.PlanCreate(ctx, client, nsKind.GVR, "", nsObj, nsKind.Redaction(), cluster, "namespace", "Namespace", false)
	return eff, exec, err
}

func (c *applyCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	return engine.PlanUpdate(ctx, client, k.GVR, ns, obj, k.Redaction(), cluster, k.Name, k.K8sKind, nil, false)
}
`
	sites, err := kubernetesWriteSitesOf("engine/projects/secret.go", src, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"engine/projects/secret.go applyCmd.Plan k.GVR",
		"engine/projects/secret.go createSecretCmd.Plan nsKind.GVR",
		"engine/projects/secret.go createSecretCmd.Plan secretKind.GVR",
	}, sites)

	table := map[string]string{
		"engine/projects/secret.go createSecretCmd.Plan secretKind.GVR": "one kind: Secret",
	}
	assert.Equal(t, []string{
		"engine/projects/secret.go applyCmd.Plan k.GVR writes an object and has no row in kubernetesWriteSites",
		"engine/projects/secret.go createSecretCmd.Plan nsKind.GVR writes an object and has no row in kubernetesWriteSites",
	}, kubernetesWriteSiteProblems(sites, table))

	table = map[string]string{
		"engine/projects/secret.go applyCmd.Plan k.GVR":                 "namespace: refuses",
		"engine/projects/secret.go createSecretCmd.Plan nsKind.GVR":     "one kind: Namespace",
		"engine/projects/secret.go createSecretCmd.Plan secretKind.GVR": "one kind: Secret",
		"engine/projects/gone.go retiredCmd.Plan k.GVR":                 "one kind: Secret",
	}
	assert.Equal(t, []string{
		"engine/projects/gone.go retiredCmd.Plan k.GVR has a row in kubernetesWriteSites and is not a write",
		"engine/projects/secret.go applyCmd.Plan k.GVR has a row of the class \"namespace\" and does not write a Namespace",
		"engine/projects/secret.go createSecretCmd.Plan nsKind.GVR writes a Namespace and its row is of the class \"one kind\"",
	}, kubernetesWriteSiteProblems(sites, table))

	callerSrc := `package projects

func (c *renameNamespaceCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	return planMembershipUpdate(ctx, client, before, after, cluster, nil)
}

func (c *relabelCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	return planMembershipUpdate(ctx, client, before, after, cluster, nil)
}
`
	callers, err := kubernetesWriteSitesOf("engine/projects/rename.go", callerSrc, []string{"planMembershipUpdate"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"engine/projects/rename.go relabelCmd.Plan calls planMembershipUpdate",
		"engine/projects/rename.go renameNamespaceCmd.Plan calls planMembershipUpdate",
	}, callers)
	assert.Equal(t, []string{
		"engine/projects/rename.go relabelCmd.Plan calls planMembershipUpdate is a call of a shared Namespace writer and its row is of the class \"one kind\"",
		"engine/projects/rename.go renameNamespaceCmd.Plan calls planMembershipUpdate is a call of a shared Namespace writer and has no row in kubernetesWriteSites",
	}, kubernetesWriteSiteProblems(callers, map[string]string{
		"engine/projects/rename.go relabelCmd.Plan calls planMembershipUpdate": "one kind: Secret",
	}))
	assert.Equal(t, []string{"planMembershipUpdate"}, sharedNamespaceWriters(map[string]string{
		"engine/projects/membership.go planMembershipUpdate nsKind.GVR":   "namespace: shared",
		"engine/projects/namespace.go createNamespaceCmd.Plan nsKind.GVR": "namespace: a command",
	}))
}
