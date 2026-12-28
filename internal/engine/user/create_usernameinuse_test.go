package user

import (
	"context"
	"errors"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func existingUser(id, username, displayName string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion":  "management.cattle.io/v3",
		"kind":        "User",
		"metadata":    map[string]any{"name": id},
		"username":    username,
		"displayName": displayName,
	}}
}

// TestCreateRefusesAUsernameInUseWithConflict asserts that a username that a
// User already has ends with CONFLICT before any create, dry-run or real,
// with the id of that user and a hint that reads it.
func TestCreateRefusesAUsernameInUseWithConflict(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{
		userPreviewName: "u-preview1",
		users: []*unstructured.Unstructured{
			existingUser("u-other", "bob", "bob"),
			existingUser("u-abc12", "alice", "Alice A"),
		},
	}
	_, exec, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.Error(t, err)
	assert.Nil(t, exec)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.Equal(t, 5, ce.ExitCode())
	assert.False(t, ce.Retryable)
	assert.Contains(t, ce.Message, "alice")
	assert.Contains(t, ce.Message, "u-abc12")
	assert.NotContains(t, ce.Message, "u-other")
	assert.Equal(t, clierr.Rancher+" get user 'u-abc12'", ce.Hint)
	assert.Equal(t, 1, client.userListCalls)
	assert.Zero(t, client.userCreateCalls, "no User create, dry-run included, after the refusal")
	assert.Zero(t, client.secretCreateCalls)
	assert.Empty(t, client.writes)
}

// TestCreateGoesOnWhenNoUserHasTheUsername asserts that the users listed
// match on the username alone: another username, or a display name equal to
// the typed username, does not refuse.
func TestCreateGoesOnWhenNoUserHasTheUsername(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{
		userPreviewName: "u-preview1",
		users: []*unstructured.Unstructured{
			existingUser("u-other", "bob", "alice"),
			existingUser("u-case", "Alice", "Alice"),
		},
	}
	eff, exec, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.NoError(t, err)
	require.NotNil(t, exec)
	assert.Equal(t, "user", eff.DisplayKind)
	assert.Equal(t, 1, client.userListCalls)
	assert.Equal(t, 1, client.userCreateCalls, "the dry-run create is sent")
	for _, w := range eff.Warnings {
		assert.NotContains(t, w, "was not checked against the existing users")
	}
}

// TestCreateGoesOnWhenTheUsersCannotBeListed asserts that a refused or failed
// list of users skips the check, warns in the preview that the username was
// not checked, and leaves the answer to the server.
func TestCreateGoesOnWhenTheUsersCannotBeListed(t *testing.T) {
	t.Parallel()
	for name, listErr := range map[string]error{
		"forbidden": clierr.New(clierr.CodeRBAC, "users.management.cattle.io is forbidden"),
		"failed":    clierr.New(clierr.CodeGeneric, "the server is unavailable"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &fakeUserClient{
				userPreviewName: "u-preview1",
				userListErr:     listErr,
				users:           []*unstructured.Unstructured{existingUser("u-abc12", "alice", "alice")},
			}
			eff, exec, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
			require.NoError(t, err)
			require.NotNil(t, exec)
			assert.Contains(t, eff.Warnings, "the username was not checked against the existing users because they could not be listed; Rancher refuses a username in use")
			assert.Equal(t, 1, client.userListCalls)
			assert.Equal(t, 1, client.userCreateCalls, "the dry-run create is sent")
		})
	}
}

// TestCreateStopsWhenTheContextEndsDuringTheUserList asserts that a
// cancelled run does not read a failed list as one the caller may not make.
func TestCreateStopsWhenTheContextEndsDuringTheUserList(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	client := &fakeUserClient{userPreviewName: "u-preview1", userListErr: context.Canceled}
	cmd := NewCreate(stubUserFactory{c: client}, nil, fakeSrc{body: []byte("correctHorseBattery1\n")}).(runtime.MutatingCommand)
	_, _, err := cmd.Plan(ctx, planInput("alice"))
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, client.userCreateCalls)
}
