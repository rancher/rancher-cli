package conformance

import (
	"fmt"
	"go/ast"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// config.yaml is written by Config.Write, which keeps the top-level keys of
// the file it read that this build has no field for, and by WriteRawConfig,
// which writes the bytes its caller passes. A function that wrote config.yaml
// some other way would drop those keys without a word. The scan below lists
// every use, in the production files of internal/config and internal/telemetry
// on every system the release builds, of a function that creates, replaces or
// removes a file or directory by path, of the package's own wrappers and hooks
// for them, and of the YAML encoders, and refuses one that no reviewed row
// lists with the file it writes, or that a row lists fewer times than the
// function uses it. A use that is not a call (a function value) needs a row of
// its own, marked as a value. The scan reads those two packages only:
// TestOnlyTheConfigPackagesWriteTheConfigDirectory asserts the same of every
// other package, and a new wrapper is seen through the listed call inside it.

// configYAMLFile is the name of the file whose writers the second test fixes.
const configYAMLFile = "config.yaml"

// configWrapperFuncs are the functions of internal/config that write, replace
// or remove a file for their callers, and configWriteHooks the variables that
// hold such a function for a test to replace.
var (
	configWrapperFuncs = []string{"atomicWriteFile", "atomicWriteFileOnce", "renameFile", "renameFileOnce", "removeFile", "removeAll"}
	configWriteHooks   = []string{"createTempHook", "createFileHook", "hardenACLHook", "mkdirDir"}
)

// configWriterRow is the reviewed uses of one call in one function of
// internal/config or internal/telemetry, with the number of them and the file
// they write or remove. A use that is not a call has " (value)" after the name
// of its call.
type configWriterRow struct {
	file, function, call string
	uses                 int
	writes               string
}

const (
	callerPath      = "the path its caller passes"
	tempBesidePath  = "a temporary file beside the path its caller passes, then that path"
	hookValueReason = "the function the hook calls; a test replaces the hook"

	telemetryRootPath = "the path its caller passes, below the directory the root was opened at"
)

var configWriterRows = []configWriterRow{
	{"internal/config/cachebinding.go", "writeBindingStamp", "config.atomicWriteFile", 1, "cachebinding-stamp"},
	{"internal/config/cachebinding.go", "writeBindingStamp", "config.removeAll", 1, "cachebinding-stamp, when it is not a regular file"},
	{"internal/config/config.go", "Config.Write", "yamlwrite.Marshal", 1, configYAMLFile},
	{"internal/config/config.go", "Config.Write", "config.atomicWriteFile", 1, configYAMLFile},
	{"internal/config/configdir.go", "", "fsacl.Mkdir (value)", 1, hookValueReason},
	{"internal/config/configdir.go", "EnsureDir", "os.MkdirAll", 4, "the config directory and its missing parents"},
	{"internal/config/configdir.go", "EnsureDir", "config.mkdirDir", 1, "the config directory"},
	{"internal/config/credstore.go", "fileStore.write", "yamlwrite.Marshal", 1, "credentials.yaml"},
	{"internal/config/credstore.go", "fileStore.write", "config.atomicWriteFile", 1, "credentials.yaml"},
	{"internal/config/credstoreid.go", "WriteIdentityRecordFileForTest", "config.createFileHook", 1, "a file in the credstore-id directory, named by the test that calls it"},
	{"internal/config/credstoreid.go", "createIdentityRoot", "config.mkdirDir", 1, "the credstore-id directory"},
	{"internal/config/credstoreid.go", "createIdentityRoot", "config.hardenACLHook", 1, "the credstore-id directory"},
	{"internal/config/credstoreid.go", "writeIdentityRecord", "yamlwrite.Marshal", 1, "an identity record in the credstore-id directory"},
	{"internal/config/credstoreid.go", "writeIdentityRecord", "config.createFileHook", 1, "a temporary file for an identity record in the credstore-id directory"},
	{"internal/config/credstoreid.go", "writeIdentityRecord", "os.Root.Remove", 3, "the temporary file of an identity record in the credstore-id directory"},
	{"internal/config/credstoreid.go", "writeIdentityRecord", "os.Root.Rename", 1, "an identity record in the credstore-id directory"},
	{"internal/config/credstoreid.go", "removeIdentityRecord", "os.Root.Remove", 1, "an identity record in the credstore-id directory"},
	{"internal/config/credtransition.go", "removeTransition", "config.removeFile", 1, "credential-transition.yaml"},
	{"internal/config/credtransition.go", "writeTransition", "yamlwrite.Marshal", 1, "credential-transition.yaml"},
	{"internal/config/credtransition.go", "writeTransition", "config.createFileHook", 1, "a temporary file for credential-transition.yaml"},
	{"internal/config/credtransition.go", "writeTransition", "os.Root.Remove", 3, "the temporary file of credential-transition.yaml"},
	{"internal/config/credtransition.go", "writeTransition", "os.Root.Rename", 1, "credential-transition.yaml"},
	{"internal/config/helper_records.go", "persistHelperRecordsToDisk", "yamlwrite.Marshal", 1, "credhelper-provenance.yaml"},
	{"internal/config/helper_records.go", "persistHelperRecordsToDisk", "config.atomicWriteFile", 1, "credhelper-provenance.yaml"},
	{"internal/config/pin.go", "WritePin", "config.atomicWriteFile", 1, "credstore-pin"},
	{"internal/config/tokensnotinuse.go", "fileStore.writeCacheFile", "yamlwrite.Marshal", 1, "token-cache.yaml or tokens-not-in-use.yaml, by the path its caller passes"},
	{"internal/config/tokensnotinuse.go", "fileStore.writeCacheFile", "config.atomicWriteFile", 1, "token-cache.yaml or tokens-not-in-use.yaml, by the path its caller passes"},
	{"internal/config/tokensnotinuse.go", "fileStore.writeCacheFile", "config.atomicWriteFileOnce", 1, "token-cache.yaml or tokens-not-in-use.yaml, by the path its caller passes, in one attempt"},
	{"internal/config/tokensnotinuse.go", "fileStore.writeCacheFile", "config.removeFile", 1, "token-cache.yaml or tokens-not-in-use.yaml, by the path its caller passes"},
	{"internal/config/write.go", "", "fsacl.CreateFile (value)", 1, hookValueReason},
	{"internal/config/write.go", "", "fsacl.CreateTemp (value)", 1, hookValueReason},
	{"internal/config/write.go", "", "fsacl.Harden (value)", 1, hookValueReason},
	{"internal/config/write.go", "WriteRawConfig", "config.atomicWriteFile", 1, configYAMLFile},
	{"internal/config/write.go", "atomicWriteFile", "config.removeFile (value)", 1, "the removal that writeFileAtomically makes of the temporary file beside the path its caller passes"},
	{"internal/config/write.go", "atomicWriteFile", "config.renameFile (value)", 1, "the rename that writeFileAtomically makes onto the path its caller passes"},
	{"internal/config/write.go", "atomicWriteFileOnce", "config.removeFile (value)", 1, "the removal that writeFileAtomically makes of the temporary file beside the path its caller passes"},
	{"internal/config/write.go", "atomicWriteFileOnce", "config.renameFileOnce (value)", 1, "the rename that writeFileAtomically makes onto the path its caller passes, in one attempt"},
	{"internal/config/write.go", "writeFileAtomically", "config.createTempHook", 1, tempBesidePath},
	{"internal/config/write_other.go", "removeAll", "os.RemoveAll", 1, callerPath},
	{"internal/config/write_other.go", "removeFile", "os.Remove", 1, callerPath},
	{"internal/config/write_other.go", "renameFileOnce", "os.Rename", 1, callerPath},
	{"internal/config/write_other.go", "renameFile", "os.Rename", 1, callerPath},
	{"internal/config/write_windows.go", "removeAll", "os.RemoveAll", 1, callerPath},
	{"internal/config/write_windows.go", "removeFile", "os.Remove", 1, callerPath},
	{"internal/config/write_windows.go", "renameFileOnce", "os.Rename", 1, callerPath},
	{"internal/config/write_windows.go", "renameFile", "os.Rename", 1, callerPath},
	{"internal/telemetry/fsroot.go", "root.Chtimes", "os.Root.Chtimes", 1, telemetryRootPath},
	{"internal/telemetry/fsroot.go", "root.Link", "os.Root.Link", 1, telemetryRootPath},
	{"internal/telemetry/fsroot.go", "root.Mkdir", "os.Root.Mkdir", 1, telemetryRootPath},
	{"internal/telemetry/fsroot.go", "root.MkdirAll", "os.Root.MkdirAll", 1, telemetryRootPath},
	{"internal/telemetry/fsroot.go", "root.OpenFile", "os.Root.OpenFile", 1, telemetryRootPath},
	{"internal/telemetry/fsroot.go", "root.ReadFileMax", "os.Root.OpenFile", 1, telemetryRootPath},
	{"internal/telemetry/fsroot.go", "root.Remove", "os.Root.Remove", 1, telemetryRootPath},
	{"internal/telemetry/fsroot.go", "root.RemoveAll", "os.Root.RemoveAll", 1, telemetryRootPath},
	{"internal/telemetry/fsroot.go", "root.Rename", "os.Root.Rename", 1, telemetryRootPath},
	{"internal/telemetry/seams.go", "", "fsacl.HardenInheritable (value)", 1, hookValueReason},
}

// configWriterUse is one use of a listed function in internal/config or
// internal/telemetry.
type configWriterUse struct {
	file, function, call string
	line, column         int
}

func (u configWriterUse) key() string { return u.file + ":" + u.function + ":" + u.call }

func (r configWriterRow) key() string { return r.file + ":" + r.function + ":" + r.call }

// configWriterCall is the listed function or variable obj is, or "".
func configWriterCall(obj types.Object) string {
	if call := listedWriteFunc(obj); call != "" {
		return call
	}
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	path := obj.Pkg().Path()
	switch o := obj.(type) {
	case *types.Func:
		switch {
		case path == yamlwriteImport && o.Signature().Recv() == nil && (o.Name() == "Marshal" || o.Name() == "JSONToYAML"):
			return "yamlwrite." + o.Name()
		case path == modulePrefix+"internal/config" && o.Signature().Recv() == nil && slices.Contains(configWrapperFuncs, o.Name()):
			return "config." + o.Name()
		}
	case *types.Var:
		if path == modulePrefix+"internal/config" && slices.Contains(configWriteHooks, o.Name()) {
			return "config." + o.Name()
		}
	}
	return ""
}

// configWriterUses lists every use of a listed function or hook in the
// production files of internal/config and internal/telemetry, on every system
// the release builds, each once.
func configWriterUses(t *testing.T, loads [][]*packages.Package) []configWriterUse {
	t.Helper()
	seen := map[string]bool{}
	var out []configWriterUse
	for _, pkgs := range loads {
		for _, pkg := range pkgs {
			if !slices.Contains(configDirWriterPackages, pkg.PkgPath) {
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
					if fd, ok := decl.(*ast.FuncDecl); ok {
						function = funcName(fd)
					}
					called := map[*ast.Ident]bool{}
					ast.Inspect(decl, func(n ast.Node) bool {
						if call, ok := n.(*ast.CallExpr); ok {
							if id := calleeIdent(call); id != nil {
								called[id] = true
							}
						}
						return true
					})
					ast.Inspect(decl, func(n ast.Node) bool {
						id, ok := n.(*ast.Ident)
						if !ok {
							return true
						}
						call := configWriterCall(pkg.TypesInfo.Uses[id])
						if call == "" {
							return true
						}
						if !called[id] {
							call += " (value)"
						}
						pos := pkg.Fset.Position(id.Pos())
						u := configWriterUse{file: rel, function: function, call: call, line: pos.Line, column: pos.Column}
						if k := fmt.Sprintf("%s:%d:%d", u.key(), u.line, u.column); !seen[k] {
							seen[k] = true
							out = append(out, u)
						}
						return true
					})
				}
			}
		}
	}
	return out
}

