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

// The path of a CA file may be a pasted secret. A command that connects, other
// than the ones in caReadAllowlist, and cannot read the file names the
// variable or the profile that gave the path and the reason the operating
// system gives, never the path. (config.Effective).ResolveCA writes that text
// for the CA of a connection. The scan below refuses a call of
// config.ResolveCA, which returns an error with no source named, outside the
// functions listed in caReadAllowlist: a new reader of a connection's CA that
// prints the error cannot skip the source.

const configImportPath = "github.com/rancher/rancher-cli/internal/config"

// caReadAllowlist names, per file, the functions that call config.ResolveCA,
// with the reason the error each gets does not reach the user unchanged.
var caReadAllowlist = map[string]map[string]string{
	"internal/token/token.go": {
		"resolveConnWithCA": "caReadError writes the error with the flag, the variable or the profile and config.CAFileProblem",
	},
	"internal/token/completion.go": {
		"completionTarget": "a completion that cannot read the CA offers nothing and shows no error",
	},
	"internal/token/revocation.go": {
		"revokeCA": "the note of the revoke names the variable or the entry, and the error has no path",
	},
	"internal/cli/completion_token.go": {
		"resolveCompletionConnection": "the error is dropped: a completion goes on without the CA",
	},
	"internal/client/provider/installid.go": {
		"InstallIDFetchFor": "every caller drops the error and registers nothing",
	},
	"internal/commands/register/register.go": {
		"ResolveCA":    "login and set-server-ca write the error with config.CAFileProblem",
		"CheckGivenCA": "config.CAFileProblem writes the error",
	},
}

// configImportNames returns the names under which f imports the config package.
func configImportNames(f *ast.File) []string {
	var names []string
	for _, imp := range f.Imports {
		if strings.Trim(imp.Path.Value, `"`) != configImportPath {
			continue
		}
		name := "config"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		names = append(names, name)
	}
	return names
}

// isConfigResolveCA reports whether n is the selector config.ResolveCA, written
// with one of names for the config package. The method (config.Effective).ResolveCA
// and the ResolveCA of another package do not match.
func isConfigResolveCA(n ast.Node, names []string) bool {
	sel, ok := n.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "ResolveCA" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && slices.Contains(names, id.Name)
}

// scanCAReads returns one message per call in f of the ResolveCA function of
// the config package outside the functions that allowed names for path. Files
// of the config package itself are not scanned.
func scanCAReads(fset *token.FileSet, path string, f *ast.File, allowed map[string]map[string]string) []string {
	if strings.HasPrefix(path, "internal/config/") {
		return nil
	}
	names := configImportNames(f)
	if len(names) == 0 {
		return nil
	}
	var out []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if ok && allowed[path][fn.Name.Name] != "" {
			continue
		}
		ast.Inspect(d, func(n ast.Node) bool {
			if isConfigResolveCA(n, names) {
				out = append(out, fset.Position(n.Pos()).String()+": config.ResolveCA returns an error that names no source; call (config.Effective).ResolveCA, or config.ResolveCAFrom with the source, or list the function in caReadAllowlist with the reason")
			}
			return true
		})
	}
	return out
}

// listedCAReaders returns the names of the functions of f that allowed names
// for path and that call config.ResolveCA.
func listedCAReaders(path string, f *ast.File, allowed map[string]map[string]string) map[string]bool {
	names := configImportNames(f)
	called := map[string]bool{}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || allowed[path][fn.Name.Name] == "" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if isConfigResolveCA(n, names) {
				called[fn.Name.Name] = true
			}
			return true
		})
	}
	return called
}

func scanCAReadSnippet(t *testing.T, path, src string, allowed map[string]map[string]string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.AllErrors)
	require.NoError(t, err)
	return scanCAReads(fset, path, f, allowed)
}

