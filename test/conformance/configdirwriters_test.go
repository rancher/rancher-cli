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

// Only internal/config and internal/telemetry write files of the config
// directory: every file a build reads there is judged by its version, and
// TestEveryStructWrittenToTheConfigDirectoryHasAVersion reads the encoders of
// those two packages. A file another package wrote there would escape that
// judgment. The scan below lists every use, in the production code of every
// other package of the module and on every system the release builds, of a
// function that creates, replaces, changes or removes a file or directory by
// name, and refuses one that no reviewed row names with the place it writes.
// config.WriteRawConfig is listed too: it writes whatever bytes its caller
// passes at the path its caller names.

// fileWriteFuncs are the functions the scan lists, per import path.
var fileWriteFuncs = map[string][]string{
	"os": {"WriteFile", "Create", "CreateTemp", "OpenFile", "Rename", "Remove", "RemoveAll", "Mkdir", "MkdirAll",
		"MkdirTemp", "Symlink", "Link", "Chmod", "Chown", "Lchown", "Chtimes", "Truncate", "CopyFS"},
	modulePrefix + "internal/fsacl":  {"CreateFile", "CreateTemp", "Mkdir", "Harden", "HardenInheritable"},
	modulePrefix + "internal/config": {"WriteRawConfig"},
	"syscall":                        systemFileWriteCalls,
	"golang.org/x/sys/windows":       systemFileWriteCalls,
	"golang.org/x/sys/unix":          systemFileWriteCalls,
}

// systemFileWriteCalls are the system call wrappers that create, replace or
// remove a file by name, by their name in syscall, golang.org/x/sys/windows
// and golang.org/x/sys/unix.
var systemFileWriteCalls = []string{"Rename", "Unlink", "MoveFile", "MoveFileEx", "CreateFile", "DeleteFile",
	"ReplaceFile", "Mkdir", "Rmdir", "Symlink", "Link", "Chmod", "Truncate", "Open"}

// rootWriteMethods are the methods of *os.Root the scan lists.
var rootWriteMethods = []string{"Create", "OpenFile", "WriteFile", "Rename", "Remove", "RemoveAll", "Mkdir",
	"MkdirAll", "Symlink", "Link", "Chmod", "Chown", "Lchown", "Chtimes"}

// configDirWriterPackages are the packages that write the config directory.
var configDirWriterPackages = []string{modulePrefix + "internal/config", modulePrefix + "internal/telemetry"}

// fileWriterRow is one reviewed function outside configDirWriterPackages
// that uses a function of fileWriteFuncs or rootWriteMethods, with the place
// it writes.
type fileWriterRow struct {
	file, function, call, writes string
}

// testSupportWrites is the place every test support package writes.
const testSupportWrites = "test support: the files and directories a test asks for, in the test's own temporary directory"

// fileWriterRows lists every such function. A method is written
// Receiver.Method, without a pointer star; call is the package's last path
// element and the function, or os.Root and the method.
// configEditScratch is the place config edit writes.
const configEditScratch = "the scratch copy of config.yaml that config edit opens in the editor, in the config directory: " +
	"the user's text, read back by the same command and never by another, removed after the edit or kept and named when it fails; " +
	"config.yaml itself is written by internal/config (config.WriteRawConfig)"

