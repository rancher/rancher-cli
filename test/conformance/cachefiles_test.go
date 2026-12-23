package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cacheWriteCheckAllowlist names the directories whose tests touch the
// exec-credential cache files and do not install the cache write check.
var cacheWriteCheckAllowlist = map[string]string{
	"test/e2e":         "runs the built binary in another process, where no test hook is installed",
	"internal/clierr":  "names token-cache.yaml in an error text and writes no cache file",
	"test/conformance": "the source scans name the cache files and write none",
}

// cacheTouch is what makes a test directory one whose tests can write a
// cache file: a store method that writes, moves or prunes records, the
// seeding helper, or a cache file's name.
var cacheTouch = regexp.MustCompile(`\.(SetCachedCred|MarkCachedCredReady|ClaimCachedCredCheck|MarkCachedCredRefused|ClearCachedCredRefused|ReplaceRefusedCachedCred|DeleteCachedCredsIfUnchanged|DeleteAllCachedCreds|GetCachedCred|GetCachedCredDetail|ListCachedCreds|HoldCachedCreds)\(|SeedTokensNotInUseForTest\(|token-cache\.yaml|tokens-not-in-use\.yaml|TokenCacheFile|TokensNotInUseFile`)

// notInUseReaders are the functions that may read tokens-not-in-use.yaml:
// the cache hit, the readiness mark and the cache write read
// token-cache.yaml only, and SetCachedCred reads the second file only when
// its rule that keeps a replaced record fires. TokensNotInUse is config
// status's read, ReadOnlyCachedCreds auth delete-token completion's, and
// readNotInUse the read itself.
var notInUseReaders = []string{"GetCachedCredDetail", "SetCachedCred", "ReplaceRefusedCachedCred", "HoldCachedCreds", "DeleteCachedCredsIfUnchanged",
	"ListCachedCreds", "SeedTokensNotInUseForTest", "TokensNotInUse", "ReadOnlyCachedCreds", "readNotInUse"}

// cacheNonServingReaders are the functions of internal/config that read
// token-cache.yaml and never hand a record's token to a caller that
// authenticates with it, so they need not judge records with validFor.
var cacheNonServingReaders = []string{"MarkCachedCredReady", "ClaimCachedCredCheck", "MarkCachedCredRefused", "ClearCachedCredRefused",
	"ReplaceRefusedCachedCred", "SetCachedCred", "HoldCachedCreds", "DeleteCachedCredsIfUnchanged",
	"ListCachedCreds", "SeedTokensNotInUseForTest", "readCacheROFromFile", "readCacheROWithTokensFromFile", "collectCacheEntries",
	"ReadOnlyCachedCreds", "readCache", "readNotInUse", "readCacheFileChecked", "checkWrite"}

// TestTheCacheFilesHaveOneWriterAndCheckedReaders asserts the rules of the
// two exec-credential cache files: every test directory that can write them
// installs the cache write check in TestMain and passes the code its finish
// function returns on to os.Exit; production code writes them in
// writeCacheFile only; only internal/config/tokensnotinuse.go spells
// tokens-not-in-use.yaml; only the listed functions read it, by any read
// call that names it; and a reader of token-cache.yaml that can serve a
// record judges it with validFor.
func TestTheCacheFilesHaveOneWriterAndCheckedReaders(t *testing.T) {
	t.Parallel()
	dirs := parseDirs(t)
	require.NotEmpty(t, dirs)
	for _, problem := range scanCacheFiles(dirs, cacheWriteCheckAllowlist) {
		t.Error(problem)
	}
}

