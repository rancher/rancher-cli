package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The path of a CA file may be a pasted secret. Every production function
// outside internal/config that reads a CA file does it through ResolveCA or
// ResolveCAFrom of the config package, the method ResolveCA of a connection
// (config.Effective) or ResolveCA of the register package. The error of a
// file that cannot be read says the source of the CA (the flag, the
// variable, or the profile or kubectl login that saves it) and the reason the
// operating system gives, and never the path; config.CAFileError writes that
// text once, and a command returns its Refusal. A function that reads a CA is
// a row of caReaders: either a test runs a command that reaches it with a CA
// file that cannot be read and asserts the text, or the row says why no user
// sees the error. The scan below cannot see what a reader does with the
// error; the row and its test do.
//
// Limits of the checks in this file. A reader is found only by the function
// name ResolveCA or ResolveCAFrom. A row is linked to its test by text: the
// test function is declared in the file of the row and the file has the quoted
// key of the reader. A second CA read in a function that is already a row, or
// two methods of one name in a file, need no new row; the test of the row must
// run each of them. TestNoCAFileIsReadOutsideConfig fails for a read of a CA by
// hand (os.ReadFile, os.Open or os.OpenFile in a function, or with an argument,
// that has a CA name). It walks function declarations and the function literals
// that are the values of package-level variables; a read in any other
// package-level expression is not seen. TestNoCAFileTextIsWrittenOutsideConfig
// fails for the wordings in caProblemWords, and for the plain words "the file
// does not exist" in any other text outside the config package.

// caReader is one function that reads a CA file.
type caReader struct {
	// tests are the test functions that run a command that reaches the reader, or
	// call the reader itself, with a CA file that cannot be read from each source
	// the reader takes, and assert the whole text; file is the test file that
	// declares them and has the key of the reader in its code. tests and file are
	// empty in a row that has unshown.
	tests []string
	file  string
	// unshown says why no user sees the error of the reader: it is dropped, or
	// the reader is a wrapper whose callers are rows.
	unshown string
}

// caReaders is every function that reads a CA file, by "file:function".
var caReaders = map[string]caReader{
	"internal/cli/engine.go:Root": {file: "internal/cli/typedpath_test.go",
		tests: []string{"TestAConnectingCommandRefusesAnUnreadableCAWithTheTextOfItsSource"}},
	"internal/client/kube/restconfig.go:RESTConfig": {file: "internal/cli/typedpath_test.go",
		tests: []string{"TestAConnectingCommandRefusesAnUnreadableCAWithTheTextOfItsSource"}},
	"internal/engine/kubeconfig/command.go:Execute": {file: "internal/engine/kubeconfig/command_test.go",
		tests: []string{"TestKubeconfigSaysTheSourceOfACAFileItCannotRead"}},
	"internal/token/token.go:resolveConnWithCA": {file: "internal/token/cacert_test.go",
		tests: []string{"TestResolveConnCASaysTheSourceOfAnUnreadableCA"}},
	"internal/commands/register/register.go:PrepareConnecting": {file: "internal/commands/register/cacert_test.go",
		tests: []string{"TestPrepareConnectingSaysTheSourceOfAnUnreadableCA"}},
	"internal/commands/register/register.go:recheckBytes": {file: "internal/commands/register/cacert_test.go",
		tests: []string{"TestRecheckCASaysTheFlagOfAFileThatCannotBeRead"}},
	"internal/commands/register/register.go:CheckGivenCA": {file: "internal/commands/register/cacompare_test.go",
		tests: []string{"TestCheckGivenCAComparesCertificatesNotSelectors", "TestCheckGivenCAHTTPUnreadableNewFileIsAConflict"}},
	"internal/commands/auth/login.go:authenticateAndStore": {file: "internal/commands/auth/login_cacert_test.go",
		tests: []string{"TestLoginUnreadableSavedCABlocksTheLoginUnderTheVariable", "TestLoginUnreadableVariableSaysSo",
			"TestLoginOfANewNameAtAServerWhoseProfileSavesAnUnreadableCA"}},
	"internal/token/revocation.go:revokeCA": {file: "internal/token/revocation_cafile_test.go",
		tests: []string{"TestARevokeNoteSaysTheSourceOfACAFileItCannotRead"}},

	"internal/commands/register/register.go:ResolveCA":             {unshown: "a wrapper that resolves a selector under https only; each of its callers is a row"},
	"internal/client/provider/version.go:fetchVersionResponse":     {unshown: "every caller drops the error: the server version stays unknown, and auth status says it could not tell"},
	"internal/commands/auth/logintarget.go:CompletionTarget":       {unshown: "a completion that cannot read the CA offers nothing and shows no error"},
	"internal/token/completion.go:completionTarget":                {unshown: "a completion that cannot read the CA offers nothing and shows no error"},
	"internal/cli/completion_token.go:resolveCompletionConnection": {unshown: "the error is dropped: a completion goes on without the CA"},
	"internal/client/provider/installid.go:InstallIDFetchFor":      {unshown: "every caller drops the error and registers nothing"},
}

