package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every command that calls SetMembership adds the preview warning of the
// ResourceQuota and LimitRange; the test of that rule in
// internal/engine/projects reads the direct calls inside that package only.
// The test below compares every use inside the package with the rows of
// membershipWriteCases, and fails on a caller anywhere else: a command of
// another package that sets the project fields needs a row in
// membershipHelperCallerAllowlist.
const membershipHelpersDirectory = "internal/engine/projects"

// membershipHelperNames are the functions that set a namespace's project
// fields or clear them.
var membershipHelperNames = []string{"SetMembership", "ClearMembership"}

// membershipHelperCallerAllowlist maps "<file>:<function>" to the reason
// the function may use a membership helper outside the projects package. A
// row that no function matches fails the test.
var membershipHelperCallerAllowlist = map[string]string{}

// membershipHelperUses returns one entry, "<file>:<function>" (a method as
// "<file>:<Recv>.<function>"), for each function of f that calls or
// references SetMembership or ClearMembership, by a bare name or through a
// selector; a use in a package-level declaration is listed as "package
// level".
func membershipHelperUses(filePath string, f *ast.File) []string {
	var out []string
	uses := func(body ast.Node) bool {
		found := false
		ast.Inspect(body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				found = found || slices.Contains(membershipHelperNames, x.Name)
			case *ast.SelectorExpr:
				found = found || slices.Contains(membershipHelperNames, x.Sel.Name)
			}
			return !found
		})
		return found
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil || !uses(d.Body) {
				continue
			}
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) == 1 {
				recv := d.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			out = append(out, filePath+":"+name)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok && slices.ContainsFunc(vs.Values, func(v ast.Expr) bool { return uses(v) }) {
					out = append(out, filePath+":package level")
				}
			}
		}
	}
	return out
}

// membershipWriteTableFunctions returns the plan field of each row of
// membershipWriteCases, read from its source in the projects package.
func membershipWriteTableFunctions() ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), membershipHelpersDirectory+"/membershipwrites_test.go", nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var rows []string
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "membershipWriteCases" {
			continue
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			key, ok := kv.Key.(*ast.Ident)
			lit, isLit := kv.Value.(*ast.BasicLit)
			if !ok || key.Name != "plan" || !isLit || lit.Kind != token.STRING {
				return true
			}
			if s, err := strconv.Unquote(lit.Value); err == nil {
				rows = append(rows, s)
			}
			return true
		})
	}
	slices.Sort(rows)
	return rows, nil
}

// membershipInsideUseProblems compares the uses of the helpers inside the
// projects package, as membershipHelperUses lists them, with the functions
// the rows of membershipWriteCases list: a use in any other function or in a
// package-level declaration, and a row whose function has no use, are
// problems.
func membershipInsideUseProblems(uses, rows []string) []string {
	var problems []string
	seen := map[string]bool{}
	for _, use := range uses {
		_, name, _ := strings.Cut(use, ":")
		seen[name] = true
		if !slices.Contains(rows, name) {
			problems = append(problems, use+" uses SetMembership or ClearMembership inside package projects without a row in membershipWriteCases; a command that writes a namespace into a project needs a row, and the function of a row calls the helper directly")
		}
	}
	for _, row := range rows {
		if !seen[row] {
			problems = append(problems, "the row "+row+" of membershipWriteCases matches no function that uses SetMembership or ClearMembership")
		}
	}
	return problems
}

