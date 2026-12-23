package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stdinCheckAllowed lists, by file and function, the production functions
// outside the package internal/runtime that test a file descriptor or a file
// mode the way a check of stdin does. Each has one such check, and a reason it
// is not a second answer to "is stdin a terminal".
var stdinCheckAllowed = map[string]string{
	"internal/cli/adapter.go buildIO":                   "makes the pipeline's stdin flag from the file descriptor of the reader of the run; the one place the flag is made",
	"internal/cli/adapter.go fileIsTTY":                 "asks about stdout and stderr, for color and layout; never stdin",
	"internal/cli/cygwinpty_windows.go isCygwinPtyPipe": "asks about the pipe of a Cygwin or MSYS terminal on stdin or stderr, by its name, for the sign-in page only; a pipe that is not a console never counts as a terminal for a prompt",
	"internal/cli/filesource.go Read":                   "refuses a --from-file path that opens to a terminal; the file is opened by its path, which may or may not be stdin",
	"internal/cli/filesource.go canShareReadOffset":     "reads the mode of a file opened by path to tell whether it can share the read offset of stdin; it does not ask whether stdin is a terminal",
	"internal/ui/prompter.go PromptSecret":              "decides whether to turn off terminal echo from the descriptor of the reader it was given; whether to prompt at all comes from the pipeline's stdin flag, through CanPrompt",
	"internal/ui/prompter.go readPasswordTTY":           "saves the state of a descriptor PromptSecret found to be a terminal, to restore echo after the password",
}

// stdinImportAllowed are the production files that import a package whose
// purpose is to ask a descriptor about a terminal, each with its reason. A file
// that imports one of these packages under any name, a dot import included, is
// refused unless it is listed.
var stdinImportAllowed = map[string]string{
	"internal/cli/adapter.go":    "makes the pipeline's stdin flag (buildIO) and the terminal answer for stdout and stderr (fileIsTTY)",
	"internal/cli/filesource.go": "refuses a file opened by path that is a terminal",
	"internal/ui/prompter.go":    "turns terminal echo off to read a password",
}

// stdinCheckPackages are the import paths of packages that ask a descriptor
// about a terminal.
var stdinCheckPackages = []string{
	"golang.org/x/term",
	"github.com/mattn/go-isatty",
	"github.com/containerd/console",
}

// stdinCheckNames are the names whose use outside the package internal/runtime
// is a check of stdin or an equivalent: a call that asks a file descriptor
// whether it is a terminal (in golang.org/x/term, in an isatty package or in
// the console package, or a file type, console or pipe call of
// golang.org/x/sys), the device, pipe, socket and type bits of a file mode,
// and the accessors of the pipeline's stdin flag on an Input, which
// runtime.StdinIsTerminal wraps.
var stdinCheckNames = []string{
	"IsTerminal", "IsCygwinTerminal", "Isatty",
	"GetConsoleMode", "GetConsoleScreenBufferInfo", "GetConsoleCP",
	"GetFileType", "GetNamedPipeInfo", "GetStdHandle", "STD_INPUT_HANDLE",
	"IoctlGetTermios", "IoctlGetTermio", "IoctlGetWinsize",
	"ModeCharDevice", "ModeDevice", "ModeNamedPipe", "ModeSocket", "ModeType",
	"StdinInput", "StdinTerminal",
}

// stdinTerminalPackageNames are the names that read the terminal state or size
// of a descriptor. They are common words: the scan counts one only as a
// selector on a package of stdinCheckPackages, whatever name the file imports
// that package under.
var stdinTerminalPackageNames = []string{"GetSize", "GetState", "MakeRaw"}

// inRuntimePackage reports whether path is a file of the package
// internal/runtime itself, which holds the helper and its interface; the
// packages below it are scanned.
func inRuntimePackage(path string) bool {
	rest, ok := strings.CutPrefix(path, "internal/runtime/")
	return ok && !strings.Contains(rest, "/")
}