const configImportPath = "github.com/rancher/rancher-cli/internal/config"

// caResolverNames are the names of the functions and methods that read a CA
// file: a call, or a use as a function value, of a name or of a selector with
// one of them. A declaration of a function with the name is no use.
var caResolverNames = []string{"ResolveCA", "ResolveCAFrom"}

// caReadSites returns the functions of f that use a selector named for a CA
// resolver, by "path:function", with the position of the first use. Files of
// the config package, which has the resolvers, are not scanned.
func caReadSites(fset *token.FileSet, path string, f *ast.File) map[string]string {
	if strings.HasPrefix(path, "internal/config/") {
		return nil
	}
	sites := map[string]string{}
	for _, d := range f.Decls {
		name := "(package level)"
		var declared *ast.Ident
		if fn, ok := d.(*ast.FuncDecl); ok {
			name, declared = fn.Name.Name, fn.Name
		}
		ast.Inspect(d, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if ok && id != declared && slices.Contains(caResolverNames, id.Name) {
				key := path + ":" + name
				if _, seen := sites[key]; !seen {
					sites[key] = fset.Position(id.Pos()).String()
				}
			}
			return true
		})
	}
	return sites
}

func caReadSitesOfSnippet(t *testing.T, path, src string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.AllErrors)
	require.NoError(t, err)
	return caReadSites(fset, path, f)
}

