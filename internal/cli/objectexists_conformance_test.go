package cli

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// endingSuccess is the ending of a command that does not end in an error.
const endingSuccess = "success"

// allowlistRow is a row of an allowlist of the guards in this file. It has
// the ending of the command (the error code that it ends with, or
// endingSuccess), the exit code and the reason that the command does not
// follow the rule. The guards assert the ending and the exit code.
type allowlistRow struct {
	ending string
	exit   int
	reason string
}

// createsWithoutAnExistingName are the commands that
// TestEveryCreateRefusesAnExistingName covers and that do not end with
// CONFLICT when the object that they create already exists, each with the
// ending that the command has today and the reason.
var createsWithoutAnExistingName = map[string]allowlistRow{
	"create token":                   {endingSuccess, 0, "Rancher generates the name of the Token: no Token of that name can exist before the create."},
	"create kubeconfig":              {endingSuccess, 0, "Rancher generates the name of the Kubeconfig: no Kubeconfig of that name can exist before the create."},
	"create password-change-request": {endingSuccess, 0, "the PasswordChangeRequest is created without a name: no object of that name can exist before the create."},
}

// createsThatContinueAnInterruptedRun are the create commands that write
// several objects and that, run again after a run that stopped part way,
// continue with the objects of the names that they write, once they have
// checked each: the creator and the uid of an object that records its creator,
// and the labels that the first run wrote on an object that records none. Run
// again after a run that completed, they end with CONFLICT like every other
// create. Each row has the name of the test that asserts the continuation.
var createsThatContinueAnInterruptedRun = map[string]string{
	"create virtual-cluster": "TestCreateVirtualClusterContinuesAnInterruptedRunAndRefusesACompleteOne",
}

// deletesWithoutAMissingObject are the commands that
// TestEveryDeleteOfAMissingObjectIsNotFound covers and that do not end with
// NOT_FOUND when the object that they delete is missing, each with the
// ending that the command has today and the reason.
var deletesWithoutAMissingObject = map[string]allowlistRow{}

// objectStateSetup changes a row so that the object that it identifies is in
// the state that a guard tests, and returns the changed row with a function
// that counts the writes that the run sent and that the guard forbids.
type objectStateSetup func(row scrubRow) (scrubRow, func(run scrubRun) int)

