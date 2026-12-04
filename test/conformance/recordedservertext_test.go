package conformance

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

const (
	recordModule = "github.com/rancher/rancher-cli"
	recordConfig = recordModule + "/internal/config"
	boundMethod  = "WithRecordableServerText"
)

// loginRecordWriters are the functions that call config.PersistLoginCredential
// or build a config.PersistLoginInput, each with the reason it may. A new
// caller fails TestEveryLoginRecordWriterIsListed until it has a row and, when
// it records a login name, a row in the login name tests of auth login.
var loginRecordWriters = map[string]string{
	"internal/commands/auth.loginCmd.authenticateAndStore": "auth login: records the login name of a sign-in or of the owner check of a pasted token",
	"internal/commands/auth.loginCmd.recordFromHelper":     "auth login --from-helper: records the login name of the owner check, never clears one",
	"internal/token.tokenCmd.pluginLogin":                  "the plugin login records no login name",
	"internal/config.CollisionFreeName":                    "builds the input of the name resolution only; names no server text",
}

// serverTextWriters are the functions that may write the server text a
// profile or a plugin login records - the User of a Server (and the ID or
// Name of a User), the AuthConfig of a Server, and the TokenUserID,
// TokenAuthConfig or TokenLoginName of a PersistLoginInput - each with the
// reason. The rows of auth login write values that passed
// config.RecordableServerText; the plugin's rows, and newEntry for the
// plugin login's input, write values that are not bounded. The write-back of a snapshot after a failed
// login (loginRollback.undo, through keepsTheChangesID) writes the whole
// entry it read from the same file and names none of these fields: a change
// that sets one there fails this test.
var serverTextWriters = map[string]string{
	"internal/commands/auth.loginCmd.authenticateAndStore":       "builds the input, then applies " + boundMethod,
	"internal/commands/auth.loginCmd.recordFromHelper":           "builds the input, then applies " + boundMethod,
	"internal/config.newEntry":                                   "copies the input: auth login's, which " + boundMethod + " checked, and the plugin login's, which is not bounded",
	"internal/config.recordHelperLogin":                          "the --from-helper write: copies the input, which " + boundMethod + " checked",
	"internal/config.PersistLoginInput.WithRecordableServerText": "the bound itself: drops a login name that fails it",
	"internal/token.tokenCmd.pluginLogin":                        "the plugin login's record, which the plugin's own sign-in answers; not bounded",
	"internal/config.CacheBinding.RecordAuthConfig":              "the auth config the plugin's sign-in adds to a profile that records none; not bounded",
}

// boundedWriters are the rows of serverTextWriters that build a
// PersistLoginInput holding server text and must apply the bound to it.
var boundedWriters = []string{
	"internal/commands/auth.loginCmd.authenticateAndStore",
	"internal/commands/auth.loginCmd.recordFromHelper",
}

// pluginCallers lists, for each function that writes the plugin's unbounded
// server text or leads to it, the only functions that may call it.
var pluginCallers = map[string][]string{
	"internal/config.CacheBinding.RecordAuthConfig": {"internal/token.tokenCmd.storedCredToken"},
	"internal/token.tokenCmd.storedCredToken":       {"internal/token.tokenCmd.pluginLogin", "internal/token.tokenCmd.runWithParams"},
	"internal/token.tokenCmd.pluginLogin":           {"internal/token.tokenCmd.runWithParams"},
	"internal/token.tokenCmd.runWithParams":         {"internal/token.tokenCmd.run", "internal/token.legacyTokenCmd.execute"},
}

// recordFuncKey names a declared function as <package path below the module>.<receiver>.<name>.
func recordFuncKey(pkgPath string, fd *ast.FuncDecl) string {
	key := strings.TrimPrefix(strings.TrimPrefix(pkgPath, recordModule), "/") + "."
	if fd.Recv != nil && len(fd.Recv.List) == 1 {
		t := fd.Recv.List[0].Type
		if s, ok := t.(*ast.StarExpr); ok {
			t = s.X
		}
		if ix, ok := t.(*ast.IndexExpr); ok {
			t = ix.X
		}
		if id, ok := t.(*ast.Ident); ok {
			key += id.Name + "."
		}
	}
	return key + fd.Name.Name
}

// recordFuncObjKey names a function object the way recordFuncKey names its declaration.
func recordFuncObjKey(fn *types.Func) string {
	if fn.Pkg() == nil {
		return ""
	}
	key := strings.TrimPrefix(strings.TrimPrefix(fn.Pkg().Path(), recordModule), "/") + "."
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
		rt := sig.Recv().Type()
		if p, ok := rt.(*types.Pointer); ok {
			rt = p.Elem()
		}
		if n, ok := types.Unalias(rt).(*types.Named); ok {
			key += n.Obj().Name() + "."
		}
	}
	return key + fn.Name()
}

// derefNamed is t, or what t points to, when that is the named type
// pkgPath.name.
func derefNamed(t types.Type, pkgPath, name string) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	return isNamedType(t, pkgPath, name)
}

// serverTextFields are, per type of internal/config, the fields that hold
// the server text a login records.
var serverTextFields = map[string][]string{
	"Server":            {"User", "AuthConfig"},
	"User":              {"ID", "Name"},
	"PersistLoginInput": {"TokenUserID", "TokenAuthConfig", "TokenLoginName"},
}

// recordScan is what the scan of the module's non-test code found: per
// enclosing function, the writes of server text, the PersistLoginInput
// literals and PersistLoginCredential calls, whether it calls the bound, and
// the callers of the functions in pluginCallers.
type recordScan struct {
	writes     map[string][]string
	persisting map[string][]string
	bounded    map[string]bool
	calls      map[string]map[string]bool
}

