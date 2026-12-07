package access

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testtransport"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// timeLimitText is the one shape of every time limit error of an access
// command: the limit and the stage it ran out in, how many reviews were
// answered of how many (or that the reviews had not started), and
// --timeout, with the advice to ask in fewer namespaces when the command
// has one.
var timeLimitText = regexp.MustCompile(`^the time limit of \S+ ran out during .+; ` +
	`(evaluated \d+ of \d+( clusters| namespaces of the project)?` +
	`|the reviews had not started|no review of the question had started|no review of a cluster( or namespace)? had started` +
	`|every review was answered` +
	`|the namespace reviews of the (cluster|project) had not started)` +
	`; raise --timeout(, or ask in fewer namespaces with -n( or --project)?)?$`)

// blockFromCall is a fakeClient.Before hook that lets the first n-1 calls
// through and holds every later one until the context ends; a context that
// never ends is reported as an error.
func blockFromCall(n int32) func(ctx context.Context) error {
	var calls atomic.Int32
	return func(ctx context.Context) error {
		if calls.Add(1) < n {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
			return errors.New("no time limit bounded the request")
		}
	}
}

// timeLimitCase ends one access command's time limit at one stage.
type timeLimitCase struct {
	command  string
	stage    string
	progress string
	run      func(t *testing.T) error
}

