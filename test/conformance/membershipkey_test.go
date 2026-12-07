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

// The project fields of a namespace are written under one key. Every
// membership write the CLI composes goes through SetMembership or
// ClearMembership, which write the fields the Rancher UI writes; the test
// below fails on any other production code that writes the key.
const (
	membershipKey        = "field.cattle.io/projectId"
	membershipKeyPointer = "field.cattle.io~1projectId"
	membershipHelpers    = "internal/engine/projects/resolve.go"
)

// membershipWriters are the functions of membershipHelpers that may write
// the key.
var membershipWriters = []string{"SetMembership", "ClearMembership"}

// nestedFieldWriters are the unstructured helpers that write or remove a
// nested field.
var nestedFieldWriters = []string{"SetNestedField", "SetNestedStringMap", "SetNestedMap", "SetNestedSlice", "SetNestedStringSlice", "RemoveNestedField"}

// labelSetters are the calls that set a label or an annotation of an object
// with the key as an argument.
var labelSetters = []string{"SetAnnotations", "SetLabels", "SetMetaDataLabel", "SetMetaDataAnnotation"}

// keyNames returns the names of the constants and variables of files whose
// value names the key: in each file's directory they stand for the key.
func keyNames(files []*ast.File) map[string]bool {
	names := map[string]bool{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, v := range vs.Values {
					if i < len(vs.Names) && isKeyLiteral(v) {
						names[vs.Names[i].Name] = true
					}
				}
			}
		}
	}
	return names
}

// isKeyLiteral reports whether e is a string literal that holds the key or
// its JSON pointer form.
func isKeyLiteral(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	v, err := strconv.Unquote(lit.Value)
	if err != nil {
		return false
	}
	return strings.Contains(v, membershipKey) || strings.Contains(v, membershipKeyPointer)
}

// namesKey reports whether e, or any expression inside it, is the key: its
// literal, its JSON pointer form, or a name that stands for it.
func namesKey(e ast.Expr, names map[string]bool) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			found = found || isKeyLiteral(x)
		case *ast.Ident:
			found = found || names[x.Name]
		}
		return !found
	})
	return found
}

// callName is the name of the function or method a call calls.
func callName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// anyArgNamesKey reports whether an argument of call names the key.
func anyArgNamesKey(call *ast.CallExpr, names map[string]bool) bool {
	return slices.ContainsFunc(call.Args, func(a ast.Expr) bool { return namesKey(a, names) })
}

// membershipKeyWrites returns a problem for each place in f, at filePath,
// that writes the key, outside the membership helpers. names are the names
// that stand for the key in f's directory.
func membershipKeyWrites(fset *token.FileSet, filePath string, f *ast.File, names map[string]bool) []string {
	var out []string
	report := func(n ast.Node, fn, form string) {
		out = append(out, filePath+":"+strconv.Itoa(fset.Position(n.Pos()).Line)+": "+fn+": "+form+
			"; write the project fields with projects.SetMembership or projects.ClearMembership")
	}
	scan := func(fn string, body ast.Node) {
		ast.Inspect(body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				name := callName(x)
				switch {
				case slices.Contains(nestedFieldWriters, name) && anyArgNamesKey(x, names):
					report(x, fn, name+" of the key")
				case slices.Contains(labelSetters, name) && anyArgNamesKey(x, names):
					report(x, fn, name+" with the key")
				case strings.HasSuffix(strings.ToLower(name), "printf") && anyArgNamesKey(x, names):
					report(x, fn, "a body formatted with the key")
				case name == "delete" && len(x.Args) == 2 && namesKey(x.Args[1], names):
					report(x, fn, "delete of the key")
				case strings.Contains(strings.ToLower(name), "replace") || strings.Contains(strings.ToLower(name), "escape"):
					if anyArgNamesKey(x, names) {
						report(x, fn, "the JSON pointer of the key")
					}
				}
			case *ast.AssignStmt:
				for _, lhs := range x.Lhs {
					if ix, ok := lhs.(*ast.IndexExpr); ok && namesKey(ix.Index, names) {
						report(x, fn, "an index assignment of the key")
					}
				}
			case *ast.KeyValueExpr:
				if namesKey(x.Key, names) {
					report(x, fn, "a map literal with the key")
				}
			case *ast.BasicLit:
				if v, err := strconv.Unquote(x.Value); err == nil && x.Kind == token.STRING {
					switch {
					case strings.Contains(v, membershipKeyPointer):
						report(x, fn, "a JSON patch path of the key")
					case strings.Contains(v, strconv.Quote(membershipKey)):
						report(x, fn, "a JSON body with the key")
					case strings.Contains(v, membershipKey+":"):
						report(x, fn, "a YAML body with the key")
					}
				}
			case *ast.BinaryExpr:
				if x.Op == token.ADD && namesKey(x, names) && strings.Contains(exprText(x), "/metadata/") {
					report(x, fn, "a JSON patch path built from the key")
					return false
				}
			}
			return true
		})
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil || (filePath == membershipHelpers && d.Recv == nil && slices.Contains(membershipWriters, d.Name.Name)) {
				continue
			}
			scan(d.Name.Name, d.Body)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, v := range vs.Values {
					if isKeyLiteral(v) {
						continue
					}
					scan("package level", v)
				}
			}
		}
	}
	return out
}

