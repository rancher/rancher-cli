package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tokenWritesTable is the file of TestEveryTokenWriteSaysWhatALostResponseLeaves,
// the file of the rows in tokenWriteRows.
const tokenWritesTable = "internal/token/tokenwrites_test.go"

// tokenWriteRows are the functions of internal/token that send a write request
// traced with httpx.TraceWrite, each with the rows of
// TestEveryTokenWriteSaysWhatALostResponseLeaves that send it and assert what
// a lost response to it leaves.
var tokenWriteRows = []struct {
	file, function string
	rows           []string
}{
	{"internal/token/token.go", "basicAuth", []string{"password sign-in"}},
	{"internal/token/oauth.go", "rancherLogin", []string{"OAuth sign-in"}},
	{"internal/token/token.go", "postTokenCreate", []string{"derived token create", "v3 cluster token create"}},
	{"internal/token/revoke.go", "revokeToken", []string{
		"token delete",
		"v3 logout, then the delete",
		"session token cleanup, an ext token whose delete is lost",
		"superseded token retirement, a delete that is lost",
		"logout of an ext login token whose delete is lost",
		"logout of a cached cluster token whose delete is lost",
	}},
	{"internal/token/revoke.go", "postLogout", []string{
		"v3 logout lost, then the delete responds with 401",
		"v3 logout lost, then the delete responds with 403",
		"v3 logout lost, then the delete is not sent",
		"session token cleanup, a v3 token whose logout is lost and whose delete responds with 401",
		"logout of a v3 token whose logout is lost and whose delete responds with 401",
	}},
}

// TestEveryTracedTokenWriteHasARow asserts that every function of
// internal/token that sends a write request traced with httpx.TraceWrite has
// an entry in tokenWriteRows, that every entry is such a function, and that
// each of its rows is a row of
// TestEveryTokenWriteSaysWhatALostResponseLeaves: a new write in the package
// then needs a row that asserts what a lost response to it leaves. A write
// sent through another package's function is not seen; none exists today.
func TestEveryTracedTokenWriteHasARow(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	traced := map[string]bool{}
	for _, path := range files {
		if filepath.ToSlash(filepath.Dir(path)) != "internal/token" || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		hits, perr := findRawWrites(path, nil, "internal/token")
		require.NoError(t, perr, path)
		for _, hit := range hits {
			if hit.traced {
				traced[path+" "+hit.function] = true
			}
		}
	}
	table, err := os.ReadFile(tokenWritesTable)
	require.NoError(t, err)
	listed := map[string]bool{}
	for _, e := range tokenWriteRows {
		key := e.file + " " + e.function
		listed[key] = true
		assert.True(t, traced[key], "%s %s has rows and sends no traced write; remove the entry", e.file, e.function)
		assert.NotEmpty(t, e.rows, key)
		for _, row := range e.rows {
			assert.Contains(t, string(table), strconv.Quote(row), "%s has the row %q, which %s does not have", key, row, tokenWritesTable)
		}
	}
	for key := range traced {
		assert.True(t, listed[key], "%s sends a traced write and has no rows in tokenWriteRows: add a row to TestEveryTokenWriteSaysWhatALostResponseLeaves and list it", key)
	}
}

// revokeResultNames are the RevokeResult constants of internal/clierr, which
// internal/token aliases under the same names.
var revokeResultNames = []string{"ResultRevoked", "ResultAlreadyGone", "ResultFailed", "ResultNotAttempted", "ResultNotApplicable", "ResultUnknown"}

// revokeResultReaders are the functions and package-level variables that read
// a revoke result (see revokeResultReads), each with the test that runs it
// with the result unknown.
var revokeResultReaders = []struct {
	file, function, test string
}{
	{"internal/clierr/loginfailure.go", "fateLine", "TestAFateLineSaysACleanupResultIsUnknown"},
	{"internal/token/failure.go", "cleanFate", "TestALoginWhoseCreateIsUnknownSaysSo"},
	{"internal/token/signin.go", "signInRevokedClause", "TestARefusedSignInShowsNoUserIDTokenNameOrExpiryThatCannotBeRecorded"},
	{"internal/token/signin.go", "LoginTokenWarning", "TestEveryTokenWriteSaysWhatALostResponseLeaves"},
	{"internal/token/owner.go", "revokedClause", "TestARefusedStoredLoginShowsNoTokenNameThatCannotBeRecorded"},
	{"internal/token/directwait.go", "directWaitCancelled", "TestADirectWaitCancelledAfterAnUnknownDeleteSaysSo"},
	{"internal/token/retire.go", "RetireSuperseded", "TestEveryTokenWriteSaysWhatALostResponseLeaves"},
	{"internal/token/revocationplan.go", "revocationItem.judge", "TestEveryTokenWriteSaysWhatALostResponseLeaves"},
	{"internal/token/revocationplan.go", "revocationItem.judgeV3", "TestJudgeAV3TokenWithItsOwnBearer"},
	{"internal/commands/configcmd/token_records.go", "recordReport", "TestTokenRecordsShowAnUnknownLastAttempt"},
	{"internal/commands/configcmd/token_records.go", "recordLines", "TestTokenRecordsShowAnUnknownLastAttempt"},
	{"internal/commands/configcmd/config_info.go", "entrySection", "TestTokenRecordsShowAnUnknownLastAttempt"},
}

