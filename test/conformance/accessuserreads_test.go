package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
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

// accessDisplayNameOrUsernameReadAllowlist lists the files of
// internal/engine/access, other than accessUserReadFile, that may read the
// displayName or the username of a Rancher User, each with the reason.
var accessDisplayNameOrUsernameReadAllowlist = map[string]string{}

// accessDisplayNameOrUsernameReadFuncs are the functions of accessUserReadFile
// that may read the displayName or the username field of a Rancher User, each
// with the fields it may read. userSubject reads both for every command;
// findRancherUser reads the username to match a --as value.
var accessDisplayNameOrUsernameReadFuncs = map[string][]string{
	"userSubject":     {"displayName", "username"},
	"findRancherUser": {"username"},
}

// displayNameOrUsernameFields are the displayName and username fields of a
// Rancher User.
var displayNameOrUsernameFields = map[string]bool{"displayName": true, "username": true}

// TestAccessNamesUsersOnlyThroughUserSubject asserts no non-test Go file under
// internal/engine/access but the allowlist reads the displayName or the
// username of a Rancher User, and that inside accessUserReadFile only the
// functions of accessDisplayNameOrUsernameReadFuncs do, each only the fields
// listed. The display name and the username of every user an access command
// prints then come from one function, userSubject, which builds the subject of
// a User: no command shows a user by a field another command leaves out. The
// scan refuses a call of a Nested function of the unstructured package whose
// path is the one element "displayName" or "username", and an index expression
// with either string literal as its key. A path of more elements, as the
// username of the identity review response ("status", "userInfo",
// "username"), is not a field of a User and is not refused. The scan does not
// see a path kept in a variable, a field name built at run time, an import of
// the unstructured package under another name, or a helper of another package
// that reads either field (as rbac.UserCandidate does).
func TestAccessNamesUsersOnlyThroughUserSubject(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	var offenders []string
	scanned := 0
	seen := map[string]map[string]bool{}
	for _, path := range files {
		if !strings.HasPrefix(path, "internal/engine/access/") || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		scanned++
		if _, ok := accessDisplayNameOrUsernameReadAllowlist[path]; ok {
			continue
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, perr, path)
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			for _, read := range displayNameOrUsernameReadsIn(fset, decl) {
				if path == accessUserReadFile && fn != nil && fn.Recv == nil && slices.Contains(accessDisplayNameOrUsernameReadFuncs[fn.Name.Name], read.field) {
					if seen[fn.Name.Name] == nil {
						seen[fn.Name.Name] = map[string]bool{}
					}
					seen[fn.Name.Name][read.field] = true
					continue
				}
				offenders = append(offenders, read.at)
			}
		}
	}
	require.Positive(t, scanned, "the scan found no file of internal/engine/access")
	assert.Empty(t, offenders, "internal/engine/access reads the displayName or username of a User only in the functions of accessDisplayNameOrUsernameReadFuncs, in %s", accessUserReadFile)
	for name, fields := range accessDisplayNameOrUsernameReadFuncs {
		for _, field := range fields {
			assert.True(t, seen[name][field], "%s no longer reads %s; remove it from its entry", name, field)
		}
	}
	for path, reason := range accessDisplayNameOrUsernameReadAllowlist {
		assert.NotEmpty(t, reason, path)
	}
}

// displayNameOrUsernameRead is a read of the displayName or the username field
// of a Rancher User: the field, and the position and form of the read.
type displayNameOrUsernameRead struct {
	field, at string
}

// displayNameOrUsernameReadsIn returns each read of the displayName or the
// username field of a User in node: a call of a Nested function of the
// unstructured package with the one-element path of either field, or an index
// expression with either as a string literal key.
func displayNameOrUsernameReadsIn(fset *token.FileSet, node ast.Node) []displayNameOrUsernameRead {
	var out []displayNameOrUsernameRead
	ast.Inspect(node, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			sel, ok := v.Fun.(*ast.SelectorExpr)
			if !ok || !strings.HasPrefix(sel.Sel.Name, "Nested") || len(v.Args) != 2 || v.Ellipsis.IsValid() {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "unstructured" {
				return true
			}
			if lit, ok := v.Args[1].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, _ := strconv.Unquote(lit.Value); displayNameOrUsernameFields[s] {
					out = append(out, displayNameOrUsernameRead{s, fmt.Sprintf("%s: unstructured.%s(..., %q)", fset.Position(v.Pos()), sel.Sel.Name, s)})
				}
			}
		case *ast.IndexExpr:
			if lit, ok := v.Index.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, _ := strconv.Unquote(lit.Value); displayNameOrUsernameFields[s] {
					out = append(out, displayNameOrUsernameRead{s, fmt.Sprintf("%s: index %q", fset.Position(v.Pos()), s)})
				}
			}
		}
		return true
	})
	return out
}

