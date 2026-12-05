package conformance

import (
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// profileObjectWriters are the functions of non-test files allowed to write
// the profile object of an envelope, by what they write, each as "path
// function".
var profileObjectWriters = map[string]map[string]bool{
	// The envelope builders: each sets the envelope's key from the run's
	// object on runtime.IO.
	"SetProfile": {
		"internal/runtime/pipeline.go renderResult":   true,
		"internal/runtime/pipeline.go renderEffect":   true,
		"internal/runtime/pipeline.go RenderErrorFor": true,
	},
	// The envelope's two keys are set only by Envelope.SetProfile.
	"envelope key": {
		"internal/output/profile.go Envelope.SetProfile": true,
	},
	// The run's object is built only by the CLI layer, before the command
	// runs, and handed to the pipeline on runtime.IO.
	"object": {
		"internal/cli/resultprofile.go newProfileObject":  true,
		"internal/cli/resultprofile.go profileObject.set": true,
	},
	"IO.Profile": {
		"internal/cli/engine.go adaptEntry":           true,
		"internal/runtime/pipeline.go RenderErrorFor": true,
		"internal/runtime/pipeline.go WriteErrorFor":  true,
	},
}

// profileObjectSetters are the methods of runtime.RunProfile, as calleeOf
// names them, whose result SetProfile is given: the object of the run, in the
// form of what is rendered.
var profileObjectSetters = map[string]bool{
	runtimePackage + ".RunProfile.forResult":  true,
	runtimePackage + ".RunProfile.forPreview": true,
	runtimePackage + ".RunProfile.forError":   true,
}

// The packages and types the one writer is made of.
const (
	outputPackage  = modulePrefix + "internal/output"
	runtimePackage = modulePrefix + "internal/runtime"
)

// TestOnlyThePipelineWritesTheProfileObject asserts, by a type-checked scan
// of every non-test Go file, that the profile object of an envelope has one
// writer: SetProfile is called only by the pipeline's envelope builders, each
// with the object runtime.IO carries; the envelope's Profile and PluginLogin
// fields are set (by an assignment or in an output.Envelope literal, whatever
// the variable is named) only by SetProfile; the object is built (an
// output.Profile literal, its type written or left out, runtime.NewRunProfile
// or RunProfile.Set) only by the CLI layer's builder and the object's own
// methods; runtime.IO's Profile is set only where the CLI layer hands the
// object to the pipeline and where RenderErrorFor and WriteErrorFor copy it,
// which each do from the run state they are given. A write through a pointer
// to one of those fields is not seen.
func TestOnlyThePipelineWritesTheProfileObject(t *testing.T) {
	t.Parallel()
	pkgs, err := fieldManagerPackages()
	require.NoError(t, err)
	wd, err := os.Getwd()
	require.NoError(t, err)
	used := map[string]bool{}
	var stray []string
	copies := map[string]bool{}
	for _, pkg := range pkgs {
		for _, w := range profileObjectWrites(pkg, wd) {
			if w.what == "copy" {
				copies[w.key] = true
				continue
			}
			if w.what == "bad argument" {
				stray = append(stray, "SetProfile not given the run's object at "+w.pos)
				continue
			}
			if profileObjectWriters[w.what][w.key] {
				used[w.what+" "+w.key] = true
				continue
			}
			stray = append(stray, w.what+" at "+w.pos+" in "+w.key)
		}
	}
	assert.Empty(t, stray, "the profile object written outside its one writer")
	for what, rows := range profileObjectWriters {
		for key := range rows {
			assert.True(t, used[what+" "+key], "profileObjectWriters row %q for %s matched nothing; remove it", key, what)
		}
	}
	for _, f := range []string{"RenderErrorFor", "WriteErrorFor"} {
		assert.True(t, copies["internal/runtime/pipeline.go "+f], "%s copies the run's object from the run state it is given (Profile: remedy.Profile)", f)
	}
}

// profileObjectWrite is one write of the profile object: what it writes (a
// key of profileObjectWriters, "copy" for runtime.IO's Profile set from
// remedy.Profile, "bad argument" for a SetProfile not given the run's
// object), the "path function" key of the function and its position.
type profileObjectWrite struct{ what, key, pos string }

// profileObjectWrites is every write of the profile object in the non-test
// files of pkg.
func profileObjectWrites(pkg *packages.Package, wd string) []profileObjectWrite {
	info := pkg.TypesInfo
	var out []profileObjectWrite
	for _, f := range pkg.Syntax {
		name := pkg.Fset.Position(f.Pos()).Filename
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		rel, err := filepath.Rel(wd, name)
		if err != nil {
			rel = name
		}
		rel = filepath.ToSlash(rel)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := rel + " " + selectionFuncName(fd)
			note := func(what string, n ast.Node) {
				out = append(out, profileObjectWrite{what: what, key: key, pos: pkg.Fset.Position(n.Pos()).String()})
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.CallExpr:
					switch calleeOf(info, v) {
					case outputPackage + ".Envelope.SetProfile":
						note("SetProfile", v)
						if !givesTheRunsObject(info, v) {
							note("bad argument", v)
						}
					case runtimePackage + ".NewRunProfile", runtimePackage + ".RunProfile.Set":
						note("object", v)
					}
				case *ast.AssignStmt:
					for _, lhs := range v.Lhs {
						sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
						if !ok {
							continue
						}
						s, ok := info.Selections[sel]
						if !ok || s.Kind() != types.FieldVal {
							continue
						}
						if what := profileFieldWrite(namedTypeOf(fieldOwner(s)), sel.Sel.Name); what != "" {
							note(what, v)
						}
					}
				case *ast.CompositeLit:
					owner := namedTypeOf(info.TypeOf(v))
					if owner == outputPackage+".Profile" {
						note("object", v)
					}
					for _, elt := range v.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						field, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						what := profileFieldWrite(owner, field.Name)
						if what == "" {
							continue
						}
						note(what, v)
						if val, ok := kv.Value.(*ast.SelectorExpr); what == "IO.Profile" && ok && val.Sel.Name == "Profile" && isIdent(val.X, "remedy") {
							note("copy", v)
						}
					}
				}
				return true
			})
		}
	}
	return out
}

