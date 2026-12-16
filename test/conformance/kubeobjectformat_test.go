package conformance

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

const kubeObjectFormatDir = "test/conformance/testdata/kubeobjectformat"

// kubeObjectFormatRow allows the findings of one call: the function that
// contains the call and the function it calls, both as types.Func.FullName
// writes them, and why the object cannot be formatted there. A callee that
// prints (fmt, log, slog, or any function that takes a format and arguments)
// also needs the argument, as the source text of the expression, so that the
// row allows one value and never every print in the function.
type kubeObjectFormatRow struct {
	function string
	callee   string
	argument string
	reason   string
}

// kubeObjectFormatAllowlist has one row for each call the scan reports and
// that cannot format its argument. A row for a dependency function would go
// stale with a dependency update; none exists.
var kubeObjectFormatAllowlist = []kubeObjectFormatRow{
	{
		function: modulePrefix + "internal/engine/kubeconfig.writeKubeconfig",
		callee:   modulePrefix + "internal/yamlwrite.Marshal",
		reason:   "it encodes the value to JSON and never formats it",
	},
}

// kubeObjectFinding is one argument of a call that formats a value reaching a
// Kubernetes object.
type kubeObjectFinding struct {
	position string
	function string
	callee   string
	printing bool
	argument string
	argType  string
	path     string
	object   bool
}

// String is the finding as the test reports it, with the way to fix it.
func (f kubeObjectFinding) String() string {
	reaches := "a pointer whose String method dereferences nil when the pointer is nil"
	if f.object {
		reaches = "an interface that can hold a Kubernetes object, whose String method can dereference nil"
	}
	at := "is"
	if f.path != "" {
		at = "reaches, at " + f.path + ","
	}
	msg := fmt.Sprintf("%s: %s passes %s (type %s) to %s, and the type %s %s; "+
		"format the object's name, not the object (GetNamespace()/GetName(), the GVK, or the field you need); %%T and %%p are safe",
		f.position, f.function, f.argument, f.argType, f.callee, at, reaches)
	if f.object && (strings.HasSuffix(f.path, "{v}") || strings.HasSuffix(f.path, "{k}")) {
		msg += "; the map can hold any Kubernetes object, whose String may fail even when it is usually runtime.Unknown"
	}
	if f.printing {
		msg += "; a row for a printing function allows one argument at one call, so prefer formatting the name"
	}
	return msg
}

// kubeObjectReacher finds, for a type, a pointer whose String, Error, Format
// or GoString method dereferences nil, or an interface that can hold a
// Kubernetes object, among what fmt reads when it formats a value of the
// type: exported struct fields, the fields of an embedded struct value
// (fmt reads them even when the embedded type is unexported), slice and array
// elements, map keys and values, and the element of a pointer. It does not
// follow another unexported field, nor an embedded pointer.
type kubeObjectReacher struct {
	negative map[*types.Named]bool
}

// kubeObjectWalkLimit is the depth of one path after which walk panics.
// The visited set ends every walk of a recursive type after one step per
// named type, so no real type is near it; a walk that reaches it has lost
// the visited set, and the panic says so at once.
const kubeObjectWalkLimit = 1000

func newKubeObjectReacher() *kubeObjectReacher {
	return &kubeObjectReacher{negative: map[*types.Named]bool{}}
}

// reach returns the path from t to the first such type it finds, written as
// field names, [] for an element, {k} for a map key and {v} for a map value,
// and whether the type is an interface of objects.
func (r *kubeObjectReacher) reach(t types.Type) (route string, object, found bool) {
	visited := map[*types.Named]bool{}
	route, object, found = r.walk(t, "", visited, 0)
	if !found {
		// Every type visited has nothing below it that the walk did not see,
		// so each one reaches none. A result for a type found while the walk
		// is inside a cycle would be wrong, so only a walk with no result
		// records anything.
		for n := range visited {
			r.negative[n] = true
		}
	}
	return route, object, found
}