func timeLimitCases() []timeLimitCase {
	hang := func(t *testing.T) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { testtransport.HangAndAbort(r) }))
		t.Cleanup(srv.Close)
		return srv
	}
	canRun := func(project bool, before func() func(context.Context) error, strs map[string]string, args ...string) func(t *testing.T) error {
		return func(t *testing.T) error {
			t.Helper()
			f := canFactory("user-vwq4j")
			f.caller.Before = before()
			strs[flagTimeout] = "200ms"
			ctx := t.Context()
			if project {
				ctx = projectContext(t, f.caller, "p-cvrp4", "Team")
			}
			_, err := NewCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(ctx, canInput(strs, args...), nil)
			return err
		}
	}
	first := func() func(context.Context) error { return blockAfterFirstCall() }
	from := func(n int32) func() func(context.Context) error {
		return func() func(context.Context) error { return blockFromCall(n) }
	}
	return []timeLimitCase{
		{"access can", "namespace discovery", "the reviews had not started",
			canRun(true, first, map[string]string{"project": "p-cvrp4"}, "get", "pods")},
		{"access can", "your identity review", questionNotStarted, func(t *testing.T) error {
			t.Helper()
			f := canFactory("user-vwq4j")
			f.caller.Before = blockFromCall(1)
			_, err := NewCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"non-resource-url": "/healthz", flagTimeout: "200ms"}, "get"), nil)
			return err
		}},
		{"access can", "the review", "evaluated 0 of 1",
			canRun(false, first, map[string]string{"non-resource-url": "/healthz"}, "get")},
		{"access can", "the reviews", "evaluated 0 of 2",
			canRun(true, from(3), map[string]string{"project": "p-cvrp4"}, "get", "pods")},
		{"access list", "namespace discovery", "the reviews had not started", func(t *testing.T) error {
			t.Helper()
			f := listFactory("user-vwq4j")
			f.caller.Before = blockAfterFirstCall()
			_, err := NewList(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{flagTimeout: "200ms"}), nil)
			return err
		}},
		{"access list", "the reviews", "evaluated 0 of 1", func(t *testing.T) error {
			t.Helper()
			f := listFactory("user-vwq4j")
			f.caller.Before = blockFromCall(3)
			_, err := NewList(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{flagTimeout: "200ms"}), nil)
			return err
		}},
		{"access who-can", "project resolution", "the reviews had not started", func(t *testing.T) error {
			t.Helper()
			f := whoCanFactory()
			_, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(blockingProjectContext(t), canInput(map[string]string{"project": "Team", flagTimeout: "200ms"}, "get", "pods"), nil)
			return err
		}},
		{"access who-can", "the identity reads", reviewsNotStarted, func(t *testing.T) error {
			t.Helper()
			serialFanOut(t)
			f := whoCanFactory(sarAnswer(false, ""))
			f.caller.Before = blockFromCall(6)
			_, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-cvrp4", "Team"), canInput(map[string]string{"project": "p-cvrp4", flagTimeout: "200ms"}, "get", "pods"), nil)
			return err
		}},
		{"access who-can", "the reviews", "evaluated 0 of 6", func(t *testing.T) error {
			t.Helper()
			serialFanOut(t)
			end := endLimitAt(t)
			f := whoCanFactory(sarAnswer(false, ""))
			f.clusterClients = map[string]engine.ClusterClient{"c-phmj7": &holdAfterClient{fakeClient: f.caller, answered: 1,
				onHold: func() { end(&budgetExhausted{budget: time.Minute}) }}}
			_, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-cvrp4", "Team"), canInput(map[string]string{"project": "p-cvrp4"}, "get", "pods"), nil)
			return err
		}},
		{"access explain", "namespace discovery", "the reviews had not started", func(t *testing.T) error {
			t.Helper()
			f, local := explainFixtures(scripted{resp: sar(true, explainReason)})
			f.caller.Before = blockAfterFirstCall()
			_, err := NewExplain(f, attrRootsFor(local), local).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a", flagTimeout: "200ms"}, "delete", "pods"), nil)
			return err
		}},
		{"access explain", "the review", "evaluated 0 of 1", func(t *testing.T) error {
			t.Helper()
			f, local := explainFixtures(scripted{resp: sar(true, explainReason)})
			f.caller.Before = blockFromCall(3)
			_, err := NewExplain(f, attrRootsFor(local), local).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a", flagTimeout: "200ms"}, "delete", "pods"), nil)
			return err
		}},
		{"access clusters", "cluster discovery", "the reviews had not started", func(t *testing.T) error {
			t.Helper()
			cmd, _ := callerFixture(t)
			cmd.roots = rootsOver(fakeRootClient{hang(t)}, cmd.local)
			_, err := cmd.Execute(t.Context(), fakeInput{strs: map[string]string{flagTimeout: "200ms"}}, nil)
			return err
		}},
		{"access clusters", "the cluster reviews", "evaluated 1 of 3 clusters", func(t *testing.T) error {
			t.Helper()
			cmd, f := callerFixture(t)
			for _, c := range f.clusters {
				c.Before = blockUntilDone
			}
			_, err := cmd.Execute(t.Context(), fakeInput{strs: map[string]string{flagTimeout: "200ms"}}, nil)
			return err
		}},
		{"access clusters", "your identity review", clustersNotStarted, func(t *testing.T) error {
			t.Helper()
			cmd, f := callerFixture(t)
			f.caller.Before = blockFromCall(1)
			_, err := cmd.Execute(t.Context(), fakeInput{strs: map[string]string{flagTimeout: "200ms"}}, nil)
			return err
		}},
		{"access clusters", "the User read", reviewsAllAnswered, func(t *testing.T) error {
			t.Helper()
			cmd, f := callerFixture(t)
			f.caller.Before = blockFromCall(2)
			_, err := cmd.Execute(t.Context(), fakeInput{strs: map[string]string{flagTimeout: "200ms"}}, nil)
			return err
		}},
		{"access projects", "your identity review", projectsNotStarted, func(t *testing.T) error {
			t.Helper()
			cmd, f := projectsFixture(t, projectsPages())
			f.caller.Before = blockFromCall(1)
			_, err := cmd.Execute(t.Context(), fakeInput{strs: map[string]string{flagTimeout: "200ms"}}, nil)
			return err
		}},
		{"access projects", "the User read", reviewsAllAnswered, func(t *testing.T) error {
			t.Helper()
			cmd, f := projectsFixture(t, projectsPages())
			f.caller.Before = blockFromCall(3)
			_, err := cmd.Execute(t.Context(), fakeInput{strs: map[string]string{flagTimeout: "200ms"}}, nil)
			return err
		}},
		{"access projects", "cluster discovery", "the reviews had not started", func(t *testing.T) error {
			t.Helper()
			cmd, _ := projectsFixture(t, projectsPages())
			cmd.roots = rootsOver(fakeRootClient{hang(t)}, cmd.local)
			_, err := cmd.Execute(t.Context(), fakeInput{strs: map[string]string{flagTimeout: "200ms"}}, nil)
			return err
		}},
		{"access projects", "the cluster reviews", "evaluated 1 of 3 clusters", func(t *testing.T) error {
			t.Helper()
			cmd, f := projectsFixture(t, projectsPages())
			for _, c := range f.clusters {
				c.Before = blockUntilDone
			}
			_, err := cmd.Execute(t.Context(), fakeInput{strs: map[string]string{flagTimeout: "200ms"}}, nil)
			return err
		}},
		{"access projects", "the namespace reviews of project c-1/p-a", "evaluated 1 of 2 namespaces of the project", func(t *testing.T) error {
			t.Helper()
			cmd, f := projectsFixture(t, projectsPages())
			f.clusters["c-1"].Before = blockFromCall(3)
			_, err := cmd.Execute(t.Context(), fakeInput{strs: map[string]string{flagTimeout: "200ms"}}, nil)
			return err
		}},
	}
}

