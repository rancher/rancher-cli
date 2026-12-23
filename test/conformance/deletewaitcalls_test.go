package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The bindings of a delete under internal/engine to the object that it
// deletes.
const (
	// bindingArgument: the object whose name the caller gave.
	bindingArgument = "argument"
	// bindingLabel: an object whose name the caller did not give, deleted only when
	// its labels equal the Rancher cluster id and the uid of the provisioning
	// cluster that the command read.
	bindingLabel = "label"
	// bindingListedByTheServer: objects that a list of the server returned.
	bindingListedByTheServer = "listedByTheServer"
)

// engineDeleteRow is a function under internal/engine that sends a delete that
// is not a dry run: file and function, what binds the delete to its object
// (binding) and why, the test that asserts the binding of a label row or of an
// argument row that deletes several objects, and the reason the function does
// not wait for what it deletes (empty when it waits).
type engineDeleteRow struct {
	file, function, binding, reason, test, noWait string
}

// engineDeleteSends has one row for each function under internal/engine that
// sends a delete that is not a dry run.
var engineDeleteSends = []engineDeleteRow{
	{file: "internal/engine/resources/delete.go", function: "PlanFromFetched", binding: bindingArgument,
		reason: "the object whose name the caller gave"},
	{file: "internal/engine/resources/delete.go", function: "deleteCmd.planWithUID", binding: bindingArgument,
		reason: "the object whose name the caller gave, bound by its uid",
		noWait: "the caller cannot get the object: every read of it would be refused, and the result says the command does not wait for it"},
	{file: "internal/engine/resources/deleteproject.go", function: "deleteProjectCmd.deleteProject", binding: bindingArgument,
		reason: "the project whose name the caller gave"},
	{file: "internal/engine/resources/deleteproject.go", function: "deleteProjectCmd.execDeleteNamespaces", binding: bindingArgument,
		reason: "the namespaces whose names the caller gave, each a namespace of the project when the run read it",
		test:   "TestDeleteProjectDeletesOnlyTheNamespacesTheCallerListed"},
	{file: "internal/engine/rbac/revoke.go", function: "revokeCmd.Plan", binding: bindingListedByTheServer,
		reason: "the role bindings of the subject and the role that a list returned, each shown by name in the preview",
		noWait: "revoke is not a delete command; it deletes role bindings"},
	{file: "internal/engine/k3k/virtualdelete.go", function: "execDeleteVirtual", binding: bindingLabel,
		reason: "the provisioning cluster whose name the caller gave and the host objects whose labels match, in one loop",
		test:   "TestDeleteVirtualClusterDeletesOnlyTheHostObjectsWithTheLabelsOfItsCluster",
		noWait: "it deletes the provisioning cluster and up to four host objects in order and then waits for each of them in a loop of its own, within one time limit that starts at the first delete; TestDeleteVirtualClusterWaitsUntilEveryObjectIsGone asserts the wait"},
	{file: "internal/engine/k3k/virtualapply.go", function: "previewReplace", binding: bindingLabel,
		reason: "an import object whose labels match",
		test:   "TestCreateVirtualClusterReplacesOnlyTheImportObjectsWithTheLabelsOfItsCluster",
		noWait: "the delete of an import ConfigMap or Job that the run replaces: the run creates the replacement under the same name right after, and does not wait for the old object to be gone"},
}

// deleteCallsWithoutWait are the functions of engineDeleteSends that do not
// wait for what they delete, each with the reason it does not wait.
var deleteCallsWithoutWait = withReasonForNotWaiting(engineDeleteSends)

// virtualHostDeleteRows are the functions of engineDeleteSends that rule 15
// of BEHAVIOR.md says are label rows: the host deletes of delete
// virtual-cluster and the deletes that the create virtual-cluster command
// sends to replace an import object. Each
// is a file and a function, as in engineDeleteSends.
var virtualHostDeleteRows = []string{
	"internal/engine/k3k/virtualdelete.go execDeleteVirtual",
	"internal/engine/k3k/virtualapply.go previewReplace",
}