func (r *kubeObjectReacher) walk(t types.Type, route string, visited map[*types.Named]bool, depth int) (string, bool, bool) {
	if depth > kubeObjectWalkLimit {
		panic("kubeObjectReacher.walk does not end: the visited set did not stop a cycle of types")
	}
	t = types.Unalias(t)
	if n, ok := t.(*types.Named); ok {
		if r.negative[n] || visited[n] {
			return "", false, false
		}
		visited[n] = true
		if objectInterface(n) {
			return route, true, true
		}
	}
	if p, ok := t.(*types.Pointer); ok && nilDereferencingString(p) {
		return route, false, true
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return r.walk(u.Elem(), route, visited, depth+1)
	case *types.Slice:
		return r.walk(u.Elem(), route+"[]", visited, depth+1)
	case *types.Array:
		return r.walk(u.Elem(), route+"[]", visited, depth+1)
	case *types.Map:
		if p, o, ok := r.walk(u.Key(), route+"{k}", visited, depth+1); ok {
			return p, o, true
		}
		return r.walk(u.Elem(), route+"{v}", visited, depth+1)
	case *types.Struct:
		for field := range u.Fields() {
			if !field.Exported() && !embeddedStruct(field) {
				continue
			}
			if p, o, ok := r.walk(field.Type(), route+"."+field.Name(), visited, depth+1); ok {
				return p, o, true
			}
		}
	}
	return "", false, false
}

// embeddedStruct reports whether field is an embedded field whose type is a
// struct value. fmt reads the exported fields of such a field even when its
// type is unexported.
func embeddedStruct(field *types.Var) bool {
	if !field.Embedded() {
		return false
	}
	_, ok := types.Unalias(field.Type()).Underlying().(*types.Struct)
	return ok
}

// objectInterface reports whether n is an interface type that can hold a
// Kubernetes object: it has GetObjectKind, DeepCopyObject or
// GetDeletionTimestamp (runtime.Object, metav1.Object, client.Object).
func objectInterface(n *types.Named) bool {
	iface, ok := n.Underlying().(*types.Interface)
	if !ok {
		return false
	}
	for method := range iface.Methods() {
		switch method.Name() {
		case "GetObjectKind", "DeepCopyObject", "GetDeletionTimestamp":
			return true
		}
	}
	return false
}

// nilDereferencingString reports whether the method set of the pointer type p
// has String, Error, Format or GoString selected through an embedded field
// from a method with a value receiver. Calling it on a nil pointer reads the
// embedded field at a nil address, a hardware fault the runtime turns into a
// panic; fmt recovers it, after the fault. *metav1.Time and *metav1.MicroTime
// are such types. A method declared directly on the type with a value
// receiver panics in Go code instead, and a method with a pointer receiver
// takes the nil pointer without reading it.
func nilDereferencingString(p *types.Pointer) bool {
	ms := types.NewMethodSet(p)
	for name, params := range map[string]int{"String": 0, "Error": 0, "GoString": 0, "Format": 2} {
		sel := ms.Lookup(nil, name)
		if sel == nil || len(sel.Index()) < 2 {
			continue
		}
		fn, ok := sel.Obj().(*types.Func)
		if !ok {
			continue
		}
		sig, ok := fn.Type().(*types.Signature)
		if !ok || sig.Recv() == nil || sig.Params().Len() != params {
			continue
		}
		if _, pointer := types.Unalias(sig.Recv().Type()).(*types.Pointer); !pointer {
			return true
		}
	}
	return false
}

// verbCallsNoMethod reports whether a verb formats its argument without
// calling a method of it: %T prints the type, %p the address, and a * takes a
// width or precision that is never printed.
func verbCallsNoMethod(verb rune) bool {
	return strings.ContainsRune("Tp*", verb)
}

