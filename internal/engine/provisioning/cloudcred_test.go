package provisioning

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/secret"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// fakeClient is a minimal engine.ClusterClient fake covering only Get/List
// (the two verbs this package's resolver and read command use), mirroring
// the convention in internal/engine/projects' listClient and
// internal/engine/inspect's fakeClient.
type fakeClient struct {
	objects map[string]*unstructured.Unstructured // keyed by secret name
	getErr  error
	list    *unstructured.UnstructuredList
	listErr error
	mu      sync.Mutex
	gets    []string // the name of every Get
	lists   int
}

func (f *fakeClient) Get(_ context.Context, _ schema.GroupVersionResource, _ string, name string) (*unstructured.Unstructured, error) {
	f.mu.Lock()
	f.gets = append(f.gets, name)
	f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	if obj, ok := f.objects[name]; ok {
		return obj, nil
	}
	// Return the realistic curated clierr shape the dynamic client produces on
	// a 404 for the secrets GVR - this is the shape the fast-path fall-through
	// fix must treat as NOT_FOUND and route to the list-based resolution path.
	return nil, clierr.New(clierr.CodeNotFound, "secret not found: "+name).
		WithHint("list with: rancher get secrets")
}

func (f *fakeClient) List(context.Context, schema.GroupVersionResource, string, string) (*unstructured.UnstructuredList, error) {
	f.mu.Lock()
	f.lists++
	f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	if f.list == nil {
		return &unstructured.UnstructuredList{}, nil
	}
	return f.list, nil
}

func (f *fakeClient) Create(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, nil
}

func (f *fakeClient) Update(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, nil
}

func (f *fakeClient) Delete(context.Context, schema.GroupVersionResource, string, string, string, bool) error {
	return nil
}

func (f *fakeClient) Logs(context.Context, string, string, engine.LogOptions) (string, error) {
	return "", nil
}

var _ engine.ClusterClient = (*fakeClient)(nil)

// fakeFactory hands back a fixed ClusterClient for any cluster id.
type fakeFactory struct {
	c engine.ClusterClient
	// clusterErr, when set, makes Cluster return this error instead of c -
	// the injectable-error seam that lets a test assert
	// clients.Cluster()'s precedence over a simultaneous release-fetch
	// failure (versions.go's fetchVersionsDetailed).
	clusterErr error
}

func (f fakeFactory) Cluster(context.Context, string) (engine.ClusterClient, error) {
	if f.clusterErr != nil {
		return nil, f.clusterErr
	}
	return f.c, nil
}
func (f fakeFactory) ContextCluster() (string, error)                            { return "", nil }
func (f fakeFactory) ContextProject() (string, error)                            { return "", nil }
func (f fakeFactory) ResolveCluster(_ context.Context, s string) (string, error) { return s, nil }

var _ engine.ClusterClientFactory = (*fakeFactory)(nil)

// in is a minimal runtime.Input fake: this package's read command only ever
// consults Args().
type in struct {
	args []string
}

func (i in) String(string) string          { return "" }
func (i in) Bool(string) bool              { return false }
func (i in) Strings(string) []string       { return nil }
func (i in) IsSet(string) bool             { return false }
func (i in) Secrets(string) []secret.Value { return nil }
func (i in) Args() []string                { return i.args }

var _ runtime.Input = in{}

// secretObj builds a fixture cattle-global-data Secret: metadata.name,
// optional annotations, optional data (key/value - values may be any type,
// including a []byte sentinel for the hygiene test, since production code
// only ever reads data KEY NAMES).
func secretObj(name string, annotations map[string]string, data map[string]any) *unstructured.Unstructured {
	meta := map[string]any{"name": name, "creationTimestamp": "2024-01-01T00:00:00Z"}
	if len(annotations) > 0 {
		ann := map[string]any{}
		for k, v := range annotations {
			ann[k] = v
		}
		meta["annotations"] = ann
	}
	obj := &unstructured.Unstructured{Object: map[string]any{"metadata": meta}}
	if len(data) > 0 {
		obj.Object["data"] = data
	}
	return obj
}

// listOf is a list holding objs.
func listOf(objs ...*unstructured.Unstructured) *unstructured.UnstructuredList {
	l := &unstructured.UnstructuredList{}
	for _, o := range objs {
		l.Items = append(l.Items, *o)
	}
	return l
}

// TestResolveCloudCredentialByExactNamespacedID asserts the namespaced id
// form resolves from the one List, with no Get.
func TestResolveCloudCredentialByExactNamespacedID(t *testing.T) {
	t.Parallel()
	obj := secretObj("cc-abc12", map[string]string{displayNameAnnotation: "AWS Prod"}, nil)
	client := &fakeClient{list: listOf(obj)}
	factory := fakeFactory{c: client}

	ref, warning, err := ResolveCloudCredential(t.Context(), factory, nil, "cattle-global-data:cc-abc12", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, "cattle-global-data:cc-abc12", ref.ID)
	assert.Equal(t, "cc-abc12", ref.SecretName)
	assert.Equal(t, "AWS Prod", ref.DisplayName)
	assert.Empty(t, warning)
	assert.Equal(t, 1, client.lists)
	assert.Empty(t, client.gets)
}

