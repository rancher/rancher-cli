package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bindingDefaultReaders are the functions of internal/config/cachebinding.go
// that read the default profile, each as "path function", with the reason. No
// record is bound to the default, so no builder or check of a binding reads it.
var bindingDefaultReaders = map[string]string{}

// defaultReaderNames are the selectors that read the default profile or resolve
// a connection from it. CurrentServer stays: it is also the field of a cache
// record, and a plugin read of it is caught too.
var defaultReaderNames = []string{"DefaultProfile", "DefaultProfileEntry", "CurrentServer", "CurrentServerEntry", "Effective", "EffectiveConnection", "EffectiveFor", "EffectiveConnectionFor"}

// isDefaultSelector reports whether name selects the default profile itself,
// not a resolver form.
func isDefaultSelector(name string) bool {
	return name == "DefaultProfile" || name == "DefaultProfileEntry" || name == "CurrentServer" || name == "CurrentServerEntry"
}

// TestThePluginReadsNoDefaultAndNoRecordIsBoundToIt asserts that no non-test
// file under internal/token (the exec plugin and its completion) reads the
// default profile: no selector DefaultProfile, DefaultProfileEntry,
// CurrentServer or CurrentServerEntry, and no call
// of a resolver form (Effective, EffectiveConnection, EffectiveFor,
// EffectiveConnectionFor); and that in internal/config/cachebinding.go the
// bindings write no current-server value (the field of a binding is never
// assigned or given in a literal) and the default is read only by the functions
// of bindingDefaultReaders. A cache hit then depends on nothing a change of the
// default writes.
func TestThePluginReadsNoDefaultAndNoRecordIsBoundToIt(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	var plugin, bindings []string
	used := map[string]bool{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		inPlugin := strings.HasPrefix(path, "internal/token/")
		isBinding := path == "internal/config/cachebinding.go"
		if !inPlugin && !isBinding {
			continue
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, perr, path)
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := path + " " + selectionFuncName(fd)
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.SelectorExpr:
					if !slices.Contains(defaultReaderNames, v.Sel.Name) {
						return true
					}
					where := fset.Position(v.Pos()).String() + ": ." + v.Sel.Name
					if inPlugin {
						plugin = append(plugin, where)
						return true
					}
					if !isDefaultSelector(v.Sel.Name) {
						return true
					}
					// The field of a cache record, read to judge it, is not the
					// default: it is the value the record was written with.
					if id, ok := v.X.(*ast.Ident); ok && id.Name == "rec" {
						return true
					}
					if _, allowed := bindingDefaultReaders[key]; !allowed {
						bindings = append(bindings, where)
					}
					used[key] = true
				case *ast.AssignStmt:
					if !isBinding {
						return true
					}
					for _, lhs := range v.Lhs {
						if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "current" {
							bindings = append(bindings, fset.Position(sel.Pos()).String()+": assigns .current")
						}
					}
				case *ast.KeyValueExpr:
					if id, ok := v.Key.(*ast.Ident); ok && isBinding && id.Name == "current" {
						bindings = append(bindings, fset.Position(id.Pos()).String()+": gives current:")
					}
				}
				return true
			})
		}
	}
	assert.Empty(t, plugin, "the exec plugin never reads the default profile")
	assert.Empty(t, bindings, "a binding writes no current-server value, and only bindingDefaultReaders read the default")
	for key := range bindingDefaultReaders {
		assert.True(t, used[key], "bindingDefaultReaders row %q matched no read; remove it", key)
	}
}
