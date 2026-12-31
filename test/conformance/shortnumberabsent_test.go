package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shortNumberHelper is the name of the test helper that removes the port
// of a server address from a text. A text that is a plain call of a
// function of that name that the package declares holds no random port, so
// a short number can be checked absent from it.
const shortNumberHelper = "withoutPorts"

// shortNumberKey names one allowed call: the file, the enclosing function
// and the decoded needle. A line number would go stale with every edit.
type shortNumberKey struct {
	file, function, needle string
}

// shortNumberAllowlist holds the calls whose text cannot hold a random
// number, each with the reason. A row that matches no call fails the test.
var shortNumberAllowlist = map[shortNumberKey]string{
	{"credhelper/checkserverurl_test.go", "TestRawAtReasonText", "1234"}:                                                   "the text is the refusal of a constant URL: fixed words, no server address, port, time or generated id",
	{"internal/commands/register/register_test.go", "TestCanonicalizeServerURLRefusesAnAtSignAfterTheHost", "1234"}:        "the message and hint are built from constant URLs and fixed words: no server runs, and no time or generated id is in them",
	{"internal/config/serverurl_test.go", "TestServerURLOriginTexts", "1234"}:                                              "the text is built from constant origins and a constant reason: no server address, port, time or generated id",
	{"internal/config/serverurl_test.go", "TestRefusalWithoutRepairIsTheFirstClauseOfText", "1234"}:                        "the text is built from constant origins and a constant reason: no server address, port, time or generated id",
	{"internal/config/serverurl_test.go", "TestRecordServerIdentity", "1234"}:                                              "the identity is computed from constant URLs: no server address, port, time or generated id",
	{"internal/engine/oidcclient/waitwatch_test.go", "TestOIDCVerbWaitAnErrorAfterTheDeadlineIsNotTheLastError", "500"}:    "the clients are fakes in a synctest bubble: no listener, and the message holds fixed words and the durations of the fake clock",
	{"internal/engine/provisioning/cloudcredread_test.go", "TestTheCredentialReaderRefusesAValue", "12345"}:                "the responses come from a function, not a listener: the error holds fixed words and constant paths",
	{"internal/engine/provisioning/cloudcredfields/steve_test.go", "TestDecodeSteveSecretAcceptsOnlyEmptyValues", "12345"}: "the error comes from decoding a constant body: fixed words, no server address, port, time or generated id",
	{"internal/token/entryunusableurl_test.go", "TestEntryOnOtherServerErrorNamesTheRefusalOfAnUnusableURL", "1234"}:       "the message is built from an in-memory configuration with constant URLs: no server runs",
	{"internal/token/retiremisread_test.go", "TestRetireKeepsARecordStoredForAnEntryThatHeldAnAtSignAfterTheHost", "1234"}: "the warning holds fixed words, a token name from a counter and a fixed uid: neither the address of the test server nor a time is in it",
}

// shortNumberFinding is one call that checks a short number is absent from
// a text that can hold a random port.
type shortNumberFinding struct {
	file     string
	line     int
	function string
	needle   string
}

// shortNumberResult is what a scan found: the findings, the allowlist rows
// that matched no call, and the counts the floors read.
type shortNumberResult struct {
	findings     []shortNumberFinding
	staleRows    []shortNumberKey
	calls        int
	digitNeedles int
}

// shortNumberCallNames are the testify functions, and the methods of an
// assertion object, that assert a text lacks a substring or a match. The
// value is true for the Regexp names, which take the pattern before the
// text; the Contains names take the text before the needle. A function
// takes the test first; a method of an assertion object does not.
var shortNumberCallNames = map[string]bool{
	"NotContains": false, "NotContainsf": false,
	"NotRegexp": true, "NotRegexpf": true,
}

// shortNumberTestifyPackages are the import paths of the testify packages
// whose functions take the test first.
var shortNumberTestifyPackages = []string{
	"github.com/stretchr/testify/assert",
	"github.com/stretchr/testify/require",
}

