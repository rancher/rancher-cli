package conformance

import (
	"fmt"
	"go/ast"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// Config.Write writes the top-level keys of the file its config was read from
// that this build has no field for, and no others: a Config built in memory
// and written over an existing config.yaml drops them. The scan below lists,
// in the production files of the module on every system the release builds:
//   - every call of Config.Write, config.WriteStep and config.writeStep, and
//     of every function that passes a *Config parameter on to one of them,
//     with where the config it writes comes from in the function that calls it:
//     a config from config.Load, config.LoadAndStore, config.LoadAndStoreWith,
//     config.LoadForPlugin or Reading.Load needs no row, a parameter of the
//     function that holds the call makes that function one whose callers are
//     checked the same way, and any other origin needs a reviewed row with its
//     reason and the number of such calls;
//   - every use of one of those functions that is not a call (a method value
//     or a function value), each of which needs a row;
//   - every place that builds a config in memory: a composite literal, new, a
//     var declaration of type Config and a struct field of type Config.
//
// The scan reads the code, not a table of the callers: a new command that
// writes a config it did not load fails it. A call through an interface is
// not followed, so a config that is made as an element of a slice, an array
// or a map, or as a named result of type Config, and is written only through
// an interface, is not seen: none of the places above made it.

const (
	originLoaded    = "loaded"
	originParameter = "parameter"
	originFresh     = "built in memory"
	originOther     = "another expression"

	builtInMemory   = "built in memory"
	declaredAsValue = "declared as a Config value"
)

// configWriteCallRow is the reviewed uses of one kind in one function, with
// the number of them and why each is safe: the kind is the callee and where its
// config comes from, a use that is not a call, or a place that builds a
// config.
type configWriteCallRow struct {
	file, function, kind string
	uses                 int
	reason               string
}

func (r configWriteCallRow) key() string { return r.file + ":" + r.function + ":" + r.kind }

const (
	// testDirectoryConfig is the reason of the rows for test support that
	// writes the config.yaml of a directory it creates for a test, where no
	// file exists to drop keys from.
	testDirectoryConfig = "test support: writes the config.yaml of a new test directory, where no earlier file exists"

	// testPassedDirectoryConfig is the reason of the rows for test support
	// that writes the config.yaml of a directory its test passes.
	testPassedDirectoryConfig = "test support: writes the config.yaml of the directory its test passes, a new test directory at every caller"
)

var configWriteCallRows = []configWriteCallRow{
	{"internal/commands/cmdtest/config.go", "FilePolicyDir", "Config.Write of a config that is built in memory", 1, testDirectoryConfig},
	{"internal/commands/cmdtest/config.go", "FilePolicyDir", "built in memory", 1, testDirectoryConfig},
	{"internal/commands/cmdtest/fakehelper.go", "SeedExecLogout", "Config.Write of a config that is built in memory", 1, testDirectoryConfig},
	{"internal/commands/cmdtest/fakehelper.go", "SeedExecLogout", "built in memory", 1, testDirectoryConfig},
	{"internal/commands/cmdtest/lock.go", "SeedTwoServerConfig", "Config.Write of a config that is built in memory", 1, testDirectoryConfig},
	{"internal/commands/cmdtest/lock.go", "SeedTwoServerConfig", "built in memory", 1, testDirectoryConfig},
	{"internal/commands/cmdtest/prelude.go", "PreludeDir", "Config.Write of a config that is built in memory", 1, testDirectoryConfig},
	{"internal/commands/cmdtest/prelude.go", "PreludeDir", "built in memory", 1, testDirectoryConfig},
	{"internal/commands/cmdtest/store.go", "SeedUnpinned", "Config.Write of a config that is built in memory", 1, testPassedDirectoryConfig},
	{"internal/commands/cmdtest/store.go", "SeedUnpinned", "built in memory", 1, testPassedDirectoryConfig},
	{"internal/commands/configcmd/config_edit.go", "checkEditRestrictions", "built in memory", 1, "the empty config that stands for a file that does not exist, in a comparison; never written"},
	{"internal/config/config.go", "ParseConfig", "built in memory", 1, "a value the body decode fills to check a file that does not parse; never written"},
	{"internal/config/config.go", "newConfig", "built in memory", 1, "the empty config of a file that does not exist or does not load; the loader that returns it sets its path"},
	{"internal/config/credstore.go", "OpenResolvedStore", "built in memory", 1, "an empty config the store open reads entries from; never written"},
	{"internal/token/token.go", "shownCacheKey", "built in memory", 1, "an empty config that masks a server and a key for display; never written"},
	{"internal/token/recheck.go", "refusedTokenError", "built in memory", 1, "an empty config that masks a server and a key for display; never written"},
}

// configLoaderCall reports whether obj is a function that reads a config from
// config.yaml. LoadForPlugin returns an empty config, with no path, for a
// config.yaml of another version, which a write would put over that file: a
// function that writes such a config must first check that it holds
// something to write. TryResumeCacheWrites writes only when the config holds a
// pause, which the empty config never does.
func configLoaderCall(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != configPackage {
		return false
	}
	recv := fn.Signature().Recv()
	if recv == nil {
		return slices.Contains([]string{"Load", "LoadAndStore", "LoadAndStoreWith", "LoadForPlugin"}, fn.Name())
	}
	return fn.Name() == "Load" && isConfigType(recv.Type(), "Reading")
}

// isConfigType reports whether t, or the type it points to, is the type of
// internal/config with the given name.
func isConfigType(t types.Type, name string) bool {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == configPackage && named.Obj().Name() == name
}

// isConfigValueType reports whether t is the Config type itself, not a pointer
// to it.
func isConfigValueType(t types.Type) bool {
	if t == nil {
		return false
	}
	if _, ok := types.Unalias(t).(*types.Pointer); ok {
		return false
	}
	return isConfigType(t, "Config")
}

// configWriterParams are the parameters of fn that hold a config it writes,
// by index, with -1 for the receiver: the receiver of Config.Write, the
// *Config parameter of config.WriteStep and config.writeStep, and the
// parameters a scan found that a function passes on to one of its callees
// that writes (derived).
func configWriterParams(fn *types.Func, derived map[string][]int) []int {
	fn = fn.Origin()
	if fn.Pkg() != nil && fn.Pkg().Path() == configPackage {
		sig := fn.Signature()
		switch {
		case sig.Recv() != nil && fn.Name() == "Write" && isConfigType(sig.Recv().Type(), "Config"):
			return []int{-1}
		case sig.Recv() == nil && (fn.Name() == "WriteStep" || fn.Name() == "writeStep"):
			for i := range sig.Params().Len() {
				if isConfigType(sig.Params().At(i).Type(), "Config") {
					return []int{i}
				}
			}
		}
	}
	return derived[fn.FullName()]
}

// configWriterLabel is the name a row gives a function that writes a config.
func configWriterLabel(fn *types.Func) string {
	if recv := fn.Signature().Recv(); recv != nil {
		t := recv.Type()
		if p, ok := types.Unalias(t).(*types.Pointer); ok {
			t = p.Elem()
		}
		if named, ok := types.Unalias(t).(*types.Named); ok {
			return named.Obj().Name() + "." + fn.Name()
		}
	}
	return fn.Pkg().Name() + "." + fn.Name()
}

// isConfigLiteral reports whether n builds a Config in memory: a composite
// literal of it, or new(Config).
func isConfigLiteral(pkg *packages.Package, n ast.Node) bool {
	switch n := n.(type) {
	case *ast.CompositeLit:
		return isConfigType(pkg.TypesInfo.TypeOf(n), "Config")
	case *ast.CallExpr:
		id, ok := ast.Unparen(n.Fun).(*ast.Ident)
		if !ok || id.Name != "new" {
			return false
		}
		_, builtin := pkg.TypesInfo.Uses[id].(*types.Builtin)
		return builtin && isConfigType(pkg.TypesInfo.TypeOf(n), "Config")
	}
	return false
}

// stripAddress is e without parentheses, a leading & and a leading *.
func stripAddress(e ast.Expr) ast.Expr {
	e = ast.Unparen(e)
	switch u := e.(type) {
	case *ast.UnaryExpr:
		e = ast.Unparen(u.X)
	case *ast.StarExpr:
		e = ast.Unparen(u.X)
	}
	return e
}

// valueOrigin is where the config a value expression gives comes from.
func valueOrigin(pkg *packages.Package, e ast.Expr) string {
	e = stripAddress(e)
	if isConfigLiteral(pkg, e) {
		return originFresh
	}
	if call, ok := e.(*ast.CallExpr); ok {
		if id := calleeIdent(call); id != nil && configLoaderCall(pkg.TypesInfo.Uses[id]) {
			return originLoaded
		}
	}
	return originOther
}

// configOrigin is where the config the expression e gives comes from, in the
// declaration root that holds the call: loaded when every assignment of the
// variable is a loader call, parameter (with its index, -1 for the receiver)
// when it is a parameter or the receiver of root itself that nothing assigns,
// built in memory when any assignment builds a config or a Config value is
// declared with no value, and another expression otherwise: a field, a call
// result, a mix, and a parameter of a function literal.
func configOrigin(pkg *packages.Package, root ast.Node, e ast.Expr) (string, int) {
	id, ok := stripAddress(e).(*ast.Ident)
	if !ok {
		return originOther, 0
	}
	obj := pkg.TypesInfo.Uses[id]
	if obj == nil {
		return originOther, 0
	}
	isDefined := func(names []*ast.Ident) int {
		for i, name := range names {
			if pkg.TypesInfo.Defs[name] == obj {
				return i
			}
		}
		return -1
	}
	index, inLiteral := 0, false
	isParameter := false
	if fd, ok := root.(*ast.FuncDecl); ok {
		if fd.Recv != nil {
			for _, f := range fd.Recv.List {
				if isDefined(f.Names) >= 0 {
					isParameter, index = true, -1
				}
			}
		}
		position := 0
		for _, f := range fd.Type.Params.List {
			if i := isDefined(f.Names); i >= 0 {
				isParameter, index = true, position+i
			}
			position += max(len(f.Names), 1)
		}
	}
	origins := map[string]bool{}
	addOrigins := func(names []*ast.Ident, values []ast.Expr) {
		for i, name := range names {
			if pkg.TypesInfo.ObjectOf(name) != obj {
				continue
			}
			switch {
			case len(values) == len(names):
				origins[valueOrigin(pkg, values[i])] = true
			case len(values) == 1 && i == 0:
				origins[valueOrigin(pkg, values[0])] = true
			case len(values) == 0:
				if isConfigValueType(obj.Type()) {
					origins[originFresh] = true
				}
			default:
				origins[originOther] = true
			}
		}
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			for _, f := range n.Type.Params.List {
				inLiteral = inLiteral || isDefined(f.Names) >= 0
			}
		case *ast.AssignStmt:
			var names []*ast.Ident
			for _, lhs := range n.Lhs {
				lid, ok := lhs.(*ast.Ident)
				if !ok {
					lid = &ast.Ident{Name: "_"}
				}
				names = append(names, lid)
			}
			addOrigins(names, n.Rhs)
		case *ast.ValueSpec:
			addOrigins(n.Names, n.Values)
		case *ast.RangeStmt:
			for _, x := range []ast.Expr{n.Key, n.Value} {
				if rid, ok := x.(*ast.Ident); ok && pkg.TypesInfo.ObjectOf(rid) == obj {
					origins[originOther] = true
				}
			}
		}
		return true
	})
	switch {
	case inLiteral:
		return originOther, 0
	case isParameter && len(origins) == 0:
		return originParameter, index
	case isParameter:
		return originOther, 0
	case origins[originFresh]:
		return originFresh, 0
	case len(origins) == 1 && origins[originLoaded]:
		return originLoaded, 0
	}
	return originOther, 0
}