// exprText is the text of the string literals in e, joined: enough to tell
// a JSON patch path from another concatenation.
func exprText(e ast.Expr) string {
	var b strings.Builder
	ast.Inspect(e, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if v, err := strconv.Unquote(lit.Value); err == nil {
				b.WriteString(v)
			}
		}
		return true
	})
	return b.String()
}

// TestEveryMembershipWriteGoesThroughTheMembershipHelpers asserts no
// production file outside internal/testrancher writes the namespace's
// project key except SetMembership and ClearMembership, and that the scan
// sees both of them.
func TestEveryMembershipWriteGoesThroughTheMembershipHelpers(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	byDir := map[string][]int{}
	for i, p := range tree.paths {
		if inTestrancher(p) {
			continue
		}
		byDir[path.Dir(p)] = append(byDir[path.Dir(p)], i)
	}
	var helpersSeen int
	for _, idx := range byDir {
		files := make([]*ast.File, len(idx))
		for j, i := range idx {
			files[j] = tree.files[i]
		}
		names := keyNames(files)
		for _, i := range idx {
			for _, problem := range membershipKeyWrites(tree.fset, tree.paths[i], tree.files[i], names) {
				t.Error(problem)
			}
			if tree.paths[i] == membershipHelpers {
				for _, decl := range tree.files[i].Decls {
					if fd, ok := decl.(*ast.FuncDecl); ok && slices.Contains(membershipWriters, fd.Name.Name) {
						helpersSeen++
					}
				}
			}
		}
	}
	assert.Equal(t, len(membershipWriters), helpersSeen, "the scan sees SetMembership and ClearMembership in %s", membershipHelpers)
}

