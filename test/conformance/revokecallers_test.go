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

// tokenDeleteFiles are the files that may delete a token on the server: the
// revoke primitive itself, login acquisition and its cleanup, the plugin
// login, the retirement pass and the revocation that follows a local
// delete. A Local command writes to the server only objects the CLI
// created for its own use and can prove it created; every other delete is
// a resource mutation and goes through the gated pipeline.
var tokenDeleteFiles = []string{
	"internal/token/revoke.go",
	"internal/token/acquire.go",
	"internal/token/directwait.go",
	"internal/token/failure.go",
	"internal/token/pluginlogin.go",
	"internal/token/retire.go",
	"internal/token/revocation.go",
}

// TestTokenRevokesOnlyFromTheFilesThatMayDeleteTokens asserts that the
// revoke entry points - LoginCredential.Revoke, LoginCredential.RevokeCreated,
// LoginCredential.RevokeRecorded, revokeToken and revokeRecorded - are called or referenced only from tokenDeleteFiles, in
// every non-test Go file of the repository.
func TestTokenRevokesOnlyFromTheFilesThatMayDeleteTokens(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	var offenders []string
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || slices.Contains(tokenDeleteFiles, path) {
			continue
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, perr, path)
		ast.Inspect(file, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := v.X.(*ast.Ident); ok && x.Name == "clierr" && v.Sel.Name == "Revoke" {
					// clierr.Revoke builds the text of a revoke command; it deletes nothing.
					return true
				}
				if v.Sel.Name == "Revoke" || v.Sel.Name == "RevokeCreated" || v.Sel.Name == "RevokeRecorded" {
					offenders = append(offenders, fset.Position(v.Pos()).String()+": ."+v.Sel.Name)
				}
			case *ast.Ident:
				if v.Name == "revokeToken" || v.Name == "revokeRecorded" {
					offenders = append(offenders, fset.Position(v.Pos()).String()+": "+v.Name)
				}
			}
			return true
		})
	}
	assert.Empty(t, offenders, "a token is deleted on the server only from %v", tokenDeleteFiles)
}

// revokeCallRow is one function of the token package that calls an entry point
// of the revoke: the callee, the class of the bearer it passes (own: the
// token's own bearer; other: another token's bearer, with the token's uid as
// the precondition; caller: the function takes the bearer from its caller and
// sends it on), and the test that runs it.
type revokeCallRow struct {
	file, function, callee, class, testedBy string
}

// revokeCallRows has one row for every function that calls revokeToken,
// revokeRecorded, LoginCredential.Revoke, LoginCredential.RevokeCreated or
// LoginCredential.RevokeRecorded, whichever class its bearer has.
var revokeCallRows = []revokeCallRow{
	{"internal/token/revoke.go", "LoginCredential.Revoke", "revokeToken", "caller", "TestRevokeTokenIsBoundByItsOwnBearerOrItsUID"},
	{"internal/token/revoke.go", "LoginCredential.RevokeCreated", "revokeToken", "caller", "TestRevokeTokenIsBoundByItsOwnBearerOrItsUID"},
	{"internal/token/revoke.go", "LoginCredential.RevokeRecorded", "revokeRecorded", "caller", "TestRevokeTokenIsBoundByItsOwnBearerOrItsUID"},
	{"internal/token/revoke.go", "revokeRecorded", "revokeToken", "caller", "TestRevokeTokenIsBoundByItsOwnBearerOrItsUID"},
	{"internal/token/directwait.go", "newFreshToken", "revokeToken", "caller", "TestRevokeTokenIsBoundByItsOwnBearerOrItsUID"},
	{"internal/token/acquire.go", "acquireState.finishAcquireError", "revokeToken", "own", "TestAcquireDerivedCreateFailuresRevokeSessionBeforeReturn"},
	{"internal/token/acquire.go", "AcquireLoginCredential", "revokeToken", "own,other", "TestAnExtLoginDeletesWithTheTokensOwnBearerOrItsUID"},
	{"internal/token/acquire.go", "signInForClusterToken", "revokeToken", "own,other", "TestSignInForClusterTokenRequestSequence"},
	{"internal/token/failure.go", "FailLogin", "Revoke", "own", "TestFailLoginRendersThreeFatesInOrderAndRevokesTheCredentialLast"},
	{"internal/token/pluginlogin.go", "clusterTokenFate", "RevokeCreated", "other", "TestPluginLoginPostAcquisitionFailuresRevokeInOrderAndPersistNothing"},
	{"internal/token/retire.go", "RetireSuperseded", "RevokeRecorded", "other", "TestTokenDeleteRetireAfterAuthLogin"},
	{"internal/token/revocation.go", "Deletion.send", "RevokeRecorded", "other", "TestTokenDeleteAuthLogout"},
}

// revokeCallees are the names of the entry points of the revoke.
var revokeCallees = []string{"revokeToken", "revokeRecorded", "Revoke", "RevokeCreated", "RevokeRecorded"}

