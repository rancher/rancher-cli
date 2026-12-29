package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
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
	{"internal/testfs/readreason.go", "NotEmptyReason", "os.Mkdir", testSupportWrites},
	{"internal/testfs/readreason.go", "NotEmptyReason", "os.Remove", testSupportWrites},
	{"internal/testfs/testfs.go", "", "os.Symlink", testSupportWrites},
	{"internal/testfs/testfs.go", "DirectoryInPlaceOfFile", "os.MkdirAll", testSupportWrites},
	{"internal/testfs/testfs.go", "RestrictAccess", "os.Chmod", testSupportWrites},
	{"internal/testfs/testfs.go", "requireDenied", "os.CreateTemp", testSupportWrites},
	{"internal/testfs/testfs.go", "requireDenied", "os.MkdirTemp", testSupportWrites},
	{"internal/testfs/testfs.go", "requireDenied", "os.Remove", testSupportWrites},
	{"internal/testfs/testfs_other.go", "denyWriteBits", "os.Chmod", testSupportWrites},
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

// permissionChange is a function of internal/testfs that changes what a
// directory or file allows: count references to call, each a call with args
// arguments whose argument arg is the parameter param, unchanged.
type permissionChange struct {
	file, function, call string
	count, args, arg     int
	param                string
}

// permissionChanges are the functions behind testfs.DenyWrites on each system,
// each change with its restore, and the other helpers that change permissions.
var permissionChanges = []permissionChange{
	{"denywrites_darwin.go", "accessEntries", "os/exec.Command", 1, 3, 2, "dir"},
	{"denywrites_darwin.go", "addDenial", "os/exec.Command", 1, 5, 4, "dir"},
	{"denywrites_darwin.go", "removeDenial", "os/exec.Command", 1, 4, 3, "dir"},
	{"denywrites_darwin.go", "denyWrites", "addDenial", 1, 1, 0, "dir"},
	{"denywrites_darwin.go", "denyWrites", "removeDenial", 1, 1, 0, "dir"},
	{"denywrites_darwin.go", "denyWrites", "denyWriteBits", 1, 2, 1, "dir"},
	{"denywrites_other.go", "denyWrites", "denyWriteBits", 1, 2, 1, "dir"},
	{"testfs.go", "DenyWrites", "deny", 1, 2, 1, "dir"},
	{"testfs.go", "RestrictAccess", "os.Chmod", 2, 2, 0, "path"},
	{"testfs_other.go", "denyWriteBits", "os.Chmod", 2, 2, 0, "dir"},
	{"testfs_windows.go", "denyWrites", "golang.org/x/sys/windows.SetNamedSecurityInfo", 2, 7, 0, "dir"},
	{"testfs_windows.go", "GrantEveryoneRead", "golang.org/x/sys/windows.SetNamedSecurityInfo", 1, 7, 0, "dir"},
}

// permissionReferencesElsewhere are the other references, one each, with the
// reason that they change no permission.
var permissionReferencesElsewhere = map[string]string{
	"testfs.go  denyWrites":                    "the value of deny, which a test of the package replaces",
	"testfs.go makeJunction os/exec.Command":   "creates a junction with mklink",
	"testfs_other.go OwnConsole os/exec.Cmd":   "the type of its parameter, a program of the caller; does nothing with it",
	"testfs_windows.go OwnConsole os/exec.Cmd": "the type of its parameter, a program of the caller; gives it a console",
}

// permissionWriters are the functions that change permissions, start a program
// that can or load a library that can, and the type and the fields that make a
// program without a function, per package.
var permissionWriters = map[string]func(name string) bool{
	"os": func(name string) bool {
		return slices.Contains([]string{"Chmod", "Chown", "Lchown", "StartProcess"}, name)
	},
	"os/exec": func(name string) bool {
		return strings.HasPrefix(name, "Command") || slices.Contains([]string{"Cmd", "Args", "Path"}, name)
	},
	"syscall":                  isPermissionCall,
	"golang.org/x/sys/unix":    isPermissionCall,
	"golang.org/x/sys/windows": isPermissionCall,
	modulePrefix + "internal/testfs": func(name string) bool {
		return slices.Contains([]string{"denyWrites", "denyWriteBits", "addDenial", "removeDenial", "deny",
			"DenyWrites", "RestrictAccess", "GrantEveryoneRead"}, name)
	},
}

