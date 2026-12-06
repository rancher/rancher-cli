package access

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// leftOutWhenEmpty are the fields of the who-can JSON that are left out
// when empty, each with why. Every other field, at every depth, is written
// when empty.
var leftOutWhenEmpty = map[string]string{
	"Scope.Namespace":     "a data.scope with no namespace, project or allNamespaces is the cluster-wide question, which the access commands document",
	"Scope.Project":       "as Scope.Namespace",
	"Scope.Namespaces":    "as Scope.Namespace: only a project question lists its namespaces",
	"Scope.AllNamespaces": "as Scope.Namespace",
}

// TestWhoCanResultWritesEveryField asserts no field of the who-can result,
// at any depth (its rows, the question, the scope, the rollup and an issue),
// is left out of the JSON when it is empty, except the fields of
// leftOutWhenEmpty: a field added later with omitempty fails here, and so
// does a row of leftOutWhenEmpty that names no such field.
func TestWhoCanResultWritesEveryField(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	var walk func(typ reflect.Type)
	walk = func(typ reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || seen[typ.Name()] {
			return
		}
		seen[typ.Name()] = true
		for f := range typ.Fields() {
			if !f.IsExported() {
				continue
			}
			tag := f.Tag.Get("json")
			name := typ.Name() + "." + f.Name
			require.NotEmpty(t, tag, "%s has no json tag", name)
			if _, allowed := leftOutWhenEmpty[name]; allowed {
				assert.Contains(t, tag, "omitempty", "leftOutWhenEmpty lists %s, which is written when empty", name)
			} else {
				assert.NotContains(t, tag, "omitempty", "%s is left out when empty", name)
			}
			walk(f.Type)
		}
	}
	walk(reflect.TypeFor[subjectsResult]())
	for _, typ := range []string{"subjectsResult", "subjectRow", "Question", "Scope", "subjectsRollup", "Issue"} {
		assert.True(t, seen[typ], "the walk reaches %s", typ)
	}
	for name, why := range leftOutWhenEmpty {
		assert.NotEmpty(t, why, name)
	}
}

// whoCanJSONKeys are the keys of every row of the who-can JSON, written out.
var whoCanJSONKeys = []string{"decision", "displayName", "evaluationError", "groupsFrom", "id", "issue", "kind", "knownMembers",
	"name", "namespace", "note", "reason", "source", "username", "via"}

// TestWhoCanTemplateReadsEveryRowField asserts every row of a who-can answer
// has every key, whatever its kind (group, the fixed system:masters row,
// service account, Rancher user, a row with a request issue), and that a
// template reading each field prints an empty value for a field that does
// not apply, never "<no value>"; issue is null without one, which a
// template tests with if.
func TestWhoCanTemplateReadsEveryRowField(t *testing.T) {
	serialFanOut(t)
	// candidates in team-a, sorted: group github_org://eng, group
	// system:masters, serviceaccount team-a:ci (its review fails), user
	// u-abc12, user user-vwq4j
	f := whoCanFactory(sarAnswer(false, ""), mastersAnswer(),
		scripted{err: clierr.Retryable(clierr.CodeGeneric, "POST subjectaccessreviews: 503 Service Unavailable")},
		sarAnswer(true, aliceReason), sarAnswer(true, adminReason))
	in := canInput(map[string]string{"namespace": "team-a"}, "get", "pods")
	in.bools = map[string]bool{"show-denied": true}
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), in, nil)
	require.NoError(t, err)

	b, err := json.Marshal(res.Data)
	require.NoError(t, err)
	var view struct {
		Note     *string          `json:"note"`
		Subjects []map[string]any `json:"subjects"`
	}
	require.NoError(t, json.Unmarshal(b, &view))
	require.NotNil(t, view.Note, "note is written when empty")
	kinds := map[string]bool{}
	for _, row := range view.Subjects {
		keys := slices.Sorted(func(yield func(string) bool) {
			for k := range row {
				if !yield(k) {
					return
				}
			}
		})
		assert.Equal(t, whoCanJSONKeys, keys, row["name"])
		kinds[row["kind"].(string)] = true
	}
	assert.Equal(t, map[string]bool{"group": true, "serviceaccount": true, "user": true}, kinds)

	var tmpl strings.Builder
	tmpl.WriteString("{{range .subjects}}")
	for _, k := range whoCanJSONKeys {
		if k != "issue" {
			tmpl.WriteString("{{." + k + "}}|")
		}
	}
	tmpl.WriteString("{{if .issue}}issue{{end}}{{println}}{{end}}")
	var w bytes.Buffer
	require.NoError(t, output.Render(&w, output.TemplatePrefix+tmpl.String(), &output.Envelope{Data: res.Data}))
	assert.NotContains(t, w.String(), "<no value>")
	assert.Equal(t, 1, strings.Count(w.String(), "issue\n"), w.String())
}