// TestResolveCloudCredentialByBareID asserts an id-typed value pays one
// List, where it once paid one GET, and sends no Get.
func TestResolveCloudCredentialByBareID(t *testing.T) {
	t.Parallel()
	obj := secretObj("cc-abc12", map[string]string{displayNameAnnotation: "AWS Prod"}, nil)
	client := &fakeClient{list: listOf(obj)}
	factory := fakeFactory{c: client}

	ref, _, err := ResolveCloudCredential(t.Context(), factory, nil, "cc-abc12", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, "cattle-global-data:cc-abc12", ref.ID, "bare cc- ids normalize to the namespaced form")
	assert.Equal(t, 1, client.lists)
	assert.Empty(t, client.gets)
}

// TestResolveCloudCredentialIDWinsWithAWarning asserts an id that is also
// another credential's display name resolves to the id, with the warning
// naming the other credential, for the flag and for the positional.
func TestResolveCloudCredentialIDWinsWithAWarning(t *testing.T) {
	t.Parallel()
	abc := secretObj("cc-abc12", map[string]string{displayNameAnnotation: "AWS Prod"}, nil)
	// The id is also readable by a GET, so a lookup that read it by id
	// first would resolve it without the warning.
	client := &fakeClient{objects: map[string]*unstructured.Unstructured{"cc-abc12": abc}, list: listOf(
		abc, secretObj("cc-zzz99", map[string]string{displayNameAnnotation: "cc-abc12"}, nil),
	)}
	factory := fakeFactory{c: client}
	ref, warning, err := ResolveCloudCredential(t.Context(), factory, nil, "cc-abc12", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, "cc-abc12", ref.SecretName)
	assert.Equal(t, "--cloud-credential 'cc-abc12' is the id of cloud credential 'cc-abc12' and the display name of cloud credential 'cc-zzz99'; the command uses the one with that id. To use the other one, pass --cloud-credential 'cc-zzz99'", warning)

	cmd, ok := NewGetCloudCredential(factory, nil).(runtime.ReadCommand)
	require.True(t, ok)
	res, err := cmd.Execute(t.Context(), in{args: []string{"cc-abc12"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"'cc-abc12' is the id of cloud credential 'cc-abc12' and the display name of cloud credential 'cc-zzz99'; the command uses the one with that id. To use the other one, pass 'cc-zzz99'"}, res.Warnings)
}

// TestResolveCloudCredentialMissResolvesThroughOneGet asserts a credential
// the List did not carry yet resolves through one GET by id, a Secret that
// GET returns that is not a credential stays NOT_FOUND, any other GET
// failure is returned, and a value that cannot be a Secret name sends no
// GET.
func TestResolveCloudCredentialMissResolvesThroughOneGet(t *testing.T) {
	t.Parallel()
	fresh := secretObj("cc-fresh1", map[string]string{displayNameAnnotation: "New"}, nil)
	client := &fakeClient{objects: map[string]*unstructured.Unstructured{"cc-fresh1": fresh}}
	ref, _, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cc-fresh1", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, "cattle-global-data:cc-fresh1", ref.ID)
	assert.Equal(t, []string{"cc-fresh1"}, client.gets)

	plain := secretObj("db-password", nil, map[string]any{"password": []byte("x")})
	client = &fakeClient{objects: map[string]*unstructured.Unstructured{"db-password": plain}}
	_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "db-password", lookupForRead)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	assert.Equal(t, "cloud credential not found: db-password", ce.Message)
	assert.Equal(t, []string{"db-password"}, client.gets)

	client = &fakeClient{getErr: clierr.New(clierr.CodeRBAC, "forbidden")}
	_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cc-fresh1", lookupForRead)
	ce, ok = errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeRBAC, ce.Code, "a GET failure other than NOT_FOUND is returned")

	client = &fakeClient{}
	_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "AWS Prod", lookupForRead)
	require.Error(t, err)
	assert.Empty(t, client.gets, "a value that cannot be a Secret name sends no GET")
}

func TestResolveCloudCredentialByDisplayName(t *testing.T) {
	t.Parallel()
	list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		*secretObj("cc-abc12", map[string]string{displayNameAnnotation: "AWS Prod"}, nil),
		*secretObj("cc-xyz99", map[string]string{displayNameAnnotation: "GCP Dev"}, nil),
	}}
	client := &fakeClient{list: list}
	factory := fakeFactory{c: client}

	ref, _, err := ResolveCloudCredential(t.Context(), factory, nil, "AWS Prod", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, "cattle-global-data:cc-abc12", ref.ID)
}

func TestResolveCloudCredentialDisplayNameBackfillFromObjectName(t *testing.T) {
	t.Parallel()
	obj := secretObj("cc-noannotation", nil, nil)
	client := &fakeClient{list: listOf(obj)}
	factory := fakeFactory{c: client}

	ref, _, err := ResolveCloudCredential(t.Context(), factory, nil, "cc-noannotation", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, "cc-noannotation", ref.DisplayName, "display name backfills from the object name when the annotation is absent")
}

func TestResolveCloudCredentialNotFound(t *testing.T) {
	t.Parallel()
	list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		*secretObj("cc-abc12", map[string]string{displayNameAnnotation: "AWS Prod"}, nil),
	}}
	client := &fakeClient{list: list}
	factory := fakeFactory{c: client}

	_, _, err := ResolveCloudCredential(t.Context(), factory, nil, "unknown", lookupForRead)
	require.Error(t, err)
	var cerr *clierr.Error
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, clierr.CodeNotFound, cerr.Code)
	require.Len(t, cerr.Candidates, 1)
	assert.Equal(t, "cc-abc12", cerr.Candidates[0].ID)
	assert.Equal(t, "AWS Prod", cerr.Candidates[0].Name)
}