// permissionCallNames are parts of the names of the system calls that change
// permissions or start a program, and of the functions that load a library.
var permissionCallNames = []string{"chmod", "Chmod", "chown", "Chown", "StartProcess", "ForkExec", "CreateProcess", "ShellExecute", "LoadDLL", "LazyDLL",
	"LazySystemDLL", "LoadLibrary", "Syscall"}

func isPermissionCall(name string) bool {
	return strings.HasPrefix(name, "Set") || name == "Exec" ||
		slices.ContainsFunc(permissionCallNames, func(part string) bool { return strings.Contains(name, part) })
}

// permissionWriter names obj when it is one of permissionWriters, or returns
// "". A function or variable of internal/testfs has its bare name.
func permissionWriter(obj types.Object) string {
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	fn, isFunc := obj.(*types.Func)
	field, isVar := obj.(*types.Var)
	isField := isVar && field.IsField()
	if !isFunc && !isField && obj.Parent() != obj.Pkg().Scope() {
		return ""
	}
	writes, ok := permissionWriters[obj.Pkg().Path()]
	if !ok || !writes(obj.Name()) {
		return ""
	}
	if obj.Pkg().Path() == modulePrefix+"internal/testfs" {
		return obj.Name()
	}
	if isFunc && fn.Signature().Recv() != nil {
		return types.TypeString(fn.Signature().Recv().Type(), nil) + "." + obj.Name()
	}
	return obj.Pkg().Path() + "." + obj.Name()
}

// permissionReferences returns, for each reference that writer names in the
// files of one type-checked package, its place as "file function writer" and
// what is wrong with it for the change of that place: that it is no direct
// call, has other arguments, or is not on the unchanged parameter.
func permissionReferences(fset *token.FileSet, files []*ast.File, info *types.Info, writer func(types.Object) string, changes []permissionChange) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, f := range files {
		file := filepath.Base(fset.Position(f.Pos()).Filename)
		for _, decl := range f.Decls {
			fd, _ := decl.(*ast.FuncDecl)
			function := ""
			if fd != nil {
				function = funcName(fd)
			}
			var stack []ast.Node
			ast.Inspect(decl, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, n)
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				name := writer(info.Uses[id])
				if name == "" {
					return true
				}
				place := file + " " + function + " " + name
				if out[place] == nil {
					out[place] = map[string]string{}
				}
				problem := ""
				if i := slices.IndexFunc(changes, func(c permissionChange) bool { return c.file+" "+c.function+" "+c.call == place }); i >= 0 {
					problem = permissionCallProblem(info, fd, stack, changes[i])
				}
				out[place][fset.Position(id.Pos()).String()] = problem
				return true
			})
		}
	}
	return out
}

