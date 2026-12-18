package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
)

func decodeSubjects(t *testing.T, res runtime.Result) subjectsResult {
	t.Helper()
	b, err := json.Marshal(res.Data)
	require.NoError(t, err)
	var out subjectsResult
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

// serialFanOut pins the fan-out to one worker so the scripted review
// answers are consumed in sorted candidate order, row by row.
func serialFanOut(t *testing.T) {
	t.Helper()
	old := fanOutLimit
	fanOutLimit = 1
	t.Cleanup(func() { fanOutLimit = old })
}

// whoCanFactory serves everything a who-can run reads from one client
// (the caller's cluster client doubles as the management client): the
// caller whoami, discovery, namespaces, the bindings of
// bindingsClient, the Rancher Users and UserAttributes the candidates
// resolve against, and the UserAttribute LIST behind knownMembers. The
// scripted answers are the SubjectAccessReviews, in row order.
func whoCanFactory(script ...scripted) *fakeFactory {
	c := bindingsClient()
	c.script = append([]scripted{{resp: whoamiResp("user-vwq4j", "system:authenticated", "system:cattle:authenticated")}}, script...)
	c.Resources = discovery()
	c.Objects = map[string]*unstructured.Unstructured{
		"team-a":       new(nsObj("team-a", nil)),
		"team-b":       new(nsObj("team-b", nil)),
		"user-vwq4j":   userObj("user-vwq4j", "admin", "Admin", "local://user-vwq4j"),
		"u-abc12":      userObj("u-abc12", "alice", "Alice", "local://u-abc12"),
		"u-abc12-attr": userAttrObj("u-abc12", "github_org://eng"),
	}
	c.Lists["namespaces||"] = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{nsObj("team-a", nil), nsObj("team-b", nil)}}
	c.Lists["namespaces||field.cattle.io/projectId=p-cvrp4"] = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{nsObj("team-a", nil), nsObj("team-b", nil)}}
	// u-def34's cache also names system:masters: the fixed row must never
	// list it, while the bound group still does.
	c.Lists["userattributes||"] = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		*userAttrObj("u-abc12", "github_org://eng"), *userAttrObj("u-def34", "github_org://eng", mastersGroup),
	}}
	return &fakeFactory{caller: c, resolve: map[string]string{"prod": "c-phmj7"}}
}

func sarAnswer(allowed bool, reason string) scripted {
	return scripted{resp: review(engine.ReviewSubjectAccess, map[string]any{"allowed": allowed, "reason": reason})}
}

// The reasons below follow the authorizer's grammar exactly as recorded
// against the oracle; system:masters is allowed with no reason at all.
const (
	adminReason = `RBAC: allowed by ClusterRoleBinding "globaladmin-user-vwq4j" of ClusterRole "cluster-admin" to User "user-vwq4j"`
	aliceReason = `RBAC: allowed by RoleBinding "team-a/rb-1" of ClusterRole "view" to User "u-abc12"`
)

// mastersAnswer is what the authorizer says about system:masters: allowed
// before RBAC is consulted, so no reason.
func mastersAnswer() scripted { return sarAnswer(true, "") }

// assertDecisionColumn asserts every rendered row's decision starts at the
// column the DECISION header does, whatever the names in between are long.
func assertDecisionColumn(t *testing.T, text string) {
	t.Helper()
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	header := -1
	for i, l := range lines {
		if strings.Contains(l, "DECISION") {
			header = i
			break
		}
	}
	require.GreaterOrEqual(t, header, 0, text)
	col := strings.Index(lines[header], "DECISION")
	widths := map[int]bool{}
	rows := 0
	for _, l := range lines[header+1:] {
		fields := strings.Fields(l)
		if len(fields) == 0 || !slices.Contains([]string{"group", "user", "serviceaccount"}, fields[0]) {
			continue
		}
		at := -1
		for _, d := range []string{"allowed", "denied", "unknown"} {
			if i := strings.Index(l, " "+d); i >= 0 && (at < 0 || i < at) {
				at = i + 1
			}
		}
		require.GreaterOrEqual(t, at, 0, l)
		assert.Equal(t, col, at, l)
		widths[len(fields[1])] = true
		rows++
	}
	assert.GreaterOrEqual(t, rows, 2, text)
	assert.Greater(t, len(widths), 1, "the rows compared must have names of different lengths")
}

func rowByName(t *testing.T, out subjectsResult, name string) subjectRow {
	t.Helper()
	for _, r := range out.Subjects {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no row named %s in %+v", name, out.Subjects)
	return subjectRow{}
}

// TestWhoCanSingleNamespaceRowsAndRollup asserts the single-namespace
// shape: one SubjectAccessReview per candidate as the caller with the
// identity table's user and groups, rows in candidate order carrying
// display name, id, groupsFrom, via and knownMembers, the rollup, exit 0,
// and denied rows left out of the JSON and the text until --show-denied.
func TestWhoCanSingleNamespaceRowsAndRollup(t *testing.T) {
	serialFanOut(t)
	// candidates in team-a, sorted: group github_org://eng, group
	// system:masters, serviceaccount team-a:ci, user u-abc12, user user-vwq4j
	f := whoCanFactory(
		sarAnswer(true, `RBAC: allowed by ClusterRoleBinding "crb-1" of ClusterRole "view" to Group "github_org://eng"`),
		mastersAnswer(),
		sarAnswer(false, ""),
		sarAnswer(true, aliceReason),
		sarAnswer(true, adminReason),
	)
	cmd := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand)
	res, err := cmd.Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)

	assert.Equal(t, 0, res.ExitStatus)
	assert.Equal(t, IdentitySAR, out.Identity)
	assert.Equal(t, SourceAuthorizer, out.ResultSource)
	assert.Equal(t, "rolebindings and clusterrolebindings on c-phmj7 (+ system:masters)", out.CandidateSource)
	assert.Equal(t, subjectsRollup{Candidates: 5, Rows: 5, Evaluated: 5, Allowed: 4, Denied: 1,
		OutsideCandidateSet: []string{"system:masters members", "non-RBAC authorizers"}}, out.Rollup)
	assert.False(t, out.DeniedListed)
	require.Len(t, out.Subjects, 4, "the denied service account is counted, not listed")

	eng := out.Subjects[0]
	assert.Equal(t, KindGroup, eng.Kind)
	assert.Equal(t, GroupsGroupOnly, eng.GroupsFrom)
	assert.Equal(t, []string{"u-abc12", "u-def34"}, eng.KnownMembers)
	assert.Equal(t, []string{"direct"}, eng.Via)
	assert.Empty(t, eng.Namespace, "a single namespace is scope, not a row field")

	masters := out.Subjects[1]
	assert.Equal(t, "system:masters", masters.Name)
	assert.Equal(t, DecisionAllowed, masters.Decision)
	assert.Equal(t, "", masters.Reason, "the privileged group is allowed without a reason")
	assert.Equal(t, []string{}, masters.Via)
	assert.Contains(t, masters.Note, "fixed candidate")
	assert.Equal(t, []string{}, masters.KnownMembers, "the fixed row never lists cached members, even when a cache names system:masters")
	assert.Equal(t, []string{"u-abc12", "u-def34"}, eng.KnownMembers, "the same cached user still counts for the bound group")

	alice := out.Subjects[2]
	assert.Equal(t, AccessSubject{Kind: KindUser, Name: "u-abc12", ID: "u-abc12", DisplayName: "Alice"},
		AccessSubject{Kind: alice.Kind, Name: alice.Name, ID: alice.ID, DisplayName: alice.DisplayName})
	assert.Equal(t, GroupsRancherUserAttribute, alice.GroupsFrom)
	assert.Equal(t, []string{"direct", "group github_org://eng"}, alice.Via, "a member of a bound group shows both sources")
	assert.Equal(t, aliceReason, alice.Reason)

	require.Len(t, f.caller.Reviews, 6, "one whoami and one SubjectAccessReview per candidate")
	for _, r := range f.caller.Reviews[1:] {
		assert.Equal(t, engine.ReviewSubjectAccess, r.Kind)
	}
	groupSpec, _, _ := unstructured.NestedMap(f.caller.Reviews[1].Object.Object, "spec")
	_, hasUser := groupSpec["user"]
	assert.False(t, hasUser, "a group is asked by groups alone")
	assert.Equal(t, []any{"github_org://eng"}, groupSpec["groups"])
	aliceSpec, _, _ := unstructured.NestedMap(f.caller.Reviews[4].Object.Object, "spec")
	assert.Equal(t, "u-abc12", aliceSpec["user"])
	assert.Equal(t, []any{"github_org://eng", "system:authenticated", "system:cattle:authenticated"}, aliceSpec["groups"])
	ra, _, _ := unstructured.NestedMap(f.caller.Reviews[4].Object.Object, "spec", "resourceAttributes")
	assert.Equal(t, "team-a", ra["namespace"])
	assert.Equal(t, "v1", ra["version"])

	assert.Contains(t, res.Warnings, groupsCacheWarning)
	assert.True(t, strings.HasPrefix(res.Text, "who can get pods in team-a on c-phmj7\n"), res.Text)
	assert.Contains(t, res.Text, "u-abc12")
	assert.Contains(t, res.Text, "known members: u-abc12, u-def34")
	assert.Contains(t, res.Text, "\n  fixed: the apiserver allows system:masters before RBAC is consulted", res.Text)
	assert.Equal(t, 1, strings.Count(res.Text, "the apiserver allows system:masters"), "the fixed candidate's note is a footnote, printed once")
	assertDecisionColumn(t, res.Text)
	assert.Contains(t, res.Text, "1 denied not shown; pass --show-denied to list them")
	assert.NotContains(t, res.Text, "system:serviceaccount:team-a:ci")
	assert.True(t, strings.HasSuffix(res.Text, "source: authorizer | identity: subjectAccessReview\n"), res.Text)

	f = whoCanFactory(
		sarAnswer(true, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(true, aliceReason), sarAnswer(true, adminReason),
	)
	res, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(),
		fakeInput{strs: map[string]string{"cluster": "prod", "namespace": "team-a"}, bools: map[string]bool{"show-denied": true}, args: []string{"get", "pods"}}, nil)
	require.NoError(t, err)
	assert.Contains(t, res.Text, "system:serviceaccount:team-a:ci")
	assert.NotContains(t, res.Text, "denied not shown")
	out = decodeSubjects(t, res)
	assert.True(t, out.DeniedListed)
	require.Len(t, out.Subjects, 5)
	sa := out.Subjects[2]
	assert.Equal(t, DecisionDenied, sa.Decision)
	assert.Equal(t, "", sa.Reason)
}