// stdinCheckSites lists, as "path function", the function of every use, in
// files outside the package internal/runtime, of:
//   - a name in stdinCheckNames;
//   - a name in stdinTerminalPackageNames selected on a package of
//     stdinCheckPackages;
//   - Stat or Fd on os.Stdin, or on a variable the same function assigns
//     os.Stdin to;
//   - Type or IsRegular on the Mode of a variable the same function assigns
//     the result of such a Stat to.
//
// Type and IsRegular alone are not names of the scan: production code asks
// them of files opened by path. The scan reads names inside one function, not
// types: a check that reaches the descriptor of stdin through a field, a
// parameter, a package-level variable or an interface (a reader type-asserted
// to *os.File) and uses none of these names is outside it. So is a raw form
// that names no terminal package or file mode bit: Fstat of descriptor 0 with
// S_IFCHR, or a syscall ioctl on it. A file that imports os under another name or as a dot
// import hides os.Stdin from the scan; stdinOsImportViolations refuses it.
func stdinCheckSites(files []goSource) ([]string, error) {
	terminalNames, err := terminalPackageNames(files)
	if err != nil {
		return nil, err
	}
	var out []string
	err = eachFunc(files, func(filePath, fn string, body ast.Node) {
		if inRuntimePackage(filePath) {
			return
		}
		aliases := stdinAliases(body)
		statVars := stdinStatVars(body, aliases)
		ast.Inspect(body, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if slices.Contains(stdinCheckNames, sel.Sel.Name) || isOnStdin(sel, aliases) ||
				isOnTerminalPackage(sel, terminalNames[filePath]) || isModeTestOnStat(sel, statVars) {
				out = append(out, filePath+" "+fn)
			}
			return true
		})
	})
	return out, err
}

// fileImport is one import of a file: the path of the file, the import path
// and the name the file gives the package ("." for a dot import, "_" for an
// import for its effects).
type fileImport struct{ file, path, name string }

// importsMatching returns, in file order, every import in files whose import
// path the function keep accepts. A package without an explicit name gets the
// last element of its path, without a leading "go-".
func importsMatching(files []goSource, keep func(importPath string) bool) ([]fileImport, error) {
	var out []fileImport
	for _, f := range files {
		file, err := parser.ParseFile(token.NewFileSet(), f.path, f.src, parser.ImportsOnly)
		if err != nil {
			return nil, err
		}
		for _, imp := range file.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return nil, err
			}
			if !keep(p) {
				continue
			}
			name := strings.TrimPrefix(p[strings.LastIndex(p, "/")+1:], "go-")
			if imp.Name != nil {
				name = imp.Name.Name
			}
			out = append(out, fileImport{file: f.path, path: p, name: name})
		}
	}
	return out, nil
}

// isTerminalPackage reports whether importPath is in stdinCheckPackages.
func isTerminalPackage(importPath string) bool {
	return slices.Contains(stdinCheckPackages, importPath)
}

// terminalPackageNames returns, by file path, the names each file gives the
// packages of stdinCheckPackages it imports. A dot import and an import for its
// effects give no name.
func terminalPackageNames(files []goSource) (map[string]map[string]bool, error) {
	imports, err := importsMatching(files, isTerminalPackage)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]bool{}
	for _, imp := range imports {
		if imp.name == "." || imp.name == "_" {
			continue
		}
		if out[imp.file] == nil {
			out[imp.file] = map[string]bool{}
		}
		out[imp.file][imp.name] = true
	}
	return out, nil
}

// isOnTerminalPackage reports whether sel is a name of stdinTerminalPackageNames
// selected on one of names, the local names of the terminal packages of its file.
func isOnTerminalPackage(sel *ast.SelectorExpr, names map[string]bool) bool {
	if !slices.Contains(stdinTerminalPackageNames, sel.Sel.Name) {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && names[id.Name]
}

// isOsStdin reports whether e is os.Stdin.
func isOsStdin(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Stdin" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "os"
}

// stdinAliases returns the names the body assigns os.Stdin to, by := or =
// or in a var declaration.
func stdinAliases(body ast.Node) map[string]bool {
	aliases := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.AssignStmt:
			if len(v.Lhs) == len(v.Rhs) {
				for i, rhs := range v.Rhs {
					if id, ok := v.Lhs[i].(*ast.Ident); ok && isOsStdin(rhs) {
						aliases[id.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			if len(v.Names) == len(v.Values) {
				for i, val := range v.Values {
					if isOsStdin(val) {
						aliases[v.Names[i].Name] = true
					}
				}
			}
		}
		return true
	})
	return aliases
}

// isOnStdin reports whether sel is Stat or Fd of os.Stdin or of a name in
// aliases.
func isOnStdin(sel *ast.SelectorExpr, aliases map[string]bool) bool {
	if sel.Sel.Name != "Stat" && sel.Sel.Name != "Fd" {
		return false
	}
	if isOsStdin(sel.X) {
		return true
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && aliases[id.Name]
}

// stdinStatVars returns the names to which the body assigns the result of Stat
// on os.Stdin or on a name in aliases, as in fi, err := os.Stdin.Stat().
func stdinStatVars(body ast.Node, aliases map[string]bool) map[string]bool {
	vars := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Rhs) != 1 || len(as.Lhs) == 0 {
			return true
		}
		call, ok := as.Rhs[0].(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Stat" || !isOnStdin(sel, aliases) {
			return true
		}
		if id, ok := as.Lhs[0].(*ast.Ident); ok {
			vars[id.Name] = true
		}
		return true
	})
	return vars
}

