package user

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/rancher/rancher-cli/internal/secret"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// fakeUserClient serves both the users GVR and the secrets GVR, distinguished
// by gvr.Resource - mirrors how a real invocation reaches the same "local"
// cluster client for both create steps.
type fakeUserClient struct {
	userPreviewName string
	userRealName    string
	userCreateErr   error
	secretCreateErr error

	userCreateCalls   int
	secretCreateCalls int
	lastSecretObj     *unstructured.Unstructured
	// userObjs records every User sent, dry-run and real, in order.
	userObjs []*unstructured.Unstructured
	// editCreatedUser, when set, edits the User the real create returns,
	// standing in for what the server stored.
	editCreatedUser func(*unstructured.Unstructured)

	// roles are the GlobalRoles the server holds, served by Get and List.
	roles []*unstructured.Unstructured
	// roleListErr and roleGetErr, when set, fail every GlobalRole list or get.
	roleListErr error
	roleGetErr  error
	// roleTemplates are the RoleTemplates the server holds, served by List.
	roleTemplates []*unstructured.Unstructured
	// roleTemplateListErr, when set, fails every RoleTemplate list.
	roleTemplateListErr error
	// bindingDryRunErr and bindingRealErr fail the binding create for a role,
	// by globalRoleName.
	bindingDryRunErr map[string]error
	bindingRealErr   map[string]error

	roleListCalls         int
	roleTemplateListCalls int
	roleGetCalls          int
	deleteCalls           int
	// bindings records every GlobalRoleBinding sent, dry-run and real, in order.
	bindings []sentBinding
	// writes records every real create, in order, by resource.
	writes []string
	// onRoleList, when set, runs at the start of every GlobalRole list.
	onRoleList func()

	// users are the Users the server holds, served by List.
	users []*unstructured.Unstructured
	// userListErr, when set, fails every User list.
	userListErr   error
	userListCalls int
}

// sentBinding is one GlobalRoleBinding the fake received.
type sentBinding struct {
	dryRun bool
	obj    *unstructured.Unstructured
}

func globalRole(id string, fields map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3",
		"kind":       "GlobalRole",
		"metadata":   map[string]any{"name": id},
	}}
	maps.Copy(obj.Object, fields)
	return obj
}

// tokenRules is the rules list that allows creating tokens, as user-base has.
func tokenRules() []any {
	return []any{map[string]any{
		"apiGroups": []any{"ext.cattle.io"},
		"resources": []any{"tokens"},
		"verbs":     []any{"create"},
	}}
}

func (f *fakeUserClient) Create(_ context.Context, gvr schema.GroupVersionResource, _ string, obj *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	if !dryRun {
		f.writes = append(f.writes, gvr.Resource)
	}
	switch gvr.Resource {
	case "globalrolebindings":
		f.bindings = append(f.bindings, sentBinding{dryRun: dryRun, obj: obj.DeepCopy()})
		role, _, _ := unstructured.NestedString(obj.Object, "globalRoleName")
		errs := f.bindingRealErr
		if dryRun {
			errs = f.bindingDryRunErr
		}
		if err := errs[role]; err != nil {
			return nil, err
		}
		out := obj.DeepCopy()
		out.SetName("grb-" + role + "-created")
		return out, nil
	case "users":
		f.userCreateCalls++
		f.userObjs = append(f.userObjs, obj.DeepCopy())
		if dryRun {
			out := obj.DeepCopy()
			out.SetName(f.userPreviewName)
			return out, nil
		}
		if f.userCreateErr != nil {
			return nil, f.userCreateErr
		}
		out := obj.DeepCopy()
		name := f.userRealName
		if name == "" {
			name = f.userPreviewName
		}
		out.SetName(name)
		if f.editCreatedUser != nil {
			f.editCreatedUser(out)
		}
		return out, nil
	case "secrets":
		f.secretCreateCalls++
		if dryRun {
			return obj.DeepCopy(), nil
		}
		f.lastSecretObj = obj.DeepCopy()
		if f.secretCreateErr != nil {
			return nil, f.secretCreateErr
		}
		out := obj.DeepCopy()
		delete(out.Object, "stringData")
		out.Object["data"] = map[string]any{"password": "aGFzaGVk", "salt": "c2FsdA=="}
		out.Object["annotations"] = map[string]any{"cattle.io/password-hash": "pbkdf2sha3512"}
		return out, nil
	default:
		return nil, fmt.Errorf("fakeUserClient: unexpected gvr %v", gvr)
	}
}

