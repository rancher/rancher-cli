package resources

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	usercomplete "github.com/rancher/rancher-cli/internal/engine/user/complete"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/completion/completiontest"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// userFlagClient returns tokens for the token list, and the users it has for a
// read of one user and for the list that the lookup of a typed username makes
// (or userErr for either). It records the selector of each token list.
type userFlagClient struct {
	memClient
	tokens  []unstructured.Unstructured
	users   []unstructured.Unstructured
	userErr error
	listErr error
}

func (c *userFlagClient) isUsers(gvr schema.GroupVersionResource) bool {
	return gvr.Resource == "users"
}

func (c *userFlagClient) List(_ context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	if c.isUsers(gvr) {
		if c.userErr != nil {
			return nil, c.userErr
		}
		return &unstructured.UnstructuredList{Items: c.users}, nil
	}
	c.listNS = append(c.listNS, ns)
	c.listSelector = append(c.listSelector, selector)
	if c.listErr != nil {
		return nil, c.listErr
	}
	return &unstructured.UnstructuredList{Items: c.tokens}, nil
}

func (c *userFlagClient) Get(_ context.Context, gvr schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
	if !c.isUsers(gvr) {
		return nil, clierr.New(clierr.CodeNotFound, name+" not found")
	}
	if c.userErr != nil {
		return nil, c.userErr
	}
	for i := range c.users {
		if c.users[i].GetName() == name {
			return &c.users[i], nil
		}
	}
	return nil, clierr.New(clierr.CodeNotFound, name+" not found")
}

func tokenKinds(t *testing.T) []kinds.Kind {
	t.Helper()
	return []kinds.Kind{mustKind(t, "token"), mustKind(t, "managementtoken")}
}

func userNamed(id, username, display string) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": id}, "username": username, "displayName": display,
	}}
}

func userFlagInput(args []string, id string, selector string) input {
	in := input{args: args, s: map[string]string{FlagUser: id}, isSet: map[string]bool{FlagUser: true}}
	if selector != "" {
		in.s[FlagSelector] = selector
	}
	return in
}

// TestGetUserFlagListsByTheLabelOfTheRow asserts --user lists a token kind by
// the label its row names, joined with a typed --selector, and that a get
// without the flag sends the selector alone.
func TestGetUserFlagListsByTheLabelOfTheRow(t *testing.T) {
	t.Parallel()
	for _, k := range tokenKinds(t) {
		t.Run(k.Key, func(t *testing.T) {
			t.Parallel()
			require.NotEmpty(t, k.UserLabel)
			client := &userFlagClient{tokens: []unstructured.Unstructured{userObj("token-a", nil)}}
			cmd := NewGet(k, &recFactory{client: client})

			res := execGet(t, cmd, userFlagInput(nil, "u-abc", ""))
			assert.Equal(t, []string{k.UserLabel + "=u-abc"}, client.listSelector)
			tbl, ok := res.Data.(table)
			require.True(t, ok)
			assert.Len(t, tbl.items, 1)

			client.listSelector = nil
			execGet(t, cmd, userFlagInput(nil, "u-abc", "app=web"))
			assert.Equal(t, []string{k.UserLabel + "=u-abc,app=web"}, client.listSelector)

			client.listSelector = nil
			execGet(t, cmd, input{s: map[string]string{FlagSelector: "app=web"}})
			assert.Equal(t, []string{"app=web"}, client.listSelector, "no --user adds no requirement")
		})
	}
}

// TestGetUserFlagIsOnTheKindsWithAUserLabel asserts --user is a flag of the
// generated get of every kind with a UserLabel and of no other kind, with a
// description that names the kind's plural.
func TestGetUserFlagIsOnTheKindsWithAUserLabel(t *testing.T) {
	t.Parallel()
	for _, k := range kinds.All() {
		flags := NewGet(k, &recFactory{}).Describe().Flags
		var found *runtime.ArgSpec
		for i := range flags {
			if flags[i].Name == FlagUser {
				found = &flags[i]
			}
		}
		if k.UserLabel == "" {
			assert.Nil(t, found, "%s has no UserLabel and must not have --%s", k.Key, FlagUser)
			continue
		}
		require.NotNil(t, found, "%s has a UserLabel and must have --%s", k.Key, FlagUser)
		assert.Equal(t, "string", found.Type)
		assert.Contains(t, found.Desc, kinds.Plural(k.Name))
	}
}

