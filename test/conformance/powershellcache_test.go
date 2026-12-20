package conformance

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// powerShellHelper is the function of internal/testfs that gives a PowerShell
// its own cache directory.
const powerShellHelper = "PowerShellEnv"

// powerShellBuilder is a function that makes the environment of PowerShell
// starts: it calls the helper with the test's t and stores the result. literal
// is a type that only the builder and the functions in literalOK (each with its
// reason) write as a composite literal in its directory. No other function
// builds a value of the type.
type powerShellBuilder struct {
	file, function string
	literal        string
	literalOK      map[string]string
}

// powerShellStartFunction is a function that starts a shell it takes as a
// parameter or a field. Every Env it sets for a start comes from env, an
// expression that holds what builder made.
type powerShellStartFunction struct {
	file, function string
	builder        string
	env            string
}

// powerShellRow is a test that starts PowerShell itself. It makes its
// environment with the helper, once, with the t of the test or subtest that
// starts the process.
type powerShellRow struct {
	file, function string
}

// powerShellAllowed is a file, or with function set a function in it, that the
// guard leaves out, with the reason.
type powerShellAllowed struct {
	file, function, reason string
}

// powerShellRows is the table of every place a test starts a PowerShell.
type powerShellRows struct {
	builders []powerShellBuilder
	starts   []powerShellStartFunction
	direct   []powerShellRow
	allowed  []powerShellAllowed
}

const completionsDir = "internal/cli/completions/"

// powerShellTable is the table the guard checks the repository against.
var powerShellTable = powerShellRows{
	builders: []powerShellBuilder{
		{file: completionsDir + "doubledash_test.go", function: "newTabSession", literal: "tabSession"},
		{
			file: "test/conformance/exactvaluepaste_test.go", function: "powerShell", literal: "pasteShell",
			literalOK: map[string]string{"posixShell": "the shell of a POSIX program, which has no PowerShell cache"},
		},
	},
	starts: []powerShellStartFunction{
		{file: completionsDir + "doubledash_test.go", function: "tabSession.run", builder: "newTabSession", env: "s.env"},
		{file: "test/conformance/exactvaluepaste_test.go", function: "runPaste", builder: "powerShell", env: "sh.environment()"},
		{file: "test/conformance/stdinpipe_test.go", function: "runStdinPipe", builder: "powerShell", env: "sh.environment()"},
	},
	direct: []powerShellRow{
		{completionsDir + "pwsh_exec_test.go", "TestPwshCompletionScriptExecutesSafely"},
		{completionsDir + "pwsh_exec_test.go", "TestPwshRequestShape"},
		{completionsDir + "pwsh_exec_test.go", "TestPwshCompletionDeliversPayloadAsLiteralArgument"},
		{completionsDir + "pwsh_exec_test.go", "TestPwshCompletionRespectsCursorAndLiteralWildcards"},
		{completionsDir + "pwsh_continuation_test.go", "TestPwshKeyValueCandidatesCarryNoTrailingSpace"},
		{completionsDir + "pwsh_description_test.go", "TestPwshShowsTheDescriptionAsToolTip"},
		{completionsDir + "pwsh_execcommand_test.go", "TestPwshCompletesFilesForAnExecCommandPath"},
	},
	allowed: []powerShellAllowed{
		{"cmd/rancher/outdated_test.go", "runMainProcessStdin", "starts the rancher binary, which is not a shell"},
		{"install/windows_harness_test.go", "", "runs on Windows only, where each test has its own LOCALAPPDATA through psEnv and PowerShell keeps its cache there"},
		{"install/windows_install_test.go", "", "runs on Windows only, where each test has its own LOCALAPPDATA through psEnv or newWinHome and PowerShell keeps its cache there; shortPathName starts Windows PowerShell only to read a path"},
	},
}

// powerShellWords are the words that make a start through a program the scan
// cannot trace a start of PowerShell: a function, a receiver type, a file or
// a directory that has one of them in its name.
var powerShellWords = []string{"pwsh", "powershell", "paste", "stdin"}

// powerShellStart is one start of a program in a test: where, which function
// holds it, the variable that holds the command, the innermost function and
// the innermost function with a testing parameter around it, and the
// expressions the test assigns to the Env of the command.
type powerShellStart struct {
	line     int
	cmdVar   string
	indirect bool
	fn       ast.Node
	testFn   ast.Node
	envs     []ast.Expr
}

// powerShellHelperCall is one call of the helper.
type powerShellHelperCall struct {
	call      *ast.CallExpr
	line      int
	discarded bool
	ownT      bool
	testFn    ast.Node
}

// powerShellRoot is a top-level declaration of a test file with what the
// scan found in it.
type powerShellRoot struct {
	path, key string
	starts    []*powerShellStart
	helpers   []*powerShellHelperCall
	stored    bool
	literals  []string
	assigned  map[string][]ast.Expr
	forced    bool
}