func (f *fakeUserClient) Get(_ context.Context, gvr schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
	if gvr.Resource != "globalroles" {
		return nil, fmt.Errorf("fakeUserClient: Get not implemented for %v", gvr)
	}
	f.roleGetCalls++
	if f.roleGetErr != nil {
		return nil, f.roleGetErr
	}
	for _, r := range f.roles {
		if r.GetName() == name {
			return r.DeepCopy(), nil
		}
	}
	return nil, clierr.New(clierr.CodeNotFound, "globalroles \""+name+"\" not found")
}
func (f *fakeUserClient) List(_ context.Context, gvr schema.GroupVersionResource, _, _ string) (*unstructured.UnstructuredList, error) {
	if gvr.Resource == "roletemplates" {
		f.roleTemplateListCalls++
		if f.roleTemplateListErr != nil {
			return nil, f.roleTemplateListErr
		}
		list := &unstructured.UnstructuredList{}
		for _, r := range f.roleTemplates {
			list.Items = append(list.Items, *r.DeepCopy())
		}
		return list, nil
	}
	if gvr.Resource == "users" {
		f.userListCalls++
		if f.userListErr != nil {
			return nil, f.userListErr
		}
		list := &unstructured.UnstructuredList{}
		for _, u := range f.users {
			list.Items = append(list.Items, *u.DeepCopy())
		}
		return list, nil
	}
	if gvr.Resource != "globalroles" {
		return nil, fmt.Errorf("fakeUserClient: List not implemented for %v", gvr)
	}
	f.roleListCalls++
	if f.onRoleList != nil {
		f.onRoleList()
	}
	if f.roleListErr != nil {
		return nil, f.roleListErr
	}
	list := &unstructured.UnstructuredList{}
	for _, r := range f.roles {
		list.Items = append(list.Items, *r.DeepCopy())
	}
	return list, nil
}
func (f *fakeUserClient) Update(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, nil
}
func (f *fakeUserClient) Delete(context.Context, schema.GroupVersionResource, string, string, string, bool) error {
	f.deleteCalls++
	return nil
}
func (f *fakeUserClient) Logs(context.Context, string, string, engine.LogOptions) (string, error) {
	return "", nil
}

type stubUserFactory struct{ c engine.ClusterClient }

func (f stubUserFactory) Cluster(context.Context, string) (engine.ClusterClient, error) {
	return f.c, nil
}
func (f stubUserFactory) ResolveCluster(_ context.Context, s string) (string, error) { return s, nil }

type fakeSrc struct {
	body []byte
	err  error
}

func (f fakeSrc) Read(string) ([]byte, error) { return f.body, f.err }

type userInput struct {
	args  []string
	flags map[string]string
	bools map[string]bool
	lists map[string][]string
}

func (i userInput) String(k string) string        { return i.flags[k] }
func (i userInput) IsSet(k string) bool           { _, ok := i.flags[k]; return ok }
func (i userInput) Secrets(string) []secret.Value { return nil }
func (i userInput) Bool(k string) bool            { return i.bools[k] }
func (i userInput) Strings(k string) []string     { return i.lists[k] }
func (i userInput) Args() []string                { return i.args }

func planInput(username string) userInput {
	return userInput{
		args:  []string{username},
		flags: map[string]string{},
		bools: map[string]bool{"password-stdin": true},
		lists: map[string][]string{},
	}
}

