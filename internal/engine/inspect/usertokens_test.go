package inspect

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// tokenCanary is a value that stands for a credential: no output of inspect
// user has it.
const tokenCanary = "canary-credential-value"

func extTokenObj(name string, spec, status map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "ext.cattle.io/v1", "kind": "Token",
		"metadata": map[string]any{"name": name},
		"spec":     spec,
		"status":   status,
	}}
}

func v3TokenObj(name string, fields map[string]any) *unstructured.Unstructured {
	obj := map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "Token",
		"metadata": map[string]any{"name": name},
	}
	maps.Copy(obj, fields)
	return &unstructured.Unstructured{Object: obj}
}

func tokenList(items ...*unstructured.Unstructured) *unstructured.UnstructuredList {
	l := &unstructured.UnstructuredList{}
	for _, i := range items {
		l.Items = append(l.Items, *i)
	}
	return l
}

// userWithNoRolesClient is a client for u-abc that has no bindings. A test of
// the tokens section then reads only what it sets.
func userWithNoRolesClient() *fakeClient {
	userKind, grbKind, crtbKind, prtbKind, _ := userGVR()
	return newFakeClient().
		withObject(userKind.GVR, "", "u-abc", testUserObj("u-abc", "Jane", "jane", "local://u-abc")).
		withGetErr(userAttrGVR, "", "u-abc", clierr.New(clierr.CodeNotFound, "not found")).
		withList(grbKind.GVR, &unstructured.UnstructuredList{}).
		withList(crtbKind.GVR, &unstructured.UnstructuredList{}).
		withList(prtbKind.GVR, &unstructured.UnstructuredList{})
}

func runInspectUser(t *testing.T, c *fakeClient) (userResult, string, []string) {
	t.Helper()
	res, err := newUserCmdFake(c).Execute(t.Context(), input{args: []string{"u-abc"}}, nil)
	require.NoError(t, err)
	r, ok := res.Data.(userResult)
	require.True(t, ok)
	return r, res.Text, res.Warnings
}

// TestInspectUserListsTheTokensOfBothKindsByTheirLabels asserts each kind is
// listed once, by the label its row names with the user's id, and that the
// fields of each kind are read from where that kind keeps them: spec and
// status for the ext.cattle.io Token, the object root for the v3 Token.
func TestInspectUserListsTheTokensOfBothKindsByTheirLabels(t *testing.T) {
	ext, ok := kinds.ByKey("token")
	require.True(t, ok)
	v3, ok := kinds.ByKey("managementtoken")
	require.True(t, ok)
	c := userWithNoRolesClient().
		withList(ext.GVR, tokenList(
			extTokenObj("token-b", map[string]any{"description": "ci job", "kind": "kubeconfig", "clusterName": "c-1", "enabled": false},
				map[string]any{"expired": true, "expiresAt": "2026-01-01T00:00:00Z", "lastUsedAt": "2025-12-31T00:00:00Z"}),
			extTokenObj("token-a", map[string]any{"userID": "u-abc"}, map[string]any{}),
		)).
		withList(v3.GVR, tokenList(
			v3TokenObj("token-z", map[string]any{"authProvider": "local", "expiresAt": "2027-01-01T00:00:00Z", "lastUsedAt": "2026-12-01T00:00:00Z", "description": "login"}),
		))

	r, text, warnings := runInspectUser(t, c)

	assert.Equal(t, []string{ext.UserLabel + "=u-abc", v3.UserLabel + "=u-abc"}, listSelectorsOf(c, ext, v3))
	require.NotNil(t, r.Tokens.Token)
	assert.Equal(t, 2, r.Tokens.Token.Total)
	assert.Equal(t, []userToken{
		{Name: "token-a", Enabled: true, neverExpires: true},
		{Name: "token-b", Description: "ci job", Kind: "kubeconfig", ClusterName: "c-1", Enabled: false, Expired: true,
			ExpiresAt: "2026-01-01T00:00:00Z", LastUsedAt: "2025-12-31T00:00:00Z"},
	}, r.Tokens.Token.Items, "sorted by name; an absent enabled field is enabled")
	require.NotNil(t, r.Tokens.ManagementToken)
	assert.Equal(t, []userToken{
		{Name: "token-z", Description: "login", AuthProvider: "local", Enabled: true,
			ExpiresAt: "2027-01-01T00:00:00Z", LastUsedAt: "2026-12-01T00:00:00Z"},
	}, r.Tokens.ManagementToken.Items)
	assert.Empty(t, r.Degraded)
	assert.Empty(t, warnings)

	assert.Contains(t, text, "\nTOKENS\n  TOKEN\n    token-a  no expiry\n    token-b  expires 2026-01-01T00:00:00Z  last used 2025-12-31T00:00:00Z  cluster c-1  [expired]  [disabled]  ci job\n")
	assert.Contains(t, text, "  MANAGEMENT-TOKEN\n    token-z  expires 2027-01-01T00:00:00Z  last used 2026-12-01T00:00:00Z  login\n")
}