// isPowerShellName reports whether a program name, with or without a
// directory and an .exe suffix, is pwsh or powershell.
func isPowerShellName(program string) bool {
	program = strings.ToLower(strings.ReplaceAll(program, "\\", "/"))
	program = strings.TrimSuffix(path.Base(program), ".exe")
	return program == "pwsh" || program == "powershell"
}

// powerShellLiteral returns the value of a string literal.
func powerShellLiteral(e ast.Expr) (string, bool) {
	lit, ok := ast.Unparen(e).(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// rootIdent returns the identifier at the start of a selector, index or
// parenthesized expression.
func rootIdent(e ast.Expr) *ast.Ident {
	for {
		switch x := e.(type) {
		case *ast.Ident:
			return x
		case *ast.SelectorExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		default:
			return nil
		}
	}
}

// powerShellCallee returns the name of the function a call names: the identifier,
// or the selected name of a package or method call.
func powerShellCallee(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// powerShellSource says whether an expression holds a PowerShell program
// ("pwsh"), a program that is another shell or tool ("other"), or neither.
// A program comes from requireShell or LookPath with literal names, from the
// install tests' functions that return their PowerShell hosts, or from a
// variable the scan already traced to one.
func powerShellSource(e ast.Expr, pwsh, other map[string]bool) string {
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		var names []ast.Expr
		switch powerShellCallee(x) {
		case "requireShell":
			if len(x.Args) > 1 {
				names = x.Args[1:]
			}
		case "LookPath":
			names = x.Args
		case "requirePowerShell", "powerShells", "availablePowerShells":
			return "pwsh"
		default:
			return ""
		}
		kind := ""
		for _, a := range names {
			s, ok := powerShellLiteral(a)
			if !ok {
				continue
			}
			if isPowerShellName(s) {
				return "pwsh"
			}
			kind = "other"
		}
		return kind
	case *ast.Ident, *ast.SelectorExpr, *ast.IndexExpr:
		if id := rootIdent(x); id != nil {
			switch {
			case pwsh[id.Name]:
				return "pwsh"
			case other[id.Name]:
				return "other"
			}
		}
	}
	return ""
}

// powerShellNames traces, in one declaration, the variables that hold a
// PowerShell program and those that hold another one.
func powerShellNames(root ast.Node) (pwsh, other map[string]bool) {
	pwsh, other = map[string]bool{}, map[string]bool{}
	mark := func(targets []ast.Expr, kind string) {
		for _, target := range targets {
			id, ok := target.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			switch kind {
			case "pwsh":
				pwsh[id.Name] = true
			case "other":
				other[id.Name] = true
			}
		}
	}
	assign := func(lhs, rhs []ast.Expr) {
		if len(rhs) == 1 {
			mark(lhs, powerShellSource(rhs[0], pwsh, other))
			return
		}
		if len(lhs) == len(rhs) {
			for i := range lhs {
				mark(lhs[i:i+1], powerShellSource(rhs[i], pwsh, other))
			}
		}
	}
	parameters := func(fields *ast.FieldList) {
		if fields == nil {
			return
		}
		for _, field := range fields.List {
			if types.ExprString(field.Type) == "powerShell" {
				for _, id := range field.Names {
					pwsh[id.Name] = true
				}
			}
		}
	}
	for range 3 {
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				parameters(n.Type.Params)
			case *ast.FuncLit:
				parameters(n.Type.Params)
			case *ast.AssignStmt:
				assign(n.Lhs, n.Rhs)
			case *ast.ValueSpec:
				names := make([]ast.Expr, len(n.Names))
				for i, id := range n.Names {
					names[i] = id
				}
				assign(names, n.Values)
			case *ast.RangeStmt:
				var targets []ast.Expr
				for _, target := range []ast.Expr{n.Key, n.Value} {
					if target != nil {
						targets = append(targets, target)
					}
				}
				mark(targets, powerShellSource(n.X, pwsh, other))
			}
			return true
		})
	}
	return pwsh, other
}

// testingParameters returns the names of the parameters of a function that
// are a test, benchmark or fuzz target, or a testing.TB.
func testingParameters(n ast.Node) []string {
	var fields *ast.FieldList
	switch f := n.(type) {
	case *ast.FuncDecl:
		fields = f.Type.Params
	case *ast.FuncLit:
		fields = f.Type.Params
	}
	if fields == nil {
		return nil
	}
	var names []string
	for _, field := range fields.List {
		switch types.ExprString(field.Type) {
		case "*testing.T", "*testing.B", "*testing.F", "testing.TB":
			for _, id := range field.Names {
				names = append(names, id.Name)
			}
		}
	}
	return names
}

// declarationKey names a top-level declaration: Name for a function,
// Type.Name for a method, and a fixed text for any other declaration.
func declarationKey(d ast.Decl) string {
	fd, ok := d.(*ast.FuncDecl)
	if !ok {
		return "package level"
	}
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	recv := types.ExprString(fd.Recv.List[0].Type)
	recv = strings.TrimPrefix(recv, "*")
	if i := strings.IndexByte(recv, '['); i >= 0 {
		recv = recv[:i]
	}
	return recv + "." + fd.Name.Name
}

