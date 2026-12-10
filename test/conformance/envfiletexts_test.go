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

// envFileTextFile is the file that writes every refusal and warning of
// --from-env-file.
const envFileTextFile = "internal/engine/projects/secretenvfile.go"

// envFileForbiddenNames are the variables that stand for what a user typed or
// what a file has: a path, a key, a value, a line or the rest of the text. No
// text of a refusal or a warning may use one.
var envFileForbiddenNames = []string{"key", "value", "line", "rest", "text", "path"}

// isEnvFileTextSink reports whether call builds or collects text a user
// reads: any function of package clierr except FlagArgument (which takes a
// position and a number), any With method of an error (WithHint, WithMessage,
// WithWarnings, WithDetails and the others), errors.New, fmt.Sprintf,
// fmt.Sprint, fmt.Errorf and append. A text set by assigning to a field of an
// error (bad.Hint = ...) is not seen.
func isEnvFileTextSink(call *ast.CallExpr) bool {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name == "append"
	case *ast.SelectorExpr:
		if strings.HasPrefix(fn.Sel.Name, "With") {
			return true
		}
		pkg, ok := fn.X.(*ast.Ident)
		if !ok {
			return false
		}
		switch pkg.Name {
		case "clierr":
			return fn.Sel.Name != "FlagArgument"
		case "fmt":
			return fn.Sel.Name == "Sprintf" || fn.Sel.Name == "Sprint" || fn.Sel.Name == "Errorf"
		case "errors":
			return fn.Sel.Name == "New"
		}
	}
	return false
}

// envFileTextLeaks returns the position of every use, in an argument of a text
// sink of f, of a variable of envFileForbiddenNames, of a field named path, or
// of a call of secret.Reveal. A selector is read by its operand and its field
// name only: first.line (a number) is no leak.
func envFileTextLeaks(fset *token.FileSet, f *ast.File) []string {
	found := map[string]bool{}
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if n.Sel.Name == "path" {
					found[fset.Position(n.Pos()).String()] = true
				}
				if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "secret" && n.Sel.Name == "Reveal" {
					found[fset.Position(n.Pos()).String()] = true
				}
				walk(n.X)
				return false
			case *ast.KeyValueExpr:
				walk(n.Value)
				return false
			case *ast.Ident:
				if slices.Contains(envFileForbiddenNames, n.Name) {
					found[fset.Position(n.Pos()).String()] = true
				}
			}
			return true
		})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isEnvFileTextSink(call) {
			for _, arg := range call.Args {
				walk(arg)
			}
		}
		return true
	})
	var out []string
	for pos := range found {
		out = append(out, pos)
	}
	slices.Sort(out)
	return out
}

// TestEnvFileTextsRepeatNoPathKeyValueOrLine asserts that no refusal or
// warning of --from-env-file is built from a path, a key, a value, a line or
// the text of the file: an argument of a text sink in secretenvfile.go that is
// a variable of envFileForbiddenNames, a field named path or a call of
// secret.Reveal fails the test, whatever the text and whether or not a row
// triggers it. A text sink is a call of a function of package clierr other than
// FlagArgument, a call of a method whose name starts with With, and a call of
// errors.New, fmt.Sprintf, fmt.Sprint, fmt.Errorf or append. The scan does not
// follow a value through a function the text is passed to.
func TestEnvFileTextsRepeatNoPathKeyValueOrLine(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	seen := 0
	for i, f := range tree.files {
		if tree.paths[i] != envFileTextFile {
			continue
		}
		seen++
		for _, pos := range envFileTextLeaks(tree.fset, f) {
			t.Errorf("%s: a text of --from-env-file uses a path, a key, a value, a line or the text of the file; give the position of the argument and the number of the line only", pos)
		}
	}
	assert.Equal(t, 1, seen, "the walk saw %s once", envFileTextFile)
}

// TestEnvFileTextScanFixtures asserts that the scan finds a variable, a field
// named path and a call of secret.Reveal in the argument of each text sink,
// and finds nothing in the arguments the file uses today.
func TestEnvFileTextScanFixtures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		source string
		want   int
	}{
		"a key in clierr.New":                 {"package p\nfunc f() { _ = clierr.New(c, \"x \"+key) }\n", 1},
		"a value in fmt.Sprintf":              {"package p\nfunc f() { _ = clierr.New(c, fmt.Sprintf(\"%s\", value)) }\n", 1},
		"the path of a word in append":        {"package p\nfunc f() { d.warnings = append(d.warnings, w.path) }\n", 1},
		"a line converted to a string":        {"package p\nfunc f() { _ = clierr.New(c, string(line)) }\n", 1},
		"the rest of the text":                {"package p\nfunc f() { _ = fmt.Errorf(\"%s\", rest) }\n", 1},
		"a call of secret.Reveal":             {"package p\nfunc f() { _ = clierr.New(c, secret.Reveal(v)) }\n", 1},
		"a variable that was built from text": {"package p\nfunc f() { text += \"a\"; _ = clierr.New(c, text) }\n", 1},
		"the path in UnreadableFileText":      {"package p\nfunc f() { _ = clierr.UnreadableFileText(w.path, false, err) }\n", 1},
		"a key in errors.New":                 {"package p\nfunc f() { _ = errors.New(\"x \" + key) }\n", 1},
		"a fixed text in errors.New":          {"package p\nfunc f() { _ = errors.New(\"a refusal\") }\n", 0},
		"the rest in clierr.Wrap":             {"package p\nfunc f() { _ = clierr.Wrap(io.EOF, \"reserved \"+string(rest)) }\n", 1},
		"a key in clierr.Retryable":           {"package p\nfunc f() { _ = clierr.Retryable(c, \"x \"+key) }\n", 1},
		"a key in WithHint after New":         {"package p\nfunc f() { _ = clierr.New(c, \"x\").WithHint(\"the key \" + key) }\n", 1},
		"a value in WithWarnings":             {"package p\nfunc f() { _ = err.WithWarnings(value) }\n", 1},
		"a line in WithMessage":               {"package p\nfunc f() { _ = err.WithMessage(string(line)) }\n", 1},
		"a position in FlagArgument":          {"package p\nfunc f() { _ = clierr.FlagArgument(flagFromEnvFile, w.position) }\n", 0},
		"a fixed text in WithHint":            {"package p\nfunc f() { _ = clierr.New(c, \"x\").WithHint(\"a hint\") }\n", 0},
		"two leaks":                           {"package p\nfunc f() { _ = fmt.Sprintf(\"%s %s\", key, value) }\n", 2},
		"a position and a number":             {"package p\nfunc f() { _ = fmt.Sprintf(\"line %d of %s\", number, w.argument()) }\n", 0},
		"a field named line of another word":  {"package p\nfunc f() { _ = fmt.Sprintf(\"%d %s\", first.line, first.word.argument()) }\n", 0},
		"the error of the read":               {"package p\nfunc f() { _ = clierr.UnreadableFileText(w.argument(), fromStdin, err) }\n", 0},
		"append of a word":                    {"package p\nfunc f() { words = append(words, word) }\n", 0},
		"a key used outside a sink":           {"package p\nfunc f() { d.places[key] = envKeyPlace{word: w, line: number} }\n", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "p.go", tc.source, parser.AllErrors)
			require.NoError(t, err)
			assert.Len(t, envFileTextLeaks(fset, f), tc.want)
		})
	}
}
