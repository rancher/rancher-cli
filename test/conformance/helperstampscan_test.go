package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// helperStoresWithoutAConfig are the functions of internal/config that build
// a credential helper store judged against no config, each as "path
// function", with why the token a get through it returns is never sent or
// stored as a login. A store built only to erase or delete needs no row.
var helperStoresWithoutAConfig = map[string]string{
	"internal/config/credtransitionreplay.go backendAccess.get": "the token is only compared with the digest the credential store change recorded, never sent or stored",
	"internal/config/credstore.go OpenResolvedStore":            "auth login and the exec plugin's login only store through it; a get through it is always refused, since the empty config carries no binding stamp",
}

// isNilLiteral reports whether e is the nil literal.
func isNilLiteral(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "nil"
}

// isNoConfig reports whether e is a config that carries no binding stamp:
// nil, nil converted to *Config, an empty &Config{} or new(Config).
func isNoConfig(e ast.Expr) bool {
	if p, ok := e.(*ast.ParenExpr); ok {
		return isNoConfig(p.X)
	}
	if isNilLiteral(e) {
		return true
	}
	switch v := e.(type) {
	case *ast.UnaryExpr:
		if cl, ok := v.X.(*ast.CompositeLit); ok && v.Op == token.AND && len(cl.Elts) == 0 {
			id, ok := cl.Type.(*ast.Ident)
			return ok && id.Name == "Config"
		}
	case *ast.CallExpr:
		if len(v.Args) != 1 {
			return false
		}
		if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "new" {
			arg, ok := v.Args[0].(*ast.Ident)
			return ok && arg.Name == "Config"
		}
		if p, ok := v.Fun.(*ast.ParenExpr); ok {
			if star, ok := p.X.(*ast.StarExpr); ok {
				id, ok := star.X.(*ast.Ident)
				return ok && id.Name == "Config" && isNilLiteral(v.Args[0])
			}
		}
	}
	return false
}

// returnsNoConfig reports whether e is a function whose every return hands
// back a config isNoConfig reports: a func literal, or the name of a function
// of funcs.
func returnsNoConfig(e ast.Expr, funcs map[string]*ast.FuncDecl) bool {
	var body *ast.BlockStmt
	switch v := e.(type) {
	case *ast.FuncLit:
		body = v.Body
	case *ast.Ident:
		if fd, ok := funcs[v.Name]; ok && fd.Body != nil {
			body = fd.Body
		}
	}
	if body == nil {
		return false
	}
	empty := true
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || len(ret.Results) == 0 {
			return true
		}
		found = true
		if !isNoConfig(ret.Results[0]) {
			empty = false
		}
		return true
	})
	return found && empty
}

// isHelperGet reports whether call runs the credential helper's get: an
// invoke call whose verb is not VerbStore or VerbErase, written as the
// selector or held in a variable.
func isHelperGet(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "invoke" || len(call.Args) == 0 {
		return false
	}
	if arg, ok := call.Args[0].(*ast.SelectorExpr); ok {
		return arg.Sel.Name != "VerbStore" && arg.Sel.Name != "VerbErase"
	}
	return true
}

// returnsTheRefusal reports whether the stamp check call sits in an if
// statement of the form "if err := checkBindingStampAfterGet(...); err != nil
// { ...; return ... }": its refusal is returned whatever else holds.
func returnsTheRefusal(stmt *ast.IfStmt, call *ast.CallExpr) bool {
	assign, ok := stmt.Init.(*ast.AssignStmt)
	if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || assign.Rhs[0] != call {
		return false
	}
	errVar, ok := assign.Lhs[0].(*ast.Ident)
	if !ok {
		return false
	}
	cond, ok := stmt.Cond.(*ast.BinaryExpr)
	if !ok || cond.Op != token.NEQ || !isNilLiteral(cond.Y) {
		return false
	}
	if x, ok := cond.X.(*ast.Ident); !ok || x.Name != errVar.Name {
		return false
	}
	if len(stmt.Body.List) == 0 {
		return false
	}
	_, ok = stmt.Body.List[len(stmt.Body.List)-1].(*ast.ReturnStmt)
	return ok
}

// mentionsAny reports whether n mentions one of the names.
func mentionsAny(n ast.Node, names map[string]bool) bool {
	found := false
	ast.Inspect(n, func(m ast.Node) bool {
		if id, ok := m.(*ast.Ident); ok && names[id.Name] {
			found = true
		}
		return !found
	})
	return found
}

// isCallOf reports whether call calls the package-level function name.
func isCallOf(call *ast.CallExpr, name string) bool {
	id, ok := call.Fun.(*ast.Ident)
	return ok && id.Name == name
}

