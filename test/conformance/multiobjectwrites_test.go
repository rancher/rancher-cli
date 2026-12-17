package conformance

import (
	"fmt"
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

// clusterWriteArgs are the write methods of engine.ClusterClient and
// engine.UIDDeleter with the number of arguments each takes; the last
// argument says whether the write is a dry run.
var clusterWriteArgs = map[string]int{"Create": 5, "Update": 5, "Delete": 6, "DeleteWithUID": 6}

// multiObjectWrites are the functions that send two or more writes of the
// cluster client that are not a dry run, or one inside a loop; a call, inside
// a loop, of a function of their package that sends one at any depth counts as
// a write in a loop. Each turns the error of one write into the result of
// several. test names the test, in the package of the file, that asserts the
// result keeps OutcomeUnknown for the object whose response was lost and
// reports that object as unknown, not as done.
var multiObjectWrites = []struct {
	file, function, test string
}{
	{"internal/engine/rbac/revoke.go", "revokeCmd.Plan", "TestRevokeWhoseDeleteResultIsUnknownListsItAsUnknown"},
	{"internal/engine/resources/deleteproject.go", "deleteProjectCmd.execDeleteNamespaces", "TestDeleteProjectFlagNamespaceWhoseDeleteResultIsUnknown"},
	{"internal/engine/resources/deleteproject.go", "deleteProjectCmd.deleteProject", "TestDeleteProjectFlagProjectWhoseDeleteResultIsUnknown"},
	{"internal/engine/user/create.go", "createCmd.execute", "TestCreateBindingWhoseResultIsUnknownKeepsOutcomeUnknown"},
	{"internal/engine/k3k/virtualdelete.go", "execDeleteVirtual", "TestDeleteVirtualClusterWhoseDeleteResultIsUnknownListsItAsUnknown"},
	{"internal/engine/k3k/virtualapply.go", "createVirtualCmd.execute", "TestCreateVirtualClusterWhoseJobCreateResultIsUnknownListsItAsUnknown"},
}

// multiWriteHit is one declaration with the number of writes it sends that
// are not a dry run, itself or through a writer of its package called in a
// loop, and whether one of them is inside a loop.
type multiWriteHit struct {
	path, function, at string
	writes             int
	inLoop             bool
}

// scanSource is one Go file to scan: src is its text, or nil to read path.
type scanSource struct {
	path string
	src  any
}

// isClusterWrite reports whether call is a write of clusterWriteArgs with
// its number of arguments whose last argument is not the literal true.
func isClusterWrite(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if args, write := clusterWriteArgs[sel.Sel.Name]; !write || args != len(call.Args) {
		return false
	}
	last, ok := call.Args[len(call.Args)-1].(*ast.Ident)
	return !ok || last.Name != "true"
}

// writerCallName is the name a call of a function of the same package is
// written with: f for f(...), m for x.m(...).
func writerCallName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

// findMultiObjectWrites parses the Go sources of one package and returns
// every declaration that sends two or more writes that are not a dry run,
// or one inside a for or range statement. A write is a call of a method of
// clusterWriteArgs with its number of arguments whose last argument is not
// the literal true; a call of a writer (a function or method of the package
// that sends such a call, itself or through another writer it calls, at any
// depth) inside a for or range statement counts as a write in a loop. A writer called outside a loop is not counted: its own
// writes are counted where it is declared. A method call x.m(...) counts
// when any writer method of the package is named m. A closure belongs to
// the declaration it is written in.
func findMultiObjectWrites(sources []scanSource) ([]multiWriteHit, error) {
	fset := token.NewFileSet()
	type decl struct {
		path string
		node ast.Decl
	}
	var decls []decl
	for _, s := range sources {
		file, err := parser.ParseFile(fset, s.path, s.src, 0)
		if err != nil {
			return nil, err
		}
		for _, d := range file.Decls {
			decls = append(decls, decl{s.path, d})
		}
	}
	writers := map[string]bool{}
	for _, d := range decls {
		fd, ok := d.node.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && isClusterWrite(call) {
				writers[fd.Name.Name] = true
			}
			return true
		})
	}
	for grown := true; grown; {
		grown = false
		for _, d := range decls {
			fd, ok := d.node.(*ast.FuncDecl)
			if !ok || writers[fd.Name.Name] {
				continue
			}
			ast.Inspect(fd, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && writers[writerCallName(call)] {
					writers[fd.Name.Name] = true
					grown = true
				}
				return true
			})
		}
	}
	var hits []multiWriteHit
	for _, d := range decls {
		hit := multiWriteHit{path: d.path}
		fd, isFunc := d.node.(*ast.FuncDecl)
		if isFunc {
			hit.function = funcDeclName(fd)
		}
		var stack []ast.Node
		ast.Inspect(d.node, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			inLoop := slices.ContainsFunc(stack[:len(stack)-1], func(a ast.Node) bool {
				switch a.(type) {
				case *ast.ForStmt, *ast.RangeStmt:
					return true
				}
				return false
			})
			writerInLoop := inLoop && writers[writerCallName(call)] && (!isFunc || writerCallName(call) != fd.Name.Name)
			if !isClusterWrite(call) && !writerInLoop {
				return true
			}
			hit.writes++
			if hit.at == "" {
				hit.at = fset.Position(call.Pos()).String()
			}
			hit.inLoop = hit.inLoop || inLoop
			return true
		})
		if hit.writes > 1 || hit.inLoop {
			hits = append(hits, hit)
		}
	}
	return hits, nil
}