// severalObjectArgumentRows are the functions of engineDeleteSends that delete
// several objects whose names the caller gave. Rule 15 of BEHAVIOR.md makes
// each an argument row with a test that asserts its binding. The list is
// written by hand: the scan finds such a function when it sends its delete
// inside a range statement, and a function that loops another way gets no
// requirement until it is listed here. Each is a file and a function, as in
// engineDeleteSends.
var severalObjectArgumentRows = []string{
	"internal/engine/resources/deleteproject.go deleteProjectCmd.execDeleteNamespaces",
}

// deletesWithoutALabel are the functions of engineDeleteSends whose binding is
// listedByTheServer: the objects that a list of the server returned, which no
// label binds, each with the reason.
var deletesWithoutALabel = listedByTheServerRows(engineDeleteSends)

// withReasonForNotWaiting is the rows of rows that have a reason for not
// waiting, with that reason.
func withReasonForNotWaiting(rows []engineDeleteRow) []struct{ file, function, reason string } {
	var out []struct{ file, function, reason string }
	for _, r := range rows {
		if r.noWait != "" {
			out = append(out, struct{ file, function, reason string }{r.file, r.function, r.noWait})
		}
	}
	return out
}

// listedByTheServerRows is the rows of rows whose binding is
// bindingListedByTheServer.
func listedByTheServerRows(rows []engineDeleteRow) []struct{ file, function, reason string } {
	var out []struct{ file, function, reason string }
	for _, r := range rows {
		if r.binding == bindingListedByTheServer {
			out = append(out, struct{ file, function, reason string }{r.file, r.function, r.reason})
		}
	}
	return out
}

// funcDeclName is the name of a function declaration: "Type.Method" for a
// method, the name alone for a function.
func funcDeclName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	typ := fd.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

// deleteSend is one call of a method named Delete or DeleteWithUID with six
// arguments whose last argument (dryRun) is not the literal true.
type deleteSend struct {
	// function is the declaration the call is in, as funcDeclName names it.
	function string
	// at is the position of the call.
	at string
	// waits is true when the same innermost function holds a call of
	// waitDeleted that follows the delete, binds its error result to a named
	// variable and waits for the object the delete names.
	waits bool
	// inRange is true when the call sits inside a range statement of its
	// innermost function: the function deletes more than one object.
	inRange bool
}

// functionCalls are the calls of one innermost function: the function
// declaration or function literal that holds them directly, not one nested
// in it.
type functionCalls struct {
	deletes []*ast.CallExpr
	waits   []waitCall
	// ranged says, for each of deletes, whether it is inside a range
	// statement of this function.
	ranged map[*ast.CallExpr]bool
}

// waitCall is a call of waitDeleted and whether its error result is bound to
// a variable that is not the blank identifier.
type waitCall struct {
	call  *ast.CallExpr
	bound bool
}