// TestWhoCanUnknownGroupsNeverDriveTheExit asserts a binding username with
// no Rancher User is asked with system:authenticated only: allowed is a
// definite answer, denied is unknown with the groups-unknown note, counted
// in groupsUnknown, folded into one text line, and exit stays 0.
func TestWhoCanUnknownGroupsNeverDriveTheExit(t *testing.T) {
	serialFanOut(t)
	// candidates in team-b, sorted: group github_org://eng, group
	// system:masters, user oidc-external@corp, user u-abc12, user user-vwq4j
	f := whoCanFactory(sarAnswer(false, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(false, ""), sarAnswer(true, adminReason))
	in := canInput(map[string]string{"namespace": "team-b"}, "get", "pods")
	in.bools = map[string]bool{"show-denied": true}
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), in, nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Equal(t, []string{"oidc-external@corp"}, out.GroupsUnknown)
	ext := rowByName(t, out, "oidc-external@corp")
	assert.Equal(t, DecisionUnknown, ext.Decision)
	assert.Equal(t, groupsUnknownNote, ext.Note)
	assert.Equal(t, GroupsAuthenticatedOnly, ext.GroupsFrom)
	assert.Empty(t, ext.ID)
	assert.Equal(t, MemberAuthorizer, ext.Source)
	assert.Equal(t, 1, out.Rollup.Unknown)
	assert.Equal(t, 1, out.Rollup.GroupsUnknown)
	assert.Equal(t, 0, out.Rollup.Issues)
	assert.Equal(t, 0, res.ExitStatus)
	assert.Contains(t, res.Text, "1 subject(s) with unknown groups could not be ruled out: oidc-external@corp")
	spec, _, _ := unstructured.NestedMap(f.caller.Reviews[3].Object.Object, "spec")
	assert.Equal(t, "oidc-external@corp", spec["user"])
	assert.Equal(t, []any{"system:authenticated"}, spec["groups"])

	f = whoCanFactory(sarAnswer(false, ""), mastersAnswer(),
		sarAnswer(true, `RBAC: allowed by RoleBinding "team-b/rb-2" of ClusterRole "view" to User "oidc-external@corp"`),
		sarAnswer(false, ""), sarAnswer(true, adminReason))
	res, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-b"}, "get", "pods"), nil)
	require.NoError(t, err)
	out = decodeSubjects(t, res)
	assert.Equal(t, DecisionAllowed, rowByName(t, out, "oidc-external@corp").Decision, "a positive answer needs no groups")
	assert.Equal(t, 0, out.Rollup.GroupsUnknown)
}

// TestWhoCanEvaluationErrorAndRequestIssueExitThirteen asserts the two
// unknowns that DO mean the answer is incomplete: an authorizer evaluation
// error (unknown, not groupsUnknown) and a request failure (a row with an
// issue, source request, resultSource mixed). Both exit 13.
func TestWhoCanEvaluationErrorAndRequestIssueExitThirteen(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(false, ""), mastersAnswer(), sarAnswer(false, ""),
		scripted{resp: review(engine.ReviewSubjectAccess, map[string]any{"allowed": false, "evaluationError": "webhook unreachable"})},
		sarAnswer(true, adminReason))
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	alice := rowByName(t, out, "u-abc12")
	assert.Equal(t, DecisionUnknown, alice.Decision)
	assert.Equal(t, "webhook unreachable", alice.EvaluationError)
	assert.Equal(t, 1, out.Rollup.Unknown)
	assert.Equal(t, 0, out.Rollup.GroupsUnknown)
	assert.Equal(t, exitUnknown, res.ExitStatus)
	assert.Contains(t, res.Text, "evaluation error: webhook unreachable")

	f = whoCanFactory(sarAnswer(false, ""), mastersAnswer(),
		scripted{err: clierr.Retryable(clierr.CodeGeneric, "POST subjectaccessreviews: 503 Service Unavailable")},
		sarAnswer(true, aliceReason), sarAnswer(true, adminReason))
	res, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.NoError(t, err)
	out = decodeSubjects(t, res)
	sa := rowByName(t, out, "system:serviceaccount:team-a:ci")
	assert.Equal(t, MemberRequest, sa.Source)
	assert.Equal(t, DecisionUnknown, sa.Decision)
	require.NotNil(t, sa.Issue)
	assert.True(t, sa.Issue.Retryable)
	assert.Equal(t, GroupsServiceAccountIdentity, sa.GroupsFrom, "the identity was known; the review failed")
	assert.Equal(t, 1, out.Rollup.Issues)
	assert.Equal(t, 4, out.Rollup.Evaluated)
	assert.Equal(t, SourceMixed, out.ResultSource)
	assert.Equal(t, exitUnknown, res.ExitStatus)
}

// TestWhoCanAllowedWithEvaluationErrorWarnsAndKeepsRows asserts an allowed
// answer that also carries an evaluation error stays allowed (the decision
// mapping), exits 0, and gives one warning that names the subject and where
// it was asked: "cluster-wide" for the row with namespace "*", the namespace
// for the others. A cluster-wide answer with an evaluation error does not
// end the subject's questions: the subject is also asked in the namespaces
// of its RoleBindings.
func TestWhoCanAllowedWithEvaluationErrorWarnsAndKeepsRows(t *testing.T) {
	serialFanOut(t)
	aliceClusterReason := `RBAC: allowed by ClusterRoleBinding "crb-1" of ClusterRole "view" to User "u-abc12"`
	cwErr := scripted{resp: review(engine.ReviewSubjectAccess, map[string]any{"allowed": true, "reason": aliceClusterReason, "evaluationError": "webhook slow"})}
	rbErr := scripted{resp: review(engine.ReviewSubjectAccess, map[string]any{"allowed": true, "reason": aliceReason, "evaluationError": "webhook slow"})}
	// The cluster-wide reviews in candidate order (group eng, group
	// masters, serviceaccount team-a:ci, user oidc-external@corp, user
	// u-abc12, user user-vwq4j), then the RoleBinding namespaces of each
	// subject they do not allow with no evaluation error: the service
	// account in team-a, oidc-external@corp in team-b, u-abc12 in team-a.
	f := whoCanFactory(
		sarAnswer(false, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(false, ""), cwErr, sarAnswer(true, adminReason),
		sarAnswer(false, ""), sarAnswer(false, ""), rbErr,
	)
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-cvrp4", "Team"), canInput(map[string]string{"project": "p-cvrp4"}, "get", "pods"), nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Equal(t, 0, res.ExitStatus)
	var alice []subjectRow
	for _, r := range out.Subjects {
		if r.Name == "u-abc12" {
			alice = append(alice, r)
		}
	}
	require.Len(t, alice, 2, "the cluster-wide row and the row of the RoleBinding's namespace")
	for i, ns := range []string{"*", "team-a"} {
		assert.Equal(t, ns, alice[i].Namespace)
		assert.Equal(t, DecisionAllowed, alice[i].Decision, ns)
		assert.Equal(t, "webhook slow", alice[i].EvaluationError, ns)
	}
	assert.Equal(t, out.Rollup.GroupsUnknown, out.Rollup.Unknown, "the error on an allowed row is not an unknown row")
	assert.Contains(t, res.Warnings, "the authorizer reported an evaluation error for u-abc12 cluster-wide: webhook slow")
	assert.Contains(t, res.Warnings, "the authorizer reported an evaluation error for u-abc12 in team-a: webhook slow")
	assert.Contains(t, res.Text, "evaluation error: webhook slow")
	require.Len(t, f.caller.Reviews, 10, "whoami, six cluster-wide reviews and three namespace reviews")
}

// TestWhoCanIdentityReadFailureIsTheRowsIssue asserts a management-plane
// read failure private to a candidate (its User GET) is that row's issue:
// no review is posted for it, the row is unknown with source request and
// no groupsFrom, and the other candidates are answered.
func TestWhoCanIdentityReadFailureIsTheRowsIssue(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(false, ""), mastersAnswer(), sarAnswer(false, ""))
	local := &fakeClient{GetErr: clierr.Retryable(clierr.CodeGeneric, "GET users: 503 Service Unavailable")}
	res, err := NewWhoCan(f, attrRootsFor(local), local).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	require.Len(t, f.caller.Reviews, 4, "whoami plus one review per candidate whose identity resolved")
	for _, name := range []string{"u-abc12", "user-vwq4j"} {
		row := rowByName(t, out, name)
		assert.Equal(t, MemberRequest, row.Source, name)
		assert.Equal(t, DecisionUnknown, row.Decision, name)
		require.NotNil(t, row.Issue, name)
		assert.Contains(t, row.Issue.Message, "503 Service Unavailable")
		assert.Empty(t, row.GroupsFrom, name)
	}
	assert.Equal(t, 2, out.Rollup.Issues)
	assert.Equal(t, 3, out.Rollup.Evaluated)
	assert.Equal(t, exitUnknown, res.ExitStatus)
	assert.Contains(t, res.Warnings, groupsCacheWarning, "a bound group is a candidate")
	for _, w := range res.Warnings {
		assert.False(t, strings.HasPrefix(w, "group members not expanded"), "the management LIST succeeded (empty): %s", w)
	}
}