func plan(t *testing.T, client engine.ClusterClient, src engine.FileSource, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	cmd := NewCreate(stubUserFactory{c: client}, nil, src).(runtime.MutatingCommand)
	return cmd.Plan(t.Context(), in)
}

// TestCreatePlanDisplayIdentity asserts the dry-run identity conformance
// requirement for this bespoke Effect-building command: DisplayKind/
// DisplayName are non-empty at Plan time, before anything commits.
func TestCreatePlanDisplayIdentity(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1"}
	eff, exec, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.NoError(t, err)
	require.NotNil(t, exec)
	assert.Equal(t, "user", eff.DisplayKind)
	assert.NotEmpty(t, eff.DisplayName)
}

// TestCreatePlanWarningNeverNamesTheDryRunPreviewSecret proves the Plan-time
// warning never states a specific Secret name: previewUser.GetName() is a
// placeholder that will not match the real committed name, and an operator
// seeing two different names for "the same" secret across the dry-run and
// apply outputs would read it as a bug.
func TestCreatePlanWarningNeverNamesTheDryRunPreviewSecret(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1", userRealName: "u-real2"}
	eff, _, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.NoError(t, err)
	require.NotEmpty(t, eff.Warnings)
	assert.NotContains(t, eff.Warnings[0], "u-preview1")
	assert.Contains(t, eff.Warnings[0], secretNamespace)
}

// TestCreatePasswordStdinRequired proves the flag is mandatory: there is no
// --password flag, ever, so omitting --password-stdin must refuse before
// any network call.
func TestCreatePasswordStdinRequired(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1"}
	in := planInput("alice")
	in.bools["password-stdin"] = false
	_, _, err := plan(t, client, fakeSrc{body: []byte("whatever\n")}, in)
	require.Error(t, err)
	ce, ok := err.(*clierr.Error)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, 0, client.userCreateCalls, "no network call before the password-stdin gate")
}

// TestCreateRefusesANewlineInsideThePassword asserts that a password piped to
// --password-stdin that still contains a newline after one final newline is
// trimmed is refused before any request, with the text that does not name
// --current-password-stdin (this command has no such flag), and that a one-line
// password still plans.
func TestCreateRefusesANewlineInsideThePassword(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1"}
	_, _, err := plan(t, client, fakeSrc{body: []byte("abc\nsecretLineTwo\n")}, planInput("alice"))
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, "the password read from stdin has more than one line; --password-stdin takes the password on one line", ce.Message)
	assert.Empty(t, ce.Hint)
	assert.Equal(t, 0, client.userCreateCalls, "no network call before the password is read")

	_, exec, err := plan(t, &fakeUserClient{userPreviewName: "u-preview1"}, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.NoError(t, err)
	require.NotNil(t, exec)
}

// TestCreateExecuteRedactsSecretPayloadAndReturnsRealCommittedIdentity
// asserts the composite's result is built from identity fields only (the
// hashed password/salt never reach -o json/yaml) and that the committed
// identity is the REAL server-assigned name - never the dry-run preview's
// placeholder.
func TestCreateExecuteRedactsSecretPayloadAndReturnsRealCommittedIdentity(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1", userRealName: "u-real2"}
	_, exec, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.NoError(t, err)

	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "UserCreated", res.Kind)
	assert.Contains(t, res.Text, "user/alice created")

	data, ok := res.Data.(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, data, "data", "the hashed password must never reach -o json/yaml")
	assert.NotContains(t, data, "stringData")
	userInfo, ok := data["user"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "u-real2", userInfo["name"], "the committed identity must be the real server-assigned name")
	assert.NotContains(t, fmt.Sprint(userInfo["name"]), "*", "the committed identity must never carry the dry-run preview's marker")
	assert.Equal(t, "u-real2", client.lastSecretObj.GetName(), "the Secret must be created under the real committed User name, not the preview placeholder")
}