// TestResolveCloudCredentialMissGetNotFoundKeepsTheDomainError asserts
// that when the GET by id after a List miss returns the curated "secret
// not found" shape (the dynamic client curates 404s by literal kind name),
// the resolver returns the domain-specific "cloud credential not found"
// shape - NOT "secret not found". Candidates come from the list.
func TestResolveCloudCredentialMissGetNotFoundKeepsTheDomainError(t *testing.T) {
	t.Parallel()
	list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		*secretObj("cc-abc12", map[string]string{displayNameAnnotation: "AWS Prod"}, nil),
	}}
	// objects is empty: the GET by id of "cc-missing" returns the curated
	// clierr NOT_FOUND shape.
	client := &fakeClient{list: list}
	factory := fakeFactory{c: client}

	_, _, err := ResolveCloudCredential(t.Context(), factory, nil, "cc-missing", lookupForRead)
	require.Error(t, err)
	var cerr *clierr.Error
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, clierr.CodeNotFound, cerr.Code)
	assert.Contains(t, cerr.Message, "cloud credential", "a miss must yield the domain error, not 'secret not found'")
	assert.NotContains(t, cerr.Message, "secret", "a miss must not leak the Secret kind implementation detail")
	require.NotEmpty(t, cerr.Candidates, "a miss must yield candidates from the list")
	assert.Equal(t, []string{"cc-missing"}, client.gets, "one GET by id")
	assert.Equal(t, clierr.Rancher+" get cloud-credential", cerr.Hint)
}

// TestResolveCloudCredentialLegacyNoPrefixResolvesByBareAndNamespacedID asserts
// that a legacy secret with no cc- prefix (credential-shaped only by
// its *credentialConfig- data key) must resolve via BOTH its bare name and
// its "cattle-global-data:<name>" namespaced form. Before the fix, the
// namespaced form fell through the List path and matched against the
// unstripped nameOrID, which never equals a bare object id - NOT_FOUND.
func TestResolveCloudCredentialLegacyNoPrefixResolvesByBareAndNamespacedID(t *testing.T) {
	t.Parallel()
	list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		*secretObj("my-legacy-cred", nil, map[string]any{"amazonec2credentialConfig-accessKey": []byte("dummy")}),
	}}
	client := &fakeClient{list: list}
	factory := fakeFactory{c: client}

	bare, _, err := ResolveCloudCredential(t.Context(), factory, nil, "my-legacy-cred", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, "cattle-global-data:my-legacy-cred", bare.ID)

	namespaced, _, err := ResolveCloudCredential(t.Context(), factory, nil, "cattle-global-data:my-legacy-cred", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, "cattle-global-data:my-legacy-cred", namespaced.ID)

	assert.Equal(t, bare, namespaced)
}

func TestResolveCloudCredentialAmbiguousDisplayName(t *testing.T) {
	t.Parallel()
	list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		*secretObj("cc-aaa11", map[string]string{displayNameAnnotation: "Shared"}, nil),
		*secretObj("cc-bbb22", map[string]string{displayNameAnnotation: "Shared"}, nil),
	}}
	client := &fakeClient{list: list}
	factory := fakeFactory{c: client}

	_, _, err := ResolveCloudCredential(t.Context(), factory, nil, "Shared", lookupForRead)
	require.Error(t, err)
	var cerr *clierr.Error
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, clierr.CodeAmbiguousSelection, cerr.Code)
	require.Len(t, cerr.Candidates, 2)
	assert.Contains(t, cerr.Candidates[0].ID, "cc-", "candidates must name the exact-ID form")
	assert.Empty(t, cerr.Hint, "candidates already carry the selection guidance")
}

// TestResolveCloudCredentialAmbiguousCandidatesNarrowed asserts that
// when the display name collides, candidates must contain ONLY the
// credentials sharing that display name, not every credential of the query.
func TestResolveCloudCredentialAmbiguousCandidatesNarrowed(t *testing.T) {
	t.Parallel()
	list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		*secretObj("cc-aaa11", map[string]string{displayNameAnnotation: "Shared"}, nil),
		*secretObj("cc-bbb22", map[string]string{displayNameAnnotation: "Shared"}, nil),
		*secretObj("cc-ccc33", map[string]string{displayNameAnnotation: "Other"}, nil),
	}}
	client := &fakeClient{list: list}
	factory := fakeFactory{c: client}

	_, _, err := ResolveCloudCredential(t.Context(), factory, nil, "Shared", lookupForRead)
	require.Error(t, err)
	var cerr *clierr.Error
	require.ErrorAs(t, err, &cerr)
	assert.Equal(t, clierr.CodeAmbiguousSelection, cerr.Code)
	require.Len(t, cerr.Candidates, 2, "candidates must be the two colliding credentials, not the unrelated one")
	ids := []string{cerr.Candidates[0].ID, cerr.Candidates[1].ID}
	assert.Contains(t, ids, "cc-aaa11")
	assert.Contains(t, ids, "cc-bbb22")
	assert.NotContains(t, ids, "cc-ccc33")
}

