package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/rancher/rancher-cli/internal/secret"
)

// lineInput is an Input built from values, with secret values for a Secret
// flag.
type lineInput struct {
	s       map[string]string
	sl      map[string][]string
	secrets map[string][]string
	set     map[string]bool
	args    []string
}

func (i lineInput) String(k string) string    { return i.s[k] }
func (i lineInput) Bool(string) bool          { return false }
func (i lineInput) Strings(k string) []string { return i.sl[k] }
func (i lineInput) IsSet(k string) bool       { return i.set[k] }
func (i lineInput) Secrets(k string) []secret.Value {
	var out []secret.Value
	for _, v := range i.secrets[k] {
		out = append(out, secret.New(v))
	}
	return out
}
func (i lineInput) Args() []string { return i.args }

// lineRead is a read command that counts its runs and returns err.
type lineRead struct {
	d    Descriptor
	err  error
	runs *int
}

func (c lineRead) Describe() Descriptor { return c.d }
func (c lineRead) Execute(context.Context, Input, Prompter) (Result, error) {
	*c.runs++
	return Result{Kind: "OK", Text: "ok\n"}, c.err
}

// lineResolver is a read command whose capability resolver returns err.
type lineResolver struct {
	lineRead
	resolveErr error
}

func (c lineResolver) ResolveCapability(context.Context, Input) (CapabilityRequirement, error) {
	return CapabilityRequirement{}, c.resolveErr
}

// lineMutating is a mutating command that counts its plans. Its Plan returns
// planErr when set, and otherwise a valid preview whose executor returns
// execErr.
type lineMutating struct {
	d       Descriptor
	plans   *int
	planErr error
	execErr error
}

func (c lineMutating) Describe() Descriptor { return c.d }
func (c lineMutating) Plan(context.Context, Input) (safety.Effect, ExecuteFunc, error) {
	*c.plans++
	if c.planErr != nil {
		return safety.Effect{}, nil, c.planErr
	}
	eff := safety.Effect{Action: safety.ActionCreate, DisplayKind: "Thing", DisplayName: "x", PreviewSource: safety.PreviewServerDryRun}
	return eff, func(context.Context) (Result, error) { return Result{}, c.execErr }, nil
}