// testFuncs is the set of top-level function names in the test files of
// dir among files.
func testFuncs(files []string, dir string) (map[string]bool, error) {
	names := map[string]bool{}
	for _, path := range files {
		if filepath.Dir(path) != dir || !strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil {
				names[fd.Name.Name] = true
			}
		}
	}
	return names, nil
}

// TestEveryMultiObjectWriteIsListedWithItsTest asserts that every function
// of a non-test Go file that sends two or more writes of the cluster client
// that are not a dry run, or one inside a loop, itself or through a function
// of its package that sends one called in a loop, is listed in multiObjectWrites, that every
// listed function still does, and that the test each row names exists in the
// package of its file. internal/client/provider, which implements the
// client, internal/clierr and internal/testrancher, which send no write of
// the cluster client, and testdata trees are not scanned. Limits: a write
// through a function value, through a function of another package or
// through a client of another shape (the action and Norman clients), and a
// loop written with goto, are not seen.
func TestEveryMultiObjectWriteIsListedWithItsTest(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	packages := map[string][]scanSource{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || inTestdata(path) ||
			strings.HasPrefix(path, "internal/client/provider/") || strings.HasPrefix(path, "internal/clierr/") || strings.HasPrefix(path, "internal/testrancher/") {
			continue
		}
		packages[filepath.Dir(path)] = append(packages[filepath.Dir(path)], scanSource{path: path})
	}
	var offenders []string
	seen := map[string]bool{}
	for _, sources := range packages {
		hits, perr := findMultiObjectWrites(sources)
		require.NoError(t, perr, sources[0].path)
		for _, hit := range hits {
			seen[hit.path+" "+hit.function] = true
			listed := slices.ContainsFunc(multiObjectWrites, func(l struct{ file, function, test string }) bool {
				return l.file == hit.path && l.function == hit.function
			})
			if !listed {
				offenders = append(offenders, fmt.Sprintf("%s: %q sends %d writes (in a loop: %t)", hit.at, hit.function, hit.writes, hit.inLoop))
			}
		}
	}
	slices.Sort(offenders)
	assert.Empty(t, offenders, "a function that sends several writes of the cluster client is listed in multiObjectWrites with the test of its result for a write whose response was lost")
	for _, l := range multiObjectWrites {
		assert.True(t, seen[l.file+" "+l.function], "%s %s is listed and no longer sends several writes; remove the entry", l.file, l.function)
		tests, terr := testFuncs(files, filepath.Dir(l.file))
		require.NoError(t, terr)
		assert.True(t, tests[l.test], "%s %s names %s, which is not a test in %s", l.file, l.function, l.test, filepath.Dir(l.file))
	}
}