// TestCAReadScanFixtures asserts the scan finds the function of each way to
// read a CA file: ResolveCA and ResolveCAFrom of the config package under any
// import name, the method of a connection, ResolveCA of the register package
// and a function value; and nothing in the config package.
func TestCAReadScanFixtures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, src string
		want            []string
	}{
		{"config.ResolveCA", "internal/x/a.go", "package p; import \"" + configImportPath + "\"; func f() { _, _ = config.ResolveCA(\"a\") }", []string{"internal/x/a.go:f"}},
		{"config.ResolveCAFrom", "internal/x/a.go", "package p; import \"" + configImportPath + "\"; func f(s config.CASource) { _, _ = config.ResolveCAFrom(\"a\", s) }", []string{"internal/x/a.go:f"}},
		{"another import name", "internal/x/a.go", "package p; import c \"" + configImportPath + "\"; func f() { _, _ = c.ResolveCA(\"a\") }", []string{"internal/x/a.go:f"}},
		{"the method of a connection", "internal/x/a.go", "package p; import \"" + configImportPath + "\"; func f(e config.Effective) { _, _ = e.ResolveCA() }", []string{"internal/x/a.go:f"}},
		{"register.ResolveCA", "internal/x/a.go", "package p; import \"register\"; func f() { _, _ = register.ResolveCA(\"u\", \"a\") }", []string{"internal/x/a.go:f"}},
		{"a function value at package level", "internal/x/a.go", "package p; import \"" + configImportPath + "\"; var r = config.ResolveCA", []string{"internal/x/a.go:(package level)"}},
		{"a function value in a function", "internal/x/a.go", "package p; import \"" + configImportPath + "\"; func f() { r := config.ResolveCAFrom; _ = r }", []string{"internal/x/a.go:f"}},
		{"a closure", "internal/x/a.go", "package p; import \"" + configImportPath + "\"; func f() { _ = func() { _, _ = config.ResolveCA(\"a\") } }", []string{"internal/x/a.go:f"}},
		{"a method of a type", "internal/x/a.go", "package p; import \"" + configImportPath + "\"; type t struct{}; func (t) f() { _, _ = config.ResolveCA(\"a\") }", []string{"internal/x/a.go:f"}},
		{"an unqualified call in the register package", "internal/x/a.go", "package register; func f() { _, _ = ResolveCA(\"u\", \"a\") }", []string{"internal/x/a.go:f"}},
		{"the declaration of a function with the name", "internal/x/a.go", "package register; func ResolveCA(u, s string) (string, error) { return \"\", nil }", nil},
		{"the config package", "internal/config/a.go", "package p; func f() { _, _ = ResolveCA(\"a\") }", nil},
		{"the config package, qualified", "internal/config/a.go", "package p; import \"x\"; func f() { _, _ = x.ResolveCA(\"a\") }", nil},
		{"no read", "internal/x/a.go", "package p; func f() { _ = 1 }", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := slices.Sorted(maps.Keys(caReadSitesOfSnippet(t, tc.path, tc.src)))
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestEveryReaderOfACAFileIsARow asserts that every production function
// outside internal/config that reads a CA file through ResolveCA or
// ResolveCAFrom is a row of caReaders, that every row is a function that still
// reads one, and that a row that shows the error has test functions declared
// in its file and the quoted key of the reader in that file: a new reader
// needs a row and a test before it shows a text of its own, and a row cannot
// outlive its reader or its test. The link is by text, as the header says.
func TestEveryReaderOfACAFileIsARow(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	found := map[string]string{}
	for i, f := range tree.files {
		maps.Copy(found, caReadSites(tree.fset, tree.paths[i], f))
	}
	for key, pos := range found {
		_, listed := caReaders[key]
		assert.True(t, listed, "%s: %s reads a CA file and is no row of caReaders: add a row with the test that runs a command that reaches it with a CA file that cannot be read, or the reason no user sees its error", pos, key)
	}
	for key, row := range caReaders {
		_, reads := found[key]
		assert.True(t, reads, "caReaders has %s, which reads no CA file", key)
		assert.Equal(t, row.unshown == "", len(row.tests) > 0 && row.file != "", "the row of %s has tests and a file, or a reason and neither", key)
		if len(row.tests) == 0 {
			continue
		}
		src, err := os.ReadFile(row.file)
		require.NoError(t, err, "the file of the row of %s", key)
		text := string(src)
		for _, test := range row.tests {
			assert.Contains(t, text, "func "+test+"(", "%s is no test function of %s, a test of the row of %s", test, row.file, key)
		}
		assert.Contains(t, text, strconv.Quote(key), "%s does not mention the reader %s", row.file, key)
	}
}

// caProblemWords are the wordings that a text of a CA file that cannot be read
// never has outside the config package: config.CAFileError writes that text.
// "the file does not exist" and "the file cannot be read" are plain words and
// are refused in any text outside the config package, whatever it is about.
var caProblemWords = []string{"the file does not exist", "the file cannot be read", "reading RANCHER_CLI_CACERT", "reading --cacert", "reading the CA of", "reading the CA saved"}

// literalRun is the text of adjacent string literals of one + chain, with
// the position of the first.
type literalRun struct {
	text string
	pos  token.Pos
}

// plusOperands flattens a chain of + into its operands, and marks the
// binary expressions of the chain in chain.
func plusOperands(e ast.Expr, chain map[*ast.BinaryExpr]bool) []ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = p.X
	}
	b, ok := e.(*ast.BinaryExpr)
	if !ok || b.Op != token.ADD {
		return []ast.Expr{e}
	}
	chain[b] = true
	return append(plusOperands(b.X, chain), plusOperands(b.Y, chain)...)
}

// caProblemLiterals returns one message per string literal of f, or per run
// of adjacent literals joined with +, that has one of caProblemWords. A
// wording split by a variable between two literals is not seen. Files of the
// config package are not scanned.
func caProblemLiterals(fset *token.FileSet, path string, f *ast.File) []string {
	if strings.HasPrefix(path, "internal/config/") {
		return nil
	}
	var out []string
	report := func(text string, pos token.Pos) {
		for _, w := range caProblemWords {
			if strings.Contains(text, w) {
				out = append(out, fset.Position(pos).String()+": the text of a CA file that cannot be read is written by config.CAFileError: use the error of config.ResolveCAFrom or its Refusal")
				return
			}
		}
	}
	chain := map[*ast.BinaryExpr]bool{}
	inChain := map[*ast.BasicLit]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if x.Op != token.ADD || chain[x] {
				return true
			}
			var run literalRun
			flush := func() {
				if run.text != "" {
					report(run.text, run.pos)
				}
				run = literalRun{}
			}
			for _, op := range plusOperands(x, chain) {
				lit, ok := op.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					flush()
					continue
				}
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				inChain[lit] = true
				if run.text == "" {
					run.pos = lit.Pos()
				}
				run.text += text
			}
			flush()
		case *ast.BasicLit:
			if x.Kind != token.STRING || inChain[x] {
				return true
			}
			if text, err := strconv.Unquote(x.Value); err == nil {
				report(text, x.Pos())
			}
		}
		return true
	})
	return out
}