// existingNameSetups are the rows, by row name or command, that need another
// setup than existsOnCreate to find the object that they create on the server.
var existingNameSetups = map[string]objectStateSetup{
	// The binding has a generated name: grant finds an existing binding of
	// the same role and subject in its list of bindings.
	"grant": func(row scrubRow) (scrubRow, func(scrubRun) int) {
		row, creates := existsOnCreate(row)
		row.setup = withSetup(row.setup, func(f *scrubFake, _ *plantSet) {
			f.list = func(gvr schema.GroupVersionResource) []unstructured.Unstructured {
				if gvr.Resource != "globalrolebindings" {
					return nil
				}
				b := f.base(gvr, "", "grb-1")
				b.Object["userName"] = "u-abc"
				b.Object["globalRoleName"] = "admin"
				return []unstructured.Unstructured{*b}
			}
		})
		return row, creates
	},
	// Rancher generates the name of the User: the command lists the users
	// and finds one that has the username that the row creates.
	"create user": func(row scrubRow) (scrubRow, func(scrubRun) int) {
		row.setup = withSetup(row.setup, func(f *scrubFake, _ *plantSet) {
			f.list = func(gvr schema.GroupVersionResource) []unstructured.Unstructured {
				if gvr.Resource != "users" {
					return nil
				}
				u := f.base(gvr, "", "u-abc")
				u.Object["username"] = "alice"
				return []unstructured.Unstructured{*u}
			}
		})
		return row, func(run scrubRun) int {
			f := run.fake
			f.mu.Lock()
			defer f.mu.Unlock()
			n := 0
			for _, w := range f.writes {
				if w.verb == "create" && f.isKind(w.gvr) {
					n++
				}
			}
			return n
		}
	},
	// The release is already deployed on the Rancher test server.
	"app install": func(row scrubRow) (scrubRow, func(scrubRun) int) {
		var s *appServer
		row.deps = appScrubDeps(func(srv *appServer) {
			s = srv
			srv.putApp("deployed")
		})
		return row, func(scrubRun) int {
			s.mu.Lock()
			defer s.mu.Unlock()
			return len(s.posts)
		}
	},
	// The extension's App is already deployed on the Rancher test server.
	"extension install": func(row scrubRow) (scrubRow, func(scrubRun) int) {
		var s *extensionServer
		row.deps = extensionScrubDeps(func(srv *extensionServer) {
			s = srv
			srv.putApp("deployed")
		})
		return row, func(scrubRun) int {
			s.mu.Lock()
			defer s.mu.Unlock()
			return len(s.posts)
		}
	},
	// Norman generates the id: the stored credentials list one with the
	// display name that the row creates.
	"create cloud-credential": func(row scrubRow) (scrubRow, func(scrubRun) int) {
		var norman atomic.Int64
		row.deps = countingCloudCredentialDeps(&norman)
		row.setup = func(f *scrubFake, _ *plantSet) {
			f.list = func(gvr schema.GroupVersionResource) []unstructured.Unstructured {
				if gvr.Resource != "secrets" {
					return nil
				}
				obj := f.base(gvr, "cattle-global-data", "cc-other")
				obj.Object["data"] = map[string]any{"s3credentialConfig-accessKey": ""}
				obj.SetAnnotations(map[string]string{"field.cattle.io/name": "scrub-cc"})
				return []unstructured.Unstructured{*obj}
			}
		}
		return row, func(scrubRun) int { return int(norman.Load()) }
	},
}

// missingObjectSetups are the rows, by row name or command, that need another
// setup than missingOnGet to miss the object that they delete.
var missingObjectSetups = map[string]objectStateSetup{
	// The credential is neither in the list of Secrets nor found by its id,
	// and the delete goes to Norman.
	"delete cloud-credential": func(row scrubRow) (scrubRow, func(scrubRun) int) {
		var norman atomic.Int64
		row, writes := missingOnGet(row)
		row.deps = countingCloudCredentialDeps(&norman)
		row.setup = withSetup(row.setup, func(f *scrubFake, _ *plantSet) {
			f.list = func(schema.GroupVersionResource) []unstructured.Unstructured { return nil }
		})
		return row, func(run scrubRun) int { return writes(run) + int(norman.Load()) }
	},
}

// existsOnCreate makes every create of the row's kind with a name return the
// 409 AlreadyExists, and counts the creates of that kind sent after the
// first refused one.
func existsOnCreate(row scrubRow) (scrubRow, func(scrubRun) int) {
	row.setup = withSetup(row.setup, func(f *scrubFake, _ *plantSet) { f.existsOnCreate = true })
	return row, func(run scrubRun) int {
		f := run.fake
		f.mu.Lock()
		defer f.mu.Unlock()
		refused, after := false, 0
		for _, w := range f.writes {
			if w.verb != "create" || !f.isKind(w.gvr) {
				continue
			}
			if refused {
				after++
			}
			if w.name != "" {
				refused = true
			}
		}
		return after
	}
}

// missingOnGet makes a Get of the row's kind by the name that the row deletes
// return NOT_FOUND, and counts the writes of that kind.
func missingOnGet(row scrubRow) (scrubRow, func(scrubRun) int) {
	input := row.input
	row.setup = withSetup(row.setup, func(f *scrubFake, ps *plantSet) {
		if args := input(ps).args; len(args) > 0 {
			f.missingNames = map[string]bool{args[0]: true}
		}
	})
	return row, func(run scrubRun) int {
		f := run.fake
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, w := range f.writes {
			if f.isKind(w.gvr) {
				n++
			}
		}
		return n
	}
}