// findDeleteSends parses the Go source of path (read from the file when src
// is nil) and returns every send of a delete that is not a dry run, each
// with whether it waits. A send waits when a call of waitDeleted in the same
// innermost function (the same function declaration or function literal, not
// one nested in it or one that holds it):
//   - comes after the call of Delete in source order;
//   - has its error result bound to a variable that is not the blank
//     identifier (a bare call or a discarded result does not count);
//   - has a targets argument (the third) that is not the literal nil and
//     names the name argument of the Delete (the fourth) as namesObject
//     says: the `name:` field of a literal, the name argument of
//     newDeleteTarget, or the index of the waits map (a wait for another
//     object does not count).
//
// The rule reads the source and has these limits. Whether the wait is reached
// is the behavior rows' job (internal/cli deletewait_conformance_test.go): a
// wait in a branch that never runs, such as an if false, or on another client
// is not detected. The scan sees only a method named Delete or DeleteWithUID
// with six arguments in a non-test file under internal/engine: a call of another
// arity, a call through a method value, a raw HTTP DELETE request and any
// delete outside internal/engine are not seen (no DeleteCollection exists in
// the repository). A three-clause for statement (the retry loop of
// deleteProjectCmd.deleteProject is one) and a delete in a helper that a loop
// calls are not seen as in a loop. The behavior rows cover the delete commands
// the registry builds and one row for delete project with --delete-namespace,
// added by hand: a new flag on another delete command that changes how it
// sends the delete gets no row until someone adds one.
func findDeleteSends(path string, src any) ([]deleteSend, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	var sends []deleteSend
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		var stack []ast.Node
		var functions []*functionCalls
		var popped []*functionCalls
		ast.Inspect(fd, func(n ast.Node) bool {
			if n == nil {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				switch top.(type) {
				case *ast.FuncDecl, *ast.FuncLit:
					popped = append(popped, functions[len(functions)-1])
					functions = functions[:len(functions)-1]
				}
				return true
			}
			stack = append(stack, n)
			switch n.(type) {
			case *ast.FuncDecl, *ast.FuncLit:
				functions = append(functions, &functionCalls{})
			}
			call, ok := n.(*ast.CallExpr)
			if !ok || len(functions) == 0 {
				return true
			}
			current := functions[len(functions)-1]
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				if (fun.Sel.Name != "Delete" && fun.Sel.Name != "DeleteWithUID") || len(call.Args) != 6 {
					return true
				}
				if last, ok := call.Args[5].(*ast.Ident); ok && last.Name == "true" {
					return true
				}
				current.deletes = append(current.deletes, call)
				if current.ranged == nil {
					current.ranged = map[*ast.CallExpr]bool{}
				}
				current.ranged[call] = inRangeLoop(stack)
			case *ast.Ident:
				if fun.Name == "waitDeleted" {
					current.waits = append(current.waits, waitCall{call: call, bound: errorBound(stack, call)})
				}
			}
			return true
		})
		for _, fn := range popped {
			for _, del := range fn.deletes {
				sends = append(sends, deleteSend{function: funcDeclName(fd), at: fset.Position(del.Pos()).String(), waits: waitsAfter(del, fn.waits), inRange: fn.ranged[del]})
			}
		}
	}
	return sends, nil
}

// inRangeLoop reports whether the call, the last node of stack, sits inside a
// range statement before the innermost function declaration or function
// literal that holds it: a call in a closure declared inside a range
// statement is not in it.
func inRangeLoop(stack []ast.Node) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		switch stack[i].(type) {
		case *ast.FuncDecl, *ast.FuncLit:
			return false
		case *ast.RangeStmt:
			return true
		}
	}
	return false
}

// errorBound reports whether the call, the last node of stack, is the only
// value of an assignment or a declaration whose second result is a name other
// than _.
func errorBound(stack []ast.Node, call *ast.CallExpr) bool {
	if len(stack) < 2 {
		return false
	}
	var lhs []ast.Expr
	switch parent := stack[len(stack)-2].(type) {
	case *ast.AssignStmt:
		if len(parent.Rhs) != 1 || parent.Rhs[0] != call {
			return false
		}
		lhs = parent.Lhs
	case *ast.ValueSpec:
		if len(parent.Values) != 1 || parent.Values[0] != call {
			return false
		}
		for _, name := range parent.Names {
			lhs = append(lhs, name)
		}
	default:
		return false
	}
	if len(lhs) != 2 {
		return false
	}
	id, ok := lhs[1].(*ast.Ident)
	return ok && id.Name != "_"
}

// waitsAfter reports whether one of the waits satisfies the rule of
// findDeleteSends for del.
func waitsAfter(del *ast.CallExpr, waits []waitCall) bool {
	name := types.ExprString(del.Args[3])
	for _, w := range waits {
		if w.call.Pos() < del.End() || !w.bound || len(w.call.Args) < 3 {
			continue
		}
		targets := w.call.Args[2]
		if id, ok := targets.(*ast.Ident); ok && id.Name == "nil" {
			continue
		}
		if namesObject(targets, name) {
			return true
		}
	}
	return false
}