var fileWriterRows = []fileWriterRow{
	{"internal/commands/cmdtest/changerecord.go", "WriteChangeRecord", "os.WriteFile", testSupportWrites},
	{"internal/commands/cmdtest/changerecord.go", "WriteDamagedChangeRecord", "os.WriteFile", testSupportWrites},
	{"internal/commands/cmdtest/config.go", "WriteCAFile", "os.WriteFile", testSupportWrites},
	{"internal/commands/cmdtest/config.go", "WriteConfigYAML", "os.WriteFile", testSupportWrites},
	{"internal/commands/cmdtest/configdir.go", "IsolateConfigDir", "os.MkdirTemp", testSupportWrites},
	{"internal/commands/cmdtest/configdir.go", "IsolateConfigDir", "os.RemoveAll", testSupportWrites},
	{"internal/commands/cmdtest/fakehelper.go", "BuildFakeHelper", "os.MkdirTemp", testSupportWrites},
	{"internal/commands/cmdtest/identity.go", "RewriteIdentityRecordVersion", "os.WriteFile", testSupportWrites},
	{"internal/commands/cmdtest/lock.go", "WriteSentinelServer", "os.WriteFile", testSupportWrites},
	{"internal/commands/cmdtest/prelude.go", "HelperHolding", "os.WriteFile", testSupportWrites},
	{"internal/commands/cmdtest/prelude.go", "RunPreludeRows", "os.Chmod", testSupportWrites},
	{"internal/commands/cmdtest/prelude.go", "RunPreludeRows", "os.MkdirAll", testSupportWrites},
	{"internal/commands/cmdtest/prelude.go", "RunPreludeRows", "os.Remove", testSupportWrites},
	{"internal/commands/configcmd/config_edit.go", "configEditCmd.Execute", "config.WriteRawConfig", "config.yaml, with the user's edited text once config edit's restriction check accepts it; the file is written by internal/config"},
	{"internal/commands/configcmd/config_edit.go", "configEditCmd.Execute", "os.Remove", configEditScratch},
	{"internal/commands/configcmd/config_edit.go", "newTempCopy", "fsacl.CreateTemp", configEditScratch},
	{"internal/commands/configcmd/config_edit.go", "newTempCopy", "os.Remove", configEditScratch},
	{"internal/engine/observe/archive.go", "ArchiveWriter.Close", "os.Remove", "the support bundle archive, at the path the user names"},
	{"internal/engine/observe/archive.go", "ArchiveWriter.Discard", "os.Remove", "the support bundle archive, at the path the user names"},
	{"internal/engine/observe/archive.go", "createArchiveWith", "os.OpenFile", "the support bundle archive, at the path the user names"},
	{"internal/envtestlog/start.go", "appendRetryLog", "os.OpenFile", "test tooling: the envtest suite's retry log, in the log directory of the test run"},
	{"internal/fsacl/fsacl_other.go", "createFile", "os.Root.OpenFile", "the owner-only file or directory its caller asks for, inside an os.Root the caller opened; each caller outside internal/config has its own row"},
	{"internal/fsacl/fsacl_other.go", "mkdir", "os.Root.Mkdir", "the owner-only file or directory its caller asks for, inside an os.Root the caller opened; each caller outside internal/config has its own row"},
	{"internal/skillinstall/ops.go", "Acquire", "os.MkdirAll", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "Lease.Uninstall", "os.RemoveAll", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "Lease.install", "os.MkdirAll", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "Lease.install", "os.Remove", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "Lease.install", "os.RemoveAll", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "Lease.install", "os.Rename", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "Lease.install", "os.WriteFile", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "cleanStaging", "os.Remove", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "cleanStaging", "os.RemoveAll", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "probeWritable", "os.CreateTemp", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "probeWritable", "os.Remove", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/skillinstall/ops.go", "removeEmptyParent", "os.Remove", "the agent skill files, in the skill directory the user names or the agent's own skill directory"},
	{"internal/testfs/execwrite.go", "writeExecutableFile", "os.OpenFile", testSupportWrites},
	{"internal/testfs/testfs.go", "", "os.Symlink", testSupportWrites},
	{"internal/testfs/testfs.go", "DirectoryInPlaceOfFile", "os.MkdirAll", testSupportWrites},
	{"internal/testfs/testfs.go", "RestrictAccess", "os.Chmod", testSupportWrites},
	{"internal/testrancher/fidelity/drift.go", "WriteReport", "os.CreateTemp", "test tooling: the fidelity goldens under the repository's testdata and the drift report at the path the run names"},
	{"internal/testrancher/fidelity/drift.go", "WriteReport", "os.Remove", "test tooling: the fidelity goldens under the repository's testdata and the drift report at the path the run names"},
	{"internal/testrancher/fidelity/drift.go", "WriteReport", "os.Rename", "test tooling: the fidelity goldens under the repository's testdata and the drift report at the path the run names"},
	{"internal/testrancher/fidelity/golden.go", "SaveGolden", "os.MkdirAll", "test tooling: the fidelity goldens under the repository's testdata and the drift report at the path the run names"},
	{"internal/testrancher/fidelity/golden.go", "SaveGolden", "os.WriteFile", "test tooling: the fidelity goldens under the repository's testdata and the drift report at the path the run names"},
}

// fileWriteUse is one use of a listed function.
type fileWriteUse struct {
	file, function, call string
	line                 int
}

func (u fileWriteUse) key() string { return u.file + ":" + u.function + ":" + u.call }

// listedWriteFunc names the listed function obj is, or returns "".
func listedWriteFunc(obj types.Object) string {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	path := fn.Pkg().Path()
	if recv := fn.Signature().Recv(); recv != nil {
		if path == "os" && types.TypeString(recv.Type(), nil) == "*os.Root" && slices.Contains(rootWriteMethods, fn.Name()) {
			return "os.Root." + fn.Name()
		}
		return ""
	}
	if slices.Contains(fileWriteFuncs[path], fn.Name()) {
		return path[strings.LastIndex(path, "/")+1:] + "." + fn.Name()
	}
	return ""
}

// fileWriteUses lists every use of a listed function in the production files
// of the module's packages outside configDirWriterPackages, on every system
// the release builds, each once.
func fileWriteUses(t *testing.T, loads [][]*packages.Package) []fileWriteUse {
	t.Helper()
	seen := map[string]bool{}
	var out []fileWriteUse
	for _, pkgs := range loads {
		for _, pkg := range pkgs {
			if !strings.HasPrefix(pkg.PkgPath, modulePrefix) || slices.Contains(configDirWriterPackages, pkg.PkgPath) {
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
					ast.Inspect(decl, func(n ast.Node) bool {
						id, ok := n.(*ast.Ident)
						if !ok {
							return true
						}
						if call := listedWriteFunc(pkg.TypesInfo.Uses[id]); call != "" {
							u := fileWriteUse{file: rel, function: function, call: call, line: pkg.Fset.Position(id.Pos()).Line}
							if k := fmt.Sprintf("%s:%d", u.key(), u.line); !seen[k] {
								seen[k] = true
								out = append(out, u)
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

// checkFileWriteUses returns a problem for each use no row names, and for
// each row that names none.
func checkFileWriteUses(uses []fileWriteUse, rows []fileWriterRow) []string {
	used := map[string]bool{}
	for _, r := range rows {
		used[r.file+":"+r.function+":"+r.call] = false
	}
	var problems []string
	for _, u := range uses {
		if _, ok := used[u.key()]; ok {
			used[u.key()] = true
			continue
		}
		problems = append(problems, fmt.Sprintf("%s:%d: %s in %s writes a file outside internal/config and internal/telemetry: "+
			"a file of the config directory is written by those packages only; anything else needs a reviewed row naming where it writes",
			u.file, u.line, u.call, u.function))
	}
	for key, ok := range used {
		if !ok {
			problems = append(problems, key+": the row names no use; remove it")
		}
	}
	slices.Sort(problems)
	return problems
}

// TestOnlyTheConfigPackagesWriteTheConfigDirectory asserts that every use of
// a function that creates, replaces, changes or removes a file or directory
// by name, in a production file of any package other than internal/config
// and internal/telemetry, is in a reviewed row that names where it writes,
// and that every row names a use.
func TestOnlyTheConfigPackagesWriteTheConfigDirectory(t *testing.T) {
	t.Parallel()
	uses := fileWriteUses(t, scanLoads(t))
	require.NotEmpty(t, uses)
	assert.Empty(t, checkFileWriteUses(uses, fileWriterRows))
	for _, r := range fileWriterRows {
		assert.NotEmpty(t, r.writes, "%s:%s has the place it writes", r.file, r.function)
	}
}
