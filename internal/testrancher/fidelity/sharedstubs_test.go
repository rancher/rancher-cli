package fidelity

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/testfs"
)

// sharedStubPrefix starts the name of the directory that holds the stub files
// every scenario links to. A run that is killed leaves the directory behind
// under this prefix in the temporary directory.
const sharedStubPrefix = "rancher-cli-fidelity-stubs-"

// dockerVariant is the docker stub a scenario gets. The scenario builder
// chooses it; no test replaces the docker stub with a file of its own.
type dockerVariant int

const (
	// dockerPlain is the stub of the container boot rows.
	dockerPlain dockerVariant = iota
	// dockerHelm is the stub of the helm rows.
	dockerHelm
	// dockerKeep is the wrapper of the keep rows, in front of the helm stub
	// that stays at docker-helm.
	dockerKeep
)

// sharedName is the name of the shared file of the variant.
func (v dockerVariant) sharedName() string {
	switch v {
	case dockerHelm:
		return "docker-helm"
	case dockerKeep:
		return "docker-keep"
	default:
		return "docker"
	}
}

// sharedStubFiles maps the name of every shared file to its script. A stub
// whose bytes are the same in every scenario of its kind is written once per
// test process and linked into each scenario's stub directory.
var sharedStubFiles = map[string]string{
	"xargs":           xargsStubScript,
	"curl":            curlStubScript,
	"go":              goStubScript,
	"sleep":           sleepStubScript,
	"openssl":         opensslStubScript,
	"df":              dfStubScript,
	"memory_pressure": memoryPressureStubScript,
	"docker":          dockerStubScript,
	"docker-helm":     helmDockerStubScript,
	"docker-keep":     keepDockerWrapper,
}

// linkedStubTools are the names every scenario links to the shared file of the
// same name. Docker is linked by variant.
var linkedStubTools = []string{"xargs", "curl", "go", "sleep", "openssl", "df", "memory_pressure"}

// sharedStubsMade is set when the shared directory exists. TestMain checks and
// removes the directory only when a test made it.
var sharedStubsMade atomic.Bool

// sharedStubDirectory writes the shared files once per test process, mode
// 0o555, into a directory of its own under os.TempDir (the file system of
// t.TempDir: a hard link never crosses file systems). Mode 0o555 makes a
// write through a link fail for a user other than root. It returns the
// directory even when a file failed, for TestMain to remove it.
var sharedStubDirectory = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp(os.TempDir(), sharedStubPrefix)
	if err != nil {
		return "", err
	}
	sharedStubsMade.Store(true)
	for name, script := range sharedStubFiles {
		path := filepath.Join(dir, name)
		if err := testfs.WriteExecutableFile(path, []byte(script)); err != nil {
			return dir, err
		}
		if err := os.Chmod(path, 0o555); err != nil {
			return dir, err
		}
	}
	return dir, nil
})

// sharedStubPath returns the path of the shared file of the name.
func sharedStubPath(tb testing.TB, name string) string {
	tb.Helper()
	dir, err := sharedStubDirectory()
	require.NoError(tb, err, "write the shared stub files")
	return filepath.Join(dir, name)
}

// checkSharedFile returns an error when the file of the name in dir no longer
// has mode 0o555 and the bytes of script, which are what a shared file is
// written with.
func checkSharedFile(dir, name, script string) error {
	path := filepath.Join(dir, name)
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("shared stub %s: %w", name, err)
	}
	if info.Mode().Perm() != 0o555 {
		return fmt.Errorf("shared stub %s has mode %o, written with 555", name, info.Mode().Perm())
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("shared stub %s: %w", name, err)
	}
	if !bytes.Equal(got, []byte(script)) {
		return fmt.Errorf("shared stub %s was written to after it was created", name)
	}
	return nil
}