// TestEveryTokenRevokeCallHasABearerRow asserts that every function of the
// files that may delete a token that calls an entry point of the revoke has a
// row that says which bearer it sends, that a row has a use, and that the
// test the row gives exists.
func TestEveryTokenRevokeCallHasABearerRow(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	found := map[string]bool{}
	for _, path := range tokenDeleteFiles {
		file, err := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, err, path)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				recv := fn.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee := ""
				switch f := call.Fun.(type) {
				case *ast.Ident:
					callee = f.Name
				case *ast.SelectorExpr:
					if x, ok := f.X.(*ast.Ident); ok && x.Name == "clierr" {
						return true
					}
					callee = f.Sel.Name
				}
				if slices.Contains(revokeCallees, callee) {
					found[path+" "+name+" "+callee] = true
				}
				return true
			})
		}
	}
	rows := map[string]revokeCallRow{}
	for _, row := range revokeCallRows {
		key := row.file + " " + row.function + " " + row.callee
		assert.NotContains(t, rows, key, "%s has two rows", key)
		rows[key] = row
	}
	for key := range found {
		assert.Contains(t, rows, key, "%s calls an entry point of the revoke and has no row in revokeCallRows: say which bearer it sends", key)
	}
	tests := repositoryTestFunctions(t)
	for key, row := range rows {
		assert.True(t, found[key], "%s has a row and no use: the row matches no call", key)
		assert.Contains(t, []string{"own", "other", "own,other", "caller"}, row.class, "%s has no known bearer class", key)
		assert.NotEmpty(t, row.testedBy, "%s has no test", key)
		assert.True(t, tests[row.testedBy], "%s has %s, which is no test function of the repository", key, row.testedBy)
	}
}

// repositoryTestFunctions is the name of every top-level function of every test
// file of the repository.
func repositoryTestFunctions(t *testing.T) map[string]bool {
	t.Helper()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	names := map[string]bool{}
	for _, path := range files {
		if !strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, err, path)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				names[fn.Name.Name] = true
			}
		}
	}
	return names
}

// clierrRevokeUses is every production use of clierr.Revoke, the pasteable
// delete of a token, by file and enclosing function, with why that use is not
// the remedy of a kept ext token: the administrator's delete of a v3 token,
// which no login of the token's owner can run, or a branch that runs for a v3
// token only. The remedy of a kept ext token reads the token and previews its
// delete (clierr.CheckToken, clierr.PreviewRevoke).
var clierrRevokeUses = map[string]string{
	"internal/token/retire.go v3AdminDelete":                         "the administrator's delete of a v3 token",
	"internal/token/token.go removedRecordNotice":                    "the branch for a v3 token of a removed cache record",
	"internal/token/revocationplan.go Deletion.recovery":             "the branch for a v3 token of a manual token",
	"internal/token/failure.go refusedLoginRecovery":                 "the branch for a v3 token of a login refused again",
	"internal/config/serverurl.go TokenStaysText":                    "the branch for a v3 token of a token that stays on its server",
	"internal/config/serverurl.go noServerText":                      "the branch for a v3 token of a record with no server",
	"internal/clierr/recovery.go RecoverySequence":                   "the sequence of a v3 token, whose delete is an administrator's",
	"internal/commands/configcmd/token_records.go tokenRecovery":     "the branch for a v3 token of config status",
	"internal/commands/configcmd/token_records.go administratorLine": "the administrator's delete of a v3 token",
}

// TestEveryClierrRevokeUseIsAV3SiteOrAnAdministratorsDelete asserts that every
// production use of clierr.Revoke, the pasteable delete of a token with the
// gate flags, sits in a function that clierrRevokeUses lists as a v3 site or an
// administrator's delete, and that every row has a use: a kept ext token is
// never given a delete to paste.
func TestEveryClierrRevokeUseIsAV3SiteOrAnAdministratorsDelete(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	found := map[string]bool{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || (!strings.HasPrefix(path, "internal/") && !strings.HasPrefix(path, "cmd/")) {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, err, path)
		inClierr := file.Name.Name == "clierr"
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				recv := fn.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch f := call.Fun.(type) {
				case *ast.Ident:
					if !inClierr || f.Name != "Revoke" {
						return true
					}
				case *ast.SelectorExpr:
					pkg, ok := f.X.(*ast.Ident)
					if !ok || pkg.Name != "clierr" || f.Sel.Name != "Revoke" {
						return true
					}
				default:
					return true
				}
				found[path+" "+name] = true
				return true
			})
		}
	}
	for key := range found {
		assert.Contains(t, clierrRevokeUses, key, "%s uses clierr.Revoke, which is for a v3 token or an administrator's delete: read and preview an ext token with clierr.CheckToken and clierr.PreviewRevoke, or list the use with its reason", key)
	}
	for key, reason := range clierrRevokeUses {
		assert.True(t, found[key], "%s has a row (%s) and no use of clierr.Revoke: the entry matches no use", key, reason)
	}
}
