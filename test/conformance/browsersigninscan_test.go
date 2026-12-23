package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// browserSignInFlows are the functions that start a browser sign-in: each
// prints a link and waits for a person. Every call of one is behind a check
// that a person can see the link (Prompter.CanShowSignInPage). A sign-in with
// no terminal is then refused before any request that starts it.
var browserSignInFlows = []string{"samlAuth", "oauthAuthCodeAuth", "oauthDeviceCodeAuth"}

const browserSignInCheck = "CanShowSignInPage"

type browserSignInFunc struct {
	// callees maps each name the function calls to one flag per call: true
	// when the call is behind a check, by the rule of visitBrowserSignIn.
	callees map[string][]bool
}

func browserSignInCallName(call *ast.CallExpr) string {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

// browserSignInGuardIf reports whether stmt is the one form that guards a
// flow: if !<x>.CanShowSignInPage() { ...; return ... }, with the negated call
// alone as the condition, no else branch and a body that ends in a return.
func browserSignInGuardIf(stmt *ast.IfStmt) bool {
	if stmt.Init != nil || stmt.Else != nil || len(stmt.Body.List) == 0 {
		return false
	}
	not, ok := ast.Unparen(stmt.Cond).(*ast.UnaryExpr)
	if !ok || not.Op != token.NOT {
		return false
	}
	call, ok := ast.Unparen(not.X).(*ast.CallExpr)
	if !ok || browserSignInCallName(call) != browserSignInCheck {
		return false
	}
	_, ok = stmt.Body.List[len(stmt.Body.List)-1].(*ast.ReturnStmt)
	return ok
}

// visitBrowserSignIn reports each call under n with whether it is behind a
// check: the call is in a statement after a guard (browserSignInGuardIf) in
// the same list of statements or in a list that encloses it. A guard in
// another branch does not count.
func visitBrowserSignIn(n ast.Node, checked bool, rec func(name string, checked bool)) {
	ast.Inspect(n, func(c ast.Node) bool {
		switch c := c.(type) {
		case *ast.BlockStmt:
			visitBrowserSignInList(c.List, checked, rec)
			return false
		case *ast.CaseClause:
			for _, e := range c.List {
				visitBrowserSignIn(e, checked, rec)
			}
			visitBrowserSignInList(c.Body, checked, rec)
			return false
		case *ast.CommClause:
			visitBrowserSignInList(c.Body, checked, rec)
			return false
		case *ast.CallExpr:
			rec(browserSignInCallName(c), checked)
		}
		return true
	})
}

func visitBrowserSignInList(list []ast.Stmt, checked bool, rec func(name string, checked bool)) {
	for _, s := range list {
		if stmt, ok := s.(*ast.IfStmt); ok && browserSignInGuardIf(stmt) {
			visitBrowserSignIn(stmt.Body, checked, rec)
			checked = true
			continue
		}
		visitBrowserSignIn(s, checked, rec)
	}
}

// browserSignInFuncs reads the functions of one Go source: for each, the names
// it calls and whether each call is behind a check. A call is found by bare
// name or as a selector; a method is found by its bare name. A call through a
// function value is not seen.
func browserSignInFuncs(path string, src any, into map[string]*browserSignInFunc) error {
	file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	if err != nil {
		return err
	}
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		fn := into[fd.Name.Name]
		if fn == nil {
			fn = &browserSignInFunc{callees: map[string][]bool{}}
			into[fd.Name.Name] = fn
		}
		visitBrowserSignIn(fd.Body, false, func(name string, checked bool) {
			fn.callees[name] = append(fn.callees[name], checked)
		})
	}
	return nil
}

