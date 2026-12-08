package conformance

import (
	"go/ast"
	"go/token"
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
	checkMethod  = "WithRecordableServerText"
)

// checkFuncs are the functions that apply config.RecordableServerText: a
// function that refers to one of them, qualified or not, checks it.
var checkFuncs = []string{
	"internal/config.RecordableServerText",
	"internal/config.RecordableServerTextError",
	"internal/config.PersistLoginInput." + checkMethod,
}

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
// profile or a kubectl login records - the User, AuthConfig, TokenRef and
// CredentialExpiresAt of a Server (and the ID or Name of a User), the Ref and
// ExpiresAt of a SupersededToken, and the TokenUserID, TokenAuthConfig,
// TokenLoginName, TokenRef (the name of the token) or ExpiresAt of a
// PersistLoginInput - each with the reason. Each row is in checkedWriters,
// which apply config.RecordableServerText, or in copyWriters, which copy a
// value one of them checked. The write-back of a snapshot after a failed
// login (loginRollback.undo, through keepsTheChangesID) writes the whole
// entry it read from the same file and names none of these fields: a change
// that sets one there fails this test.
var serverTextWriters = map[string]string{
	"internal/commands/auth.loginCmd.authenticateAndStore":       "builds the input, then applies " + checkMethod,
	"internal/commands/auth.loginCmd.recordFromHelper":           "builds the input, then applies " + checkMethod,
	"internal/config.newEntry":                                   "copies the input of auth login or of the kubectl login, which " + checkMethod + " checked",
	"internal/config.recordHelperLogin":                          "the --from-helper write: copies the input, which " + checkMethod + " checked",
	"internal/config.PersistLoginInput.WithRecordableServerText": "the check itself: drops a login name that fails it",
	"internal/token.tokenCmd.pluginLogin":                        "builds the kubectl login's input, then applies " + checkMethod,
	"internal/config.CacheBinding.RecordAuthConfig":              "the auth config named by a token the plugin creates from a stored login for a profile or kubectl login that records none, written only when config.RecordableServerText passes it",
	"internal/config.Server.Clone":                               "copies the TokenRef of an entry into a snapshot of it",
	"internal/token.Deletion.restore":                            "puts back the TokenRef an entry recorded before a delete that did not complete",
	"internal/token.Deletion.firstWrite":                         "clears an entry's TokenRef, and records as superseded the reference and expiry the entry recorded for its login token",
}

// checkedWriters are the rows of serverTextWriters that write server text
// and must call a check: config.RecordableServerText,
// config.RecordableServerTextError or PersistLoginInput.WithRecordableServerText.
var checkedWriters = []string{
	"internal/commands/auth.loginCmd.authenticateAndStore",
	"internal/commands/auth.loginCmd.recordFromHelper",
	"internal/token.tokenCmd.pluginLogin",
	"internal/config.CacheBinding.RecordAuthConfig",
}