// listSelectorsOf returns the selector of the one list of each kind, in the
// order of the kinds, and fails when a kind was listed other than once.
func listSelectorsOf(c *fakeClient, ks ...kinds.Kind) []string {
	var out []string
	for _, k := range ks {
		var sel []string
		for i, gvr := range c.listGVRs {
			if gvr == k.GVR {
				sel = append(sel, c.listSelectors[i])
			}
		}
		out = append(out, strings.Join(sel, "|"))
	}
	return out
}

// tokenRowsOf decodes the JSON of a result and returns the rows of data.tokens
// for one kind, each as the map a caller reads.
func tokenRowsOf(t *testing.T, data any, kind string) []map[string]any {
	t.Helper()
	raw, err := json.Marshal(data)
	require.NoError(t, err)
	var wire struct {
		Tokens map[string]struct {
			Items []map[string]any `json:"items"`
		} `json:"tokens"`
	}
	require.NoError(t, json.Unmarshal(raw, &wire))
	return wire.Tokens[kind].Items
}

// TestInspectUserTokenRowsAlwaysHaveEnabledAndExpired asserts every token row
// of both kinds has enabled and expired in the JSON, true or false: a disabled
// token and a token that has not expired are written, never left out.
func TestInspectUserTokenRowsAlwaysHaveEnabledAndExpired(t *testing.T) {
	ext, _ := kinds.ByKey("token")
	v3, _ := kinds.ByKey("managementtoken")
	c := userWithNoRolesClient().
		withList(ext.GVR, tokenList(
			extTokenObj("token-a", map[string]any{"enabled": false}, map[string]any{"expired": true}),
			extTokenObj("token-b", map[string]any{}, map[string]any{}),
		)).
		withList(v3.GVR, tokenList(
			v3TokenObj("token-y", map[string]any{"enabled": false}),
			v3TokenObj("token-z", map[string]any{}),
		))
	res, err := newUserCmdFake(c).Execute(t.Context(), input{args: []string{"u-abc"}}, nil)
	require.NoError(t, err)

	extRows := tokenRowsOf(t, res.Data, "token")
	require.Len(t, extRows, 2)
	assert.Equal(t, false, extRows[0]["enabled"])
	assert.Equal(t, true, extRows[0]["expired"])
	assert.Equal(t, true, extRows[1]["enabled"])
	assert.Equal(t, false, extRows[1]["expired"])
	v3Rows := tokenRowsOf(t, res.Data, "managementToken")
	require.Len(t, v3Rows, 2)
	assert.Equal(t, false, v3Rows[0]["enabled"])
	assert.Equal(t, false, v3Rows[0]["expired"])
	assert.Equal(t, true, v3Rows[1]["enabled"])
	assert.Equal(t, false, v3Rows[1]["expired"])
}

// v3TokenCreated is a v3 token created age ago with the given ttl in
// milliseconds and the stored expired field the test sets. A token with a ttl
// has the expiresAt Rancher writes after it creates the token.
func v3TokenCreated(name string, age time.Duration, ttlMillis int64, stored bool) *unstructured.Unstructured {
	obj := v3TokenObj(name, map[string]any{"ttl": ttlMillis, "expired": stored})
	created := time.Now().Add(-age).UTC().Truncate(time.Second)
	obj.SetCreationTimestamp(metav1.NewTime(created))
	if ttlMillis != 0 {
		_ = unstructured.SetNestedField(obj.Object, created.Add(time.Duration(ttlMillis)*time.Millisecond).Format(time.RFC3339), "expiresAt")
	}
	return obj
}