// finishSharedStubs checks that every shared file still has the bytes and the
// mode it was written with, then removes the directory. TestMain calls it after
// the last test, because tests that run in parallel outlive the test that wrote
// the files.
func finishSharedStubs() error {
	if !sharedStubsMade.Load() {
		return nil
	}
	dir, _ := sharedStubDirectory()
	if dir == "" {
		return nil
	}
	var errs []error
	for name, script := range sharedStubFiles {
		if err := checkSharedFile(dir, name, script); err != nil {
			errs = append(errs, err)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// replacedStubRows names the stubs a case may replace on purpose with
// scenario.replaceStub, and why. A replacement of any other name fails the test.
var replacedStubRows = map[string]string{
	"curl":    "a keep case puts a wrapper in front of the curl stub, which stays the shared file under the name curl-next or curl-stub",
	"openssl": "a keep case whose run reaches the certificate name check needs an openssl stub that prints the addresses of the kept pair",
}

// linkStub links the shared file into the scenario's stub directory under
// name. If the link fails, the test fails: a copy would still pass and hide that
// the shared files no longer save time.
func (s *scenario) linkStub(name, shared string) {
	s.t.Helper()
	require.NoError(s.t, os.Link(sharedStubPath(s.t, shared), filepath.Join(s.stubDir, name)))
}

// replaceStub writes a new file of its own as the stub at name: it removes the
// scenario's file first, because a write to a file that is a link to a shared
// file would change the shared file for every scenario. Only a name with a row
// in replacedStubRows may be replaced. A scenario replaces curl once: the
// helpers that wrap curl first move the current curl to curl-next or curl-stub,
// and a second move over curl-stub removes the only name of the shared curl;
// sharedStubProblems reports that.
func (s *scenario) replaceStub(name string, script []byte) {
	s.t.Helper()
	require.Contains(s.t, replacedStubRows, name, "replacing the stub %s needs a row in replacedStubRows", name)
	path := filepath.Join(s.stubDir, name)
	if err := os.Remove(path); err != nil {
		require.ErrorIs(s.t, err, fs.ErrNotExist)
	}
	testfs.WriteExecutable(s.t, path, script)
	s.replaced = append(s.replaced, name)
}

// sharedStubProblems lists the stubs of the scenario that are not the shared
// file they must be: every stubbed tool, xargs, and for a keep scenario
// docker-helm. A name the case replaced with replaceStub is skipped; a replaced
// curl must still have the shared curl at curl-next or curl-stub. It also lists
// each shared file it compares that has changed its mode or its bytes, so the
// first run after a write through a link fails, for root too.
func (s *scenario) sharedStubProblems() []string {
	s.t.Helper()
	var problems []string
	checked := map[string]bool{}
	same := func(name, shared string) bool {
		got, err := os.Stat(filepath.Join(s.stubDir, name))
		if err != nil {
			return false
		}
		want, err := os.Stat(sharedStubPath(s.t, shared))
		if err != nil || !os.SameFile(got, want) {
			return false
		}
		if !checked[shared] {
			checked[shared] = true
			dir, _ := sharedStubDirectory()
			if err := checkSharedFile(dir, shared, sharedStubFiles[shared]); err != nil {
				problems = append(problems, err.Error())
			}
		}
		return true
	}
	for _, name := range append(slices.Clone(stubbedTools), "xargs") {
		shared := name
		if name == "docker" {
			shared = s.docker.sharedName()
		}
		switch {
		case !slices.Contains(s.replaced, name):
			if !same(name, shared) {
				problems = append(problems, name+" is not the shared file "+shared)
			}
		case name == "curl" && !same("curl-next", "curl") && !same("curl-stub", "curl"):
			problems = append(problems, "curl was replaced and the shared curl is at neither curl-next nor curl-stub: a second move of curl over curl-stub removes the shared curl")
		}
	}
	if s.docker == dockerKeep && !same("docker-helm", "docker-helm") {
		problems = append(problems, "docker-helm is not the shared file docker-helm")
	}
	return problems
}

// requireSharedStubs fails the test when a stub of the scenario is not the
// shared file it must be.
func (s *scenario) requireSharedStubs() {
	s.t.Helper()
	require.Empty(s.t, s.sharedStubProblems(), "every stub must be the shared file unless a case replaced it")
}

// TestEveryScenarioLinksTheSharedStubs asserts that each kind of scenario the
// package builds has the shared file at every stub name, and that a stub written
// as a file of its own is reported.
func TestEveryScenarioLinksTheSharedStubs(t *testing.T) {
	testfs.SkipOnWindows(t, "scripts/e2e-fidelity is a bash script")
	t.Parallel()
	upcoming, _ := newUpcomingHelmScenario(t, upcomingOptions{})
	kinds := map[string]*scenario{
		"plain":    newScenario(t),
		"helm":     newCommunityHelmScenario(t, helmRowOptions{}),
		"upcoming": upcoming,
	}
	for _, slot := range keepSlots {
		kinds["keep "+slot.name] = newKeepRun(t, slot).s
	}
	for name, s := range kinds {
		assert.Empty(t, s.sharedStubProblems(), name)
	}

	s := newScenario(t)
	path := filepath.Join(s.stubDir, "df")
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.WriteFile(path, []byte(dfStubScript), 0o600))
	assert.Equal(t, []string{"df is not the shared file df"}, s.sharedStubProblems())
}

// TestCheckSharedFileReportsAChangedModeAndChangedBytes asserts that
// checkSharedFile accepts a file with mode 0o555 and the bytes it expects, and
// reports a file whose mode changed and a file whose bytes changed. The next
// scenario run that compares a shared file reports a change the same way.
func TestCheckSharedFileReportsAChangedModeAndChangedBytes(t *testing.T) {
	t.Parallel()
	const script = "#!/bin/sh\nexit 0\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "stub")
	require.NoError(t, testfs.WriteExecutableFile(path, []byte(script)))
	testfs.RestrictAccess(t, path, 0o555)
	require.NoError(t, checkSharedFile(dir, "stub", script))

	testfs.RestrictAccess(t, path, 0o755)
	require.ErrorContains(t, checkSharedFile(dir, "stub", script), "shared stub stub has mode 755, written with 555")

	other := t.TempDir()
	otherPath := filepath.Join(other, "stub")
	require.NoError(t, testfs.WriteExecutableFile(otherPath, []byte("#!/bin/sh\nexit 1\n")))
	testfs.RestrictAccess(t, otherPath, 0o555)
	require.ErrorContains(t, checkSharedFile(other, "stub", script), "shared stub stub was written to after it was created")
}

// TestEveryReplacedStubRowIsUsed asserts that each row of replacedStubRows is
// still the name of a stub that some case replaces, that every function that
// calls replaceStub is one of the helpers this test runs, and that every
// replacement leaves the scenario with the shared files it must have.
func TestEveryReplacedStubRowIsUsed(t *testing.T) {
	testfs.SkipOnWindows(t, "scripts/e2e-fidelity is a bash script")
	t.Parallel()
	container, helm := keepSlots[1], keepSlots[0]
	replacers := map[string]func(k *keepRun){
		"recordRequestOptions": func(k *keepRun) { k.recordRequestOptions() },
		"watchWait":            func(k *keepRun) { k.watchWait() },
		"inactiveFirstReads":   func(k *keepRun) { k.inactiveFirstReads(1, "active") },
		"activeOnlyOnRead":     func(k *keepRun) { k.activeOnlyOnRead(1, "active") },
		"moveK3sImage":         func(k *keepRun) { k.moveK3sImage() },
	}
	var callers []string
	for file, src := range readTestSources(t) {
		found, err := functionsCalling(file, src, "replaceStub")
		require.NoError(t, err)
		callers = append(callers, found...)
	}
	slices.Sort(callers)
	assert.Equal(t, slices.Sorted(maps.Keys(replacers)), callers,
		"the functions that call replaceStub and the helpers this test runs differ")

	used := map[string]bool{}
	for i, name := range slices.Sorted(maps.Keys(replacers)) {
		slot := container
		if i%2 == 1 {
			slot = helm
		}
		k := newKeepRun(t, slot)
		replacers[name](k)
		for _, replaced := range k.s.replaced {
			used[replaced] = true
		}
		assert.Empty(t, k.s.sharedStubProblems(), "stub replacement by %s", name)
	}
	for name := range replacedStubRows {
		assert.Truef(t, used[name], "no case replaces the stub %s: remove its row", name)
	}
}

// stubWriteAllowlist names the functions, as file:function, that may change a
// stub path of a scenario without going through replaceStub, with the reason.
var stubWriteAllowlist = map[string]string{
	"sharedstubs_test.go:replaceStub":                          "it is the one place that removes the scenario's file before it writes a new one",
	"sharedstubs_test.go:TestEveryScenarioLinksTheSharedStubs": "it writes a stub of its own on purpose, to assert that sharedStubProblems reports it",
	"oracleminor_test.go:newScenarioWithDocker":                "it creates the empty log and table files of the stub directory, which are not stubs",
}

// stubPathNames are the names a stub has in a scenario's stub directory,
// including the names the shared curl and docker-helm have after a rename.
var stubPathNames = append(slices.Clone(stubbedTools), "xargs", "docker-helm", "docker-keep", "curl-next", "curl-stub")

// stubChangers are the calls that can change a file or its mode in place, with
// the index of the argument that names it. A change through a link changes the
// shared file for every scenario.
var stubChangers = []struct {
	pkg, name string
	path      int
}{
	{"testfs", "WriteExecutable", 1},
	{"testfs", "WriteExecutableFile", 0},
	{"testfs", "RestrictAccess", 1},
	{"os", "WriteFile", 0},
	{"os", "Truncate", 0},
	{"os", "Chmod", 0},
	{"os", "OpenFile", 0},
}

// changerPath returns the path argument of a call that changes a file in place.
// An os.OpenFile counts only when its flags can write.
func changerPath(call *ast.CallExpr) (ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil, false
	}
	for _, c := range stubChangers {
		if pkg.Name != c.pkg || sel.Sel.Name != c.name || len(call.Args) <= c.path {
			continue
		}
		if c.name == "OpenFile" {
			writes := false
			if len(call.Args) > 1 {
				ast.Inspect(call.Args[1], func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok && slices.Contains([]string{"O_WRONLY", "O_RDWR", "O_APPEND", "O_TRUNC", "O_CREATE"}, sel.Sel.Name) {
						writes = true
					}
					return true
				})
			}
			if !writes {
				return nil, false
			}
		}
		return call.Args[c.path], true
	}
	return nil, false
}