// compareUseCounts returns a problem for each key with a use and no row, for
// each key whose number of uses differs from the number its rows allow, and for
// each row with no use. lines are the lines of the uses of a key.
func compareUseCounts(lines map[string][]int, allowed map[string]int) []string {
	var problems []string
	for key, at := range lines {
		slices.Sort(at)
		switch want, ok := allowed[key]; {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s: %d use(s) at line(s) %v with no reviewed row", key, len(at), at))
		case want != len(at):
			problems = append(problems, fmt.Sprintf("%s: %d use(s) at line(s) %v, the rows allow %d", key, len(at), at, want))
		}
	}
	for key := range allowed {
		if _, ok := lines[key]; !ok {
			problems = append(problems, key+": the row has no use; remove it")
		}
	}
	slices.Sort(problems)
	return problems
}

// checkConfigWriterUses returns a problem for each use no row lists, for each
// key whose number of uses differs from its row's, and for each row that
// lists none. A use inside a hook's own declaration has no function, so a
// hook variable that is only declared has no use and its function value has a
// row.
func checkConfigWriterUses(uses []configWriterUse, rows []configWriterRow) []string {
	allowed := map[string]int{}
	for _, r := range rows {
		allowed[r.key()] += r.uses
	}
	lines := map[string][]int{}
	for _, u := range uses {
		lines[u.key()] = append(lines[u.key()], u.line)
	}
	return compareUseCounts(lines, allowed)
}