// scanShortNumbers parses the _test.go sources (path to source text) and
// reports every call that asserts a needle of 3 or more digits is absent
// from a text that is not the result of the shortNumberHelper.
//
// A needle is flagged when its decoded value has no ASCII letter and holds
// a run of 3 or more digits: a port cannot match a value that holds a
// letter. A pattern of NotRegexp is flagged when it holds a run of 3 or more
// digits that is not written directly as \b<digits>\b with no quantifier
// after the closing \b.
//
// A call of one of the names of shortNumberCallNames is a testify function
// when its receiver is the name a file imports the testify assert or require
// package with, and a method of an assertion object for any other receiver.
// Without type information a method of another type with one of these names
// is read the same way; one that is flagged gets an allowlist row.
//
// The needle is resolved from a string literal, a concatenation of
// literals, a constant or variable with such a value, a regexp.MustCompile
// of one, and a loop variable that ranges over a []string literal or a
// variable of one. A name resolves to the nearest declaration before the
// call in the enclosing blocks, then in the package; the package and its
// external test package are kept apart. The scan visits every declaration
// of a file, the initializers of package variables included.
//
// The scan guards against a short number asserted by accident, not against
// a deliberate evasion. Known limits: a needle built by a call such as
// strconv.Itoa, taken from a field of a table row or declared in another
// package is not resolved; a pattern that a helper receives as a parameter is
// not followed to its callers; a Contains check written as assert.False(t,
// strings.Contains(...)) is not read; an assertion object that shadows its
// own import name (check := check.NotContains(...)) is not read as the
// package; assignments to a package variable are read in source order, so
// one in a test changes what a later test reads; and a local type named
// withoutPorts is read as the helper.
func scanShortNumbers(sources map[string]string, allow map[shortNumberKey]string) (shortNumberResult, error) {
	var res shortNumberResult
	fset := token.NewFileSet()
	type unit struct {
		files []string
		scope *bindingScope
		funcs map[string]bool
	}
	files := map[string]*ast.File{}
	units := map[string]*unit{}
	for _, p := range slices.Sorted(maps.Keys(sources)) {
		f, err := parser.ParseFile(fset, p, sources[p], parser.SkipObjectResolution)
		if err != nil {
			return res, err
		}
		files[p] = f
		key := path.Dir(p) + "\x00" + f.Name.Name
		u := units[key]
		if u == nil {
			u = &unit{scope: newBindingScope(nil), funcs: map[string]bool{}}
			units[key] = u
		}
		u.files = append(u.files, p)
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				bindValueSpecs(d, u.scope)
			case *ast.FuncDecl:
				if d.Recv == nil {
					u.funcs[d.Name.Name] = true
				}
			}
		}
	}
	used := map[shortNumberKey]bool{}
	for _, key := range slices.Sorted(maps.Keys(units)) {
		u := units[key]
		for _, p := range u.files {
			w := &shortNumberWalk{
				fset: fset, file: p, allow: allow, used: used, res: &res,
				pkg: u.scope, scope: u.scope, funcs: u.funcs,
				aliases: testifyImportNames(files[p]),
			}
			w.run(files[p])
		}
	}
	for key := range allow {
		if !used[key] {
			res.staleRows = append(res.staleRows, key)
		}
	}
	slices.SortFunc(res.staleRows, func(a, b shortNumberKey) int {
		return strings.Compare(a.file+"\x00"+a.function+"\x00"+a.needle, b.file+"\x00"+b.function+"\x00"+b.needle)
	})
	return res, nil
}

// testifyImportNames returns the names a file gives the testify assert and
// require packages.
func testifyImportNames(f *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !slices.Contains(shortNumberTestifyPackages, p) {
			continue
		}
		name := path.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name != "_" && name != "." {
			names[name] = true
		}
	}
	return names
}

// valueExpr is an expression and the scope its names are read in.
type valueExpr struct {
	expr  ast.Expr
	scope *bindingScope
}

// binding is what a name holds: the expressions it is declared or assigned
// with, or the expression a loop variable ranges over. A name with neither
// (a parameter, or a value of a call with several results) holds nothing
// the scan can read.
type binding struct {
	values  []valueExpr
	ranging *valueExpr
}

// bindingScope is one block of names, with the block around it.
type bindingScope struct {
	parent *bindingScope
	names  map[string]*binding
}

func newBindingScope(parent *bindingScope) *bindingScope {
	return &bindingScope{parent: parent, names: map[string]*binding{}}
}

// lookup returns the binding of name in the nearest block that declares it,
// and that block.
func (s *bindingScope) lookup(name string) (*binding, *bindingScope) {
	for ; s != nil; s = s.parent {
		if b, ok := s.names[name]; ok {
			return b, s
		}
	}
	return nil, nil
}