// stubReaches reports whether the expression can name a stub path of a scenario:
// it holds stubDir, directly or through a local variable the function assigned
// from such an expression, and it is not a filepath.Join whose last element is
// a string that is no stub name (the logs and tables of the stub directory).
func stubReaches(e ast.Expr, assigned map[string][]ast.Expr, seen map[string]bool) bool {
	switch e := e.(type) {
	case *ast.Ident:
		if e.Name == "stubDir" {
			return true
		}
		if seen[e.Name] {
			return false
		}
		seen[e.Name] = true
		for _, v := range assigned[e.Name] {
			if stubReaches(v, assigned, seen) {
				return true
			}
		}
	case *ast.SelectorExpr:
		return e.Sel.Name == "stubDir"
	case *ast.ParenExpr:
		return stubReaches(e.X, assigned, seen)
	case *ast.BinaryExpr:
		return stubReaches(e.X, assigned, seen) || stubReaches(e.Y, assigned, seen)
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Join" && len(e.Args) > 0 {
			if lit, ok := e.Args[len(e.Args)-1].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if name, err := strconv.Unquote(lit.Value); err == nil && !slices.Contains(stubPathNames, name) {
					return false
				}
			}
		}
		for _, arg := range e.Args {
			if stubReaches(arg, assigned, seen) {
				return true
			}
		}
	}
	return false
}