// namesObject reports whether the targets expression names the object called
// text, a Delete's name argument, in a place that says which object is
// waited for: the value of a `name:` field of a composite literal, the third
// argument of a call of newDeleteTarget(k, ns, name, obj, cluster), or the
// index of the waits map (waits[name]). The same text in any other place, such
// as the value of an `ns:` field, another argument, a call of another function
// or the index of another map, does not count.
func namesObject(root ast.Node, text string) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			for _, elt := range n.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "name" && types.ExprString(kv.Value) == text {
						found = true
					}
					found = found || namesObject(kv.Value, text)
					continue
				}
				found = found || namesObject(elt, text)
			}
			return false
		case *ast.CallExpr:
			if fun, ok := n.Fun.(*ast.Ident); ok && fun.Name == "newDeleteTarget" && len(n.Args) > 2 && types.ExprString(n.Args[2]) == text {
				found = true
			}
		case *ast.IndexExpr:
			if isWaitsMap(n.X) && types.ExprString(n.Index) == text {
				found = true
			}
		}
		return !found
	})
	return found
}

// isWaitsMap reports whether x is the map of waits by namespace name: waits or
// a field named waits.
func isWaitsMap(x ast.Expr) bool {
	switch x := x.(type) {
	case *ast.Ident:
		return x.Name == "waits"
	case *ast.SelectorExpr:
		return x.Sel.Name == "waits"
	}
	return false
}

// TestEveryDeleteUnderTheEngineWaitsOrIsListed asserts that every call of a
// method named Delete or DeleteWithUID with six arguments in a non-test file under
// internal/engine whose last argument (dryRun) is not the literal true is in
// a function that waits for what it deleted, by the rule of findDeleteSends,
// or is listed in deleteCallsWithoutWait with its reason; and that every
// listed function still holds such a call.
func TestEveryDeleteUnderTheEngineWaitsOrIsListed(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	var offenders []string
	seen := map[string]bool{}
	for _, path := range files {
		if !strings.HasPrefix(path, "internal/engine/") || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		sends, perr := findDeleteSends(path, nil)
		require.NoError(t, perr, path)
		for _, send := range sends {
			seen[path+" "+send.function] = true
			if send.waits {
				continue
			}
			listed := false
			for _, l := range deleteCallsWithoutWait {
				if l.file == path && l.function == send.function {
					listed = true
				}
			}
			if !listed {
				offenders = append(offenders, fmt.Sprintf("%s: %s", send.at, send.function))
			}
		}
	}
	assert.Empty(t, offenders, "a delete that is not a dry run is followed in its function by a wait for what it deleted, or is listed with its reason")
	assert.True(t, seen["internal/engine/resources/delete.go PlanFromFetched"], "PlanFromFetched sends the delete")
	assert.True(t, seen["internal/engine/resources/delete.go deleteCmd.planWithUID"], "planWithUID sends the delete with a uid precondition")
	assert.True(t, seen["internal/engine/resources/deleteproject.go deleteProjectCmd.execDeleteNamespaces"], "execDeleteNamespaces sends the namespace deletes")
	assert.True(t, seen["internal/engine/resources/deleteproject.go deleteProjectCmd.deleteProject"], "deleteProject sends the project delete")
	for _, l := range deleteCallsWithoutWait {
		assert.True(t, seen[l.file+" "+l.function], "%s %s is listed and sends no delete", l.file, l.function)
	}
}