// TestCreateSecretFailureAfterUserCommittedNamesRecovery proves the
// committed-context requirement: a Secret failure after the User committed
// must never invite a blind retry (which would create a second User). The
// recovery creates the missing Secret directly via `create resource -f -` -
// NOT `create password-change-request`, which changes an existing
// password Secret and fails ("failed to get password secret") against a
// user that has none - and must never carry the password as a literal argv
// token the way `create secret --from-literal` would.
func TestCreateSecretFailureAfterUserCommittedNamesRecovery(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1", userRealName: "u-real2",
		secretCreateErr: clierr.New(clierr.CodeGeneric, "boom")}
	_, exec, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.NoError(t, err)

	_, err = exec(t.Context())
	require.Error(t, err)
	ce, ok := err.(*clierr.Error)
	require.True(t, ok)
	details, ok := ce.Details.(clierr.CommittedContextDetails)
	require.True(t, ok)
	assert.True(t, details.Committed)
	assert.Equal(t, "User", details.ResourceKind)
	assert.Equal(t, "u-real2", details.ResourceName)
	assert.Contains(t, details.Recovery, clierr.Rancher+" create resource -f -",
		"recovery must create the missing Secret directly, not point at password-change-request")
	assert.NotContains(t, details.Recovery, "password-change-request")
	assert.NotContains(t, details.Recovery, "correctHorseBattery1",
		"the recovery must never embed the actual password value")
}

// TestCreateSecretFailureWithAnIdThatIsNotAnObjectNamePrintsNoCommand
// asserts the recovery of a user whose server-assigned id is not a
// Kubernetes object name names the user, shell-quoted, and prints no
// command: the id would be written into a manifest where the quoting of
// a shell cannot apply.
func TestCreateSecretFailureWithAnIdThatIsNotAnObjectNamePrintsNoCommand(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1", userRealName: "a'b",
		secretCreateErr: clierr.New(clierr.CodeGeneric, "boom")}
	_, exec, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.NoError(t, err)

	_, err = exec(t.Context())
	require.Error(t, err)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	details, ok := ce.Details.(clierr.CommittedContextDetails)
	require.True(t, ok)
	assert.Equal(t, "the user 'a'\\''b' was created without a password; the CLI prints no command for an id it cannot quote", details.Recovery)
	assert.NotContains(t, details.Recovery, "create resource")
	assert.NotContains(t, details.Recovery, clierr.Rancher)
}

// TestCreateOldServerSecretDryRunNotFoundRefusesFriendly proves the
// enforcing-net backstop: a NOT_FOUND on the Secret dry-run (the
// cattle-local-user-passwords namespace does not exist on this server)
// reclassifies into the same plain refusal the declared-signal capability
// gate would give, never a raw namespace-not-found message.
func TestCreateOldServerSecretDryRunNotFoundRefusesFriendly(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1"}
	client.secretCreateErr = clierr.New(clierr.CodeNotFound, "namespaces \"cattle-local-user-passwords\" not found")
	// secretCreateErr also applies to the dry-run branch in this fake's
	// Create - override it to return the error unconditionally.
	dryRunClient := &notFoundOnSecretDryRunClient{fakeUserClient: client}
	_, _, err := plan(t, dryRunClient, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.Error(t, err)
	ce, ok := err.(*clierr.Error)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeCapabilityUnsupported, ce.Code)
	assert.Contains(t, ce.Message, "the connected server does not support local user passwords")
}

// notFoundOnSecretDryRunClient wraps fakeUserClient to fail the Secret
// dry-run specifically (fakeUserClient's own dry-run branch always
// succeeds) - the one path this suite needs to fail that no flag on the
// base fake expresses.
type notFoundOnSecretDryRunClient struct{ *fakeUserClient }