// bindValueSpecs binds the names of a const or var declaration.
func bindValueSpecs(g *ast.GenDecl, scope *bindingScope) {
	if g.Tok != token.CONST && g.Tok != token.VAR {
		return
	}
	for _, spec := range g.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range vs.Names {
			b := &binding{}
			if len(vs.Names) == len(vs.Values) {
				b.values = []valueExpr{{vs.Values[i], scope}}
			}
			if name.Name != "_" {
				scope.names[name.Name] = b
			}
		}
	}
}

// shortNumberWalk visits the declarations of one file in source order,
// with the blocks around the visited node known.
type shortNumberWalk struct {
	fset    *token.FileSet
	file    string
	allow   map[shortNumberKey]string
	used    map[shortNumberKey]bool
	res     *shortNumberResult
	pkg     *bindingScope
	scope   *bindingScope
	funcs   map[string]bool
	aliases map[string]bool
}

func (w *shortNumberWalk) run(f *ast.File) {
	var stack []ast.Node
	var opened []bool
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			last := len(stack) - 1
			if opened[last] {
				w.scope = w.scope.parent
			}
			stack, opened = stack[:last], opened[:last]
			return true
		}
		stack = append(stack, n)
		opened = append(opened, w.enter(n, stack))
		return true
	})
}

// enter binds the names n declares, checks n when it is a call, and
// reports whether n opens a block.
func (w *shortNumberWalk) enter(n ast.Node, stack []ast.Node) bool {
	switch n := n.(type) {
	case *ast.FuncDecl:
		w.scope = newBindingScope(w.scope)
		w.bindFields(n.Recv)
		w.bindFields(n.Type.Params)
		w.bindFields(n.Type.Results)
		return true
	case *ast.FuncLit:
		w.scope = newBindingScope(w.scope)
		w.bindFields(n.Type.Params)
		w.bindFields(n.Type.Results)
		return true
	case *ast.RangeStmt:
		outer := w.scope
		w.scope = newBindingScope(outer)
		if n.Tok == token.DEFINE {
			w.bindOpaque(n.Key)
			if v, ok := n.Value.(*ast.Ident); ok && v.Name != "_" {
				w.scope.names[v.Name] = &binding{ranging: &valueExpr{n.X, outer}}
			}
		}
		return true
	case *ast.BlockStmt, *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.CaseClause, *ast.CommClause:
		w.scope = newBindingScope(w.scope)
		return true
	case *ast.AssignStmt:
		w.assign(n)
	case *ast.DeclStmt:
		if g, ok := n.Decl.(*ast.GenDecl); ok {
			bindValueSpecs(g, w.scope)
		}
	case *ast.CallExpr:
		w.check(n, stack)
	}
	return false
}

func (w *shortNumberWalk) bindFields(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		for _, name := range field.Names {
			w.bindOpaque(name)
		}
	}
}

func (w *shortNumberWalk) bindOpaque(e ast.Expr) {
	if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
		w.scope.names[id.Name] = &binding{}
	}
}

// assign binds the names a := statement declares, and adds the value of a
// plain assignment to the name it assigns.
func (w *shortNumberWalk) assign(n *ast.AssignStmt) {
	if n.Tok != token.DEFINE && n.Tok != token.ASSIGN {
		return
	}
	for i, l := range n.Lhs {
		id, ok := l.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		var value []valueExpr
		if len(n.Lhs) == len(n.Rhs) {
			value = []valueExpr{{n.Rhs[i], w.scope}}
		}
		if n.Tok == token.DEFINE {
			w.scope.names[id.Name] = &binding{values: value}
		} else if b, _ := w.scope.lookup(id.Name); b != nil {
			b.values = append(b.values, value...)
		}
	}
}