// formatCallsMethod returns, for each of nargs arguments that follow a
// format, whether fmt may call a method of it: a verb other than the ones
// verbCallsNoMethod lists consumes it, or no verb does (fmt prints it as an
// extra argument with %v). A format that is not a constant calls a method of
// every argument.
func formatCallsMethod(format string, constantFormat bool, nargs int) []bool {
	calls := make([]bool, nargs)
	if !constantFormat {
		for i := range calls {
			calls[i] = true
		}
		return calls
	}
	consumed := make([]bool, nargs)
	argNum := 0
	use := func(verb rune) {
		if argNum >= 0 && argNum < nargs {
			consumed[argNum] = true
			if !verbCallsNoMethod(verb) {
				calls[argNum] = true
			}
		}
		argNum++
	}
	i := 0
	index := func() {
		if i >= len(format) || format[i] != '[' {
			return
		}
		end := strings.IndexByte(format[i:], ']')
		if end < 0 {
			return
		}
		if n, err := strconv.Atoi(format[i+1 : i+end]); err == nil && n >= 1 {
			argNum = n - 1
		}
		i += end + 1
	}
	digits := func() {
		for i < len(format) && format[i] >= '0' && format[i] <= '9' {
			i++
		}
	}
	for i < len(format) {
		if format[i] != '%' {
			i++
			continue
		}
		i++
		for i < len(format) && strings.IndexByte("#0+- ", format[i]) >= 0 {
			i++
		}
		index()
		if i < len(format) && format[i] == '*' {
			use('*')
			i++
		} else {
			digits()
		}
		if i < len(format) && format[i] == '.' {
			i++
			index()
			if i < len(format) && format[i] == '*' {
				use('*')
				i++
			} else {
				digits()
			}
		}
		index()
		if i >= len(format) {
			break
		}
		verb, size := utf8.DecodeRuneInString(format[i:])
		i += size
		if verb == '%' {
			continue
		}
		use(verb)
	}
	for i := range calls {
		if !consumed[i] {
			calls[i] = true
		}
	}
	return calls
}

// calledObject returns the function, method or variable a call calls, or nil.
func calledObject(info *types.Info, call *ast.CallExpr) types.Object {
	fun := ast.Unparen(call.Fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = f.X
	case *ast.IndexListExpr:
		fun = f.X
	}
	switch f := fun.(type) {
	case *ast.Ident:
		return info.Uses[f]
	case *ast.SelectorExpr:
		if sel := info.Selections[f]; sel != nil {
			return sel.Obj()
		}
		return info.Uses[f.Sel]
	}
	return nil
}

// emptyInterfaceType reports whether t is an interface with no methods, as
// any is. A type parameter is not one.
func emptyInterfaceType(t types.Type) bool {
	t = types.Unalias(t)
	if _, ok := t.(*types.TypeParam); ok {
		return false
	}
	iface, ok := t.Underlying().(*types.Interface)
	return ok && iface.Empty()
}

// hasEmptyInterfaceParameter reports whether a parameter of sig, or the
// element of its variadic parameter, is an empty interface.
func hasEmptyInterfaceParameter(sig *types.Signature) bool {
	for i := range sig.Params().Len() {
		if parameterType(sig, i) != nil && emptyInterfaceType(parameterType(sig, i)) {
			return true
		}
	}
	return false
}

// parameterType returns the type of the parameter that receives argument j of
// a call of sig: the element type for an argument of the variadic parameter.
func parameterType(sig *types.Signature, j int) types.Type {
	params := sig.Params()
	n := params.Len()
	if sig.Variadic() && j >= n-1 {
		if s, ok := params.At(n - 1).Type().(*types.Slice); ok {
			return s.Elem()
		}
		return nil
	}
	if j < n {
		return params.At(j).Type()
	}
	return nil
}

// formattingCallee returns what call calls, whether the callee prints, and
// whether the call may format its arguments at all: a function of fmt that prints
// (not the Scan family), a function or method of log or log/slog, any callee
// that takes a format string and arguments, and a function or method of this
// module with a parameter of an empty interface type, which may format it
// later. A callee of another package that stores or encodes its arguments
// is not one.
func formattingCallee(info *types.Info, call *ast.CallExpr) (obj types.Object, printing, formatting bool) {
	if i, o := formatArgument(info, call); i >= 0 && i < len(call.Args) {
		return o, true, true
	}
	fn, ok := calledObject(info, call).(*types.Func)
	if !ok || fn.Pkg() == nil {
		return nil, false, false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return nil, false, false
	}
	pkgPath, name := fn.Pkg().Path(), fn.Name()
	switch {
	case pkgPath == "fmt" && sig.Recv() == nil &&
		(strings.HasPrefix(name, "Print") || strings.HasPrefix(name, "Sprint") ||
			strings.HasPrefix(name, "Fprint") || strings.HasPrefix(name, "Append") || name == "Errorf"):
		return fn, true, true
	case pkgPath == "log" || pkgPath == "log/slog":
		return fn, true, true
	case strings.HasPrefix(pkgPath, modulePrefix) && hasEmptyInterfaceParameter(sig):
		return fn, false, true
	}
	return nil, false, false
}

