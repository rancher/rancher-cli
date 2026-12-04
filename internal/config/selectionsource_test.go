package config

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// selectionSourceWording is the wording each selection source gives: where
// the name came from, how the run typed it, and how the unknown-name message
// says where it came from. A source added without a row fails
// TestEverySelectionSourceHasItsOwnWording.
var selectionSourceWording = map[SelectionSource]struct{ where, typed, given string }{
	SelectedByDefault:  {"no selection", "no selection", "given with no selection"},
	SelectedByFlag:     {"--profile", "--profile 'x'", "given with --profile"},
	SelectedByVariable: {EnvProfile, EnvProfile + "='x'", "given with " + EnvProfile},
	SelectedByArgument: {"the name argument", "the name argument 'x'", "given as the name argument"},
}

// TestEverySelectionSourceHasItsOwnWording asserts Where, typed and the
// unknown-name message for every value of SelectionSource below
// selectionSourceEnd: a source added without a row fails, and none reads as
// another.
func TestEverySelectionSourceHasItsOwnWording(t *testing.T) {
	t.Parallel()
	for src := range selectionSourceEnd {
		want, ok := selectionSourceWording[src]
		require.True(t, ok, "source %d has no row", src)
		sel := Selection{Name: "x", Source: src}
		assert.Equal(t, want.where, sel.Where(), "source %d", src)
		assert.Equal(t, want.typed, sel.typed(), "source %d", src)
		cfg := &Config{Profiles: map[string]Server{"prod": {URL: "https://r.example"}}}
		require.ErrorContains(t, cfg.ErrUnknownProfile(sel), "no profile named 'x' ("+want.given+")")
	}
	assert.Len(t, selectionSourceWording, int(selectionSourceEnd), "a row for a value that is no source")
	wheres := map[string]bool{}
	for _, w := range selectionSourceWording {
		assert.False(t, wheres[w.where], "two sources read %q", w.where)
		wheres[w.where] = true
	}
}

// TestEverySelectionSourceIsDeclaredBeforeTheEndMarker asserts that every
// constant of type SelectionSource in the package's source files is declared
// in one const block that ends with selectionSourceEnd: a source declared
// after the marker, or in another block, would have no row to check.
func TestEverySelectionSourceIsDeclaredBeforeTheEndMarker(t *testing.T) {
	t.Parallel()
	blocks := constBlocksOfType(t, "SelectionSource")
	require.Len(t, blocks, 1, "the constants of type SelectionSource are declared in one block: %v", blocks)
	block := blocks[0]
	assert.Equal(t, "selectionSourceEnd", block[len(block)-1], "selectionSourceEnd is the last constant of the block: %v", block)
	assert.Len(t, block, int(selectionSourceEnd)+1, "every constant of the block is a source below the marker: %v", block)
}

// constBlocksOfType is the names of the constants of type typeName that each
// const block of the package's non-test source files for this platform
// declares, in order. The type of each constant comes from go/types, which
// gives a constant its type whatever the form of its declaration: a type
// written beside the name, a converted value, a value computed from another
// constant of the type, or a spec that repeats the one before it. Imports
// are not loaded: a constant of a type declared in this package does not
// need them, and the errors of the code that does are ignored.
func constBlocksOfType(t *testing.T, typeName string) [][]string {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		match, err := build.Default.MatchFile(".", path)
		require.NoError(t, err)
		if !match {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		files = append(files, f)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}}
	conf := types.Config{
		Importer: importerFunc(func(path string) (*types.Package, error) {
			return nil, fmt.Errorf("%s is not loaded", path)
		}),
		Error: func(error) {},
	}
	pkg, _ := conf.Check("config", fset, files, info)
	typ, ok := pkg.Scope().Lookup(typeName).(*types.TypeName)
	require.True(t, ok, "the package declares the type %s", typeName)
	var blocks [][]string
	for _, f := range files {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			var names []string
			for _, spec := range gd.Specs {
				for _, n := range spec.(*ast.ValueSpec).Names {
					if c, ok := info.Defs[n].(*types.Const); ok && types.Identical(c.Type(), typ.Type()) {
						names = append(names, n.Name)
					}
				}
			}
			if len(names) > 0 {
				blocks = append(blocks, names)
			}
		}
	}
	return blocks
}

// importerFunc is a types.Importer made of a function.
type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// TestAKubectlLoginNamedAsTheArgumentSaysWhatItIs asserts the unknown-name
// message of a name argument that is a plugin login's: NOT_FOUND with the
// profiles as candidates, and a clause that says auth status does not check
// it and names the logout that clears its stored credential; a --profile of
// that name has no such clause.
func TestAKubectlLoginNamedAsTheArgumentSaysWhatItIs(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Profiles:     map[string]Server{"prod": {URL: "https://r.example"}},
		PluginLogins: map[string]Server{"exec-login-r": {URL: "https://r.example"}},
	}
	ce := cfg.ErrUnknownProfile(NewArgumentSelection("exec-login-r"))
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	require.ErrorContains(t, ce, "no profile named 'exec-login-r' (given as the name argument); 'exec-login-r' is a kubectl login, which auth status does not check; the stored credential of a kubectl login is cleared with: ")
	require.ErrorContains(t, ce, LogoutHintFor("exec-login-r").String())
	require.Len(t, ce.Candidates, 1)
	assert.Equal(t, "prod", ce.Candidates[0].ID)

	flag := cfg.ErrUnknownProfile(Selection{Name: "exec-login-r", Source: SelectedByFlag})
	assert.NotContains(t, flag.Message, "kubectl login")
}