// TestWhoCanRefusedUserAttributeAsksWithTheSystemGroups asserts a
// Rancher-user candidate whose UserAttribute steve refuses is still asked
// about, with the two system groups: a denied answer is unknown with the
// note "groups unknown", the row has no issue, the run gives one warning
// for all such users, and the exit stays 0.
func TestWhoCanRefusedUserAttributeAsksWithTheSystemGroups(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(false, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(true, aliceReason), sarAnswer(false, ""))
	f.caller.AttrRefusal = attrNoRight
	in := canInput(map[string]string{"namespace": "team-a"}, "get", "pods")
	in.bools = map[string]bool{"show-denied": true}
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), in, nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Equal(t, []string{"user-vwq4j"}, out.GroupsUnknown)
	alice := rowByName(t, out, "u-abc12")
	assert.Equal(t, MemberAuthorizer, alice.Source)
	assert.Equal(t, DecisionAllowed, alice.Decision, "an allowed answer stands")
	assert.Nil(t, alice.Issue)
	admin := rowByName(t, out, "user-vwq4j")
	assert.Equal(t, MemberAuthorizer, admin.Source)
	assert.Equal(t, DecisionUnknown, admin.Decision)
	assert.Equal(t, groupsUnknownNote, admin.Note)
	assert.Nil(t, admin.Issue)
	assert.Equal(t, GroupsRancherUserAttribute, admin.GroupsFrom)
	assert.Equal(t, "Admin", admin.DisplayName, "the user was read")
	require.Len(t, f.caller.Reviews, 6, "whoami plus one review per candidate")
	for _, req := range f.caller.Reviews[4:] {
		groups, _, _ := unstructured.NestedStringSlice(req.Object.Object, "spec", "groups")
		assert.Equal(t, []string{"system:authenticated", "system:cattle:authenticated"}, groups)
	}
	assert.Contains(t, res.Warnings, unreadGroupsWarning(2,
		"you cannot read userattributes (GET /v1/management.cattle.io.userattributes/u-abc12 answered 404); Rancher's API shows you no userattributes type"+userAttributesRemedyText))
	assert.Zero(t, out.Rollup.Issues)
	assert.Equal(t, 1, out.Rollup.GroupsUnknown)
	assert.Equal(t, 0, res.ExitStatus)
	assert.Contains(t, res.Text, "1 subject(s) with unknown groups could not be ruled out: user-vwq4j")
}

// TestWhoCanGroupMembersFailureIsAWarning asserts a failed UserAttribute
// LIST leaves every row and the exit code alone and adds one warning.
func TestWhoCanGroupMembersFailureIsAWarning(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(true, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(true, aliceReason), sarAnswer(true, adminReason))
	local := &fakeClient{Objects: f.caller.Objects, ListErr: clierr.New(clierr.CodeRBAC, "userattributes is forbidden")}
	res, err := NewWhoCan(f, attrRootsFor(local), local).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Equal(t, 0, res.ExitStatus)
	assert.Equal(t, []string{}, rowByName(t, out, "github_org://eng").KnownMembers)
	assert.Equal(t, []string{"direct"}, rowByName(t, out, "u-abc12").Via)
	assert.Contains(t, res.Warnings, "group members not expanded: you cannot list userattributes (GET /v1/management.cattle.io.userattributes answered 403)"+userAttributesRemedyText)
}

// TestWhoCanGroupMembersFollowWhatTheCallerMayList asserts the group rows'
// knownMembers follow the caller's right on userattributes: a missing type is
// a warning with its cause, get without list is a warning that the
// collection may leave items out and claims no members, get and list expands
// them. The rows and the exit code do not change.
func TestWhoCanGroupMembersFollowWhatTheCallerMayList(t *testing.T) {
	tests := []struct {
		name    string
		refusal userAttributeRefusal
		warning string
		members []string
	}{
		{name: "no right", refusal: attrNoRight, members: []string{},
			warning: "group members not expanded: you cannot list userattributes (GET /v1/management.cattle.io.userattributes answered 404); Rancher's API shows you no userattributes type" + userAttributesRemedyText},
		{name: "get only", refusal: attrGetOnly, members: []string{},
			warning: "group members not expanded: you cannot list every userattribute (a SelfSubjectAccessReview for list on userattributes.management.cattle.io answered denied); GET /v1/management.cattle.io.userattributes may leave items out" + userAttributesRemedyText},
		{name: "get and list", refusal: attrServed, members: []string{"u-abc12", "u-def34"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			serialFanOut(t)
			f := whoCanFactory(sarAnswer(true, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(true, aliceReason), sarAnswer(true, adminReason))
			f.caller.AttrRefusal = tc.refusal
			f.caller.Objects["u-abc12-attr"] = userAttrObj("u-abc12", "github_org://eng")
			res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
			require.NoError(t, err)
			out := decodeSubjects(t, res)
			assert.Equal(t, tc.members, rowByName(t, out, "github_org://eng").KnownMembers)
			if tc.warning == "" {
				for _, w := range res.Warnings {
					assert.False(t, strings.HasPrefix(w, "group members not expanded"), w)
				}
				return
			}
			assert.Contains(t, res.Warnings, tc.warning)
		})
	}
}

// TestWhoCanNoBoundGroupSkipsTheMembershipCache asserts that when no
// binding names a group (users and the fixed system:masters row only), the
// management UserAttribute LIST is not made and neither membership warning
// is raised, even though that LIST would fail.
func TestWhoCanNoBoundGroupSkipsTheMembershipCache(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(true, ""), sarAnswer(true, `RBAC: allowed by ClusterRoleBinding "system:kube-scheduler" of ClusterRole "system:kube-scheduler" to User "system:kube-scheduler"`))
	f.caller.Lists["clusterrolebindings||"] = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		bindingObj("ClusterRoleBinding", "", "system:kube-scheduler", rbacSubject("User", "system:kube-scheduler", "")),
	}}
	f.caller.Lists["rolebindings|team-a|"] = &unstructured.UnstructuredList{}
	local := &fakeClient{ListErr: clierr.New(clierr.CodeRBAC, "userattributes is forbidden")}
	res, err := NewWhoCan(f, attrRootsFor(local), local).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Empty(t, local.AttrPaths, "no group is bound: no UserAttribute request")
	assert.Equal(t, 2, out.Rollup.Candidates, "system:masters and the scheduler")
	assert.Empty(t, res.Warnings, "no bound group: no membership LIST, no cache warning")
	assert.Equal(t, 0, res.ExitStatus)
}

// TestWhoCanKubernetesGroupSkipsTheMembershipCache asserts a binding that
// names one of Kubernetes' own system: groups is answered like any other
// candidate while costing no membership request: Rancher caches the
// principals of identity-provider groups only, so such a row can carry no
// members and its absence is not a degradation.
func TestWhoCanKubernetesGroupSkipsTheMembershipCache(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(true, ""), sarAnswer(true, `RBAC: allowed by ClusterRoleBinding "authenticated-view" of ClusterRole "view" to Group "system:authenticated"`))
	f.caller.Lists["clusterrolebindings||"] = &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		bindingObj("ClusterRoleBinding", "", "authenticated-view", rbacSubject("Group", "system:authenticated", "")),
	}}
	f.caller.Lists["rolebindings|team-a|"] = &unstructured.UnstructuredList{}
	local := &fakeClient{ListErr: clierr.New(clierr.CodeRBAC, "userattributes is forbidden")}
	res, err := NewWhoCan(f, attrRootsFor(local), local).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Equal(t, 2, out.Rollup.Candidates, "system:masters and the authenticated group")
	row := rowByName(t, out, "system:authenticated")
	assert.Equal(t, DecisionAllowed, row.Decision, "the group still gets its own decision")
	assert.Equal(t, []string{}, row.KnownMembers, "Rancher caches no members for a Kubernetes group")
	assert.Empty(t, res.Warnings, "no identity-provider group: no membership LIST, no cache warning")
	assert.Equal(t, 0, res.ExitStatus)
}

// clusterWideReason names a ClusterRoleBinding no namespace review names:
// the row that carries it carries the cluster-wide review's reason.
const clusterWideReason = `RBAC: allowed by ClusterRoleBinding "cluster-admins" of ClusterRole "cluster-admin" to User "user-vwq4j"`

