package conformance

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// configStatusRemedies are the functions whose remedy commands name
// `rancher config status`, each with the reason: every one is about the
// credential store, a store change or the token records config status
// reports. A remedy that lists the profiles names `rancher auth
// list-profiles`; a new function that names config status fails
// TestRemediesThatListProfilesNameTheProfileList until it has a row.
var configStatusRemedies = map[string]string{
	"internal/config.transitionError":           reasonChange,
	"internal/config.transitionIncomplete":      reasonChange,
	"internal/config.transitionAlreadyRecorded": reasonChange,
	"internal/config.terminalStepError":         reasonChange,
	"internal/config.retainedStepError":         reasonChange,
	"internal/config.unfinishedChangeNote":      reasonChange,
	"internal/config.unreadableChangeNote":      reasonChange,
	"internal/config.UnfinishedChange.Apply":    reasonChange,
	"internal/config.persistUnderLocks":         "a login whose credential store change record cannot be read: config status reports the change record",
	"internal/token.noTokenPermissionTextOf":    "the user id config status -o json records for a profile, shown exactly",
	"internal/token.RetireSuperseded":           "the superseded token records config status lists",
	"internal/token.Deletion.Settle":            "the token records config status lists, which a revocation could not update",
	"internal/token.tokenCmd.resumeCacheWrites": "the paused exec-credential cache writes config status reports",
}

// reasonChange is the reason of every row about a credential store change.
const reasonChange = "the hint of an unfinished credential store change, which config status reports"

// profileListRemedyScopes are the parts of a declaration the scan reads,
// by key: a function by its name, with the type of its receiver for a
// method, and each package-level variable by its name.
func profileListRemedyScopes(pkgPath string, decl ast.Decl) map[string]ast.Node {
	out := map[string]ast.Node{}
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Body != nil {
			out[recordFuncKey(pkgPath, d)] = d.Body
		}
	case *ast.GenDecl:
		if d.Tok != token.VAR {
			break
		}
		prefix := strings.TrimPrefix(strings.TrimPrefix(pkgPath, recordModule), "/") + "."
		for _, spec := range d.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					out[prefix+name.Name] = vs.Values[i]
				}
			}
		}
	}
	return out
}

// TestRemediesThatListProfilesNameTheProfileList asserts every remedy
// command a non-test function or package-level variable builds with the words "config status" is in a
// function of configStatusRemedies, and every row still matches: a remedy
// that lists the profiles names auth list-profiles.
func TestRemediesThatListProfilesNameTheProfileList(t *testing.T) {
	t.Parallel()
	pkgs, err := fieldManagerPackages()
	require.NoError(t, err)
	found := map[string][]string{}
	for _, pkg := range pkgs {
		if !strings.HasPrefix(pkg.PkgPath, recordModule+"/") || strings.HasPrefix(pkg.PkgPath, recordModule+"/test/") {
			continue
		}
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				for key, body := range profileListRemedyScopes(pkg.PkgPath, decl) {
					ast.Inspect(body, func(n ast.Node) bool {
						call, ok := n.(*ast.CallExpr)
						if !ok || len(call.Args) != 1 {
							return true
						}
						sel, ok := call.Fun.(*ast.SelectorExpr)
						if !ok || sel.Sel.Name != "NewCommand" {
							return true
						}
						fn, ok := pkg.TypesInfo.Uses[sel.Sel].(*types.Func)
						if !ok || recordFuncObjKey(fn) != "internal/clierr.NewCommand" {
							return true
						}
						tv := pkg.TypesInfo.Types[call.Args[0]]
						if tv.Value != nil && tv.Value.Kind() == constant.String && constant.StringVal(tv.Value) == "config status" {
							found[key] = append(found[key], pkg.Fset.Position(call.Pos()).String())
						}
						return true
					})
				}
			}
		}
	}
	for fn, where := range found {
		_, ok := configStatusRemedies[fn]
		assert.True(t, ok, "%s names config status in a remedy (%v): a remedy that lists profiles names auth list-profiles; any other use needs a row with a reason", fn, where)
	}
	for _, fn := range slices.Sorted(maps.Keys(configStatusRemedies)) {
		assert.Contains(t, found, fn, "the row %s matched nothing: remove it", fn)
	}
}