// browserSignInViolations lists each function that calls a flow with a call
// that is not behind a check and is not reached only through functions whose
// calls of it are behind one.
func browserSignInViolations(funcs map[string]*browserSignInFunc) []string {
	checkedBefore := func(caller, callee string) bool {
		calls := funcs[caller].callees[callee]
		return len(calls) > 0 && !slices.Contains(calls, false)
	}
	var guarded func(name string, visiting map[string]bool) bool
	guarded = func(name string, visiting map[string]bool) bool {
		if visiting[name] {
			return false
		}
		visiting[name] = true
		defer delete(visiting, name)
		callers := 0
		for caller, c := range funcs {
			if caller == name || len(c.callees[name]) == 0 {
				continue
			}
			callers++
			if !checkedBefore(caller, name) && !guarded(caller, visiting) {
				return false
			}
		}
		return callers > 0
	}
	var problems []string
	for name, fn := range funcs {
		for _, flow := range browserSignInFlows {
			if len(fn.callees[flow]) > 0 && !checkedBefore(name, flow) && !guarded(name, map[string]bool{}) {
				problems = append(problems, name)
				break
			}
		}
	}
	slices.Sort(problems)
	return problems
}

// TestEveryBrowserSignInFlowIsBehindTheSignInPageCheck asserts that every
// call of samlAuth, oauthAuthCodeAuth and oauthDeviceCodeAuth in
// internal/token is behind a guard on CanShowSignInPage in the same function
// (see browserSignInGuardIf), or is in a function that is called only from
// calls that are behind one, up the call graph. A call through a helper is
// seen; a helper that one unchecked caller reaches is not guarded.
func TestEveryBrowserSignInFlowIsBehindTheSignInPageCheck(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	funcs := map[string]*browserSignInFunc{}
	for _, path := range files {
		if filepath.ToSlash(filepath.Dir(path)) != "internal/token" || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		require.NoError(t, browserSignInFuncs(path, nil, funcs), path)
	}
	for _, flow := range browserSignInFlows {
		require.NotNil(t, funcs[flow], "%s is no longer in internal/token: update browserSignInFlows", flow)
	}
	assert.Empty(t, browserSignInViolations(funcs), "these functions start a browser sign-in that no check of CanShowSignInPage guards: refuse a sign-in with no terminal before any request that starts it")
}

// TestTheBrowserSignInScanFindsAMissingCheck asserts the rule of
// browserSignInViolations on small sources: a guard before the call, or in
// every caller, guards it; none, a guard after the call, a check that does not
// stop the call, or one caller with no guard does not.
func TestTheBrowserSignInScanFindsAMissingCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"a check before the call", "package p\nfunc f(p P) { if !p.CanShowSignInPage() { return }; samlAuth() }\nfunc samlAuth() {}\n", nil},
		{"no check", "package p\nfunc f() { samlAuth() }\nfunc samlAuth() {}\n", []string{"f"}},
		{"a check after the call", "package p\nfunc f(p P) { samlAuth(); _ = p.CanShowSignInPage() }\nfunc samlAuth() {}\n", []string{"f"}},
		{"a check in another branch", "package p\nfunc f(p P, k int) { if k == 1 { if !p.CanShowSignInPage() { return }; samlAuth() }; if k == 2 { oauthAuthCodeAuth() } }\nfunc samlAuth() {}\nfunc oauthAuthCodeAuth() {}\n", []string{"f"}},
		{"a check in the else branch", "package p\nfunc f(p P) { if p.CanShowSignInPage() { return } else { samlAuth() } }\nfunc samlAuth() {}\n", []string{"f"}},
		{"a helper behind a checking caller", "package p\nfunc f(p P) { if !p.CanShowSignInPage() { return }; h() }\nfunc h() { oauthAuthCodeAuth() }\n", nil},
		{"a helper one unchecked caller reaches", "package p\nfunc f(p P) { if !p.CanShowSignInPage() { return }; h() }\nfunc g() { h() }\nfunc h() { oauthDeviceCodeAuth() }\n", []string{"h"}},
		{"a helper nobody calls", "package p\nfunc h() { oauthDeviceCodeAuth() }\n", []string{"h"}},
		{"a method", "package p\nfunc (c C) f(p P) { if !p.CanShowSignInPage() { return }; samlAuth() }\n", nil},
		{"a guard that returns values", "package p\nfunc f(p P) (int, error) { if !p.CanShowSignInPage() { return 0, e() }; return samlAuth() }\nfunc samlAuth() {}\n", nil},
		{"a check that only runs the flow", "package p\nfunc (c C) f(p P) { if p.CanShowSignInPage() { samlAuth() } }\n", []string{"f"}},
		{"a check whose body does not return", "package p\nfunc f(p P) { if p.CanShowSignInPage() { p.Notice(\"x\") }; samlAuth() }\nfunc samlAuth() {}\n", []string{"f"}},
		{"a negated check whose body does not return", "package p\nfunc f(p P) { if !p.CanShowSignInPage() { p.Notice(\"x\") }; samlAuth() }\nfunc samlAuth() {}\n", []string{"f"}},
		{"a check that is not the condition alone", "package p\nfunc f(p P) { if !p.CanShowSignInPage() && false { return }; samlAuth() }\nfunc samlAuth() {}\n", []string{"f"}},
		{"a guard with an else branch", "package p\nfunc f(p P) { if !p.CanShowSignInPage() { return } else { p.Notice(\"x\") }; samlAuth() }\nfunc samlAuth() {}\n", []string{"f"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			funcs := map[string]*browserSignInFunc{}
			require.NoError(t, browserSignInFuncs("x.go", tc.src, funcs))
			assert.Equal(t, tc.want, browserSignInViolations(funcs))
		})
	}
}