// allowlistCalleeName is the name a row of the allowlist uses for a callee.
func allowlistCalleeName(obj types.Object) string {
	switch o := obj.(type) {
	case nil:
		return "(function value)"
	case *types.Func:
		return o.FullName()
	}
	if obj.Pkg() == nil {
		return obj.Name()
	}
	return obj.Pkg().Path() + "." + obj.Name()
}

// operandType is the static type of an argument. An argument that converts
// a value to an interface type is read as the value it converts.
func operandType(info *types.Info, arg ast.Expr) types.Type {
	for {
		e := ast.Unparen(arg)
		call, ok := e.(*ast.CallExpr)
		if ok && len(call.Args) == 1 && info.Types[call.Fun].IsType() {
			if _, isInterface := info.TypeOf(call.Fun).Underlying().(*types.Interface); isInterface {
				arg = call.Args[0]
				continue
			}
		}
		return info.TypeOf(e)
	}
}

// kubeObjectFunction is the name of the function that contains a
// declaration, as types.Func.FullName writes it, or "<package path>.<package
// level>" for a declaration that is not a function. A function literal
// belongs to the function that declares it.
func kubeObjectFunction(pkg *packages.Package, decl ast.Decl) string {
	if fd, ok := decl.(*ast.FuncDecl); ok {
		if fn, ok := pkg.TypesInfo.Defs[fd.Name].(*types.Func); ok {
			return fn.FullName()
		}
	}
	return pkg.PkgPath + ".<package level>"
}

// kubeObjectFormatFindings returns every argument of a call in the non-test
// files of pkgs that may be formatted with a method call and whose type
// reaches a Kubernetes object, and the number of files read. A file that
// several loads of pkgs share is read once and a call in it is reported once.
// root is the module root, which positions are relative to.
func kubeObjectFormatFindings(pkgs []*packages.Package, root string) (findings []kubeObjectFinding, files int) {
	reacher := newKubeObjectReacher()
	seenFiles := map[string]bool{}
	seenFindings := map[string]bool{}
	for _, pkg := range pkgs {
		info := pkg.TypesInfo
		for _, f := range pkg.Syntax {
			if filename := pkg.Fset.Position(f.Pos()).Filename; !seenFiles[filename] {
				seenFiles[filename] = true
				files++
			}
			for _, decl := range f.Decls {
				function := kubeObjectFunction(pkg, decl)
				ast.Inspect(decl, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					if tv := info.Types[call.Fun]; tv.IsType() || tv.IsBuiltin() {
						return true
					}
					callee, printing, formatting := formattingCallee(info, call)
					if !formatting {
						return true
					}
					sig, ok := types.Unalias(info.TypeOf(call.Fun)).Underlying().(*types.Signature)
					if !ok {
						return true
					}
					formatAt, _ := formatArgument(info, call)
					if formatAt >= len(call.Args) {
						formatAt = -1
					}
					var calls []bool
					if formatAt >= 0 {
						format, constantFormat := "", false
						if tv := info.Types[call.Args[formatAt]]; tv.Value != nil && tv.Value.Kind() == constant.String {
							format, constantFormat = constant.StringVal(tv.Value), true
						}
						calls = formatCallsMethod(format, constantFormat, len(call.Args)-formatAt-1)
					}
					for j, arg := range call.Args {
						if call.Ellipsis.IsValid() && j == len(call.Args)-1 {
							continue
						}
						if pt := parameterType(sig, j); pt == nil || !emptyInterfaceType(pt) {
							continue
						}
						if formatAt >= 0 && j > formatAt && !calls[j-formatAt-1] {
							continue
						}
						t := operandType(info, arg)
						if t == nil {
							continue
						}
						route, object, found := reacher.reach(t)
						if !found {
							continue
						}
						position := pkg.Fset.Position(call.Pos())
						rel, err := filepath.Rel(root, position.Filename)
						if err != nil {
							rel = position.Filename
						}
						pos := fmt.Sprintf("%s:%d:%d", filepath.ToSlash(rel), position.Line, position.Column)
						key := pos + "|" + strconv.Itoa(j)
						if seenFindings[key] {
							continue
						}
						seenFindings[key] = true
						findings = append(findings, kubeObjectFinding{
							position: pos,
							function: function,
							callee:   allowlistCalleeName(callee),
							printing: printing,
							argument: types.ExprString(arg),
							argType:  types.TypeString(t, func(p *types.Package) string { return p.Name() }),
							path:     route,
							object:   object,
						})
					}
					return true
				})
			}
		}
	}
	return findings, files
}