// TestWhoCanProjectAsksClusterWideThenTheRoleBindingNamespaces asserts the
// several-namespace shape with --project: every subject is asked the
// cluster-wide question first (a review with no namespace and the same user
// and groups), on a row with namespace "*" and that review's reason, the
// fixed system:masters row included. A subject it allows is asked nothing
// more; any other subject is asked in each project namespace where a
// RoleBinding names it, one row per namespace in namespace order, and in no
// other namespace. The rollup counts every row. The denied rows, and the
// rows unknown only because the groups are unknown, are listed with
// --show-denied only; data.groupsUnknown names such a subject once either
// way. --project is typed as the display name; the scope and the text name
// the project's id.
func TestWhoCanProjectAsksClusterWideThenTheRoleBindingNamespaces(t *testing.T) {
	// The cluster-wide reviews in candidate order (group eng, group
	// masters, serviceaccount team-a:ci, user oidc-external@corp, user
	// u-abc12, user user-vwq4j), then the RoleBinding namespaces of each
	// subject they do not allow: the service account in team-a,
	// oidc-external@corp in team-b, u-abc12 in team-a.
	script := []scripted{
		sarAnswer(false, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(false, ""), sarAnswer(false, ""), sarAnswer(true, clusterWideReason),
		sarAnswer(false, ""), sarAnswer(false, ""), sarAnswer(true, aliceReason),
	}
	for _, showDenied := range []bool{false, true} {
		t.Run(fmt.Sprintf("show-denied %v", showDenied), func(t *testing.T) {
			serialFanOut(t)
			f := whoCanFactory(script...)
			in := canInput(map[string]string{"project": "Team"}, "get", "pods")
			in.bools = map[string]bool{"show-denied": showDenied}
			res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-cvrp4", "Team"), in, nil)
			require.NoError(t, err)
			out := decodeSubjects(t, res)
			assert.Equal(t, subjectsRollup{Candidates: 6, Rows: 9, Evaluated: 9, Allowed: 3, Denied: 4, Unknown: 2, GroupsUnknown: 2,
				OutsideCandidateSet: []string{"system:masters members", "non-RBAC authorizers"}}, out.Rollup)
			assert.Equal(t, 0, res.ExitStatus)
			assert.Equal(t, map[string]any{"cluster": "c-phmj7", "project": "p-cvrp4", "namespaces": []any{"team-a", "team-b"}}, scopeJSON(t, out.Scope))

			var names []string
			for _, r := range out.Subjects {
				names = append(names, r.Name+"@"+r.Namespace+" "+string(r.Decision))
			}
			want := []string{
				"system:masters@* allowed",
				"u-abc12@team-a allowed",
				"user-vwq4j@* allowed",
			}
			if showDenied {
				want = []string{
					"github_org://eng@* denied",
					"system:masters@* allowed",
					"system:serviceaccount:team-a:ci@* denied", "system:serviceaccount:team-a:ci@team-a denied",
					"oidc-external@corp@* unknown", "oidc-external@corp@team-b unknown",
					"u-abc12@* denied", "u-abc12@team-a allowed",
					"user-vwq4j@* allowed",
				}
			}
			assert.Equal(t, want, names)
			assert.Equal(t, showDenied, out.DeniedListed)
			assert.Equal(t, []string{"oidc-external@corp"}, out.GroupsUnknown, "listed once, with --show-denied or without")
			assert.Equal(t, clusterWideReason, rowByName(t, out, "user-vwq4j").Reason, "the row carries the cluster-wide review's reason")
			assert.Equal(t, "", rowByName(t, out, "system:masters").Reason)
			require.Len(t, f.caller.Reviews, 10, "whoami, one cluster-wide review per candidate, and one review per RoleBinding namespace of the subjects not allowed")
			for i := 1; i <= 6; i++ {
				ra, _, _ := unstructured.NestedMap(f.caller.Reviews[i].Object.Object, "spec", "resourceAttributes")
				assert.NotContains(t, ra, "namespace", "the cluster-wide question has no namespace")
			}
			for i, ns := range map[int]string{7: "team-a", 8: "team-b", 9: "team-a"} {
				ra, _, _ := unstructured.NestedMap(f.caller.Reviews[i].Object.Object, "spec", "resourceAttributes")
				assert.Equal(t, ns, ra["namespace"], i)
			}
			assertSameQuestionWithoutNamespace(t, f.caller.Reviews[7], f.caller.Reviews[3])
			assertSameQuestionWithoutNamespace(t, f.caller.Reviews[9], f.caller.Reviews[5])
			assert.True(t, strings.HasPrefix(res.Text, "who can get pods in project p-cvrp4 on c-phmj7\n  note: "+projectNote()+"\n"), res.Text)
			assert.Equal(t, projectNote(), out.Note, "data.note says what --project asked")
			assert.Contains(t, res.Text, "NAMESPACE")
			assert.Contains(t, res.Text, "1 subject(s) with unknown groups could not be ruled out: oidc-external@corp", "one name per subject, not per namespace")
			assertDecisionColumn(t, res.Text)
		})
	}
}

// TestWhoCanAllNamespacesAndEmptyProject asserts -A marks the scope and
// sends no namespace LIST, and that an empty project evaluates nothing: no
// binding is read, no review is posted, exit 0 with resultSource
// scopeDiscovery, and no note about what --project asks.
func TestWhoCanAllNamespacesAndEmptyProject(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(false, ""))
	f.caller.ListErrFor = map[string]error{"namespaces||": clierr.New(clierr.CodeRBAC, "namespaces is forbidden")}
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(),
		fakeInput{strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true, "show-denied": true}, args: []string{"get", "pods"}}, nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Equal(t, map[string]any{"cluster": "c-phmj7", "allNamespaces": true}, scopeJSON(t, out.Scope))
	assert.Equal(t, 9, out.Rollup.Rows, "six cluster-wide rows and the three RoleBinding namespaces of the subjects")
	assert.Equal(t, "*", out.Subjects[0].Namespace)

	f = whoCanFactory()
	res, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-empty", "Empty"), canInput(map[string]string{"project": "p-empty"}, "get", "pods"), nil)
	require.NoError(t, err)
	out = decodeSubjects(t, res)
	assert.Equal(t, 0, res.ExitStatus)
	assert.Empty(t, out.Subjects)
	assert.Equal(t, SourceScopeDiscovery, out.ResultSource)
	assert.Equal(t, 0, out.Rollup.Candidates)
	assert.Equal(t, "project p-empty has no namespaces on cluster c-phmj7", out.Note)
	assert.NotContains(t, res.Text, projectNote(), "a project with no namespaces asks nothing")
	require.Len(t, f.caller.Reviews, 1, "the caller whoami only")
}

// TestWhoCanOneNamespaceAsksNoClusterWideQuestion asserts -n asks each
// subject in that namespace only, and its rows have no namespace: a single
// namespace is the scope, not a row field.
func TestWhoCanOneNamespaceAsksNoClusterWideQuestion(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(true, adminReason))
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Len(t, f.caller.Reviews, 1+out.Rollup.Rows, "no cluster-wide review for one namespace")
	for _, r := range out.Subjects {
		assert.Equal(t, "", r.Namespace, r.Name)
	}
}

// TestWhoCanClusterScopeAndNonResource asserts a cluster-scoped resource
// and a non-resource URL ask with no namespace, every RoleBinding subject
// still a candidate, and the non-resource spec shape.
func TestWhoCanClusterScopeAndNonResource(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(false, ""))
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(),
		canInput(map[string]string{"non-resource-url": "/healthz"}, "post"), nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Equal(t, 6, out.Rollup.Candidates, "cluster-wide RoleBindings included")
	assert.Equal(t, "/healthz", out.Question.NonResourceURL)
	assert.True(t, strings.HasPrefix(res.Text, "who can post /healthz on c-phmj7\n"), res.Text)
	spec, _, _ := unstructured.NestedMap(f.caller.Reviews[1].Object.Object, "spec")
	_, hasResource := spec["resourceAttributes"]
	assert.False(t, hasResource)
	nra, _ := spec["nonResourceAttributes"].(map[string]any)
	assert.Equal(t, "post", nra["verb"])
	assert.Equal(t, "/healthz", nra["path"])

	f = whoCanFactory(sarAnswer(false, ""))
	res, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(nil, "list", "pods"), nil)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(res.Text, "who can list pods cluster-wide on c-phmj7\n"), res.Text)
	assert.NotContains(t, res.Text, "all namespaces")
	ra, _, _ := unstructured.NestedMap(f.caller.Reviews[1].Object.Object, "spec", "resourceAttributes")
	_, hasNamespace := ra["namespace"]
	assert.False(t, hasNamespace, "a verb without a namespace asks cluster-wide")
}