func (c *notFoundOnSecretDryRunClient) Create(ctx context.Context, gvr schema.GroupVersionResource, ns string, obj *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	if gvr.Resource == "secrets" && dryRun {
		return nil, clierr.New(clierr.CodeNotFound, "namespaces \"cattle-local-user-passwords\" not found")
	}
	return c.fakeUserClient.Create(ctx, gvr, ns, obj, dryRun)
}

func (*fakeUserClient) PostReview(context.Context, engine.ReviewRequest) (engine.ReviewResponse, error) {
	return engine.ReviewResponse{}, errors.New("PostReview not scripted in this fake")
}

func (*fakeUserClient) ServerResources(context.Context) ([]engine.APIResource, error) {
	return nil, errors.New("ServerResources not scripted in this fake")
}

func (f stubUserFactory) ImpersonatedCluster(ctx context.Context, id string, _ engine.Impersonation) (engine.ClusterClient, error) {
	return f.Cluster(ctx, id)
}

// TestCreateDescriptionAndMustChangePasswordReachTheUser asserts both flags
// write their top-level User fields into the dry-run and the real create.
func TestCreateDescriptionAndMustChangePasswordReachTheUser(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1", userRealName: "u-real2"}
	in := planInput("alice")
	in.flags["description"] = "build robot"
	in.bools["must-change-password"] = true
	_, exec, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, in)
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)

	require.Len(t, client.userObjs, 2, "one dry-run and one real User create")
	for i, obj := range client.userObjs {
		assert.Equal(t, "build robot", obj.Object["description"], "User create %d", i)
		assert.Equal(t, true, obj.Object["mustChangePassword"], "User create %d", i)
	}
}

// TestCreateWithoutDescriptionOrMustChangePasswordOmitsThem asserts the
// omitted flags leave both fields out, so the server defaults apply.
func TestCreateWithoutDescriptionOrMustChangePasswordOmitsThem(t *testing.T) {
	t.Parallel()
	client := &fakeUserClient{userPreviewName: "u-preview1"}
	_, _, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, planInput("alice"))
	require.NoError(t, err)

	require.Len(t, client.userObjs, 1)
	assert.NotContains(t, client.userObjs[0].Object, "description")
	assert.NotContains(t, client.userObjs[0].Object, "mustChangePassword")
}

// TestCreateResultReportsDescriptionAndMustChangePasswordFromTheServer
// asserts the UserCreated result carries both optional fields as the
// created User holds them, and leaves out what the server did not store.
func TestCreateResultReportsDescriptionAndMustChangePasswordFromTheServer(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, edit func(*unstructured.Unstructured)) map[string]any {
		t.Helper()
		client := &fakeUserClient{userPreviewName: "u-preview1", userRealName: "u-real2", editCreatedUser: edit}
		in := planInput("alice")
		in.flags["description"] = "build robot"
		in.bools["must-change-password"] = true
		_, exec, err := plan(t, client, fakeSrc{body: []byte("correctHorseBattery1\n")}, in)
		require.NoError(t, err)
		res, err := exec(t.Context())
		require.NoError(t, err)
		userInfo, ok := res.Data.(map[string]any)["user"].(map[string]any)
		require.True(t, ok)
		return userInfo
	}

	t.Run("stored", func(t *testing.T) {
		t.Parallel()
		userInfo := run(t, func(u *unstructured.Unstructured) { u.Object["description"] = "stored by the server" })
		assert.Equal(t, "stored by the server", userInfo["description"], "read from the created User, not the flag")
		assert.Equal(t, true, userInfo["mustChangePassword"])
	})
	t.Run("not stored", func(t *testing.T) {
		t.Parallel()
		userInfo := run(t, func(u *unstructured.Unstructured) {
			delete(u.Object, "description")
			delete(u.Object, "mustChangePassword")
		})
		assert.NotContains(t, userInfo, "description")
		assert.NotContains(t, userInfo, "mustChangePassword")
	})
}