// permissionCallProblem says what is wrong with the reference at the top of
// stack, inside fd, for the change c, or returns "".
func permissionCallProblem(info *types.Info, fd *ast.FuncDecl, stack []ast.Node, c permissionChange) string {
	expr := stack[len(stack)-1].(ast.Expr)
	i := len(stack) - 2
	if sel, ok := stack[i].(*ast.SelectorExpr); ok && ast.Expr(sel.Sel) == expr {
		expr = sel
		i--
	}
	for ; i >= 0; i-- {
		paren, ok := stack[i].(*ast.ParenExpr)
		if !ok {
			break
		}
		expr = paren
	}
	var call *ast.CallExpr
	if i >= 0 {
		call, _ = stack[i].(*ast.CallExpr)
	}
	if call == nil || call.Fun != expr {
		return "it is not called here"
	}
	var param types.Object
	for _, field := range fd.Type.Params.List {
		for _, name := range field.Names {
			if name.Name == c.param {
				param = info.Defs[name]
			}
		}
	}
	if param == nil {
		return c.function + " has no parameter " + c.param
	}
	is := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && info.Uses[id] == param
	}
	if len(call.Args) != c.args || call.Ellipsis.IsValid() || !is(call.Args[c.arg]) {
		return "it is not called on the parameter " + c.param + " alone"
	}
	changed := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			changed = changed || slices.ContainsFunc(n.Lhs, is)
		case *ast.RangeStmt:
			changed = changed || (n.Key != nil && is(n.Key)) || (n.Value != nil && is(n.Value))
		case *ast.UnaryExpr:
			changed = changed || (n.Op == token.AND && is(n.X))
		}
		return true
	})
	if changed {
		return "the parameter " + c.param + " is changed"
	}
	return ""
}

// permissionChangeProblems compares the references found with the changes and the
// other places that are allowed.
func permissionChangeProblems(found map[string]map[string]string, changes []permissionChange, elsewhere map[string]string) []string {
	want := map[string]int{}
	for _, c := range changes {
		want[c.file+" "+c.function+" "+c.call] = c.count
	}
	for place := range elsewhere {
		want[place] = 1
	}
	var problems []string
	for place, references := range found {
		if _, ok := want[place]; !ok {
			problems = append(problems, place+": this place is not listed")
		}
		for at, problem := range references {
			if problem != "" {
				problems = append(problems, at+": "+place+": "+problem)
			}
		}
	}
	for place, count := range want {
		if got := len(found[place]); got != count {
			problems = append(problems, fmt.Sprintf("%s: %d references, want %d", place, got, count))
		}
	}
	slices.Sort(problems)
	return problems
}

// TestTestfsChangesPermissionsOnlyWhereListed asserts that every reference in
// internal/testfs, on every system, to a function that changes permissions or
// starts a program is a call listed in permissionChanges, on the path the
// caller gave and on nothing else, or is listed with the reason that it changes
// none. References are resolved by type: a renamed import, a function kept in a
// variable and a parameter hidden by another name count as what they are. It
// does not follow a path that is given to another package.
func TestTestfsChangesPermissionsOnlyWhereListed(t *testing.T) {
	t.Parallel()
	found := map[string]map[string]string{}
	for _, load := range scanLoads(t) {
		for _, pkg := range load {
			if pkg.PkgPath != modulePrefix+"internal/testfs" {
				continue
			}
			for place, references := range permissionReferences(pkg.Fset, pkg.Syntax, pkg.TypesInfo, permissionWriter, permissionChanges) {
				if found[place] == nil {
					found[place] = map[string]string{}
				}
				maps.Copy(found[place], references)
			}
		}
	}
	assert.Empty(t, permissionChangeProblems(found, permissionChanges, permissionReferencesElsewhere))
	for place, reason := range permissionReferencesElsewhere {
		assert.NotEmpty(t, reason, place)
	}
}

