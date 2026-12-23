package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// execCredentialMakers are the production functions that build the
// ExecCredential the plugin prints, one reason each. A function that hands
// a cached token to kubectl is one of them. Each of these decides on the
// record first.
var execCredentialMakers = map[string][]string{
	"tokenCmd.cachedResultOnce": {
		"a cached token read from the store; it is served only after the record is judged current, checked with the server, or refused",
	},
	"probeCacheWith": {
		"a cached token read by the flag fast path or the shim; it is built only for a record that is current",
	},
	"tokenCmd.runWithParams": {
		"the token the run just created or the stored login returned",
	},
}

// execCredentialScan is what a scan of Go files found of the ExecCredential
// the plugin prints: the calls of newExecCredential by the function that
// makes them, and every other way to build or hold one, with its position.
type execCredentialScan struct {
	calls map[string]int
	other []string
}

// scanExecCredentials reads the parsed files for the ways a value of the
// ExecCredential type is made: a call of newExecCredential, counted for the
// function it is in, a reference to newExecCredential that is not a call (a
// function value), and every use of the identifier execCredential or
// execCredentialStatus outside their type declarations and outside
// newExecCredential: a composite literal, new, an alias, a parameter or any
// other. A function is listed by its receiver type and name.
func scanExecCredentials(fset *token.FileSet, files []*ast.File) execCredentialScan {
	scan := execCredentialScan{calls: map[string]int{}}
	for _, parsed := range files {
		for _, decl := range parsed.Decls {
			owner := ""
			var declName *ast.Ident
			if fn, ok := decl.(*ast.FuncDecl); ok {
				owner, declName = funcOwner(fn), fn.Name
			}
			called := map[*ast.Ident]bool{}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.TypeSpec:
					return !declaresExecCredentialType(n)
				case *ast.CallExpr:
					if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "newExecCredential" {
						called[id] = true
						scan.calls[owner]++
					}
				case *ast.Ident:
					if n.Name == "newExecCredential" && n != declName && !called[n] {
						scan.other = append(scan.other, fset.Position(n.Pos()).String()+": newExecCredential is used other than by a call")
					}
					if (n.Name == "execCredential" || n.Name == "execCredentialStatus") && owner != "newExecCredential" {
						scan.other = append(scan.other, fset.Position(n.Pos()).String()+": "+n.Name+" is used outside newExecCredential")
					}
				}
				return true
			})
		}
	}
	return scan
}

// declaresExecCredentialType reports whether spec declares the type
// execCredential or execCredentialStatus. Only that spec is skipped, never
// the other specs of a grouped type declaration.
func declaresExecCredentialType(spec *ast.TypeSpec) bool {
	return spec.Name.Name == "execCredential" || spec.Name.Name == "execCredentialStatus"
}

// funcOwner is the name of a function declaration for the scan: the
// receiver type and the name of a method, the name of any other function.
func funcOwner(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return fn.Name.Name
	}
	recv, _, _ := strings.Cut(strings.TrimPrefix(types.ExprString(fn.Recv.List[0].Type), "*"), "[")
	return recv + "." + fn.Name.Name
}

// TestEveryCachedTokenReachesKubectlThroughTheRecheck asserts that
// production code in internal/token builds an ExecCredential, the form in
// which a token reaches kubectl, only in the listed functions, and in no
// other way: not through a function value of newExecCredential and not with
// a composite literal. A new path that hands out a cached token is listed
// with its reason, and decides on the record's state first like the others.
func TestEveryCachedTokenReachesKubectlThroughTheRecheck(t *testing.T) {
	t.Parallel()
	root, err := moduleRoot()
	require.NoError(t, err)
	paths, err := filepath.Glob(filepath.Join(root, "internal", "token", "*.go"))
	require.NoError(t, err)
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, err)
		files = append(files, parsed)
	}
	scan := scanExecCredentials(fset, files)
	assert.Empty(t, scan.other, "ways to build an ExecCredential other than a call of newExecCredential")
	want := map[string]int{}
	for function, reasons := range execCredentialMakers {
		want[function] = len(reasons)
		for _, reason := range reasons {
			assert.NotEmpty(t, reason, "%s has no reason", function)
		}
		assert.Contains(t, scan.calls, function, "the entry for %s matches nothing; remove it", function)
	}
	assert.Equal(t, want, scan.calls, "calls of newExecCredential by function")
}