// TestDisplayNameOrUsernameReadsInFindsEveryForm asserts
// displayNameOrUsernameReadsIn finds each form that reads the displayName or
// the username at the top of a User, and nothing in a function that reads a
// longer path, another field, or a path it cannot see.
func TestDisplayNameOrUsernameReadsInFindsEveryForm(t *testing.T) {
	t.Parallel()
	src := `package access
func reads(u *unstructured.Unstructured) {
	unstructured.NestedString(u.Object, "displayName")
	unstructured.NestedString(u.Object, "username")
	unstructured.NestedFieldNoCopy(u.Object, "username")
	unstructured.NestedMap(u.Object, "displayName")
	_ = u.Object["displayName"]
	_ = u.Object["username"]
}
func other(u *unstructured.Unstructured, path []string) {
	unstructured.NestedString(u.Object, "status", "userInfo", "username")
	unstructured.NestedString(u.Object, "principalIds")
	unstructured.NestedString(u.Object, path...)
	_ = u.Object["principalIds"]
	_ = u.GetName()
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fixture.go", src, 0)
	require.NoError(t, err)
	require.Len(t, file.Decls, 2)
	assert.Equal(t, []displayNameOrUsernameRead{
		{"displayName", `fixture.go:3:2: unstructured.NestedString(..., "displayName")`},
		{"username", `fixture.go:4:2: unstructured.NestedString(..., "username")`},
		{"username", `fixture.go:5:2: unstructured.NestedFieldNoCopy(..., "username")`},
		{"displayName", `fixture.go:6:2: unstructured.NestedMap(..., "displayName")`},
		{"displayName", `fixture.go:7:6: index "displayName"`},
		{"username", `fixture.go:8:6: index "username"`},
	}, displayNameOrUsernameReadsIn(fset, file.Decls[0]))
	assert.Empty(t, displayNameOrUsernameReadsIn(fset, file.Decls[1]))
}

// accessUsernameReaders are the functions of internal/engine/access, each as
// "<file>:<function>" or "<file>:<receiver type>.<method>", that may read or
// set a Username field, each with the reason. The fields called Username are
// those of AccessSubject, rancherUser and subjectRow; each has the username of
// a Rancher User for output only. The Kubernetes username of the caller is the
// field KubernetesUsername of callerIdentity, which the scan does not match.
// The user a server is asked about is always the Name of the subject (the user
// id); no function that impersonates a user or builds a SubjectAccessReview
// may read Username.
var accessUsernameReaders = map[string]string{
	"internal/engine/access/userread.go:rancherUser.subject": "copies the username of the resolved --as user into the subject",
	"internal/engine/access/userread.go:userSubject":         "reads the username of a User into the subject",
	"internal/engine/access/userread.go:userFrom":            "copies the username of the subject into the resolved --as user",
	"internal/engine/access/bindings.go:subjectWithReadUser": "copies the username of the read caller User into data.subject",
	"internal/engine/access/subjectlabel.go:subjectLabel":    "shows the username in the first line when there is no display name",
	"internal/engine/access/whocan.go:newSubjectRow":         "fills the username of a who-can row",
	"internal/engine/access/whocan.go:whoCanText":            "prints the USERNAME column of the who-can table",
}

// TestAccessReadsUsernameOnlyInTheFunctionsListed asserts no non-test Go file
// under internal/engine/access reads or sets a Username field, as a selector
// or as a composite literal key, outside the functions of
// accessUsernameReaders. No site that impersonates a user or asks a
// SubjectAccessReview can then take the username of a Rancher User where the
// user id is meant. The scan matches the field name, not its type. The
// Kubernetes username of the caller is the field KubernetesUsername of
// callerIdentity, which the scan does not match; every field called Username
// is the username of a Rancher User.
func TestAccessReadsUsernameOnlyInTheFunctionsListed(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	var offenders []string
	scanned := 0
	seen := map[string]bool{}
	for _, path := range files {
		if !strings.HasPrefix(path, "internal/engine/access/") || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		scanned++
		file, perr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, perr, path)
		for _, decl := range file.Decls {
			key := path + ":" + accessFuncKey(decl)
			for _, at := range usernameReadsIn(fset, decl) {
				if _, ok := accessUsernameReaders[key]; ok {
					seen[key] = true
					continue
				}
				offenders = append(offenders, at)
			}
		}
	}
	require.Positive(t, scanned, "the scan found no file of internal/engine/access")
	assert.Empty(t, offenders, "internal/engine/access reads the Username of a subject only in the functions of accessUsernameReaders")
	for key, reason := range accessUsernameReaders {
		assert.NotEmpty(t, reason, key)
		assert.True(t, seen[key], "%s no longer reads Username; remove its entry", key)
	}
}

// accessFuncKey is the name of a function declaration as accessUsernameReaders
// writes it, the receiver type and a dot before the name of a method, and ""
// for any other declaration.
func accessFuncKey(decl ast.Decl) string {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok {
		return ""
	}
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	typ := fn.Recv.List[0].Type
	for {
		switch v := typ.(type) {
		case *ast.StarExpr:
			typ = v.X
			continue
		case *ast.IndexExpr:
			typ = v.X
			continue
		case *ast.IndexListExpr:
			typ = v.X
			continue
		case *ast.Ident:
			return v.Name + "." + fn.Name.Name
		}
		return "?." + fn.Name.Name
	}
}

// usernameReadsIn returns the position and form of each Username selector and
// Username composite literal key in node.
func usernameReadsIn(fset *token.FileSet, node ast.Node) []string {
	var out []string
	ast.Inspect(node, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			if v.Sel.Name == "Username" {
				out = append(out, fset.Position(v.Sel.Pos()).String()+": .Username")
			}
		case *ast.CompositeLit:
			for _, elt := range v.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Username" {
						out = append(out, fset.Position(k.Pos()).String()+": Username:")
					}
				}
			}
		}
		return true
	})
	return out
}

// TestUsernameReadsInFindsEveryForm asserts usernameReadsIn finds a selector
// and a composite literal key named Username, and nothing for another field,
// as the KubernetesUsername of a callerIdentity.
func TestUsernameReadsInFindsEveryForm(t *testing.T) {
	t.Parallel()
	src := `package access
func reads(s AccessSubject, u rancherUser, who callerIdentity) {
	_ = s.Username
	_ = u.Username
	_ = AccessSubject{Username: "a"}
	_ = engine.Impersonation{User: s.Username}
	_ = func() string { who := s; return who.Username }()
}
func other(caller callerIdentity, s AccessSubject) {
	_ = caller.KubernetesUsername
	_ = callerIdentity{KubernetesUsername: "a"}
	_ = s.Name
	_ = AccessSubject{Name: "a"}
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fixture.go", src, 0)
	require.NoError(t, err)
	require.Len(t, file.Decls, 2)
	assert.Equal(t, []string{
		"fixture.go:3:8: .Username",
		"fixture.go:4:8: .Username",
		"fixture.go:5:20: Username:",
		"fixture.go:6:35: .Username",
		"fixture.go:7:43: .Username",
	}, usernameReadsIn(fset, file.Decls[0]))
	assert.Empty(t, usernameReadsIn(fset, file.Decls[1]))
}

// TestAccessFuncKeyWritesTheReceiverType asserts accessFuncKey names a
// function by its name, a method by its receiver type and name whether the
// receiver is a pointer or not, and any other declaration by "".
func TestAccessFuncKeyWritesTheReceiverType(t *testing.T) {
	t.Parallel()
	src := `package access
func subject() {}
func (u rancherUser) subject() {}
func (c *whoCanCmd) Execute() {}
func (m member[T]) value() {}
var x = 1
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fixture.go", src, 0)
	require.NoError(t, err)
	var got []string
	for _, decl := range file.Decls {
		got = append(got, accessFuncKey(decl))
	}
	assert.Equal(t, []string{"subject", "rancherUser.subject", "whoCanCmd.Execute", "member.value", ""}, got)
}
