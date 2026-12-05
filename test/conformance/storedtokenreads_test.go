package conformance

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// storedTokenReadsWithoutTheStamp are the functions of non-test files that
// read a stored credential without the binding stamp check, each as "path
// function", with why the read needs none. A read of a stored credential is
// a call of a credential store's GetToken, of the keychain (keyringGet, or
// the go-keyring package's Get), of credentials.yaml (parseCredentialsFile,
// the file store's read or readFile, or a read of the file by its path), of
// the binding stamp file by its path, or of config.GetTokenFor,
// config.ReadFileTokenSilent or a store's GetTokenFor given a config written
// out as nil or a composite literal. Every other read goes through
// config.GetTokenFor or config.ReadFileTokenSilent with the config the caller
// loaded, which use a token of the keychain, the file store or a credential
// helper only while the binding stamp is the one that config carries.
var storedTokenReadsWithoutTheStamp = map[string]string{
	"internal/config/helperstamp.go GetTokenFor":                    "the read the stamp check follows",
	"internal/config/completion_cache.go ReadFileTokenSilent":       "completion's read of the file store, judged by the binding stamp of the config its caller passes, and no token for a nil config",
	"internal/config/lazystore.go lazyStore.GetToken":               "a store's own GetToken handing the read to the store it resolved; its GetTokenFor judges the read",
	"internal/engine/kubeconfig/records.go effectiveRead.GetToken":  "a store's own GetToken handing the read to the store it wraps; its GetTokenFor judges the read",
	"internal/config/credstore.go keyringStore.GetToken":            "the keychain store's GetToken: its callers are held by this list",
	"internal/config/credstore.go keyringStore.SetTokenWithOutcome": "reads the keychain account back after a write that reported an error, only to tell whether the write landed; the token is never sent",
	"internal/config/credstore.go fileStore.read":                   "the file store's read of credentials.yaml: its callers are held by this list",
	"internal/config/credstore.go fileStore.readFile":               "the file store's read of credentials.yaml: its callers are held by this list",
	"internal/config/credstore.go fileStore.GetToken":               "the file store's GetToken: its callers are held by this list",
	"internal/config/credstore.go fileStore.SetTokenWithOutcome":    "a write that keeps every other section of credentials.yaml; no token is returned",
	"internal/config/credstore.go fileStore.DeleteToken":            "a delete that keeps every other section of credentials.yaml; no token is returned",
	"internal/config/configversion.go credentialsFileIsCurrent":     "reads credentials.yaml only for the refusal of a file of another version; no token is returned",
	"internal/config/cachebinding.go readBindingStamp":              "reads the binding stamp file the stamp check compares with config.yaml; no credential is read",
	"internal/config/credstore.go CheckCredentialsFileVersion":      "reads credentials.yaml only for the refusal of a file of another version; no token is returned",
	"internal/config/credstore.go DeleteLoginToken":                 "auth logout's delete, inside its config-lock span: the read only tells whether there is a token to delete, and nothing is sent with it",
	"internal/config/keyring_backend.go goKeyring.Get":              "the keychain backend keyringGet reads through",
	"internal/config/keychainidentity.go beginKeychainWrite":        "a login's keychain write: the account's token is only compared with the identity record's fingerprint, never sent",
	"internal/config/keychainidentity.go reconcileIdentity":         "finishes a pending identity record: the account's token is only compared with the record's fingerprint, never sent",
	"internal/config/keychainidentity.go deleteKeychainCredential":  "a delete: the account's token is only compared with the record's fingerprint before the delete, never sent",
	"internal/config/credtransitionreplay.go backendAccess.get":     "the token is only compared with the digest the credential store change recorded, never sent or stored",
	"internal/config/credtransitionplan.go credentialsLeftIn":       "a credential store change's plan: only which names have a token is read, never a token sent",
	"internal/config/credtransitionplan.go credentialsHeldIn":       "a credential store change's plan: a token is only compared with the identity record's fingerprint, never sent",
	"internal/config/loginstore.go oldCopyOf":                       "auth login's store change, inside its config-lock span over the config it loaded there: the old copy is moved to the new store, never sent",
	"internal/config/loginstore.go otherFileCredentials":            "auth login's store choice: only which other names have a token in credentials.yaml is read, never a token sent",
	"internal/config/unpinned.go UnpinnedStoreOf":                   "which store an unpinned directory's names keep their tokens in: only which names have a token is read, never a token sent",
	"internal/config/orphan.go CheckOrphanCredentials":              "asks only whether the keychain can be read for a name no profile has; the token is dropped",
	"internal/config/orphan.go RemoveOrphanCredentials":             "deletes the token of a name no profile or kubectl login has; the token is never sent",
	"internal/token/revocation.go Deletion.readLogins":              "a logout's or a profile delete's revoke plan, inside the caller's config-lock span over the config it loaded there",
	"internal/token/revocation.go Deletion.loginGone":               "asks only whether the login token is gone after its delete; the token is never sent",
	"internal/commands/cmdtest/prelude.go RunPreludeRows":           "test support: asserts what a test's directory holds",
	"internal/commands/cmdtest/keychain.go FailingKeychain.Get":     "test support: a keychain backend that fails on request",
}