// TestNoCAFileTextIsWrittenOutsideConfig asserts no production string literal,
// and no run of literals joined with +, outside the config package has one of
// caProblemWords: a text of a CA file that cannot be read comes from
// config.CAFileError. A wording split by a variable is not seen, and the plain
// words are refused for any text (see caProblemWords).
func TestNoCAFileTextIsWrittenOutsideConfig(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	for i, f := range tree.files {
		for _, o := range caProblemLiterals(tree.fset, tree.paths[i], f) {
			t.Error(o)
		}
	}
}

// TestCAProblemLiteralFixtures asserts the scan refuses a literal with one of
// caProblemWords, alone, inside a longer text or split over literals joined
// with +, and accepts other text, a split text with a variable in the middle
// of a wording, and the config package.
func TestCAProblemLiteralFixtures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, src string
		reject          bool
	}{
		{"does not exist", "internal/x/a.go", "package p; var s = \"the file does not exist\"", true},
		{"cannot be read, in a longer text", "internal/x/a.go", "package p; var s = \"a; the file cannot be read; b\"", true},
		{"reading the variable", "internal/x/a.go", "package p; var s = \"reading RANCHER_CLI_CACERT: \"", true},
		{"reading the flag", "internal/x/a.go", "package p; var s = \"reading --cacert: \"", true},
		{"reading a profile's CA", "internal/x/a.go", "package p; var s = \"reading the CA saved for profile \"", true},
		{"split over two literals", "internal/x/a.go", "package p; var s = \"reading \" + \"--cacert: the file \" + \"does not exist\"", true},
		{"split inside parentheses", "internal/x/a.go", "package p; var s = \"x\" + (\"the file \" + \"cannot be read\")", true},
		{"split in a call", "internal/x/a.go", "package p; func f(n string) string { return g(\"reading RANCHER_\" + \"CLI_CACERT: \" + n) }; func g(string) string { return \"\" }", true},
		{"a variable in the middle of a wording", "internal/x/a.go", "package p; var n = \"x\"; var s = \"the file \" + n + \"does not exist\"", false},
		{"other text", "internal/x/a.go", "package p; var s = \"the cache cannot be read\"", false},
		{"the config package", "internal/config/a.go", "package p; var s = \"the file does not exist\"", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, tc.path, tc.src, parser.AllErrors)
			require.NoError(t, err)
			got := caProblemLiterals(fset, tc.path, f)
			assert.Equal(t, tc.reject, len(got) > 0, "%v", got)
		})
	}
}

// caNamePattern matches an identifier for a CA: ca, CA, caPath, caFile,
// serverCA, CAFile, cacert, CACert, and not cache, capacity or scale.
var caNamePattern = regexp.MustCompile("(?i:cacert)|^(?i:ca)$|^ca[A-Z_0-9]|[a-z0-9]CA([A-Z_0-9]|$)|^CA")

// fileOpenNames are the names of the calls that open a file by path.
var fileOpenNames = []string{"ReadFile", "Open", "OpenFile"}