// helperSources returns the calls of the helper an expression comes from: the
// call itself, the first argument of an append, or a variable assigned one of
// those in the same declaration.
func helperSources(e ast.Expr, assigned map[string][]ast.Expr, seen map[string]bool) []*ast.CallExpr {
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		if powerShellCallee(x) == powerShellHelper {
			return []*ast.CallExpr{x}
		}
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "append" && len(x.Args) > 0 {
			return helperSources(x.Args[0], assigned, seen)
		}
	case *ast.Ident:
		if seen[x.Name] {
			return nil
		}
		seen[x.Name] = true
		var calls []*ast.CallExpr
		for _, rhs := range assigned[x.Name] {
			calls = append(calls, helperSources(rhs, assigned, seen)...)
		}
		return calls
	}
	return nil
}

// envRoot returns the expression an Env value starts from: the first
// argument of every append.
func envRoot(e ast.Expr) ast.Expr {
	for {
		call, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok {
			return e
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok || id.Name != "append" || len(call.Args) == 0 {
			return e
		}
		e = call.Args[0]
	}
}

// mentionsPowerShellWord reports whether any of the names has one of
// powerShellWords in it.
func mentionsPowerShellWord(names ...string) bool {
	for _, name := range names {
		lower := strings.ToLower(name)
		for _, word := range powerShellWords {
			if strings.Contains(lower, word) {
				return true
			}
		}
	}
	return false
}

// scanPowerShellRoot finds, in one top-level declaration, every start of a
// PowerShell, every call of the helper and whether the result of one is
// stored.
func scanPowerShellRoot(fset *token.FileSet, filePath, execName string, decl ast.Decl, forced func(file, function string) bool) *powerShellRoot {
	r := &powerShellRoot{path: filePath, key: declarationKey(decl), assigned: map[string][]ast.Expr{}}
	r.forced = forced(filePath, r.key)
	pwsh, other := powerShellNames(decl)
	record := func(lhs, rhs []ast.Expr) {
		if len(lhs) != len(rhs) {
			return
		}
		for i := range lhs {
			if id, ok := lhs[i].(*ast.Ident); ok {
				r.assigned[id.Name] = append(r.assigned[id.Name], rhs[i])
			}
		}
	}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			record(n.Lhs, n.Rhs)
		case *ast.ValueSpec:
			names := make([]ast.Expr, len(n.Names))
			for i, id := range n.Names {
				names[i] = id
			}
			record(names, n.Values)
		}
		return true
	})
	derived := func(e ast.Expr) bool {
		return len(helperSources(e, r.assigned, map[string]bool{})) > 0
	}

	var stack []ast.Node
	ast.Inspect(decl, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.CallExpr:
			r.visitCall(fset, n, stack, execName, pwsh, other)
		case *ast.CompositeLit:
			if n.Type != nil {
				r.literals = append(r.literals, types.ExprString(n.Type))
			}
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i := range n.Lhs {
					switch n.Lhs[i].(type) {
					case *ast.SelectorExpr, *ast.IndexExpr:
						r.stored = r.stored || derived(n.Rhs[i])
					}
				}
			}
		case *ast.KeyValueExpr:
			r.stored = r.stored || derived(n.Value)
		case *ast.ReturnStmt:
			for _, result := range n.Results {
				r.stored = r.stored || derived(result)
			}
		}
		return true
	})
	return r
}

// visitCall records the call when it starts a program the scan reads as a
// PowerShell, or calls the helper.
func (r *powerShellRoot) visitCall(fset *token.FileSet, call *ast.CallExpr, stack []ast.Node, execName string, pwsh, other map[string]bool) {
	line := fset.Position(call.Pos()).Line
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && execName != "" {
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == execName && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
			program := 0
			if sel.Sel.Name == "CommandContext" {
				program = 1
			}
			if len(call.Args) > program {
				r.visitStart(fset, call, call.Args[program], stack, pwsh, other)
			}
		}
	}
	if powerShellCallee(call) != powerShellHelper {
		return
	}
	h := &powerShellHelperCall{call: call, line: line}
	h.testFn = innermost(stack, func(n ast.Node) bool { return len(testingParameters(n)) > 0 })
	if h.testFn != nil && len(call.Args) > 0 {
		if id, ok := call.Args[0].(*ast.Ident); ok {
			h.ownT = slices.Contains(testingParameters(h.testFn), id.Name)
		}
	}
	if len(stack) >= 2 {
		switch parent := stack[len(stack)-2].(type) {
		case *ast.ExprStmt:
			h.discarded = true
		case *ast.AssignStmt:
			for i, rhs := range parent.Rhs {
				if rhs != ast.Expr(call) {
					continue
				}
				switch {
				case len(parent.Lhs) == len(parent.Rhs):
					h.discarded = isBlank(parent.Lhs[i])
				case len(parent.Rhs) == 1:
					h.discarded = isBlank(parent.Lhs[0])
				}
			}
		}
	}
	r.helpers = append(r.helpers, h)
}

func isBlank(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "_"
}