// TestEveryCheckOfTheCommandLineCarriesThePipelineMarker asserts that every
// refusal the pipeline raises from the command line before the command's code
// runs has the pipeline marker and that the command does not run. It also
// asserts that a refusal raised by the command (its code, its Plan or its
// executor), by its capability resolver or by the project stage does not have
// the marker, and that the error functions shared with code outside the
// pipeline return unmarked errors.
func TestEveryCheckOfTheCommandLineCarriesThePipelineMarker(t *testing.T) {
	t.Parallel()
	readDesc := Descriptor{Name: "list things", CommandType: ReadOnly}
	localDesc := Descriptor{Name: "show things", CommandType: Local}
	mutatingDescriptor := Descriptor{Name: "change things", CommandType: Mutating}
	withFlags := func(flags ...ArgSpec) Descriptor {
		d := readDesc
		d.Flags = flags
		return d
	}
	withArgs := func(args ...ArgSpec) Descriptor {
		d := readDesc
		d.Args = args
		return d
	}
	projectFlag := ArgSpec{Name: FlagProject, Type: "string"}
	none := lineInput{}

	for _, tc := range []struct {
		name     string
		d        Descriptor
		mutating bool
		in       lineInput
		streams  IO
		code     string
	}{
		{name: "a blank -o", d: readDesc, in: lineInput{s: map[string]string{"output": " "}, set: map[string]bool{"output": true}}, code: clierr.CodeValidation},
		{name: "a blank --color", d: readDesc, in: lineInput{s: map[string]string{"color": ""}, set: map[string]bool{"color": true}}, code: clierr.CodeValidation},
		{name: "an unknown format", d: readDesc, in: none, streams: IO{Format: "x"}, code: clierr.CodeValidation},
		{name: "an empty template", d: readDesc, in: none, streams: IO{Format: "template="}, code: clierr.CodeValidation},
		{name: "a template that does not parse", d: readDesc, in: none, streams: IO{Format: "template={{"}, code: clierr.CodeValidation},
		{name: "an unknown color", d: readDesc, in: none, streams: IO{Color: "x"}, code: clierr.CodeValidation},
		{name: "a format the output policy refuses", d: func() Descriptor {
			d := readDesc
			d.OutputPolicy = OutputPolicy{AllowedFormats: []string{"json"}}
			return d
		}(), in: none, streams: IO{Format: "name"}, code: clierr.CodeValidation},
		{name: "--read-only on a mutating command", d: mutatingDescriptor, mutating: true, in: none,
			streams: IO{ReadOnly: true, ReadOnlySources: []string{"--read-only"}}, code: clierr.CodeValidation},
		{name: "a typed --read-only on a local command", d: localDesc, in: lineInput{set: map[string]bool{FlagReadOnly: true}}, code: clierr.CodeValidation},
		{name: "--dry-run on a read command", d: readDesc, in: none, streams: IO{DryRun: true}, code: clierr.CodeDryRunNotApplicable},
		{name: "--project on a command that does not take it", d: readDesc,
			in: lineInput{s: map[string]string{FlagProject: "p"}, set: map[string]bool{FlagProject: true}}, code: clierr.CodeValidation},
		{name: "--project typed empty", d: withFlags(projectFlag),
			in: lineInput{s: map[string]string{FlagProject: ""}, set: map[string]bool{FlagProject: true}}, code: clierr.CodeValidation},
		{name: "an extra argument", d: readDesc, in: lineInput{args: []string{"x"}}, code: clierr.CodeValidation},
		{name: "a missing argument", d: withArgs(ArgSpec{Name: "kind", Type: "string", Required: true}), in: none, code: clierr.CodeValidation},
		{name: "an argument outside its values", d: withArgs(ArgSpec{Name: "kind", Type: "string", Required: true, Enum: []string{"a", "b"}}),
			in: lineInput{args: []string{"z"}}, code: clierr.CodeValidation},
		{name: "a repeated argument", d: withArgs(ArgSpec{Name: "name", Type: "stringSlice"}), in: lineInput{args: []string{"a", "a"}}, code: clierr.CodeValidation},
		{name: "a required flag typed empty", d: withFlags(ArgSpec{Name: "name", Type: "string", Required: true}),
			in: lineInput{s: map[string]string{"name": ""}, set: map[string]bool{"name": true}}, code: clierr.CodeValidation},
		{name: "an optional flag typed empty", d: withFlags(ArgSpec{Name: "name", Type: "string"}),
			in: lineInput{s: map[string]string{"name": ""}, set: map[string]bool{"name": true}}, code: clierr.CodeValidation},
		{name: "a missing string flag", d: withFlags(ArgSpec{Name: "name", Type: "string", Required: true}), in: none, code: clierr.CodeValidation},
		{name: "a missing list flag", d: withFlags(ArgSpec{Name: "name", Type: "stringSlice", Required: true}), in: none, code: clierr.CodeValidation},
		{name: "a missing secret list flag", d: withFlags(ArgSpec{Name: "name", Type: "stringSlice", Secret: true, Required: true}), in: none, code: clierr.CodeValidation},
		{name: "a string flag outside its values", d: withFlags(ArgSpec{Name: "kind", Type: "string", Enum: []string{"a", "b"}}),
			in: lineInput{s: map[string]string{"kind": "z"}, set: map[string]bool{"kind": true}}, code: clierr.CodeValidation},
		{name: "a list flag outside its values", d: withFlags(ArgSpec{Name: "kind", Type: "stringSlice", Enum: []string{"a", "b"}}),
			in: lineInput{sl: map[string][]string{"kind": {"a", "z"}}, set: map[string]bool{"kind": true}}, code: clierr.CodeValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := 0
			var cmd Command = lineRead{d: tc.d, runs: &runs}
			if tc.mutating {
				cmd = lineMutating{d: tc.d, plans: &runs}
			}
			tc.streams.Out, tc.streams.Err = &bytes.Buffer{}, &bytes.Buffer{}
			_, ce := Run(t.Context(), cmd, tc.in, tc.streams, safety.Binding{})
			require.NotNil(t, ce, "the command line is refused")
			assert.Equal(t, tc.code, ce.Code, ce.Message)
			assert.True(t, IsPipelineCheck(ce), "the refusal carries the pipeline marker: %s", ce.Message)
			assert.Zero(t, runs, "the command did not run")
		})
	}

	t.Run("an error the command returns", func(t *testing.T) {
		t.Parallel()
		runs := 0
		cmd := lineRead{d: readDesc, err: clierr.New(clierr.CodeValidation, "the command refuses this"), runs: &runs}
		_, ce := Run(t.Context(), cmd, none, IO{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}, safety.Binding{})
		require.NotNil(t, ce)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.Equal(t, 1, runs, "the command ran")
		assert.False(t, IsPipelineCheck(ce), "the refusal is the command's: %s", ce.Message)
	})

	for _, tc := range []struct {
		name string
		cmd  func(plans *int) lineMutating
	}{
		{"an error the Plan of a mutating command returns", func(plans *int) lineMutating {
			return lineMutating{d: mutatingDescriptor, plans: plans, planErr: clierr.New(clierr.CodeValidation, "the Plan refuses this")}
		}},
		{"an error the executor of a mutating command returns", func(plans *int) lineMutating {
			return lineMutating{d: mutatingDescriptor, plans: plans, execErr: clierr.New(clierr.CodeValidation, "the executor refuses this")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plans := 0
			streams := IO{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Apply: true, Yes: true}
			_, ce := Run(t.Context(), tc.cmd(&plans), none, streams, safety.Binding{})
			require.NotNil(t, ce)
			assert.Equal(t, clierr.CodeValidation, ce.Code, ce.Message)
			assert.Equal(t, 1, plans, "the command planned")
			assert.False(t, IsPipelineCheck(ce), "the refusal is the command's: %s", ce.Message)
		})
	}

	t.Run("the error functions shared with code outside the pipeline", func(t *testing.T) {
		t.Parallel()
		repeated := Descriptor{Name: "list things", Args: []ArgSpec{{Name: "name", Type: "stringSlice"}}}
		for name, ce := range map[string]*clierr.Error{
			"EmptyValueError":        EmptyValueError("x"),
			"EmptyBoolError":         EmptyBoolError([]string{"--x"}),
			"RepeatedArgError":       RepeatedArgError(repeated, []string{"a", "a"}),
			"DroppedWordsError":      DroppedWordsError([]string{"a"}),
			"DroppedWordsCountError": DroppedWordsCountError(2),
			"BoolValueError":         BoolValueError(Descriptor{Name: "x"}, []string{"x"}, []BoolValue{{Index: 0, Flag: "--x"}}, ""),
		} {
			require.NotNil(t, ce, name)
			assert.False(t, IsPipelineCheck(ce), "%s returns an unmarked error", name)
		}
	})

	t.Run("an error of the capability resolver", func(t *testing.T) {
		t.Parallel()
		runs := 0
		cmd := lineResolver{d: readDesc, runs: &runs, resolveErr: clierr.New(clierr.CodeValidation, "the resolver refuses this")}
		_, ce := Run(t.Context(), cmd, none, IO{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}, safety.Binding{})
		require.NotNil(t, ce)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.Zero(t, runs)
		assert.False(t, IsPipelineCheck(ce), "the refusal is the command's: %s", ce.Message)
	})

	t.Run("the project stage with no project resolver", func(t *testing.T) {
		t.Parallel()
		runs := 0
		cmd := lineRead{d: withFlags(projectFlag), runs: &runs}
		in := lineInput{s: map[string]string{FlagProject: "p"}, set: map[string]bool{FlagProject: true}}
		_, ce := Run(t.Context(), cmd, in, IO{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}, safety.Binding{})
		require.NotNil(t, ce)
		assert.Equal(t, clierr.CodeGeneric, ce.Code)
		assert.Zero(t, runs)
		assert.False(t, IsPipelineCheck(ce), "the refusal is the pipeline's internal error: %s", ce.Message)
	})

	t.Run("no error", func(t *testing.T) {
		t.Parallel()
		assert.False(t, IsPipelineCheck(nil))
	})

	t.Run("a wrapped refusal", func(t *testing.T) {
		t.Parallel()
		runs := 0
		cmd := lineRead{d: readDesc, runs: &runs}
		_, ce := Run(t.Context(), cmd, lineInput{args: []string{"x"}}, IO{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}, safety.Binding{})
		require.NotNil(t, ce)
		assert.True(t, IsPipelineCheck(fmt.Errorf("wrapped: %w", ce)), "the marker survives a wrap")
	})
}