func TestResolveCloudCredentialDriverFromDataKeyPrefix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		data   map[string]any
		driver string
	}{
		{"amazonec2", map[string]any{"amazonec2credentialConfig-accessKey": []byte("dummy")}, "amazonec2"},
		{"vmwarevsphere", map[string]any{"vmwarevspherecredentialConfig-password": []byte("dummy")}, "vmwarevsphere"},
		{"noCredentialConfigKey", map[string]any{"foo": []byte("dummy")}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			obj := secretObj("cc-drv1", nil, tc.data)
			client := &fakeClient{list: listOf(obj)}
			factory := fakeFactory{c: client}

			ref, _, err := ResolveCloudCredential(t.Context(), factory, nil, "cc-drv1", lookupForRead)
			require.NoError(t, err)
			assert.Equal(t, tc.driver, ref.Driver)
		})
	}
}

// TestAgeFromRendersBlankForAbsentTimestamp asserts the house deviation from
// kubectl's own "<unknown>" placeholder: absent metadata.creationTimestamp
// renders blank, never a placeholder.
func TestAgeFromRendersBlankForAbsentTimestamp(t *testing.T) {
	t.Parallel()
	assert.Empty(t, ageFrom(time.Time{}))
}

// TestAgeFromUsesHumanDurationFromNowSeam asserts the aligned formatter
// (duration.HumanDuration, not ShortHumanDuration) through the now() seam
// shared with the kind-table renderer's AGE column.
func TestAgeFromUsesHumanDurationFromNowSeam(t *testing.T) {
	// NOT parallel: mutates the package-level now var.
	restore := now
	now = func() time.Time { return time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC) }
	defer func() { now = restore }()

	assert.Equal(t, "120m", ageFrom(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)))
}

func TestNewGetCloudCredentialDescribe(t *testing.T) {
	t.Parallel()
	d := NewGetCloudCredential(fakeFactory{}, nil).Describe()
	assert.Equal(t, "get cloud-credential", d.Name)
	assert.Equal(t, runtime.ReadOnly, d.CommandType)
}

func TestGetCloudCredentialListsOnlyCredentialShapedSecrets(t *testing.T) {
	t.Parallel()
	list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
		*secretObj("cc-abc12", map[string]string{displayNameAnnotation: "AWS Prod"}, map[string]any{"amazonec2credentialConfig-accessKey": []byte("x")}),
		*secretObj("cc-xyz99", nil, nil),
		*secretObj("unrelated-secret", nil, map[string]any{"password": []byte("x")}),
	}}
	client := &fakeClient{list: list}
	factory := fakeFactory{c: client}
	cmd, ok := NewGetCloudCredential(factory, nil).(runtime.ReadCommand)
	require.True(t, ok)

	result, err := cmd.Execute(t.Context(), in{}, nil)
	require.NoError(t, err)
	rows, ok := result.Data.(cloudCredRows)
	require.True(t, ok)
	require.Len(t, rows, 2, "unrelated-secret is neither cc-prefixed nor credentialConfig-keyed")
}

func TestGetCloudCredentialByNameResolvesOne(t *testing.T) {
	t.Parallel()
	obj := secretObj("cc-abc12", map[string]string{displayNameAnnotation: "AWS Prod"}, nil)
	client := &fakeClient{list: listOf(obj)}
	factory := fakeFactory{c: client}
	cmd, ok := NewGetCloudCredential(factory, nil).(runtime.ReadCommand)
	require.True(t, ok)

	result, err := cmd.Execute(t.Context(), in{args: []string{"cc-abc12"}}, nil)
	require.NoError(t, err)
	rows, ok := result.Data.(cloudCredRows)
	require.True(t, ok)
	require.Len(t, rows, 1)
	assert.Equal(t, "cc-abc12", rows[0].SecretName)
}

// TestGetCloudCredentialRefusesTwoNamesOfOneCredential asserts that a
// credential given by its id and by its display name is refused as one name
// given twice, naming both as typed.
func TestGetCloudCredentialRefusesTwoNamesOfOneCredential(t *testing.T) {
	t.Parallel()
	obj := secretObj("cc-abc12", map[string]string{displayNameAnnotation: "AWS Prod"}, nil)
	client := &fakeClient{list: listOf(obj)}
	cmd, ok := NewGetCloudCredential(fakeFactory{c: client}, nil).(runtime.ReadCommand)
	require.True(t, ok)

	_, err := cmd.Execute(t.Context(), in{args: []string{"cc-abc12", "AWS Prod"}}, nil)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, "get cloud-credential: 'cc-abc12' and 'AWS Prod' name the same cloud-credential; give each cloud-credential once", ce.Message)
	assert.Equal(t, "rancher get cloud-credential --help", ce.Hint)
}

// TestCloudCredentialTableColumns asserts the table header: the column that
// shows a display name is DISPLAY NAME.
func TestCloudCredentialTableColumns(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"NAME", "DISPLAY NAME", "DRIVER", "AGE"}, cloudCredRows{}.Columns())
}