// TestNoCodeOutsideTheProjectsPackageUsesTheMembershipHelpers asserts that no
// production file outside internal/engine/projects calls or references
// SetMembership or ClearMembership, except the functions the allowlist
// lists with a reason, that every allowlist row still matches a function,
// and that every use inside the package is in a function that has a row in
// membershipWriteCases, and every row has one.
func TestNoCodeOutsideTheProjectsPackageUsesTheMembershipHelpers(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	var inside, outside []string
	for i, f := range tree.files {
		uses := membershipHelperUses(tree.paths[i], f)
		if path.Dir(tree.paths[i]) == membershipHelpersDirectory {
			inside = append(inside, uses...)
			continue
		}
		outside = append(outside, uses...)
	}
	assert.True(t, slices.ContainsFunc(inside, func(u string) bool { return strings.HasPrefix(u, membershipHelpersDirectory+"/move.go:") }),
		"the scan sees the move command's use of the helpers")
	rows, err := membershipWriteTableFunctions()
	require.NoError(t, err)
	require.NotEmpty(t, rows, "membershipWriteCases has rows")
	for _, problem := range membershipInsideUseProblems(inside, rows) {
		t.Error(problem)
	}

	matched := map[string]bool{}
	for _, use := range outside {
		if _, ok := membershipHelperCallerAllowlist[use]; ok {
			matched[use] = true
			continue
		}
		t.Errorf("%s uses SetMembership or ClearMembership outside package projects; a command that writes a namespace into a project adds the ResourceQuota and LimitRange preview warning that package projects provides: move the code into that package or list the function in membershipHelperCallerAllowlist with its reason", use)
	}
	for row, reason := range membershipHelperCallerAllowlist {
		assert.NotEmpty(t, reason, "the row %s has a reason", row)
		assert.True(t, matched[row], "the row %s matches a function that uses a helper", row)
	}
}

// TestMembershipHelperUseScanFixtures asserts each form of use is reported
// and the other names are not, on parsed snippets.
func TestMembershipHelperUseScanFixtures(t *testing.T) {
	t.Parallel()
	const head = "package p\n"
	cases := []struct {
		name, body string
		want       []string
	}{
		{"bare call", `func f(o *unstructured.Unstructured) { SetMembership(o, "c", "p") }`, []string{"internal/x/a.go:f"}},
		{"selector call", `func f(o *unstructured.Unstructured) { projects.SetMembership(o, "c", "p") }`, []string{"internal/x/a.go:f"}},
		{"clear through a selector", `func f(o *unstructured.Unstructured) { projects.ClearMembership(o) }`, []string{"internal/x/a.go:f"}},
		{"function value", `func f() { fn := projects.SetMembership; _ = fn }`, []string{"internal/x/a.go:f"}},
		{"method", `func (c *cmd) Plan(o *unstructured.Unstructured) { projects.SetMembership(o, "c", "p") }`, []string{"internal/x/a.go:cmd.Plan"}},
		{"package level", `var set = projects.SetMembership`, []string{"internal/x/a.go:package level"}},
		{"package level closure", `var run = func(o *unstructured.Unstructured) { SetMembership(o, "c", "p") }`, []string{"internal/x/a.go:package level"}},
		{"other names", `func f(o *unstructured.Unstructured) { _, _, _ = projects.ProjectOf(o); projects.IsMember(o, "c", "p"); SetMembershipOf(o) }`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := parser.ParseFile(token.NewFileSet(), "internal/x/a.go", head+tc.body+"\n", parser.AllErrors)
			require.NoError(t, err)
			assert.Equal(t, tc.want, membershipHelperUses("internal/x/a.go", f))
		})
	}
}

// TestMembershipInsideUseFixtures asserts the comparison of the uses inside
// the projects package with the rows of membershipWriteCases reports a use
// outside a row's function, a package-level use and a row without a use.
func TestMembershipInsideUseFixtures(t *testing.T) {
	t.Parallel()
	const dir = "internal/engine/projects/"
	rows := []string{"addNamespaceCmd.Plan", "removeNamespaceCmd.Plan"}
	cases := []struct {
		name string
		uses []string
		want int
	}{
		{"each row has a use", []string{dir + "a.go:addNamespaceCmd.Plan", dir + "b.go:removeNamespaceCmd.Plan"}, 0},
		{"a function with no row", []string{dir + "a.go:addNamespaceCmd.Plan", dir + "b.go:removeNamespaceCmd.Plan", dir + "c.go:importCmd.Plan"}, 1},
		{"a package-level use", []string{dir + "a.go:addNamespaceCmd.Plan", dir + "b.go:removeNamespaceCmd.Plan", dir + "c.go:package level"}, 1},
		{"a row with no use", []string{dir + "a.go:addNamespaceCmd.Plan"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Len(t, membershipInsideUseProblems(tc.uses, rows), tc.want)
		})
	}
}