// browserSignInPackages are the import paths of the packages whose commands
// reach a browser sign-in: the two that have one, and internal/cli, which runs
// any command line.
var browserSignInPackages = []string{
	"github.com/rancher/rancher-cli/internal/token",
	"github.com/rancher/rancher-cli/internal/commands/auth",
	"github.com/rancher/rancher-cli/internal/cli",
}

// browserSignInGuardNotNeeded lists, by directory, the packages whose tests
// import a package of browserSignInPackages and call no command that signs in,
// each with its reason.
var browserSignInGuardNotNeeded = map[string]string{
	"cmd/rancher":                   "runs the command line of main with flags and commands that fail before a sign-in, and main as a process whose stdin and stderr are pipes, which a browser sign-in refuses before it opens a page",
	"internal/engine/extres":        "builds the command tree to parse the remedy lines; no command runs",
	"internal/commands/configcmd":   "uses the list of tokens and the default profile commands; no test signs in",
	"internal/engine/kubeconfig":    "uses the stored login types and runs the command tree with every action replaced by a recorder; no command signs in",
	"internal/runtime":              "uses the revocation report types; no test signs in",
	"internal/testrancher":          "uses the paths of the token endpoints; no test signs in",
	"internal/testrancher/fidelity": "uses the paths of the token endpoints; no test signs in",
	"test/conformance":              "reads the source of the packages; no test signs in",
}

// browserSignInTestDirectories are the directories whose tests import a
// package of browserSignInPackages, and those packages themselves, derived
// from the imports of the test files. A package whose tests run the whole
// command tree imports internal/cli and is in the set.
func browserSignInTestDirectories(t *testing.T) []string {
	t.Helper()
	files, err := repositoryFiles()
	require.NoError(t, err)
	dirs := map[string]bool{"internal/token": true, "internal/commands/auth": true, "internal/cli": true}
	for _, path := range files {
		if !strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		require.NoError(t, err, path)
		for _, imp := range file.Imports {
			if slices.Contains(browserSignInPackages, strings.Trim(imp.Path.Value, "\"")) {
				dirs[filepath.ToSlash(filepath.Dir(path))] = true
			}
		}
	}
	out := make([]string, 0, len(dirs))
	for dir := range dirs {
		out = append(out, dir)
	}
	slices.Sort(out)
	return out
}

// browserSignInOpenerSetter is the function that sets the default opener of
// sign-in pages: the argument of signintest.FailOnBrowserOpen.
const browserSignInOpenerSetter = "SetDefaultPageOpenerForTest"