// applyKubeObjectFormatAllowlist returns the findings no row allows and the
// problems of the rows: a row with no reason, a row for a printing callee with
// no argument (it would allow every print in the function), and a row that
// matches no finding (stale).
func applyKubeObjectFormatAllowlist(findings []kubeObjectFinding, rows []kubeObjectFormatRow) (remaining []kubeObjectFinding, problems []string) {
	used := make([]bool, len(rows))
	for _, f := range findings {
		excused := false
		for i, row := range rows {
			if row.function != f.function || row.callee != f.callee {
				continue
			}
			if row.argument != "" && !f.printing || row.argument != f.argument && f.printing {
				continue
			}
			used[i] = true
			excused = true
			break
		}
		if !excused {
			remaining = append(remaining, f)
		}
	}
	for i, row := range rows {
		name := row.function + " calling " + row.callee
		everyPrint := row.argument == "" && slices.ContainsFunc(findings, func(f kubeObjectFinding) bool {
			return f.printing && f.function == row.function && f.callee == row.callee
		})
		switch {
		case everyPrint:
			problems = append(problems, fmt.Sprintf("the row for %s has no argument: a row for a printing function allows one argument at one call", name))
		case !used[i]:
			problems = append(problems, fmt.Sprintf("the row for %s matches nothing: remove it", name))
		}
		if strings.TrimSpace(row.reason) == "" {
			problems = append(problems, fmt.Sprintf("the row for %s has no reason", name))
		}
	}
	return remaining, problems
}

// TestNoProductionCodeFormatsAKubernetesObject asserts that no non-test code
// of the module passes a Kubernetes object to a call that may format it with
// a method call. fmt calls String on a pointer inside the value it prints, and
// the String method of *metav1.Time (and of every pointer that promotes one
// from an embedded value) reads through a nil pointer: a hardware fault the
// runtime recovers from, which can corrupt memory on some Windows hosts. The
// generated String of every API type reaches one, so %v, %+v, %s and %q of an
// object, of a pointer to one or of a value that contains one run it; %T and
// %p do not. A call is one when its callee is a function of fmt that prints, a
// function of log or log/slog, a callee that takes a format string and
// arguments, or a function or method of the module with a parameter of an
// empty interface type (a function that may format later). A value is an
// object when its static type is, or reaches through exported fields,
// elements, map keys and values and pointers, such a pointer or an interface
// with GetObjectKind, DeepCopyObject or GetDeletionTimestamp. Every system the
// release builds is read, _windows.go files included, which the fault-check
// job cannot see. A finding needs a row of kubeObjectFormatAllowlist with the
// reason.
//
// The scan does not see a value stored in an any or an error first and
// formatted later, including a value whose static type is any or error and
// contains an object it did not convert itself; an argument whose type is a
// type parameter; reflection; code in dependencies (a dependency function that
// stores or encodes its arguments is not checked by design); or other ways to
// the same fault: net/http recovers a handler panic and text/template recovers
// a method call; a dependency function that prints its arguments with fmt
// without a format (klog.Info, (*cobra.Command).Println); and a call through a
// function value or a struct field whose type is not printf-shaped but takes an
// any parameter. The fault-check job is the run-time check for the test paths.
// If a Kubernetes release gives *metav1.Time a String method that handles nil,
// the metaTime fixture fails, which says the rule needs a look.
func TestNoProductionCodeFormatsAKubernetesObject(t *testing.T) {
	t.Parallel()
	pkgs, err := discardScanPackages()
	require.NoError(t, err)
	root, err := os.Getwd()
	require.NoError(t, err)
	findings, files := kubeObjectFormatFindings(pkgs, root)
	assert.Greater(t, files, 100, "the scan read too few files")
	remaining, problems := applyKubeObjectFormatAllowlist(findings, kubeObjectFormatAllowlist)
	for _, f := range remaining {
		problems = append(problems, f.String())
	}
	assert.Empty(t, problems)
}

