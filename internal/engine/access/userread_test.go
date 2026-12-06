package access

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/clierr"
)

func forbidden(what string) error {
	return clierr.New(clierr.CodeRBAC, what+` is forbidden: User "u-owner" cannot get resource "users"`)
}

// TestFindRancherUserRefusedReads asserts what a refused read of users
// leaves of each --as value: a value shaped like a user id whose read was
// refused, and local://<id> of any id whose read and list were both
// refused, continue unread with the typed id; a value whose read answered
// NOT_FOUND never continues, even shaped like an id, because the server
// said no user has that id; a list that fails for any reason but a refusal
// is returned as it is; any other value, a real user id of another shape
// included, fails with the refusal and the remedy.
func TestFindRancherUserRefusedReads(t *testing.T) {
	t.Parallel()
	refusedGet := func(name string) *fakeClient {
		return &fakeClient{GetErrFor: map[string]error{name: forbidden(`users.management.cattle.io "` + name + `"`)},
			ListErr: forbidden("users.management.cattle.io")}
	}
	got, err := findRancherUser(t.Context(), refusedGet("u-7q9kc"), "u-7q9kc", "c-phmj7")
	require.NoError(t, err)
	assert.Equal(t, rancherUser{ID: "u-7q9kc", Typed: "u-7q9kc", Unread: true}, got)
	assert.Equal(t, AccessSubject{Kind: KindUser, Name: "u-7q9kc", ID: "u-7q9kc"}, got.subject())

	got, err = findRancherUser(t.Context(), refusedGet("u-wrljjwo3n7"), "local://u-wrljjwo3n7", "c-phmj7")
	require.NoError(t, err)
	assert.Equal(t, rancherUser{ID: "u-wrljjwo3n7", PrincipalIDs: []string{"local://u-wrljjwo3n7"}, Typed: "local://u-wrljjwo3n7", Unread: true}, got,
		"local://<id> continues whatever the id's shape")

	notFoundThenRefused := &fakeClient{ListErr: forbidden("users.management.cattle.io")}
	_, err = findRancherUser(t.Context(), notFoundThenRefused, "u-7q9kc", "c-phmj7")
	require.ErrorContains(t, err, `the CLI could not read users to find "u-7q9kc"`)
	got, err = findRancherUser(t.Context(), notFoundThenRefused, "local://u-7q9kc", "c-phmj7")
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeNotFound, ce.Code, "local://<id> is read by id first, and NOT_FOUND ends it")
	assert.Equal(t, rancherUser{}, got)

	listFails := &fakeClient{GetErrFor: map[string]error{"u-7q9kc": forbidden(`users.management.cattle.io "u-7q9kc"`)},
		ListErr: clierr.Retryable(clierr.CodeGeneric, "LIST users: 503 Service Unavailable")}
	got, err = findRancherUser(t.Context(), listFails, "local://u-7q9kc", "c-phmj7")
	require.ErrorContains(t, err, "503 Service Unavailable")
	require.NotContains(t, err.Error(), "pass the user id", "only a refusal carries the remedy")
	assert.False(t, got.Unread, "only a refused list lets local://<id> continue")

	for _, raw := range []string{"alice", "u-abc12", "u-wrljjwo3n7", "user-AB"} {
		_, err := findRancherUser(t.Context(), refusedGet(raw), raw, "c-phmj7")
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, raw)
		assert.Equal(t, clierr.CodeRBAC, ce.Code, raw)
		assert.Equal(t, `users.management.cattle.io "`+raw+`" is forbidden: User "u-owner" cannot get resource "users"; the CLI could not read users to find "`+raw+
			`"; pass the user id as local://<id> (the id is the name of the User object, for example u-lpnxw); `+
			`a cluster member can read the user ids, not the usernames, from the MEMBER column of: `+
			clierr.Rancher+` get clusterroletemplatebindings --cluster 'c-phmj7'; a project member can read them from the MEMBER column of: `+
			clierr.Rancher+` get projectroletemplatebindings --project <project> --cluster 'c-phmj7'; an administrator can list ids with: `+clierr.Rancher+` get users`, ce.Message, raw)
	}
	for _, raw := range []string{"github_user://1", "local://Not_An_Object_Name"} {
		_, err := findRancherUser(t.Context(), refusedGet("x"), raw, "")
		require.ErrorContains(t, err, "get clusterroletemplatebindings --cluster <cluster>", raw)
		require.ErrorContains(t, err, "get projectroletemplatebindings --project <project> --cluster <cluster>", raw)
	}

	other := &fakeClient{GetErr: clierr.Retryable(clierr.CodeGeneric, "GET users: 503 Service Unavailable")}
	_, err = findRancherUser(t.Context(), other, "u-7q9kc", "c-phmj7")
	require.ErrorContains(t, err, "503 Service Unavailable")
	require.NotContains(t, err.Error(), "pass the user id", "only a refusal carries the remedy")
}