// browserSignInGuardInSource reports whether the TestMain in the Go source
// replaces the default opener of sign-in pages and applies the check it
// returns to the exit code: it assigns signintest.FailOnBrowserOpen with
// token.SetDefaultPageOpenerForTest (the bare name in package token) as its
// argument, and calls the result with two arguments after the call of m.Run.
// found is false when the source has no TestMain.
func browserSignInGuardInSource(path string, src any) (guarded, found bool, err error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	if err != nil {
		return false, false, err
	}
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "TestMain" || fd.Recv != nil || fd.Body == nil {
			continue
		}
		runner := ""
		if params := fd.Type.Params.List; len(params) == 1 && len(params[0].Names) == 1 {
			runner = params[0].Names[0].Name
		}
		finish := ""
		runEnd := token.NoPos
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if len(n.Lhs) != 1 || len(n.Rhs) != 1 {
					return true
				}
				call, ok := n.Rhs[0].(*ast.CallExpr)
				if !ok || browserSignInCallName(call) != "FailOnBrowserOpen" || len(call.Args) != 1 {
					return true
				}
				id, isID := n.Lhs[0].(*ast.Ident)
				if isID && browserSignInCallName(&ast.CallExpr{Fun: call.Args[0]}) == browserSignInOpenerSetter {
					finish = id.Name
				}
			case *ast.CallExpr:
				if sel, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "Run" && len(n.Args) == 0 {
					if id, ok := sel.X.(*ast.Ident); ok && runner != "" && id.Name == runner && runEnd == token.NoPos {
						runEnd = n.End()
					}
				}
			}
			return true
		})
		if finish == "" || runEnd == token.NoPos {
			return false, true, nil
		}
		applied := false
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if ok && browserSignInCallName(call) == finish && len(call.Args) == 2 && call.Pos() > runEnd {
				applied = true
			}
			return true
		})
		return applied, true, nil
	}
	return false, false, nil
}

// browserSignInGuardInTestMain reports whether the TestMain in the test files
// of dir replaces the default opener and applies its check (see
// browserSignInGuardInSource).
func browserSignInGuardInTestMain(t *testing.T, dir string) bool {
	t.Helper()
	files, err := repositoryFiles()
	require.NoError(t, err)
	for _, path := range files {
		if filepath.ToSlash(filepath.Dir(path)) != dir || !strings.HasSuffix(path, "_test.go") {
			continue
		}
		guarded, found, err := browserSignInGuardInSource(path, nil)
		require.NoError(t, err, path)
		if found {
			return guarded
		}
	}
	return false
}

// TestTheTestMainScanFindsAMissingGuard asserts the rule of
// browserSignInGuardInSource on small sources: a TestMain that passes the
// setter and applies the returned check after m.Run is guarded; another
// argument, a check applied before m.Run, a check that is never applied, no
// call of m.Run and no TestMain are not.
func TestTheTestMainScanFindsAMissingGuard(t *testing.T) {
	t.Parallel()
	const head = "package p\nfunc TestMain(m *testing.M) {\n"
	for _, tc := range []struct {
		name, src string
		guarded   bool
		found     bool
	}{
		{"the setter of another package", head + "finish := signintest.FailOnBrowserOpen(token.SetDefaultPageOpenerForTest)\ncode := m.Run()\ncode = finish(code, os.Stderr)\nos.Exit(code)\n}\n", true, true},
		{"the bare setter, in package token", head + "finish := signintest.FailOnBrowserOpen(SetDefaultPageOpenerForTest)\ncode := m.Run()\ncode = finish(code, os.Stderr)\nos.Exit(code)\n}\n", true, true},
		{"another argument", head + "finish := signintest.FailOnBrowserOpen(func(func(string) error) func() { return nil })\ncode := m.Run()\ncode = finish(code, os.Stderr)\nos.Exit(code)\n}\n", false, true},
		{"another setter", head + "finish := signintest.FailOnBrowserOpen(token.SetSAMLTimingForTest)\ncode := m.Run()\ncode = finish(code, os.Stderr)\nos.Exit(code)\n}\n", false, true},
		{"the check applied before m.Run", head + "finish := signintest.FailOnBrowserOpen(token.SetDefaultPageOpenerForTest)\ncode := finish(0, io.Discard)\ncode = m.Run()\nos.Exit(code)\n}\n", false, true},
		{"the check never applied", head + "_ = signintest.FailOnBrowserOpen(token.SetDefaultPageOpenerForTest)\nos.Exit(m.Run())\n}\n", false, true},
		{"the check applied with one argument", head + "finish := signintest.FailOnBrowserOpen(token.SetDefaultPageOpenerForTest)\ncode := m.Run()\ncode = finish(code)\nos.Exit(code)\n}\n", false, true},
		{"no call of m.Run", head + "finish := signintest.FailOnBrowserOpen(token.SetDefaultPageOpenerForTest)\ncode := finish(0, os.Stderr)\nos.Exit(code)\n}\n", false, true},
		{"a Run of another value", head + "finish := signintest.FailOnBrowserOpen(token.SetDefaultPageOpenerForTest)\nr := runner{}\ncode := r.Run()\ncode = finish(code, os.Stderr)\nos.Exit(code)\n}\n", false, true},
		{"no TestMain", "package p\nfunc TestOther(t *testing.T) {}\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guarded, found, err := browserSignInGuardInSource("x_test.go", tc.src)
			require.NoError(t, err)
			assert.Equal(t, tc.guarded, guarded)
			assert.Equal(t, tc.found, found)
		})
	}
}

