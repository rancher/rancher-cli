package conformance

import (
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

// profileVariableFiles are the files that may name RANCHER_CLI_PROFILE or its
// constant: the one place that reads it, and the schema's documentation of it.
var profileVariableFiles = map[string]string{
	"internal/config/selection.go":                "the one constructor that reads the variable",
	"internal/config/env.go":                      "the constant that names it",
	"internal/runtime/registry.go":                "the documentation literal of the schema manifest",
	"internal/commands/auth/setdefaultprofile.go": "the description of the command names the variable",
	"internal/commands/auth/setserverca.go":       "the description of the command says it ignores the variable",
	"internal/commands/auth/deleteprofile.go":     "the description of the command says it ignores the variable",
	"internal/commands/auth/authcheck.go":         "the description of the command names the variable and says a name argument ignores it",
	"internal/cli/adapter.go":                     "the usage of the flag names the variable",
	"internal/commands/auth/login.go":             "the text of the --default and no-default lines names the variable",
	"internal/clierr/clierr.go":                   "the description of NO_DEFAULT_PROFILE names the variable",
}

// profileVariableClearer is the function that clears the variable for the tests
// of a package. It names the constant as the argument of os.Unsetenv only.
const profileVariableClearer = "internal/commands/cmdtest/env.go UnsetResolutionEnv"

// zeroSelectionCallers are the functions that call the forms of the resolver
// that take no selection, each as "path function", with the reason. Every
// other caller outside internal/config passes the selection of its run.
var zeroSelectionCallers = map[string]string{
	"internal/cli/completion_token.go resolveCompletionConnection": "reads the default after the selection of the line is checked",
	"internal/cli/completion_token.go fileStoreTokenSilentFor":     "reads the default of the entry the line's selection filter keeps",
	"internal/cli/completion_token.go completionCacheProfile":      "the profile of a line that names none is the default",
	"internal/cli/record.go serverInput.currentURL":                "reads the default when the run named no profile",
	"internal/commands/auth/logintarget.go resolveLoginTarget":     "login with no name and no selection reads the default",
	"internal/commands/auth/logout.go logoutTargets":               "logout with no name and no selection reads the default",
	"test/conformance/testdata/serverurl/routes/fixture.go Uses":   "the route scan's fixture names both forms",
}

// selectionBuilders are the functions that call config.NewSelection outside
// internal/config, each as "path function", with the reason. The run
// builds its selection in buildProfileRun; the others read the same flag and
// variable for a line that is not a run.
var selectionBuilders = map[string]string{
	"internal/cli/profileselect.go buildProfileRun":   "builds the selection of a run of a command that is not the exec plugin",
	"internal/cli/profileselect.go profileUsageError": "refuses a typed --profile the command cannot take or that is empty, and an empty profile name argument, before the command takes the lock or opens the credential store",
	"internal/cli/complete.go completionSelection":    "the profile the line being completed names, as the run would",
	"internal/cli/record.go recordedServer":           "the profile of the line, for the server a usage fact records; never for the exec plugin",
}

// argumentSelectionBuilders are the functions that call
// config.NewArgumentSelection outside internal/config, each as "path
// function", with the reason: the selection of a name argument is built in
// one place, for the commands clierr.TakesProfileName reports.
var argumentSelectionBuilders = map[string]string{
	"internal/cli/profileselect.go nameArgumentRun": "builds the selection of a name argument of a run, called only from buildProfileRun",
}

// TestOnlyTheSelectionFileReadsTheProfileVariable asserts that, in every
// non-test Go file, RANCHER_CLI_PROFILE and EnvProfile appear only in the files
// of profileVariableFiles and, to clear the variable, in
// profileVariableClearer; that no file of internal/token calls the selection
// constructor or the selection-taking resolver forms (the exec plugin never
// reads the selection); that config.NewSelection is called outside
// internal/config only from the functions of selectionBuilders, and
// config.NewArgumentSelection only from those of argumentSelectionBuilders;
// that the one
// call of buildProfileRun is inside an if whose condition calls
// profileClassOf (the exec plugin builds no profile run); and that every
// caller of the forms of the resolver that take no selection (Effective,
// EffectiveConnection, DefaultProfileEntry) outside internal/config is in
// zeroSelectionCallers.
func TestOnlyTheSelectionFileReadsTheProfileVariable(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	var variable, plugin, zero, builders, argumentBuilders, unguarded []string
	usedZero, usedBuilders, usedArgumentBuilders := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, perr, path)
		inPlugin := strings.HasPrefix(path, "internal/token/")
		inConfig := strings.HasPrefix(path, "internal/config/")
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(lit.Value, "RANCHER_CLI_PROFILE") {
				if _, ok := profileVariableFiles[path]; !ok {
					variable = append(variable, fset.Position(lit.Pos()).String())
				}
			}
			return true
		})
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				// A package-level value reads the variable when the program
				// starts.
				ast.Inspect(decl, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "EnvProfile" {
						if _, ok := profileVariableFiles[path]; !ok {
							variable = append(variable, fset.Position(sel.Pos()).String())
						}
					}
					return true
				})
				continue
			}
			if fd.Body == nil {
				continue
			}
			key := path + " " + selectionFuncName(fd)
			cleared := map[ast.Expr]bool{}
			var guards []ast.Expr
			var walk func(n ast.Node) bool
			walk = func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.IfStmt:
					if v.Init != nil {
						ast.Inspect(v.Init, walk)
					}
					ast.Inspect(v.Cond, walk)
					guards = append(guards, v.Cond)
					ast.Inspect(v.Body, walk)
					guards = guards[:len(guards)-1]
					if v.Else != nil {
						ast.Inspect(v.Else, walk)
					}
					return false
				case *ast.CallExpr:
					if key == profileVariableClearer && types.ExprString(v.Fun) == "os.Unsetenv" && len(v.Args) == 1 {
						cleared[v.Args[0]] = true
					}
					if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "buildProfileRun" {
						if !slices.ContainsFunc(guards, callsProfileClassOf) {
							unguarded = append(unguarded, fset.Position(v.Pos()).String())
						}
					}
				case *ast.SelectorExpr:
					if v.Sel.Name == "EnvProfile" {
						if _, ok := profileVariableFiles[path]; !ok && !cleared[v] {
							variable = append(variable, fset.Position(v.Pos()).String())
						}
					}
					switch v.Sel.Name {
					case "NewSelection", "NewArgumentSelection", "EffectiveFor", "EffectiveConnectionFor", "SelectionError", "Selection":
						if inPlugin {
							plugin = append(plugin, fset.Position(v.Pos()).String()+": ."+v.Sel.Name)
						}
					}
					switch v.Sel.Name {
					case "NewSelection":
						if !inConfig {
							if _, ok := selectionBuilders[key]; !ok {
								builders = append(builders, fset.Position(v.Pos()).String()+": ."+v.Sel.Name)
							}
							usedBuilders[key] = true
						}
					case "NewArgumentSelection":
						if !inConfig {
							if _, ok := argumentSelectionBuilders[key]; !ok {
								argumentBuilders = append(argumentBuilders, fset.Position(v.Pos()).String()+": ."+v.Sel.Name)
							}
							usedArgumentBuilders[key] = true
						}
					case "Effective", "EffectiveConnection", "DefaultProfileEntry":
						if _, call := parentIsCall(file, v); call && !inConfig {
							if _, ok := zeroSelectionCallers[key]; !ok {
								zero = append(zero, fset.Position(v.Pos()).String()+": ."+v.Sel.Name)
							}
							usedZero[key] = true
						}
					}
				}
				return true
			}
			ast.Inspect(fd.Body, walk)
		}
	}
	assert.Empty(t, variable, "RANCHER_CLI_PROFILE is read only by %v", slices.Sorted(mapKeys(profileVariableFiles)))
	assert.Empty(t, plugin, "the exec plugin never calls the selection")
	assert.Empty(t, builders, "config.NewSelection is called only from the functions of selectionBuilders, each with a reason")
	assert.Empty(t, argumentBuilders, "config.NewArgumentSelection is called only from the functions of argumentSelectionBuilders, each with a reason")
	assert.Empty(t, unguarded, "buildProfileRun is called only under a check of profileClassOf, so the exec plugin builds no profile run")
	assert.Empty(t, zero, "a command resolves with the selection of its run; a caller that passes no selection is in zeroSelectionCallers with a reason")
	for key := range zeroSelectionCallers {
		assert.True(t, usedZero[key], "zeroSelectionCallers row %q matched no call; remove it", key)
	}
	for key := range selectionBuilders {
		assert.True(t, usedBuilders[key], "selectionBuilders row %q matched no call; remove it", key)
	}
	for key := range argumentSelectionBuilders {
		assert.True(t, usedArgumentBuilders[key], "argumentSelectionBuilders row %q matched no call; remove it", key)
	}
}

// selectionFuncName is the name of fd, with the type of its receiver for a method.
func selectionFuncName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	recv := fd.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if id, ok := recv.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

// callsProfileClassOf reports whether cond has a call of profileClassOf.
func callsProfileClassOf(cond ast.Expr) bool {
	found := false
	ast.Inspect(cond, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "profileClassOf" {
				found = true
			}
		}
		return !found
	})
	return found
}

func mapKeys(m map[string]string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// parentIsCall reports whether sel is the function of a call expression in
// file.
func parentIsCall(file *ast.File, sel *ast.SelectorExpr) (*ast.CallExpr, bool) {
	var found *ast.CallExpr
	ast.Inspect(file, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && c.Fun == sel {
			found = c
		}
		return found == nil
	})
	return found, found != nil
}