// TestTheCacheFilesScanFindsEachBrokenRule asserts that the scan reports a
// TestMain that installs the cache write check and drops the code its finish
// function returns, and a function outside the listed readers that reads
// tokens-not-in-use.yaml by a read call other than readNotInUse, and accepts
// a TestMain that passes that code on to os.Exit.
func TestTheCacheFilesScanFindsEachBrokenRule(t *testing.T) {
	t.Parallel()
	const touch = "\nfunc TestA(t *testing.T) { _ = config.TokenCacheFile }\n"
	const head = "package x\n\nimport (\n\t\"os\"\n\t\"testing\"\n\n\t\"github.com/rancher/rancher-cli/internal/config\"\n)\n\n"
	const hookProblem = "internal/x: its tests touch the cache files and its TestMain does not install CheckCacheWritesForTest"
	for _, tc := range []struct {
		name, path, src, want string
	}{
		{"a TestMain that drops the finish function", "internal/x/main_test.go",
			head + "func TestMain(m *testing.M) {\n\t_ = config.CheckCacheWritesForTest()\n\tos.Exit(m.Run())\n}\n" + touch, hookProblem},
		{"a TestMain that drops the code the finish function returns", "internal/x/main_test.go",
			head + "func TestMain(m *testing.M) {\n\tfinish := config.CheckCacheWritesForTest()\n\tcode := m.Run()\n\tfinish(code, os.Stderr)\n\tos.Exit(code)\n}\n" + touch, hookProblem},
		{"a TestMain that overwrites the code the finish function returns", "internal/x/main_test.go",
			head + "func TestMain(m *testing.M) {\n\tfinish := config.CheckCacheWritesForTest()\n\tcode := m.Run()\n\tcode = finish(code, os.Stderr)\n\tcode = 0\n\tos.Exit(code)\n}\n" + touch, hookProblem},
		{"a TestMain that passes the code on", "internal/x/main_test.go",
			head + "func TestMain(m *testing.M) {\n\tfinish := config.CheckCacheWritesForTest()\n\tcode := m.Run()\n\tcode = finish(code, os.Stderr)\n\tif code == 0 {\n\t\tcode = 1\n\t}\n\tos.Exit(code)\n}\n" + touch, ""},
		{"a write of a cache file by the one-attempt write", "internal/config/x.go",
			"package config\n\nfunc (f *fileStore) ClaimCachedCredCheck() { _ = atomicWriteFileOnce(f.cachePath, nil, 0600) }\n",
			"internal/config/x.go: ClaimCachedCredCheck writes a cache file; only writeCacheFile does"},
		{"a read of tokens-not-in-use.yaml by another call", "internal/config/x.go",
			"package config\n\nfunc (f *fileStore) MarkCachedCredReady() { _, _ = readCacheFile(f.notInUsePath, nil) }\n",
			"internal/config/x.go: MarkCachedCredReady reads tokens-not-in-use.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parsed, err := parser.ParseFile(token.NewFileSet(), tc.path, tc.src, parser.ParseComments)
			require.NoError(t, err)
			dir := tc.path[:strings.LastIndex(tc.path, "/")]
			problems := scanCacheFiles(map[string][]goFile{dir: {{path: tc.path, src: tc.src, ast: parsed}}}, nil)
			if tc.want == "" {
				assert.Empty(t, problems)
				return
			}
			assert.True(t, slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, tc.want) }), "%q in %q", tc.want, problems)
		})
	}
}

func scanCacheFiles(dirs map[string][]goFile, allow map[string]string) []string {
	var problems []string
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		files := dirs[dir]
		touches, hooked := false, false
		for _, f := range files {
			if !f.isTest() {
				continue
			}
			if cacheTouch.MatchString(f.src) {
				touches = true
			}
			if reportsCacheWriteCheck(f) {
				hooked = true
			}
		}
		if _, ok := allow[dir]; touches && !hooked && !ok {
			problems = append(problems, dir+": its tests touch the cache files and its TestMain does not install CheckCacheWritesForTest "+
				"and pass the code its finish function returns on to os.Exit")
		}
		for _, f := range files {
			if !f.isTest() {
				problems = append(problems, scanCacheProductionFile(dir, f)...)
			}
		}
	}
	return problems
}

// cacheFileWords are what an argument naming a cache file holds.
var cacheFileWords = []string{"cachePath", "notInUsePath", "TokenCacheFile", "TokensNotInUseFile", "token-cache.yaml", "tokens-not-in-use.yaml"}

var fileWriteCalls = []string{"atomicWriteFile", "atomicWriteFileOnce", "removeFile", "WriteFile", "Remove", "RemoveAll", "Rename",
	"renameFile", "renameFileOnce", "Create", "OpenFile"}

var cacheReadCalls = []string{"readCache", "loadCacheMap", "readCacheFile", "readCacheFileChecked", "readCacheROFromFile",
	"collectCacheEntries", "openFile", "ReadFile", "Open", "readFile"}

// notInUseFileWords are what an argument naming tokens-not-in-use.yaml holds.
var notInUseFileWords = []string{"notInUsePath", "TokensNotInUseFile", "tokens-not-in-use.yaml"}