// TestWhoCanListsDeniedRowsOnlyWithShowDenied asserts, for every scope
// shape, that the JSON lists the denied rows and the rows unknown only
// because the groups are unknown only with --show-denied, as the text
// leaves them out; the rollup counts them either way, deniedListed says
// which it is, and groupsUnknown names each such subject once, the names
// of the one text line.
func TestWhoCanListsDeniedRowsOnlyWithShowDenied(t *testing.T) {
	scopes := map[string]fakeInput{
		"cluster-wide":            canInput(nil, "list", "pods"),
		"a namespace":             canInput(map[string]string{"namespace": "team-a"}, "get", "pods"),
		"a project":               canInput(map[string]string{"project": "p-cvrp4"}, "get", "pods"),
		"all":                     {strs: map[string]string{"cluster": "prod"}, args: []string{"get", "pods"}},
		"cluster-scoped resource": canInput(nil, "get", "nodes"),
	}
	for name, in := range scopes {
		rollups := map[bool]subjectsRollup{}
		groupsUnknown := map[bool][]string{}
		for _, showDenied := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s show-denied %v", name, showDenied), func(t *testing.T) {
				serialFanOut(t)
				f := whoCanFactory(sarAnswer(true, adminReason), sarAnswer(false, ""))
				ctx := t.Context()
				if name == "a project" {
					ctx = projectContext(t, f.caller, "p-cvrp4", "Team")
				}
				in.bools = map[string]bool{"show-denied": showDenied, "all-namespaces": name == "all"}
				res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(ctx, in, nil)
				require.NoError(t, err)
				out := decodeSubjects(t, res)
				rollups[showDenied] = out.Rollup
				require.Positive(t, out.Rollup.Denied)
				assert.Equal(t, showDenied, out.DeniedListed)
				denied, groupsOnly := 0, 0
				var groupsOnlyNames []string
				for _, r := range out.Subjects {
					if r.Decision == DecisionDenied {
						denied++
						assert.Contains(t, res.Text, " "+r.Name+" ", "a listed denied row is in the text too")
					}
					if groupsUnknownOnly(r) {
						groupsOnly++
						if !slices.Contains(groupsOnlyNames, r.Name) {
							groupsOnlyNames = append(groupsOnlyNames, r.Name)
						}
					}
				}
				if showDenied {
					assert.Equal(t, out.Rollup.Denied, denied, "every denied row is listed")
					assert.Equal(t, out.Rollup.GroupsUnknown, groupsOnly, "every row unknown only for the groups is listed")
					assert.Equal(t, nonNil(groupsOnlyNames), out.GroupsUnknown, "groupsUnknown names the subjects of those rows once each")
					assert.NotContains(t, res.Text, "denied not shown")
				} else {
					assert.Zero(t, denied, "no denied row is listed")
					assert.Zero(t, groupsOnly, "no row unknown only for the groups is listed")
					assert.Contains(t, res.Text, fmt.Sprintf("  %d denied not shown; pass --show-denied to list them\n", out.Rollup.Denied))
				}
				groupsUnknown[showDenied] = out.GroupsUnknown
				if len(out.GroupsUnknown) > 0 {
					assert.Contains(t, res.Text, fmt.Sprintf("  %d subject(s) with unknown groups could not be ruled out: %s\n",
						len(out.GroupsUnknown), strings.Join(out.GroupsUnknown, ", ")))
				}
			})
		}
		assert.Equal(t, rollups[false], rollups[true], "%s: the rollup does not depend on --show-denied", name)
		assert.Equal(t, groupsUnknown[false], groupsUnknown[true], "%s: groupsUnknown does not depend on --show-denied", name)
	}
}

