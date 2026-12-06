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
// of the one text line. With -A the rows with namespace "*" follow the same
// rule: a denied one and one unknown only because the groups are unknown
// are listed only with --show-denied, and one unknown through a request
// issue is always listed, with exit 13.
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
				if name == "all" {
					// The service account's cluster-wide row is denied and
					// oidc-external@corp's is unknown only for its groups.
					var starRows []string
					for _, r := range out.Subjects {
						if r.Namespace == "*" && r.Decision != DecisionAllowed {
							starRows = append(starRows, r.Name+" "+string(r.Decision))
						}
					}
					want := []string(nil)
					if showDenied {
						want = []string{"system:masters denied", "system:serviceaccount:team-a:ci denied", "oidc-external@corp unknown", "u-abc12 denied", "user-vwq4j denied"}
					}
					assert.Equal(t, want, starRows)
					assert.Equal(t, 0, res.ExitStatus, "a row unknown only for the groups leaves the exit code alone")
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

	t.Run("all with a request issue on a cluster-wide row", func(t *testing.T) {
		serialFanOut(t)
		// candidates: group eng, group masters, serviceaccount team-a:ci
		// (its cluster-wide review fails), user oidc-external@corp, user
		// u-abc12, user user-vwq4j
		f := whoCanFactory(sarAnswer(true, adminReason), mastersAnswer(),
			scripted{err: clierr.Retryable(clierr.CodeGeneric, "POST subjectaccessreviews: 503 Service Unavailable")}, sarAnswer(false, ""))
		res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(),
			fakeInput{strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true}, args: []string{"get", "pods"}}, nil)
		require.NoError(t, err)
		out := decodeSubjects(t, res)
		assert.Equal(t, exitUnknown, res.ExitStatus)
		sa := rowByName(t, out, "system:serviceaccount:team-a:ci")
		assert.Equal(t, "*", sa.Namespace, "listed without --show-denied")
		assert.Equal(t, DecisionUnknown, sa.Decision)
		require.NotNil(t, sa.Issue)
	})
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