// revokeResultReads returns the functions and the package-level variables of
// a Go file of dir that read a revoke result. A read compares a value with a
// RevokeResult constant (==, != or a case of a switch), lists a constant as
// an element of a slice or array literal of RevokeResult or as a key of a map
// literal keyed by RevokeResult, or reads the Result of a LastAttempt. A
// variable is listed under its first name. A constant is clierr.<name> or
// token.<name> under the name the file imports internal/clierr or
// internal/token as, or a bare name in internal/clierr and internal/token. A
// constant of the same name in another package, such as an extension
// compatibility result, is another type and is not counted.
func revokeResultReads(path string, src any, dir string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	clierrName, tokenName := importName(file, clierrPath), importName(file, tokenPackagePath)
	bare := dir == "internal/clierr" || dir == "internal/token"
	isResult := func(e ast.Expr) bool {
		switch x := ast.Unparen(e).(type) {
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			imported := ok && id.Name != "" && (id.Name == clierrName || id.Name == tokenName)
			return imported && slices.Contains(revokeResultNames, x.Sel.Name)
		case *ast.Ident:
			return bare && slices.Contains(revokeResultNames, x.Name)
		}
		return false
	}
	isResultType := func(e ast.Expr) bool {
		switch x := ast.Unparen(e).(type) {
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			imported := ok && id.Name != "" && (id.Name == clierrName || id.Name == tokenName)
			return imported && x.Sel.Name == "RevokeResult"
		case *ast.Ident:
			return bare && x.Name == "RevokeResult"
		}
		return false
	}
	reads := func(root ast.Node) bool {
		found := false
		ast.Inspect(root, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				if (x.Op == token.EQL || x.Op == token.NEQ) && (isResult(x.X) || isResult(x.Y)) {
					found = true
				}
			case *ast.CaseClause:
				if slices.ContainsFunc(x.List, isResult) {
					found = true
				}
			case *ast.CompositeLit:
				switch typ := x.Type.(type) {
				case *ast.ArrayType:
					for _, elt := range x.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							elt = kv.Value
						}
						if isResultType(typ.Elt) && isResult(elt) {
							found = true
						}
					}
				case *ast.MapType:
					for _, elt := range x.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok && isResultType(typ.Key) && isResult(kv.Key) {
							found = true
						}
					}
				}
			case *ast.SelectorExpr:
				if inner, ok := x.X.(*ast.SelectorExpr); ok && x.Sel.Name == "Result" && inner.Sel.Name == "LastAttempt" {
					found = true
				}
			}
			return true
		})
		return found
	}
	var found []string
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if reads(d) {
				found = append(found, funcDeclName(d))
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok && reads(vs) {
					found = append(found, vs.Names[0].Name)
				}
			}
		}
	}
	return found, nil
}

// TestEveryReaderOfARevokeResultHandlesUnknown asserts that every function
// and package-level variable of the module's non-test source that reads a
// revoke result has a row in revokeResultReaders with a test that runs it
// with the result unknown, that the test exists, and that no row is for a
// function or variable that reads none. A read compares a revoke result with
// a RevokeResult constant, lists a constant in a slice, array or map literal
// of RevokeResult, or reads the Result of a stored lastAttempt. A reader added
// for a new result then gets a test for unknown. A reader that compares the
// string value of a result is not seen; none exists today.
func TestEveryReaderOfARevokeResultHandlesUnknown(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	readers := map[string]bool{}
	var tests strings.Builder
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || inTestdata(path) {
			continue
		}
		if strings.HasSuffix(path, "_test.go") {
			b, rerr := os.ReadFile(path)
			require.NoError(t, rerr, path)
			tests.Write(b)
			continue
		}
		found, perr := revokeResultReads(path, nil, filepath.ToSlash(filepath.Dir(path)))
		require.NoError(t, perr, path)
		for _, fn := range found {
			readers[path+" "+fn] = true
		}
	}
	listed := map[string]bool{}
	for _, r := range revokeResultReaders {
		key := r.file + " " + r.function
		listed[key] = true
		assert.True(t, readers[key], "%s is listed and reads no revoke result; remove the row", key)
		assert.Regexp(t, regexp.MustCompile("func "+regexp.QuoteMeta(r.test)+"\\(t \\*testing\\.T\\)"), tests.String(), "%s has the test %s, which no test file declares", key, r.test)
	}
	for key := range readers {
		assert.True(t, listed[key], "%s reads a revoke result: add a row to revokeResultReaders with the test that runs it with the result unknown", key)
	}
}