// TestInspectUserV3TokenExpiryIsWorkedOutFromItsTTL asserts the expired field
// of a v3 token row follows the rule of Rancher's v3 Token: its ttl against its
// creation time, with a ttl of 0 never expiring. The stored expired field is
// never read: a token past its ttl is expired whatever the stored field says,
// and a token within its ttl is not, even when the field says it is. For an ext
// token, expired is the status field the server sets. The text says no expiry
// only for a token that has none. A token with a ttl and no expiresAt prints no
// expiry word, and never reads "no expiry" next to "[expired]".
func TestInspectUserV3TokenExpiryIsWorkedOutFromItsTTL(t *testing.T) {
	ext, _ := kinds.ByKey("token")
	v3, _ := kinds.ByKey("managementtoken")
	hour := int64(time.Hour / time.Millisecond)
	c := userWithNoRolesClient().
		withList(v3.GVR, tokenList(
			v3TokenCreated("token-a-past-ttl", 2*time.Hour, hour, false),
			v3TokenCreated("token-b-within-ttl", time.Minute, hour, true),
			v3TokenCreated("token-c-no-ttl", 1000*time.Hour, 0, true),
			func() *unstructured.Unstructured {
				obj := v3TokenCreated("token-e-ttl-no-expires-at", 2*time.Hour, hour, false)
				unstructured.RemoveNestedField(obj.Object, "expiresAt")
				return obj
			}(),
		)).
		withList(ext.GVR, tokenList(
			extTokenObj("token-d", map[string]any{}, map[string]any{"expired": true}),
		))
	r, text, _ := runInspectUser(t, c)

	require.NotNil(t, r.Tokens.ManagementToken)
	got := map[string]bool{}
	for _, tok := range r.Tokens.ManagementToken.Items {
		got[tok.Name] = tok.Expired
	}
	assert.Equal(t, map[string]bool{"token-a-past-ttl": true, "token-b-within-ttl": false, "token-c-no-ttl": false, "token-e-ttl-no-expires-at": true}, got)
	require.NotNil(t, r.Tokens.Token)
	assert.True(t, r.Tokens.Token.Items[0].Expired, "the ext token keeps the field the server sets")
	assert.Contains(t, text, "    token-a-past-ttl  expires ")
	assert.Contains(t, text, "  [expired]\n    token-b-within-ttl  expires ")
	assert.Contains(t, text, "    token-c-no-ttl  no expiry\n")
	assert.Contains(t, text, "    token-e-ttl-no-expires-at  [expired]\n", "a token with a ttl and no expiresAt has no expiry word")
	assert.NotContains(t, text, "token-a-past-ttl  no expiry")
	assert.NotContains(t, text, "token-e-ttl-no-expires-at  no expiry")
}

// TestInspectUserTokensNeverHoldACredential asserts no credential field of the
// token objects (the token value, its hash or the bearer token) reaches the
// result, in the data or in the text.
func TestInspectUserTokensNeverHoldACredential(t *testing.T) {
	ext, _ := kinds.ByKey("token")
	v3, _ := kinds.ByKey("managementtoken")
	c := userWithNoRolesClient().
		withList(ext.GVR, tokenList(extTokenObj("token-a",
			map[string]any{"description": "ci", "userPrincipal": map[string]any{"name": tokenCanary}},
			map[string]any{"bearerToken": tokenCanary, "value": tokenCanary, "hash": tokenCanary}))).
		withList(v3.GVR, tokenList(v3TokenObj("token-z", map[string]any{"token": tokenCanary, "userPrincipal": map[string]any{"name": tokenCanary}})))

	res, err := newUserCmdFake(c).Execute(t.Context(), input{args: []string{"u-abc"}}, nil)
	require.NoError(t, err)
	wire, err := json.Marshal(res.Data)
	require.NoError(t, err)
	assert.NotContains(t, string(wire), tokenCanary)
	assert.NotContains(t, res.Text, tokenCanary)
	extRows := tokenRowsOf(t, res.Data, "token")
	require.Len(t, extRows, 1)
	assert.Equal(t, "token-a", extRows[0]["name"], "the tokens are listed")
	v3Rows := tokenRowsOf(t, res.Data, "managementToken")
	require.Len(t, v3Rows, 1)
	assert.Equal(t, "token-z", v3Rows[0]["name"])
}