// localAssignments maps each local variable of the function to the expressions
// it is assigned from.
func localAssignments(body *ast.BlockStmt) map[string][]ast.Expr {
	assigned := map[string][]ast.Expr{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i, lhs := range n.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						assigned[id.Name] = append(assigned[id.Name], n.Rhs[i])
					}
				}
			}
		case *ast.ValueSpec:
			if len(n.Names) == len(n.Values) {
				for i, id := range n.Names {
					assigned[id.Name] = append(assigned[id.Name], n.Values[i])
				}
			}
		}
		return true
	})
	return assigned
}

// calledName is the name a call goes to: f in f(x) and m in v.m(x).
func calledName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// scanStubWrites returns the functions, as file:function, that can change a stub
// path of a scenario in place. It sees a call of stubChangers whose path
// argument holds stubDir, directly or through a local variable of the same
// function, and a call of a helper that takes the directory as a parameter (a
// function whose changing call names one of its parameters) with such an
// argument. It does not see a path built by a function other than the one that
// changes it, or a helper that takes the directory in a field, or a change
// through exec or a rename.
func scanStubWrites(sources map[string]string) ([]string, error) {
	type decl struct {
		file string
		fn   *ast.FuncDecl
	}
	var decls []decl
	for _, file := range slices.Sorted(maps.Keys(sources)) {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, sources[file], 0)
		if err != nil {
			return nil, err
		}
		for _, d := range parsed.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				decls = append(decls, decl{file, fn})
			}
		}
	}

	helpers := map[string]bool{}
	for _, d := range decls {
		params := map[string]bool{}
		for _, list := range []*ast.FieldList{d.fn.Recv, d.fn.Type.Params} {
			if list == nil {
				continue
			}
			for _, field := range list.List {
				for _, id := range field.Names {
					params[id.Name] = true
				}
			}
		}
		ast.Inspect(d.fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if path, ok := changerPath(call); ok {
					ast.Inspect(path, func(m ast.Node) bool {
						if id, ok := m.(*ast.Ident); ok && params[id.Name] {
							helpers[d.fn.Name.Name] = true
						}
						return true
					})
				}
			}
			return true
		})
	}

	var found []string
	for _, d := range decls {
		assigned := localAssignments(d.fn.Body)
		flagged := false
		ast.Inspect(d.fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if path, ok := changerPath(call); ok {
				flagged = flagged || stubReaches(path, assigned, map[string]bool{})
			} else if helpers[calledName(call)] && calledName(call) != d.fn.Name.Name {
				for _, arg := range call.Args {
					flagged = flagged || stubReaches(arg, assigned, map[string]bool{})
				}
			}
			return true
		})
		if flagged {
			found = append(found, d.file+":"+d.fn.Name.Name)
		}
	}
	return found, nil
}

