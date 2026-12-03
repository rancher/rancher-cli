package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// requestIDText is the key of the label create token and create
	// kubeconfig set, and of the annotation the catalog commands send.
	requestIDText = "cli.rancher.io/request-id"
	// requestIDConstant is the constant of package extres that holds the
	// label key, and requestIDConstantFile the file that declares it.
	requestIDConstant     = "requestIDLabel"
	requestIDConstantFile = "internal/engine/extres/requestid.go"
)

// requestIDTextFiles are the non-test Go files that may hold requestIDText
// in a string literal, each with the reason.
var requestIDTextFiles = map[string]string{
	"internal/engine/catalog/action.go":                    "the annotation the catalog commands send on a chart action",
	requestIDConstantFile:                                  "the label key create token and create kubeconfig set",
	"internal/testrancher/fidelity/catalogwrite_probes.go": "a fidelity probe that reads the annotation the catalog commands send; it sends no token or kubeconfig",
}

// requestIDConstantUsers are the declarations of package extres that may use
// requestIDConstant: the Plan of the two commands that set the label.
var requestIDConstantUsers = []string{"createTokenCmd.Plan", "createKubeconfigCmd.Plan"}

// requestIDUse is one string literal that holds requestIDText, or one use of
// requestIDConstant, with the declaration it is written in ("" outside a
// function).
type requestIDUse struct {
	at, function string
	constant     bool
}

// findRequestIDUses parses the Go sources of one package and returns every
// string literal whose value holds requestIDText and, when constant is not
// empty, every identifier named constant other than its declaration. A use in
// a closure belongs to the declaration it is written in.
func findRequestIDUses(sources []scanSource, constant string) ([]requestIDUse, error) {
	fset := token.NewFileSet()
	var uses []requestIDUse
	for _, s := range sources {
		file, err := parser.ParseFile(fset, s.path, s.src, 0)
		if err != nil {
			return nil, err
		}
		for _, d := range file.Decls {
			function := ""
			if fd, ok := d.(*ast.FuncDecl); ok {
				function = funcDeclName(fd)
			}
			declared := map[*ast.Ident]bool{}
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.ValueSpec:
					for _, name := range n.Names {
						declared[name] = true
					}
				case *ast.BasicLit:
					if v, err := strconv.Unquote(n.Value); n.Kind == token.STRING && err == nil && strings.Contains(v, requestIDText) {
						uses = append(uses, requestIDUse{at: fset.Position(n.Pos()).String(), function: function})
					}
				case *ast.Ident:
					if constant != "" && n.Name == constant && !declared[n] {
						uses = append(uses, requestIDUse{at: fset.Position(n.Pos()).String(), function: function, constant: true})
					}
				}
				return true
			})
		}
	}
	return uses, nil
}

// TestOnlyCreateTokenAndCreateKubeconfigSetTheRequestIDLabel asserts that
// the key of the request-id label is written in a string literal of a
// non-test Go file only in the files of requestIDTextFiles, that the
// constant of package extres that holds it is declared in its file with that
// value, and that it is used only in the Plan of create token and create
// kubeconfig. testdata trees are not scanned. Limits: a key built from parts
// of a string, or written in another package under another name, is not
// seen.
func TestOnlyCreateTokenAndCreateKubeconfigSetTheRequestIDLabel(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	packages := map[string][]scanSource{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || inTestdata(path) {
			continue
		}
		packages[filepath.Dir(path)] = append(packages[filepath.Dir(path)], scanSource{path: path})
	}
	require.Contains(t, packages, filepath.Dir(requestIDConstantFile))

	var offenders []string
	holding := map[string]bool{}
	for dir, sources := range packages {
		constant := ""
		if dir == filepath.Dir(requestIDConstantFile) {
			constant = requestIDConstant
		}
		uses, perr := findRequestIDUses(sources, constant)
		require.NoError(t, perr, sources[0].path)
		for _, u := range uses {
			path, _, _ := strings.Cut(u.at, ":")
			switch {
			case u.constant && !slices.Contains(requestIDConstantUsers, u.function):
				offenders = append(offenders, fmt.Sprintf("%s: %s is used in %q", u.at, requestIDConstant, u.function))
			case !u.constant:
				holding[path] = true
				if _, ok := requestIDTextFiles[path]; !ok {
					offenders = append(offenders, fmt.Sprintf("%s: a string holds %q", u.at, requestIDText))
				}
			}
		}
	}
	slices.Sort(offenders)
	assert.Empty(t, offenders, "only create token and create kubeconfig set the request-id label, through %s in their Plan", requestIDConstant)
	for path := range requestIDTextFiles {
		assert.True(t, holding[path], "%s is listed in requestIDTextFiles and no longer holds %q; remove the entry", path, requestIDText)
	}

	file, err := parser.ParseFile(token.NewFileSet(), requestIDConstantFile, nil, 0)
	require.NoError(t, err)
	var value string
	ast.Inspect(file, func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok {
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					break
				}
				if lit, isLit := vs.Values[i].(*ast.BasicLit); isLit && name.Name == requestIDConstant {
					value, _ = strconv.Unquote(lit.Value)
				}
			}
		}
		return true
	})
	assert.Equal(t, requestIDText, value, "%s declares %s as the label key", requestIDConstantFile, requestIDConstant)
}

// TestTheRequestIDScanFindsEveryCase asserts the rule of findRequestIDUses on
// small sources: a string literal that holds the key, raw or quoted, inside
// or outside a function, and every use of the constant, in a function, in a
// closure inside it and in a package-level value, are found; the declaration
// of the constant, another identifier and another string are not.
func TestTheRequestIDScanFindsEveryCase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		src  string
		want []string
	}{
		{"a quoted key in a function", `func f() { m["cli.rancher.io/request-id"] = id }`, []string{"text f"}},
		{"a raw key in a selector", "func f() string { return `cli.rancher.io/request-id=` + id }", []string{"text f"}},
		{"a key at package level", `var k = "cli.rancher.io/request-id"`, []string{"text "}},
		{"the declaration of the constant", `const requestIDLabel = "cli.rancher.io/request-id"`, []string{"text "}},
		{"the constant in a Plan", "func (c createTokenCmd) Plan() { _ = requestIDLabel }", []string{"constant createTokenCmd.Plan"}},
		{"the constant in a closure in a Plan", "func (c *createKubeconfigCmd) Plan() { f := func() string { return requestIDLabel }; _ = f }", []string{"constant createKubeconfigCmd.Plan"}},
		{"the constant in another function", "func tokenLost() string { return requestIDLabel + \"=x\" }", []string{"constant tokenLost"}},
		{"the constant at package level", "var sel = requestIDLabel", []string{"constant "}},
		{"another identifier and another string", `func f() { _ = requestID; _ = "cli.rancher.io/source" }`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uses, err := findRequestIDUses([]scanSource{{path: "p.go", src: "package p\n\n" + tc.src + "\n"}}, "requestIDLabel")
			require.NoError(t, err)
			var got []string
			for _, u := range uses {
				kind := "text"
				if u.constant {
					kind = "constant"
				}
				got = append(got, kind+" "+u.function)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