// check checks one call when it is a NotContains or NotRegexp call.
func (w *shortNumberWalk) check(call *ast.CallExpr, stack []ast.Node) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	isRegexp, named := shortNumberCallNames[sel.Sel.Name]
	if !named {
		return
	}
	args := call.Args
	if id, ok := sel.X.(*ast.Ident); ok && w.aliases[id.Name] && len(args) > 0 {
		if _, in := w.scope.lookup(id.Name); in == nil || in == w.pkg {
			args = args[1:]
		}
	}
	if len(args) < 2 {
		return
	}
	needle, text := args[1], args[0]
	if isRegexp {
		needle, text = args[0], args[1]
	}
	w.res.calls++
	values, ok := w.values(needle, w.scope, 0)
	if !ok {
		return
	}
	if slices.ContainsFunc(values, func(v string) bool { return hasDigitRun(v, 3) }) {
		w.res.digitNeedles++
	}
	function := shortNumberFunction(stack)
	if w.callsHelper(text) {
		return
	}
	for _, v := range values {
		flagged := flagsContainsNeedle(v)
		if isRegexp {
			flagged = flagsRegexpPattern(v)
		}
		if !flagged {
			continue
		}
		key := shortNumberKey{file: w.file, function: function, needle: v}
		if _, ok := w.allow[key]; ok {
			w.used[key] = true
			continue
		}
		w.res.findings = append(w.res.findings, shortNumberFinding{file: w.file, line: w.fset.Position(call.Pos()).Line, function: function, needle: v})
	}
}

// shortNumberFunction names the function a node of stack is in: the name of
// its declaration, or "var NAME" for the initializer of a package variable,
// NAME being the name that the initializer is paired with.
func shortNumberFunction(stack []ast.Node) string {
	for _, n := range stack {
		if d, ok := n.(*ast.FuncDecl); ok {
			return d.Name.Name
		}
	}
	for i, n := range stack {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || len(spec.Names) == 0 {
			continue
		}
		name := spec.Names[0].Name
		if i+1 < len(stack) && len(spec.Names) == len(spec.Values) {
			for k, v := range spec.Values {
				if ast.Node(v) == stack[i+1] {
					name = spec.Names[k].Name
				}
			}
		}
		return "var " + name
	}
	return ""
}

// callsHelper reports whether e is a plain call of the helper that the
// package declares, and the call is not of a local name of the same spelling.
func (w *shortNumberWalk) callsHelper(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok || id.Name != shortNumberHelper || !w.funcs[id.Name] {
		return false
	}
	_, in := w.scope.lookup(id.Name)
	return in == nil || in == w.pkg
}

// values resolves e, read in scope, to the string values it can have, and
// reports whether it did.
func (w *shortNumberWalk) values(e ast.Expr, scope *bindingScope, depth int) ([]string, bool) {
	if depth > 8 {
		return nil, false
	}
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return nil, false
		}
		v, err := strconv.Unquote(e.Value)
		return []string{v}, err == nil
	case *ast.ParenExpr:
		return w.values(e.X, scope, depth+1)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return nil, false
		}
		left, ok := w.values(e.X, scope, depth+1)
		if !ok {
			return nil, false
		}
		right, ok := w.values(e.Y, scope, depth+1)
		if !ok {
			return nil, false
		}
		var out []string
		for _, l := range left {
			for _, r := range right {
				out = append(out, l+r)
			}
		}
		return out, true
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && len(e.Args) == 1 {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "regexp" && strings.HasPrefix(sel.Sel.Name, "MustCompile") {
				return w.values(e.Args[0], scope, depth+1)
			}
		}
	case *ast.Ident:
		b, _ := scope.lookup(e.Name)
		if b == nil {
			return nil, false
		}
		if b.ranging != nil {
			return w.elements(b.ranging.expr, b.ranging.scope, depth+1)
		}
		var out []string
		for _, v := range b.values {
			if got, ok := w.values(v.expr, v.scope, depth+1); ok {
				out = append(out, got...)
			}
		}
		return out, len(out) > 0
	}
	return nil, false
}

// elements resolves e, a []string literal or a variable of one, to the
// values of its elements.
func (w *shortNumberWalk) elements(e ast.Expr, scope *bindingScope, depth int) ([]string, bool) {
	if depth > 8 {
		return nil, false
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		return w.elements(e.X, scope, depth+1)
	case *ast.CompositeLit:
		var out []string
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				elt = kv.Value
			}
			if v, ok := w.values(elt, scope, depth+1); ok {
				out = append(out, v...)
			}
		}
		return out, len(out) > 0
	case *ast.Ident:
		b, _ := scope.lookup(e.Name)
		if b == nil {
			return nil, false
		}
		var out []string
		for _, v := range b.values {
			if got, ok := w.elements(v.expr, v.scope, depth+1); ok {
				out = append(out, got...)
			}
		}
		return out, len(out) > 0
	}
	return nil, false
}