// functionsCalling returns the names of the functions of the source that call a
// function or method called name, except a function that is itself called name.
func functionsCalling(file, src, name string) ([]string, error) {
	parsed, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, d := range parsed.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name.Name == name {
			continue
		}
		calls := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && calledName(call) == name {
				calls = true
			}
			return true
		})
		if calls {
			found = append(found, fn.Name.Name)
		}
	}
	return found, nil
}

// readTestSources reads the test files of the package, by file name.
func readTestSources(t *testing.T) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	sources := map[string]string{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(entry.Name())
		require.NoError(t, err)
		sources[entry.Name()] = string(src)
	}
	return sources
}

// TestEveryStubChangeInAStubDirectoryGoesThroughReplaceStub asserts that no test
// function changes a stub path of a scenario in place (a write, a truncation, a
// mode change or an open for writing) except the functions of stubWriteAllowlist:
// a change to a name that holds a link to a shared file changes the shared file.
func TestEveryStubChangeInAStubDirectoryGoesThroughReplaceStub(t *testing.T) {
	t.Parallel()
	found, err := scanStubWrites(readTestSources(t))
	require.NoError(t, err)
	used := map[string]bool{}
	for _, fn := range found {
		_, allowed := stubWriteAllowlist[fn]
		assert.Truef(t, allowed, "%s changes a stub path of a scenario in place; use replaceStub", fn)
		used[fn] = true
	}
	for fn, reason := range stubWriteAllowlist {
		assert.NotEmpty(t, reason, fn)
		assert.Truef(t, used[fn], "the allowlist row %s matches no function: remove it", fn)
	}
}

// TestScanStubWritesFindsAChangeToAStubPath asserts the scan reports a function
// that changes a path built from stubDir in place, by each kind of call and
// through a variable or a helper that takes the directory, and no other.
func TestScanStubWritesFindsAChangeToAStubPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		src  string
		want []string
	}{
		{"a direct write", `package p
func f(s *scenario) { testfs.WriteExecutable(s.t, filepath.Join(s.stubDir, "df"), nil) }`, []string{"p.go:f"}},
		{"a path built first", `package p
func f(s *scenario) {
	p := filepath.Join(s.stubDir, "df")
	testfs.WriteExecutableFile(p, nil)
}`, []string{"p.go:f"}},
		{"a path through two variables of any name", `package p
func f(s *scenario) {
	dir := s.stubDir
	x := filepath.Join(dir, name)
	os.WriteFile(x, nil, 0o600)
}`, []string{"p.go:f"}},
		{"a mode change", `package p
func f(s *scenario) { os.Chmod(filepath.Join(s.stubDir, "docker"), 0o755) }`, []string{"p.go:f"}},
		{"a restricted access", `package p
func f(s *scenario) { testfs.RestrictAccess(s.t, filepath.Join(s.stubDir, "docker"), 0) }`, []string{"p.go:f"}},
		{"a truncation", `package p
func f(s *scenario) { os.Truncate(filepath.Join(s.stubDir, "docker"), 0) }`, []string{"p.go:f"}},
		{"an open that truncates", `package p
func f(s *scenario) { os.OpenFile(filepath.Join(s.stubDir, "docker"), os.O_WRONLY|os.O_TRUNC, 0o755) }`, []string{"p.go:f"}},
		{"a helper that takes the directory", `package p
func writeTool(t *testing.T, dir, name string) { testfs.WriteExecutable(t, filepath.Join(dir, name), nil) }
func f(s *scenario) { writeTool(s.t, s.stubDir, "df") }`, []string{"p.go:f"}},
		{"a write elsewhere", `package p
func f(t *testing.T, dir string) { testfs.WriteExecutable(t, filepath.Join(dir, "df"), nil) }`, nil},
		{"an append to a table of the stub directory", `package p
func f(s *scenario) { os.OpenFile(filepath.Join(s.stubDir, "curl.table"), os.O_APPEND|os.O_WRONLY, 0o600) }`, nil},
		{"an open for reading", `package p
func f(s *scenario) { os.OpenFile(filepath.Join(s.stubDir, "docker"), os.O_RDONLY, 0) }`, nil},
		{"a stub directory without a change", `package p
func f(s *scenario) string { return s.stubDir }`, nil},
	} {
		got, err := scanStubWrites(map[string]string{"p.go": c.src})
		require.NoError(t, err, c.name)
		assert.Equal(t, c.want, got, c.name)
	}
}