// isModeTestOnStat reports whether sel is Type or IsRegular of the Mode of a
// name in statVars, as in fi.Mode().IsRegular().
func isModeTestOnStat(sel *ast.SelectorExpr, statVars map[string]bool) bool {
	if sel.Sel.Name != "Type" && sel.Sel.Name != "IsRegular" {
		return false
	}
	call, ok := sel.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	mode, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || mode.Sel.Name != "Mode" {
		return false
	}
	id, ok := mode.X.(*ast.Ident)
	return ok && statVars[id.Name]
}

// stdinOsImportViolations lists, as "path name", every import of os in files
// under a name other than os, a dot import included. isOsStdin looks for the
// identifier os: such an import would hide os.Stdin from the scan. Files of
// the package internal/runtime itself are skipped, as stdinCheckSites skips
// them.
func stdinOsImportViolations(files []goSource) ([]string, error) {
	imports, err := importsMatching(files, func(p string) bool { return p == "os" })
	if err != nil {
		return nil, err
	}
	var out []string
	for _, imp := range imports {
		if imp.name != "os" && imp.name != "_" && !inRuntimePackage(imp.file) {
			out = append(out, imp.file+" "+imp.name)
		}
	}
	return out, nil
}

// stdinCheckViolations are the sites of stdinCheckSites that
// stdinCheckAllowed does not cover: any site outside its functions, and every
// site after the first in one of them.
func stdinCheckViolations(files []goSource) ([]string, error) {
	sites, err := stdinCheckSites(files)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range sites {
		if _, ok := stdinCheckAllowed[s]; ok && !seen[s] {
			seen[s] = true
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// stdinImports lists, as "path import", every import of a package in
// stdinCheckPackages, whatever name the import gives it.
func stdinImports(files []goSource) ([]string, error) {
	imports, err := importsMatching(files, isTerminalPackage)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, imp := range imports {
		out = append(out, imp.file+" "+imp.path)
	}
	return out, nil
}

// stdinImportViolations are the imports of stdinImports from a file that
// stdinImportAllowed does not list.
func stdinImportViolations(files []goSource) ([]string, error) {
	imports, err := stdinImports(files)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range imports {
		path, _, _ := strings.Cut(s, " ")
		if _, ok := stdinImportAllowed[path]; !ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// TestWhetherStdinIsATerminalIsAskedOnlyThroughTheRuntimeHelper asserts that no
// production code outside the package internal/runtime decides on its own
// whether stdin is a terminal: a command asks runtime.StdinIsTerminal; every
// command then gets the one answer of the pipeline (true for a console on
// Windows and a terminal device elsewhere, false for a pipe, a file and the
// null device). A
// check of a file descriptor or a file mode that stays has a row in
// stdinCheckAllowed with its reason, and a file that imports a package that
// asks a descriptor about a terminal has a row in stdinImportAllowed. The scan
// reads names; a check of stdin through a field, a parameter, a
// package-level variable or an interface, or through the raw forms Fstat with
// S_IFCHR and a syscall ioctl, is outside it; so is a Type or IsRegular test of
// a mode that no Stat of os.Stdin in the same function produced.
func TestWhetherStdinIsATerminalIsAskedOnlyThroughTheRuntimeHelper(t *testing.T) {
	t.Run("the repository", func(t *testing.T) {
		files := productionSources(t)
		got, err := stdinCheckViolations(files)
		require.NoError(t, err)
		assert.Empty(t, got, "whether stdin is a terminal is asked only through runtime.StdinIsTerminal, and a check that must stay is listed in stdinCheckAllowed")
		sites, err := stdinCheckSites(files)
		require.NoError(t, err)
		for site, why := range stdinCheckAllowed {
			assert.NotEmpty(t, why, site)
			assert.Contains(t, sites, site, "an allowed site that no longer exists is removed from stdinCheckAllowed")
		}
		badImports, err := stdinImportViolations(files)
		require.NoError(t, err)
		assert.Empty(t, badImports, "a package that asks a descriptor about a terminal is imported only by the files of stdinImportAllowed")
		imports, err := stdinImports(files)
		require.NoError(t, err)
		for path, why := range stdinImportAllowed {
			assert.NotEmpty(t, why, path)
			assert.True(t, slices.ContainsFunc(imports, func(s string) bool { return strings.HasPrefix(s, path+" ") }),
				"%s is listed in stdinImportAllowed and no longer imports such a package", path)
		}
	})
	const helper = "package catalog\n\nfunc stdinTerminal(in runtime.Input) bool {\n\tsi, ok := in.(runtime.StdinInput)\n\treturn ok && si.StdinTerminal()\n}\n"
	one := func(path, body string) []goSource { return []goSource{{path, "package x\n\n" + body + "\n"}} }
	withTerm := func(body string) []goSource {
		return []goSource{{"internal/engine/x/x.go", "package x\n\nimport \"golang.org/x/term\"\n\n" + body + "\n"}}
	}
	for _, tc := range []struct {
		name  string
		files []goSource
		want  []string
	}{
		{"a private copy of the helper", []goSource{{"internal/engine/catalog/install.go", helper}},
			[]string{"internal/engine/catalog/install.go stdinTerminal", "internal/engine/catalog/install.go stdinTerminal"}},
		{"term.IsTerminal of the descriptor of stdin", one("internal/engine/x/x.go",
			"func f() bool { return term.IsTerminal(int(os.Stdin.Fd())) }"),
			[]string{"internal/engine/x/x.go f", "internal/engine/x/x.go f"}},
		{"an isatty package under another name", one("internal/engine/x/x.go",
			"func f(fd uintptr) bool { return tty.Isatty(fd) || tty.IsCygwinTerminal(fd) }"),
			[]string{"internal/engine/x/x.go f", "internal/engine/x/x.go f"}},
		{"the character device bit of the mode of stdin", one("internal/engine/x/x.go",
			"func f() bool { fi, _ := os.Stdin.Stat(); return fi.Mode()&os.ModeCharDevice != 0 }"),
			[]string{"internal/engine/x/x.go f", "internal/engine/x/x.go f"}},
		{"the device bit of a mode", one("internal/engine/x/x.go",
			"func f(fi os.FileInfo) bool { return fi.Mode()&os.ModeDevice != 0 }"),
			[]string{"internal/engine/x/x.go f"}},
		{"the pipe bit of the mode of a variable that holds stdin", one("internal/engine/x/x.go",
			"func f() bool { std := os.Stdin; fi, _ := std.Stat(); return fi.Mode()&os.ModeNamedPipe != 0 }"),
			[]string{"internal/engine/x/x.go f", "internal/engine/x/x.go f"}},
		{"the descriptor of a variable that holds stdin", one("internal/engine/x/x.go",
			"func f() uintptr { f := os.Stdin; return f.Fd() }"),
			[]string{"internal/engine/x/x.go f"}},
		{"a variable declared with stdin", one("internal/engine/x/x.go",
			"func f() uintptr { var in = os.Stdin; return in.Fd() }"),
			[]string{"internal/engine/x/x.go f"}},
		{"the size of the terminal of a descriptor", withTerm("func f() bool { _, _, err := term.GetSize(0); return err == nil }"),
			[]string{"internal/engine/x/x.go f"}},
		{"the terminal state under another import name", []goSource{{"internal/engine/x/x.go",
			"package x\n\nimport t \"golang.org/x/term\"\n\nfunc f() { _, _ = t.GetState(0) }\n"}},
			[]string{"internal/engine/x/x.go f"}},
		{"the size of a terminal from a console package", []goSource{{"internal/engine/x/x.go",
			"package x\n\nimport \"github.com/containerd/console\"\n\nfunc f() { _, _ = console.GetSize(0) }\n"}},
			[]string{"internal/engine/x/x.go f"}},
		{"a getter of the same name on something else", one("internal/engine/x/x.go",
			"func f(x *thing) { _ = x.GetSize(); _ = x.GetState(); _ = x.MakeRaw() }"), nil},
		{"a getter of the same name with the terminal package imported", withTerm(
			"func f(x *thing) { _ = x.GetSize(); _ = x.GetState(); _ = x.MakeRaw() }"), nil},
		{"the file type and the standard handle on Windows", one("internal/engine/x/x.go",
			"func f() bool { h, _ := windows.GetStdHandle(windows.STD_INPUT_HANDLE); t, _ := windows.GetFileType(h); return t == windows.FILE_TYPE_CHAR }"),
			[]string{"internal/engine/x/x.go f", "internal/engine/x/x.go f", "internal/engine/x/x.go f"}},
		{"the console mode of a Windows handle", one("internal/engine/x/x.go",
			"func f(h windows.Handle) bool { var m uint32; return windows.GetConsoleMode(h, &m) == nil }"),
			[]string{"internal/engine/x/x.go f"}},
		{"the type bits of a mode", one("internal/engine/x/x.go",
			"func f(fi os.FileInfo) bool { return fi.Mode()&os.ModeType != 0 }"),
			[]string{"internal/engine/x/x.go f"}},
		{"the socket bit of a mode", one("internal/engine/x/x.go",
			"func f(fi os.FileInfo) bool { return fi.Mode()&os.ModeSocket != 0 }"),
			[]string{"internal/engine/x/x.go f"}},
		{"the console screen buffer of a Windows handle", one("internal/engine/x/x.go",
			"func f(h windows.Handle) bool { var i windows.ConsoleScreenBufferInfo; return windows.GetConsoleScreenBufferInfo(h, &i) == nil }"),
			[]string{"internal/engine/x/x.go f"}},
		{"the pipe information of a Windows handle", one("internal/engine/x/x.go",
			"func f(h windows.Handle) bool { return windows.GetNamedPipeInfo(h, nil, nil, nil, nil) == nil }"),
			[]string{"internal/engine/x/x.go f"}},
		{"the console input code page", one("internal/engine/x/x.go",
			"func f() bool { cp, _ := windows.GetConsoleCP(); return cp != 0 }"),
			[]string{"internal/engine/x/x.go f"}},
		{"the type of the mode of the stat of stdin", one("internal/engine/x/x.go",
			"func f() bool { fi, _ := os.Stdin.Stat(); return fi.Mode().Type() == 0 }"),
			[]string{"internal/engine/x/x.go f", "internal/engine/x/x.go f"}},
		{"the regular bit of the mode of the stat of stdin", one("internal/engine/x/x.go",
			"func f() bool { fi, _ := os.Stdin.Stat(); return fi.Mode().IsRegular() }"),
			[]string{"internal/engine/x/x.go f", "internal/engine/x/x.go f"}},
		{"the regular bit of the stat of a variable that holds stdin", one("internal/engine/x/x.go",
			"func f() bool { in := os.Stdin; fi, _ := in.Stat(); return fi.Mode().IsRegular() }"),
			[]string{"internal/engine/x/x.go f", "internal/engine/x/x.go f"}},
		{"the type and regular bits of a file opened by path", one("internal/engine/x/x.go",
			"func f(path string) bool { fi, _ := os.Stat(path); return fi.Mode().IsRegular() && fi.Mode().Type() == 0 }"), nil},
		{"a check in a package-level variable", one("internal/engine/x/x.go",
			"var isTerm = func() bool { return term.IsTerminal(0) }"),
			[]string{"internal/engine/x/x.go isTerm"}},
		{"a check in a package below internal/runtime", one("internal/runtime/completion/x.go",
			"func f() bool { return term.IsTerminal(0) }"),
			[]string{"internal/runtime/completion/x.go f"}},
		{"a check in the package internal/runtime", []goSource{{"internal/runtime/command.go", helper}}, nil},
		{"the helper itself", []goSource{{"internal/engine/catalog/install.go",
			"package catalog\n\nfunc f(in runtime.Input) bool { return runtime.StdinIsTerminal(in) }\n"}}, nil},
		{"stdin passed on and stdout read for its descriptor", one("internal/cli/run.go",
			"func f() { root.Reader = os.Stdin; _ = os.Stdout.Fd(); o := os.Stdout; _ = o.Stat }"), nil},
		{"a variable that holds something else", one("internal/engine/x/x.go",
			"func f(r io.Reader) { in := r; _ = in.Stat }"), nil},
		{"a second check in a listed function", one("internal/ui/prompter.go",
			"func (p *Prompter) PromptSecret() { _ = term.IsTerminal(1); _ = term.IsTerminal(2) }"),
			[]string{"internal/ui/prompter.go PromptSecret"}},
		{"a listed function with one check", one("internal/ui/prompter.go",
			"func (p *Prompter) PromptSecret() { _ = term.IsTerminal(1) }"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stdinCheckViolations(tc.files)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestTerminalPackagesAreImportedOnlyByTheListedFiles asserts that a file
// imports a package that asks a descriptor about a terminal, under any name
// and as a dot import too, only when stdinImportAllowed lists the file.
func TestTerminalPackagesAreImportedOnlyByTheListedFiles(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		want []string
	}{
		{"x/term by name", "package x\n\nimport \"golang.org/x/term\"\n", []string{"internal/engine/x/x.go golang.org/x/term"}},
		{"x/term under another name", "package x\n\nimport t \"golang.org/x/term\"\n", []string{"internal/engine/x/x.go golang.org/x/term"}},
		{"x/term as a dot import", "package x\n\nimport . \"golang.org/x/term\"\n", []string{"internal/engine/x/x.go golang.org/x/term"}},
		{"x/term for its effects", "package x\n\nimport _ \"golang.org/x/term\"\n", []string{"internal/engine/x/x.go golang.org/x/term"}},
		{"an isatty package", "package x\n\nimport \"github.com/mattn/go-isatty\"\n", []string{"internal/engine/x/x.go github.com/mattn/go-isatty"}},
		{"a console package", "package x\n\nimport (\n\t\"os\"\n\t\"github.com/containerd/console\"\n)\n", []string{"internal/engine/x/x.go github.com/containerd/console"}},
		{"another package of golang.org/x", "package x\n\nimport \"golang.org/x/sys/windows\"\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stdinImportViolations([]goSource{{"internal/engine/x/x.go", tc.src}})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
	listed, err := stdinImportViolations([]goSource{{"internal/ui/prompter.go", "package ui\n\nimport \"golang.org/x/term\"\n"}})
	require.NoError(t, err)
	assert.Empty(t, listed, "a listed file may import it")
}

// TestOsIsImportedOnlyUnderItsOwnName asserts that no production file imports
// os under another name or as a dot import: the scan for checks of stdin looks
// for the identifier os: such an import would hide os.Stdin from it. The files
// of the package internal/runtime itself are not scanned, as in the scan.
func TestOsIsImportedOnlyUnderItsOwnName(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		src  string
		want []string
	}{
		{"os by name", "internal/engine/x/x.go", "package x\n\nimport \"os\"\n", nil},
		{"os under another name", "internal/engine/x/x.go", "package x\n\nimport stdos \"os\"\n", []string{"internal/engine/x/x.go stdos"}},
		{"os as a dot import", "internal/engine/x/x.go", "package x\n\nimport . \"os\"\n", []string{"internal/engine/x/x.go ."}},
		{"os for its effects", "internal/engine/x/x.go", "package x\n\nimport _ \"os\"\n", nil},
		{"another package under a name", "internal/engine/x/x.go", "package x\n\nimport stdos \"os/exec\"\n", nil},
		{"os under another name in the package internal/runtime", "internal/runtime/x.go", "package x\n\nimport stdos \"os\"\n", nil},
		{"os under another name below internal/runtime", "internal/runtime/completion/x.go", "package x\n\nimport stdos \"os\"\n", []string{"internal/runtime/completion/x.go stdos"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stdinOsImportViolations([]goSource{{tc.path, tc.src}})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
	got, err := stdinOsImportViolations(productionSources(t))
	require.NoError(t, err)
	assert.Empty(t, got, "os is imported under its own name: the scan sees os.Stdin only then")
}