// copyWriters are the rows of serverTextWriters that write only a value a
// function of checkedWriters checked, each with the reason.
var copyWriters = map[string]string{
	"internal/config.newEntry":                                   "copies a PersistLoginInput, and every function that builds one with server text is in checkedWriters",
	"internal/config.recordHelperLogin":                          "copies the input of auth login --from-helper, which recordFromHelper checked",
	"internal/config.PersistLoginInput.WithRecordableServerText": "the check itself: it only clears a login name that fails it",
	"internal/config.Server.Clone":                               "copies the TokenRef of an entry, which the check passed when it was recorded",
	"internal/token.Deletion.restore":                            "puts back the TokenRef of an entry as it was, which the check passed when it was recorded",
	"internal/token.Deletion.firstWrite":                         "writes nil, or the reference and expiry of a token an entry recorded through the check",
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

// serverTextType names a struct type that has fields with server text a login
// records.
type serverTextType struct{ pkg, name string }

// serverTextFields are, per struct type, the fields that have the server text
// a login records: in config.yaml the user, the auth config, the token's
// reference and its expiry, and the reference and expiry of a superseded token.
var serverTextFields = map[serverTextType][]string{
	{recordConfig, "Server"}:                               {"User", "AuthConfig", "TokenRef", "CredentialExpiresAt"},
	{recordConfig, "User"}:                                 {"ID", "Name"},
	{recordConfig, "PersistLoginInput"}:                    {"TokenUserID", "TokenAuthConfig", "TokenLoginName", "TokenRef", "ExpiresAt"},
	{recordModule + "/internal/clierr", "SupersededToken"}: {"Ref", "ExpiresAt"},
}

// serverTextLiterals are the types of serverTextFields whose composite
// literals the scan reads: a literal that names one of their fields is a
// write.
var serverTextLiterals = []serverTextType{
	{recordConfig, "Server"},
	{recordConfig, "PersistLoginInput"},
	{recordModule + "/internal/clierr", "SupersededToken"},
}

// recordScan is what the scan of the module's non-test code found: per
// enclosing function, the writes of server text, the writes of server text
// to a PersistLoginInput (a field assignment or a literal that names the
// field), the PersistLoginInput literals and PersistLoginCredential calls,
// and whether it refers to a function of checkFuncs.
type recordScan struct {
	writes      map[string][]string
	inputWrites map[string][]string
	persisting  map[string][]string
	checked     map[string]bool
}

func scanRecordWrites(pkgs []*packages.Package) recordScan {
	s := recordScan{writes: map[string][]string{}, inputWrites: map[string][]string{}, persisting: map[string][]string{}, checked: map[string]bool{}}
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
				// fieldWrite records sel as a write when it names a listed field,
				// and, with pointerOnly, only when that field is a pointer.
				fieldWrite := func(sel *ast.SelectorExpr, pointerOnly bool) {
					selection, ok := info.Selections[sel]
					if !ok || selection.Kind() != types.FieldVal {
						return
					}
					if _, isPointer := selection.Type().(*types.Pointer); pointerOnly && !isPointer {
						return
					}
					for typ, fields := range serverTextFields {
						if derefNamed(selection.Recv(), typ.pkg, typ.name) && slices.Contains(fields, sel.Sel.Name) {
							s.writes[key] = append(s.writes[key], pos(sel)+": "+typ.name+"."+sel.Sel.Name)
							if typ.name == "PersistLoginInput" && !pointerOnly {
								s.inputWrites[key] = append(s.inputWrites[key], pos(sel)+": "+typ.name+"."+sel.Sel.Name)
							}
						}
					}
				}
				// target reads the left side of an assignment: a field it names is
				// written, and so is a field it reaches through, as in
				// persist.TokenRef.Name or *persist.TokenRef.
				var target func(e ast.Expr)
				target = func(e ast.Expr) {
					switch v := ast.Unparen(e).(type) {
					case *ast.SelectorExpr:
						fieldWrite(v, false)
						target(v.X)
					case *ast.StarExpr:
						target(v.X)
					}
				}
				// alias reads the value an assignment or a definition gives a
				// variable: a listed field of pointer type is copied as a
				// pointer, and a write through the copy (r := in.TokenRef;
				// r.Name = v) names no listed field.
				alias := func(values []ast.Expr) {
					for _, value := range values {
						if sel, ok := ast.Unparen(value).(*ast.SelectorExpr); ok {
							fieldWrite(sel, true)
						}
					}
				}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					switch v := n.(type) {
					case *ast.AssignStmt:
						for _, lhs := range v.Lhs {
							target(lhs)
						}
						alias(v.Rhs)
					case *ast.ValueSpec:
						alias(v.Values)
					case *ast.UnaryExpr:
						// The address of a listed field, or of a field reached
						// through one, is a write through it (p :=
						// &e.CredentialExpiresAt; *p = v, or p := &in.TokenRef.Name).
						if v.Op == token.AND {
							target(v.X)
						}
					case *ast.CompositeLit:
						tv := info.Types[v]
						for _, typ := range serverTextLiterals {
							if !derefNamed(tv.Type, typ.pkg, typ.name) {
								continue
							}
							if typ.name == "PersistLoginInput" {
								s.persisting[key] = append(s.persisting[key], pos(v)+": PersistLoginInput literal")
							}
							for _, elt := range v.Elts {
								kv, ok := elt.(*ast.KeyValueExpr)
								if !ok {
									continue
								}
								if id, ok := kv.Key.(*ast.Ident); ok && slices.Contains(serverTextFields[typ], id.Name) {
									s.writes[key] = append(s.writes[key], pos(kv)+": "+typ.name+"{"+id.Name+"}")
									if typ.name == "PersistLoginInput" {
										s.inputWrites[key] = append(s.inputWrites[key], pos(kv)+": "+typ.name+"{"+id.Name+"}")
									}
								}
							}
						}
					case *ast.SelectorExpr:
						fn, ok := info.Uses[v.Sel].(*types.Func)
						if !ok {
							return true
						}
						if recordFuncObjKey(fn) == "internal/config.PersistLoginCredential" {
							s.persisting[key] = append(s.persisting[key], pos(v)+": PersistLoginCredential")
						}
					case *ast.Ident:
						// The Sel of a qualified reference is visited here too:
						// a call inside package config and one from outside it
						// are both seen.
						if fn, ok := info.Uses[v].(*types.Func); ok && slices.Contains(checkFuncs, recordFuncObjKey(fn)) {
							s.checked[key] = true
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
// a Server's User, AuthConfig, TokenRef or CredentialExpiresAt, to a User's ID
// or Name, to a SupersededToken's Ref or ExpiresAt, or to a PersistLoginInput's
// TokenUserID, TokenAuthConfig, TokenLoginName, TokenRef or ExpiresAt, whether
// the assignment names the field or reaches through it (persist.TokenRef.Name,
// *persist.TokenRef), the address of one of the fields (&entry.ExpiresAt), a
// copy of one of them that is a pointer (r := persist.TokenRef, which a later
// r.Name = v writes through), and every composite literal of Server,
// SupersededToken or PersistLoginInput that names one - is in a function of
// serverTextWriters; that each row is in exactly one of checkedWriters and
// copyWriters; that every function of checkedWriters refers to a function of
// checkFuncs; and that every function that writes server text to a
// PersistLoginInput, other than the check itself, is in checkedWriters.
func TestServerTextIsRecordedOnlyThroughTheBound(t *testing.T) {
	t.Parallel()
	s := recordScanResult(t)
	for fn, where := range s.writes {
		_, ok := serverTextWriters[fn]
		assert.True(t, ok, "%s writes server text a login records (%v) outside the functions that apply config.RecordableServerText", fn, where)
	}
	for _, fn := range slices.Sorted(maps.Keys(serverTextWriters)) {
		assert.Contains(t, s.writes, fn, "the row %s matched nothing: remove it", fn)
		_, copies := copyWriters[fn]
		assert.True(t, slices.Contains(checkedWriters, fn) != copies, "%s must be in exactly one of checkedWriters and copyWriters", fn)
	}
	for _, fn := range slices.Concat(checkedWriters, slices.Sorted(maps.Keys(copyWriters))) {
		assert.Contains(t, serverTextWriters, fn, "%s is not a row of serverTextWriters", fn)
	}
	for _, fn := range checkedWriters {
		assert.True(t, s.checked[fn], "%s writes server text and must call config.RecordableServerText, config.RecordableServerTextError or %s before it is stored", fn, checkMethod)
	}
	for fn, where := range s.inputWrites {
		if fn == "internal/config.PersistLoginInput."+checkMethod {
			continue
		}
		assert.Contains(t, checkedWriters, fn, "%s writes server text to a PersistLoginInput (%v) and must be in checkedWriters", fn, where)
	}
}