// TestMarkPipelineCheckMarksACopyAndKeepsAMarkedError asserts that marking an
// error returns a copy that keeps the original's fields and causes and leaves
// the original unmarked, and that marking an error that already has the
// marker returns that same error.
func TestMarkPipelineCheckMarksACopyAndKeepsAMarkedError(t *testing.T) {
	t.Parallel()
	cause := errors.New("an earlier cause")
	ce := clierr.New(clierr.CodeValidation, "a refusal").WithHint("a hint").WithCause(cause)

	marked := markPipelineCheck(ce)
	assert.NotSame(t, ce, marked, "the mark is set on a copy")
	assert.False(t, IsPipelineCheck(ce), "the original stays unmarked")
	assert.True(t, IsPipelineCheck(marked))
	require.ErrorIs(t, marked, cause, "the earlier cause stays")
	assert.Equal(t, ce.Code, marked.Code)
	assert.Equal(t, ce.Message, marked.Message)
	assert.Equal(t, ce.Hint, marked.Hint)

	assert.Same(t, marked, markPipelineCheck(marked), "an error that has the marker comes back as it is")
}

// TestEveryRefusalOfRunBeforeDispatchIsMarkedOrListed asserts, by reading
// pipeline.go, three things about the returns of Run before its dispatch (the
// type switch that runs the command). Every return passes the refusal of a
// check of the command line through markPipelineCheck, or is a row of
// pipelineCheckUnmarked. Exactly one return marks, the one that takes the
// error of the checkLine call. And checkLine renders nothing itself. A refusal
// added to Run outside checkLine fails here at once, marked or not.
func TestEveryRefusalOfRunBeforeDispatchIsMarkedOrListed(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.Join(".", "pipeline.go"), nil, 0)
	require.NoError(t, err)

	var run, checkLine *ast.FuncDecl
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
			switch fn.Name.Name {
			case "Run":
				run = fn
			case "checkLine":
				checkLine = fn
			}
		}
	}
	require.NotNil(t, run, "pipeline.go declares Run")
	require.NotNil(t, checkLine, "pipeline.go declares checkLine")

	calleeName := func(e ast.Expr) string {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return ""
		}
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			return fn.Name
		case *ast.SelectorExpr:
			return fn.Sel.Name
		}
		return ""
	}
	firstCall := func(n ast.Node) string {
		name := ""
		if n == nil {
			return name
		}
		ast.Inspect(n, func(x ast.Node) bool {
			if name != "" {
				return false
			}
			if call, ok := x.(*ast.CallExpr); ok {
				name = calleeName(call)
				if name == "" {
					name = "call"
				}
			}
			return name == ""
		})
		return name
	}

	var dispatch int
	for i, stmt := range run.Body.List {
		if _, ok := stmt.(*ast.TypeSwitchStmt); ok {
			dispatch = i
			break
		}
	}
	require.NotZero(t, dispatch, "Run dispatches through a type switch")

	// label gives the name of the call whose result the return tests: the call in
	// the init statement of the innermost if around it, or else the call of the
	// statement before that if.
	label := func(path []ast.Node) string {
		for i, node := range slices.Backward(path) {
			ifs, ok := node.(*ast.IfStmt)
			if !ok {
				continue
			}
			if ifs.Init != nil {
				return firstCall(ifs.Init)
			}
			if i > 0 {
				var list []ast.Stmt
				switch parent := path[i-1].(type) {
				case *ast.BlockStmt:
					list = parent.List
				}
				for j, s := range list {
					if s == ifs && j > 0 {
						return firstCall(list[j-1])
					}
				}
			}
			return firstCall(ifs.Cond)
		}
		return ""
	}

	// returnsTheCheckLineRefusal is true when the innermost if around a return
	// assigns the result of a checkLine call in its init statement and mark takes
	// that variable as its argument.
	returnsTheCheckLineRefusal := func(path []ast.Node, mark *ast.CallExpr) bool {
		for _, node := range slices.Backward(path) {
			ifs, ok := node.(*ast.IfStmt)
			if !ok {
				continue
			}
			assign, ok := ifs.Init.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || calleeName(assign.Rhs[0]) != "checkLine" {
				return false
			}
			assigned, ok := assign.Lhs[0].(*ast.Ident)
			if !ok || len(mark.Args) != 1 {
				return false
			}
			arg, ok := mark.Args[0].(*ast.Ident)
			return ok && arg.Name == assigned.Name
		}
		return false
	}

	seen := map[string]int{}
	marked := 0
	unmarked := map[string]bool{}
	var problems []string
	for _, stmt := range run.Body.List[:dispatch] {
		var path []ast.Node
		ast.Inspect(stmt, func(n ast.Node) bool {
			if n == nil {
				path = path[:len(path)-1]
				return true
			}
			path = append(path, n)
			ret, ok := n.(*ast.ReturnStmt)
			if !ok {
				return true
			}
			pos := fset.Position(ret.Pos()).Line
			if len(ret.Results) != 2 {
				problems = append(problems, fmt.Sprintf("line %d: a return in a form the scan cannot read", pos))
				return true
			}
			render, ok := ret.Results[1].(*ast.CallExpr)
			if !ok || calleeName(render) != "renderErr" || len(render.Args) != 2 {
				problems = append(problems, fmt.Sprintf("line %d: a return that is not a renderErr call", pos))
				return true
			}
			if calleeName(render.Args[1]) == "markPipelineCheck" {
				marked++
				if !returnsTheCheckLineRefusal(path, render.Args[1].(*ast.CallExpr)) {
					problems = append(problems, fmt.Sprintf("line %d: a marked return that is not the return of the checkLine call", pos))
				}
				return true
			}
			name := label(path)
			seen[name]++
			key := fmt.Sprintf("%s#%d", name, seen[name])
			unmarked[key] = true
			if _, ok := pipelineCheckUnmarked[key]; !ok {
				problems = append(problems, fmt.Sprintf("line %d: a refusal of %q that is neither marked nor a row of pipelineCheckUnmarked", pos, key))
			}
			return true
		})
	}
	for key, reason := range pipelineCheckUnmarked {
		assert.NotEmpty(t, reason, key)
		assert.True(t, unmarked[key], "the row %q of pipelineCheckUnmarked matches no return of Run", key)
	}
	assert.Empty(t, problems)
	assert.Equal(t, 1, marked, "one return of Run marks its refusal")

	ast.Inspect(checkLine.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			assert.NotEqual(t, "renderErr", calleeName(call), "checkLine returns its refusals and Run renders them marked")
		}
		return true
	})
}

// pipelineCheckUnmarked lists the returns of Run before its dispatch that
// are not a check of the command line, by the call whose result each return
// tests and its place among the returns that test that call.
var pipelineCheckUnmarked = map[string]string{
	"ValidCapabilityShape#1": "an internal error about the static capability requirement of the descriptor",
	"checkEdition#1":         "the server's edition, read after the checks of the command line",
	"ResolveCapability#1":    "the command's own resolver raised it",
	"ValidCapabilityShape#2": "an internal error about the requirement the command's resolver returned",
	"checkCapability#1":      "the server's response about the capability",
	"withProject#1":          "an internal error about the project resolver, after the checks of the command line",
}