// storedReadFuncs are the functions that read the file at the path they are
// given, as "package.Name".
var storedReadFuncs = map[string]bool{
	"os.ReadFile":               true,
	"os.Open":                   true,
	"os.OpenFile":               true,
	"io/ioutil.ReadFile":        true,
	"io/fs.ReadFile":            true,
	configPackage + ".readFile": true,
	configPackage + ".openFile": true,
}

// storedFileMentions are the strings that name a file a stored credential or
// the binding stamp is in, by what a read of it is called.
var storedFileMentions = map[string]string{
	"credentials.yaml":   "credentials.yaml read",
	"cachebinding-stamp": "binding stamp file read",
}

// storedFileCalls are the config functions whose result is the path of such a
// file.
var storedFileCalls = map[string]string{
	configPackage + ".CredentialsFilePath": "credentials.yaml read",
	configPackage + ".BindingStampPath":    "binding stamp file read",
}

// storedFuncOf is the function id uses, with its receiver's type name and its
// package path; fn is nil for any other use.
func storedFuncOf(info *types.Info, id *ast.Ident) (fn *types.Func, recv, pkg string) {
	fn, ok := info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return nil, "", ""
	}
	if sig, _ := fn.Type().(*types.Signature); sig != nil && sig.Recv() != nil {
		t := sig.Recv().Type()
		if p, isPtr := t.(*types.Pointer); isPtr {
			t = p.Elem()
		}
		if n, isNamed := t.(*types.Named); isNamed {
			recv = n.Obj().Name()
		}
	}
	return fn, recv, fn.Pkg().Path()
}

// noStoredConfig reports whether e is a config that judges nothing: nil, a
// composite literal or new(T), written out.
func noStoredConfig(e ast.Expr) bool {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	switch v := e.(type) {
	case *ast.CompositeLit:
		return true
	case *ast.CallExpr:
		return isIdent(ast.Unparen(v.Fun), "new")
	}
	return isIdent(e, "nil")
}

// storedReadOf is what a reference to a function reads when it reads a stored
// credential: the callee's name, "" for any other function. call is the call
// the function is the callee of, nil for a reference that is not a call (a
// function value).
func storedReadOf(info *types.Info, id *ast.Ident, call *ast.CallExpr) string {
	fn, recv, pkg := storedFuncOf(info, id)
	if fn == nil {
		return ""
	}
	noConfig := func(i int) bool {
		return call == nil || i < len(call.Args) && noStoredConfig(call.Args[i])
	}
	as := ""
	if call == nil {
		as = " as a value"
	}
	switch {
	case fn.Name() == "GetToken" && (call == nil || len(call.Args) == 1):
		return "GetToken" + as
	case fn.Name() == "GetTokenFor" && recv == "" && pkg == configPackage && noConfig(1):
		return "GetTokenFor with no config" + as
	case fn.Name() == "GetTokenFor" && recv != "" && noConfig(1):
		return "GetTokenFor with no config" + as
	case fn.Name() == "ReadFileTokenSilent" && pkg == configPackage && noConfig(1):
		return "ReadFileTokenSilent with no config" + as
	case pkg == configPackage && recv == "" && (fn.Name() == "keyringGet" || fn.Name() == "parseCredentialsFile"):
		return fn.Name() + as
	case pkg == configPackage && recv == "fileStore" && (fn.Name() == "read" || fn.Name() == "readFile"):
		return "fileStore." + fn.Name() + as
	case pkg == "github.com/zalando/go-keyring" && recv == "" && fn.Name() == "Get":
		return "keyring.Get" + as
	}
	return ""
}

// storedFileReadOf is what call reads when it reads credentials.yaml or the
// binding stamp file directly: a call of one of storedReadFuncs given the path
// of such a file, written as a call of CredentialsFilePath or BindingStampPath,
// as a string that names it, or as a variable assigned one of those. "" for
// any other call.
func storedFileReadOf(info *types.Info, call *ast.CallExpr, paths map[types.Object]string) string {
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return ""
	}
	fn, _, pkg := storedFuncOf(info, id)
	if fn == nil || !storedReadFuncs[pkg+"."+fn.Name()] {
		return ""
	}
	for _, arg := range call.Args {
		if what := storedPathOf(info, arg, paths); what != "" {
			return what
		}
	}
	return ""
}

// storedPathOf is what file expression e names, "" when it names neither
// credentials.yaml nor the binding stamp file.
func storedPathOf(info *types.Info, e ast.Expr, paths map[types.Object]string) string {
	what := ""
	ast.Inspect(e, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			var id *ast.Ident
			switch f := ast.Unparen(v.Fun).(type) {
			case *ast.Ident:
				id = f
			case *ast.SelectorExpr:
				id = f.Sel
			}
			if id != nil {
				if fn, _, pkg := storedFuncOf(info, id); fn != nil && storedFileCalls[pkg+"."+fn.Name()] != "" {
					what = storedFileCalls[pkg+"."+fn.Name()]
				}
			}
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				for mention, name := range storedFileMentions {
					if strings.Contains(v.Value, mention) {
						what = name
					}
				}
			}
		case *ast.Ident:
			if obj := info.ObjectOf(v); obj != nil && paths[obj] != "" {
				what = paths[obj]
			}
		}
		return what == ""
	})
	return what
}