// TestInspectUserTokenListFailureDegradesOnlyThatKind asserts a refused list of
// one kind leaves it out of the data, shows it as unavailable in the text,
// records it in degraded with the code and a warning, and keeps the other kind.
func TestInspectUserTokenListFailureDegradesOnlyThatKind(t *testing.T) {
	ext, _ := kinds.ByKey("token")
	v3, _ := kinds.ByKey("managementtoken")
	for _, tc := range []struct {
		name      string
		failed    kinds.Kind
		section   string
		nilKind   func(userResult) bool
		keptKind  func(userResult) bool
		wantInTxt string
	}{
		{"ext", ext, "token", func(r userResult) bool { return r.Tokens.Token == nil },
			func(r userResult) bool { return r.Tokens.ManagementToken != nil }, "  TOKEN: unavailable\n  MANAGEMENT-TOKEN: none\n"},
		{"v3", v3, "managementToken", func(r userResult) bool { return r.Tokens.ManagementToken == nil },
			func(r userResult) bool { return r.Tokens.Token != nil }, "  TOKEN: none\n  MANAGEMENT-TOKEN: unavailable\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := userWithNoRolesClient().withListErr(tc.failed.GVR, clierr.New(clierr.CodeRBAC, "forbidden"))
			r, text, warnings := runInspectUser(t, c)
			assert.True(t, tc.nilKind(r), "the unreadable kind is left out, never an empty list")
			assert.True(t, tc.keptKind(r))
			assert.Equal(t, []sectionOutcome{{Section: tc.section, State: "unavailable", Code: clierr.CodeRBAC}}, r.Degraded)
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], tc.section+" unavailable")
			assert.Contains(t, text, tc.wantInTxt)
		})
	}
}

// TestInspectUserTokenListCutsAtTheLimit asserts a kind with more tokens than
// the limit lists the first ones by name with the total, says so in a warning
// and in the text, and names the command that lists them all.
func TestInspectUserTokenListCutsAtTheLimit(t *testing.T) {
	v3, _ := kinds.ByKey("managementtoken")
	var items []*unstructured.Unstructured
	for i := range userTokenLimit + 5 {
		items = append(items, v3TokenObj(fmt.Sprintf("token-%03d", userTokenLimit+4-i), nil))
	}
	c := userWithNoRolesClient().withList(v3.GVR, tokenList(items...))
	r, text, warnings := runInspectUser(t, c)

	require.NotNil(t, r.Tokens.ManagementToken)
	assert.Equal(t, userTokenLimit+5, r.Tokens.ManagementToken.Total)
	require.Len(t, r.Tokens.ManagementToken.Items, userTokenLimit)
	assert.Equal(t, "token-000", r.Tokens.ManagementToken.Items[0].Name)
	assert.Equal(t, fmt.Sprintf("token-%03d", userTokenLimit-1), r.Tokens.ManagementToken.Items[userTokenLimit-1].Name)
	all := "rancher get management-tokens --user 'u-abc'"
	require.Len(t, warnings, 1)
	assert.Equal(t, "management-token: 25 of 30 tokens listed; list them all with: "+all, clierr.RemedyOpenersToWord(warnings[0]))
	assert.Contains(t, clierr.RemedyOpenersToWord(text), "    25 of 30 listed; list them all with: "+all+"\n")
}