// hasDigitRun reports whether s holds a run of n or more ASCII digits.
func hasDigitRun(s string, n int) bool {
	run := 0
	for i := range len(s) {
		if s[i] >= '0' && s[i] <= '9' {
			run++
			if run >= n {
				return true
			}
			continue
		}
		run = 0
	}
	return false
}

// flagsContainsNeedle reports whether a needle of NotContains can match a
// random port: it has a run of 3 or more digits and no ASCII letter.
func flagsContainsNeedle(v string) bool {
	if !hasDigitRun(v, 3) {
		return false
	}
	for i := range len(v) {
		if c := v[i] | 0x20; c >= 'a' && c <= 'z' {
			return false
		}
	}
	return true
}

// flagsRegexpPattern reports whether a pattern of NotRegexp holds a run of
// 3 or more digits that is not written directly as \b<digits>\b with no
// quantifier (?, *, + or {) after the closing \b. The text is read, not the
// parsed pattern: a run that a quantifier repeats, or that a group splits,
// cannot be bounded by reading its syntax tree without much more code.
func flagsRegexpPattern(p string) bool {
	for i := 0; i < len(p); {
		if p[i] < '0' || p[i] > '9' {
			i++
			continue
		}
		j := i
		for j < len(p) && p[j] >= '0' && p[j] <= '9' {
			j++
		}
		if j-i >= 3 {
			bounded := i >= 2 && p[i-2:i] == `\b` && strings.HasPrefix(p[j:], `\b`)
			if bounded && j+2 < len(p) && strings.IndexByte("?*+{", p[j+2]) >= 0 {
				bounded = false
			}
			if !bounded {
				return true
			}
		}
		i = j
	}
	return false
}

// shortNumberFloorProblems lists the floors a scan misses: it must visit
// more than 500 calls and find a needle that holds digits. The floors help
// catch an incomplete scan, for example when the file list or the reading of a
// call breaks; a scan above them can still miss a call.
func shortNumberFloorProblems(res shortNumberResult) []string {
	var problems []string
	if res.calls <= 500 {
		problems = append(problems, "the scan visits "+strconv.Itoa(res.calls)+" NotContains and NotRegexp calls; it must visit more than 500")
	}
	if res.digitNeedles == 0 {
		problems = append(problems, "the scan finds no needle that holds digits")
	}
	return problems
}

// testSources lists every _test.go file outside testdata as a map from its
// slash path to its text.
func testSources(t *testing.T) map[string]string {
	t.Helper()
	files, err := repositoryFiles()
	require.NoError(t, err)
	sources := map[string]string{}
	for _, p := range files {
		if !strings.HasSuffix(p, "_test.go") || inTestdata(p) {
			continue
		}
		data, err := os.ReadFile(p)
		require.NoError(t, err)
		sources[p] = string(data)
	}
	return sources
}

// TestNoTestChecksAShortNumberAbsentFromRandomText asserts that no test
// asserts a number of 3 or more digits is absent from a text that can hold
// the random port of a test server. A port that holds the digits makes the
// test fail by chance. Check the decoded field the number is in, match the
// number as a whole token, or pass the text through withoutPorts; a call
// whose text holds no random number goes in shortNumberAllowlist.
func TestNoTestChecksAShortNumberAbsentFromRandomText(t *testing.T) {
	t.Parallel()
	res, err := scanShortNumbers(testSources(t), shortNumberAllowlist)
	require.NoError(t, err)
	for _, problem := range shortNumberFloorProblems(res) {
		t.Error(problem)
	}
	for _, f := range res.findings {
		t.Errorf("%s:%d: %s asserts %q is absent from a text that can hold a random port; check the decoded field, match a whole token or pass the text through %s", f.file, f.line, f.function, f.needle, shortNumberHelper)
	}
	for _, k := range res.staleRows {
		t.Errorf("shortNumberAllowlist row matches no call: %s %s %q", k.file, k.function, k.needle)
	}
}

// shortNumberFixtureHead is the start of a fixture source: the package and
// the testify imports.
const shortNumberFixtureHead = "package p\n\nimport (\n\t\"github.com/stretchr/testify/assert\"\n\t\"github.com/stretchr/testify/require\"\n)\n\n"