// collapseCase is one subject's responses in team-a and team-b under -A, the
// response of the cluster-wide review when one is sent, the reason the
// subject's first row must carry, and the warning the run carries about
// that review, if any.
type collapseCase struct {
	name        string
	rows        []scripted
	clusterWide *scripted
	want        []string
	wantReason  string
	warning     string
}

// collapseCandidates is the number of candidates under -A in whoCanFactory;
// every one but user-vwq4j, the last, is denied in the cases below.
const collapseCandidates = 6

// TestWhoCanCollapsesOnlyWhatTheClusterWideQuestionAllows asserts a subject
// is one row with namespace "*" exactly when it is allowed in every
// namespace asked, with no evaluation error, and the cluster-wide review (no
// namespace, the same user, groups and question) allows it with no
// evaluation error; the collapsed row carries that review's reason. The
// authorizer names the first ClusterRoleBinding it visits, in no fixed
// order; the reasons of a user that several ClusterRoleBindings allow can
// differ by namespace. A subject granted only through a RoleBinding in each
// namespace, which the cluster-wide review denies, keeps one row per
// namespace; a subject not allowed everywhere sends no cluster-wide review.
// A review that fails keeps its subject's rows, with one warning that counts
// the failed reviews. When the reviews are refused or the time limit runs
// out, every row is kept with one warning. A cancelled run is an error.
func TestWhoCanCollapsesOnlyWhatTheClusterWideQuestionAllows(t *testing.T) {
	ownerReason := `RBAC: allowed by ClusterRoleBinding "crb-eeoujzmlqy" of ClusterRole "cluster-owner" to User "user-vwq4j"`
	rbA := `RBAC: allowed by RoleBinding "team-a/owner" of ClusterRole "admin" to User "user-vwq4j"`
	rbB := `RBAC: allowed by RoleBinding "team-b/owner" of ClusterRole "admin" to User "user-vwq4j"`
	evalErr := scripted{resp: review(engine.ReviewSubjectAccess, map[string]any{"allowed": true, "reason": rbB, "evaluationError": "webhook slow"})}
	cwEvalErr := scripted{resp: review(engine.ReviewSubjectAccess, map[string]any{"allowed": true, "reason": clusterWideReason, "evaluationError": "webhook slow"})}
	failed := scripted{err: clierr.Retryable(clierr.CodeGeneric, "POST subjectaccessreviews: 503 Service Unavailable")}
	refusedStatus := scripted{resp: http403(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"subjectaccessreviews.authorization.k8s.io is forbidden","reason":"Forbidden","code":403}`)}
	allowCW, denyCW := sarAnswer(true, clusterWideReason), sarAnswer(false, "")
	cases := []collapseCase{
		{name: "a different ClusterRoleBinding named in each namespace", rows: []scripted{sarAnswer(true, adminReason), sarAnswer(true, ownerReason)}, clusterWide: &allowCW,
			want: []string{"*"}, wantReason: clusterWideReason},
		{name: "the same ClusterRoleBinding in each namespace", rows: []scripted{sarAnswer(true, adminReason), sarAnswer(true, adminReason)}, clusterWide: &allowCW,
			want: []string{"*"}, wantReason: clusterWideReason},
		{name: "a RoleBinding in each namespace and no cluster-wide grant", rows: []scripted{sarAnswer(true, rbA), sarAnswer(true, rbB)}, clusterWide: &denyCW,
			want: []string{"team-a", "team-b"}, wantReason: rbA},
		{name: "the cluster-wide review has an evaluation error", rows: []scripted{sarAnswer(true, adminReason), sarAnswer(true, ownerReason)}, clusterWide: &cwEvalErr,
			want: []string{"team-a", "team-b"}, wantReason: adminReason},
		{name: "the cluster-wide review failed", rows: []scripted{sarAnswer(true, rbA), sarAnswer(true, rbB)}, clusterWide: &failed,
			want: []string{"team-a", "team-b"}, wantReason: rbA,
			warning: "1 of 1 cluster-wide reviews of the subjects allowed in every namespace failed (first failure: POST subjectaccessreviews: 503 Service Unavailable); " +
				"the rows of the subjects whose review failed are listed per namespace"},
		{name: "the cluster-wide review was refused", rows: []scripted{sarAnswer(true, adminReason), sarAnswer(true, adminReason)}, clusterWide: &refusedStatus,
			want: []string{"team-a", "team-b"}, wantReason: adminReason,
			warning: collapseStage + " did not finish (cannot ask the authorizer about other subjects on cluster c-phmj7: you lack create subjectaccessreviews there); " +
				"every row is listed per namespace"},
		{name: "allowed in one namespace", rows: []scripted{sarAnswer(true, rbA), sarAnswer(false, "")},
			want: []string{"team-a"}, wantReason: rbA},
		{name: "an evaluation error in one namespace", rows: []scripted{sarAnswer(true, rbA), evalErr},
			want: []string{"team-a", "team-b"}, wantReason: rbA},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			serialFanOut(t)
			f := whoCanFactory(collapseScript(tc)...)
			res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(),
				fakeInput{strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true}, args: []string{"get", "pods"}}, nil)
			require.NoError(t, err)
			out := decodeSubjects(t, res)
			assert.Equal(t, 0, res.ExitStatus)
			assert.Zero(t, out.Rollup.Issues, "the cluster-wide review is no row's issue")
			assert.Equal(t, tc.want, namespacesOf(t, out, "user-vwq4j"))
			assert.Equal(t, tc.wantReason, rowByName(t, out, "user-vwq4j").Reason)
			// whoami, then one review per row: the cluster-wide review, when
			// one is sent, comes after them and asks what the subject's
			// last row review asks, with no namespace.
			rowReviews := 1 + out.Rollup.Rows
			reviews := rowReviews
			if tc.clusterWide != nil {
				reviews++
				require.Len(t, f.caller.Reviews, reviews)
				assertSameQuestionWithoutNamespace(t, f.caller.Reviews[rowReviews-1], f.caller.Reviews[rowReviews])
			}
			assert.Len(t, f.caller.Reviews, reviews, "one cluster-wide review, only for a subject allowed in every namespace")
			assert.Equal(t, nonEmpty(tc.warning), collapseWarnings(res.Warnings))
		})
	}

	// endLimit replaces the time limit of the run with one the test ends
	// itself, and returns the function that ends it.
	endLimit := func(t *testing.T) func(cause error) {
		t.Helper()
		old := fanOutDeadline
		var end context.CancelCauseFunc
		fanOutDeadline = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancelCause(ctx)
			end = cancel
			return ctx, func() { cancel(nil) }
		}
		t.Cleanup(func() { fanOutDeadline = old })
		return func(cause error) { end(cause) }
	}
	for name, tc := range map[string]struct {
		cause   error
		warning string
		err     string
	}{
		"the time limit runs out in the cluster-wide review": {cause: &budgetExhausted{budget: time.Minute},
			warning: "the time limit of 1m0s ran out during " + collapseStage + "; every row is listed per namespace"},
		"the run is cancelled in the cluster-wide review": {cause: context.Canceled, err: "cancelled"},
	} {
		t.Run(name, func(t *testing.T) {
			serialFanOut(t)
			end := endLimit(t)
			f := whoCanFactory(collapseScript(collapseCase{rows: []scripted{sarAnswer(true, adminReason), sarAnswer(true, adminReason)}})...)
			// The client responds to whoami and to every row review; the
			// cluster-wide review ends the context with the case's cause, the
			// time limit or a cancel, and waits until its own context ends.
			f.clusterClients = map[string]engine.ClusterClient{"c-phmj7": &holdAfterClient{fakeClient: f.caller, answered: 1 + 2*collapseCandidates,
				onHold: func() { end(tc.cause) }}}
			res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(),
				fakeInput{strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true}, args: []string{"get", "pods"}}, nil)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err, "a finished answer stands")
			out := decodeSubjects(t, res)
			assert.Equal(t, 0, res.ExitStatus)
			assert.Equal(t, []string{"team-a", "team-b"}, namespacesOf(t, out, "user-vwq4j"))
			assert.Equal(t, []string{tc.warning}, collapseWarnings(res.Warnings))
		})
	}

	t.Run("one namespace with --all-namespaces", func(t *testing.T) {
		serialFanOut(t)
		f := whoCanFactory(sarAnswer(true, adminReason))
		f.caller.Lists["namespaces||"] = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{nsObj("team-a", nil)}}
		res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(),
			fakeInput{strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true}, args: []string{"get", "pods"}}, nil)
		require.NoError(t, err)
		out := decodeSubjects(t, res)
		require.NotEmpty(t, out.Subjects)
		for _, r := range out.Subjects {
			assert.Equal(t, "team-a", r.Namespace, r.Name)
		}
		assert.Len(t, f.caller.Reviews, 1+out.Rollup.Candidates, "one row review per candidate, no cluster-wide review")
	})

	t.Run("a single namespace", func(t *testing.T) {
		serialFanOut(t)
		f := whoCanFactory(sarAnswer(true, adminReason))
		res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
		require.NoError(t, err)
		out := decodeSubjects(t, res)
		assert.Len(t, f.caller.Reviews, 1+out.Rollup.Rows, "no cluster-wide review for one namespace")
		for _, r := range out.Subjects {
			assert.Equal(t, "", r.Namespace, r.Name)
		}
	})
}

// collapseScript is the review script of a collapse case: every candidate
// before user-vwq4j denied in both namespaces, user-vwq4j's two responses,
// the cluster-wide response when the case has one, and an error for any
// review no case expects.
func collapseScript(tc collapseCase) []scripted {
	script := slices.Repeat([]scripted{sarAnswer(false, "")}, 2*(collapseCandidates-1))
	script = append(script, tc.rows...)
	if tc.clusterWide != nil {
		script = append(script, *tc.clusterWide)
	}
	return append(script, scripted{err: clierr.New(clierr.CodeGeneric, "no review expected")})
}

// namespacesOf lists the namespaces of a subject's rows, in order.
func namespacesOf(t *testing.T, out subjectsResult, name string) []string {
	t.Helper()
	var got []string
	for _, r := range out.Subjects {
		if r.Name == name {
			got = append(got, r.Namespace)
			if r.Namespace == "*" {
				assert.Empty(t, r.EvaluationError, "a collapsed row carries no evaluation error")
			}
		}
	}
	return got
}

// collapseWarnings are the warnings about the cluster-wide reviews.
func collapseWarnings(warnings []string) []string {
	got := []string{}
	for _, w := range warnings {
		if strings.Contains(w, "cluster-wide reviews of the subjects allowed in every namespace") {
			got = append(got, w)
		}
	}
	return got
}

// nonEmpty is the one-element list of w, or an empty list for "".
func nonEmpty(w string) []string {
	if w == "" {
		return []string{}
	}
	return []string{w}
}

// assertSameQuestionWithoutNamespace asserts the cluster-wide review asks
// what a row review asks about the same subject: the same user, groups and
// resource attributes, with no namespace.
func assertSameQuestionWithoutNamespace(t *testing.T, row, clusterWide engine.ReviewRequest) {
	t.Helper()
	rowSpec, _, _ := unstructured.NestedMap(row.Object.Object, "spec")
	cwSpec, _, _ := unstructured.NestedMap(clusterWide.Object.Object, "spec")
	assert.Equal(t, rowSpec["user"], cwSpec["user"])
	assert.Equal(t, rowSpec["groups"], cwSpec["groups"])
	rowAttrs, _ := rowSpec["resourceAttributes"].(map[string]any)
	cwAttrs, _ := cwSpec["resourceAttributes"].(map[string]any)
	require.Contains(t, rowAttrs, "namespace")
	assert.NotContains(t, cwAttrs, "namespace", "the cluster-wide review has no namespace")
	withoutNamespace := maps.Clone(rowAttrs)
	delete(withoutNamespace, "namespace")
	assert.Equal(t, withoutNamespace, cwAttrs)
}

// holdAfterClient responds like its fakeClient until that client has
// responded to the given number of reviews; a later review calls onHold,
// then waits until its context ends.
type holdAfterClient struct {
	*fakeClient
	answered int
	onHold   func()
}

func (c *holdAfterClient) PostReview(ctx context.Context, req engine.ReviewRequest) (engine.ReviewResponse, error) {
	c.mu.Lock()
	done := len(c.Reviews)
	c.mu.Unlock()
	if done >= c.answered && !isListUserAttributesReview(req) {
		c.onHold()
		<-ctx.Done()
		return engine.ReviewResponse{}, ctx.Err()
	}
	return c.fakeClient.PostReview(ctx, req)
}

// nonNil is list, or an empty list for nil: the JSON writes [] for both.
func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