// TestMembershipKeyScanFixtures asserts each write form of the scan is
// reported and the reads are not, on parsed snippets.
func TestMembershipKeyScanFixtures(t *testing.T) {
	t.Parallel()
	const head = "package p\nconst projectKey = \"field.cattle.io/projectId\"\n"
	cases := []struct {
		name, path, body, want string
	}{
		{"SetNestedField", "internal/x/a.go", `func f(o map[string]any) { _ = unstructured.SetNestedField(o, "v", "metadata", "labels", projectKey) }`, "SetNestedField of the key"},
		{"RemoveNestedField of the literal", "internal/x/a.go", `func f(o map[string]any) { unstructured.RemoveNestedField(o, "metadata", "annotations", "field.cattle.io/projectId") }`, "RemoveNestedField of the key"},
		{"SetLabels", "internal/x/a.go", `func f(o interface{ SetLabels(map[string]string) }) { o.SetLabels(map[string]string{projectKey: "p"}) }`, "SetLabels with the key"},
		{"SetAnnotations", "internal/x/a.go", `func f(o interface{ SetAnnotations(map[string]string) }) { o.SetAnnotations(map[string]string{projectKey: "c:p"}) }`, "SetAnnotations with the key"},
		{"SetMetaDataLabel", "internal/x/a.go", `func f(m *metav1.ObjectMeta) { metav1.SetMetaDataLabel(m, projectKey, "p") }`, "SetMetaDataLabel with the key"},
		{"SetMetaDataAnnotation", "internal/x/a.go", `func f(m *metav1.ObjectMeta) { metav1.SetMetaDataAnnotation(m, projectKey, "c:p") }`, "SetMetaDataAnnotation with the key"},
		{"formatted JSON body", "internal/x/a.go", "func f() string { return fmt.Sprintf(`{\"metadata\":{\"labels\":{%q:%q}}}`, projectKey, \"p\") }", "a body formatted with the key"},
		{"formatted body, any case", "internal/x/a.go", "func f(b *bytes.Buffer) { b.WriteString(fmt.Sprintf(`%s: p`, projectKey)); fmt.Fprintf(b, `%s`, projectKey) }", "a body formatted with the key"},
		{"index assignment", "internal/x/a.go", `func f(m map[string]string) { m[projectKey] = "p" }`, "an index assignment of the key"},
		{"delete", "internal/x/a.go", `func f(m map[string]string) { delete(m, projectKey) }`, "delete of the key"},
		{"merge patch body", "internal/x/a.go", `func f() any { return map[string]any{"metadata": map[string]any{"labels": map[string]any{projectKey: "p"}}} }`, "a map literal with the key"},
		{"JSON patch path", "internal/x/a.go", `func f() string { return "/metadata/labels/field.cattle.io~1projectId" }`, "a JSON patch path of the key"},
		{"JSON patch path built", "internal/x/a.go", `func f() string { return "/metadata/labels/" + projectKey }`, "a JSON patch path built from the key"},
		{"escaped key", "internal/x/a.go", `func f() string { return strings.ReplaceAll(projectKey, "/", "~1") }`, "the JSON pointer of the key"},
		{"JSON body", "internal/x/a.go", "func f() string { return `{\"metadata\":{\"labels\":{\"field.cattle.io/projectId\":\"p\"}}}` }", "a JSON body with the key"},
		{"YAML body", "internal/x/a.go", "func f() string { return `metadata:\n  labels:\n    field.cattle.io/projectId: p\n` }", "a YAML body with the key"},
		// The forms the scan does not see, recorded as its gaps: the key joined
		// from two literals, and a constant of another directory used by name
		// (a name stands for the key only in the directory that declares it).
		{"not detected: the key joined from two literals", "internal/x/a.go", `func f(m map[string]string) { m["field.cattle.io/"+"projectId"] = "p" }`, ""},
		{"not detected: a constant of another directory", "internal/x/a.go", `func f(m map[string]string) { m[other.ProjectKey] = "p" }`, ""},
		{"a helper name outside resolve.go", "internal/x/a.go", `func SetMembership(m map[string]string) { m[projectKey] = "p" }`, "an index assignment of the key"},
		{"the helpers in resolve.go", membershipHelpers, `func SetMembership(o map[string]any) { _ = unstructured.SetNestedField(o, "p", "metadata", "labels", projectKey) }
func ClearMembership(o map[string]any) { unstructured.RemoveNestedField(o, "metadata", "labels", projectKey) }`, ""},
		{"a formatted text without the key", "internal/x/a.go", `func f(n string) string { return fmt.Sprintf("namespace %q", n) }`, ""},
		{"reads", "internal/x/a.go", `func f(m map[string]string) (string, bool) { v, ok := m[projectKey]; _, _ = labels.NewRequirement(projectKey, "=", nil); return v, ok }`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, tc.path, head+tc.body+"\n", parser.AllErrors)
			require.NoError(t, err)
			problems := membershipKeyWrites(fset, tc.path, f, keyNames([]*ast.File{f}))
			if tc.want == "" {
				assert.Empty(t, problems)
				return
			}
			require.NotEmpty(t, problems)
			assert.Contains(t, problems[0], ": "+tc.want+"; ")
		})
	}
}