// TestGetUserFlagRefusals asserts a typed --user that cannot be used is a
// VALIDATION error before any request: on a get of one object, empty, and with
// a value that would add a requirement to the selector. Each row runs the
// command through the runtime pipeline. The empty value then shows the refusal
// the pipeline prints for every flag that may be omitted.
func TestGetUserFlagRefusals(t *testing.T) {
	t.Parallel()
	getUsers := clierr.NewCommand("get users").String()
	whereTheIDIs := "the id is the NAME column of: " + getUsers
	cases := map[string]struct {
		in   input
		want string
		then string
	}{
		"named get":       {userFlagInput([]string{"token-a"}, "u-abc", ""), "--user does not apply to a get of one token; it returns that object, and the flag filters a list", ""},
		"several names":   {userFlagInput([]string{"token-a", "token-b"}, "u-abc", ""), "get token: --user does not apply to a get of named tokens; it returns those objects, and the flag filters a list", ""},
		"empty":           {userFlagInput(nil, "", ""), "--user is empty; pass a value or omit --user", ""},
		"second selector": {userFlagInput(nil, "u-abc,app=web", ""), "is not a user id", whereTheIDIs},
		"operator":        {userFlagInput(nil, "u-abc!=x", ""), "is not a user id", whereTheIDIs},
		"equals":          {userFlagInput(nil, "app=web", ""), "is not a user id", whereTheIDIs},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &userFlagClient{}
			cmd := NewGet(mustKind(t, "token"), &recFactory{client: client})
			var out, errOut bytes.Buffer
			_, ce := runtime.Run(t.Context(), cmd, c.in, runtime.IO{Out: &out, Err: &errOut, Format: "json"}, safety.Binding{})
			require.NotNil(t, ce)
			assert.Contains(t, ce.Message, c.want)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Message, c.then)
			assert.Empty(t, client.listSelector, "no request is sent")
		})
	}
}

// TestGetUserFlagValueThatCannotBeAnID asserts a --user value that is not a
// label value (a username with an at sign or a space, or one that is too long)
// is NOT_FOUND without any token list, names the user whose username it is
// when there is one, and sends no selector that the server would refuse.
func TestGetUserFlagValueThatCannotBeAnID(t *testing.T) {
	t.Parallel()
	alice := userNamed("u-abc", "alice@corp", "Alice A")
	for _, typed := range []string{"alice@corp", "Alice A", strings.Repeat("a", 64)} {
		for _, k := range tokenKinds(t) {
			t.Run(k.Key+"/"+typed, func(t *testing.T) {
				t.Parallel()
				client := &userFlagClient{users: []unstructured.Unstructured{alice}}
				cmd, _ := NewGet(k, &recFactory{client: client}).(runtime.ReadCommand)
				_, err := cmd.Execute(t.Context(), userFlagInput(nil, typed, ""), nil)
				ce := clierr.AsNotFound(err)
				require.NotNil(t, ce)
				assert.Empty(t, client.listSelector, "no token list is sent")
				if typed == "alice@corp" {
					assert.Equal(t, `no user has the id "alice@corp"; 'alice@corp' is the username of user u-abc`, ce.Message)
					require.Len(t, ce.Candidates, 1)
					assert.Equal(t, "u-abc", ce.Candidates[0].ID)
					return
				}
				if typed == "Alice A" {
					assert.Equal(t, `no user has the id "Alice A"; 'Alice A' is the display name of user u-abc`, ce.Message)
					require.Len(t, ce.Candidates, 1)
					assert.Equal(t, "u-abc", ce.Candidates[0].ID)
					return
				}
				assert.Equal(t, `no user has the id "`+typed+`"`, ce.Message)
				assert.Empty(t, ce.Candidates)
			})
		}
	}
}