// TestEveryPackageThatReachesABrowserSignInReplacesTheDefaultOpener asserts
// that the TestMain of each package whose tests import the token package, the
// auth commands package or internal/cli (and of those packages) replaces the default opener of
// sign-in pages and applies the check it returns to the exit code. A test
// that opens a real browser then fails the package. A package that signs in
// through no command is listed in browserSignInGuardNotNeeded with its
// reason.
func TestEveryPackageThatReachesABrowserSignInReplacesTheDefaultOpener(t *testing.T) {
	t.Parallel()
	dirs := browserSignInTestDirectories(t)
	for _, dir := range dirs {
		if reason, ok := browserSignInGuardNotNeeded[dir]; ok {
			assert.NotEmpty(t, reason, dir)
			continue
		}
		assert.True(t, browserSignInGuardInTestMain(t, dir), "the TestMain of %s does not replace the default opener of sign-in pages (signintest.FailOnBrowserOpen) and apply its check to the exit code; list the package in browserSignInGuardNotNeeded when no test of it signs in", dir)
	}
	for dir := range browserSignInGuardNotNeeded {
		assert.Contains(t, dirs, dir, "%s is listed in browserSignInGuardNotNeeded and no test of it imports the token, auth commands or cli package", dir)
	}
	for _, dir := range []string{"internal/token", "internal/cli", "internal/commands/auth", "test/e2e"} {
		assert.Contains(t, dirs, dir, "the sign-in guard has no row for %s", dir)
	}
}

const signInTestHelpers = "github.com/rancher/rancher-cli/internal/token/signintest"

// importsSignInTestHelpers reports whether the Go source imports the package
// that records the pages a test opens.
func importsSignInTestHelpers(path string, src any) (bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
	if err != nil {
		return false, err
	}
	for _, imp := range file.Imports {
		if strings.Trim(imp.Path.Value, "\"") == signInTestHelpers {
			return true, nil
		}
	}
	return false, nil
}

// TestNoProductionPackageImportsTheSignInTestHelpers asserts that only test
// files import the signintest package, which records the pages a test
// opens: no production package carries it.
func TestNoProductionPackageImportsTheSignInTestHelpers(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	checked := 0
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || inTestdata(path) {
			continue
		}
		checked++
		imports, err := importsSignInTestHelpers(path, nil)
		require.NoError(t, err, path)
		assert.False(t, imports, "%s is production code and imports the helpers of the sign-in tests", path)
	}
	assert.Positive(t, checked)
}

// TestTheSignInTestHelpersImportScanFindsAnImport asserts the check of
// TestNoProductionPackageImportsTheSignInTestHelpers on small sources: an
// import, under any name, is found; another import is not.
func TestTheSignInTestHelpersImportScanFindsAnImport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, src string
		want      bool
	}{
		{"an import", "package p\nimport \"" + signInTestHelpers + "\"\n", true},
		{"a named import", "package p\nimport s \"" + signInTestHelpers + "\"\n", true},
		{"a blank import", "package p\nimport _ \"" + signInTestHelpers + "\"\n", true},
		{"another package", "package p\nimport \"github.com/rancher/rancher-cli/internal/token\"\n", false},
		{"no import", "package p\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := importsSignInTestHelpers("x.go", tc.src)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