// TestTheRevokeResultScanFindsEveryRead asserts the rule of revokeResultReads
// on small sources. A comparison and a case with a constant of clierr or of
// internal/token, also from another package, a slice or array literal of
// RevokeResult, a map literal keyed by RevokeResult, a read of a lastAttempt
// result and a package-level variable that does any of these are found. An
// assignment of a constant, a struct literal with a constant (keyed or not), a
// slice or map of another type and a constant of the same name in another
// package are not.
func TestTheRevokeResultScanFindsEveryRead(t *testing.T) {
	t.Parallel()
	const imp = "package p\n\nimport \"github.com/rancher/rancher-cli/internal/clierr\"\n\n"
	for _, tc := range []struct {
		name, dir, src string
		want           []string
	}{
		{"a comparison", "internal/p", imp + "func f(o O) bool { return o.Result == clierr.ResultFailed }\n", []string{"f"}},
		{"a case", "internal/p", imp + "func f(o O) { switch o.Result { case clierr.ResultUnknown: } }\n", []string{"f"}},
		{"a constant of internal/token from another package", "internal/commands/auth", "package auth\n\nimport \"github.com/rancher/rancher-cli/internal/token\"\n\nfunc f(o O) bool { return o.Result == token.ResultFailed }\n", []string{"f"}},
		{"a bare constant of internal/token", "internal/token", "package token\n\nfunc (i *T) g(o O) bool { return o.Result != ResultRevoked }\n", []string{"T.g"}},
		{"a slice literal of constants", "internal/p", imp + "func f(o O) bool { return slices.Contains([]clierr.RevokeResult{clierr.ResultRevoked, clierr.ResultAlreadyGone}, o.Result) }\n", []string{"f"}},
		{"an array literal of constants", "internal/p", imp + "func f(o O) bool { return [2]clierr.RevokeResult{clierr.ResultRevoked, clierr.ResultFailed}[0] == o.Result }\n", []string{"f"}},
		{"a slice literal of another type", "internal/p", imp + "func f() []any { return []any{clierr.ResultFailed} }\n", nil},
		{"an unkeyed struct literal with a constant", "internal/p", imp + "func f() O { return O{clierr.ResultFailed, \"x\"} }\n", nil},
		{"a package-level map keyed by constants", "internal/p", imp + "var labels = map[clierr.RevokeResult]string{clierr.ResultFailed: \"failed\"}\n", []string{"labels"}},
		{"a package-level slice of constants in a block", "internal/p", imp + "var (\n\tother = 1\n\tkept = []clierr.RevokeResult{clierr.ResultRevoked}\n)\n", []string{"kept"}},
		{"a package-level variable set to a constant", "internal/p", imp + "var initial = clierr.ResultFailed\n", nil},
		{"a map literal keyed by constants", "internal/p", imp + "func f(o O) bool { return map[clierr.RevokeResult]bool{clierr.ResultRevoked: true}[o.Result] }\n", []string{"f"}},
		{"a struct literal with a field set to a constant", "internal/p", imp + "func f() O { return O{Result: clierr.ResultFailed} }\n", nil},
		{"a map literal valued by constants", "internal/p", imp + "func f() map[string]clierr.RevokeResult { return map[string]clierr.RevokeResult{\"a\": clierr.ResultFailed} }\n", nil},
		{"a stored last attempt", "internal/p", "package p\n\nfunc f(r R) string { return string(r.LastAttempt.Result) }\n", []string{"f"}},
		{"an assignment", "internal/p", imp + "func f(o *O) { o.Result = clierr.ResultFailed }\n", nil},
		{"a constant of another package", "internal/engine/catalog/extension", "package extension\n\nfunc f(c C) bool { return c.Result == ResultFailed }\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := revokeResultReads("p.go", tc.src, tc.dir)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got, fmt.Sprint(tc.src))
		})
	}
}