// withSetup returns a row setup that runs first, when it is set, then next.
func withSetup(first, next func(f *scrubFake, ps *plantSet)) func(f *scrubFake, ps *plantSet) {
	return func(f *scrubFake, ps *plantSet) {
		if first != nil {
			first(f, ps)
		}
		next(f, ps)
	}
}

// scrubAlreadyExists is the error the cluster client returns for a create of
// name when the API server responds with 409 AlreadyExists.
func scrubAlreadyExists(gvr schema.GroupVersionResource, name string) error {
	se := apierrors.NewAlreadyExists(schema.GroupResource{Group: gvr.Group, Resource: gvr.Resource}, name)
	return clierr.FromStatus(se, &clierr.Request{Verb: "create", Group: gvr.Group, Resource: gvr.Resource, Name: name})
}

// countingCloudCredentialDeps returns the deps of a cloud credential row with
// a Norman client that counts the creates, updates and deletes it receives.
func countingCloudCredentialDeps(writes *atomic.Int64) func(t *testing.T, f *scrubFake, ps *plantSet) runDeps {
	return func(t *testing.T, f *scrubFake, ps *plantSet) runDeps {
		t.Helper()
		deps := cloudCredentialScrubDeps(t, f, ps)
		deps.cloudCreds = countingCloudCredentials{writes: writes}
		return deps
	}
}

type countingCloudCredentials struct{ writes *atomic.Int64 }

func (c countingCloudCredentials) CloudCredentials() (engine.CloudCredentialClient, error) {
	return countingCloudCredentialClient(c), nil
}

type countingCloudCredentialClient struct{ writes *atomic.Int64 }

func (c countingCloudCredentialClient) Create(ctx context.Context, body engine.CloudCredentialBody) (string, error) {
	c.writes.Add(1)
	return scrubCloudCredentialClient{}.Create(ctx, body)
}

func (c countingCloudCredentialClient) Update(ctx context.Context, id string, body engine.CloudCredentialBody) error {
	c.writes.Add(1)
	return scrubCloudCredentialClient{}.Update(ctx, id, body)
}

func (c countingCloudCredentialClient) Delete(ctx context.Context, id string) error {
	c.writes.Add(1)
	return scrubCloudCredentialClient{}.Delete(ctx, id)
}

// guardRegistry builds the registry and the command entries by name.
func guardRegistry(t *testing.T) (*runtime.Registry, map[string]entry) {
	t.Helper()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	entries := map[string]entry{}
	for _, e := range buildEntries() {
		entries[e.make(runDeps{}).Describe().Name] = e
	}
	return wr.reg, entries
}

// manifestCommandsWithPrefix returns the manifest commands whose name starts
// with prefix.
func manifestCommandsWithPrefix(t *testing.T, prefix string) map[string]bool {
	t.Helper()
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	out := map[string]bool{}
	for _, c := range m.Commands {
		if strings.HasPrefix(c.Name, prefix) {
			out[c.Name] = true
		}
	}
	return out
}

// plansACreate reports whether the row, run with --dry-run, plans an Effect
// whose action is create.
func plansACreate(t *testing.T, reg *runtime.Registry, entries map[string]entry, row scrubRow) bool {
	t.Helper()
	row.dryRun = true
	var planned []safety.Effect
	row.wrap = func(c runtime.Command) runtime.Command {
		if mc, ok := c.(runtime.MutatingCommand); ok {
			return effectRecorder{MutatingCommand: mc, effects: &planned}
		}
		return c
	}
	runScrubRow(t, reg, entries, row, rowFormat(row), plantItemCounts(row.kind)[0])
	return slices.ContainsFunc(planned, func(e safety.Effect) bool { return e.Action == safety.ActionCreate })
}

func rowFormat(row scrubRow) string {
	if len(row.formats) > 0 {
		return row.formats[0]
	}
	return "json"
}

// failedRow is how a row of a covered command ended when it did not pass:
// the error code, endingSuccess or, when no command ended, "the test
// stopped" or "no row ran"; the exit code, which is -1 when no command
// ended; and the text that a failure message shows.
type failedRow struct {
	ending string
	exit   int
	text   string
}

