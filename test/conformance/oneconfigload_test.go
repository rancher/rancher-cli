package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// configLoadCallers are the functions of internal/cli, auth status and
// kubeconfig that load config.yaml (configLoads: a Reading's Load, config.Load,
// config.LoadAndStore, config.LoadAndStoreWith or config.LoadForPlugin),
// each as "path function", with the reason. Every other
// function there resolves from the config the run loaded once: the client
// factory, auth status and kubeconfig among them.
var configLoadCallers = map[string]string{
	"internal/cli/adapter.go resolveReadOnly":                     "the root hook: the one load of a run, which the profile object, the store and the connection are built from",
	"internal/cli/adapter.go resolveDeps":                         "loads only when the root hook loaded nothing for the directory, which happens only for a caller that does not run through the root",
	"internal/cli/upload.go recordingStillOn":                     "the telemetry sender, a process of its own that reads only the recording setting",
	"internal/commands/auth/authcheck.go authCheckCmd.Execute":    "the fallback of a command built without the run's config (NewCheck); a run through the root passes its config",
	"internal/engine/kubeconfig/command.go kubeconfigCmd.Execute": "the fallback of a command built without the run's config (NewCommandFor); a run through the root passes its config",
}

// configLoads are the functions of internal/config that load config.yaml,
// as calleeOf names them.
var configLoads = map[string]bool{
	configPackage + ".Load":             true,
	configPackage + ".LoadAndStore":     true,
	configPackage + ".LoadAndStoreWith": true,
	configPackage + ".LoadForPlugin":    true,
	configPackage + ".Reading.Load":     true,
}

// isConfigLoad reports whether call loads config.yaml: a call, however the
// package is imported or the value named, of one of configLoads.
func isConfigLoad(info *types.Info, call *ast.CallExpr) bool {
	return configLoads[calleeOf(info, call)]
}

// configLoadScope reports whether the file at the module-relative path is one
// of the files whose loads configLoadCallers lists.
func configLoadScope(path string) bool {
	return strings.HasPrefix(path, "internal/cli/") && strings.Count(path, "/") == 2 ||
		path == "internal/commands/auth/authcheck.go" || path == "internal/engine/kubeconfig/command.go"
}

// configLoadsIn is every load of config.yaml in the functions of the
// non-test files of pkg that inScope accepts: the "path function" key of the
// function and the position of the load.
func configLoadsIn(pkg *packages.Package, wd string, inScope func(path string) bool) [][2]string {
	var out [][2]string
	for _, f := range pkg.Syntax {
		name := pkg.Fset.Position(f.Pos()).Filename
		rel, err := filepath.Rel(wd, name)
		if err != nil {
			rel = name
		}
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(name, "_test.go") || !inScope(rel) {
			continue
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := rel + " " + selectionFuncName(fd)
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && isConfigLoad(pkg.TypesInfo, call) {
					out = append(out, [2]string{key, pkg.Fset.Position(call.Pos()).String()})
				}
				return true
			})
		}
	}
	return out
}

// configLoadFixtures is the directory of the type-checked fixture packages of
// the scan of the loads.
const configLoadFixtures = "test/conformance/testdata/configloads"

// TestTheLoadScanSeesEverySpellingOfALoad asserts, on a type-checked fixture
// package, that the scan of the loads of config.yaml reports a load however
// the package is imported (plainly, under another name or with a dot), a
// Reading's Load on a variable or a constant, and a load inside a closure, and
// that it leaves alone a Load method of another type and a field named Load of
// a variable named config.
func TestTheLoadScanSeesEverySpellingOfALoad(t *testing.T) {
	t.Parallel()
	pkgs, err := loadPackages("./"+configLoadFixtures+"/spellings", "")
	require.NoError(t, err)
	require.Len(t, pkgs, 1)
	wd, err := os.Getwd()
	require.NoError(t, err)
	var got []string
	for _, load := range configLoadsIn(pkgs[0], wd, func(string) bool { return true }) {
		got = append(got, strings.TrimPrefix(load[0], configLoadFixtures+"/spellings/"))
	}
	slices.Sort(got)
	assert.Equal(t, []string{
		"alias.go viaAlias",
		"dot.go viaDotImport",
		"plain.go viaClosure",
		"plain.go viaConstantReading",
		"plain.go viaLoad",
		"plain.go viaLoadAndStore",
		"plain.go viaLoadAndStoreWith",
		"plain.go viaLoadForPlugin",
		"plain.go viaReading",
	}, got)
}

// TestARunLoadsConfigOnce asserts, by a type-checked scan of the non-test
// files of internal/cli and of the files of auth status and kubeconfig, that
// config.yaml is loaded only in the functions of configLoadCallers, and, by a
// scan of internal/config/resultprofile.go, that the profile object's builder
// reads nothing: it imports no package but os, calls no os function but
// Getenv, and calls nothing named Get, Read or Load.
func TestARunLoadsConfigOnce(t *testing.T) {
	t.Parallel()
	pkgs, err := fieldManagerPackages()
	require.NoError(t, err)
	wd, err := os.Getwd()
	require.NoError(t, err)
	used := map[string]bool{}
	var stray []string
	for _, pkg := range pkgs {
		for _, load := range configLoadsIn(pkg, wd, configLoadScope) {
			if _, listed := configLoadCallers[load[0]]; listed {
				used[load[0]] = true
				continue
			}
			stray = append(stray, load[1]+" in "+load[0])
		}
	}
	assert.Empty(t, stray, "a load of config.yaml outside configLoadCallers: resolve from the config the run loaded")
	for key := range configLoadCallers {
		assert.True(t, used[key], "configLoadCallers row %q matched no load; remove it", key)
	}

	const builder = "internal/config/resultprofile.go"
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, builder, nil, 0)
	require.NoError(t, err)
	for _, imp := range file.Imports {
		assert.Equal(t, `"os"`, imp.Path.Value, "the profile object's builder imports only os")
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch f := call.Fun.(type) {
		case *ast.Ident:
			name = f.Name
		case *ast.SelectorExpr:
			name = f.Sel.Name
			if isIdent(f.X, "os") {
				assert.Equal(t, "Getenv", name, "the profile object's builder reads only the environment: %s", fset.Position(call.Pos()))
				return true
			}
		}
		for _, prefix := range []string{"Get", "Read", "Load"} {
			assert.False(t, strings.HasPrefix(name, prefix), "the profile object's builder calls %s at %s: it reads nothing", name, fset.Position(call.Pos()))
		}
		return true
	})
}