// TestResolveCloudCredentialNeverLeaksSecretValue is the non-negotiable
// hygiene test: the sentinel secret VALUE must never surface
// in any returned struct, Result, or error string produced by either the
// resolver or the read command, however rendered.
func TestResolveCloudCredentialNeverLeaksSecretValue(t *testing.T) {
	t.Parallel()
	const sentinel = "SUPERSECRET"
	obj := secretObj("cc-secret1", map[string]string{displayNameAnnotation: "Prod"}, map[string]any{
		"amazonec2credentialConfig-accessKey": []byte(sentinel),
	})
	client := &fakeClient{
		objects: map[string]*unstructured.Unstructured{"cc-secret1": obj},
		list:    &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*obj}},
	}
	factory := fakeFactory{c: client}

	ref, _, err := ResolveCloudCredential(t.Context(), factory, nil, "cc-secret1", lookupForRead)
	require.NoError(t, err)
	assert.NotContains(t, fmt.Sprintf("%v", ref), sentinel)
	assert.NotContains(t, fmt.Sprintf("%+v", ref), sentinel)

	cmd, ok := NewGetCloudCredential(factory, nil).(runtime.ReadCommand)
	require.True(t, ok)

	listResult, err := cmd.Execute(t.Context(), in{}, nil)
	require.NoError(t, err)
	assert.NotContains(t, fmt.Sprintf("%v", listResult), sentinel)
	assert.NotContains(t, fmt.Sprintf("%+v", listResult), sentinel)

	singleResult, err := cmd.Execute(t.Context(), in{args: []string{"cc-secret1"}}, nil)
	require.NoError(t, err)
	assert.NotContains(t, fmt.Sprintf("%v", singleResult), sentinel)
	assert.NotContains(t, fmt.Sprintf("%+v", singleResult), sentinel)

	// An ambiguous/not-found error path also builds candidates from these
	// same secrets - assert its rendering is clean too.
	_, _, err = ResolveCloudCredential(t.Context(), factory, nil, "no-such-credential", lookupForRead)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), sentinel)
}

func (*fakeClient) PostReview(context.Context, engine.ReviewRequest) (engine.ReviewResponse, error) {
	return engine.ReviewResponse{}, errors.New("PostReview not scripted in this fake")
}

func (*fakeClient) ServerResources(context.Context) ([]engine.APIResource, error) {
	return nil, errors.New("ServerResources not scripted in this fake")
}

func (f fakeFactory) ImpersonatedCluster(ctx context.Context, id string, _ engine.Impersonation) (engine.ClusterClient, error) {
	return f.Cluster(ctx, id)
}

// TestResolveCloudCredentialListRefusedFallsBackToOneGet asserts that a
// List refused with RBAC, for a value that is a Secret name, resolves
// through one GET by id with no warning, for the flag and the positional;
// a GET 404 is the cloud credential NOT_FOUND with no candidates; a GET
// refusal is returned as the GET's error; and a value that cannot be a
// Secret name, or a List failure other than RBAC, returns the List's error
// with no GET.
func TestResolveCloudCredentialListRefusedFallsBackToOneGet(t *testing.T) {
	t.Parallel()
	listErr := clierr.New(clierr.CodeRBAC, "secrets is forbidden: cannot list resource \"secrets\"")
	own := secretObj("cc-own12", map[string]string{displayNameAnnotation: "Mine"}, nil)

	client := &fakeClient{listErr: listErr, objects: map[string]*unstructured.Unstructured{"cc-own12": own}}
	ref, warning, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cattle-global-data:cc-own12", lookupForRead)
	require.NoError(t, err)
	assert.Equal(t, CloudCredRef{ID: "cattle-global-data:cc-own12", SecretName: "cc-own12", DisplayName: "Mine"}, ref)
	assert.Empty(t, warning)
	assert.Equal(t, []string{"cc-own12"}, client.gets)

	client = &fakeClient{listErr: listErr, objects: map[string]*unstructured.Unstructured{"cc-own12": own}}
	cmd, ok := NewGetCloudCredential(fakeFactory{c: client}, nil).(runtime.ReadCommand)
	require.True(t, ok)
	result, err := cmd.Execute(t.Context(), in{args: []string{"cc-own12"}}, nil)
	require.NoError(t, err)
	rows, ok := result.Data.(cloudCredRows)
	require.True(t, ok)
	require.Len(t, rows, 1)
	assert.Equal(t, "cc-own12", rows[0].SecretName)
	assert.Empty(t, result.Warnings)
	assert.Equal(t, []string{"cc-own12"}, client.gets)

	client = &fakeClient{listErr: listErr}
	_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cc-gone1", lookupForRead)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	assert.Equal(t, "cloud credential not found: cc-gone1", ce.Message)
	assert.Empty(t, ce.Hint, "the list was refused: a hint that lists again is refused again")
	assert.Empty(t, ce.Candidates)
	assert.Equal(t, []string{"cc-gone1"}, client.gets)

	client = &fakeClient{listErr: listErr}
	_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cattle-global-data:cc-gone1", lookupForRead)
	ce, ok = errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "cloud credential not found: cattle-global-data:cc-gone1", ce.Message, "the value as given")
	assert.Equal(t, []string{"cc-gone1"}, client.gets)

	plain := secretObj("db-password", nil, map[string]any{"password": []byte("x")})
	client = &fakeClient{listErr: listErr, objects: map[string]*unstructured.Unstructured{"db-password": plain}}
	_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "db-password", lookupForRead)
	ce, ok = errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeNotFound, ce.Code, "a Secret that is not a credential is NOT_FOUND")
	assert.Equal(t, "cloud credential not found: db-password", ce.Message)

	getErr := clierr.New(clierr.CodeRBAC, "secrets \"cc-other\" is forbidden")
	client = &fakeClient{listErr: listErr, getErr: getErr}
	_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cc-other", lookupForRead)
	assert.Same(t, getErr, err, "a refused GET is returned as the GET's error")

	client = &fakeClient{listErr: listErr}
	_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "AWS Prod", lookupForRead)
	assert.Same(t, listErr, err, "a value that cannot be a Secret name returns the List's error")
	assert.Empty(t, client.gets)

	serverErr := clierr.New(clierr.CodeGeneric, "the server is unavailable")
	client = &fakeClient{listErr: serverErr, objects: map[string]*unstructured.Unstructured{"cc-own12": own}}
	_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cc-own12", lookupForRead)
	assert.Same(t, serverErr, err, "a List failure other than RBAC is returned")
	assert.Empty(t, client.gets)
}