func scanCacheProductionFile(dir string, f goFile) []string {
	var problems []string
	src := func(n ast.Node) string { return f.src[n.Pos()-f.ast.FileStart : n.End()-f.ast.FileStart] }
	namesAny := func(args []ast.Expr, words []string) bool {
		for _, a := range args {
			s := src(a)
			for _, w := range words {
				if strings.Contains(s, w) {
					return true
				}
			}
		}
		return false
	}
	namesFile := func(args []ast.Expr) bool { return namesAny(args, cacheFileWords) }
	ast.Inspect(f.ast, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(lit.Value, "tokens-not-in-use.yaml") &&
			f.path != "internal/config/tokensnotinuse.go" {
			problems = append(problems, f.path+": spells tokens-not-in-use.yaml; take it from config.TokensNotInUseFile")
		}
		return true
	})
	for _, decl := range f.ast.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		name := fn.Name.Name
		body := src(fn.Body)
		readsTokenCache := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			callee := calleeName(call)
			switch {
			case slices.Contains(fileWriteCalls, callee) && namesFile(call.Args) && name != "writeCacheFile":
				problems = append(problems, f.path+": "+name+" writes a cache file; only writeCacheFile does")
			case (callee == "readNotInUse" || (slices.Contains(cacheReadCalls, callee) && namesAny(call.Args, notInUseFileWords))) &&
				!slices.Contains(notInUseReaders, name):
				problems = append(problems, f.path+": "+name+" reads tokens-not-in-use.yaml, which only "+strings.Join(notInUseReaders, ", ")+" read")
			case callee == "readCache" || (slices.Contains(cacheReadCalls, callee) && namesFile(call.Args)):
				readsTokenCache = true
			}
			return true
		})
		if !readsTokenCache || slices.Contains(cacheNonServingReaders, name) || strings.Contains(body, "validFor(") {
			continue
		}
		if dir == "internal/config" || !strings.HasPrefix(dir, "internal/config") {
			problems = append(problems, f.path+": "+name+" reads token-cache.yaml without judging records with validFor")
		}
	}
	return problems
}

// reportsCacheWriteCheck reports whether f declares a TestMain that installs
// the cache write check and passes the code its finish function returns on
// to os.Exit: the code m.Run returns is assigned to the variable os.Exit
// takes, the finish function is then called with that variable and its
// result assigned back to it, and after that the variable is assigned only
// a call that takes it or a literal other than 0.
func reportsCacheWriteCheck(f goFile) bool {
	for _, decl := range f.ast.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "TestMain" || fn.Body == nil {
			continue
		}
		return testMainReportsCacheWriteCheck(fn.Body)
	}
	return false
}

func testMainReportsCacheWriteCheck(body *ast.BlockStmt) bool {
	finish, code := "", ""
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == 1 && len(n.Rhs) == 1 {
				if call, ok := n.Rhs[0].(*ast.CallExpr); ok && calleeName(call) == "CheckCacheWritesForTest" {
					if id, ok := n.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
						finish = id.Name
					}
				}
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Exit" && len(n.Args) == 1 {
				if id, ok := n.Args[0].(*ast.Ident); ok {
					code = id.Name
				}
			}
		}
		return true
	})
	if finish == "" || code == "" {
		return false
	}
	takes := func(call *ast.CallExpr) bool {
		return slices.ContainsFunc(call.Args, func(a ast.Expr) bool { id, ok := a.(*ast.Ident); return ok && id.Name == code })
	}
	var ran, finished token.Pos
	ok := true
	ast.Inspect(body, func(n ast.Node) bool {
		as, isAssign := n.(*ast.AssignStmt)
		if !isAssign || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			return true
		}
		if id, isIdent := as.Lhs[0].(*ast.Ident); !isIdent || id.Name != code {
			return true
		}
		call, isCall := as.Rhs[0].(*ast.CallExpr)
		switch {
		case isCall && calleeName(call) == "Run" && finished == token.NoPos:
			ran = as.Pos()
		case isCall && ran != token.NoPos && finished == token.NoPos && takes(call):
			if id, isIdent := call.Fun.(*ast.Ident); isIdent && id.Name == finish {
				finished = as.Pos()
			}
		case finished == token.NoPos:
		case isCall && takes(call):
		default:
			if lit, isLit := as.Rhs[0].(*ast.BasicLit); !isLit || lit.Value == "0" {
				ok = false
			}
		}
		return true
	})
	return ok && finished != token.NoPos
}