// TestEveryTimeLimitErrorSaysHowManyReviewsWereAnsweredAndNamesTimeout
// asserts that, for every access command that takes --timeout and at the
// stages where its time limit can run out, the error has the one shape:
// the limit, the stage, how many reviews were answered of how many (or that
// the reviews had not started), and --timeout. Each command has at least
// one stage before its reviews and one during them.
func TestEveryTimeLimitErrorSaysHowManyReviewsWereAnsweredAndNamesTimeout(t *testing.T) {
	for _, tc := range timeLimitCases() {
		t.Run(tc.command+" "+tc.stage, func(t *testing.T) {
			err := tc.run(t)
			require.Error(t, err)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.Regexp(t, timeLimitText, ce.Message)
			require.ErrorContains(t, err, " ran out during "+tc.stage+"; "+tc.progress+"; raise --timeout")
		})
	}
}

// parsedPackage is the non-test Go files of the package, parsed.
func parsedPackage(t *testing.T) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	files := map[string]*ast.File{}
	for _, entry := range entries {
		path := entry.Name()
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, err)
		files[path] = file
	}
	return fset, files
}

// accessCommandNames returns the name of every access command the package
// declares, read from the source: the Name of every runtime.Descriptor
// literal. The Name is a string literal or a string constant of the
// package; any other Name is returned in problems, because the scan cannot
// read it.
func accessCommandNames(t *testing.T) (names, problems []string) {
	t.Helper()
	fset, files := parsedPackage(t)
	consts := map[string]string{}
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Names) != len(vs.Values) {
					continue
				}
				for k, name := range vs.Names {
					if lit, ok := vs.Values[k].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil {
							consts[name.Name] = v
						}
					}
				}
			}
		}
	}
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			typ, ok := lit.Type.(*ast.SelectorExpr)
			if !ok || typ.Sel.Name != "Descriptor" {
				return true
			}
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != "Name" {
					continue
				}
				var name string
				switch v := kv.Value.(type) {
				case *ast.BasicLit:
					name, _ = strconv.Unquote(v.Value)
				case *ast.Ident:
					name = consts[v.Name]
				}
				if name == "" {
					problems = append(problems, fset.Position(kv.Pos()).String()+": the Name of a descriptor is not a string literal or a string constant")
				} else {
					names = append(names, name)
				}
			}
			return true
		})
	}
	slices.Sort(names)
	return names, problems
}

// noTimeLimitCommands are the access commands that have no time limit, with
// the reason; there are none.
var noTimeLimitCommands = map[string]string{}

// TestTheTimeLimitCasesCoverEveryCommandThatTakesTimeout asserts the table
// above has a stage before the reviews and a stage during them for every
// access command of the package, and no row for another command. The
// commands come from the source: the Name of every descriptor, wherever it
// is written. A new access command fails here until it has both rows, or an
// entry in noTimeLimitCommands with its reason.
func TestTheTimeLimitCasesCoverEveryCommandThatTakesTimeout(t *testing.T) {
	t.Parallel()
	declared, problems := accessCommandNames(t)
	assert.Empty(t, problems)
	require.NotEmpty(t, declared)
	before, during, all := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, tc := range timeLimitCases() {
		all[tc.command] = true
		switch tc.progress {
		case reviewsNotStarted, questionNotStarted, clustersNotStarted, projectsNotStarted:
			before[tc.command] = true
		default:
			during[tc.command] = true
		}
	}
	for _, name := range declared {
		if _, none := noTimeLimitCommands[name]; none {
			continue
		}
		assert.True(t, before[name], "%s has a case that ends before its reviews", name)
		assert.True(t, during[name], "%s has a case that ends during its reviews", name)
	}
	for name := range all {
		assert.Contains(t, declared, name, "a case for a command that is not declared")
	}
}

