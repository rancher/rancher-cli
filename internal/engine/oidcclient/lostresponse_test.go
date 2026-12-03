package oidcclient

import (
	"errors"
	"io"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// lostWrite is the error the cluster client returns for a write of the
// client my-app when the request was sent and the response was lost.
func lostWrite(sent string) *clierr.Error {
	return clierr.UnknownOutcome(sent, "the connection failed", io.EOF, recoveryCommand("my-app"))
}

// TestEveryOIDCClientWriteWhoseResultIsUnknownSaysWhatItLeaves asserts that
// create oidc-client, oidc-client add-secret and oidc-client rotate-secret
// keep the unknown-outcome error of a write whose response was lost and add
// what the write may have left whose value was never shown, and how to act
// on it.
func TestEveryOIDCClientWriteWhoseResultIsUnknownSaysWhatItLeaves(t *testing.T) {
	t.Parallel()
	provisioned := func() *fakeOIDCClient {
		return &fakeOIDCClient{
			pollResponses: []*unstructured.Unstructured{oidcClientObj("my-app", "client-abc", map[string]any{"client-secret-1": map[string]any{}})},
			secretResp: &unstructured.Unstructured{Object: map[string]any{
				"data": map[string]any{"client-secret-1": b64("old-value")},
			}},
		}
	}
	tests := []struct {
		name   string
		client func(lost error) *fakeOIDCClient
		cmd    func(*fakeOIDCClient) runtime.Command
		in     oidcInput
		want   string
	}{
		{"create oidc-client",
			func(lost error) *fakeOIDCClient { return &fakeOIDCClient{createErr: lost} },
			func(c *fakeOIDCClient) runtime.Command {
				return NewCreate(stubOIDCFactory{c: c}, stubRootFactory{}, stubServerBase{})
			},
			oidcInput{args: []string{"my-app"}},
			"; if the request created the client, its client secret was never shown: rotate it by adding --apply --yes after reading the preview of: " +
				clierr.Rancher + " oidc-client rotate-secret 'my-app' --dry-run; or delete the client before you create it again by adding --apply --yes after reading the preview of: " +
				clierr.Rancher + " delete oidcclient 'my-app' --dry-run"},
		{"oidc-client add-secret",
			func(lost error) *fakeOIDCClient { c := provisioned(); c.updateErr = lost; return c },
			func(c *fakeOIDCClient) runtime.Command { return NewAddSecret(stubOIDCFactory{c: c}) },
			oidcInput{args: []string{"my-app"}},
			"; if Rancher added a new client secret, its value was never shown - rotate it by name (<client> is the oidc-client and <secret> the new client secret's name) and add --apply --yes after reading the preview: " +
				clierr.Rancher + " oidc-client rotate-secret <client> <secret> --dry-run"},
		{"oidc-client rotate-secret",
			func(lost error) *fakeOIDCClient { c := provisioned(); c.updateErr = lost; return c },
			func(c *fakeOIDCClient) runtime.Command { return NewRotateSecret(stubOIDCFactory{c: c}) },
			oidcInput{args: []string{"my-app", "client-secret-1"}},
			"; if Rancher regenerated the client secret, its new value was never shown and its old value may have stopped working: rotate it again by adding --apply --yes after reading the preview of: " +
				clierr.Rancher + " oidc-client rotate-secret 'my-app' 'client-secret-1' --dry-run"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			lost := lostWrite("the request to change oidcclients.management.cattle.io 'my-app'")
			mc, ok := tt.cmd(tt.client(lost)).(runtime.MutatingCommand)
			require.True(t, ok)
			_, exec, err := mc.Plan(t.Context(), tt.in)
			require.NoError(t, err)
			_, err = exec(t.Context())
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.True(t, ce.OutcomeUnknown)
			assert.False(t, ce.RetryableInOutput())
			assert.Equal(t, lost.Hint, ce.Hint, "the hint stays the get command of the client")
			assert.Equal(t, lost.Message+tt.want, ce.Message)
			require.ErrorIs(t, err, io.EOF, "the write's error stays the cause")
		})
	}
}

// TestAnOIDCClientWriteThatFailsKeepsItsError asserts that an error of the
// write that is not an unknown result is returned as it is.
func TestAnOIDCClientWriteThatFailsKeepsItsError(t *testing.T) {
	t.Parallel()
	refused := clierr.New(clierr.CodeRBAC, "oidcclients.management.cattle.io is forbidden")
	cmd := NewCreate(stubOIDCFactory{c: &fakeOIDCClient{createErr: refused}}, stubRootFactory{}, stubServerBase{})
	_, exec, err := planCreate(t, cmd, oidcInput{args: []string{"my-app"}})
	require.NoError(t, err)
	_, err = exec(t.Context())
	assert.Same(t, refused, err)
}