// TestPermissionChangeProblemsRules asserts what the check accepts and reports, on
// sources where the function change stands for one that changes permissions.
func TestPermissionChangeProblemsRules(t *testing.T) {
	t.Parallel()
	changes := []permissionChange{{"x.go", "deny", "change", 2, 2, 0, "dir"}}
	const alone, count = "it is not called on the parameter dir alone", "references, want 2"
	for name, tc := range map[string]struct {
		src  string
		want []string
	}{
		"the change and its restore": {`func deny(dir string) func() { change(dir, 1); return func() { (change)(dir, 2) } }`, nil},
		"a third call":               {`func deny(dir string) { change(dir, 1); change(dir, 2); change(dir, 3) }`, []string{"3 " + count}},
		"another directory":          {`func deny(dir string) { change(dir, 1); change(dir+"/..", 2) }`, []string{alone}},
		"one more argument":          {`func deny(dir string) { change(dir, 1); change(dir, 2, 3) }`, []string{alone}},
		"kept in a variable":         {`func deny(dir string) { f := change; f(dir+"/..", 1); change(dir, 1); change(dir, 2) }`, []string{"3 " + count, "it is not called here"}},
		"given to a function":        {`func deny(dir string) { change(dir, 1); run(change) }; func run(func(string, ...int)) {}`, []string{"it is not called here"}},
		"kept outside":               {`var f = change; func deny(dir string) { change(dir, 1); change(dir, 2) }`, []string{"this place is not listed"}},
		"another function":           {`func deny(dir string) { change(dir, 1); change(dir, 2) }; func other(dir string) { change(dir, 1) }`, []string{"this place is not listed"}},
		"a hidden parameter":         {`func deny(dir string) { change(dir, 1); for _, dir := range []string{"/"} { change(dir, 2) } }`, []string{alone}},
		"a parameter assigned":       {`func deny(dir string) { change(dir, 1); dir = "/"; change(dir, 2) }`, []string{"dir is changed", "dir is changed"}},
		"a parameter by address":     {`func deny(dir string) { p := &dir; *p = "/"; change(dir, 1); change(dir, 2) }`, []string{"dir is changed", "dir is changed"}},
		"no such parameter":          {`func deny(d string) { change(d, 1); change(d, 2) }`, []string{"deny has no parameter dir", "deny has no parameter dir"}},
		"no such function":           {``, []string{"0 " + count}},
		"a list of arguments":        {`func deny(dir string) { change(dir, 1); change(dir, []int{2}...) }`, []string{alone}},
		"a parameter of a range":     {`func deny(dir string) { change(dir, 1); for _, dir = range []string{"/"} { change(dir, 2) } }`, []string{"dir is changed", "dir is changed"}},
		"a method":                   {`type w struct{}; func (w) change(string, int) {}; func deny(dir string) { w{}.change(dir, 1); w{}.change(dir, 2) }`, nil},
		"a method value":             {`type w struct{}; func (w) change(string, int) {}; func deny(dir string) { f := w{}.change; f(dir, 1); change(dir, 2) }`, []string{"it is not called here"}},
		"a place that is allowed":    {`func deny(dir string) { change(dir, 1); change(dir, 2) }; var allowed = change`, nil},
		"a place that is gone":       {`func deny(dir string) { change(dir, 1); change(dir, 2) }`, nil},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", "package p\nfunc change(string, ...int) {}\n"+tc.src, parser.SkipObjectResolution)
		require.NoError(t, err, name)
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}}
		_, err = (&types.Config{}).Check("p", fset, []*ast.File{f}, info)
		require.NoError(t, err, name)
		writer := func(obj types.Object) string {
			if obj != nil && obj.Name() == "change" {
				return "change"
			}
			return ""
		}
		var elsewhere map[string]string
		if strings.HasPrefix(name, "a place that is") {
			elsewhere = map[string]string{"x.go  change": "a reason"}
		}
		if name == "a place that is gone" {
			tc.want = []string{"0 references, want 1"}
		}
		got := permissionChangeProblems(permissionReferences(fset, []*ast.File{f}, info, writer, changes), changes, elsewhere)
		require.Len(t, got, len(tc.want), "%s: %v", name, got)
		for i, want := range tc.want {
			assert.Contains(t, got[i], want, name)
		}
	}
}