// configWriteCallUse is one use that needs a row: a call that writes a config
// that is not loaded, a use of a writer that is not a call, or a place that
// builds a config in memory.
type configWriteCallUse struct {
	file, function, kind string
	line, column         int
}

func (u configWriteCallUse) key() string { return u.file + ":" + u.function + ":" + u.kind }

// scannedDecl is one top-level declaration of a production file of the
// module, with the package that holds it and, for a function, its full name.
type scannedDecl struct {
	pkg                      *packages.Package
	file, function, fullName string
	decl                     ast.Decl
}

// scanDecls lists the declarations of the production files of the module's
// packages in one load.
func scanDecls(t *testing.T, pkgs []*packages.Package) []scannedDecl {
	t.Helper()
	var out []scannedDecl
	for _, pkg := range pkgs {
		if !strings.HasPrefix(pkg.PkgPath, modulePrefix) {
			continue
		}
		for _, f := range pkg.Syntax {
			rel, rerr := filepath.Rel(moduleRootForScan(t), pkg.Fset.Position(f.Pos()).Filename)
			require.NoError(t, rerr)
			rel = filepath.ToSlash(rel)
			if strings.HasSuffix(rel, "_test.go") || inTestdata(rel) {
				continue
			}
			for _, decl := range f.Decls {
				d := scannedDecl{pkg: pkg, file: rel, decl: decl}
				if fd, ok := decl.(*ast.FuncDecl); ok {
					d.function = funcName(fd)
					if fn, ok := pkg.TypesInfo.Defs[fd.Name].(*types.Func); ok {
						d.fullName = fn.Origin().FullName()
					}
				}
				out = append(out, d)
			}
		}
	}
	return out
}