// innermost returns the closest enclosing function, a declaration or a
// literal, of the stack that satisfies match.
func innermost(stack []ast.Node, match func(ast.Node) bool) ast.Node {
	for _, n := range slices.Backward(stack) {
		switch n.(type) {
		case *ast.FuncDecl, *ast.FuncLit:
			if match(n) {
				return n
			}
		}
	}
	return nil
}

// visitStart records a start of a PowerShell, or of a program the scan cannot
// trace in a place that names PowerShell, paste or stdin.
func (r *powerShellRoot) visitStart(fset *token.FileSet, call *ast.CallExpr, program ast.Expr, stack []ast.Node, pwsh, other map[string]bool) {
	start := &powerShellStart{line: fset.Position(call.Pos()).Line}
	if s, ok := powerShellLiteral(program); ok {
		if !isPowerShellName(s) {
			return
		}
	} else {
		switch powerShellSource(program, pwsh, other) {
		case "pwsh":
		case "other":
			return
		default:
			if !r.forced && !mentionsPowerShellWord(r.key, path.Base(r.path), path.Dir(r.path)) {
				return
			}
			start.indirect = true
		}
	}
	start.fn = innermost(stack, func(ast.Node) bool { return true })
	start.testFn = innermost(stack, func(n ast.Node) bool { return len(testingParameters(n)) > 0 })
	if len(stack) >= 2 {
		if parent, ok := stack[len(stack)-2].(*ast.AssignStmt); ok {
			for i, rhs := range parent.Rhs {
				if rhs != ast.Expr(call) || i >= len(parent.Lhs) {
					continue
				}
				if id, ok := parent.Lhs[i].(*ast.Ident); ok {
					start.cmdVar = id.Name
				}
			}
		}
	}
	if start.cmdVar != "" && start.fn != nil {
		ast.Inspect(start.fn, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
				return true
			}
			if types.ExprString(assign.Lhs[0]) == start.cmdVar+".Env" {
				start.envs = append(start.envs, assign.Rhs[0])
			}
			return true
		})
	}
	r.starts = append(r.starts, start)
}

// powerShellCacheProblems scans the Go test files in sources (path to text)
// and returns what is wrong with the PowerShell starts in them, against rows.
func powerShellCacheProblems(sources map[string]string, rows powerShellRows) []string {
	var problems []string
	fset := token.NewFileSet()
	var roots []*powerShellRoot
	forced := func(file, function string) bool {
		return slices.ContainsFunc(rows.starts, func(s powerShellStartFunction) bool { return s.file == file && s.function == function })
	}
	paths := make([]string, 0, len(sources))
	for p := range sources {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		file, err := parser.ParseFile(fset, p, sources[p], 0)
		if err != nil {
			problems = append(problems, p+": "+err.Error())
			continue
		}
		execName := execImportName(file)
		for _, decl := range file.Decls {
			roots = append(roots, scanPowerShellRoot(fset, p, execName, decl, forced))
		}
	}
	find := func(file, function string) *powerShellRoot {
		for _, r := range roots {
			if r.path == file && r.key == function {
				return r
			}
		}
		return nil
	}
	var calls = map[*ast.CallExpr]*powerShellHelperCall{}
	for _, r := range roots {
		for _, h := range r.helpers {
			calls[h.call] = h
		}
	}
	where := func(r *powerShellRoot, line int) string {
		return r.path + ":" + strconv.Itoa(line) + ": " + r.key + ": "
	}

	startsIn := map[string]int{}
	for _, r := range roots {
		for _, h := range r.helpers {
			switch {
			case h.discarded:
				problems = append(problems, where(r, h.line)+"the result of testfs."+powerShellHelper+" is not used")
			case !h.ownT:
				problems = append(problems, where(r, h.line)+"testfs."+powerShellHelper+" takes the t of the innermost function that has one, as its first argument")
			}
		}
		for _, start := range r.starts {
			startsIn[r.path+" "]++
			startsIn[r.path+" "+r.key]++
			what := "a PowerShell start"
			if start.indirect {
				what = "a start of a program the scan cannot trace, in a function, type, file or directory that names PowerShell, paste or stdin"
			}
			if i := slices.IndexFunc(rows.allowed, func(a powerShellAllowed) bool {
				return a.file == r.path && (a.function == "" || a.function == r.key)
			}); i >= 0 {
				continue
			}
			if i := slices.IndexFunc(rows.starts, func(s powerShellStartFunction) bool { return s.file == r.path && s.function == r.key }); i >= 0 {
				row := rows.starts[i]
				problems = append(problems, checkStartFunctionEnv(start, row, where(r, start.line))...)
				continue
			}
			if slices.ContainsFunc(rows.direct, func(d powerShellRow) bool { return d.file == r.path && d.function == r.key }) {
				problems = append(problems, checkDirectEnv(r, start, calls, where(r, start.line))...)
				continue
			}
			problems = append(problems, where(r, start.line)+what+" is in no row of the PowerShell table: add the test to the direct rows with an Env made by testfs."+powerShellHelper+", or explain it in an allowed row")
		}
	}

	for _, b := range rows.builders {
		r := find(b.file, b.function)
		switch {
		case r == nil:
			problems = append(problems, "builder "+b.function+": no function of that name in "+b.file)
			continue
		case len(r.helpers) == 0:
			problems = append(problems, b.file+": "+b.function+" does not call testfs."+powerShellHelper)
		case !r.stored:
			problems = append(problems, b.file+": "+b.function+" does not store the result of testfs."+powerShellHelper+" in a field, a literal or a return value")
		}
		for _, other := range roots {
			if path.Dir(other.path) != path.Dir(b.file) || other.key == b.function {
				continue
			}
			if _, ok := b.literalOK[other.key]; ok {
				continue
			}
			if slices.Contains(other.literals, b.literal) {
				problems = append(problems, other.path+": "+other.key+" builds a "+b.literal+" itself: only "+b.function+" makes one, and "+b.function+" takes its environment from the helper")
			}
		}
		for function, reason := range b.literalOK {
			if strings.TrimSpace(reason) == "" {
				problems = append(problems, b.function+": the literalOK row for "+function+" has no reason")
			}
		}
	}
	for _, s := range rows.starts {
		switch r := find(s.file, s.function); {
		case r == nil:
			problems = append(problems, "start function "+s.function+": no function of that name in "+s.file)
		case len(r.starts) == 0:
			problems = append(problems, s.file+": "+s.function+" is a row of start functions and starts nothing")
		}
		if !slices.ContainsFunc(rows.builders, func(b powerShellBuilder) bool { return b.function == s.builder }) {
			problems = append(problems, "start function "+s.function+": its builder "+s.builder+" is not a row of builders")
		}
	}
	for _, d := range rows.direct {
		switch r := find(d.file, d.function); {
		case r == nil:
			problems = append(problems, "direct row "+d.function+": no function of that name in "+d.file)
		case len(r.starts) == 0:
			problems = append(problems, d.file+": "+d.function+" is a direct row and starts nothing")
		}
	}
	for _, a := range rows.allowed {
		if strings.TrimSpace(a.reason) == "" {
			problems = append(problems, a.file+": the allowed row for "+strings.TrimSpace(a.file+" "+a.function)+" has no reason")
		}
		if startsIn[a.file+" "+a.function] == 0 {
			problems = append(problems, a.file+": the allowed row for "+strings.TrimSpace(a.file+" "+a.function)+" matches no start")
		}
	}
	slices.Sort(problems)
	return slices.Compact(problems)
}