// runObjectStateRows runs every row of a covered command that is not refused at
// Plan, each prepared by its setup in setups (by row name, then command) or
// by fallback, and returns the rows of each covered command that did not
// pass. A row passes when it ends with the error code want and the exit code
// exit, and sent no write that the count of its setup forbids. writesNoun is
// the noun for those writes in a failure.
func runObjectStateRows(t *testing.T, covered map[string]bool, setups map[string]objectStateSetup, fallback objectStateSetup, want string, exit int, writesNoun string) map[string][]failedRow {
	t.Helper()
	reg, entries := guardRegistry(t)
	failures := map[string][]failedRow{}
	ran := map[string]bool{}
	for _, row := range scrubRows() {
		if row.refused != "" || !covered[row.command] {
			continue
		}
		setup, ok := setups[row.name()]
		if !ok {
			setup, ok = setups[row.command]
		}
		if !ok {
			setup = fallback
		}
		t.Run(row.name(), func(t *testing.T) {
			got := &failedRow{ending: "the test stopped", exit: -1, text: row.name() + ": the test of the row stopped before the command ended"}
			defer func() {
				ran[row.command] = true
				if got != nil {
					failures[row.command] = append(failures[row.command], *got)
					t.Log(got.text)
				}
			}()
			prepared, forbidden := setup(row)
			run := runScrubRow(t, reg, entries, prepared, rowFormat(prepared), plantItemCounts(prepared.kind)[0])
			writes := forbidden(run)
			// runtime.Run returns the status of a run that succeeds; the exit
			// code of a run that ends in an error is the error's.
			ended, code := endingSuccess, run.status
			if run.ce != nil {
				ended, code = run.ce.Code, run.ce.ExitCode()
			}
			if run.ce != nil && run.ce.Code == want && code == exit && writes == 0 {
				got = nil
				t.Logf("%s: %s, exit %d, no %s", row.name(), ended, code, writesNoun)
				return
			}
			got = &failedRow{ending: ended, exit: code, text: fmt.Sprintf("%s ended with %s (exit %d) and sent %d %s", row.name(), ended, code, writes, writesNoun)}
		})
	}
	out := map[string][]failedRow{}
	for c := range covered {
		switch {
		case !ran[c]:
			out[c] = []failedRow{{ending: "no row ran", exit: -1, text: "no result-scrub row of it reaches Plan"}}
		case len(failures[c]) > 0:
			out[c] = failures[c]
		}
	}
	return out
}

// allowlistProblems returns one problem for each covered command that fails
// and has no row in the allowlist, each row for a command that is not
// covered, each row for a covered command that passes, each row with an
// empty reason and each row whose ending or exit code differs from that of a
// row of its command that failed. failures maps each failing covered command
// to the rows that did not pass.
func allowlistProblems(list string, covered map[string]bool, failures map[string][]failedRow, allowlist map[string]allowlistRow) []string {
	var problems []string
	for _, c := range slices.Sorted(maps.Keys(covered)) {
		failed := failures[c]
		row, listed := allowlist[c]
		switch {
		case len(failed) > 0 && !listed:
			texts := make([]string, len(failed))
			for i, f := range failed {
				texts[i] = f.text
			}
			problems = append(problems, fmt.Sprintf("%s: %s; list it in %s with what it does today", c, strings.Join(texts, "; "), list))
		case len(failed) == 0 && listed:
			problems = append(problems, fmt.Sprintf("%s is listed in %s and passes; remove the row", c, list))
		case listed:
			for _, f := range failed {
				if f.ending != row.ending || f.exit != row.exit {
					problems = append(problems, fmt.Sprintf("%s is listed in %s as ending with %s (exit %d), but %s; change the row to what the command does now, or change the command so that it follows the rule", c, list, row.ending, row.exit, f.text))
					break
				}
			}
		}
	}
	for _, c := range slices.Sorted(maps.Keys(allowlist)) {
		if !covered[c] {
			problems = append(problems, fmt.Sprintf("%s is listed in %s and is not a command that the test covers; remove the row", c, list))
		}
		if strings.TrimSpace(allowlist[c].reason) == "" {
			problems = append(problems, fmt.Sprintf("%s is listed in %s with an empty reason", c, list))
		}
	}
	return problems
}