// writerCalls calls visit for each call in d of a function that writes a
// config (configWriterParams), with the function, the expression of each
// config it writes, and for each use of such a function that is not a call,
// visitValue.
func writerCalls(d scannedDecl, derived map[string][]int, visit func(call *ast.CallExpr, fn *types.Func, config ast.Expr), visitValue func(id *ast.Ident, fn *types.Func)) {
	called := map[*ast.Ident]bool{}
	ast.Inspect(d.decl, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id := calleeIdent(call)
		if id == nil {
			return true
		}
		fn, ok := d.pkg.TypesInfo.Uses[id].(*types.Func)
		if !ok {
			return true
		}
		called[id] = true
		for _, i := range configWriterParams(fn, derived) {
			switch {
			case i < 0:
				if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
					visit(call, fn, sel.X)
				}
			case i < len(call.Args):
				visit(call, fn, call.Args[i])
			}
		}
		return true
	})
	ast.Inspect(d.decl, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && !called[id] {
			if fn, ok := d.pkg.TypesInfo.Uses[id].(*types.Func); ok && len(configWriterParams(fn, derived)) > 0 {
				visitValue(id, fn)
			}
		}
		return true
	})
}

// configWriteCallUses lists, in the production files of the module on every
// system the release builds, what the scan at the top of the file lists, each
// once. A function with a parameter that it passes on to a function that
// writes is found by repeating the scan until no function is added.
func configWriteCallUses(t *testing.T, loads [][]*packages.Package) []configWriteCallUse {
	t.Helper()
	seen := map[string]bool{}
	var out []configWriteCallUse
	for _, pkgs := range loads {
		decls := scanDecls(t, pkgs)
		derived := map[string][]int{}
		for changed := true; changed; {
			changed = false
			for _, d := range decls {
				if d.fullName == "" {
					continue
				}
				writerCalls(d, derived, func(_ *ast.CallExpr, _ *types.Func, config ast.Expr) {
					if origin, index := configOrigin(d.pkg, d.decl, config); origin == originParameter && !slices.Contains(derived[d.fullName], index) {
						derived[d.fullName] = append(derived[d.fullName], index)
						changed = true
					}
				}, func(*ast.Ident, *types.Func) {})
			}
		}
		for _, d := range decls {
			add := func(pos ast.Node, kind string) {
				p := d.pkg.Fset.Position(pos.Pos())
				u := configWriteCallUse{file: d.file, function: d.function, kind: kind, line: p.Line, column: p.Column}
				if k := fmt.Sprintf("%s:%d:%d", u.key(), u.line, u.column); !seen[k] {
					seen[k] = true
					out = append(out, u)
				}
			}
			writerCalls(d, derived, func(call *ast.CallExpr, fn *types.Func, config ast.Expr) {
				origin, _ := configOrigin(d.pkg, d.decl, config)
				if origin != originLoaded && (origin != originParameter || d.fullName == "") {
					add(call, configWriterLabel(fn)+" of a config that is "+origin)
				}
			}, func(id *ast.Ident, fn *types.Func) {
				add(id, configWriterLabel(fn)+" used as a value")
			})
			ast.Inspect(d.decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.ValueSpec:
					for _, name := range n.Names {
						if obj := d.pkg.TypesInfo.Defs[name]; obj != nil && isConfigValueType(obj.Type()) {
							add(name, declaredAsValue)
						}
					}
				case *ast.StructType:
					for _, f := range n.Fields.List {
						if isConfigValueType(d.pkg.TypesInfo.TypeOf(f.Type)) {
							add(f.Type, declaredAsValue)
						}
					}
				default:
					if isConfigLiteral(d.pkg, n) {
						add(n, builtInMemory)
					}
				}
				return true
			})
		}
	}
	return out
}