// TestReadCandidateUserOutcomes asserts the three answers of a binding
// user's read and that any other failure is returned.
func TestReadCandidateUserOutcomes(t *testing.T) {
	t.Parallel()
	local := &fakeClient{
		Objects:   map[string]*unstructured.Unstructured{"u-abc12": userObj("u-abc12", "alice", "Alice", "local://u-abc12")},
		GetErrFor: map[string]error{"kube-apiserver": forbidden(`users.management.cattle.io "kube-apiserver"`), "bad": errors.New("boom")},
	}
	u, read, err := readCandidateUser(t.Context(), local, "u-abc12")
	require.NoError(t, err)
	assert.Equal(t, candidateUserRead, read)
	assert.Equal(t, "u-abc12", u.GetName())
	_, read, err = readCandidateUser(t.Context(), local, "nobody")
	require.NoError(t, err)
	assert.Equal(t, candidateUserNotFound, read)
	_, read, err = readCandidateUser(t.Context(), local, "kube-apiserver")
	require.NoError(t, err)
	assert.Equal(t, candidateUserRefused, read)
	_, _, err = readCandidateUser(t.Context(), local, "bad")
	require.ErrorContains(t, err, "boom")
}

// TestResolveCandidateRefusedReadsKeepTheBindingName asserts a refused read
// of the user keeps the binding name under the arbitrary-user rule, marked
// unread, and a refused read of the cached groups keeps the Rancher user
// with the two system groups.
func TestResolveCandidateRefusedReadsKeepTheBindingName(t *testing.T) {
	t.Parallel()
	local := &fakeClient{GetErrFor: map[string]error{"kube-apiserver": forbidden(`users.management.cattle.io "kube-apiserver"`)}}
	got, err := resolveCandidate(t.Context(), local, attrsFor(local), candidate{Kind: KindUser, Name: "kube-apiserver"})
	require.NoError(t, err)
	assert.Equal(t, candidateIdentity{
		Subject: AccessSubject{Kind: KindUser, Name: "kube-apiserver"}, GroupsFrom: GroupsAuthenticatedOnly,
		Groups: []string{authenticatedGroup}, UserUnread: true,
	}, got)
	assert.True(t, got.groupsUnknown())

	read := &fakeClient{Objects: map[string]*unstructured.Unstructured{"u-abc12": userObj("u-abc12", "alice", "Alice", "local://u-abc12")}, AttrRefusal: attrNoRight}
	got, err = resolveCandidate(t.Context(), read, attrsFor(read), candidate{Kind: KindUser, Name: "u-abc12"})
	require.NoError(t, err)
	assert.Equal(t, AccessSubject{Kind: KindUser, Name: "u-abc12", ID: "u-abc12", DisplayName: "Alice", Username: "alice"}, got.Subject)
	assert.Equal(t, GroupsRancherUserAttribute, got.GroupsFrom)
	assert.Equal(t, []string{authenticatedGroup, cattleAuthenticated}, got.Groups)
	require.NotNil(t, got.GroupsUnavailable)
	assert.Equal(t, clierr.CodeRBAC, got.GroupsUnavailable.Code)
	assert.True(t, got.groupsUnknown())
}
