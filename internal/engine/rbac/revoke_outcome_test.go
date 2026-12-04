package rbac

import (
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/remedytest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// lostDelete is the error the cluster client returns for the delete of the
// binding name when the request was sent and the response was lost.
func lostDelete(name string) *clierr.Error {
	k, _ := kinds.Lookup("clusterroletemplatebinding")
	return clierr.UnknownOutcome("the request to delete clusterroletemplatebindings.management.cattle.io "+clierr.ShellQuote(name),
		"the connection failed", io.EOF, kinds.ReadCommand(k, "c-x", name, "local"))
}

// revokeThree plans and runs a revoke of three cluster bindings whose
// deletes end with errs, by binding name.
func revokeThree(t *testing.T, errs map[string]error) error {
	t.Helper()
	client := &fakeClient{
		users: []map[string]any{userObj("u-abc", "Alice", "alice", "local://u-abc")},
		listsByGVR: map[string]*unstructured.UnstructuredList{
			"clusterroletemplatebindings": {Items: []unstructured.Unstructured{
				revokeBinding("crtb-alpha", "c-x", "rv-alpha", "roleTemplateName", "cluster-owner", "u-abc", "", ""),
				revokeBinding("crtb-beta", "c-x", "rv-beta", "roleTemplateName", "cluster-member", "u-abc", "", ""),
				revokeBinding("crtb-gamma", "c-x", "rv-gamma", "roleTemplateName", "cluster-reader", "u-abc", "", ""),
			}},
		},
		allowDelete: true,
		deleteErrs:  errs,
	}
	_, exec, err := planRevoke(t, NewRevoke(fakeFactory{c: client}), stubInput{
		strings: map[string]string{"cluster": "c-x"},
		args:    []string{"u-abc"},
	})
	require.NoError(t, err)
	_, err = exec(t.Context())
	return err
}

// TestRevokeWhoseDeleteResultIsUnknownListsItAsUnknown asserts that a delete
// whose response was lost stops the revoke with an error that sets
// OutcomeUnknown, is not retryable, and names the command that lists the
// bindings at the scope as its hint; the binding is not in details.deleted,
// details.failed carries it with outcomeUnknown and the delete's own
// message, and the text labels it unknown.
func TestRevokeWhoseDeleteResultIsUnknownListsItAsUnknown(t *testing.T) {
	t.Parallel()
	lost := lostDelete("crtb-beta")
	err := revokeThree(t, map[string]error{"crtb-beta": lost})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	list := clierr.Rancher + " get clusterroletemplatebinding --cluster 'c-x' -o json"
	assert.Equal(t, clierr.CodeGeneric, ce.Code)
	assert.True(t, ce.OutcomeUnknown)
	assert.False(t, ce.RetryableInOutput())
	assert.Equal(t, list, ce.Hint)
	assert.Equal(t, `revoke stopped: 1 deleted, 1 not attempted, and whether the server deleted "crtb-beta" is unknown; read the bindings before you run the same revoke command again: `+list, ce.Message)
	require.ErrorIs(t, err, io.EOF, "the delete's error stays the cause")

	pf, ok := ce.Details.(RevokePartialFailure)
	require.True(t, ok)
	assert.Equal(t, []string{"crtb-alpha"}, pf.Deleted)
	assert.Equal(t, RevokeFailure{Name: "crtb-beta", Code: clierr.CodeGeneric, Message: lost.Message, OutcomeUnknown: true}, pf.Failed)
	assert.Equal(t, []string{"crtb-gamma"}, pf.Unattempted)
	assert.Equal(t, []string{
		"deleted: crtb-alpha (role cluster-owner)",
		"unknown: crtb-beta (role cluster-member) (GENERIC: " + lost.Message + ")",
		"not attempted: crtb-gamma (role cluster-reader)",
		"bindings already deleted stay deleted; read the bindings before you run the same revoke command again",
	}, remedytest.DetailTexts(pf.TextDetails()))

	data, err := json.Marshal(pf)
	require.NoError(t, err)
	var raw struct {
		Failed map[string]any `json:"failed"`
	}
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.Equal(t, true, raw.Failed["outcomeUnknown"])
}

// TestRevokeWhoseFirstDeleteResultIsUnknownCountsNothingDeleted asserts the
// counts when the first delete's response was lost: nothing is counted as
// deleted, and the rest are not attempted.
func TestRevokeWhoseFirstDeleteResultIsUnknownCountsNothingDeleted(t *testing.T) {
	t.Parallel()
	err := revokeThree(t, map[string]error{"crtb-alpha": lostDelete("crtb-alpha")})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.True(t, ce.OutcomeUnknown)
	assert.Equal(t, `revoke stopped: 0 deleted, 2 not attempted, and whether the server deleted "crtb-alpha" is unknown; read the bindings before you run the same revoke command again: `+clierr.Rancher+" get clusterroletemplatebinding --cluster 'c-x' -o json", ce.Message)
	pf, ok := ce.Details.(RevokePartialFailure)
	require.True(t, ok)
	assert.Equal(t, []string{}, pf.Deleted)
	assert.True(t, pf.Failed.OutcomeUnknown)
}

// TestRevokeWhoseDeleteFailedKeepsItsText asserts that a delete the server
// refused keeps the partial-failure text and code, and details.failed has no
// outcomeUnknown.
func TestRevokeWhoseDeleteFailedKeepsItsText(t *testing.T) {
	t.Parallel()
	err := revokeThree(t, map[string]error{"crtb-beta": clierr.New(clierr.CodeRBAC, "forbidden")})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeRBAC, ce.Code)
	assert.False(t, ce.OutcomeUnknown)
	assert.Empty(t, ce.Hint)
	assert.Equal(t, `revoke partially applied: 1 deleted, failed on "crtb-beta", 1 not attempted; run the same revoke command again to delete the remaining bindings`, ce.Message)
	pf, ok := ce.Details.(RevokePartialFailure)
	require.True(t, ok)
	assert.False(t, pf.Failed.OutcomeUnknown)
	data, err := json.Marshal(pf)
	require.NoError(t, err)
	var raw struct {
		Failed map[string]any `json:"failed"`
	}
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.NotContains(t, raw.Failed, "outcomeUnknown")
}