// credentialGetRefusal is the Kubernetes authorizer's refusal of a GET of the
// Secret called name in cattle-global-data.
func credentialGetRefusal(name string) error {
	se := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, name,
		fmt.Errorf("User %q cannot get resource %q in API group %q in the namespace %q", "u", "secrets", "", "cattle-global-data"))
	return clierr.FromStatus(se, &clierr.Request{Verb: "get", Resource: "secrets", Name: name})
}

// TestResolveCloudCredentialRefusedGetNamesTheMissingGet asserts that the
// authorizer's refusal of the GET by id gets the hint that names get on
// secrets, for the bare id and the namespaced id alike (both ask for the same
// Secret), and that a refusal of another Secret keeps the server's text alone.
func TestResolveCloudCredentialRefusedGetNamesTheMissingGet(t *testing.T) {
	t.Parallel()
	listErr := clierr.New(clierr.CodeRBAC, "secrets is forbidden: cannot list resource \"secrets\"")
	refusal := credentialGetRefusal
	const hint = "this command reads the cloud-credential first; your role needs permission to get secrets"
	for _, value := range []string{"cc-abc12", "cattle-global-data:cc-abc12"} {
		client := &fakeClient{listErr: listErr, getErr: refusal("cc-abc12")}
		_, _, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, value, lookupForChange)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%s: %v", value, err)
		assert.Equal(t, clierr.CodeRBAC, ce.Code, value)
		assert.Equal(t, hint, ce.Hint, value)
		assert.Equal(t, []string{"cc-abc12"}, client.gets, value)
	}

	client := &fakeClient{listErr: listErr, getErr: refusal("cc-other")}
	_, _, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cattle-global-data:cc-abc12", lookupForChange)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Empty(t, ce.Hint, "a refusal of another Secret is not the refusal of this GET")
}

// refuseCredentialReads makes the List of Secrets fail with an RBAC error and
// every GET of a Secret fail with the authorizer's refusal for the Secret
// called refused. It returns the names the GETs asked for.
func refuseCredentialReads(client *ccwClient, refused string) *[]string {
	asked := &[]string{}
	client.secretsErr = clierr.New(clierr.CodeRBAC, "secrets is forbidden: cannot list resource \"secrets\"")
	client.getSecret = func(name string) (*unstructured.Unstructured, error) {
		*asked = append(*asked, name)
		return nil, credentialGetRefusal(refused)
	}
	return asked
}

// TestPatchCloudCredentialRefusedGetNamesTheMissingGet asserts that the
// authorizer's refusal of the GET by id that patch cloud-credential sends
// before it writes gets the hint that names get on secrets and update, for the
// bare id and the namespaced id alike; that a refusal of another Secret and the
// refusal of the List for a value that is not a Secret name keep the server's
// text alone; and that no write is sent.
func TestPatchCloudCredentialRefusedGetNamesTheMissingGet(t *testing.T) {
	t.Parallel()
	const hint = "this command reads the cloud-credential first; your role needs permission to get secrets as well as update"
	display := "renamed"
	for _, value := range []string{ccpID, "cattle-global-data:" + ccpID} {
		r := newCCPRig(newCCWRig(nil), "amazonec2")
		asked := refuseCredentialReads(r.client, ccpID)
		_, _, err := r.plan(t, ccwInput{args: []string{value}, display: &display})
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%s: %v", value, err)
		assert.Equal(t, clierr.CodeRBAC, ce.Code, value)
		assert.Equal(t, hint, ce.Hint, value)
		assert.Equal(t, []string{ccpID}, *asked, value)
		assert.Empty(t, r.norman.updates, value)
	}

	r := newCCPRig(newCCWRig(nil), "amazonec2")
	refuseCredentialReads(r.client, "cc-other")
	_, _, err := r.plan(t, ccwInput{args: []string{ccpID}, display: &display})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Empty(t, ce.Hint, "a refusal of another Secret is not the refusal of this GET")

	r = newCCPRig(newCCWRig(nil), "amazonec2")
	asked := refuseCredentialReads(r.client, ccpID)
	_, _, err = r.plan(t, ccwInput{args: []string{"AWS Prod"}, display: &display})
	ce, ok = errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeRBAC, ce.Code)
	assert.Empty(t, ce.Hint, "the List was refused and the value is not a Secret name")
	assert.Empty(t, *asked)
}