// shortNumberFixtureHelper declares the helper in a fixture package.
const shortNumberFixtureHelper = "func withoutPorts(s string) string { return s }\n"

// TestShortNumberScanFlagsTheRightCalls asserts what the scan flags and
// what it lets pass, over fixture sources.
func TestShortNumberScanFlagsTheRightCalls(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name    string
		head    string
		body    string
		decls   string
		allow   map[shortNumberKey]string
		flagged []string
		stale   int
	}{
		{name: "a bare number", body: `assert.NotContains(t, got, "418")`, flagged: []string{"418"}},
		{name: "an escaped number", body: `assert.NotContains(t, got, "\x34\x31\x38")`, flagged: []string{"418"}},
		{name: "a raw string number", body: "assert.NotContains(t, got, `418`)", flagged: []string{"418"}},
		{name: "the helper", body: `assert.NotContains(t, withoutPorts(got), "418")`, decls: shortNumberFixtureHelper},
		{name: "the helper is not declared in the package", body: `assert.NotContains(t, withoutPorts(got), "418")`, flagged: []string{"418"}},
		{name: "a helper of another package", body: `assert.NotContains(t, testtext.withoutPorts(got), "418")`, decls: shortNumberFixtureHelper, flagged: []string{"418"}},
		{name: "a method named like the helper", body: `assert.NotContains(t, x.withoutPorts(got), "418")`, decls: shortNumberFixtureHelper, flagged: []string{"418"}},
		{name: "a local function named like the helper", body: "withoutPorts := func(s string) string { return s }\n\tassert.NotContains(t, withoutPorts(got), \"418\")", decls: shortNumberFixtureHelper, flagged: []string{"418"}},
		{name: "a helper that is not the text itself", body: `assert.NotContains(t, strings.ToLower(withoutPorts(got)), "418")`, decls: shortNumberFixtureHelper, flagged: []string{"418"}},
		{name: "a marker with a letter", body: `assert.NotContains(t, got, "token-marker-123")`},
		{name: "a number with a word", body: `assert.NotContains(t, got, "HTTP 418")`},
		{name: "a short run", body: `assert.NotContains(t, got, "42")`},
		{name: "a ranged literal", body: "for _, part := range []string{\"admin\", \"1234\"} {\n\t\tassert.NotContains(t, got, part)\n\t}", flagged: []string{"1234"}},
		{name: "a ranged named variable", body: "parts := []string{\"admin\", \"1234\"}\n\tfor _, part := range parts {\n\t\tassert.NotContains(t, got, part)\n\t}", flagged: []string{"1234"}},
		{name: "a ranged package variable", body: "for _, part := range fixtureParts {\n\t\tassert.NotContains(t, got, part)\n\t}", decls: "var fixtureParts = []string{\"1234\"}", flagged: []string{"1234"}},
		{name: "a ranged helper", body: "for _, part := range []string{\"1234\"} {\n\t\tassert.NotContains(t, withoutPorts(got), part)\n\t}", decls: shortNumberFixtureHelper},
		{name: "a constant", body: "const needle = \"418\"\n\tassert.NotContains(t, got, needle)", flagged: []string{"418"}},
		{name: "a package constant", body: "assert.NotContains(t, got, fixtureStatus)", decls: "const fixtureStatus = \"4\" + \"18\"", flagged: []string{"418"}},
		{name: "a concatenation", body: `assert.NotContains(t, got, "4"+"18")`, flagged: []string{"418"}},
		{name: "an inner block does not decide an outer call", body: "needle := \"HTTP 418\"\n\t{\n\t\tneedle := \"418\"\n\t\t_ = needle\n\t}\n\tassert.NotContains(t, got, needle)"},
		{name: "an outer call is not decided by an inner block", body: "needle := \"418\"\n\t{\n\t\tneedle := \"HTTP 418\"\n\t\tassert.NotContains(t, got, needle)\n\t}\n\tassert.NotContains(t, got, needle)", flagged: []string{"418"}},
		{name: "a parameter hides a package constant", body: "func(needle string) {\n\t\tassert.NotContains(t, got, needle)\n\t}(\"x\")", decls: "const needle = \"418\""},
		{name: "a name declared after the call", body: "assert.NotContains(t, got, needle)\n\tneedle := \"418\"\n\t_ = needle"},
		{name: "a package level function value", decls: "var check = func(t *testing.T, got string) {\n\tassert.NotContains(t, got, \"418\")\n}", flagged: []string{"418"}},
		{name: "a range expression", body: "for range func() []string {\n\t\tassert.NotContains(t, got, \"418\")\n\t\treturn nil\n\t}() {\n\t}", flagged: []string{"418"}},
		{name: "the second of two package function values", decls: "var safe, unsafe = func(t *testing.T, got string) {}, func(t *testing.T, got string) {\n\tassert.NotContains(t, got, \"418\")\n}", allow: map[shortNumberKey]string{{"p/a_test.go", "var safe", "418"}: "reason"}, flagged: []string{"418"}, stale: 1},
		{name: "the allowed one of two package function values", decls: "var safe, unsafe = func(t *testing.T, got string) {}, func(t *testing.T, got string) {\n\tassert.NotContains(t, got, \"418\")\n}", allow: map[shortNumberKey]string{{"p/a_test.go", "var unsafe", "418"}: "reason"}},
		{name: "a local function value stays under its test", body: "var check = func() {\n\t\tassert.NotContains(t, got, \"418\")\n\t}\n\tcheck()", allow: map[shortNumberKey]string{{"p/a_test.go", "TestA", "418"}: "reason"}},
		{name: "a local function value is not keyed as a package variable", body: "var check = func() {\n\t\tassert.NotContains(t, got, \"418\")\n\t}\n\tcheck()", allow: map[shortNumberKey]string{{"p/a_test.go", "var check", "418"}: "reason"}, flagged: []string{"418"}, stale: 1},
		{name: "a package level function value with a range", decls: "var check = func(t *testing.T, got string) {\n\tfor _, part := range []string{\"1234\"} {\n\t\tassert.NotContains(t, got, part)\n\t}\n}", flagged: []string{"1234"}},
		{name: "a pattern with a bare number", body: `assert.NotRegexp(t, "418", got)`, flagged: []string{"418"}},
		{name: "a pattern with a bounded number", body: "assert.NotRegexp(t, `\\b418\\b`, got)"},
		{name: "a pattern with a bounded number in a group", body: "assert.NotRegexp(t, `(\\b418\\b)|\\b500\\b`, got)"},
		{name: "a pattern with a number in a group", body: "assert.NotRegexp(t, `\\b(500)\\b`, got)", flagged: []string{`\b(500)\b`}},
		{name: "a pattern with a repeated number", body: "assert.NotRegexp(t, `418{2}`, got)", flagged: []string{"418{2}"}},
		{name: "a pattern with a repeated bounded number", body: "assert.NotRegexp(t, `\\b418\\b{2}`, got)", flagged: []string{`\b418\b{2}`}},
		{name: "a pattern bounded after the number only", body: "assert.NotRegexp(t, `418\\b`, got)", flagged: []string{`418\b`}},
		{name: "a pattern with a half bounded number", body: "assert.NotRegexp(t, `\\b418`, got)", flagged: []string{`\b418`}},
		{name: "a pattern with an optional boundary", body: "assert.NotRegexp(t, `\\b418\\b?`, got)", flagged: []string{`\b418\b?`}},
		{name: "a pattern with a boundary in one alternative", body: "assert.NotRegexp(t, `\\b418|x`, got)", flagged: []string{`\b418|x`}},
		{name: "a pattern with a number inside a word", body: "assert.NotRegexp(t, `\\badmin:1234\\b`, got)", flagged: []string{`\badmin:1234\b`}},
		{name: "a pattern with a boundary after a word", body: "assert.NotRegexp(t, `admin:\\b1234\\b`, got)"},
		{name: "a compiled pattern", body: "assert.NotRegexp(t, regexp.MustCompile(`418`), got)", flagged: []string{"418"}},
		{name: "a compiled pattern variable", body: "re := regexp.MustCompile(`418`)\n\tassert.NotRegexp(t, re, got)", flagged: []string{"418"}},
		{name: "a compiled pattern package variable", body: "assert.NotRegexp(t, fixturePattern, got)", decls: "var fixturePattern = regexp.MustCompile(`418`)", flagged: []string{"418"}},
		{name: "require", body: `require.NotContains(t, got, "418")`, flagged: []string{"418"}},
		{name: "the f forms", body: "assert.NotContainsf(t, got, \"418\", \"x\")\n\trequire.NotRegexpf(t, \"418\", got, \"x\")", flagged: []string{"418", "418"}},
		{name: "an import alias", head: "package p\n\nimport check \"github.com/stretchr/testify/assert\"\n\n", body: `check.NotContains(t, got, "418")`, flagged: []string{"418"}},
		{name: "an import alias of require", head: "package p\n\nimport req \"github.com/stretchr/testify/require\"\n\n", body: `req.NotRegexp(t, "418", got)`, flagged: []string{"418"}},
		{name: "a method of an assertion object", body: "a := assert.New(t)\n\ta.NotContains(got, \"418\")", flagged: []string{"418"}},
		{name: "a method of an assertion object, f form", body: "a := assert.New(t)\n\ta.NotRegexpf(\"418\", got, \"x\")", flagged: []string{"418"}},
		{name: "an assertion object named like the package", body: "assert := assert.New(t)\n\tassert.NotContains(got, \"418\")", flagged: []string{"418"}},
		{name: "an unresolved needle", body: `assert.NotContains(t, got, strconv.Itoa(418))`},
		{name: "an allowed call", body: `assert.NotContains(t, got, "418")`, allow: map[shortNumberKey]string{{"p/a_test.go", "TestA", "418"}: "reason"}},
		{name: "an allowed call of a package variable", decls: "var check = func(t *testing.T, got string) {\n\tassert.NotContains(t, got, \"418\")\n}", allow: map[shortNumberKey]string{{"p/a_test.go", "var check", "418"}: "reason"}},
		{name: "a stale row", body: `assert.NotContains(t, got, "42")`, allow: map[shortNumberKey]string{{"p/a_test.go", "TestA", "418"}: "reason"}, stale: 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			head := row.head
			if head == "" {
				head = shortNumberFixtureHead
			}
			src := head + "func TestA(t *testing.T) {\n\t" + row.body + "\n}\n\n" + row.decls + "\n"
			res, err := scanShortNumbers(map[string]string{"p/a_test.go": src}, row.allow)
			require.NoError(t, err, src)
			var got []string
			for _, f := range res.findings {
				got = append(got, f.needle)
			}
			assert.Equal(t, row.flagged, got, src)
			assert.Len(t, res.staleRows, row.stale)
		})
	}
}