// TestWhoCanRefusals asserts the refusals: a binding LIST the caller may
// not make, a SubjectAccessReview the authorizer refuses (a Status 403),
// a RoleBinding LIST refused under -A, a caller without cluster access,
// and --as.
func TestWhoCanRefusals(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory()
	f.caller.ListErr = clierr.New(clierr.CodeRBAC, "clusterrolebindings.rbac.authorization.k8s.io is forbidden")
	_, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.ErrorContains(t, err, "who-can needs list on rolebindings and clusterrolebindings on cluster c-phmj7")

	f = whoCanFactory(scripted{resp: http403(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"subjectaccessreviews.authorization.k8s.io is forbidden","reason":"Forbidden","code":403}`)})
	_, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.ErrorContains(t, err, "you lack create subjectaccessreviews there; the answer cannot be computed without it")
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeRBAC, ce.Code)
	assert.Equal(t, clierr.Rancher+" get globalroles", ce.Hint)
	require.Len(t, f.caller.Reviews, 2, "the first refused review ends the fan-out")

	f = whoCanFactory()
	f.caller.script = []scripted{{resp: http403("")}}
	_, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a"}, "get", "pods"), nil)
	require.ErrorContains(t, err, "you have no access to cluster c-phmj7")

	f = whoCanFactory()
	f.caller.ListErrFor = map[string]error{"rolebindings||": clierr.New(clierr.CodeRBAC, "rolebindings.rbac.authorization.k8s.io is forbidden")}
	_, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(),
		fakeInput{strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true}, args: []string{"get", "pods"}}, nil)
	require.ErrorContains(t, err, "who-can needs list on rolebindings and clusterrolebindings on cluster c-phmj7",
		"-A takes its namespaces from the RoleBindings: a refused list is the error, never a shorter list")
	ce, ok = errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeRBAC, ce.Code)
	require.Len(t, f.caller.Reviews, 1, "no SubjectAccessReview after your identity review")

	f = whoCanFactory()
	_, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"namespace": "team-a", "as": "alice"}, "get", "pods"), nil)
	require.ErrorContains(t, err, "who-can takes no --as")
	assert.Empty(t, f.caller.Reviews, "validation fires before any request")
}

// TestWhoCanValidation asserts the shared question rules and the who-can
// specific ones: a named object of a namespaced resource needs a
// namespace (the message names all three selectors), a cluster-scoped
// resource rejects every selector, and at most one selector is accepted.
func TestWhoCanValidation(t *testing.T) {
	serialFanOut(t)
	cases := []struct {
		name string
		in   fakeInput
		want string
	}{
		{"needs namespace", canInput(nil, "get", "pods/web"), "get pods/web needs a namespace: a named object is in one namespace; add -n, --project, or --all-namespaces"},
		{"cluster scoped with -n", canInput(map[string]string{"namespace": "team-a"}, "get", "nodes"), "cluster-scoped"},
		{"two selectors", fakeInput{strs: map[string]string{"cluster": "prod", "namespace": "team-a"}, bools: map[string]bool{"all-namespaces": true}, args: []string{"get", "pods"}}, "at most one of"},
		{"http verb grammar", canInput(map[string]string{"non-resource-url": "/healthz"}, "create"), "HTTP verb"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := whoCanFactory()
			_, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), c.in, nil)
			require.ErrorContains(t, err, c.want)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
		})
	}
}

// TestWhoCanIncompleteDiscoveryWarns asserts the resolver's caveat reaches
// who-can: ahead of the candidate warnings on an evaluated answer, and on
// the verified-empty project answer, which asks no authorizer at all.
func TestWhoCanIncompleteDiscoveryWarns(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(true, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(true, aliceReason), sarAnswer(true, adminReason))
	f.caller.ResourcesErr = incompleteFor("dead.example")
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(),
		canInput(map[string]string{"namespace": "team-a"}, "get", "deployments"), nil)
	require.NoError(t, err)
	assert.Equal(t, "apps", decodeSubjects(t, res).Question.Group)
	require.NotEmpty(t, res.Warnings)
	assert.Contains(t, res.Warnings[0], "discovery for API group(s) dead.example failed",
		"the caveat about the question itself comes before the candidate warnings")

	f = whoCanFactory()
	f.caller.ResourcesErr = incompleteFor("dead.example")
	res, err = NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-empty", "Empty"),
		canInput(map[string]string{"project": "p-empty"}, "get", "deployments"), nil)
	require.NoError(t, err)
	assert.Equal(t, SourceScopeDiscovery, decodeSubjects(t, res).ResultSource)
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "discovery for API group(s) dead.example failed")
}

// TestWhoCanBudgetCoversProjectRead asserts --timeout is already running
// when the project is read: a lookup that waits for its context ends as
// the staged time limit error, before any candidate is read or question asked.
func TestWhoCanBudgetCoversProjectRead(t *testing.T) {
	t.Parallel()
	f := whoCanFactory()
	_, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(blockingProjectContext(t), canInput(map[string]string{"project": "Team", flagTimeout: "20ms"}, "get", "pods"), nil)
	require.ErrorContains(t, err, "the time limit of 20ms ran out during project resolution; the reviews had not started; raise --timeout, or ask in fewer namespaces with -n")
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.False(t, ce.Retryable)
	assert.Len(t, f.caller.Reviews, 1, "the preflight ran; no question was asked")
}

// TestWhoCanDescriptor asserts the descriptor contract: read-only,
// network, auth, exit set {0, 13}, text shape, no --as or --type, and a
// boolean --show-denied.
func TestWhoCanDescriptor(t *testing.T) {
	t.Parallel()
	d := NewWhoCan(nil, nil, nil).Describe()
	assert.Equal(t, "access who-can", d.Name)
	assert.Equal(t, runtime.ReadOnly, d.CommandType)
	assert.Equal(t, runtime.ServerAccessRead, d.EffectiveServerAccess())
	assert.True(t, d.Auth)
	assert.Equal(t, []int{0, 13}, d.SuccessExitCodes)
	assert.Equal(t, runtime.ShapeText, d.Shape)
	assert.Contains(t, d.Desc, "Exit 13 when a row has a request issue or is unknown because the authorizer returned an evaluation error",
		"the published exit rule names exactly the rows that exit 13")
	assert.Contains(t, d.Desc, "an allowed answer with an evaluation error stays allowed and warns")
	names := map[string]string{}
	for _, f := range d.Flags {
		names[f.Name] = f.Type
	}
	assert.Equal(t, "bool", names["show-denied"])
	assert.Equal(t, "bool", names["all-namespaces"])
	_, hasAs := names["as"]
	assert.False(t, hasAs)
	_, hasType := names["type"]
	assert.False(t, hasType)
}

// boundTo builds a RoleBinding (namespace set) or a ClusterRoleBinding
// (namespace empty) to the role roleKind/role with the given subjects.
func boundTo(namespace, name, roleKind, role string, subjects ...map[string]any) unstructured.Unstructured {
	b := bindingObj("RoleBinding", namespace, name, subjects...)
	if namespace == "" {
		b = bindingObj("ClusterRoleBinding", "", name, subjects...)
	}
	b.Object["roleRef"] = map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": roleKind, "name": role}
	return b
}

// rbacModel answers a SubjectAccessReview the way the Kubernetes RBAC
// authorizer does, written here apart from the code under test: the
// system:masters group is allowed before RBAC; a ClusterRoleBinding grants
// in every namespace and in the review with no namespace; a RoleBinding
// grants in its own namespace only; a binding grants when its role is one
// of grants and one of its subjects applies to the review's user and
// groups (a User by its name, a Group by one of the groups, a
// ServiceAccount by its user name, with the RoleBinding's namespace when
// the subject has none). evalErr adds an evaluation error to the answer of
// a review, named as reviewKey names it.
type rbacModel struct {
	bindings []unstructured.Unstructured
	grants   []string
	evalErr  map[string]string
}

func (m rbacModel) allows(user string, groups []string, namespace string) bool {
	if slices.Contains(groups, mastersGroup) {
		return true
	}
	for _, b := range m.bindings {
		bindingNamespace := b.GetNamespace()
		if bindingNamespace != "" && bindingNamespace != namespace {
			continue
		}
		role, _, _ := unstructured.NestedString(b.Object, "roleRef", "name")
		if !slices.Contains(m.grants, role) {
			continue
		}
		subjects, _, _ := unstructured.NestedSlice(b.Object, "subjects")
		for _, s := range subjects {
			sub, _ := s.(map[string]any)
			kind, _ := sub["kind"].(string)
			name, _ := sub["name"].(string)
			ns, _ := sub["namespace"].(string)
			switch kind {
			case "User":
				if user == name {
					return true
				}
			case "Group":
				if slices.Contains(groups, name) {
					return true
				}
			case "ServiceAccount":
				if ns == "" {
					ns = bindingNamespace
				}
				if ns != "" && user == serviceAccountPrefix+ns+":"+name {
					return true
				}
			}
		}
	}
	return false
}

// answer is the fake client's Answer: your identity review, then
// each SubjectAccessReview by the model.
func (m rbacModel) answer(req engine.ReviewRequest) (engine.ReviewResponse, error) {
	if req.Kind != engine.ReviewSubjectAccess {
		return whoamiResp("user-vwq4j", "system:authenticated", "system:cattle:authenticated"), nil
	}
	user, groups, namespace := reviewIdentity(req)
	status := map[string]any{"allowed": m.allows(user, groups, namespace)}
	if e := m.evalErr[reviewKey(req)]; e != "" {
		status["evaluationError"] = e
	}
	return review(engine.ReviewSubjectAccess, status), nil
}

// reviewIdentity reads the user, the groups and the namespace a
// SubjectAccessReview asks about.
func reviewIdentity(req engine.ReviewRequest) (user string, groups []string, namespace string) {
	user, _, _ = unstructured.NestedString(req.Object.Object, "spec", "user")
	groups, _, _ = unstructured.NestedStringSlice(req.Object.Object, "spec", "groups")
	namespace, _, _ = unstructured.NestedString(req.Object.Object, "spec", "resourceAttributes", "namespace")
	return user, groups, namespace
}

// reviewKey names a SubjectAccessReview as "<user>@<namespace>", or
// "<group>@<namespace>" for a review about a group, which carries that
// group and no user; the namespace is empty for the cluster-wide question.
func reviewKey(req engine.ReviewRequest) string {
	user, groups, namespace := reviewIdentity(req)
	if user == "" && len(groups) > 0 {
		user = groups[0]
	}
	return user + "@" + namespace
}

// allNamespacesShapes are the binding shapes and subject kinds every one of
// which has a row of TestWhoCanAllNamespacesAsksWhereARoleBindingNamesTheSubject.
var allNamespacesShapes = []string{
	"a ClusterRoleBinding that allows",
	"a RoleBinding to a Role",
	"a RoleBinding to a ClusterRole in two namespaces",
	"a RoleBinding naming several subjects",
	"two RoleBindings in one namespace naming one subject",
	"a RoleBinding naming only a group the user is in",
	"a RoleBinding to an aggregating ClusterRole",
	"a ClusterRoleBinding and a RoleBinding naming the same subject",
	"a RoleBinding in a namespace no other row uses",
	"a ClusterRoleBinding that grants nothing names two subjects, and a RoleBinding in another namespace names one of them",
	"a RoleBinding names a ServiceAccount, and a ClusterRoleBinding names the User with its user name",
	"a RoleBinding naming a ServiceAccount of another namespace",
	"a RoleBinding names a User, and a ClusterRoleBinding names the ServiceAccount with that user name",
	"a cluster-wide answer allowed with an evaluation error",
	"the RoleBindings in one namespace",
	"subject: a Rancher user",
	"subject: a User subject with no Rancher User",
	"subject: a user Rancher refuses to get",
	"subject: a user whose get fails",
	"subject: an identity-provider group",
	"subject: a system: group",
	"subject: a ServiceAccount named with its namespace",
	"subject: a ServiceAccount named without a namespace",
	"subject: a User named system:serviceaccount:<namespace>:<name>",
	"subject: system:masters",
}

// TestWhoCanAllNamespacesAsksWhereARoleBindingNamesTheSubject asserts, for
// every binding shape and subject kind, that -A asks each subject the
// cluster-wide question once and, unless it allows with no evaluation
// error, in exactly the namespaces where a RoleBinding names the subject
// itself, once per namespace; that no review carries the namespace "*";
// that the run sends no namespace LIST (it fails here); and the rows, in
// order, with their namespace and decision. Each row's client answers by
// rbacModel. Every row runs with --project too, on a project that leaves
// out team-b (projectLeavesOut): a RoleBinding there names no candidate and
// adds no namespace, and a row with one states the reviews, rows and
// warnings of the --project run. Over every candidate and every namespace
// of the row in the scope, the test
// asserts that each answer the model allows is on some row: the subject's
// row in that namespace, its row with namespace "*", or the row of a group
// of the subject that a RoleBinding names in that namespace, with the user
// among the group's knownMembers when Rancher has cached it. That proves no
// grant that a review of every subject in every namespace would find is
// missing from the answer. It does not prove that a grant through a system:
// group or to a ServiceAccount is shown under the member's name; it never is.
func TestWhoCanAllNamespacesAsksWhereARoleBindingNamesTheSubject(t *testing.T) {
	const projectLeavesOut = "team-b"
	projectNamespaces := []string{"far-away", "team-a", "team-c", "team-z"}
	user := func(name string) map[string]any { return rbacSubject("User", name, "") }
	group := func(name string) map[string]any { return rbacSubject("Group", name, "") }
	sa := func(name, namespace string) map[string]any { return rbacSubject("ServiceAccount", name, namespace) }
	alice := map[string]*unstructured.Unstructured{
		"u-abc12":      userObj("u-abc12", "alice", "Alice", "local://u-abc12"),
		"u-abc12-attr": userAttrObj("u-abc12", "github_org://eng"),
	}
	cases := []struct {
		name     string
		covers   []string
		crbs     []unstructured.Unstructured
		rbs      []unstructured.Unstructured
		grants   []string
		evalErr  map[string]string
		objects  map[string]*unstructured.Unstructured
		getErr   map[string]error
		cached   []unstructured.Unstructured
		reviews  []string
		rows     []string
		members  map[string][]string
		warnings []string
		exit     int
		// The reviews, rows and warnings of the --project run, for a row
		// with a RoleBinding in projectLeavesOut; any other row has those
		// of the -A run.
		projectReviews  []string
		projectRows     []string
		projectWarnings []string
	}{
		{
			name:    "a ClusterRoleBinding allows",
			covers:  []string{"a ClusterRoleBinding that allows", "subject: a Rancher user", "subject: system:masters"},
			crbs:    []unstructured.Unstructured{boundTo("", "crb-admin", "ClusterRole", "admin", user("u-abc12"))},
			grants:  []string{"admin"},
			objects: alice,
			reviews: []string{"u-abc12@"},
			rows:    []string{"user u-abc12 * allowed"},
		},
		{
			name:    "a RoleBinding to a Role, and no RoleBinding in another namespace",
			covers:  []string{"a RoleBinding to a Role", "the RoleBindings in one namespace", "subject: a User subject with no Rancher User"},
			rbs:     []unstructured.Unstructured{boundTo("team-a", "rb-pods", "Role", "pod-reader", user("oidc-external@corp"))},
			grants:  []string{"pod-reader"},
			reviews: []string{"oidc-external@corp@", "oidc-external@corp@team-a"},
			rows:    []string{"user oidc-external@corp * unknown", "user oidc-external@corp team-a allowed"},
		},
		{
			name:   "a RoleBinding to a ClusterRole in two namespaces",
			covers: []string{"a RoleBinding to a ClusterRole in two namespaces", "subject: an identity-provider group"},
			rbs: []unstructured.Unstructured{
				boundTo("team-a", "rb-view", "ClusterRole", "view", group("github_org://eng")),
				boundTo("team-b", "rb-view", "ClusterRole", "view", group("github_org://eng")),
			},
			grants:         []string{"view"},
			reviews:        []string{"github_org://eng@", "github_org://eng@team-a", "github_org://eng@team-b"},
			rows:           []string{"group github_org://eng * denied", "group github_org://eng team-a allowed", "group github_org://eng team-b allowed"},
			projectReviews: []string{"github_org://eng@", "github_org://eng@team-a"},
			projectRows:    []string{"group github_org://eng * denied", "group github_org://eng team-a allowed"},
		},
		{
			name:   "a RoleBinding naming several subjects",
			covers: []string{"a RoleBinding naming several subjects", "subject: a system: group", "subject: a ServiceAccount named with its namespace"},
			rbs: []unstructured.Unstructured{
				boundTo("team-a", "rb-many", "ClusterRole", "view", user("u-abc12"), group("system:authenticated"), sa("ci", "team-a")),
			},
			grants:  []string{"view"},
			objects: alice,
			reviews: []string{
				"system:authenticated@", "system:authenticated@team-a",
				"system:serviceaccount:team-a:ci@", "system:serviceaccount:team-a:ci@team-a",
				"u-abc12@", "u-abc12@team-a",
			},
			rows: []string{
				"group system:authenticated * denied", "group system:authenticated team-a allowed",
				"serviceaccount system:serviceaccount:team-a:ci * denied", "serviceaccount system:serviceaccount:team-a:ci team-a allowed",
				"user u-abc12 * denied", "user u-abc12 team-a allowed",
			},
		},
		{
			name:   "two RoleBindings in one namespace name one subject",
			covers: []string{"two RoleBindings in one namespace naming one subject"},
			rbs: []unstructured.Unstructured{
				boundTo("team-b", "rb-1", "ClusterRole", "view", user("oidc-external@corp")),
				boundTo("team-b", "rb-2", "ClusterRole", "edit", user("oidc-external@corp")),
			},
			grants:         []string{"view", "edit"},
			reviews:        []string{"oidc-external@corp@", "oidc-external@corp@team-b"},
			rows:           []string{"user oidc-external@corp * unknown", "user oidc-external@corp team-b allowed"},
			projectReviews: []string{},
		},
		{
			name:    "a RoleBinding names only a group the user is in",
			covers:  []string{"a RoleBinding naming only a group the user is in"},
			crbs:    []unstructured.Unstructured{boundTo("", "crb-none", "ClusterRole", "nothing", user("u-abc12"))},
			rbs:     []unstructured.Unstructured{boundTo("team-a", "rb-eng", "ClusterRole", "view", group("github_org://eng"))},
			grants:  []string{"view"},
			objects: alice,
			cached:  []unstructured.Unstructured{*userAttrObj("u-abc12", "github_org://eng")},
			reviews: []string{"github_org://eng@", "github_org://eng@team-a", "u-abc12@"},
			rows:    []string{"group github_org://eng * denied", "group github_org://eng team-a allowed", "user u-abc12 * denied"},
			members: map[string][]string{"github_org://eng": {"u-abc12"}},
		},
		{
			// The aggregation controller writes the rules of the selected
			// roles into the aggregating ClusterRole: the binding grants in
			// its namespace like any other.
			name:    "a RoleBinding to an aggregating ClusterRole",
			covers:  []string{"a RoleBinding to an aggregating ClusterRole"},
			rbs:     []unstructured.Unstructured{boundTo("team-c", "rb-agg", "ClusterRole", "aggregate-view", user("u-abc12"))},
			grants:  []string{"aggregate-view"},
			objects: alice,
			reviews: []string{"u-abc12@", "u-abc12@team-c"},
			rows:    []string{"user u-abc12 * denied", "user u-abc12 team-c allowed"},
		},
		{
			name:    "a ClusterRoleBinding and a RoleBinding name the same subject",
			covers:  []string{"a ClusterRoleBinding and a RoleBinding naming the same subject"},
			crbs:    []unstructured.Unstructured{boundTo("", "crb-admin", "ClusterRole", "admin", user("u-abc12"))},
			rbs:     []unstructured.Unstructured{boundTo("team-a", "rb-view", "ClusterRole", "view", user("u-abc12"))},
			grants:  []string{"admin", "view"},
			objects: alice,
			reviews: []string{"u-abc12@"},
			rows:    []string{"user u-abc12 * allowed"},
		},
		{
			name:    "a ServiceAccount named without a namespace, in a namespace no other row uses",
			covers:  []string{"a RoleBinding in a namespace no other row uses", "subject: a ServiceAccount named without a namespace"},
			rbs:     []unstructured.Unstructured{boundTo("far-away", "rb-ci", "ClusterRole", "view", sa("ci", ""))},
			grants:  []string{"view"},
			reviews: []string{"system:serviceaccount:far-away:ci@", "system:serviceaccount:far-away:ci@far-away"},
			rows:    []string{"serviceaccount system:serviceaccount:far-away:ci * denied", "serviceaccount system:serviceaccount:far-away:ci far-away allowed"},
		},
		{
			name:    "a ClusterRoleBinding that grants nothing names two subjects, and a RoleBinding in another namespace names one of them",
			covers:  []string{"a ClusterRoleBinding that grants nothing names two subjects, and a RoleBinding in another namespace names one of them"},
			crbs:    []unstructured.Unstructured{boundTo("", "crb-none", "ClusterRole", "nothing", sa("ci", "team-a"), user("oidc-external@corp"))},
			rbs:     []unstructured.Unstructured{boundTo("team-b", "rb-ext", "ClusterRole", "view", user("oidc-external@corp"))},
			grants:  []string{"view"},
			reviews: []string{"oidc-external@corp@", "oidc-external@corp@team-b", "system:serviceaccount:team-a:ci@"},
			rows: []string{
				"serviceaccount system:serviceaccount:team-a:ci * denied",
				"user oidc-external@corp * unknown", "user oidc-external@corp team-b allowed",
			},
			projectReviews: []string{"oidc-external@corp@", "system:serviceaccount:team-a:ci@"},
			projectRows:    []string{"serviceaccount system:serviceaccount:team-a:ci * denied", "user oidc-external@corp * unknown"},
		},
		{
			// The User subject comes from a ClusterRoleBinding that does
			// not grant; the RoleBinding's ServiceAccount subject applies to
			// it through the review's user.
			name:    "a RoleBinding names a ServiceAccount, and a ClusterRoleBinding names the User with its user name",
			covers:  []string{"a RoleBinding names a ServiceAccount, and a ClusterRoleBinding names the User with its user name", "subject: a User named system:serviceaccount:<namespace>:<name>"},
			crbs:    []unstructured.Unstructured{boundTo("", "crb-none", "ClusterRole", "nothing", user("system:serviceaccount:team-a:builder"))},
			rbs:     []unstructured.Unstructured{boundTo("team-a", "rb-builder", "ClusterRole", "view", sa("builder", "team-a"))},
			grants:  []string{"view"},
			reviews: []string{"system:serviceaccount:team-a:builder@", "system:serviceaccount:team-a:builder@", "system:serviceaccount:team-a:builder@team-a", "system:serviceaccount:team-a:builder@team-a"},
			rows: []string{
				"serviceaccount system:serviceaccount:team-a:builder * denied", "serviceaccount system:serviceaccount:team-a:builder team-a allowed",
				"user system:serviceaccount:team-a:builder * unknown", "user system:serviceaccount:team-a:builder team-a allowed",
			},
		},
		{
			// The ServiceAccount subject comes from a ClusterRoleBinding
			// that does not grant; the RoleBinding's User subject applies to
			// it through its user name.
			name:    "a RoleBinding names a User, and a ClusterRoleBinding names the ServiceAccount with that user name",
			covers:  []string{"a RoleBinding names a User, and a ClusterRoleBinding names the ServiceAccount with that user name"},
			crbs:    []unstructured.Unstructured{boundTo("", "crb-none", "ClusterRole", "nothing", sa("deployer", "team-b"))},
			rbs:     []unstructured.Unstructured{boundTo("team-b", "rb-deployer", "ClusterRole", "view", user("system:serviceaccount:team-b:deployer"))},
			grants:  []string{"view"},
			reviews: []string{"system:serviceaccount:team-b:deployer@", "system:serviceaccount:team-b:deployer@", "system:serviceaccount:team-b:deployer@team-b", "system:serviceaccount:team-b:deployer@team-b"},
			rows: []string{
				"serviceaccount system:serviceaccount:team-b:deployer * denied", "serviceaccount system:serviceaccount:team-b:deployer team-b allowed",
				"user system:serviceaccount:team-b:deployer * unknown", "user system:serviceaccount:team-b:deployer team-b allowed",
			},
			projectReviews: []string{"system:serviceaccount:team-b:deployer@"},
			projectRows:    []string{"serviceaccount system:serviceaccount:team-b:deployer * denied"},
		},
		{
			// The RoleBinding grants in its own namespace, team-a, never in
			// ci, the ServiceAccount's namespace.
			name:    "a RoleBinding names a ServiceAccount of another namespace",
			covers:  []string{"a RoleBinding naming a ServiceAccount of another namespace"},
			rbs:     []unstructured.Unstructured{boundTo("team-a", "rb-deployer", "ClusterRole", "view", sa("deployer", "ci"))},
			grants:  []string{"view"},
			reviews: []string{"system:serviceaccount:ci:deployer@", "system:serviceaccount:ci:deployer@team-a"},
			rows:    []string{"serviceaccount system:serviceaccount:ci:deployer * denied", "serviceaccount system:serviceaccount:ci:deployer team-a allowed"},
		},
		{
			name:     "a cluster-wide answer allowed with an evaluation error",
			covers:   []string{"a cluster-wide answer allowed with an evaluation error"},
			crbs:     []unstructured.Unstructured{boundTo("", "crb-admin", "ClusterRole", "admin", user("u-abc12"))},
			rbs:      []unstructured.Unstructured{boundTo("team-a", "rb-view", "ClusterRole", "view", user("u-abc12"))},
			grants:   []string{"admin", "view"},
			evalErr:  map[string]string{"u-abc12@": "webhook slow"},
			objects:  alice,
			reviews:  []string{"u-abc12@", "u-abc12@team-a"},
			rows:     []string{"user u-abc12 * allowed", "user u-abc12 team-a allowed"},
			warnings: []string{"the authorizer reported an evaluation error for u-abc12 cluster-wide: webhook slow"},
		},
		{
			name:           "a user Rancher refuses to get",
			covers:         []string{"subject: a user Rancher refuses to get"},
			rbs:            []unstructured.Unstructured{boundTo("team-b", "rb-view", "ClusterRole", "view", user("u-refused"))},
			grants:         []string{"view"},
			getErr:         map[string]error{"u-refused": clierr.New(clierr.CodeRBAC, `users.management.cattle.io "u-refused" is forbidden`)},
			reviews:        []string{"u-refused@", "u-refused@team-b"},
			rows:           []string{"user u-refused * unknown", "user u-refused team-b allowed"},
			warnings:       []string{unreadUsersWarning(1)},
			projectReviews: []string{},
		},
		{
			name:    "a user whose get fails",
			covers:  []string{"subject: a user whose get fails"},
			rbs:     []unstructured.Unstructured{boundTo("team-a", "rb-view", "ClusterRole", "view", user("u-broken"))},
			grants:  []string{"view"},
			getErr:  map[string]error{"u-broken": clierr.Retryable(clierr.CodeGeneric, "GET users: 503 Service Unavailable")},
			reviews: []string{},
			rows:    []string{"user u-broken * unknown", "user u-broken team-a unknown"},
			exit:    exitUnknown,
		},
	}
	covered := map[string]bool{}
	for _, tc := range cases {
		for _, c := range tc.covers {
			require.Contains(t, allNamespacesShapes, c, "%s: a row covers a shape the list does not name", tc.name)
			covered[c] = true
		}
	}
	for _, shape := range allNamespacesShapes {
		assert.True(t, covered[shape], "no row covers %q", shape)
	}
	// The kinds of the rows the cases produce, the fixed system:masters row
	// apart: every SubjectKind types.go declares has one.
	seenKinds := map[SubjectKind]bool{}
	for _, tc := range cases {
		for _, project := range []bool{false, true} {
			name := tc.name
			if project {
				name += " with --project"
			}
			t.Run(name, func(t *testing.T) {
				model := rbacModel{bindings: append(slices.Clone(tc.crbs), tc.rbs...), grants: tc.grants, evalErr: tc.evalErr}
				c := &fakeClient{
					Answer:    model.answer,
					Resources: discovery(),
					Objects:   map[string]*unstructured.Unstructured{"user-vwq4j": userObj("user-vwq4j", "admin", "Admin", "local://user-vwq4j")},
					Lists: map[string]*unstructured.UnstructuredList{
						"clusterrolebindings||": {Items: tc.crbs},
						"rolebindings||":        {Items: tc.rbs},
						"userattributes||":      {Items: tc.cached},
					},
					GetErrFor:  tc.getErr,
					ListErrFor: map[string]error{"namespaces||": clierr.New(clierr.CodeRBAC, "namespaces is forbidden")},
				}
				maps.Copy(c.Objects, tc.objects)
				f := &fakeFactory{caller: c, resolve: map[string]string{"prod": "c-phmj7"}}
				ctx := t.Context()
				in := fakeInput{strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true, "show-denied": true}, args: []string{"get", "pods"}}
				wantReviews, wantRows, wantWarnings := tc.reviews, tc.rows, tc.warnings
				inScope := func(string) bool { return true }
				if project {
					var items []unstructured.Unstructured
					for _, ns := range projectNamespaces {
						items = append(items, nsObj(ns, nil))
					}
					c.Lists["namespaces||field.cattle.io/projectId=p-team"] = &unstructured.UnstructuredList{Items: items}
					ctx = projectContext(t, c, "p-team", "Team")
					in = fakeInput{strs: map[string]string{"cluster": "prod", "project": "p-team"}, bools: map[string]bool{"show-denied": true}, args: []string{"get", "pods"}}
					if slices.ContainsFunc(tc.rbs, func(b unstructured.Unstructured) bool { return b.GetNamespace() == projectLeavesOut }) {
						wantReviews, wantRows, wantWarnings = tc.projectReviews, tc.projectRows, tc.projectWarnings
					}
					inScope = func(ns string) bool { return ns == "" || slices.Contains(projectNamespaces, ns) }
				}
				res, err := NewWhoCan(f, attrRootsFor(c), c).(runtime.ReadCommand).Execute(ctx, in, nil)
				require.NoError(t, err, "the namespace LIST is refused and never needed")
				out := decodeSubjects(t, res)
				assert.Equal(t, tc.exit, res.ExitStatus)
				if project {
					assert.Equal(t, "p-team", out.Scope.Project)
				}

				var reviews []string
				var clusterWide []engine.ReviewRequest
				for _, req := range c.Reviews {
					if req.Kind != engine.ReviewSubjectAccess {
						continue
					}
					_, _, ns := reviewIdentity(req)
					require.NotEqual(t, "*", ns, "a review never carries the row label")
					if key := reviewKey(req); key != mastersGroup+"@" {
						reviews = append(reviews, key)
					}
					if ns == "" {
						clusterWide = append(clusterWide, req)
					}
				}
				slices.Sort(reviews)
				assert.Equal(t, nonNil(wantReviews), nonNil(reviews), "each subject asked cluster-wide, then once in each namespace where a RoleBinding names it")

				var rows []string
				at := map[string]subjectRow{}
				for _, r := range out.Subjects {
					at[string(r.Kind)+" "+r.Name+" "+r.Namespace] = r
					if r.Name != mastersGroup {
						seenKinds[r.Kind] = true
					}
					if r.Name == mastersGroup {
						assert.Equal(t, "*", r.Namespace)
						assert.Equal(t, DecisionAllowed, r.Decision)
						continue
					}
					rows = append(rows, fmt.Sprintf("%s %s %s %s", r.Kind, r.Name, r.Namespace, r.Decision))
				}
				assert.Equal(t, nonNil(wantRows), nonNil(rows))
				assert.Equal(t, len(out.Subjects), out.Rollup.Rows)
				for _, w := range wantWarnings {
					assert.Contains(t, res.Warnings, w)
				}
				for g, ids := range tc.members {
					for _, r := range out.Subjects {
						if r.Name == g && r.Decision == DecisionAllowed {
							assert.Equal(t, ids, r.KnownMembers, g)
						}
					}
				}

				namespaces := []string{"", "team-z"}
				for _, b := range tc.rbs {
					namespaces = append(namespaces, b.GetNamespace())
				}
				namespaces = slices.DeleteFunc(namespaces, func(ns string) bool { return !inScope(ns) })
				allowedAt := func(kind, name, ns string) bool {
					r, ok := at[kind+" "+name+" "+ns]
					return ok && r.Decision == DecisionAllowed
				}
				// The candidate of each cluster-wide review: a review about a
				// group has no user, and one about a service account carries
				// system:serviceaccounts.
				for _, req := range clusterWide {
					u, groups, _ := reviewIdentity(req)
					kind, name := string(KindUser), u
					switch {
					case u == "":
						kind, name = string(KindGroup), groups[0]
					case slices.Contains(groups, "system:serviceaccounts"):
						kind = string(KindServiceAccount)
					}
					for _, ns := range namespaces {
						if !model.allows(u, groups, ns) {
							continue
						}
						if allowedAt(kind, name, "*") || allowedAt(kind, name, ns) {
							continue
						}
						shown := false
						for _, g := range groups {
							if kind != string(KindGroup) && allowedAt(string(KindGroup), g, ns) {
								shown = true
								if cachedGroup(candidate{Kind: KindGroup, Name: g}) && slices.ContainsFunc(tc.cached, func(a unstructured.Unstructured) bool { return a.GetName() == u }) {
									assert.Contains(t, at[string(KindGroup)+" "+g+" "+ns].KnownMembers, u, "%s is a cached member of %s", u, g)
								}
							}
						}
						assert.True(t, shown, "RBAC allows %s %s in %q, and no row shows it", kind, name, ns)
					}
				}
			})
		}
	}
	for _, k := range declaredSubjectKinds(t) {
		assert.True(t, seenKinds[k], "no row covers subject kind %q", k)
	}
}

// declaredSubjectKinds reads the typed string constants of types.go
// declared as KindX SubjectKind = "x": a kind added there fails the tests
// that list every kind until they cover it. It reads those only: a
// constant of the SubjectKind group with no value of its own, which repeats
// the one before it, fails the test, and an untyped constant or one in
// another file is not read.
func declaredSubjectKinds(t *testing.T) []SubjectKind {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "types.go", nil, 0)
	require.NoError(t, err)
	var kinds []SubjectKind
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		// A spec with no value repeats the type and value of the spec
		// before it in the group.
		groupType := ""
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			if len(vs.Values) > 0 {
				groupType = ""
				if typ, ok := vs.Type.(*ast.Ident); ok {
					groupType = typ.Name
				}
			}
			if groupType != "SubjectKind" {
				continue
			}
			require.NotEmpty(t, vs.Values, "SubjectKind constant %s has no value of its own", vs.Names[0].Name)
			for _, v := range vs.Values {
				lit, ok := v.(*ast.BasicLit)
				require.True(t, ok, "a SubjectKind constant is a string literal")
				value, err := strconv.Unquote(lit.Value)
				require.NoError(t, err)
				kinds = append(kinds, SubjectKind(value))
			}
		}
	}
	require.NotEmpty(t, kinds)
	return kinds
}

// endLimitAt replaces the time limit of the run with one the test ends
// itself, and returns the function that ends it with a cause.
func endLimitAt(t *testing.T) func(cause error) {
	t.Helper()
	old := fanOutDeadline
	var end context.CancelCauseFunc
	var asked string
	fanOutDeadline = func(ctx context.Context, _ time.Duration, less string) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancelCause(ctx)
		end, asked = cancel, less
		return ctx, func() { cancel(nil) }
	}
	t.Cleanup(func() { fanOutDeadline = old })
	// A time limit cause carries what the command asked to say about
	// asking less, as the production deadline does.
	return func(cause error) {
		if limit, ok := cause.(*budgetExhausted); ok {
			cause = &budgetExhausted{budget: limit.budget, less: asked}
		}
		end(cause)
	}
}

// TestWhoCanAllNamespacesEndsOnAFailureThatStopsTheReviews asserts that
// with -A a failure that stops the reviews, among the cluster-wide reviews
// or among the namespace reviews that follow them, is the run's error and
// returns no rows: the time limit, the authorizer refusing a review (HTTP
// 403), lost access to the cluster and a stopped command. The progress
// of the time limit, of lost access and of a stopped command counts the
// reviews of both fan-outs and only the reviews answered: a cluster-wide
// review that failed is not counted. The time limit names --timeout, -n
// and --project with -A, --timeout and -n with --project, and nothing with
// -n or the cluster-wide question. A failure private to one review makes
// that row unknown with its issue, exit 13, and keeps every other row.
func TestWhoCanAllNamespacesEndsOnAFailureThatStopsTheReviews(t *testing.T) {
	const timeLimitAdvice = "raise --timeout, or ask in fewer namespaces with -n or --project"
	unavailable := scripted{err: clierr.Retryable(clierr.CodeGeneric, "POST subjectaccessreviews: 503 Service Unavailable")}
	denied := sarAnswer(false, "")
	// whoCanFactory under -A: six cluster-wide reviews (whoami first), then
	// the RoleBinding namespaces of the service account (team-a),
	// oidc-external@corp (team-b) and u-abc12 (team-a), all denied.
	const clusterWideReviews = 6
	refused := scripted{resp: http403(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"subjectaccessreviews.authorization.k8s.io is forbidden","reason":"Forbidden","code":403}`)}
	allNamespaces := fakeInput{strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true, "show-denied": true}, args: []string{"get", "pods"}}
	for _, tc := range []struct {
		name    string
		before  int // the reviews sent before the failure, whoami included
		refusal bool
		cause   error
		script  []scripted // the answers after whoami, when not all denied
		err     string
	}{
		{name: "the authorizer refuses a cluster-wide review", before: 1, refusal: true, err: "you lack create subjectaccessreviews"},
		{name: "the authorizer refuses a namespace review", before: 1 + clusterWideReviews, refusal: true, err: "you lack create subjectaccessreviews"},
		{name: "the time limit runs out during the cluster-wide reviews", before: 1, cause: &budgetExhausted{budget: time.Minute},
			err: "the time limit of 1m0s ran out during the reviews; evaluated 0 of 6; " + timeLimitAdvice},
		{name: "the time limit runs out during the namespace reviews", before: 1 + clusterWideReviews, cause: &budgetExhausted{budget: time.Minute},
			err: "the time limit of 1m0s ran out during the reviews; evaluated 6 of 9; " + timeLimitAdvice},
		{name: "the command is stopped during the cluster-wide reviews", before: 1, cause: context.Canceled, err: "cancelled; evaluated 0 of 6"},
		{name: "the command is stopped during the namespace reviews", before: 1 + clusterWideReviews, cause: context.Canceled, err: "cancelled; evaluated 6 of 9"},
		{name: "cluster access is lost during the namespace reviews",
			script: append(slices.Repeat([]scripted{denied}, clusterWideReviews), scripted{resp: http403("")}, denied),
			err:    "cluster access changed during the run; evaluated 6 of 9"},
		{name: "cluster access is lost after one namespace review was answered",
			script: append(slices.Repeat([]scripted{denied}, clusterWideReviews+1), scripted{resp: http403("")}, denied),
			err:    "cluster access changed during the run; evaluated 7 of 9"},
		{name: "a cluster-wide review that failed is not counted when the time limit runs out during the namespace reviews",
			before: 1 + clusterWideReviews, cause: &budgetExhausted{budget: time.Minute},
			script: []scripted{denied, denied, unavailable, denied, denied, denied},
			err:    "the time limit of 1m0s ran out during the reviews; evaluated 5 of 9; " + timeLimitAdvice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serialFanOut(t)
			var f *fakeFactory
			switch {
			case tc.refusal:
				script := slices.Repeat([]scripted{denied}, tc.before-1)
				f = whoCanFactory(append(script, refused, denied)...)
			case tc.cause == nil:
				f = whoCanFactory(tc.script...)
			default:
				end := endLimitAt(t)
				script := tc.script
				if script == nil {
					script = []scripted{denied}
				}
				f = whoCanFactory(script...)
				// The client answers whoami and the reviews before the
				// failure; the next review ends the context with the
				// row's cause and waits until its own context ends.
				f.clusterClients = map[string]engine.ClusterClient{"c-phmj7": &holdAfterClient{fakeClient: f.caller, answered: tc.before,
					onHold: func() { end(tc.cause) }}}
			}
			res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), allNamespaces, nil)
			require.ErrorContains(t, err, tc.err)
			assert.Nil(t, res.Data, "no rows")
			if tc.refusal {
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok)
				assert.Equal(t, clierr.CodeRBAC, ce.Code)
				assert.Len(t, f.caller.Reviews, tc.before+1, "the refused review ends the run")
			}
		})
	}

	// The advice of the time limit in each scope: every scope names
	// --timeout; --project is not named to a run that has it, and -n and the
	// cluster-wide question have nothing narrower to ask.
	for _, tc := range []struct {
		name    string
		strs    map[string]string
		project bool
		advice  string
	}{
		{name: "--project", strs: map[string]string{"project": "p-cvrp4"}, project: true, advice: ", or ask in fewer namespaces with -n"},
		{name: "-n", strs: map[string]string{"namespace": "team-a"}},
		{name: "the cluster-wide question", strs: map[string]string{}},
	} {
		t.Run("the time limit with "+tc.name, func(t *testing.T) {
			serialFanOut(t)
			end := endLimitAt(t)
			f := whoCanFactory(denied)
			f.clusterClients = map[string]engine.ClusterClient{"c-phmj7": &holdAfterClient{fakeClient: f.caller, answered: 1,
				onHold: func() { end(&budgetExhausted{budget: time.Minute}) }}}
			ctx := t.Context()
			if tc.project {
				ctx = projectContext(t, f.caller, "p-cvrp4", "Team")
			}
			_, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(ctx, canInput(tc.strs, "get", "pods"), nil)
			require.ErrorContains(t, err, "the time limit of 1m0s ran out during the reviews; evaluated 0 of ")
			assert.True(t, strings.HasSuffix(err.Error(), "; raise --timeout"+tc.advice), err.Error())
		})
	}

	for name, tc := range map[string]struct {
		script []scripted
		row    string
	}{
		// candidates: group eng, group masters, serviceaccount team-a:ci,
		// user oidc-external@corp, user u-abc12, user user-vwq4j
		"a cluster-wide review fails": {script: []scripted{sarAnswer(false, ""), sarAnswer(false, ""), unavailable, sarAnswer(false, "")}, row: "system:serviceaccount:team-a:ci@*"},
		"a namespace review fails": {script: append(slices.Repeat([]scripted{sarAnswer(false, "")}, clusterWideReviews), unavailable, sarAnswer(false, "")),
			row: "system:serviceaccount:team-a:ci@team-a"},
	} {
		t.Run(name, func(t *testing.T) {
			serialFanOut(t)
			f := whoCanFactory(tc.script...)
			res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), allNamespaces, nil)
			require.NoError(t, err)
			out := decodeSubjects(t, res)
			assert.Equal(t, exitUnknown, res.ExitStatus)
			assert.Equal(t, 9, out.Rollup.Rows, "every other row is answered")
			assert.Equal(t, 1, out.Rollup.Issues)
			for _, r := range out.Subjects {
				if r.Name+"@"+r.Namespace == tc.row {
					assert.Equal(t, DecisionUnknown, r.Decision)
					require.NotNil(t, r.Issue)
					assert.Contains(t, r.Issue.Message, "503 Service Unavailable")
					continue
				}
				assert.Nil(t, r.Issue, r.Name+"@"+r.Namespace)
			}
		})
	}
}