// TestInspectUserTokensNoneForBothKinds asserts a user with no tokens shows an
// empty list of each kind, never an omitted one.
func TestInspectUserTokensNoneForBothKinds(t *testing.T) {
	r, text, warnings := runInspectUser(t, userWithNoRolesClient())
	require.NotNil(t, r.Tokens.Token)
	require.NotNil(t, r.Tokens.ManagementToken)
	assert.Zero(t, r.Tokens.Token.Total)
	assert.Empty(t, r.Tokens.Token.Items)
	assert.Empty(t, warnings)
	assert.Contains(t, text, "\nTOKENS\n  TOKEN: none\n  MANAGEMENT-TOKEN: none\n")

	raw, err := json.Marshal(r)
	require.NoError(t, err)
	var wire struct {
		Tokens map[string]struct {
			Total *int  `json:"total"`
			Items []any `json:"items"`
		} `json:"tokens"`
	}
	require.NoError(t, json.Unmarshal(raw, &wire))
	for _, kind := range []string{"token", "managementToken"} {
		list, ok := wire.Tokens[kind]
		require.True(t, ok, "data.tokens.%s is present", kind)
		require.NotNil(t, list.Total, "%s has a total", kind)
		assert.Zero(t, *list.Total)
		assert.NotNil(t, list.Items, "%s items is an empty array, never null", kind)
		assert.Empty(t, list.Items)
	}
}

// TestInspectUserTokenListCanceledPropagates asserts a list that fails because
// the caller canceled is the command's error, not a degraded section.
func TestInspectUserTokenListCanceledPropagates(t *testing.T) {
	ext, _ := kinds.ByKey("token")
	c := userWithNoRolesClient().withListErr(ext.GVR, context.Canceled)
	_, err := newUserCmdFake(c).Execute(t.Context(), input{args: []string{"u-abc"}}, nil)
	require.ErrorIs(t, err, context.Canceled)
}

// reviewKinds lists the kinds of the reviews the fake received, in order.
func reviewKinds(c *fakeClient) []engine.ReviewKind {
	var out []engine.ReviewKind
	for _, call := range c.reviewCalls {
		out = append(out, call.kind)
	}
	return out
}

// TestInspectUserExtTokensOfAnotherUserNeedTheListOfEveryResource asserts the
// ext.cattle.io tokens are left out of data.tokens and recorded in
// data.degraded with the code RBAC when the user is not the caller and the
// caller may not list every resource. Rancher then lists only the caller's own
// ext.cattle.io tokens, and the list of another user is always empty. The
// management.cattle.io v3 tokens still show. The access review asks for the
// verb list on every resource, with no group and no namespace.
func TestInspectUserExtTokensOfAnotherUserNeedTheListOfEveryResource(t *testing.T) {
	ext, _ := kinds.ByKey("token")
	v3, _ := kinds.ByKey("managementtoken")
	c := userWithNoRolesClient().
		withCaller("u-manager").
		withListEveryResource(false).
		withList(v3.GVR, tokenList(v3TokenObj("token-z", nil)))

	r, text, warnings := runInspectUser(t, c)

	assert.Nil(t, r.Tokens.Token, "the list of another user is not read as an empty list")
	require.NotNil(t, r.Tokens.ManagementToken)
	assert.Equal(t, 1, r.Tokens.ManagementToken.Total)
	assert.Equal(t, []sectionOutcome{{Section: "token", State: "unavailable", Code: clierr.CodeRBAC}}, r.Degraded)
	require.Len(t, warnings, 1)
	assert.Equal(t, "token unavailable: "+ownTokensOnlyMessage, warnings[0])
	assert.Contains(t, text, "  TOKEN: unavailable\n  MANAGEMENT-TOKEN\n    token-z")
	assert.False(t, c.listed(ext.GVR), "no list of ext.cattle.io tokens is sent")
	assert.Equal(t, []engine.ReviewKind{engine.ReviewSelfSubjectIdentity, engine.ReviewSelfSubjectAccess}, reviewKinds(c))
	assert.Equal(t, map[string]any{"resourceAttributes": map[string]any{"verb": "list", "resource": "*"}}, c.reviewCalls[1].spec)
}