// kubeObjectFormatFixtures reads the fixture package the way the module is read.
var kubeObjectFormatFixtures = sync.OnceValues(func() ([]*packages.Package, error) {
	return loadDiscardPackages("./" + kubeObjectFormatDir + "/...")
})

// kubeObjectFormatFixtureRows allow two of the fixture calls.
var kubeObjectFormatFixtureRows = []kubeObjectFormatRow{
	{
		function: modulePrefix + kubeObjectFormatDir + ".allowedCall",
		callee:   modulePrefix + kubeObjectFormatDir + ".takesAny",
		reason:   "the fixture function does not format its argument",
	},
	{
		function: modulePrefix + kubeObjectFormatDir + ".allowedPrint",
		callee:   "fmt.Errorf",
		argument: "a",
		reason:   "the fixture allows one argument",
	},
}

// kubeObjectFormatFixtureCounts lists every function of the fixture package
// and how many findings the scan reports in it after the fixture rows.
var kubeObjectFormatFixtureCounts = map[string]int{
	"metaTime":                  1,
	"microTime":                 1,
	"typedObject":               8,
	"printFamily":               8,
	"scanFamily":                0,
	"spread":                    0,
	"wrapper":                   1,
	"takesAny":                  0,
	"anyParam":                  1,
	"typeVerb":                  3,
	"nonConstant":               1,
	"conversion":                0,
	"convertedPrinted":          1,
	"storedFirst":               0,
	"objectInterface":           2,
	"unstructuredObject":        0,
	"names":                     0,
	"promoted":                  1,
	"directValue":               0,
	"unexported":                0,
	"embeddedUnexported":        1,
	"embeddedUnexportedPointer": 0,
	"unexportedStruct":          0,
	"recursiveHazard":           1,
	"recursiveClean":            0,
	"recursiveTwice":            0,
	"openCycle":                 1,
	"mutualRecursion":           1,
	"containers":                3,
	"embedded":                  1,
	"kubeconfigExtensions":      1,
	"allowedCall":               0,
	"notAllowedCall":            1,
	"allowedPrint":              1,
	"windowsFormat":             1,
}

// kubeObjectFormatDeclared returns the names of the functions declared in
// the fixture package, from every load.
func kubeObjectFormatDeclared(pkgs []*packages.Package) []string {
	var names []string
	for _, pkg := range pkgs {
		if path.Base(pkg.PkgPath) != "kubeobjectformat" {
			continue
		}
		for _, f := range pkg.Syntax {
			for _, decl := range f.Decls {
				if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil && !slices.Contains(names, fd.Name.Name) {
					names = append(names, fd.Name.Name)
				}
			}
		}
	}
	return names
}

// TestKubernetesObjectFormatScanFixtures asserts the scan on the fixture
// package, which is type-checked for every system and never built: it reports
// a nil-able *metav1.Time and *metav1.MicroTime field, a Pod and a pointer to
// one with %v, %+v, %s and %q, the printing functions of fmt, log and slog, a
// wrapper that takes a format and arguments, a function with an any
// parameter, an interface of objects, a type that promotes a String method
// from an embedded value, an exported embedded or contained object in
// slices, arrays and maps, a kubeconfig cluster (its extensions are typed
// objects), a format that is not a constant, an argument that no verb
// consumes, a conversion of an object to any that is printed, and a finding
// in a file only windows builds, an embedded unexported struct value that
// contains one, a self-recursive type and two types that contain each other.
// The functions openCycle and mutualRecursion use the same two types and must
// stay in that order: the scan shares one memo and reads functions in source
// order, so only the later one shows a wrong result inside an open cycle.
// It accepts %T and %p (with %% and a * before
// them), a call that spreads its arguments, a Scan function, a conversion or
// append on its own, a value stored in an any first (a documented blind spot),
// unstructured objects, names, an unexported field, an embedded unexported
// struct pointer, an unexported field that is not embedded, a recursive type
// that contains no object (formatted twice), and a *time.Time, whose String
// method panics in Go code. The rows allow one call, and one argument of
// another.
func TestKubernetesObjectFormatScanFixtures(t *testing.T) {
	t.Parallel()
	pkgs, err := kubeObjectFormatFixtures()
	require.NoError(t, err)
	root, err := os.Getwd()
	require.NoError(t, err)
	findings, _ := kubeObjectFormatFindings(pkgs, root)
	remaining, problems := applyKubeObjectFormatAllowlist(findings, kubeObjectFormatFixtureRows)
	assert.Empty(t, problems)
	got := map[string]int{}
	for _, name := range kubeObjectFormatDeclared(pkgs) {
		got[name] = 0
	}
	for _, f := range remaining {
		got[strings.TrimPrefix(f.function, modulePrefix+kubeObjectFormatDir+".")]++
	}
	assert.Equal(t, kubeObjectFormatFixtureCounts, got)
}