// TestShortNumberScanReadsAPackageAcrossItsFiles asserts that a constant
// declared in one file resolves in another file of the same package, and
// not in a file of the external test package, or of another directory.
func TestShortNumberScanReadsAPackageAcrossItsFiles(t *testing.T) {
	t.Parallel()
	use := func(pkg string) string {
		return "package " + pkg + "\n\nimport \"github.com/stretchr/testify/assert\"\n\nfunc TestA(t *testing.T) {\n\tassert.NotContains(t, got, needle)\n}\n"
	}
	res, err := scanShortNumbers(map[string]string{
		"p/a_test.go": use("p"),
		"p/b_test.go": "package p\n\nconst needle = \"418\"\n",
		"p/c_test.go": use("p_test"),
		"q/d_test.go": use("p"),
	}, nil)
	require.NoError(t, err)
	require.Len(t, res.findings, 1)
	assert.Equal(t, "p/a_test.go", res.findings[0].file)
	assert.Equal(t, 6, res.findings[0].line)
}

// TestShortNumberScanReportsASourceThatDoesNotParse asserts that a file the
// parser rejects is an error, not a file the scan skips.
func TestShortNumberScanReportsASourceThatDoesNotParse(t *testing.T) {
	t.Parallel()
	_, err := scanShortNumbers(map[string]string{"p/a_test.go": "package p\n\nfunc TestA( {\n"}, nil)
	require.Error(t, err)
}

// TestShortNumberFloors asserts the floors: more than 500 calls, and at
// least one needle that holds digits.
func TestShortNumberFloors(t *testing.T) {
	t.Parallel()
	assert.Empty(t, shortNumberFloorProblems(shortNumberResult{calls: 501, digitNeedles: 1}))
	assert.Len(t, shortNumberFloorProblems(shortNumberResult{calls: 500, digitNeedles: 1}), 1)
	assert.Len(t, shortNumberFloorProblems(shortNumberResult{calls: 501}), 1)
	assert.Len(t, shortNumberFloorProblems(shortNumberResult{}), 2)
}