// TestInspectUserExtTokensAreListedWhenTheCallerMayListEveryResource
// asserts the ext.cattle.io list is shown when the caller may list every
// resource, and when the user is the caller (Rancher lists the caller's own
// tokens whatever the caller may list; the access review is not asked).
func TestInspectUserExtTokensAreListedWhenTheCallerMayListEveryResource(t *testing.T) {
	ext, _ := kinds.ByKey("token")
	list := tokenList(extTokenObj("token-a", map[string]any{}, map[string]any{}))
	for _, tc := range []struct {
		name        string
		caller      string
		mayListAll  bool
		wantReviews []engine.ReviewKind
	}{
		{"another user and the caller may list every resource", "u-manager", true,
			[]engine.ReviewKind{engine.ReviewSelfSubjectIdentity, engine.ReviewSelfSubjectAccess}},
		{"the user is the caller and may not list every resource", "u-abc", false,
			[]engine.ReviewKind{engine.ReviewSelfSubjectIdentity}},
		{"the user is the caller and may list every resource", "u-abc", true,
			[]engine.ReviewKind{engine.ReviewSelfSubjectIdentity}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := userWithNoRolesClient().withCaller(tc.caller).withListEveryResource(tc.mayListAll).withList(ext.GVR, list)
			r, text, warnings := runInspectUser(t, c)
			require.NotNil(t, r.Tokens.Token)
			assert.Equal(t, 1, r.Tokens.Token.Total)
			assert.Empty(t, r.Degraded)
			assert.Empty(t, warnings)
			assert.Contains(t, text, "  TOKEN\n    token-a")
			assert.Equal(t, tc.wantReviews, reviewKinds(c))
		})
	}
}

// TestInspectUserExtTokensAreLeftOutWhenAReviewFails asserts a review that
// fails, the one that reports the caller or the one that asks about listing
// every resource, leaves the ext.cattle.io tokens out of data.tokens and
// records them in data.degraded, even when the other review succeeds and says
// the caller may list every resource: never an empty list and never a list
// read as allowed. A review the server refuses is recorded in data.degraded
// with the code of the refusal.
func TestInspectUserExtTokensAreLeftOutWhenAReviewFails(t *testing.T) {
	ext, _ := kinds.ByKey("token")
	list := tokenList(extTokenObj("token-a", map[string]any{}, map[string]any{}))
	refused := engine.ReviewResponse{Status: 403, Mapped: clierr.New(clierr.CodeRBAC, "forbidden")}
	for _, tc := range []struct {
		name     string
		setup    func(*fakeClient) *fakeClient
		wantCode string
	}{
		{"the identity review fails", func(c *fakeClient) *fakeClient {
			return c.withReview(engine.ReviewSelfSubjectIdentity, engine.ReviewResponse{}, clierr.New(clierr.CodeGeneric, "connection reset"))
		}, clierr.CodeGeneric},
		{"the identity review is refused", func(c *fakeClient) *fakeClient {
			return c.withReview(engine.ReviewSelfSubjectIdentity, refused, nil)
		}, clierr.CodeRBAC},
		{"the access review fails", func(c *fakeClient) *fakeClient {
			return c.withReview(engine.ReviewSelfSubjectAccess, engine.ReviewResponse{}, clierr.New(clierr.CodeGeneric, "connection reset"))
		}, clierr.CodeGeneric},
		{"the access review is refused", func(c *fakeClient) *fakeClient {
			return c.withReview(engine.ReviewSelfSubjectAccess, refused, nil)
		}, clierr.CodeRBAC},
		{"the access review answers without an object", func(c *fakeClient) *fakeClient {
			return c.withReview(engine.ReviewSelfSubjectAccess, engine.ReviewResponse{Status: 200}, nil)
		}, clierr.CodeGeneric},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.setup(userWithNoRolesClient().withCaller("u-manager").withListEveryResource(true).withList(ext.GVR, list))
			r, text, warnings := runInspectUser(t, c)
			assert.Nil(t, r.Tokens.Token)
			assert.Equal(t, []sectionOutcome{{Section: "token", State: "unavailable", Code: tc.wantCode}}, r.Degraded)
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], "token unavailable: cannot ")
			assert.Contains(t, text, "  TOKEN: unavailable\n")
			assert.False(t, c.listed(ext.GVR), "no list of ext.cattle.io tokens is sent")
		})
	}
}