// checkStartFunctionEnv checks the Env of one start in a function of the
// start-function rows: every value comes from the expression of the row, or
// from the Env the command already has, and one does come from the row. A
// program that is a parameter or a field counts as a start there.
func checkStartFunctionEnv(start *powerShellStart, row powerShellStartFunction, at string) []string {
	if start.cmdVar == "" {
		return []string{at + "the command is not assigned to a variable and its Env cannot be checked"}
	}
	var problems []string
	found := false
	for _, env := range start.envs {
		root := types.ExprString(envRoot(env))
		switch root {
		case row.env:
			found = true
		case start.cmdVar + ".Env":
		default:
			problems = append(problems, at+"Env is built from "+root+", want "+row.env+" from "+row.builder)
		}
	}
	if !found && len(problems) == 0 {
		problems = append(problems, at+"the command has no Env from "+row.env+" (made by "+row.builder+")")
	}
	return problems
}

// checkDirectEnv checks the Env of one start in a direct row: every value
// comes from a call of the helper made with the t of the same test or
// subtest, or from the Env the command already has, and one does.
func checkDirectEnv(r *powerShellRoot, start *powerShellStart, calls map[*ast.CallExpr]*powerShellHelperCall, at string) []string {
	if start.cmdVar == "" {
		return []string{at + "the command is not assigned to a variable and its Env cannot be checked"}
	}
	var problems []string
	found := false
	for _, env := range start.envs {
		if types.ExprString(envRoot(env)) == start.cmdVar+".Env" {
			continue
		}
		sources := helperSources(env, r.assigned, map[string]bool{})
		if len(sources) == 0 {
			problems = append(problems, at+"Env is "+types.ExprString(env)+", which does not come from testfs."+powerShellHelper)
			continue
		}
		found = true
		for _, call := range sources {
			if h := calls[call]; h != nil && h.testFn != start.testFn {
				problems = append(problems, at+"Env comes from a call of testfs."+powerShellHelper+" made with the t of another test or subtest")
			}
		}
	}
	if !found && len(problems) == 0 {
		problems = append(problems, at+"the command has no Env from testfs."+powerShellHelper+": it takes the environment of the test process")
	}
	return problems
}

// powerShellSources returns the text of every Go test file of the repository
// outside testdata that can hold a start or a call of the helper.
func powerShellSources(t *testing.T) map[string]string {
	t.Helper()
	files, err := repositoryFiles()
	require.NoError(t, err)
	sources := map[string]string{}
	for _, file := range files {
		if !strings.HasSuffix(file, "_test.go") || inTestdata(file) {
			continue
		}
		raw, err := os.ReadFile(file)
		require.NoError(t, err)
		if !bytes.Contains(raw, []byte("os/exec")) && !bytes.Contains(raw, []byte(powerShellHelper)) {
			continue
		}
		sources[file] = string(raw)
	}
	return sources
}