// TestDeleteCloudCredentialRefusedGetNamesTheMissingGet asserts the same for
// delete cloud-credential, with the verb delete, and that it lists no cluster
// and sends no delete.
func TestDeleteCloudCredentialRefusedGetNamesTheMissingGet(t *testing.T) {
	t.Parallel()
	const hint = "this command reads the cloud-credential first; your role needs permission to get secrets as well as delete"
	for _, value := range []string{ccpID, "cattle-global-data:" + ccpID} {
		r := newCCDRig(newCCWRig(nil), "amazonec2")
		asked := refuseCredentialReads(r.client, ccpID)
		_, _, err := r.plan(t, ccwInput{args: []string{value}})
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%s: %v", value, err)
		assert.Equal(t, clierr.CodeRBAC, ce.Code, value)
		assert.Equal(t, hint, ce.Hint, value)
		assert.Equal(t, []string{ccpID}, *asked, value)
		assert.Empty(t, r.norman.deletes, value)
		assert.Empty(t, r.client.clusterListGroups, value)
	}

	r := newCCDRig(newCCWRig(nil), "amazonec2")
	refuseCredentialReads(r.client, "cc-other")
	_, _, err := r.plan(t, ccwInput{args: []string{ccpID}})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Empty(t, ce.Hint, "a refusal of another Secret is not the refusal of this GET")

	r = newCCDRig(newCCWRig(nil), "amazonec2")
	asked := refuseCredentialReads(r.client, ccpID)
	_, _, err = r.plan(t, ccwInput{args: []string{"AWS Prod"}})
	ce, ok = errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeRBAC, ce.Code)
	assert.Empty(t, ce.Hint, "the List was refused and the value is not a Secret name")
	assert.Empty(t, *asked)
}

// TestPatchCloudCredentialSecondReadRefusedNamesTheMissingGet asserts that when
// the Kubernetes authorizer refuses the second read of the credential, which
// patch cloud-credential sends before the write and after a first read that
// succeeded, the error has the same hint as the first read's (get on secrets
// and update), for the bare id and the namespaced id alike; that a refusal of
// another Secret keeps the server's text alone; and that no write is sent.
func TestPatchCloudCredentialSecondReadRefusedNamesTheMissingGet(t *testing.T) {
	t.Parallel()
	const hint = "this command reads the cloud-credential first; your role needs permission to get secrets as well as update"
	display := "renamed"
	for _, tc := range []struct {
		name, value, refused, hint string
	}{
		{"the bare id", ccpID, ccpID, hint},
		{"the namespaced id", "cattle-global-data:" + ccpID, ccpID, hint},
		{"another Secret", ccpID, "cc-other", ""},
	} {
		r := newCCPRig(newCCWRig(nil), "amazonec2")
		_, exec, err := r.plan(t, ccwInput{args: []string{tc.value}, display: &display})
		require.NoError(t, err, tc.name)
		asked := refuseCredentialReads(r.client, tc.refused)
		_, err = exec(t.Context())
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%s: %v", tc.name, err)
		assert.Equal(t, clierr.CodeRBAC, ce.Code, tc.name)
		assert.Equal(t, tc.hint, ce.Hint, tc.name)
		assert.Equal(t, []string{ccpID}, *asked, tc.name)
		assert.Empty(t, r.norman.updates, tc.name)
	}
}

// TestDeleteCloudCredentialSecondReadRefusedNamesTheMissingGet asserts the same
// for delete cloud-credential, with the verb delete and no delete sent.
func TestDeleteCloudCredentialSecondReadRefusedNamesTheMissingGet(t *testing.T) {
	t.Parallel()
	const hint = "this command reads the cloud-credential first; your role needs permission to get secrets as well as delete"
	for _, tc := range []struct {
		name, value, refused, hint string
	}{
		{"the bare id", ccpID, ccpID, hint},
		{"the namespaced id", "cattle-global-data:" + ccpID, ccpID, hint},
		{"another Secret", ccpID, "cc-other", ""},
	} {
		r := newCCDRig(newCCWRig(nil), "amazonec2")
		_, exec, err := r.plan(t, ccwInput{args: []string{tc.value}})
		require.NoError(t, err, tc.name)
		asked := refuseCredentialReads(r.client, tc.refused)
		_, err = exec(t.Context())
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%s: %v", tc.name, err)
		assert.Equal(t, clierr.CodeRBAC, ce.Code, tc.name)
		assert.Equal(t, tc.hint, ce.Hint, tc.name)
		assert.Equal(t, []string{ccpID}, *asked, tc.name)
		assert.Empty(t, r.norman.deletes, tc.name)
	}
}