// TestKubernetesObjectFormatFixturesAreAllListed asserts every function of
// the fixture package, of every system, is in kubeObjectFormatFixtureCounts.
func TestKubernetesObjectFormatFixturesAreAllListed(t *testing.T) {
	t.Parallel()
	pkgs, err := kubeObjectFormatFixtures()
	require.NoError(t, err)
	var listed []string
	for name := range kubeObjectFormatFixtureCounts {
		listed = append(listed, name)
	}
	assert.ElementsMatch(t, listed, kubeObjectFormatDeclared(pkgs))
}

// TestKubernetesObjectFormatAllowlistRules asserts the rules on the rows: a
// finding with no row is reported, a row that matches nothing is stale, a row
// with no reason fails, a row for a printing function with no argument fails
// and allows nothing, and a row for a printing function allows only the
// argument it lists.
func TestKubernetesObjectFormatAllowlistRules(t *testing.T) {
	t.Parallel()
	plain := kubeObjectFinding{function: "a.f", callee: "b.g"}
	printing := kubeObjectFinding{function: "a.f", callee: "fmt.Errorf", printing: true, argument: "x"}
	other := printing
	other.argument = "y"

	remaining, problems := applyKubeObjectFormatAllowlist([]kubeObjectFinding{plain}, nil)
	assert.Equal(t, []kubeObjectFinding{plain}, remaining, "a finding with no row is reported")
	assert.Empty(t, problems)

	remaining, problems = applyKubeObjectFormatAllowlist([]kubeObjectFinding{plain},
		[]kubeObjectFormatRow{{function: "a.f", callee: "b.g", reason: "why"}})
	assert.Empty(t, remaining, "a row allows its finding")
	assert.Empty(t, problems)

	_, problems = applyKubeObjectFormatAllowlist([]kubeObjectFinding{plain},
		[]kubeObjectFormatRow{{function: "a.f", callee: "b.g", reason: "why"}, {function: "c.h", callee: "b.g", reason: "why"}})
	assert.Equal(t, []string{"the row for c.h calling b.g matches nothing: remove it"}, problems, "a row with no finding is stale")

	_, problems = applyKubeObjectFormatAllowlist([]kubeObjectFinding{plain},
		[]kubeObjectFormatRow{{function: "a.f", callee: "b.g", reason: " "}})
	assert.Equal(t, []string{"the row for a.f calling b.g has no reason"}, problems, "a row with no reason fails")

	remaining, problems = applyKubeObjectFormatAllowlist([]kubeObjectFinding{printing},
		[]kubeObjectFormatRow{{function: "a.f", callee: "fmt.Errorf", reason: "why"}})
	assert.Equal(t, []kubeObjectFinding{printing}, remaining, "a row with no argument allows no print")
	assert.Equal(t, []string{"the row for a.f calling fmt.Errorf has no argument: a row for a printing function allows one argument at one call"}, problems)

	remaining, problems = applyKubeObjectFormatAllowlist([]kubeObjectFinding{printing, other},
		[]kubeObjectFormatRow{{function: "a.f", callee: "fmt.Errorf", argument: "x", reason: "why"}})
	assert.Equal(t, []kubeObjectFinding{other}, remaining, "a row for a printing function allows only the argument it lists")
	assert.Empty(t, problems)
}