// TestTheMultiObjectWriteScanFindsEveryCase asserts the rule of
// findMultiObjectWrites on small sources: two writes, a write in a for or
// range loop, a write in a closure inside a loop, and a function or method of
// the package that sends one write called in a loop, from the same file or
// another, directly or through one or two other functions of the package, are
// found; a single write, a dry run with the literal true, a call
// of the same name with another number of arguments, and writers called
// outside a loop are not.
func TestTheMultiObjectWriteScanFindsEveryCase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		srcs []string
		want []string
	}{
		{"two writes", []string{"func (c *T) run() { c.cl.Create(ctx, g, ns, o, false); c.cl.Delete(ctx, g, ns, n, rv, false) }"}, []string{"T.run 2 false"}},
		{"a delete in a range loop", []string{"func f() { for _, n := range names { cl.Delete(ctx, g, ns, n, rv, false) } }"}, []string{"f 1 true"}},
		{"an update in a for loop", []string{"func f() { for i := 0; ; i++ { cl.Update(ctx, g, ns, o, dryRun) } }"}, []string{"f 1 true"}},
		{"a write in a closure in a loop", []string{"func f() { for range xs { g := func() { cl.DeleteWithUID(ctx, g, ns, n, uid, false) }; g() } }"}, []string{"f 1 true"}},
		{"a writer called in a loop", []string{"func one(n string) { cl.Delete(ctx, g, ns, n, rv, false) }\nfunc f() { for _, n := range names { one(n) } }"}, []string{"f 1 true"}},
		{"a writer method called in a loop from another file", []string{"func (c *T) one(n string) { c.cl.Delete(ctx, g, ns, n, rv, false) }", "func (c *T) all() { for _, n := range names { c.one(n) } }"}, []string{"T.all 1 true"}},
		{"a writer called through another function in a loop", []string{"func one(n string) { cl.Delete(ctx, g, ns, n, rv, false) }\nfunc two(n string) { one(n) }\nfunc f() { for _, n := range names { two(n) } }"}, []string{"f 1 true"}},
		{"a writer called through two functions declared after the loop", []string{"func f() { for _, n := range names { three(n) } }\nfunc three(n string) { two(n) }\nfunc two(n string) { one(n) }\nfunc one(n string) { cl.Delete(ctx, g, ns, n, rv, false) }"}, []string{"f 1 true"}},
		{"one write", []string{"func f() { cl.Create(ctx, g, ns, o, false) }"}, nil},
		{"writers called outside a loop", []string{"func one(n string) { cl.Delete(ctx, g, ns, n, rv, false) }\nfunc two(n string) { cl.Delete(ctx, g, ns, n, rv, false) }\nfunc f() { if ok { one(name) } else { two(name) } }"}, nil},
		{"dry runs in a loop", []string{"func f() { for _, n := range names { cl.Delete(ctx, g, ns, n, rv, true) } }"}, nil},
		{"another method of the same name", []string{"func f() { for _, n := range xs { xs = slices.Delete(xs, 0, 1); kr.Delete(s, n) } }"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sources []scanSource
			for i, src := range tc.srcs {
				sources = append(sources, scanSource{path: fmt.Sprintf("p%d.go", i), src: "package p\n\n" + src + "\n"})
			}
			hits, err := findMultiObjectWrites(sources)
			require.NoError(t, err)
			var got []string
			for _, h := range hits {
				got = append(got, fmt.Sprintf("%s %d %t", h.function, h.writes, h.inLoop))
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