// continuationProblems returns one problem for each row of
// createsThatContinueAnInterruptedRun whose command the guard does not
// cover, whose command also has a row in createsWithoutAnExistingName, or
// whose test is not a test function of this package. tests is the set of the
// names of the test functions of the package.
func continuationProblems(covered map[string]bool, continues map[string]string, without map[string]allowlistRow, tests map[string]bool) []string {
	var problems []string
	for _, c := range slices.Sorted(maps.Keys(continues)) {
		_, alsoWithout := without[c]
		switch {
		case !covered[c]:
			problems = append(problems, fmt.Sprintf("%s is listed in createsThatContinueAnInterruptedRun and is not a command that the test covers; remove the row", c))
		case alsoWithout:
			problems = append(problems, fmt.Sprintf("%s is listed in createsThatContinueAnInterruptedRun and in createsWithoutAnExistingName; a command that continues an interrupted run still ends with CONFLICT after a run that completed", c))
		case !tests[continues[c]]:
			problems = append(problems, fmt.Sprintf("%s is listed in createsThatContinueAnInterruptedRun with %q, which is not a test function of this package; write the test that asserts the continuation", c, continues[c]))
		}
	}
	return problems
}

// packageTestNames returns the names of the test functions that the
// _test.go files of the package declare.
func packageTestNames(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	names := map[string]bool{}
	fset := token.NewFileSet()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil && strings.HasPrefix(fd.Name.Name, "Test") {
				names[fd.Name.Name] = true
			}
		}
	}
	return names
}

// TestEveryCreateRefusesAnExistingName asserts that every command that
// creates an object ends with CONFLICT, exit 5, when the object that it
// creates already exists, and sends no create of it after the refused one.
// It covers every manifest command whose name starts with "create " and
// every other mutating command whose result-scrub row plans an Effect with
// the action create. Each result-scrub row of a covered command that is not
// refused at Plan runs in its own mode (--apply, or --dry-run when the row
// says so) against a server that responds with the 409 AlreadyExists of a
// Kubernetes API server to every create of the row's kind that has a name,
// dry-run creates included, or against the server that the setup in
// existingNameSetups prepares. A covered command that fails needs a row in
// createsWithoutAnExistingName with the ending that it has today and what
// it does today; a row for a command that passes, a row with an empty
// reason, a row for a command that is not covered and a row with an ending
// that the command does not have fail. A row of
// createsThatContinueAnInterruptedRun is for a covered command that passes
// here, and has the test of its continuation.
func TestEveryCreateRefusesAnExistingName(t *testing.T) {
	reg, entries := guardRegistry(t)
	covered := manifestCommandsWithPrefix(t, "create ")
	for _, row := range scrubRows() {
		if row.refused != "" || covered[row.command] {
			continue
		}
		t.Run("plan of "+row.name(), func(t *testing.T) {
			if plansACreate(t, reg, entries, row) {
				covered[row.command] = true
			}
		})
	}
	t.Logf("covered: %s", strings.Join(slices.Sorted(maps.Keys(covered)), ", "))
	failures := runObjectStateRows(t, covered, existingNameSetups, existsOnCreate, clierr.CodeConflict, 5, "creates after the refused one")
	problems := allowlistProblems("createsWithoutAnExistingName", covered, failures, createsWithoutAnExistingName)
	problems = append(problems, continuationProblems(covered, createsThatContinueAnInterruptedRun, createsWithoutAnExistingName, packageTestNames(t))...)
	for _, p := range problems {
		t.Error(p)
	}
}