// TestEveryPowerShellStartHasItsOwnCacheDirectory asserts that every test
// that starts pwsh or powershell gives it a cache directory of its own.
// PowerShell 7 on macOS and Linux writes a startup profile cache under
// $XDG_CACHE_HOME/powershell, and processes that start together rewrite one
// shared file; a damaged file then breaks every later PowerShell start on the
// machine.
//
// The scan reads every _test.go file of the repository. A start is a call of
// exec.Command or exec.CommandContext whose program is the literal "pwsh",
// "powershell" or "powershell.exe" (with or without a directory), or comes
// from requireShell or LookPath of one of those names, from the install tests'
// functions that return their PowerShell hosts, from a parameter of their
// powerShell type, or from a variable assigned one of those in the same
// declaration.
//
// Each start is in one row of powerShellTable: a start function that takes its
// Env from a builder; a test that starts PowerShell itself and sets cmd.Env
// from a call of testfs.PowerShellEnv made with its own t; or a file or
// function the table leaves out, with the reason. A builder calls the helper
// with its own t and stores the result, and is the only function of its
// directory that writes a composite literal of its type.
//
// A program the scan cannot trace to those sources, such as a parameter or a
// field, counts as a start when the function, its receiver type, the file or
// the directory has pwsh, powershell, paste or stdin in its name.
//
// The scan cannot see these starts:
//   - a command built as an exec.Cmd composite literal, such as
//     &exec.Cmd{Path: shell};
//   - a call made through a dot import of os/exec, where the name Command has
//     no package in front of it;
//   - a start through a new indirection, in a function that names none of the
//     four words above, with a program that is a parameter or a field. Such a
//     function belongs in the table when it is added.
func TestEveryPowerShellStartHasItsOwnCacheDirectory(t *testing.T) {
	t.Parallel()
	sources := powerShellSources(t)
	for _, row := range powerShellTable.direct {
		require.Contains(t, sources, row.file)
	}
	assert.Empty(t, powerShellCacheProblems(sources, powerShellTable))
}

// powerShellFixture is a Go test file with the imports the samples use.
func powerShellFixture(body string) string {
	return powerShellUnmask("package p\n\nimport (\n\t\"os/EXEC\"\n\t\"testing\"\n\n\t\"example.com/testfs\"\n)\n\n" + body)
}

// powerShellUnmask turns the placeholder the samples spell the os/exec
// package with into its name. The samples are text in this file, and a scan
// of the test files for calls of exec.Command would otherwise read them as
// calls of this file.
func powerShellUnmask(source string) string {
	return strings.ReplaceAll(strings.ReplaceAll(source, "EXEC.", "exec."), "os/EXEC", "os/exec")
}