// TestCAReadScanFixtures asserts the scan refuses a call of config.ResolveCA
// outside the allowlist, under any import name and as a function value, and
// accepts the methods and functions that name a source and the allowlisted
// functions.
func TestCAReadScanFixtures(t *testing.T) {
	t.Parallel()
	allowed := map[string]map[string]string{"internal/x/a.go": {"ok": "reason"}}
	const head = `package p; import "github.com/rancher/rancher-cli/internal/config"; `
	for _, tc := range []struct {
		name, path, src string
		reject          bool
	}{
		{"a call of an Effective's CA", "internal/x/a.go", head + `func f(e config.Effective) { _, _ = config.ResolveCA(e.CA) }`, true},
		{"a call in a function that is not listed", "internal/x/a.go", head + `func g() { _, _ = config.ResolveCA("a") }`, true},
		{"a call in a closure of a function that is not listed", "internal/x/a.go", head + `func g() { _ = func() { _, _ = config.ResolveCA("a") } }`, true},
		{"a function value", "internal/x/a.go", head + `var r = config.ResolveCA`, true},
		{"another import name", "internal/x/a.go", `package p; import c "github.com/rancher/rancher-cli/internal/config"; func g() { _, _ = c.ResolveCA("a") }`, true},
		{"a listed function in another file", "internal/x/b.go", head + `func ok() { _, _ = config.ResolveCA("a") }`, true},
		{"a listed function", "internal/x/a.go", head + `func ok() { _, _ = config.ResolveCA("a") }`, false},
		{"the method of a connection", "internal/x/a.go", head + `func g(e config.Effective) { _, _ = e.ResolveCA() }`, false},
		{"the function that names a source", "internal/x/a.go", head + `func g(e config.Effective) { _, _ = config.ResolveCAFrom(e.CA, e.CASource) }`, false},
		{"another package's ResolveCA", "internal/x/a.go", `package p; import "other"; func g() { _, _ = other.ResolveCA("a") }`, false},
		{"the config package", "internal/config/a.go", `package p; func g() { _, _ = ResolveCA("a") }`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := scanCAReadSnippet(t, tc.path, tc.src, allowed)
			if tc.reject {
				assert.NotEmpty(t, got, "expected a violation")
			} else {
				assert.Empty(t, got, "expected no violation, got %v", got)
			}
		})
	}
}

// TestCAReadAllowlistFixtures asserts a listed function counts as a reader only
// when it calls the ResolveCA function of the config package: the method of a
// connection and the ResolveCA of another package do not.
func TestCAReadAllowlistFixtures(t *testing.T) {
	t.Parallel()
	allowed := map[string]map[string]string{"internal/x/a.go": {"ok": "reason"}}
	const head = `package p; import "github.com/rancher/rancher-cli/internal/config"; `
	for _, tc := range []struct {
		name, src string
		reads     bool
	}{
		{"a call of config.ResolveCA", head + `func ok() { _, _ = config.ResolveCA("a") }`, true},
		{"a call under another import name", `package p; import c "github.com/rancher/rancher-cli/internal/config"; func ok() { _, _ = c.ResolveCA("a") }`, true},
		{"only the method of a connection", head + `func ok(e config.Effective) { _, _ = e.ResolveCA() }`, false},
		{"only the ResolveCA of another package", head + `import "other"; func ok() { _, _ = other.ResolveCA("a") }`, false},
		{"only the ResolveCA of the register package", `package p; import "register"; func ok() { _, _ = register.ResolveCA("a") }`, false},
		{"a function that is not listed", head + `func other() { _, _ = config.ResolveCA("a") }`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "internal/x/a.go", tc.src, parser.AllErrors)
			require.NoError(t, err)
			assert.Equal(t, tc.reads, listedCAReaders("internal/x/a.go", f, allowed)["ok"])
		})
	}
}

// TestEveryReadOfAConnectionsCANamesItsSource asserts that no production file
// outside internal/config calls config.ResolveCA outside the functions of
// caReadAllowlist, and that every function the allowlist names exists and
// calls it; a row cannot outlive the code it covers.
func TestEveryReadOfAConnectionsCANamesItsSource(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	called := map[string]map[string]bool{}
	for i, f := range tree.files {
		path := tree.paths[i]
		for _, o := range scanCAReads(tree.fset, path, f, caReadAllowlist) {
			t.Error(o)
		}
		if readers := listedCAReaders(path, f, caReadAllowlist); len(readers) > 0 {
			called[path] = readers
		}
	}
	for path, funcs := range caReadAllowlist {
		for name := range funcs {
			assert.True(t, called[path][name], "the allowlist has %s in %s, which does not call config.ResolveCA", name, path)
		}
	}
}