// TestTheDeleteRuleFindsAWaitOnlyWhenItWaitsForTheDeletedObject asserts the
// rule of findDeleteSends on small sources: a delete is followed by a wait
// that comes after it, binds its error result and waits for the object the
// delete names, in the same function; a wait for another object, a wait with
// no targets, a wait in another function, a wait before the delete, a wait
// whose result is discarded and a bare call do not count.
func TestTheDeleteRuleFindsAWaitOnlyWhenItWaitsForTheDeletedObject(t *testing.T) {
	t.Parallel()
	const head = "package p\n\nfunc f(ctx context.Context, c client, ns, name, other string) error {\n"
	for _, tc := range []struct {
		name string
		body string
		want []bool
	}{
		{"a wait for the object", head + `
	if err := c.Delete(ctx, gvr, ns, name, "1", false); err != nil {
		return err
	}
	end, err := waitDeleted(ctx, c, []deleteTarget{newDeleteTarget(k, ns, name, obj)}, deadline, "5m")
	_ = end
	return err
}`, []bool{true}},
		{"a wait for the object bound with a declaration", head + `
	if err := c.Delete(ctx, gvr, ns, name, "1", false); err != nil {
		return err
	}
	var end, err = waitDeleted(ctx, c, []deleteTarget{{name: name}}, deadline, "5m")
	_ = end
	return err
}`, []bool{true}},
		{"a wait for another object", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	end, err := waitDeleted(ctx, c, []deleteTarget{newDeleteTarget(k, ns, other, obj)}, deadline, "5m")
	_ = end
	return err
}`, []bool{false}},
		{"the name in another position of the helper", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	end, err := waitDeleted(ctx, c, []deleteTarget{newDeleteTarget(k, name, other, obj)}, deadline, "5m")
	_ = end
	return err
}`, []bool{false}},
		{"the name in another field", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	end, err := waitDeleted(ctx, c, []deleteTarget{{ns: name, name: other}}, deadline, "5m")
	_ = end
	return err
}`, []bool{false}},
		{"a wait found by index", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	end, err := waitDeleted(ctx, c, []deleteTarget{waits[name]}, deadline, "5m")
	_ = end
	return err
}`, []bool{true}},
		{"a wait found by the name field", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	end, err := waitDeleted(ctx, c, []deleteTarget{{ns: ns, name: name}}, deadline, "5m")
	_ = end
	return err
}`, []bool{true}},
		{"the name as the third argument of another function", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	end, err := waitDeleted(ctx, c, []deleteTarget{pick(k, ns, name, obj)}, deadline, "5m")
	_ = end
	return err
}`, []bool{false}},
		{"the name as the index of another map", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	end, err := waitDeleted(ctx, c, []deleteTarget{others[name]}, deadline, "5m")
	_ = end
	return err
}`, []bool{false}},
		{"a wait with no targets", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	end, err := waitDeleted(ctx, c, nil, deadline, "5m")
	_ = end
	return err
}`, []bool{false}},
		{"the delete in a closure and the wait in the declaration", head + `
	run := func() error {
		return c.Delete(ctx, gvr, ns, name, "1", false)
	}
	_ = run
	end, err := waitDeleted(ctx, c, []deleteTarget{newDeleteTarget(k, ns, name, obj)}, deadline, "5m")
	_ = end
	return err
}`, []bool{false}},
		{"the delete in the declaration and the wait in a closure", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	return func() error {
		end, err := waitDeleted(ctx, c, []deleteTarget{newDeleteTarget(k, ns, name, obj)}, deadline, "5m")
		_ = end
		return err
	}()
}`, []bool{false}},
		{"the wait before the delete", head + `
	end, err := waitDeleted(ctx, c, []deleteTarget{newDeleteTarget(k, ns, name, obj)}, deadline, "5m")
	_ = end
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	return err
}`, []bool{false}},
		{"the result discarded", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	_, _ = waitDeleted(ctx, c, []deleteTarget{newDeleteTarget(k, ns, name, obj)}, deadline, "5m")
	return nil
}`, []bool{false}},
		{"a bare call", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	waitDeleted(ctx, c, []deleteTarget{newDeleteTarget(k, ns, name, obj)}, deadline, "5m")
	return nil
}`, []bool{false}},
		{"a dry run and a call with other arguments", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", true)
	_ = c.Delete(ctx, name)
	_ = c.Remove(ctx, gvr, ns, name, "1", false)
	return nil
}`, nil},
		{"two deletes and one wait", head + `
	_ = c.Delete(ctx, gvr, ns, name, "1", false)
	_ = c.Delete(ctx, gvr, ns, other, "1", false)
	end, err := waitDeleted(ctx, c, []deleteTarget{newDeleteTarget(k, ns, name, obj)}, deadline, "5m")
	_ = end
	return err
}`, []bool{true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sends, err := findDeleteSends("snippet.go", tc.body)
			require.NoError(t, err)
			var got []bool
			for _, s := range sends {
				got = append(got, s.waits)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// engineDeleteProblems returns one problem for each way that rows and the
// sends that the scan found disagree: a send in a function that has no row, a
// row whose function sends no delete, two rows for one function, a binding that
// is none of the three, a row with an empty reason, a label row whose test is
// not declared, and an argument row of a function that deletes several objects
// whose test is not declared. A function in labelRows ("file function") needs
// a row, and the binding of that row is label. A function in severalRows needs
// a row, and the binding of that row is argument. A function in ranged, which
// has a send in a range statement (one send in a range statement and one
// outside it make the function ranged), or in severalRows has an argument row
// that needs a declared test. sends maps "file function" to the position of a
// send in it; tests maps the name of each declared test function to its files.
func engineDeleteProblems(rows []engineDeleteRow, sends map[string]string, tests map[string][]string, labelRows []string, ranged map[string]bool, severalRows []string) []string {
	var problems []string
	rowed := map[string]bool{}
	for _, r := range rows {
		id := r.file + " " + r.function
		if rowed[id] {
			problems = append(problems, id+": two rows")
		}
		rowed[id] = true
		if _, ok := sends[id]; !ok {
			problems = append(problems, id+": the row's function sends no delete")
		}
		switch r.binding {
		case bindingArgument, bindingListedByTheServer:
		case bindingLabel:
			if len(tests[r.test]) == 0 {
				problems = append(problems, fmt.Sprintf("%s: the label row's test %q is not declared", id, r.test))
			}
		default:
			problems = append(problems, fmt.Sprintf("%s: the binding %q is none of %s, %s and %s", id, r.binding, bindingArgument, bindingLabel, bindingListedByTheServer))
		}
		if r.reason == "" {
			problems = append(problems, id+": the row has no reason")
		}
		if slices.Contains(labelRows, id) && r.binding != bindingLabel {
			problems = append(problems, fmt.Sprintf("%s: the row of a host delete of a virtual cluster has the binding %q, not %s", id, r.binding, bindingLabel))
		}
		several := slices.Contains(severalRows, id)
		if several && r.binding != bindingArgument {
			problems = append(problems, fmt.Sprintf("%s: the row of a delete of several named objects has the binding %q, not %s", id, r.binding, bindingArgument))
		}
		if r.binding == bindingArgument && (several || ranged[id]) && len(tests[r.test]) == 0 {
			problems = append(problems, fmt.Sprintf("%s: the argument row of a delete of several named objects names the test %q, which is not declared", id, r.test))
		}
	}
	for _, id := range severalRows {
		if !rowed[id] {
			problems = append(problems, id+": the table has no row for a delete of several named objects")
		}
	}
	for _, id := range labelRows {
		if !rowed[id] {
			problems = append(problems, id+": the table has no row for a host delete of a virtual cluster")
		}
	}
	for id, at := range sends {
		if !rowed[id] {
			problems = append(problems, fmt.Sprintf("%s: the function sends a delete and has no row (%s)", id, at))
		}
	}
	slices.Sort(problems)
	return problems
}

// TestEveryDeleteUnderTheEngineSaysWhatBindsIt asserts that every call of a
// method named Delete or DeleteWithUID with six arguments in a non-test file
// under internal/engine whose last argument (dryRun) is not the literal true
// is in a function that has a row in engineDeleteSends, and that each row has
// one of the three bindings, a reason, and for a label row the name of a test
// that exists. It asserts that an argument row of a function that deletes
// several objects, one that sends its delete in a range statement or one in
// severalObjectArgumentRows, names a test that exists. It asserts that
// deletesWithoutALabel is the listedByTheServer rows, and that the rows of
// virtualHostDeleteRows have the binding label. The
// scan sees six-argument deletes under internal/engine only; updates,
// a call of another arity, a call through a method value and a raw HTTP DELETE
// are outside it, and token revokes outside internal/engine are checked by
// TestTokenRevokesOnlyFromTheFilesThatMayDeleteTokens. It allows one row for
// each function. The scan does not check what a row claims; the test of each
// label row asserts the behavior.
func TestEveryDeleteUnderTheEngineSaysWhatBindsIt(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	sends := map[string]string{}
	ranged := map[string]bool{}
	for _, path := range files {
		if !strings.HasPrefix(path, "internal/engine/") || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		found, perr := findDeleteSends(path, nil)
		require.NoError(t, perr, path)
		for _, send := range found {
			sends[path+" "+send.function] = send.at
			if send.inRange {
				ranged[path+" "+send.function] = true
			}
		}
	}
	tests, err := surfaceDeclaredTests()
	require.NoError(t, err)
	assert.Empty(t, engineDeleteProblems(engineDeleteSends, sends, tests, virtualHostDeleteRows, ranged, severalObjectArgumentRows), "every delete under the engine is in a function with a row that says what binds it to its object")

	var listed []struct{ file, function, reason string }
	for _, r := range engineDeleteSends {
		if r.binding == bindingListedByTheServer {
			listed = append(listed, struct{ file, function, reason string }{r.file, r.function, r.reason})
		}
	}
	assert.Equal(t, listed, deletesWithoutALabel, "deletesWithoutALabel is the listedByTheServer rows")
}

// TestTheDeleteBindingRuleFindsEachWayARowIsWrong asserts the checks of
// engineDeleteProblems on small tables: a send with no row, a row with no send,
// two rows for a function, a binding that is none of the three, an empty
// reason, a label row whose test is not declared, a host delete row of a
// virtual cluster that is not a label row and a missing host delete row are each
// one problem, and a table that agrees with the sends has none.
func TestTheDeleteBindingRuleFindsEachWayARowIsWrong(t *testing.T) {
	t.Parallel()
	sends := map[string]string{"a.go f": "a.go:1"}
	tests := map[string][]string{"TestF": {"a_test.go"}}
	good := engineDeleteRow{file: "a.go", function: "f", binding: bindingLabel, reason: "why", test: "TestF"}
	for _, tc := range []struct {
		name  string
		rows  []engineDeleteRow
		sends map[string]string
		want  string
	}{
		{"a table that agrees", []engineDeleteRow{good}, sends, ""},
		{"a send with no row", nil, sends, "a.go f: the function sends a delete and has no row (a.go:1)"},
		{"a row with no send", []engineDeleteRow{good}, map[string]string{}, "a.go f: the row's function sends no delete"},
		{"two rows for a function", []engineDeleteRow{good, good}, sends, "a.go f: two rows"},
		{"a binding that is none of the three", []engineDeleteRow{{file: "a.go", function: "f", binding: "other", reason: "why"}}, sends, `a.go f: the binding "other" is none of argument, label and listedByTheServer`},
		{"an empty reason", []engineDeleteRow{{file: "a.go", function: "f", binding: bindingArgument}}, sends, "a.go f: the row has no reason"},
		{"a label row whose test is not declared", []engineDeleteRow{{file: "a.go", function: "f", binding: bindingLabel, reason: "why", test: "TestMissing"}}, sends, `a.go f: the label row's test "TestMissing" is not declared`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			problems := engineDeleteProblems(tc.rows, tc.sends, tests, nil, nil, nil)
			if tc.want == "" {
				assert.Empty(t, problems)
				return
			}
			assert.Equal(t, []string{tc.want}, problems)
		})
	}
	for _, tc := range []struct {
		name string
		rows []engineDeleteRow
		want string
	}{
		{"a host delete row that is not a label row", []engineDeleteRow{{file: "a.go", function: "f", binding: bindingArgument, reason: "why"}},
			`a.go f: the row of a host delete of a virtual cluster has the binding "argument", not label`},
		{"a host delete with no row", nil, "a.go f: the table has no row for a host delete of a virtual cluster"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sent := sends
			if tc.rows == nil {
				sent = map[string]string{}
			}
			assert.Equal(t, []string{tc.want}, engineDeleteProblems(tc.rows, sent, tests, []string{"a.go f"}, nil, nil))
		})
	}
	for _, tc := range []struct {
		name    string
		rows    []engineDeleteRow
		sends   map[string]string
		ranged  map[string]bool
		several []string
		want    string
	}{
		{"a row of a delete of several named objects that is not an argument row", []engineDeleteRow{{file: "a.go", function: "f", binding: bindingListedByTheServer, reason: "why"}}, sends, nil, []string{"a.go f"},
			`a.go f: the row of a delete of several named objects has the binding "listedByTheServer", not argument`},
		{"an argument row of a delete of several named objects without a declared test", []engineDeleteRow{{file: "a.go", function: "f", binding: bindingArgument, reason: "why"}}, sends, nil, []string{"a.go f"},
			`a.go f: the argument row of a delete of several named objects names the test "", which is not declared`},
		{"a delete of several named objects with no row", nil, map[string]string{}, nil, []string{"a.go f"},
			"a.go f: the table has no row for a delete of several named objects"},
		{"an argument row of a function that sends in a range statement without a declared test", []engineDeleteRow{{file: "a.go", function: "f", binding: bindingArgument, reason: "why", test: "TestMissing"}}, sends, map[string]bool{"a.go f": true}, nil,
			`a.go f: the argument row of a delete of several named objects names the test "TestMissing", which is not declared`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, []string{tc.want}, engineDeleteProblems(tc.rows, tc.sends, tests, nil, tc.ranged, tc.several))
		})
	}
	severalRow := []engineDeleteRow{{file: "a.go", function: "f", binding: bindingArgument, reason: "why", test: "TestF"}}
	assert.Empty(t, engineDeleteProblems(severalRow, sends, tests, nil, map[string]bool{"a.go f": true}, []string{"a.go f"}), "an argument row with a declared test")
}