// TestGetUserFlagValueThatCannotBeAnIDWithRefusedUserList asserts that when
// the list of users the lookup makes is refused, a --user value that cannot be
// an id is still NOT_FOUND, with no candidates and no token list.
func TestGetUserFlagValueThatCannotBeAnIDWithRefusedUserList(t *testing.T) {
	t.Parallel()
	for _, k := range tokenKinds(t) {
		t.Run(k.Key, func(t *testing.T) {
			t.Parallel()
			client := &userFlagClient{userErr: clierr.New(clierr.CodeRBAC, "forbidden")}
			cmd, _ := NewGet(k, &recFactory{client: client}).(runtime.ReadCommand)
			_, err := cmd.Execute(t.Context(), userFlagInput(nil, "alice@corp", ""), nil)
			ce := clierr.AsNotFound(err)
			require.NotNil(t, ce)
			assert.Equal(t, `no user has the id "alice@corp"`, ce.Message)
			assert.Empty(t, ce.Candidates)
			assert.Empty(t, client.listSelector, "no token list is sent")
		})
	}
}

// TestGetUserFlagEmptyListChecksTheUser asserts an empty list for a --user is
// NOT_FOUND when no user has the id, with the user whose username or display
// name is the typed text named in the message, and is an empty list when the
// user exists or the read of the user fails for another reason than a
// cancellation or a deadline, which is the command's error.
func TestGetUserFlagEmptyListChecksTheUser(t *testing.T) {
	t.Parallel()
	alice := userNamed("u-abc", "alice", "Alice A")
	k := mustKind(t, "managementtoken")

	t.Run("no such user", func(t *testing.T) {
		t.Parallel()
		cmd, _ := NewGet(k, &recFactory{client: &userFlagClient{users: []unstructured.Unstructured{alice}}}).(runtime.ReadCommand)
		_, err := cmd.Execute(t.Context(), userFlagInput(nil, "u-zzz", ""), nil)
		ce := clierr.AsNotFound(err)
		require.NotNil(t, ce)
		assert.Equal(t, `no user has the id "u-zzz"`, ce.Message)
		assert.Empty(t, ce.Candidates)
		assert.Equal(t, clierr.NewCommand("get users").String(), ce.Hint)
	})

	t.Run("a username", func(t *testing.T) {
		t.Parallel()
		cmd, _ := NewGet(k, &recFactory{client: &userFlagClient{users: []unstructured.Unstructured{alice}}}).(runtime.ReadCommand)
		_, err := cmd.Execute(t.Context(), userFlagInput(nil, "alice", ""), nil)
		ce := clierr.AsNotFound(err)
		require.NotNil(t, ce)
		assert.Equal(t, `no user has the id "alice"; 'alice' is the username of user u-abc`, ce.Message)
		require.Len(t, ce.Candidates, 1)
		assert.Equal(t, "u-abc", ce.Candidates[0].ID)
		assert.Equal(t, clierr.NewCommand("get user").Arg("u-abc").String(), ce.Hint)
	})

	t.Run("a user with no tokens", func(t *testing.T) {
		t.Parallel()
		cmd := NewGet(k, &recFactory{client: &userFlagClient{users: []unstructured.Unstructured{alice}}})
		res := execGet(t, cmd, userFlagInput(nil, "u-abc", ""))
		tbl, ok := res.Data.(table)
		require.True(t, ok)
		assert.Empty(t, tbl.items)
	})

	t.Run("the read of the user is refused", func(t *testing.T) {
		t.Parallel()
		client := &userFlagClient{userErr: clierr.New(clierr.CodeRBAC, "forbidden")}
		cmd := NewGet(k, &recFactory{client: client})
		res := execGet(t, cmd, userFlagInput(nil, "u-abc", ""))
		tbl, ok := res.Data.(table)
		require.True(t, ok)
		assert.Empty(t, tbl.items)
	})

	t.Run("the read of the user is canceled", func(t *testing.T) {
		t.Parallel()
		for name, userErr := range map[string]error{
			"canceled":          context.Canceled,
			"deadline exceeded": context.DeadlineExceeded,
		} {
			cmd, _ := NewGet(k, &recFactory{client: &userFlagClient{userErr: userErr}}).(runtime.ReadCommand)
			_, err := cmd.Execute(t.Context(), userFlagInput(nil, "u-abc", ""), nil)
			require.ErrorIs(t, err, userErr, name)
		}
	})

	t.Run("the context is done when the read of the user fails", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		cmd, _ := NewGet(k, &recFactory{client: &userFlagClient{userErr: clierr.New(clierr.CodeGeneric, "request failed")}}).(runtime.ReadCommand)
		_, err := cmd.Execute(ctx, userFlagInput(nil, "u-abc", ""), nil)
		require.Error(t, err)
	})

	t.Run("tokens found", func(t *testing.T) {
		t.Parallel()
		client := &userFlagClient{tokens: []unstructured.Unstructured{userObj("token-a", nil)}}
		cmd := NewGet(k, &recFactory{client: client})
		execGet(t, cmd, userFlagInput(nil, "u-zzz", ""))
		assert.Empty(t, client.getName, "the user is read only when the list is empty")
	})
}

