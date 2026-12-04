package rbac

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/remedytest"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// bindingObject is an object of a revoke list: the binding kind, the name, the
// role (an empty one for a binding that has none) and the outcome.
func bindingObject(kind, name, role, outcome string) safety.Object {
	return safety.Object{Kind: kind, Name: name, Role: &role, Outcome: outcome}
}

// TestRevokePlanAndResultListEveryBindingWithItsRole asserts the Effect lists
// each binding it deletes with its role, for one binding, for several and for
// a binding that has no role, and that the result lists the same bindings as
// deleted.
func TestRevokePlanAndResultListEveryBindingWithItsRole(t *testing.T) {
	t.Parallel()
	const kind = "projectroletemplatebinding"
	pm := revokeBinding("prtb-pm", "p-x", "rv-pm", "roleTemplateName", "project-member", "u-abc", "", "")
	po := revokeBinding("prtb-po", "p-x", "rv-po", "roleTemplateName", "project-owner", "u-abc", "", "")
	nr := revokeBinding("prtb-nr", "p-x", "rv-nr", "roleTemplateName", "", "u-abc", "", "")
	for _, tc := range []struct {
		name  string
		role  string
		items []unstructured.Unstructured
		want  [][2]string
	}{
		{"one binding", "project-member", []unstructured.Unstructured{pm, po}, [][2]string{{"prtb-pm", "project-member"}}},
		{"two bindings", "", []unstructured.Unstructured{pm, po}, [][2]string{{"prtb-pm", "project-member"}, {"prtb-po", "project-owner"}}},
		{"a binding with no role", "", []unstructured.Unstructured{pm, po, nr}, [][2]string{{"prtb-nr", ""}, {"prtb-pm", "project-member"}, {"prtb-po", "project-owner"}}},
		{"only a binding with no role", "", []unstructured.Unstructured{nr}, [][2]string{{"prtb-nr", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeClient{
				users:       []map[string]any{userObj("u-abc", "Alice", "alice", "local://u-abc")},
				listsByGVR:  map[string]*unstructured.UnstructuredList{"projectroletemplatebindings": {Items: tc.items}},
				gets:        map[string]*unstructured.Unstructured{"c-x/p-x": projectGetObj("p-x")},
				allowDelete: true,
			}
			strs := map[string]string{"project": "p-x", "cluster": "c-x"}
			if tc.role != "" {
				strs["role"] = tc.role
			}
			eff, exec, err := planRevoke(t, NewRevoke(fakeFactory{c: client}), stubInput{strings: strs, args: []string{"u-abc"}})
			require.NoError(t, err)
			var preview, result []safety.Object
			for _, w := range tc.want {
				preview = append(preview, bindingObject(kind, w[0], w[1], safety.OutcomeWillBeDeleted))
				result = append(result, bindingObject(kind, w[0], w[1], safety.OutcomeDeleted))
			}
			assert.Equal(t, preview, eff.Objects)

			res, err := exec(t.Context())
			require.NoError(t, err)
			data, ok := res.Data.(map[string]any)
			require.True(t, ok)
			assert.Equal(t, result, data["objects"])
		})
	}
}

// TestRevokePartialFailureObjectsAgreeWithTheNameLists asserts three things
// for a run that stopped at the third of five bindings: the objects of the
// payload have the roles and outcomes in the order of the run (a binding with
// no role among them); the names of each outcome are the names in deleted,
// failed and unattempted; and the text lines write the role after each of the
// two names of a list.
func TestRevokePartialFailureObjectsAgreeWithTheNameLists(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failure error
		outcome string
	}{
		{"a refused delete", clierr.New(clierr.CodeRBAC, "forbidden"), safety.OutcomeFailed},
		{"a delete with an unknown result", lostDelete("crtb-c"), safety.OutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			roles := []string{"cluster-owner", "", "cluster-member", "cluster-reader", "cluster-viewer"}
			var items []unstructured.Unstructured
			for i, role := range roles {
				items = append(items, revokeBinding(fmt.Sprintf("crtb-%c", 'a'+i), "c-x", fmt.Sprintf("rv%d", i), "roleTemplateName", role, "u-abc", "", ""))
			}
			client := &fakeClient{
				users:       []map[string]any{userObj("u-abc", "Alice", "alice", "local://u-abc")},
				listsByGVR:  map[string]*unstructured.UnstructuredList{"clusterroletemplatebindings": {Items: items}},
				allowDelete: true,
				deleteErrs:  map[string]error{"crtb-c": tc.failure},
			}
			_, exec, err := planRevoke(t, NewRevoke(fakeFactory{c: client}), stubInput{strings: map[string]string{"cluster": "c-x"}, args: []string{"u-abc"}})
			require.NoError(t, err)
			_, err = exec(t.Context())
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok)
			pf, ok := ce.Details.(RevokePartialFailure)
			require.True(t, ok)
			const kind = "clusterroletemplatebinding"
			assert.Equal(t, []safety.Object{
				bindingObject(kind, "crtb-a", "cluster-owner", safety.OutcomeDeleted),
				bindingObject(kind, "crtb-b", "", safety.OutcomeDeleted),
				{Kind: kind, Name: "crtb-c", Role: new("cluster-member"), Outcome: tc.outcome, Code: pf.Failed.Code, Message: pf.Failed.Message},
				bindingObject(kind, "crtb-d", "cluster-reader", safety.OutcomeNotAttempted),
				bindingObject(kind, "crtb-e", "cluster-viewer", safety.OutcomeNotAttempted),
			}, pf.Objects)
			assert.Equal(t, []string{"crtb-a", "crtb-b"}, pf.Deleted)
			assert.Equal(t, "crtb-c", pf.Failed.Name)
			assert.Equal(t, []string{"crtb-d", "crtb-e"}, pf.Unattempted)
			label := "failed: "
			if tc.outcome == safety.OutcomeUnknown {
				label = "unknown: "
			}
			lines := remedytest.DetailTexts(pf.TextDetails())
			assert.Equal(t, "deleted: crtb-a (role cluster-owner), crtb-b", lines[0])
			assert.Contains(t, lines[1], label+"crtb-c (role cluster-member) (")
			assert.Equal(t, "not attempted: crtb-d (role cluster-reader), crtb-e (role cluster-viewer)", lines[2])
		})
	}
}