// TestDeleteSendsInARangeLoopAreFound asserts findDeleteSends says whether a
// delete sits inside a range statement of its own function: a delete in a range
// statement does; one in a three-clause for statement, one in a closure
// declared inside a range statement and called there, and one after the range
// statement do not.
func TestDeleteSendsInARangeLoopAreFound(t *testing.T) {
	t.Parallel()
	const head = "package p\n\nfunc f(ctx context.Context, c client, ns string, names []string) error {\n"
	for _, tc := range []struct {
		name string
		body string
		want []bool
	}{
		{"a delete in a range statement", head + `
	for _, x := range names {
		_ = c.Delete(ctx, gvr, ns, x, "1", false)
	}
	return nil
}`, []bool{true}},
		{"a delete in a three-clause for statement", head + `
	for i := 0; i < 3; i++ {
		_ = c.Delete(ctx, gvr, ns, names[i], "1", false)
	}
	return nil
}`, []bool{false}},
		{"a delete in a closure declared inside a range statement", head + `
	for _, x := range names {
		func() {
			_ = c.Delete(ctx, gvr, ns, x, "1", false)
		}()
	}
	return nil
}`, []bool{false}},
		{"a delete after a range statement", head + `
	for _, x := range names {
		_ = x
	}
	_ = c.Delete(ctx, gvr, ns, "n", "1", false)
	return nil
}`, []bool{false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sends, err := findDeleteSends("snippet.go", tc.body)
			require.NoError(t, err)
			var got []bool
			for _, s := range sends {
				got = append(got, s.inRange)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