// TestGetUserFlagAcceptsEveryIDItsCompletionOffers asserts every value the
// completion of --user offers is one the flag takes as a user id, for a user
// list with ids of every shape.
func TestGetUserFlagAcceptsEveryIDItsCompletionOffers(t *testing.T) {
	t.Parallel()
	names := []string{"u-abc", "a.b_c-d", strings.Repeat("a", 63), strings.Repeat("a", 64), "alice@corp", "-lead", "trail."}
	var items []string
	for _, n := range names {
		items = append(items, `{"metadata":{"name":"`+n+`"}}`)
	}
	srv := completiontest.NewFixed(t, `{"items":[`+strings.Join(items, ",")+`]}`)
	offered := usercomplete.UserIDFlagSource().Complete(t.Context(), srv.Conn(1), completion.Request{Flag: FlagUser}).Names
	require.NotEmpty(t, offered)
	assert.Less(t, len(offered), len(names), "a name the flag refuses is not offered")
	cmd := getCmd{k: mustKind(t, "token")}
	for _, id := range offered {
		got, notID, err := cmd.userFilter(userFlagInput(nil, id, ""), 0)
		require.NoError(t, err, id)
		assert.False(t, notID, "%q is offered and refused", id)
		assert.Equal(t, id, got)
	}
}

// TestGetUserFlagForACallerWhoCannotListOtherUsersTokens asserts what --user
// returns for another user when the server lets the caller list only their own
// tokens: the empty list the server returns, whether or not the caller can read
// users, and the server's refusal when it refuses the list. An id that no user
// has is still NOT_FOUND for a caller who can read users.
func TestGetUserFlagForACallerWhoCannotListOtherUsersTokens(t *testing.T) {
	t.Parallel()
	other := userNamed("u-other", "other", "Other")
	forbidden := clierr.New(clierr.CodeRBAC, "forbidden")
	emptyTable := func(t *testing.T, res runtime.Result) {
		t.Helper()
		tbl, ok := res.Data.(table)
		require.True(t, ok)
		assert.Empty(t, tbl.items)
	}

	t.Run("the list is empty and the caller can read users", func(t *testing.T) {
		t.Parallel()
		client := &userFlagClient{users: []unstructured.Unstructured{other}}
		res := execGet(t, NewGet(mustKind(t, "token"), &recFactory{client: client}), userFlagInput(nil, "u-other", ""))
		emptyTable(t, res)
		assert.Equal(t, []string{mustKind(t, "token").UserLabel + "=u-other"}, client.listSelector)
	})

	t.Run("the list is empty and the caller cannot read users", func(t *testing.T) {
		t.Parallel()
		client := &userFlagClient{userErr: forbidden}
		res := execGet(t, NewGet(mustKind(t, "token"), &recFactory{client: client}), userFlagInput(nil, "u-other", ""))
		emptyTable(t, res)
	})

	t.Run("the list is empty and no user has the id", func(t *testing.T) {
		t.Parallel()
		client := &userFlagClient{users: []unstructured.Unstructured{other}}
		cmd, _ := NewGet(mustKind(t, "token"), &recFactory{client: client}).(runtime.ReadCommand)
		_, err := cmd.Execute(t.Context(), userFlagInput(nil, "u-zzz", ""), nil)
		require.NotNil(t, clierr.AsNotFound(err))
	})

	t.Run("the list is refused", func(t *testing.T) {
		t.Parallel()
		client := &userFlagClient{users: []unstructured.Unstructured{other}, listErr: forbidden}
		cmd, _ := NewGet(mustKind(t, "managementtoken"), &recFactory{client: client}).(runtime.ReadCommand)
		_, err := cmd.Execute(t.Context(), userFlagInput(nil, "u-other", ""), nil)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok)
		assert.Equal(t, clierr.CodeRBAC, ce.Code)
		assert.Empty(t, client.getName, "the user is not read after a refused list")
	})
}