// TestEveryStoredCredentialReadIsJudgedByTheBindingStamp asserts, by a
// type-checked scan of every non-test Go file of this machine's build and of
// the Windows build, in functions and in package-level values, that a stored
// credential is read only from a function of storedTokenReadsWithoutTheStamp,
// which says why that read needs no binding stamp check: every other read of
// the keychain, credentials.yaml or a credential store goes through
// config.GetTokenFor or config.ReadFileTokenSilent with the config the caller
// loaded. A read also counts when its function is a value that is not called,
// when it is given a config written out as nil or a composite literal, and
// when a call of os.ReadFile, os.Open or the like is given the path of
// credentials.yaml or of the binding stamp file. A row that matches no read
// fails.
func TestEveryStoredCredentialReadIsJudgedByTheBindingStamp(t *testing.T) {
	t.Parallel()
	pkgs, err := fieldManagerPackages()
	require.NoError(t, err)
	windows, err := otherGOOSPackages("windows")
	require.NoError(t, err)
	pkgs = append(slices.Clone(pkgs), windows...)
	wd, err := os.Getwd()
	require.NoError(t, err)
	used := map[string]bool{}
	unlisted := map[string]bool{}
	reads := 0
	for _, pkg := range pkgs {
		for _, finding := range storedReads(pkg, wd) {
			reads++
			if _, listed := storedTokenReadsWithoutTheStamp[finding.key]; listed {
				used[finding.key] = true
				continue
			}
			unlisted[finding.text] = true
		}
	}
	require.Positive(t, reads, "the scan found no stored credential read")
	assert.Empty(t, slices.Sorted(maps.Keys(unlisted)), "a stored credential read that skips the binding stamp check: read it with config.GetTokenFor or config.ReadFileTokenSilent and the config the caller loaded, or add a row that says why it needs no check")
	for key, why := range storedTokenReadsWithoutTheStamp {
		assert.NotEmpty(t, why, "storedTokenReadsWithoutTheStamp row %q says why", key)
		assert.True(t, used[key], "storedTokenReadsWithoutTheStamp row %q matched no read; remove it", key)
	}
}

// storedRead is one read of a stored credential: the "path function" key of
// the function that makes it (a package-level value has "var" and its names
// in place of the function) and a line that names the read.
type storedRead struct{ key, text string }

// storedReads is every read of a stored credential in the non-test files of
// pkg, in its functions and its package-level variables.
func storedReads(pkg *packages.Package, wd string) []storedRead {
	var out []storedRead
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
			var key string
			var scan ast.Node
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				key, scan = rel+" "+selectionFuncName(d), d.Body
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				var names []string
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, n := range vs.Names {
							names = append(names, n.Name)
						}
					}
				}
				key, scan = rel+" var "+strings.Join(names, ","), d
			default:
				continue
			}
			out = append(out, storedReadsIn(pkg, scan, key)...)
		}
	}
	return out
}

// storedReadsIn is every read of a stored credential under node, which is in
// the function or the package-level variables key names.
func storedReadsIn(pkg *packages.Package, node ast.Node, key string) []storedRead {
	info := pkg.TypesInfo
	var out []storedRead
	add := func(n ast.Node, what string) {
		out = append(out, storedRead{key: key, text: pkg.Fset.Position(n.Pos()).String() + ": " + what + " in " + key})
	}
	paths := map[types.Object]string{}
	callees := map[*ast.Ident]bool{}
	note := func(id *ast.Ident, e ast.Expr) {
		if what := storedPathOf(info, e, paths); what != "" && id != nil {
			if obj := info.ObjectOf(id); obj != nil {
				paths[obj] = what
			}
		}
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range v.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && i < len(v.Rhs) {
					note(id, v.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			for i, id := range v.Names {
				if i < len(v.Values) {
					note(id, v.Values[i])
				}
			}
		case *ast.CallExpr:
			switch f := ast.Unparen(v.Fun).(type) {
			case *ast.Ident:
				callees[f] = true
				if what := storedReadOf(info, f, v); what != "" {
					add(v, what)
				}
			case *ast.SelectorExpr:
				callees[f.Sel] = true
				if what := storedReadOf(info, f.Sel, v); what != "" {
					add(v, what)
				}
			}
			if what := storedFileReadOf(info, v, paths); what != "" {
				add(v, what)
			}
		case *ast.Ident:
			if !callees[v] {
				if what := storedReadOf(info, v, nil); what != "" {
					add(v, what)
				}
			}
		}
		return true
	})
	return out
}