// TestEveryWriteInTheConfigPackagesHasARowForTheFileItWrites asserts that
// every use in internal/config and internal/telemetry of a function that
// creates, replaces or removes a file or directory, of the package's wrappers
// and hooks for them, and of the YAML encoders is in a reviewed row that gives
// the file it writes and the number of such uses in the function, so a second
// use in a function that has a row fails too, and that every row has a use.
func TestEveryWriteInTheConfigPackagesHasARowForTheFileItWrites(t *testing.T) {
	t.Parallel()
	uses := configWriterUses(t, scanLoads(t))
	require.NotEmpty(t, uses)
	assert.Empty(t, checkConfigWriterUses(uses, configWriterRows))
	for _, r := range configWriterRows {
		assert.NotEmpty(t, r.writes, "%s:%s has the file it writes", r.file, r.function)
		assert.Positive(t, r.uses, "%s has the number of its uses", r.key())
	}
}

// TestConfigYAMLIsWrittenOnlyByConfigWriteAndWriteRawConfig asserts that the
// uses found in the code whose row says they write config.yaml are the
// encoder and the file write of Config.Write, and the file write of
// WriteRawConfig, one each.
func TestConfigYAMLIsWrittenOnlyByConfigWriteAndWriteRawConfig(t *testing.T) {
	t.Parallel()
	writes := map[string]string{}
	for _, r := range configWriterRows {
		writes[r.key()] = r.writes
	}
	var got []string
	for _, u := range configWriterUses(t, scanLoads(t)) {
		if writes[u.key()] == configYAMLFile {
			got = append(got, u.key())
		}
	}
	slices.Sort(got)
	assert.Equal(t, []string{
		"internal/config/config.go:Config.Write:config.atomicWriteFile",
		"internal/config/config.go:Config.Write:yamlwrite.Marshal",
		"internal/config/write.go:WriteRawConfig:config.atomicWriteFile",
	}, got)
}