// caHandReads returns one message per call of ReadFile, Open or OpenFile in f
// whose argument, or whose enclosing function (a declaration, or the function
// literal that is the value of a package-level variable, with the variable
// names) or one of its parameters, has a name that caNamePattern matches: a
// read of a CA file by hand, which can show the path. Files of the config
// package, which read the CA, are not scanned.
func caHandReads(fset *token.FileSet, path string, f *ast.File) []string {
	if strings.HasPrefix(path, "internal/config/") {
		return nil
	}
	var out []string
	scan := func(body ast.Node, enclosing []string, in string) {
		ast.Inspect(body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !slices.Contains(fileOpenNames, sel.Sel.Name) {
				return true
			}
			names := slices.Clone(enclosing)
			for _, arg := range call.Args {
				ast.Inspect(arg, func(m ast.Node) bool {
					if id, ok := m.(*ast.Ident); ok {
						names = append(names, id.Name)
					}
					return true
				})
			}
			if slices.ContainsFunc(names, caNamePattern.MatchString) {
				out = append(out, fset.Position(call.Pos()).String()+": "+sel.Sel.Name+" in "+in+" reads a CA file by hand: read it with config.ResolveCAFrom, which gives no path")
			}
			return true
		})
	}
	paramNames := func(ft *ast.FuncType) []string {
		var names []string
		for _, field := range ft.Params.List {
			for _, name := range field.Names {
				names = append(names, name.Name)
			}
		}
		return names
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			scan(d.Body, append([]string{d.Name.Name}, paramNames(d.Type)...), d.Name.Name)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				var declared []string
				for _, name := range vs.Names {
					declared = append(declared, name.Name)
				}
				for _, value := range vs.Values {
					if lit, ok := value.(*ast.FuncLit); ok {
						scan(lit.Body, slices.Concat(declared, paramNames(lit.Type)), declared[0])
					}
				}
			}
		}
	}
	return out
}

// TestNoCAFileIsReadOutsideConfig asserts that no production function outside
// the config package opens a file with a CA name: the argument of the call, or
// the function or one of its parameters, has a name for a CA (caNamePattern).
// A read of a CA file goes through config.ResolveCAFrom, whose error has no
// path. The scan sees names only: a CA path in a variable and a function with
// no CA name is not seen.
func TestNoCAFileIsReadOutsideConfig(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	for i, f := range tree.files {
		for _, o := range caHandReads(tree.fset, tree.paths[i], f) {
			t.Error(o)
		}
	}
}

// TestCAHandReadFixtures asserts the scan refuses a read of a file by a
// function, a parameter or an argument with a CA name, and accepts other
// reads and the config package.
func TestCAHandReadFixtures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, src string
		reject          bool
	}{
		{"a function with a CA name", "internal/x/a.go", "package p; import \"os\"; func readCAByHand(p string) error { _, err := os.ReadFile(p); return err }", true},
		{"an argument with a CA name", "internal/x/a.go", "package p; import \"os\"; func f(caPath string) error { _, err := os.ReadFile(caPath); return err }", true},
		{"a field of an argument", "internal/x/a.go", "package p; import \"os\"; type e struct{ CA string }; func f(x e) error { _, err := os.ReadFile(x.CA); return err }", true},
		{"Open with cacert", "internal/x/a.go", "package p; import \"os\"; func f(cacert string) error { h, err := os.Open(cacert); _ = h; return err }", true},
		{"OpenFile with a local CA name", "internal/x/a.go", "package p; import \"os\"; func f() error { serverCA := \"x\"; h, err := os.OpenFile(serverCA, 0, 0); _ = h; return err }", true},
		{"a parameter with a CA name, read by another name", "internal/x/a.go", "package p; import \"os\"; func f(p, caFile string) error { _, err := os.ReadFile(p); _ = caFile; return err }", true},
		{"a function literal at package level with a CA name", "internal/x/a.go", "package p; import \"os\"; var readServerCA = func(p string) error { _, err := os.ReadFile(p); return err }", true},
		{"a closure in a function with a CA name", "internal/x/a.go", "package p; import \"os\"; func loadCA(p string) { g := func() { _, _ = os.ReadFile(p) }; g() }", true},
		{"a cache file", "internal/x/a.go", "package p; import \"os\"; func f(cachePath string) error { _, err := os.ReadFile(cachePath); return err }", false},
		{"a function with ca inside a word", "internal/x/a.go", "package p; import \"os\"; func scale(capacity string) error { _, err := os.Open(capacity); return err }", false},
		{"another call with a CA name", "internal/x/a.go", "package p; func f(caPath string) string { return caPath }", false},
		{"the config package", "internal/config/a.go", "package p; import \"os\"; func readCA(p string) error { _, err := os.ReadFile(p); return err }", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, tc.path, tc.src, parser.AllErrors)
			require.NoError(t, err)
			got := caHandReads(fset, tc.path, f)
			assert.Equal(t, tc.reject, len(got) > 0, "%v", got)
		})
	}
}