// TestPermissionWriterNames asserts which functions, methods, types and fields
// count as one that changes permissions or starts a program, and their names.
func TestPermissionWriterNames(t *testing.T) {
	t.Parallel()
	const testfsPath, windowsPath, unixPath = modulePrefix + "internal/testfs", "golang.org/x/sys/windows", "golang.org/x/sys/unix"
	signature := func(recv *types.Var) *types.Signature { return types.NewSignatureType(recv, nil, nil, nil, nil, false) }
	for _, tc := range []struct{ path, kind, name, want string }{
		{"os", "func", "Chmod", "os.Chmod"},
		{"os", "func", "Chown", "os.Chown"},
		{"os", "func", "Lchown", "os.Lchown"},
		{"os", "func", "StartProcess", "os.StartProcess"},
		{"os", "method", "Chmod", "*os.T.Chmod"},
		{"os", "func", "ReadFile", ""},
		{"os/exec", "func", "Command", "os/exec.Command"},
		{"os/exec", "func", "CommandContext", "os/exec.CommandContext"},
		{"os/exec", "type", "Cmd", "os/exec.Cmd"},
		{"os/exec", "field", "Args", "os/exec.Args"},
		{"os/exec", "field", "Path", "os/exec.Path"},
		{"os/exec", "field", "Env", ""},
		{"syscall", "func", "Chmod", "syscall.Chmod"},
		{"syscall", "func", "Fchmodat", "syscall.Fchmodat"},
		{"syscall", "func", "ForkExec", "syscall.ForkExec"},
		{"syscall", "func", "Exec", "syscall.Exec"},
		{"syscall", "func", "StartProcess", "syscall.StartProcess"},
		{"syscall", "func", "Syscall6", "syscall.Syscall6"},
		{"syscall", "func", "LoadLibrary", "syscall.LoadLibrary"},
		{"syscall", "func", "LoadDLL", "syscall.LoadDLL"},
		{"syscall", "func", "NewLazyDLL", "syscall.NewLazyDLL"},
		{"syscall", "func", "Stat", ""},
		{unixPath, "func", "Fchown", unixPath + ".Fchown"},
		{windowsPath, "func", "SetNamedSecurityInfo", windowsPath + ".SetNamedSecurityInfo"},
		{windowsPath, "func", "SetFileAttributes", windowsPath + ".SetFileAttributes"},
		{windowsPath, "func", "ShellExecute", windowsPath + ".ShellExecute"},
		{windowsPath, "func", "NewLazySystemDLL", windowsPath + ".NewLazySystemDLL"},
		{windowsPath, "func", "CreateProcessAsUser", windowsPath + ".CreateProcessAsUser"},
		{windowsPath, "func", "GetNamedSecurityInfo", ""},
		{testfsPath, "func", "RestrictAccess", "RestrictAccess"},
		{testfsPath, "func", "GrantEveryoneRead", "GrantEveryoneRead"},
		{testfsPath, "func", "DenyWrites", "DenyWrites"},
		{testfsPath, "var", "deny", "deny"},
		{testfsPath, "local", "deny", ""},
		{testfsPath, "func", "Tree", ""},
		{"other", "func", "Chmod", ""},
	} {
		pkg := types.NewPackage(tc.path, "p")
		var obj types.Object
		switch tc.kind {
		case "func":
			obj = types.NewFunc(token.NoPos, pkg, tc.name, signature(nil))
		case "method":
			named := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "T", nil), types.NewStruct(nil, nil), nil)
			obj = types.NewFunc(token.NoPos, pkg, tc.name, signature(types.NewVar(token.NoPos, pkg, "", types.NewPointer(named))))
		case "type":
			obj = types.NewTypeName(token.NoPos, pkg, tc.name, nil)
			pkg.Scope().Insert(obj)
		case "field":
			obj = types.NewField(token.NoPos, pkg, tc.name, types.Typ[types.String], false)
		case "var":
			obj = types.NewVar(token.NoPos, pkg, tc.name, types.Typ[types.String])
			pkg.Scope().Insert(obj)
		case "local":
			obj = types.NewVar(token.NoPos, pkg, tc.name, types.Typ[types.String])
		}
		assert.Equal(t, tc.want, permissionWriter(obj), "%s %s.%s", tc.kind, tc.path, tc.name)
	}
	assert.Empty(t, permissionWriter(nil))
}
