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

// kube.ReportedByCommand drops a warning the server sent from the output of
// the run, because the calling command shows the same fact in its own
// warning. A call hides server text from the operator; each caller is
// listed with the exact server text it drops and why its own warning
// replaces it. The scan reports each production call of the function.

// reportedByCommandAllowed maps "<file>:<function>" to the calls of
// kube.ReportedByCommand that function makes and why dropping the server's
// text loses nothing.
var reportedByCommandAllowed = map[string]requestAllowance{
	"internal/engine/provisioning/createmachineconfig.go:Plan": {1, "create machine-config: its own warning lists each field the server removed and says what to check, and the server's text 'unknown field \"<name>\"' for the same field adds nothing; the call runs for each such field only"},
}

// reportedByCommandMatches returns one match per call of
// kube.ReportedByCommand in pkg's production files.
func reportedByCommandMatches(pkg *packages.Package, wd string) []requestMatch {
	var out []requestMatch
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
		for _, decl := range f.Decls {
			fn := "(package level)"
			if fd, ok := decl.(*ast.FuncDecl); ok {
				fn = fd.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				obj, ok := pkg.TypesInfo.Uses[id].(*types.Func)
				if ok && obj.Pkg() != nil && obj.Pkg().Path() == kubePackage && obj.Name() == "ReportedByCommand" {
					out = append(out, requestMatch{rel + ":" + fn, fmt.Sprintf("%s:%d: kube.ReportedByCommand", rel, pkg.Fset.Position(id.Pos()).Line)})
				}
				return true
			})
		}
	}
	return out
}

// TestEveryReportedByCommandCallerIsListed asserts each production call of
// kube.ReportedByCommand is in reportedByCommandAllowed with its count and
// its reason: a command that hides a server warning has a row that says
// why. A new caller, a changed count and a row that matches no call fail.
func TestEveryReportedByCommandCallerIsListed(t *testing.T) {
	t.Parallel()
	pkgs, err := fieldManagerPackages()
	require.NoError(t, err)
	wd, err := os.Getwd()
	require.NoError(t, err)
	var matches []requestMatch
	for _, pkg := range pkgs {
		matches = append(matches, reportedByCommandMatches(pkg, wd)...)
	}
	for _, problem := range checkRequestMatches(matches, reportedByCommandAllowed) {
		t.Error(problem)
	}
	for key, a := range reportedByCommandAllowed {
		assert.NotEmpty(t, a.why, key)
	}
}

// TestReportedByCommandAllowlistRules asserts a caller outside the list is
// reported, a changed count fails and a row that matches no call is reported.
func TestReportedByCommandAllowlistRules(t *testing.T) {
	t.Parallel()
	row := "internal/engine/provisioning/createmachineconfig.go:Plan"
	one := requestMatch{row, "internal/engine/provisioning/createmachineconfig.go:250: kube.ReportedByCommand"}
	allowed := map[string]requestAllowance{row: reportedByCommandAllowed[row]}
	assert.Empty(t, checkRequestMatches([]requestMatch{one}, allowed))
	elsewhere := requestMatch{"internal/cli/engine.go:Root", "internal/cli/engine.go:9: kube.ReportedByCommand"}
	assert.Len(t, checkRequestMatches([]requestMatch{one, elsewhere}, allowed), 1, "a caller with no row")
	assert.Len(t, checkRequestMatches([]requestMatch{one, {row, "internal/engine/provisioning/createmachineconfig.go:255: kube.ReportedByCommand"}}, allowed), 1, "a second call in a listed function")
	assert.Len(t, checkRequestMatches(nil, allowed), 1, "a row that matches no call")
}