// TestEveryDeleteOfAMissingObjectIsNotFound asserts that every manifest
// command whose name starts with "delete " ends with NOT_FOUND, exit 4, when
// the object that it deletes is missing, and sends no write of the row's
// kind. Each result-scrub row of such a command that is not refused at Plan
// runs in its own mode against a server that responds with NOT_FOUND to a
// Get of the row's kind by the name that the row deletes, or against the
// server that the setup in missingObjectSetups prepares. A command that
// fails needs a row in deletesWithoutAMissingObject with the ending that it
// has today and what it does today; a row for a command that passes, a row
// with an empty reason, a row for a command that is not covered and a row
// with an ending that the command does not have fail.
func TestEveryDeleteOfAMissingObjectIsNotFound(t *testing.T) {
	covered := manifestCommandsWithPrefix(t, "delete ")
	failures := runObjectStateRows(t, covered, missingObjectSetups, missingOnGet, clierr.CodeNotFound, 4, "writes of the object's kind")
	for _, p := range allowlistProblems("deletesWithoutAMissingObject", covered, failures, deletesWithoutAMissingObject) {
		t.Error(p)
	}
}

// TestAllowlistProblemsFindsPlantedProblems asserts that allowlistProblems
// finds one problem in each planted input: a failing command with no row, a
// row for a command that is not covered, a row for a command that passes, a
// row with an empty reason and a row with an ending that the command does
// not have; and that continuationProblems finds one in each of a row for a
// command that is not covered, a command in both lists and a test that is
// not declared.
func TestAllowlistProblemsFindsPlantedProblems(t *testing.T) {
	covered := map[string]bool{"create a": true, "create b": true}
	failed := func(ending string, exit int) map[string][]failedRow {
		return map[string][]failedRow{"create a": {{ending: ending, exit: exit, text: "create a ended with " + ending}}}
	}
	row := func(ending string, exit int, reason string) map[string]allowlistRow {
		return map[string]allowlistRow{"create a": {ending: ending, exit: exit, reason: reason}}
	}
	assert.Empty(t, allowlistProblems("list", covered, failed(endingSuccess, 0), row(endingSuccess, 0, "it does a.")))

	check := func(failures map[string][]failedRow, allowlist map[string]allowlistRow, want string) {
		t.Helper()
		problems := allowlistProblems("list", covered, failures, allowlist)
		require.Len(t, problems, 1, "%v", problems)
		assert.Contains(t, problems[0], want)
	}
	check(failed(endingSuccess, 0), nil, "create a: create a ended with success; list it in list")
	check(nil, map[string]allowlistRow{"create c": {endingSuccess, 0, "it does c."}}, "create c is listed in list and is not a command that the test covers")
	check(nil, row(endingSuccess, 0, "it does a."), "create a is listed in list and passes; remove the row")
	check(failed(endingSuccess, 0), row(endingSuccess, 0, " "), "create a is listed in list with an empty reason")
	check(failed("GENERIC", 1), row(endingSuccess, 0, "it does a."), "create a is listed in list as ending with success (exit 0), but create a ended with GENERIC")
	check(failed(endingSuccess, 0), row(endingSuccess, 1, "it does a."), "as ending with success (exit 1)")

	tests := map[string]bool{"TestContinues": true}
	assert.Empty(t, continuationProblems(covered, map[string]string{"create a": "TestContinues"}, nil, tests))
	checkContinues := func(continues map[string]string, without map[string]allowlistRow, want string) {
		t.Helper()
		problems := continuationProblems(covered, continues, without, tests)
		require.Len(t, problems, 1, "%v", problems)
		assert.Contains(t, problems[0], want)
	}
	checkContinues(map[string]string{"create c": "TestContinues"}, nil, "create c is listed in createsThatContinueAnInterruptedRun and is not a command that the test covers")
	checkContinues(map[string]string{"create a": "TestContinues"}, row(endingSuccess, 0, "it does a."), "and in createsWithoutAnExistingName")
	checkContinues(map[string]string{"create a": "TestMissing"}, nil, "\"TestMissing\", which is not a test function of this package")
}