// TestProgressTextsNeverCountNothing asserts the progress texts say that the
// reviews had not started when there is no review to count, never "0 of 0",
// and count otherwise.
func TestProgressTextsNeverCountNothing(t *testing.T) {
	t.Parallel()
	for _, p := range []string{reviewsProgress(0, 0), clusterProgress(0, 0), projectNamespacesProgress(0, 0)} {
		assert.NotContains(t, p, "0 of 0")
		assert.Contains(t, p, "had not started")
	}
	assert.Equal(t, "evaluated 1 of 2", reviewsProgress(1, 2))
	assert.Equal(t, "evaluated 1 of 3 clusters", clusterProgress(1, 3))
	assert.Equal(t, "evaluated 1 of 2 namespaces of the project", projectNamespacesProgress(1, 2))
}

// TestEveryProvenanceReadStageHasALabel asserts the time limit error names
// each of the six reads of readProvenance (the User, the UserAttribute, the
// ClusterRoleTemplateBinding, the ProjectRoleTemplateBinding, the
// GlobalRoleBinding and the GlobalRole) by its Rancher kind, and no other
// read has a label.
func TestEveryProvenanceReadStageHasALabel(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		stageUser:          "User",
		stageUserAttribute: "UserAttribute",
		stageCRTB:          "ClusterRoleTemplateBinding",
		stagePRTB:          "ProjectRoleTemplateBinding",
		stageGRB:           "GlobalRoleBinding",
		stageGlobalRole:    "GlobalRole",
	}
	assert.Len(t, stageLabel, len(want))
	for _, stage := range stageOrder {
		require.NotEmpty(t, want[stage], "the stage %s has no expected label", stage)
		assert.Equal(t, want[stage], stageLabel[stage], "the label of the stage %s", stage)
	}
}

// stageRule says which progress name the calls of one stage pass. The
// scan reads the stage from the call: a string literal, the first words of a
// concatenation, or the format of fmt.Sprintf. A rule matches a file ("" for
// every file) and a stage: the whole stage, or its first words when prefix
// is set. The first rule that matches wins.
type stageRule struct {
	file   string
	stage  string
	prefix bool
	name   string
}

const (
	identityReview = "your identity review"

	// unreadableStage is the stage of a call whose stage is not a string the
	// scan can read, such as a variable.
	unreadableStage = ""
)

// stageProgress lists the stages that pass a name other than
// reviewsNotStarted. A stage that no rule matches ends before the first
// review of the question and passes reviewsNotStarted. The chain walk keeps
// its stage in a variable; chain.go has a rule for an unreadable stage.
var stageProgress = []stageRule{
	{stage: "the review", name: "reviewsProgress"},
	{stage: "the User read", name: "reviewsAllAnswered"},
	{file: "chain.go", stage: unreadableStage, name: "reviewsAllAnswered"},
	{file: "can.go", stage: identityReview, name: "questionNotStarted"},
	{file: "list.go", stage: identityReview, name: "questionNotStarted"},
	{file: "whocan.go", stage: identityReview, name: "questionNotStarted"},
	{file: "explain.go", stage: identityReview, name: "questionNotStarted"},
	{file: "clusters.go", stage: identityReview, name: "clustersNotStarted"},
	{file: "clusters.go", stage: "the connection to cluster ", prefix: true, name: "clusterProgress"},
	{file: "clusters.go", stage: "the cluster reviews", name: "clusterProgress"},
	{file: "projects.go", stage: identityReview, name: "projectsNotStarted"},
	{file: "projects.go", stage: "the connection to cluster ", prefix: true, name: "clusterNamespacesNotStarted"},
	{file: "projects.go", stage: "namespace discovery on cluster ", prefix: true, name: "clusterNamespacesNotStarted"},
	{file: "projects.go", stage: "the namespace reviews of project ", prefix: true, name: "projectNamespacesProgress"},
}

// progressOf returns the progress name that a stage of the file must pass,
// and false when the stage cannot be read and no rule names it. exact is
// false when only the first words of the stage are known.
func progressOf(path, stage string, exact, readable bool) (string, bool) {
	for _, r := range stageProgress {
		if r.file != "" && r.file != path {
			continue
		}
		switch {
		case !readable:
			if r.stage == unreadableStage {
				return r.name, true
			}
		case r.prefix:
			if strings.HasPrefix(stage, r.stage) {
				return r.name, true
			}
		case exact && stage == r.stage:
			return r.name, true
		}
	}
	return "reviewsNotStarted", readable
}