// TestResolveCloudCredentialForChange asserts the selection rules that the
// table of mutations (changingRows) does not cover: a credential the List did
// not carry is read with one GET and compared with the listed display names;
// the comparison is exact and case-sensitive; a credential whose display name
// is its own id (no annotation) is no collision; a refused List resolves
// through the GET alone; the result never has a warning.
func TestResolveCloudCredentialForChange(t *testing.T) {
	t.Parallel()
	const prefix = "cattle-global-data:"
	t.Run("a credential the list did not carry that is another's display name", func(t *testing.T) {
		t.Parallel()
		client := &fakeClient{
			list:    listOf(secretObj("cc-listed", map[string]string{displayNameAnnotation: "cc-fresh1"}, map[string]any{"amazonec2credentialConfig-x": "x"})),
			objects: map[string]*unstructured.Unstructured{"cc-fresh1": secretObj("cc-fresh1", nil, nil)},
		}
		_, _, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cc-fresh1", lookupForChange)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok)
		assert.Equal(t, clierr.CodeAmbiguousSelection, ce.Code)
		require.ErrorContains(t, err, "2 cloud credentials match 'cc-fresh1': one has it as its id and the others have it as their display name; to use one, give its id as cattle-global-data:<id>")
		assert.Equal(t, []clierr.Candidate{{ID: prefix + "cc-fresh1", Name: "cc-fresh1"}, {ID: prefix + "cc-listed", Name: "cc-fresh1"}}, ce.Candidates)

		ref, warning, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, prefix+"cc-fresh1", lookupForChange)
		require.NoError(t, err)
		assert.Equal(t, "cc-fresh1", ref.SecretName)
		assert.Empty(t, warning)
	})
	t.Run("the comparison is exact", func(t *testing.T) {
		t.Parallel()
		client := &fakeClient{list: listOf(
			secretObj("cc-abc12", nil, nil),
			secretObj("cc-other", map[string]string{displayNameAnnotation: "CC-ABC12"}, nil),
			secretObj("cc-third", map[string]string{displayNameAnnotation: "cc-abc12 "}, nil),
		)}
		ref, warning, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cc-abc12", lookupForChange)
		require.NoError(t, err)
		assert.Equal(t, "cc-abc12", ref.SecretName)
		assert.Empty(t, warning)
	})
	t.Run("a credential with no display name has no collision with itself", func(t *testing.T) {
		t.Parallel()
		client := &fakeClient{list: listOf(secretObj("cc-noannotation", nil, nil))}
		ref, _, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cc-noannotation", lookupForChange)
		require.NoError(t, err)
		assert.Equal(t, "cc-noannotation", ref.SecretName)
	})
	t.Run("the not found text names what the value is", func(t *testing.T) {
		t.Parallel()
		client := &fakeClient{list: listOf(secretObj("cc-abcde", map[string]string{displayNameAnnotation: "prod"}, map[string]any{"amazonec2credentialConfig-x": "x"}))}
		_, _, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "prod", lookupForChange)
		require.ErrorContains(t, err, "cloud credential not found: prod; the command takes the credential id, and prod is a display name")
		_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cattle-global-data:prod", lookupForChange)
		require.ErrorContains(t, err, "cloud credential not found: cattle-global-data:prod; the command takes the credential id, and prod is a display name")
	})
	t.Run("a refused list resolves through one GET by id", func(t *testing.T) {
		t.Parallel()
		client := &fakeClient{
			listErr: clierr.New(clierr.CodeRBAC, "forbidden"),
			objects: map[string]*unstructured.Unstructured{"cc-own12": secretObj("cc-own12", map[string]string{displayNameAnnotation: "AWS Prod"}, nil)},
		}
		ref, warning, err := ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "cc-own12", lookupForChange)
		require.NoError(t, err)
		assert.Equal(t, "cc-own12", ref.SecretName)
		assert.Empty(t, warning)
		_, _, err = ResolveCloudCredential(t.Context(), fakeFactory{c: client}, nil, "AWS Prod", lookupForChange)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok)
		assert.Equal(t, clierr.CodeRBAC, ce.Code, "a value that is no Secret name is not read")
	})
}

// TestACredentialLookupThatIsNotSetIsRefused asserts that every function that
// selects a credential fails closed on a lookup other than lookupForRead and
// lookupForChange, the zero value included: a generic error before any
// request, with no credential selected.
func TestACredentialLookupThatIsNotSetIsRefused(t *testing.T) {
	t.Parallel()
	for _, lookup := range []credentialLookup{0, 3} {
		for name, run := range map[string]func(clients engine.ClusterClientFactory) error{
			"resolveCredential": func(clients engine.ClusterClientFactory) error {
				_, _, err := resolveCredential(t.Context(), clients, nil, "prod", "", lookup)
				return err
			},
			"ResolveCloudCredential": func(clients engine.ClusterClientFactory) error {
				_, _, err := ResolveCloudCredential(t.Context(), clients, nil, "prod", lookup)
				return err
			},
			"readStoredCredential": func(clients engine.ClusterClientFactory) error {
				_, _, err := readStoredCredential(t.Context(), clients, nil, "prod", "", lookup)
				return err
			},
		} {
			t.Run(fmt.Sprintf("%s/%d", name, lookup), func(t *testing.T) {
				t.Parallel()
				client := &fakeClient{list: listOf(secretObj("cc-abcde", map[string]string{displayNameAnnotation: "prod"}, map[string]any{"amazonec2credentialConfig-x": "x"}))}
				factoryErr := errors.New("the cluster client was asked for")
				err := run(fakeFactory{c: client, clusterErr: factoryErr})
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, clierr.CodeGeneric, ce.Code)
				require.ErrorContains(t, err, "internal error: this command did not say how to select a cloud credential")
				assert.Empty(t, client.gets)
				assert.Zero(t, client.lists)
			})
		}
	}
}
