package conformance

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// caWriter is the one function that writes the CA of a profile.
const caWriter = "internal/config.Config.SetEntryTrust"

// caSiteRow is the count of sites in one function and why they are there.
type caSiteRow struct {
	count  int
	reason string
}

// caFieldWriters lists, by function, every other place that sets the CA or
// the fingerprint field of a config.Server, with why it is not a write of a
// profile's CA. Nothing under internal/token may have a row.
var caFieldWriters = map[string]caSiteRow{
	"internal/config.loginRollback.undo": {2, "a failed login puts back the CA and fingerprint each other profile at its server held before the login's trust step changed them through the CA writer"},
	"internal/config.keptTrust":          {4, "a login that may have stored its credential puts back the CA and fingerprint each other profile at its server held before the login's trust step changed them through the CA writer, and gives the profile it keeps the CA those profiles hold"},
}

// caWriterCallers lists, by function, every call of the CA writer. Nothing
// under internal/token may have a row.
var caWriterCallers = map[string]caSiteRow{
	"internal/commands/auth.setServerCACmd.Execute": {1, "auth set-server-ca: the CA of every profile at the profile's server"},
	"internal/config.persistUnderLocks":             {1, "the trust step of a login with a CA to save (given with --cacert or accepted at the prompt), in the write that puts the login into effect"},
	"internal/config.keptTrust": {1, "a first login that may have stored its credential and is alone at its server keeps, on the profile it keeps, the CA the login was given (with --cacert or accepted at the prompt), " +
		"which a run of the same login again then finds saved"},
	"internal/config.recordHelperLogin": {1, "the trust step of a login with --from-helper that has a CA to save (given with --cacert or accepted at the prompt)"},
	"internal/config.createdTrust":      {1, "the trust step of a login that creates its entry with a CA: a profile's CA, or a kubectl login's own CA, which the writer keeps to that login alone"},
}

// caWriteSite is one place that writes a CA field or calls the CA writer:
// the function it is in, and its position for the message.
type caWriteSite struct{ function, pos string }

// TestEveryProfileCAWriteGoesThroughTheCAWriter asserts that the CA writer
// is the one place that sets the CA or the fingerprint of a profile: every
// other assignment to the CA or CAFingerprint field of a config.Server, and
// every config.Server literal that sets either, is in a function of
// caFieldWriters with its reason (a kubectl login's own CA, or a copy that
// is not written to a profile), and every call of the CA writer is in a
// function of caWriterCallers. Nothing under internal/token sets either field
// or calls the writer. The production packages are read for this machine and
// for every system the release builds. A copy of a whole config.Server is
// outside its view.
func TestEveryProfileCAWriteGoesThroughTheCAWriter(t *testing.T) {
	var all []*packages.Package
	host, err := fieldManagerPackages()
	require.NoError(t, err)
	all = append(all, host...)
	for _, goos := range []string{"windows", "linux", "darwin"} {
		other, err := otherGOOSPackages(goos)
		require.NoError(t, err)
		all = append(all, other...)
	}
	fields, writes, calls := profileCAWrites(t, all)
	require.Len(t, fields, 2, "config.Server has the CA and CAFingerprint fields")

	for key := range caFieldWriters {
		assert.False(t, strings.HasPrefix(key, "internal/token."), "%s: nothing under internal/token writes a CA field", key)
	}
	for key := range caWriterCallers {
		assert.False(t, strings.HasPrefix(key, "internal/token."), "%s: nothing under internal/token calls the CA writer", key)
	}
	for _, msg := range checkCASites(writes, caFieldWriters) {
		t.Errorf("CA field write: %s; a profile's CA is written only by %s", msg, caWriter)
	}
	for _, msg := range checkCASites(calls, caWriterCallers) {
		t.Errorf("CA writer call: %s", msg)
	}
}