// profileFieldWrite is what a write of the field named field of the type
// owner writes, "" for a field that is not the profile object.
func profileFieldWrite(owner, field string) string {
	switch {
	case owner == outputPackage+".Envelope" && (field == "Profile" || field == "PluginLogin"):
		return "envelope key"
	case owner == runtimePackage+".IO" && field == "Profile":
		return "IO.Profile"
	}
	return ""
}

// givesTheRunsObject reports whether the SetProfile call is given a call of
// one of profileObjectSetters' methods, which the type of the callee decides:
// a method of another type with the same name is not the run's object.
func givesTheRunsObject(info *types.Info, call *ast.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}
	arg, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr)
	return ok && profileObjectSetters[calleeOf(info, arg)]
}

// calleeOf is the function call calls as "package.Name" or
// "package.Type.Name" for a method, "" when it is not a named function.
func calleeOf(info *types.Info, call *ast.CallExpr) string {
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return ""
	}
	fn, ok := info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig != nil && sig.Recv() != nil {
		if recv := namedTypeOf(sig.Recv().Type()); recv != "" {
			return recv + "." + fn.Name()
		}
	}
	return fn.Pkg().Path() + "." + fn.Name()
}

// namedTypeOf is t's named type, through a pointer, as "package.Type", ""
// for any other type.
func namedTypeOf(t types.Type) string {
	if t == nil {
		return ""
	}
	n, ok := derefType(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return ""
	}
	return n.Obj().Pkg().Path() + "." + n.Obj().Name()
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}