// TestPowerShellCacheGuardFindsEachBreach asserts the scan on fixed source:
// each sample that breaks a rule is reported with the text in want, and each
// sample that follows the rules, or starts something other than PowerShell,
// passes.
func TestPowerShellCacheGuardFindsEachBreach(t *testing.T) {
	t.Parallel()
	const file = "p/a_test.go"
	direct := func(names ...string) powerShellRows {
		var rows powerShellRows
		for _, n := range names {
			rows.direct = append(rows.direct, powerShellRow{file, n})
		}
		return rows
	}
	session := powerShellRows{
		builders: []powerShellBuilder{{file: file, function: "newSession", literal: "session", literalOK: map[string]string{"plainSession": "no PowerShell"}}},
		starts:   []powerShellStartFunction{{file: file, function: "session.run", builder: "newSession", env: "s.env"}},
	}
	const goodSession = "type session struct{ env []string }\n" +
		"func newSession(t *testing.T) *session {\n\treturn &session{env: append(testfs.PowerShellEnv(t, nil), \"A=b\")}\n}\n" +
		"func plainSession() *session { return &session{} }\n" +
		"func (s *session) run(t *testing.T, shell string) {\n\tcmd := EXEC.Command(shell, \"-c\")\n\tcmd.Env = s.env\n}\n"
	cases := []struct {
		name string
		file string
		body string
		rows powerShellRows
		want []string
	}{
		{name: "literal pwsh in no row", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\", \"-File\", \"x\")\n\tcmd.Env = nil\n}\n", want: []string{"is in no row"}},
		{name: "literal powershell.exe in no row", body: "func TestA(t *testing.T) {\n\tEXEC.CommandContext(t.Context(), \"powershell.exe\").Run()\n}\n", want: []string{"is in no row"}},
		{name: "a path to pwsh in no row", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"/usr/local/bin/pwsh\")\n\t_ = cmd\n}\n", want: []string{"is in no row"}},
		{name: "program from requireShell in no row", body: "func TestA(t *testing.T) {\n\tshell := requireShell(t, \"pwsh\", \"powershell\")\n\tcmd := EXEC.Command(shell)\n\t_ = cmd\n}\n", want: []string{"is in no row"}},
		{name: "program from LookPath in no row", body: "func TestA(t *testing.T) {\n\tp, err := EXEC.LookPath(\"pwsh\")\n\t_ = err\n\tcmd := EXEC.Command(p)\n\t_ = cmd\n}\n", want: []string{"is in no row"}},
		{name: "program from a derived variable in no row", body: "func TestA(t *testing.T) {\n\tshell := requireShell(t, \"pwsh\")\n\tother := shell\n\tcmd := EXEC.Command(other)\n\t_ = cmd\n}\n", want: []string{"is in no row"}},
		{name: "program from a range over the install hosts", body: "func TestA(t *testing.T) {\n\tfor _, sh := range powerShells(t) {\n\t\tcmd := EXEC.Command(sh.path)\n\t\t_ = cmd\n\t}\n}\n", want: []string{"is in no row"}},
		{name: "a parameter in a function that names paste", body: "func runPaste(t *testing.T, program string) {\n\tcmd := EXEC.Command(program)\n\t_ = cmd\n}\n", want: []string{"cannot trace"}},
		{name: "a field in a file that names stdin", file: "p/stdinpipe_test.go", body: "func runIt(sh shell) {\n\tcmd := EXEC.Command(sh.program)\n\t_ = cmd\n}\n", want: []string{"cannot trace"}},
		{name: "a field in a type that names powershell", body: "func (h powerShellHost) start() {\n\tcmd := EXEC.Command(h.program)\n\t_ = cmd\n}\n", want: []string{"cannot trace"}},
		{name: "direct row without the helper", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\tcmd.Env = testfs.EnvWithoutGit()\n}\n", rows: direct("TestA"), want: []string{"does not come from testfs.PowerShellEnv"}},
		{name: "direct row with an appended Env without the helper", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\tcmd.Env = append(testfs.EnvWithoutGit(), \"A=b\")\n}\n", rows: direct("TestA"), want: []string{"does not come from testfs.PowerShellEnv"}},
		{name: "direct row with no Env", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\t_ = cmd\n}\n", rows: direct("TestA"), want: []string{"takes the environment of the test process"}},
		{name: "direct row with a discarded result", body: "func TestA(t *testing.T) {\n\ttestfs.PowerShellEnv(t, nil)\n\tcmd := EXEC.Command(\"pwsh\")\n\tcmd.Env = testfs.EnvWithoutGit()\n}\n", rows: direct("TestA"), want: []string{"is not used", "does not come from"}},
		{name: "direct row with a blank result", body: "func TestA(t *testing.T) {\n\t_ = testfs.PowerShellEnv(t, nil)\n\tcmd := EXEC.Command(\"pwsh\")\n\tcmd.Env = testfs.EnvWithoutGit()\n}\n", rows: direct("TestA"), want: []string{"is not used"}},
		{name: "direct row with a command not in a variable", body: "func TestA(t *testing.T) {\n\tEXEC.Command(\"pwsh\").Run()\n}\n", rows: direct("TestA"), want: []string{"not assigned to a variable"}},
		{name: "direct row that shares the env of its parent test", body: "func TestA(t *testing.T) {\n\tenv := testfs.PowerShellEnv(t, nil)\n\tt.Run(\"x\", func(t *testing.T) {\n\t\tcmd := EXEC.Command(\"pwsh\")\n\t\tcmd.Env = env\n\t})\n}\n", rows: direct("TestA"), want: []string{"another test or subtest"}},
		{name: "a helper call with the t of the parent", body: "func TestA(tt *testing.T) {\n\ttt.Run(\"x\", func(t *testing.T) {\n\t\tcmd := EXEC.Command(\"pwsh\")\n\t\tcmd.Env = testfs.PowerShellEnv(tt, nil)\n\t})\n}\n", rows: direct("TestA"), want: []string{"takes the t of the innermost function"}},
		{name: "a helper call with no t", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\tcmd.Env = testfs.PowerShellEnv(nil, nil)\n}\n", rows: direct("TestA"), want: []string{"takes the t of the innermost function"}},
		{name: "direct row that names a missing test", body: "func TestA(t *testing.T) {}\n", rows: direct("TestB"), want: []string{"no function of that name"}},
		{name: "direct row that starts nothing", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"go\")\n\t_ = cmd\n}\n", rows: direct("TestA"), want: []string{"starts nothing"}},
		{name: "builder without the helper", body: strings.Replace(goodSession, "append(testfs.PowerShellEnv(t, nil), \"A=b\")", "[]string{\"A=b\"}", 1), rows: session, want: []string{"newSession does not call testfs.PowerShellEnv"}},
		{name: "builder that discards the result", body: strings.Replace(goodSession, "return &session{env: append(testfs.PowerShellEnv(t, nil), \"A=b\")}", "testfs.PowerShellEnv(t, nil)\n\treturn &session{env: []string{\"A=b\"}}", 1), rows: session, want: []string{"is not used"}},
		{name: "builder that builds a literal elsewhere", body: goodSession + "func other() *session { return &session{} }\n", rows: session, want: []string{"other builds a session itself"}},
		{name: "start function with the environment of the process", body: strings.Replace(goodSession, "cmd.Env = s.env", "cmd.Env = testfs.EnvWithoutGit()", 1), rows: session, want: []string{"Env is built from testfs.EnvWithoutGit(), want s.env from newSession"}},
		{name: "start function with no Env", body: strings.Replace(goodSession, "\tcmd.Env = s.env\n", "", 1), rows: session, want: []string{"the command has no Env from s.env"}},
		{name: "start function with a builder that is not a row", body: goodSession, rows: powerShellRows{starts: session.starts}, want: []string{"its builder newSession is not a row of builders"}},
		{name: "an allowed row with no reason", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\t_ = cmd\n}\n", rows: powerShellRows{allowed: []powerShellAllowed{{file, "", " "}}}, want: []string{"has no reason"}},
		{name: "an allowed row that matches no start", body: "func TestA(t *testing.T) {}\n", rows: powerShellRows{allowed: []powerShellAllowed{{file, "", "reason"}}}, want: []string{"matches no start"}},

		{name: "direct row with the helper", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\tcmd.Env = testfs.PowerShellEnv(t, testfs.EnvWithoutGit())\n}\n", rows: direct("TestA")},
		{name: "direct row with a variable and an append", body: "func TestA(t *testing.T) {\n\tshell := requireShell(t, \"pwsh\", \"powershell\")\n\tenv := append(testfs.PowerShellEnv(t, testfs.EnvWithoutGit()), \"HOME=x\")\n\tcmd := EXEC.CommandContext(t.Context(), shell)\n\tcmd.Env = env\n\tcmd.Env = append(cmd.Env, \"B=c\")\n}\n", rows: direct("TestA")},
		{name: "direct row with a subtest that has its own env", body: "func TestA(t *testing.T) {\n\tt.Run(\"x\", func(t *testing.T) {\n\t\tcmd := EXEC.Command(\"pwsh\")\n\t\tcmd.Env = testfs.PowerShellEnv(t, nil)\n\t})\n}\n", rows: direct("TestA")},
		{name: "builder and start function", body: goodSession, rows: session},
		{name: "starts of other programs", body: "func TestA(t *testing.T) {\n\tshell := requireShell(t, \"bash\")\n\ta := EXEC.Command(shell)\n\tb := EXEC.Command(\"go\", \"build\")\n\tc := EXEC.Command(\"/bin/powershellish\")\n\td := EXEC.Command(os.Args[0])\n\t_, _, _, _ = a, b, c, d\n}\n"},
		{name: "a parameter in a function that names none of the words", body: "func runThing(program string) {\n\tcmd := EXEC.Command(program)\n\t_ = cmd\n}\n"},
		{name: "no os/EXEC import", body: "func TestA(t *testing.T) {\n\tcmd := other.Command(\"pwsh\")\n\t_ = cmd\n}\n"},
		{name: "a file that is allowed", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\t_ = cmd\n}\n", rows: powerShellRows{allowed: []powerShellAllowed{{file, "", "reason"}}}},
		{name: "a function that is allowed", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\t_ = cmd\n}\n", rows: powerShellRows{allowed: []powerShellAllowed{{file, "TestA", "reason"}}}},
		{name: "a function that is allowed does not cover another", body: "func TestA(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\t_ = cmd\n}\nfunc TestB(t *testing.T) {\n\tcmd := EXEC.Command(\"pwsh\")\n\t_ = cmd\n}\n", rows: powerShellRows{allowed: []powerShellAllowed{{file, "TestA", "reason"}}}, want: []string{"TestB: a PowerShell start is in no row"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			name := file
			rows := c.rows
			if c.file != "" {
				name = c.file
			}
			problems := powerShellCacheProblems(map[string]string{name: powerShellFixture(c.body)}, rows)
			if len(c.want) == 0 {
				assert.Empty(t, problems)
				return
			}
			require.NotEmpty(t, problems)
			for _, want := range c.want {
				assert.True(t, slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, want) }), "no problem has %q: %v", want, problems)
			}
		})
	}

	t.Run("a start through os/exec imported by another name", func(t *testing.T) {
		t.Parallel()
		src := "package p\n\nimport run \"os/EXEC\"\n\nfunc TestA(t *testing.T) {\n\tcmd := run.Command(\"pwsh\")\n\t_ = cmd\n}\n"
		problems := powerShellCacheProblems(map[string]string{file: powerShellUnmask(src)}, powerShellRows{})
		require.NotEmpty(t, problems)
		assert.Contains(t, problems[0], "is in no row")
	})
	t.Run("a package-level closure", func(t *testing.T) {
		t.Parallel()
		src := "package p\n\nimport \"os/EXEC\"\n\nvar start = func() { EXEC.Command(\"pwsh\").Run() }\n"
		problems := powerShellCacheProblems(map[string]string{file: powerShellUnmask(src)}, powerShellRows{})
		require.NotEmpty(t, problems)
		assert.Contains(t, problems[0], "is in no row")
	})
}
