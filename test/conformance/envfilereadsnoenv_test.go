package conformance

import (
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

// createSecretDir is the directory of the package of create secret. Its
// commands read no variable of the process: a line of an env file with no "="
// is refused, where kubectl reads the environment variable of that name; no
// variable of an agent's environment reaches a Secret.
const createSecretDir = "internal/engine/projects/"

// environmentReaders maps an import path to the functions of that package that
// read the environment of the process.
var environmentReaders = map[string][]string{
	"os":      {"Getenv", "LookupEnv", "Environ", "ExpandEnv", "Expand"},
	"syscall": {"Getenv", "Environ"},
}

// environmentReads returns the position of every use of a function of
// environmentReaders in f, whether called or passed as a value. It matches
// the package by the name the file gives its import (an alias is seen); a
// dot import of such a package is a use.
func environmentReads(fset *token.FileSet, f *ast.File) []string {
	names := map[string]string{}
	var found []string
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if _, listed := environmentReaders[path]; !listed {
			continue
		}
		local := path
		if imp.Name != nil {
			local = imp.Name.Name
		}
		if local == "." {
			found = append(found, fset.Position(imp.Pos()).String())
			continue
		}
		names[local] = path
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if path, imported := names[id.Name]; imported && slices.Contains(environmentReaders[path], sel.Sel.Name) {
			found = append(found, fset.Position(sel.Pos()).String())
		}
		return true
	})
	return found
}

// TestCreateSecretReadsNoEnvironment asserts that no production file of the
// package of create secret reads the environment of the process, by os.Getenv,
// os.LookupEnv, os.Environ, os.ExpandEnv, os.Expand, syscall.Getenv or
// syscall.Environ, called or passed as a value. The scan sees a file of the
// package directory only, and not a read through a package the files import.
func TestCreateSecretReadsNoEnvironment(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	seen := 0
	for i, f := range tree.files {
		rest, inDir := strings.CutPrefix(tree.paths[i], createSecretDir)
		if !inDir || strings.Contains(rest, "/") {
			continue
		}
		seen++
		for _, pos := range environmentReads(tree.fset, f) {
			t.Errorf("%s: reads the environment of the process; create secret reads no variable: refuse a line with no \"=\" instead", pos)
		}
	}
	assert.Positive(t, seen, "the walk saw no file of the package of create secret")
}

// TestEnvironmentReadScanFixtures asserts that the scan finds each way a file
// reads the environment, through an alias too, and finds nothing in a file
// that only mentions the functions in text or reads a variable of another kind.
func TestEnvironmentReadScanFixtures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		source string
		want   int
	}{
		"a call of os.Getenv":             {"package p\nimport \"os\"\nfunc f() string { return os.Getenv(\"A\") }\n", 1},
		"a call of os.LookupEnv":          {"package p\nimport \"os\"\nfunc f() { _, _ = os.LookupEnv(\"A\") }\n", 1},
		"a call of os.Environ":            {"package p\nimport \"os\"\nfunc f() []string { return os.Environ() }\n", 1},
		"a call of os.ExpandEnv":          {"package p\nimport \"os\"\nfunc f() string { return os.ExpandEnv(\"$A\") }\n", 1},
		"a call of os.Expand":             {"package p\nimport \"os\"\nfunc f() string { return os.Expand(\"$A\", func(string) string { return \"\" }) }\n", 1},
		"a call of syscall.Getenv":        {"package p\nimport \"syscall\"\nfunc f() { _, _ = syscall.Getenv(\"A\") }\n", 1},
		"os.Getenv as a value":            {"package p\nimport \"os\"\nvar g = os.Getenv\n", 1},
		"an alias of os":                  {"package p\nimport o \"os\"\nfunc f() string { return o.Getenv(\"A\") }\n", 1},
		"two reads":                       {"package p\nimport \"os\"\nfunc f() { _ = os.Getenv(\"A\"); _ = os.Getenv(\"B\") }\n", 2},
		"os.Getpid is not an environment": {"package p\nimport \"os\"\nfunc f() int { return os.Getpid() }\n", 0},
		"a method named Getenv":           {"package p\ntype t struct{}\nfunc (t) Getenv() {}\nfunc f(x t) { x.Getenv() }\n", 0},
		"the name in a string":            {"package p\nvar s = \"os.Getenv\"\n", 0},
		"a package that is not os":        {"package p\nimport \"strings\"\nfunc f() { _ = strings.ToUpper(\"a\") }\n", 0},
		"a dot import of os":              {"package p\nimport . \"os\"\nfunc f() string { return Getenv(\"A\") }\n", 1},
		"a dot import of syscall":         {"package p\nimport . \"syscall\"\nfunc f() { _, _ = Getenv(\"A\") }\n", 1},
		"a variable called os":            {"package p\nfunc f(os struct{ Getenv func() }) { os.Getenv() }\n", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "p.go", tc.source, parser.AllErrors)
			require.NoError(t, err)
			assert.Len(t, environmentReads(fset, f), tc.want)
		})
	}
}
