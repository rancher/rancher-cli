package conformance

import (
	"fmt"
	"go/ast"
	"go/types"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// Every file a build reads from the config directory says which version
// wrote it: another build's file is then refused or ignored instead of
// being read with this build's meaning. A struct written there has a
// version field, or each record of the map or list written there has one.
// The scan reads every call that encodes a value for a file:
// yamlwrite.Marshal and yamlwrite.JSONToYAML in any package (every YAML write
// goes through the yamlwrite package, as TestEveryYAMLWriteGoesThroughYamlwrite
// asserts), and the encoding/json encoders in internal/config and
// internal/telemetry, the two packages that write the config directory
// (TestOnlyTheConfigPackagesWriteTheConfigDirectory asserts no other package
// writes a file there unlisted). It reads the files of every system the
// release builds. It judges the static type of the encoded value and refuses
// one with no version field, unless a reviewed row names the function and
// the type and says why; JSON text given to yamlwrite.JSONToYAML has no type
// to judge and always needs a row. A reference to an encoder that is not a
// call (a function value) is refused: what it encodes cannot be judged. The
// files that hold one plain value (the binding stamp, the credential store
// pin) are no struct; internal/config asserts their form.

const (
	yamlwriteImport = modulePrefix + "internal/yamlwrite"
	jsonImport      = "encoding/json"
)

// versionedFilePackages are the packages whose encoding/json encoders the
// scan reads.
var versionedFilePackages = []string{modulePrefix + "internal/config", modulePrefix + "internal/telemetry"}

// telemetryFileReason is the reason of every row for a telemetry file under
// <dir>/telemetry/.
const telemetryFileReason = "holds no credential and no profile, and no build judges identity from it; " +
	"the events carry the published contract's schema_version (internal/telemetry/attributes.go)"

// contractReason is the reason of the rows for the published telemetry
// contract.
const contractReason = "the JSON Schema of the published telemetry contract, generated into the repository " +
	"(telemetry/contract/), not a file of the config directory"

// unversionedWriteRow is one reviewed call that encodes a value with no
// version field: the function that makes it and the static type of the
// value it encodes. A second call in the same function that encodes another
// type needs a row of its own.
type unversionedWriteRow struct {
	file     string
	function string
	typ      string
	reason   string
}

// unversionedWriteRows lists every function that encodes a value with no
// version field, with the type and the reason. A method is written
// Receiver.Method, without a pointer star; a type is written as
// types.TypeString writes it, relative to the function's package.
var unversionedWriteRows = []unversionedWriteRow{
	{"internal/config/helper_records.go", "persistHelperRecordsToDisk", "*helperRecords", "credhelper-provenance.yaml: each record names a credential helper, " +
		"an entry name and a server URL, which mean the same in every version, and no reader takes a credential from it; " +
		"TestTheHelperRecordsKeepTheirFields in internal/config fails when a field is added"},
	{"internal/config/keptkeys.go", "Config.MarshalJSON", "map[string]encoding/json.RawMessage", "config.yaml: the JSON object of Config, which has the version, " +
		"with the kept top-level keys added; Config.Write encodes the version"},
	{"internal/config/keptkeys.go", "keptValue", "any", "the value of one top-level key of config.yaml that this build does not know, " +
		"converted when the file is loaded and written back inside config.yaml by Config.Write; not a file"},
	{"internal/config/credstore_exec.go", "execStore.invoke", "github.com/rancher/rancher-cli/credhelper.Request", "the request written to a credential helper's standard input, not a file"},
	{"internal/engine/kubeconfig/write.go", "writeKubeconfig", "k8s.io/apimachinery/pkg/runtime.Object", "a kubeconfig file, written where the user names, not in the config directory"},
	{"internal/output/render.go", "RenderWith", "[]byte", "command output rendered as YAML on standard output, not a file"},
	{"internal/yamlwrite/yamlwrite.go", "Marshal", "[]byte", "the JSON text of the value given to yamlwrite.Marshal, whose every caller this scan judges by that value"},
	{"internal/telemetry/contract.go", "object.MarshalJSON", "string", contractReason},
	{"internal/telemetry/contract.go", "object.MarshalJSON", "any", contractReason},
	{"internal/telemetry/contract.go", "schemaJSON", "object", contractReason},
	{"internal/telemetry/event.go", "writer.key", "string", telemetryFileReason},
	{"internal/telemetry/event.go", "writer.str", "string", telemetryFileReason},
	{"internal/telemetry/event.go", "writer.strings", "[]string", telemetryFileReason},
	{"internal/telemetry/facts.go", "marshalFacts", "Facts", telemetryFileReason + "; its version key is the server's version"},
	{"internal/telemetry/uploadlock.go", "Store.writeState", "UploadState", telemetryFileReason},
}

// encodedValue is one value a call encodes, with what the scan found of its
// version.
type encodedValue struct {
	file     string
	function string
	line     int
	call     string
	typ      string
	// versioned says where the version is: "file" for a struct with a
	// version field, "record" for a map or list whose records have one,
	// "" for none.
	versioned string
	// reference is a use of the encoder that is not a call of it.
	reference bool
}

func (v encodedValue) key() string { return v.file + ":" + v.function }

func (v encodedValue) rowKey() string { return v.key() + ":" + v.typ }

// hasVersionField reports whether t, after pointers, is a struct with an
// integer field encoded under the key version. A version that is not an
// integer (the server's version in a telemetry facts file) names no format.
func hasVersionField(t types.Type) bool {
	for {
		p, ok := t.Underlying().(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range st.NumFields() {
		f := st.Field(i)
		name, _, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ",")
		if name == "-" || !f.Exported() {
			continue
		}
		if name != "version" && (name != "" || !strings.EqualFold(f.Name(), "version")) {
			continue
		}
		if b, ok := f.Type().Underlying().(*types.Basic); ok && b.Info()&types.IsInteger != 0 {
			return true
		}
	}
	return false
}

// versionOf says where the version of a value of type t is: "file",
// "record" or "".
func versionOf(t types.Type) string {
	if hasVersionField(t) {
		return "file"
	}
	switch u := t.Underlying().(type) {
	case *types.Map:
		if hasVersionField(u.Elem()) {
			return "record"
		}
	case *types.Slice:
		if hasVersionField(u.Elem()) {
			return "record"
		}
	}
	return ""
}

// encoderFunc names the encoder obj is, in a file of the package at pkgPath,
// or returns "": yamlwrite.Marshal and yamlwrite.JSONToYAML anywhere,
// json.Marshal, json.MarshalIndent and (*json.Encoder).Encode in
// versionedFilePackages.
func encoderFunc(pkgPath string, obj types.Object) string {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	path := fn.Pkg().Path()
	recv := fn.Signature().Recv()
	switch {
	case path == yamlwriteImport && recv == nil && (fn.Name() == "Marshal" || fn.Name() == "JSONToYAML"):
		return "yamlwrite." + fn.Name()
	case path != jsonImport || !slices.Contains(versionedFilePackages, pkgPath):
		return ""
	case recv == nil && (fn.Name() == "Marshal" || fn.Name() == "MarshalIndent"):
		return "json." + fn.Name()
	case recv != nil && fn.Name() == "Encode":
		return "json.Encoder.Encode"
	}
	return ""
}

// calleeIdent is the name a call calls: its function as a plain name, or the
// selected name of a selector; nil for any other form.
func calleeIdent(call *ast.CallExpr) *ast.Ident {
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return f
	case *ast.SelectorExpr:
		return f.Sel
	}
	return nil
}

// encoderCall reports whether call encodes a value for a file in pkg, the
// expression of the value, and the name of the encoder it calls.
func encoderCall(pkg *packages.Package, call *ast.CallExpr) (*ast.Ident, ast.Expr, string, bool) {
	id := calleeIdent(call)
	if id == nil || len(call.Args) == 0 {
		return nil, nil, "", false
	}
	what := encoderFunc(pkg.PkgPath, pkg.TypesInfo.Uses[id])
	if what == "" {
		return nil, nil, "", false
	}
	return id, call.Args[0], what, true
}

// scanLoads are the module's packages type-checked for this machine and for
// every other system the release builds: a writer in a file only another
// system builds is scanned too.
func scanLoads(t *testing.T) [][]*packages.Package {
	t.Helper()
	host, err := fieldManagerPackages()
	require.NoError(t, err)
	loads := [][]*packages.Package{host}
	for _, goos := range []string{"windows", "linux", "darwin"} {
		other, oerr := otherGOOSPackages(goos)
		require.NoError(t, oerr)
		if other != nil {
			loads = append(loads, other)
		}
	}
	return loads
}

// funcName is the name a row gives the function declaration fd.
func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	t := fd.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	if ix, ok := t.(*ast.IndexExpr); ok {
		t = ix.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

// encodedValues lists every value the module's production packages encode
// with the calls encoderCall names, and every use of an encoder that is not
// a call of it, on every system the release builds, each once.
func encodedValues(t *testing.T) []encodedValue {
	t.Helper()
	seen := map[string]bool{}
	var out []encodedValue
	add := func(v encodedValue) {
		k := fmt.Sprintf("%s:%d:%s:%s:%t", v.file, v.line, v.call, v.typ, v.reference)
		if !seen[k] {
			seen[k] = true
			out = append(out, v)
		}
	}
	for _, pkgs := range scanLoads(t) {
		for _, pkg := range pkgs {
			if !strings.HasPrefix(pkg.PkgPath, modulePrefix) {
				continue
			}
			for _, f := range pkg.Syntax {
				rel, rerr := filepath.Rel(moduleRootForScan(t), pkg.Fset.Position(f.Pos()).Filename)
				require.NoError(t, rerr)
				rel = filepath.ToSlash(rel)
				if strings.HasSuffix(rel, "_test.go") || inTestdata(rel) {
					continue
				}
				for _, decl := range f.Decls {
					function := ""
					var body ast.Node = decl
					if fd, ok := decl.(*ast.FuncDecl); ok {
						if fd.Body == nil {
							continue
						}
						function, body = funcName(fd), fd.Body
					}
					called := map[*ast.Ident]bool{}
					ast.Inspect(body, func(n ast.Node) bool {
						switch n := n.(type) {
						case *ast.CallExpr:
							id, arg, what, ok := encoderCall(pkg, n)
							if !ok {
								return true
							}
							called[id] = true
							typ := pkg.TypesInfo.TypeOf(arg)
							v := encodedValue{file: rel, function: function, line: pkg.Fset.Position(n.Pos()).Line, call: what}
							if typ != nil {
								v.typ = types.TypeString(typ, types.RelativeTo(pkg.Types))
								v.versioned = versionOf(typ)
							}
							add(v)
						case *ast.Ident:
							if what := encoderFunc(pkg.PkgPath, pkg.TypesInfo.Uses[n]); what != "" && !called[n] {
								add(encodedValue{file: rel, function: function, line: pkg.Fset.Position(n.Pos()).Line, call: what, reference: true})
							}
						}
						return true
					})
				}
			}
		}
	}
	return out
}

// moduleRootForScan is the module root the package loader resolved files
// against.
func moduleRootForScan(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs(".")
	require.NoError(t, err)
	return abs
}

// checkEncodedValues returns a problem for each use of an encoder that is
// not a call, for each value with no version field that no row covers, and
// for each row that covers none.
func checkEncodedValues(values []encodedValue, rows []unversionedWriteRow) []string {
	covered := map[string]bool{}
	for _, r := range rows {
		covered[r.file+":"+r.function+":"+r.typ] = false
	}
	var problems []string
	for _, v := range values {
		if v.reference {
			problems = append(problems, fmt.Sprintf("%s:%d: %s in %s is used without being called: "+
				"what it encodes cannot be judged; call it directly", v.file, v.line, v.call, v.function))
			continue
		}
		if v.versioned != "" {
			continue
		}
		if _, ok := covered[v.rowKey()]; ok {
			covered[v.rowKey()] = true
			continue
		}
		problems = append(problems, fmt.Sprintf("%s:%d: %s in %s encodes %s, which has no version field: "+
			"add one (a record of a map or list may carry its own), or a reviewed row with the reason", v.file, v.line, v.call, v.function, v.typ))
	}
	for key, used := range covered {
		if !used {
			problems = append(problems, key+": the row covers no value with no version field; remove it")
		}
	}
	slices.Sort(problems)
	return problems
}

// TestEveryStructWrittenToTheConfigDirectoryHasAVersion asserts that every
// value a production package encodes for a file has a version field, or
// records that each have one, except in a reviewed row; and that the files
// this build versions are found versioned: config.yaml, credentials.yaml, the
// credential store change record and an identity record at file level,
// token-cache.yaml and tokens-not-in-use.yaml per record.
func TestEveryStructWrittenToTheConfigDirectoryHasAVersion(t *testing.T) {
	t.Parallel()
	values := encodedValues(t)
	require.NotEmpty(t, values)
	assert.Empty(t, checkEncodedValues(values, unversionedWriteRows))
	want := map[string]string{
		"internal/config/config.go:Config.Write":                     "file",
		"internal/config/credstoreid.go:writeIdentityRecord":         "file",
		"internal/config/credstore.go:fileStore.write":               "file",
		"internal/config/credtransition.go:writeTransition":          "file",
		"internal/config/tokensnotinuse.go:fileStore.writeCacheFile": "record",
	}
	found := map[string]string{}
	for _, v := range values {
		if _, ok := want[v.key()]; ok {
			found[v.key()] = v.versioned
		}
	}
	assert.Equal(t, want, found, "the versioned files of the config directory")
	for _, r := range unversionedWriteRows {
		assert.NotEmpty(t, r.reason, "%s:%s has a reason", r.file, r.function)
	}
}
