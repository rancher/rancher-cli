package conformance

import (
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// TestTheProfileObjectIsBuiltAgainAfterEveryResolution asserts, by a
// type-checked scan of every non-test Go file outside internal/config, that
// every call of config.Config.EffectiveFor or config.Config.Effective assigns
// the connection it resolves
// and is followed, as the next statement, by
//
//	if <callback> != nil { <callback>(<connection>) }
//
// the call that builds the run's profile object again from the run's config:
// a resolution may load config.yaml again and change that config in place,
// and an error the command raises after it carries the object of that load.
// The callbacks are the client factory's afterResolve and the resolved
// handle auth status and kubeconfig are given.
func TestTheProfileObjectIsBuiltAgainAfterEveryResolution(t *testing.T) {
	t.Parallel()
	pkgs, err := fieldManagerPackages()
	require.NoError(t, err)
	wd, err := os.Getwd()
	require.NoError(t, err)
	var calls, missing []string
	for _, pkg := range pkgs {
		if pkg.PkgPath == configPackage {
			continue
		}
		for _, r := range effectiveForCalls(pkg, wd) {
			calls = append(calls, r.pos)
			if !r.rebuilt {
				missing = append(missing, r.pos)
			}
		}
	}
	require.NotEmpty(t, calls, "the scan finds the calls of EffectiveFor")
	assert.Empty(t, missing, "a call of EffectiveFor or Effective not followed by the call that builds the profile object again from the run's config")
}

// resolution is one call that resolves the connection and whether the statement after it
// builds the profile object again.
type resolution struct {
	pos     string
	rebuilt bool
}

// effectiveForCalls is every call of config.Config.EffectiveFor or
// config.Config.Effective in the non-test files of pkg.
func effectiveForCalls(pkg *packages.Package, wd string) []resolution {
	info := pkg.TypesInfo
	var out []resolution
	for _, f := range pkg.Syntax {
		name := pkg.Fset.Position(f.Pos()).Filename
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		rel, err := filepath.Rel(wd, name)
		if err != nil {
			rel = name
		}
		rel = filepath.ToSlash(rel)
		seen := map[*ast.CallExpr]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			block, ok := n.(*ast.BlockStmt)
			if !ok {
				return true
			}
			for i, stmt := range block.List {
				as, ok := stmt.(*ast.AssignStmt)
				if !ok || len(as.Rhs) != 1 {
					continue
				}
				call, ok := ast.Unparen(as.Rhs[0]).(*ast.CallExpr)
				if !ok || !isEffectiveFor(info, call) {
					continue
				}
				seen[call] = true
				r := resolution{pos: fmt.Sprintf("%s:%d", rel, pkg.Fset.Position(call.Pos()).Line)}
				if i+1 < len(block.List) {
					r.rebuilt = rebuildsWith(block.List[i+1], as.Lhs[0])
				}
				out = append(out, r)
			}
			return true
		})
		// A call that is not the right side of an assignment in a block
		// cannot be followed by the rebuild.
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if ok && isEffectiveFor(info, call) && !seen[call] {
				out = append(out, resolution{pos: fmt.Sprintf("%s:%d", rel, pkg.Fset.Position(call.Pos()).Line)})
			}
			return true
		})
	}
	return out
}

// isEffectiveFor reports whether call resolves the run's connection:
// config.Config.EffectiveFor, or config.Config.Effective, which calls it with
// no selection.
func isEffectiveFor(info *types.Info, call *ast.CallExpr) bool {
	switch calleeOf(info, call) {
	case configPackage + ".Config.EffectiveFor", configPackage + ".Config.Effective":
		return true
	}
	return false
}

// rebuildsWith reports whether stmt is `if cb != nil { cb(conn) }` with conn
// the expression the connection was assigned to.
func rebuildsWith(stmt ast.Stmt, conn ast.Expr) bool {
	is, ok := stmt.(*ast.IfStmt)
	if !ok || is.Init != nil || is.Else != nil || len(is.Body.List) != 1 {
		return false
	}
	cond, ok := is.Cond.(*ast.BinaryExpr)
	if !ok || cond.Op.String() != "!=" || !isIdent(cond.Y, "nil") {
		return false
	}
	es, ok := is.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	return types.ExprString(call.Fun) == types.ExprString(cond.X) &&
		types.ExprString(call.Args[0]) == types.ExprString(conn)
}