// profileCAWrites returns the names of the CA fields of config.Server it met,
// the sites outside the CA writer that set either, and the calls of the CA
// writer, each site once however many loads hold its file.
func profileCAWrites(t *testing.T, pkgs []*packages.Package) (map[string]bool, []caWriteSite, []caWriteSite) {
	t.Helper()
	fields := map[string]bool{}
	var writes, calls []caWriteSite
	seen := map[string]bool{}
	add := func(list *[]caWriteSite, kind string, pkg *packages.Package, fn string, n ast.Node) {
		pos := moduleRelativePath(pkg.Fset.Position(n.Pos()).String())
		if seen[kind+" "+pos] {
			return
		}
		seen[kind+" "+pos] = true
		*list = append(*list, caWriteSite{fn, pos})
	}
	for _, pkg := range pkgs {
		if !strings.HasPrefix(pkg.PkgPath, modulePrefix) {
			continue
		}
		isField := func(obj types.Object) bool {
			v, ok := obj.(*types.Var)
			if !ok || !v.IsField() || v.Pkg() == nil || v.Pkg().Path() != modulePrefix+"internal/config" ||
				(v.Name() != "CA" && v.Name() != "CAFingerprint") {
				return false
			}
			server := v.Pkg().Scope().Lookup("Server")
			if server == nil {
				return false
			}
			st, ok := server.Type().Underlying().(*types.Struct)
			if !ok {
				return false
			}
			for f := range st.Fields() {
				if f == v {
					fields[v.Name()] = true
					return true
				}
			}
			return false
		}
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				fn := "package level"
				if fd, ok := decl.(*ast.FuncDecl); ok {
					fn = enclosingFunctionKey(pkg, fd)
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.AssignStmt:
						for _, lhs := range n.Lhs {
							if sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok {
								if s, ok := pkg.TypesInfo.Selections[sel]; ok && isField(s.Obj()) && fn != caWriter {
									add(&writes, "write", pkg, fn, sel)
								}
							}
						}
					case *ast.CompositeLit:
						for _, elt := range n.Elts {
							kv, ok := elt.(*ast.KeyValueExpr)
							if !ok {
								continue
							}
							if id, ok := kv.Key.(*ast.Ident); ok && isField(pkg.TypesInfo.ObjectOf(id)) && fn != caWriter {
								add(&writes, "write", pkg, fn, kv)
							}
						}
					case *ast.CallExpr:
						if f := calleeFunc(pkg.TypesInfo, n); f != nil && f.Pkg() != nil && funcKey(f) == caWriter {
							add(&calls, "call", pkg, fn, n)
						}
					}
					return true
				})
			}
		}
	}
	return fields, writes, calls
}

// checkCASites returns a message for each site in a function with no row in
// allowed, for each function with more sites than its count, and for each row
// that matched nothing.
func checkCASites(sites []caWriteSite, allowed map[string]caSiteRow) []string {
	by := map[string][]string{}
	for _, s := range sites {
		by[s.function] = append(by[s.function], s.pos)
	}
	var out []string
	for fn, positions := range by {
		slices.Sort(positions)
		row, ok := allowed[fn]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s in %s, which has no row", strings.Join(positions, ", "), fn))
		case len(positions) != row.count:
			out = append(out, fmt.Sprintf("%s has %d site(s) (%s); its row says %d", fn, len(positions), strings.Join(positions, ", "), row.count))
		}
	}
	for fn := range allowed {
		if _, ok := by[fn]; !ok {
			out = append(out, "the row for "+fn+" matched nothing: remove it")
		}
	}
	slices.Sort(out)
	return out
}

// TestCheckCASitesReportsEveryCaseOutsideItsRows asserts that the check
// passes a site its row covers and reports a site in a function with no row,
// a function with more sites than its row says, and a row that matched
// nothing.
func TestCheckCASitesReportsEveryCaseOutsideItsRows(t *testing.T) {
	t.Parallel()
	one := caWriteSite{"pkg.f", "a.go:1:1"}
	rows := map[string]caSiteRow{"pkg.f": {1, "why"}}
	assert.Empty(t, checkCASites([]caWriteSite{one}, rows))
	assert.Equal(t, []string{"b.go:1:1 in pkg.g, which has no row"}, checkCASites([]caWriteSite{one, {"pkg.g", "b.go:1:1"}}, rows))
	assert.Equal(t, []string{"pkg.f has 2 site(s) (a.go:1:1, a.go:2:1); its row says 1"}, checkCASites([]caWriteSite{one, {"pkg.f", "a.go:2:1"}}, rows))
	assert.Equal(t, []string{"the row for pkg.h matched nothing: remove it"}, checkCASites([]caWriteSite{one}, map[string]caSiteRow{"pkg.f": {1, "why"}, "pkg.h": {1, "why"}}))
}
