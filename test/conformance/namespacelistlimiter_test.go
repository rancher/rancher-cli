package conformance

import (
	"go/ast"
	"go/parser"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// namespaceListCallees are the functions that list one namespace at a time
// under a limit, each with the position of its limiter argument: the channel
// that has room for the most lists that run at once.
var namespaceListCallees = map[string]int{
	"InEachNamespace":   2,
	"listInProject":     4,
	"projectPodMetrics": 3,
}

// limiterForwarders are the functions that pass their own limiter parameter on
// to a callee of namespaceListCallees, each with why: their callers are checked
// by this scan, which checks the channel they pass.
var limiterForwarders = map[string]string{
	"internal/engine/inspect/project.go:listInProject":     "lists a gvr in each namespace with the limiter its caller passes; every caller of listInProject is checked by this scan",
	"internal/engine/inspect/project.go:projectPodMetrics": "lists the pod metrics with the limiter its caller passes; every caller of projectPodMetrics is checked by this scan",
}

// TestEveryNamespaceListTakesItsLimiterFromTheOneConstructor asserts that every
// call of engine.InEachNamespace, listInProject or projectPodMetrics in a
// non-test file under internal/ passes a limiter that comes from
// engine.NewNamespaceListLimiter(), either as the call itself or as a variable
// of the same function assigned from it. No command has a channel of another
// size. A function that passes on its own parameter is a key of
// limiterForwarders with a reason, and each key still does. It reads names
// only: a limiter passed through a field or a function result is not seen and
// is reported.
func TestEveryNamespaceListTakesItsLimiterFromTheOneConstructor(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	forwards := map[string]bool{}
	checked := map[string]int{}
	var offenders []string
	for i, file := range tree.files {
		path := tree.paths[i]
		if !strings.HasPrefix(path, "internal/") {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			made := limiterVariables(fn)
			params := map[string]bool{}
			for _, field := range fn.Type.Params.List {
				for _, name := range field.Names {
					params[name.Name] = true
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := calleeNameIgnoringTypeArguments(call)
				at, listed := namespaceListCallees[name]
				if !listed {
					return true
				}
				checked[name]++
				where := tree.fset.Position(call.Pos()).String()
				if len(call.Args) <= at {
					offenders = append(offenders, where+": "+name+" has no limiter argument")
					return true
				}
				switch arg := call.Args[at].(type) {
				case *ast.CallExpr:
					if calleeNameIgnoringTypeArguments(arg) != "NewNamespaceListLimiter" {
						offenders = append(offenders, where+": the limiter of "+name+" is not from NewNamespaceListLimiter")
					}
				case *ast.Ident:
					key := path + ":" + fn.Name.Name
					switch {
					case made[arg.Name]:
					case params[arg.Name] && limiterForwarders[key] != "":
						forwards[key] = true
					default:
						offenders = append(offenders, where+": the limiter "+arg.Name+" of "+name+" in "+key+" is not assigned from NewNamespaceListLimiter and is not a listed forwarder")
					}
				default:
					offenders = append(offenders, where+": the limiter of "+name+" is not from NewNamespaceListLimiter")
				}
				return true
			})
		}
	}
	assert.Empty(t, offenders)
	for name := range namespaceListCallees {
		assert.Positive(t, checked[name], "no call of %s was seen", name)
	}
	for key, reason := range limiterForwarders {
		assert.NotEmpty(t, reason, key)
		assert.True(t, forwards[key], "limiterForwarders lists %s, which passes on no limiter parameter", key)
	}
}

// limiterVariables returns the names of the variables fn assigns from a call
// of NewNamespaceListLimiter.
func limiterVariables(fn *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || len(assign.Lhs) != 1 {
			return true
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok || calleeNameIgnoringTypeArguments(call) != "NewNamespaceListLimiter" {
			return true
		}
		if id, ok := assign.Lhs[0].(*ast.Ident); ok {
			out[id.Name] = true
		}
		return true
	})
	return out
}

// calleeNameIgnoringTypeArguments is calleeName for a call that spells out the
// type arguments of a generic function, as in f[T](x) or pkg.f[T, U](x).
func calleeNameIgnoringTypeArguments(call *ast.CallExpr) string {
	fun := call.Fun
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = f.X
	case *ast.IndexListExpr:
		fun = f.X
	}
	return calleeName(&ast.CallExpr{Fun: fun})
}

// TestCalleeNameIgnoringTypeArguments asserts that the scan above sees the
// callee of a call with explicit type arguments, which calleeName does not.
func TestCalleeNameIgnoringTypeArguments(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]string{
		"engine.InEachNamespace[T](a)": "InEachNamespace",
		"InEachNamespace[T](a)":        "InEachNamespace",
		"listInProject[A, B](a)":       "listInProject",
		"engine.InEachNamespace(a)":    "InEachNamespace",
		"f(a)":                         "f",
	} {
		expr, err := parser.ParseExpr(source)
		require.NoError(t, err, source)
		call, ok := expr.(*ast.CallExpr)
		require.True(t, ok, source)
		assert.Equal(t, want, calleeNameIgnoringTypeArguments(call), source)
	}
}