// TestEveryHelperGetIsJudgedByTheBindingStamp asserts, by a scan of the
// non-test files of internal/config, that a credential helper's token is
// used only when config.yaml did not change during the get:
//   - a get is any invoke call whose verb is not VerbStore or VerbErase,
//     written as the selector or held in a variable;
//   - every function that runs a get reads the binding stamp
//     (checkBindingStampAfterGet) after its last get, and every return that
//     mentions a get's result outside its last (error) result comes after a
//     stamp check that follows the get before it: no return hands back a
//     token before its check;
//   - every stamp check is "if err := checkBindingStampAfterGet(...); err !=
//     nil { ...; return ... }": its refusal is returned whatever the answer
//     held, a short-lived token included;
//   - every execStore is built by newExecStore;
//   - every newExecStore call with no config (nil, (*Config)(nil),
//     &Config{} or new(Config)), and every openStoreResolved call whose
//     config function (a literal or a function of the package) returns no
//     config, either only erases or deletes or is in a function of
//     helperStoresWithoutAConfig, which says why the token is never sent or
//     stored.
//
// A row that matches no call fails.
func TestEveryHelperGetIsJudgedByTheBindingStamp(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	used := map[string]bool{}
	var unlisted, unchecked, literals, earlyReturns, conditional []string
	gets := 0
	var parsed []*ast.File
	var paths []string
	funcs := map[string]*ast.FuncDecl{}
	for _, path := range files {
		if !strings.HasPrefix(path, "internal/config/") || strings.Count(path, "/") != 2 || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, perr, path)
		parsed, paths = append(parsed, file), append(paths, path)
		for _, decl := range file.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil {
				funcs[fd.Name.Name] = fd
			}
		}
	}
	for i, file := range parsed {
		path := paths[i]
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := selectionFuncName(fd)
			key := path + " " + name
			// Calls whose result only erases or deletes a credential.
			removers := map[*ast.CallExpr]bool{}
			var lastGet, lastCheck token.Pos
			var getPos, checkPos []token.Pos
			// results are the names a get's result is assigned to.
			results := map[string]bool{}
			var returns []*ast.ReturnStmt
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.AssignStmt:
					for _, rhs := range v.Rhs {
						if call, ok := rhs.(*ast.CallExpr); ok && isHelperGet(call) {
							for _, lhs := range v.Lhs {
								if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" && id.Name != "err" {
									results[id.Name] = true
								}
							}
						}
					}
				case *ast.ReturnStmt:
					returns = append(returns, v)
				case *ast.IfStmt:
					if assign, ok := v.Init.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 {
						if call, ok := assign.Rhs[0].(*ast.CallExpr); ok && isCallOf(call, "checkBindingStampAfterGet") && !returnsTheRefusal(v, call) {
							conditional = append(conditional, fset.Position(call.Pos()).String()+" in "+name)
						}
					}
				case *ast.CompositeLit:
					if id, ok := v.Type.(*ast.Ident); ok && id.Name == "execStore" && name != "newExecStore" {
						literals = append(literals, fset.Position(v.Pos()).String()+" in "+name)
					}
				case *ast.CallExpr:
					if sel, ok := v.Fun.(*ast.SelectorExpr); ok {
						if inner, ok := sel.X.(*ast.CallExpr); ok && (sel.Sel.Name == "eraseCredential" || sel.Sel.Name == "DeleteToken") {
							removers[inner] = true
						}
					}
					if isHelperGet(v) {
						lastGet = max(lastGet, v.Pos())
						getPos = append(getPos, v.Pos())
						gets++
					}
					if isCallOf(v, "checkBindingStampAfterGet") {
						lastCheck = max(lastCheck, v.Pos())
						checkPos = append(checkPos, v.Pos())
					}
					var noConfig bool
					switch {
					case isCallOf(v, "newExecStore") && len(v.Args) == 3:
						noConfig = isNoConfig(v.Args[2]) && !removers[v]
					case isCallOf(v, "openStoreResolved") && len(v.Args) == 3:
						noConfig = returnsNoConfig(v.Args[2], funcs)
					}
					if !noConfig {
						return true
					}
					if _, listed := helperStoresWithoutAConfig[key]; listed {
						used[key] = true
						return true
					}
					unlisted = append(unlisted, fset.Position(v.Pos()).String()+" in "+name)
				}
				return true
			})
			if lastGet.IsValid() && lastCheck < lastGet {
				unchecked = append(unchecked, path+" "+name)
			}
			for _, ret := range returns {
				// The last result is the error, which may describe the answer;
				// a token is handed back in the others.
				handsBack := false
				for _, r := range ret.Results[:max(len(ret.Results)-1, 0)] {
					handsBack = handsBack || mentionsAny(r, results)
				}
				if !handsBack {
					continue
				}
				var before token.Pos
				for _, g := range getPos {
					if g < ret.Pos() {
						before = max(before, g)
					}
				}
				checked := false
				for _, c := range checkPos {
					checked = checked || (c > before && c < ret.Pos())
				}
				if !checked {
					earlyReturns = append(earlyReturns, fset.Position(ret.Pos()).String()+" in "+name)
				}
			}
		}
	}
	require.Positive(t, gets, "the scan found no credential helper get")
	assert.Empty(t, unchecked, "a function runs the credential helper's get and reads no binding stamp after it (checkBindingStampAfterGet)")
	assert.Empty(t, earlyReturns, "a return hands back a credential helper's answer before the binding stamp check that follows its get")
	assert.Empty(t, conditional, "a binding stamp check whose refusal is not returned whatever the answer held: write it as if err := checkBindingStampAfterGet(...); err != nil { return ..., err }")
	assert.Empty(t, literals, "an execStore built outside newExecStore")
	assert.Empty(t, unlisted, "a credential helper store judged against no config, outside helperStoresWithoutAConfig: pass the config the caller resolves from")
	for key := range helperStoresWithoutAConfig {
		assert.True(t, used[key], "helperStoresWithoutAConfig row %q matched no call; remove it", key)
	}
}