// TestTheExecCredentialScanSeesEveryWayToBuildOne asserts the scan of
// TestEveryCachedTokenReachesKubectlThroughTheRecheck on source text: a
// call is counted for its function and receiver, and a function value, a
// parenthesized call, a composite literal and a package-level use are each
// seen.
func TestTheExecCredentialScanSeesEveryWayToBuildOne(t *testing.T) {
	t.Parallel()
	scanOf := func(t *testing.T, src string) execCredentialScan {
		t.Helper()
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, "x.go", "package token\n"+src, 0)
		require.NoError(t, err)
		return scanExecCredentials(fset, []*ast.File{parsed})
	}
	t.Run("a call in a method", func(t *testing.T) {
		scan := scanOf(t, "func (t *tokenCmd) hit() { _ = newExecCredential(\"a\", time.Time{}) }\n"+
			"func (o other) hit() { _ = newExecCredential(\"a\", time.Time{}) }")
		assert.Equal(t, map[string]int{"tokenCmd.hit": 1, "other.hit": 1}, scan.calls)
		assert.Empty(t, scan.other)
	})
	t.Run("the constructor builds the type", func(t *testing.T) {
		scan := scanOf(t, "func newExecCredential(token string, expiry time.Time) *execCredential { return &execCredential{Status: execCredentialStatus{}} }")
		assert.Empty(t, scan.calls)
		assert.Empty(t, scan.other)
	})
	for _, tc := range []struct {
		name, src string
		seen      int
	}{
		{"a function value", "func hit() { f := newExecCredential; _ = f(\"a\", time.Time{}) }", 1},
		{"a parenthesized call", "func hit() { _ = (newExecCredential)(\"a\", time.Time{}) }", 1},
		{"a function value in a var", "var build = newExecCredential", 1},
		{"a composite literal", "func hit() { _ = &execCredential{Kind: \"ExecCredential\"} }", 1},
		{"a status literal", "func hit() { _ = execCredentialStatus{Token: \"a\"} }", 1},
		{"a composite literal with the type left out", "func hit() { _ = []*execCredential{{Kind: \"x\"}} }", 1},
		{"an alias of the type", "type ec = execCredential\nfunc hit() { _ = ec{} }", 1},
		{"a value made with new", "func hit() { c := new(execCredential); c.Status = nil }", 1},
		{"a value of the status type made with new", "func hit() { _ = new(execCredentialStatus) }", 1},
		{"a parameter of the type", "func hit(c *execCredential) {}", 1},
		{"an alias in a group that declares the status type", "type (\n\texecCredentialStatus struct{ Token string }\n\tec = execCredential\n)\nfunc hit() { _ = ec{} }", 1},
		{"a holder in a group that declares the type", "type (\n\texecCredential struct{ Kind string }\n\tholder struct{ c execCredential }\n)", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scan := scanOf(t, tc.src)
			assert.Len(t, scan.other, tc.seen, "every use is seen")
		})
	}
	t.Run("the type declarations are no use", func(t *testing.T) {
		scan := scanOf(t, "type execCredentialStatus struct{ Token string }\n"+
			"type execCredential struct{ Status *execCredentialStatus }")
		assert.Empty(t, scan.other)
	})
	t.Run("grouped type declarations are no use", func(t *testing.T) {
		scan := scanOf(t, "type (\n\texecCredentialStatus struct{ Token string }\n\texecCredential struct{ Status *execCredentialStatus }\n)")
		assert.Empty(t, scan.other)
	})
	t.Run("a call at package level", func(t *testing.T) {
		scan := scanOf(t, "var cred = newExecCredential(\"a\", time.Time{})")
		assert.Equal(t, map[string]int{"": 1}, scan.calls, "it is no listed function")
	})
}
