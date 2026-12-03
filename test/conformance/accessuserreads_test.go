package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// accessUserReadFile is the one file of internal/engine/access that reads
// Rancher users: Rancher refuses that read to a caller without a right on
// users (its cluster-owner role has none), and the file decides once, for
// every access command, what a refusal means (a typed user id continues
// unread, any other value fails with the remedy that names the user id;
// who-can asks about the binding name as it is).
const accessUserReadFile = "internal/engine/access/userread.go"

// accessUserReadFuncs are the functions of accessUserReadFile that build a
// read of users, each with the reason. Only findRancherUser lists users: a
// list is the one read that matches a typed value other than an id, and
// findRancherUser has the row in TestAccessUserLookupMatchesNoDisplayName.
var accessUserReadFuncs = map[string]string{
	"getUser":         "gets the User whose id is the name given, exactly",
	"findRancherUser": "resolves a --as value: the only list of users, matched by username and principal id, never by display name",
}

// accessUserReadAllowlist holds the files of internal/engine/access that
// may read Rancher users outside accessUserReadFile, each with the reason.
var accessUserReadAllowlist = map[string]string{}

// TestAccessReadsUsersOnlyThroughTheSeam asserts no non-test Go file under
// internal/engine/access but accessUserReadFile and the allowlist names the
// user kind (kinds.Lookup("user"), kinds.ByKey("user") or
// kinds.LookupGVK(..., "User")) or the users resource ("users"), the ways a
// read of Rancher users is built, and that inside accessUserReadFile
// only the functions of accessUserReadFuncs do: a second resolver of a typed
// value cannot appear beside findRancherUser without a row here.
func TestAccessReadsUsersOnlyThroughTheSeam(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	var offenders []string
	scanned, seamFuncs := 0, map[string]bool{}
	for _, path := range files {
		if !strings.HasPrefix(path, "internal/engine/access/") || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		scanned++
		if _, ok := accessUserReadAllowlist[path]; ok {
			continue
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, perr, path)
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			for _, at := range userReadsIn(fset, decl) {
				if path == accessUserReadFile && fn != nil && fn.Recv == nil {
					if _, ok := accessUserReadFuncs[fn.Name.Name]; ok {
						seamFuncs[fn.Name.Name] = true
						continue
					}
				}
				offenders = append(offenders, at)
			}
		}
	}
	require.Positive(t, scanned, "the scan found no file of internal/engine/access")
	assert.Empty(t, offenders, "internal/engine/access reads Rancher users only in the functions of accessUserReadFuncs in %s", accessUserReadFile)
	for name, reason := range accessUserReadFuncs {
		assert.NotEmpty(t, reason, name)
		assert.True(t, seamFuncs[name], "%s no longer reads users; remove its entry", name)
	}
	for path, reason := range accessUserReadAllowlist {
		assert.NotEmpty(t, reason, path)
	}
}

// userKindLookups are the functions of the kinds package that reach the
// user kind, each with the argument that names it and that name.
var userKindLookups = map[string]struct {
	arg  int
	name string
}{
	"Lookup":    {0, "user"},
	"ByKey":     {0, "user"},
	"LookupGVK": {1, "User"},
}

// userReadsIn returns the position and form of each read of users built in
// decl: a call of userKindLookups that names the user kind, or a "users"
// string literal.
func userReadsIn(fset *token.FileSet, decl ast.Decl) []string {
	var out []string
	ast.Inspect(decl, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			sel, ok := v.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			lookup, ok := userKindLookups[sel.Sel.Name]
			if !ok || len(v.Args) <= lookup.arg {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "kinds" {
				return true
			}
			if lit, ok := v.Args[lookup.arg].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, _ := strconv.Unquote(lit.Value); s == lookup.name {
					out = append(out, fmt.Sprintf("%s: kinds.%s(%q)", fset.Position(v.Pos()), sel.Sel.Name, s))
				}
			}
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				if s, _ := strconv.Unquote(v.Value); s == "users" {
					out = append(out, fset.Position(v.Pos()).String()+`: "users"`)
				}
			}
		}
		return true
	})
	return out
}

// TestUserReadsInFindsEveryForm asserts userReadsIn finds each form that
// reaches the user kind or names the users resource, and nothing in a
// function that reads another kind.
func TestUserReadsInFindsEveryForm(t *testing.T) {
	t.Parallel()
	src := `package access
func reads() {
	kinds.Lookup("user")
	kinds.ByKey("user")
	kinds.LookupGVK("management.cattle.io/v3", "User")
	_ = schema.GroupVersionResource{Resource: "users"}
}
func other() {
	kinds.Lookup("cluster")
	kinds.ByKey("project")
	kinds.LookupGVK("management.cattle.io/v3", "Cluster")
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fixture.go", src, 0)
	require.NoError(t, err)
	require.Len(t, file.Decls, 2)
	assert.Equal(t, []string{
		`fixture.go:3:2: kinds.Lookup("user")`,
		`fixture.go:4:2: kinds.ByKey("user")`,
		`fixture.go:5:2: kinds.LookupGVK("User")`,
		`fixture.go:6:44: "users"`,
	}, userReadsIn(fset, file.Decls[0]))
	assert.Empty(t, userReadsIn(fset, file.Decls[1]))
}