// checkConfigWriteCalls returns a problem for each use no row lists, for each
// key whose number of uses differs from its rows', and for each row with no
// use.
func checkConfigWriteCalls(uses []configWriteCallUse, rows []configWriteCallRow) []string {
	allowed := map[string]int{}
	for _, r := range rows {
		allowed[r.key()] += r.uses
	}
	lines := map[string][]int{}
	for _, u := range uses {
		lines[u.key()] = append(lines[u.key()], u.line)
	}
	return compareUseCounts(lines, allowed)
}

// TestEveryConfigWriteIsOfAConfigThatWasLoadedOrHasARow asserts that every
// call in the module of Config.Write, or of a function that passes a config on
// to it, writes a config that the calling function got from a loader of
// config.yaml or received as a parameter, and that every other call, every use
// of such a function that is not a call, and every place that builds a config
// in memory is in a reviewed row that says why it is safe. A command that
// builds a Config and writes it over an existing config.yaml would drop the
// keys its config does not hold.
func TestEveryConfigWriteIsOfAConfigThatWasLoadedOrHasARow(t *testing.T) {
	t.Parallel()
	uses := configWriteCallUses(t, scanLoads(t))
	assert.Empty(t, checkConfigWriteCalls(uses, configWriteCallRows))
	for _, r := range configWriteCallRows {
		assert.NotEmpty(t, r.reason, "%s has a reason", r.key())
		assert.Positive(t, r.uses, "%s has the number of its uses", r.key())
	}
}