// TestInspectUserExtTokenReviewCanceledPropagates asserts a review that fails
// because the caller canceled is the command's error, not a degraded section.
func TestInspectUserExtTokenReviewCanceledPropagates(t *testing.T) {
	for _, kind := range []engine.ReviewKind{engine.ReviewSelfSubjectIdentity, engine.ReviewSelfSubjectAccess} {
		t.Run(string(kind), func(t *testing.T) {
			c := userWithNoRolesClient().withCaller("u-manager").withListEveryResource(true).withReview(kind, engine.ReviewResponse{}, context.Canceled)
			_, err := newUserCmdFake(c).Execute(t.Context(), input{args: []string{"u-abc"}}, nil)
			require.ErrorIs(t, err, context.Canceled)
		})
	}
}

// TestUserTokenHoldsOnlyPlainFields asserts every field of userToken is a
// string or a bool. A row then cannot carry a copy of a token object, or a
// map, slice or nested object of one, which would carry its credential fields.
func TestUserTokenHoldsOnlyPlainFields(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[userToken]()
	for field := range typ.Fields() {
		assert.Contains(t, []reflect.Kind{reflect.String, reflect.Bool}, field.Type.Kind(),
			"userToken.%s is a %s: a token row has strings and bools read by path, never a copy of the object", field.Name, field.Type.Kind())
	}
}

// TestInspectUserListsEveryKindWithAUserLabel asserts inspect user lists
// exactly the kinds whose rows have a UserLabel. A new kind with a UserLabel
// fails this test until inspect user lists it.
func TestInspectUserListsEveryKindWithAUserLabel(t *testing.T) {
	t.Parallel()
	var listed, labeled []string
	for _, k := range userTokenKinds() {
		listed = append(listed, k.key)
	}
	for _, k := range kinds.All() {
		if k.UserLabel != "" {
			labeled = append(labeled, k.Key)
		}
	}
	assert.ElementsMatch(t, labeled, listed)
}

// optionalBoolAllowlist names the *bool fields of the result types of this
// package that are omitted when empty, each with the reason an absent value is
// not the same as false or true.
var optionalBoolAllowlist = map[string]string{
	"userIdentity.NeedsRefresh": "Rancher's UserAttribute has no default for it: absent means the cache never recorded it",
	"agentStatus.Connected":     "a condition the cluster object does not carry has no value, and none is invented",
	"agentStatus.Ready":         "a condition the cluster object does not carry has no value, and none is invented",
}

// omitsEmpty reports whether a json tag leaves out an empty value: omitempty,
// or omitzero, which leaves a nil pointer out the same way.
func omitsEmpty(tag string) bool {
	return strings.Contains(tag, "omitempty") || strings.Contains(tag, "omitzero")
}

// TestOptionalBoolsOfResultsAreListed asserts every *bool field of a type of
// this package with an omitempty or omitzero JSON tag has a row in optionalBoolAllowlist
// with its reason, and every row names such a field. A field whose absence
// Rancher defines as a value (a user with no enabled field is enabled) is a
// bool that is always written.
func TestOptionalBoolsOfResultsAreListed(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	found := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := spec.Type.(*ast.StructType)
			if !ok {
				return true
			}
			for _, field := range st.Fields.List {
				star, ok := field.Type.(*ast.StarExpr)
				if !ok || field.Tag == nil {
					continue
				}
				if id, ok := star.X.(*ast.Ident); !ok || id.Name != "bool" {
					continue
				}
				tag, err := strconv.Unquote(field.Tag.Value)
				require.NoError(t, err)
				if !omitsEmpty(reflect.StructTag(tag).Get("json")) {
					continue
				}
				for _, ident := range field.Names {
					found[spec.Name.Name+"."+ident.Name] = true
				}
			}
			return true
		})
	}
	for _, key := range slices.Sorted(maps.Keys(found)) {
		_, listed := optionalBoolAllowlist[key]
		assert.True(t, listed, "%s is a *bool omitted when empty: write it as a bool, or add it to optionalBoolAllowlist with the reason an absent value differs from false", key)
	}
	for key := range optionalBoolAllowlist {
		assert.True(t, found[key], "optionalBoolAllowlist row %s names no such field", key)
	}
}