// stageOf reads the stage argument of a call. exact is false when only the
// first words of the stage are known, and readable is false when the
// argument is not a string literal, a concatenation that starts with one, or
// a fmt.Sprintf with a literal format.
func stageOf(e ast.Expr) (stage string, exact, readable bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if v, err := strconv.Unquote(x.Value); err == nil && x.Kind == token.STRING {
			return v, true, true
		}
	case *ast.BinaryExpr:
		if first, _, ok := stageOf(x.X); ok && x.Op == token.ADD {
			return first, false, true
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
			if format, whole, ok := stageOf(x.Args[0]); ok && whole {
				before, _, verb := strings.Cut(format, "%")
				return before, !verb, true
			}
		}
	}
	return "", false, false
}

// allProgressNames are the names that build the progress of a time limit
// error; each is declared in fanout.go.
var allProgressNames = []string{
	"reviewsNotStarted", "questionNotStarted", "clustersNotStarted", "projectsNotStarted", "reviewsAllAnswered",
	"clusterNamespacesNotStarted", "reviewsProgress", "clusterProgress", "projectNamespacesProgress",
}

// progressNameOf returns the name e is, or the name of the function e calls,
// and "" for any other expression.
func progressNameOf(e ast.Expr) string {
	if call, ok := e.(*ast.CallExpr); ok {
		e = call.Fun
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// TestTheTimeLimitTextIsWrittenInOnePlace asserts that no source file of
// the package but fanout.go writes the words of a time limit error, that
// every progress name is declared in fanout.go, and that every call that
// passes a progress (budgetError, budgetExhausted.message and
// readProvenance) passes the name its stage needs (stageProgress), that no
// call passes a string of its own as the progress, and that the scan found at
// least one call of each.
func TestTheTimeLimitTextIsWrittenInOnePlace(t *testing.T) {
	t.Parallel()
	fset, files := parsedPackage(t)
	var problems []string
	declared := map[string]bool{}
	calls := map[string]int{}
	for path, file := range files {
		if path == "fanout.go" {
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					declared[d.Name.Name] = true
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if vs, ok := spec.(*ast.ValueSpec); ok {
							for _, name := range vs.Names {
								declared[name.Name] = true
							}
						}
					}
				}
			}
		}
		for _, decl := range file.Decls {
			function := ""
			if fd, ok := decl.(*ast.FuncDecl); ok {
				function = fd.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if x.Kind != token.STRING || path == "fanout.go" {
						return true
					}
					v, err := strconv.Unquote(x.Value)
					if err != nil {
						return true
					}
					for _, words := range []string{"ran out", "budget of", "fan-out budget", "exhausted during"} {
						if strings.Contains(v, words) {
							problems = append(problems, fset.Position(x.Pos()).String()+": writes the words of a time limit error; only fanout.go does")
						}
					}
				case *ast.CallExpr:
					if path == "fanout.go" {
						return true
					}
					var name string
					switch fun := x.Fun.(type) {
					case *ast.Ident:
						name = fun.Name
					case *ast.SelectorExpr:
						name = fun.Sel.Name
					}
					stageArg, progressArg := -1, 0
					switch name {
					case "budgetError":
						stageArg, progressArg = 2, 3
					case "message":
						stageArg, progressArg = 0, 1
					case "readProvenance":
						progressArg = 4
					default:
						return true
					}
					where := fset.Position(x.Pos()).String()
					if len(x.Args) != progressArg+1 {
						problems = append(problems, where+": "+name+" takes "+strconv.Itoa(progressArg+1)+" arguments")
						return true
					}
					calls[name]++
					// readProvenance hands its own progress argument to budgetError.
					if id, ok := x.Args[progressArg].(*ast.Ident); ok && id.Name == "progress" && function == "readProvenance" {
						return true
					}
					stage, exact, readable := "the User read", true, true
					if stageArg >= 0 {
						stage, exact, readable = stageOf(x.Args[stageArg])
					}
					want, known := progressOf(path, stage, exact, readable)
					switch {
					case !known:
						problems = append(problems, where+": the stage of "+name+" in "+function+" is not a string the scan can read")
					case progressNameOf(x.Args[progressArg]) != want:
						problems = append(problems, where+": "+name+" in "+function+" passes the wrong progress for this stage; the stage must pass "+want)
					}
				}
				return true
			})
		}
	}
	for _, name := range allProgressNames {
		assert.True(t, declared[name], "%s is declared in fanout.go", name)
	}
	for _, name := range []string{"budgetError", "message", "readProvenance"} {
		assert.Positive(t, calls[name], "the scan found no call of %s", name)
	}
	assert.Empty(t, problems)
}