func scanRecordWrites(pkgs []*packages.Package) recordScan {
	s := recordScan{writes: map[string][]string{}, persisting: map[string][]string{}, bounded: map[string]bool{}, calls: map[string]map[string]bool{}}
	for _, pkg := range pkgs {
		if !strings.HasPrefix(pkg.PkgPath, recordModule+"/") || strings.HasPrefix(pkg.PkgPath, recordModule+"/test/") {
			continue
		}
		info := pkg.TypesInfo
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				key := recordFuncKey(pkg.PkgPath, fd)
				pos := func(n ast.Node) string { return pkg.Fset.Position(n.Pos()).String() }
				fieldWrite := func(sel *ast.SelectorExpr) {
					selection, ok := info.Selections[sel]
					if !ok || selection.Kind() != types.FieldVal {
						return
					}
					for typ, fields := range serverTextFields {
						if derefNamed(selection.Recv(), recordConfig, typ) && slices.Contains(fields, sel.Sel.Name) {
							s.writes[key] = append(s.writes[key], pos(sel)+": "+typ+"."+sel.Sel.Name)
						}
					}
				}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					switch v := n.(type) {
					case *ast.AssignStmt:
						for _, lhs := range v.Lhs {
							if sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok {
								fieldWrite(sel)
							}
						}
					case *ast.CompositeLit:
						tv := info.Types[v]
						for _, typ := range []string{"Server", "PersistLoginInput"} {
							if !derefNamed(tv.Type, recordConfig, typ) {
								continue
							}
							if typ == "PersistLoginInput" {
								s.persisting[key] = append(s.persisting[key], pos(v)+": PersistLoginInput literal")
							}
							for _, elt := range v.Elts {
								kv, ok := elt.(*ast.KeyValueExpr)
								if !ok {
									continue
								}
								if id, ok := kv.Key.(*ast.Ident); ok && slices.Contains(serverTextFields[typ], id.Name) {
									s.writes[key] = append(s.writes[key], pos(kv)+": "+typ+"{"+id.Name+"}")
								}
							}
						}
					case *ast.SelectorExpr:
						fn, ok := info.Uses[v.Sel].(*types.Func)
						if !ok {
							return true
						}
						callee := recordFuncObjKey(fn)
						if callee == "internal/config.PersistLoginCredential" {
							s.persisting[key] = append(s.persisting[key], pos(v)+": PersistLoginCredential")
						}
						if callee == "internal/config.PersistLoginInput."+boundMethod {
							s.bounded[key] = true
						}
						if _, watched := pluginCallers[callee]; watched {
							if s.calls[callee] == nil {
								s.calls[callee] = map[string]bool{}
							}
							s.calls[callee][key] = true
						}
					}
					return true
				})
			}
		}
	}
	return s
}

// recordScanResult is the scan of the module's packages.
func recordScanResult(t *testing.T) recordScan {
	t.Helper()
	pkgs, err := fieldManagerPackages()
	require.NoError(t, err)
	return scanRecordWrites(pkgs)
}

// TestEveryLoginRecordWriterIsListed asserts every non-test caller of
// config.PersistLoginCredential and every construction of a
// config.PersistLoginInput is in a function of loginRecordWriters, and every
// row still matches.
func TestEveryLoginRecordWriterIsListed(t *testing.T) {
	t.Parallel()
	s := recordScanResult(t)
	for fn, where := range s.persisting {
		_, ok := loginRecordWriters[fn]
		assert.True(t, ok, "%s calls PersistLoginCredential or builds a PersistLoginInput (%v): add a row with a reason to loginRecordWriters, and rows to the login name tests when it records one", fn, where)
	}
	for _, fn := range slices.Sorted(maps.Keys(loginRecordWriters)) {
		assert.Contains(t, s.persisting, fn, "the row %s matched nothing: remove it", fn)
	}
}

// TestServerTextIsRecordedOnlyThroughTheBound asserts every non-test write
// of the server text a profile or a plugin login records - an assignment to
// a Server's User or AuthConfig, to a User's ID or Name, or to a
// PersistLoginInput's TokenUserID, TokenAuthConfig or TokenLoginName, and
// every composite literal of Server or PersistLoginInput that names one -
// is in a function of serverTextWriters; that the functions of
// boundedWriters apply the bound; and that the plugin's unbounded writes
// are reached only through the plugin's entry points.
func TestServerTextIsRecordedOnlyThroughTheBound(t *testing.T) {
	t.Parallel()
	s := recordScanResult(t)
	for fn, where := range s.writes {
		_, ok := serverTextWriters[fn]
		assert.True(t, ok, "%s writes server text a login records (%v) outside the functions that apply config.RecordableServerText", fn, where)
	}
	for _, fn := range slices.Sorted(maps.Keys(serverTextWriters)) {
		assert.Contains(t, s.writes, fn, "the row %s matched nothing: remove it", fn)
	}
	for _, fn := range boundedWriters {
		assert.True(t, s.bounded[fn], "%s builds a PersistLoginInput with server text and must apply %s before it is stored", fn, boundMethod)
	}
	for _, callee := range slices.Sorted(maps.Keys(pluginCallers)) {
		for caller := range s.calls[callee] {
			assert.Contains(t, pluginCallers[callee], caller, "%s is called from %s: only %v may call it", callee, caller, pluginCallers[callee])
		}
		assert.NotEmpty(t, s.calls[callee], "%s has no caller: update pluginCallers", callee)
	}
}
