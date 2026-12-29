package provisioning

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/provisioning/cloudcredfields"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	// ccwrGetHint is the hint of a refused read before a write, without the
	// verb of the write.
	ccwrGetHint = "this command reads the cloud-credential first; your role needs permission to get secrets"
	// ccwrAmong starts the NOT_FOUND of a value that is not in a Steve list.
	ccwrAmong = "cloud credential not found among the cloud credentials you have permission to get: "
	// ccwrDisplayKept is the annotation that a stored credential has besides
	// its display name.
	ccwrDisplayKept = "e2e/keep"
)

// ccwrObject is the Secret that the GET of cc-abcde serves. It has another
// resourceVersion, uid and driver than the Steve item of ccwrSteveItem.
func ccwrObject(name string) *unstructured.Unstructured {
	obj := secretObj(name, map[string]string{displayNameAnnotation: "prod", ccwrDisplayKept: ccrValue}, map[string]any{"googlecredentialConfig-token": "eA=="})
	obj.SetResourceVersion("2")
	obj.SetUID("uid-kube")
	return obj
}

// ccwrSteveItem is a Steve item with the resourceVersion "1" and the uid
// "uid-steve".
func ccwrSteveItem(name, display string) map[string]any {
	item := ccrSteveSecret(name, display, "amazonec2credentialConfig-accessKey")
	meta := item["metadata"].(map[string]any)
	meta["resourceVersion"] = "1"
	meta["uid"] = "uid-steve"
	return item
}

// ccwrValueItem is a Steve item that has a value of data.
func ccwrValueItem() map[string]any {
	item := ccwrSteveItem(ccpID, "prod")
	item["data"].(map[string]any)["amazonec2credentialConfig-secretKey"] = ccrValue
	return item
}

// TestACloudCredentialWriteIsBoundByTheKubernetesRead asserts that, after the
// Kubernetes API refused the list, a write takes the resourceVersion, uid,
// annotations and driver of the Kubernetes GET and never those of the Steve
// item; that a patch and a delete stop with CONFLICT, and send nothing, when
// the read before the write has another resourceVersion; and that an
// administrator's commands send no GET before the write and no Steve request,
// and take the resourceVersion of the list.
func TestACloudCredentialWriteIsBoundByTheKubernetesRead(t *testing.T) {
	t.Parallel()
	steve := ccrList(ccwrSteveItem(ccpID, "prod"))
	kept := map[string]string{displayNameAnnotation: "prod", ccwrDisplayKept: ccrValue}

	for _, verb := range []string{"update", "delete"} {
		t.Run("the lookup for "+verb, func(t *testing.T) {
			t.Parallel()
			client := ccrRefusedList(ccwrObject(ccpID))
			root := &ccrRoot{serve: steve}
			stored, warning, err := readStoredCredential(t.Context(), ccrFactory{c: client}, ccrRoots{root: root}, ccpID, verb, lookupForChange)
			require.NoError(t, err)
			assert.Empty(t, warning)
			assert.Equal(t, "2", stored.resourceVersion)
			assert.Equal(t, "uid-kube", stored.uid)
			assert.Equal(t, kept, stored.annotations)
			assert.Equal(t, "google", stored.ref.Driver)
			assert.Equal(t, []string{ccpID}, client.requested())
			assert.Equal(t, []string{ccrStevePath}, root.requested())
		})
	}
	t.Run("the lookup of create cluster", func(t *testing.T) {
		t.Parallel()
		client := ccrRefusedList(ccwrObject(ccpID))
		ref, warning, err := ResolveCloudCredential(t.Context(), ccrFactory{c: client}, ccrRoots{root: &ccrRoot{serve: steve}}, ccpID, lookupForChange)
		require.NoError(t, err)
		assert.Empty(t, warning)
		assert.Equal(t, CloudCredRef{ID: "cattle-global-data:" + ccpID, SecretName: ccpID, DisplayName: "prod", Driver: "google"}, ref)
		assert.Equal(t, []string{ccpID}, client.requested())
	})

	t.Run("a patch", func(t *testing.T) {
		t.Parallel()
		r := newCCPRig(newCCWRig(nil), "amazonec2")
		r.client.secretsErr = ccdForbidden()
		root := &ccrRoot{serve: steve}
		r.patch.roots = ccrRoots{root: root}
		in := ccpInputOf()
		in.description = new("changed")
		eff, exec, err := r.plan(t, in)
		require.NoError(t, err)
		assert.Equal(t, "7", eff.ResourceVersion, "the resourceVersion of the GET, not the one of the Steve item")
		assert.Equal(t, []string{ccrStevePath}, root.requested())

		r.change(ccpStored("amazonec2", "8"))
		_, err = exec(t.Context())
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeConflict, ce.Code)
		assert.True(t, ce.Retryable)
		assert.Empty(t, r.norman.updates, "no update is sent")
	})
	t.Run("a delete", func(t *testing.T) {
		t.Parallel()
		r := newCCDRig(newCCWRig(nil), "amazonec2")
		r.client.secretsErr = ccdForbidden()
		r.root.answers[ccrStevePath] = ccdSteveItems(ccwrSteveItem(ccpID, "prod"))
		eff, exec, err := r.plan(t, ccpInputOf())
		require.NoError(t, err)
		assert.Equal(t, "7", eff.ResourceVersion, "the resourceVersion of the GET, not the one of the Steve item")
		assert.Equal(t, []string{ccrStevePath}, r.root.requested())

		r.change(ccpStored("amazonec2", "8"))
		_, err = exec(t.Context())
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeConflict, ce.Code)
		assert.True(t, ce.Retryable)
		assert.Empty(t, r.norman.deletes, "no delete is sent")
	})

	t.Run("an administrator's patch", func(t *testing.T) {
		t.Parallel()
		r := newCCPRig(newCCWRig(nil), "amazonec2")
		root := &ccrRoot{serve: steve}
		r.patch.roots = ccrRoots{root: root}
		in := ccpInputOf()
		in.description = new("changed")
		eff, _, err := r.plan(t, in)
		require.NoError(t, err)
		assert.Equal(t, "7", eff.ResourceVersion, "the resourceVersion of the list")
		assert.Empty(t, root.requested(), "no Steve request")
		assert.Zero(t, r.client.gets, "no GET before the write")
	})
	t.Run("an administrator's delete", func(t *testing.T) {
		t.Parallel()
		r := newCCDRig(newCCWRig(nil), "amazonec2")
		eff, _, err := r.plan(t, ccpInputOf())
		require.NoError(t, err)
		assert.Equal(t, "7", eff.ResourceVersion, "the resourceVersion of the list")
		assert.Empty(t, r.root.requested(), "no Steve request")
		assert.Zero(t, r.client.gets, "no GET before the write")
	})
}

// ccwrRow is one row of the lookup of a write: a caller whose Kubernetes
// list responds with 403 and whose Steve list is serve, or, when serve is nil,
// an administrator whose list has the credentials of listed. get is what the
// GET of the Secret called name responds with: "200", "404", "plain" (a Secret that
// is no credential), "403", "409" or "500".
type ccwrRow struct {
	name, typed string
	serve       func(string) ([]byte, error)
	listed      []*unstructured.Unstructured
	get         string

	// rootErr is the error of Root(), which a row of a refused list sets
	// when the caller has no root client.
	rootErr error

	// A row that ends with a credential has code "".
	code, message, hint string
	exit                int
	candidates          []clierr.Candidate
	warning             string
	gets                []string
}

// client is the cluster of the row.
func (row ccwrRow) client() *ccrClient {
	name := strings.TrimPrefix(row.typed, "cattle-global-data:")
	var client *ccrClient
	if row.serve == nil {
		client = &ccrClient{fakeClient: &fakeClient{list: listOf(row.listed...), objects: map[string]*unstructured.Unstructured{}}, refused: map[string]error{}}
	} else {
		client = ccrRefusedList()
	}
	switch row.get {
	case "200":
		obj := ccwrObject(ccpID)
		if name != ccpID {
			obj = ccwrObject(name)
		}
		client.objects[name] = obj
	case "plain":
		client.objects[name] = secretObj("plain", nil, map[string]any{"password": "eA=="})
	case "403":
		client.refused[name] = credentialGetRefusal(name)
	case "409":
		client.refused[name] = clierr.New(clierr.CodeConflict, "the object has been modified")
	case "500":
		client.refused[name] = clierr.New(clierr.CodeGeneric, "the server responded with 500")
	}
	return client
}

// check asserts the outcome of a lookup. verb is the verb of the hint of a
// refused read.
func (row ccwrRow) check(t *testing.T, ref CloudCredRef, warning string, err error, verb string, client *ccrClient, root *ccrRoot) {
	t.Helper()
	assert.Equal(t, row.gets, client.requested(), "the GETs")
	if row.rootErr != nil {
		assert.Empty(t, root.requested(), "a failed Root() sends no Steve request")
	}
	if row.serve == nil {
		assert.Empty(t, root.requested(), "an administrator sends no Steve request")
	}
	if row.code == "" {
		require.NoError(t, err)
		assert.Equal(t, row.warning, warning)
		assert.Equal(t, "cattle-global-data:"+ccpID, ref.ID)
		assert.Equal(t, ccpID, ref.SecretName)
		assert.Equal(t, "google", ref.Driver, "the record of the GET")
		return
	}
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, row.code, ce.Code)
	assert.Equal(t, row.exit, ce.ExitCode())
	assert.Equal(t, row.message, ce.Message)
	assert.Equal(t, row.candidates, ce.Candidates)
	var hint string
	switch row.hint {
	case "get":
		hint = ccwrGetHint
		if verb != "" {
			hint += " as well as " + verb
		}
	case "list":
		hint = clierr.Rancher + " get cloud-credential"
	}
	assert.Equal(t, hint, ce.Hint)
	if row.warning == "" {
		assert.Empty(t, ce.Warnings())
	} else {
		assert.Equal(t, []string{row.warning}, ce.Warnings())
	}
}

// ccwrRuns runs row through the lookup of patch, of delete and of create
// cluster.
func ccwrRuns(t *testing.T, row ccwrRow) {
	t.Helper()
	for _, run := range []struct {
		name, verb string
		call       func(*ccrClient, *ccrRoot) (CloudCredRef, string, error)
	}{
		{"update", "update", func(client *ccrClient, root *ccrRoot) (CloudCredRef, string, error) {
			stored, warning, err := readStoredCredential(t.Context(), ccrFactory{c: client}, ccrRoots{root: root, err: row.rootErr}, row.typed, "update", lookupForChange)
			if err == nil {
				assert.Equal(t, "2", stored.resourceVersion)
				assert.Equal(t, "uid-kube", stored.uid)
				assert.Equal(t, map[string]string{displayNameAnnotation: "prod", ccwrDisplayKept: ccrValue}, stored.annotations)
			}
			return stored.ref, warning, err
		}},
		{"delete", "delete", func(client *ccrClient, root *ccrRoot) (CloudCredRef, string, error) {
			stored, warning, err := readStoredCredential(t.Context(), ccrFactory{c: client}, ccrRoots{root: root, err: row.rootErr}, row.typed, "delete", lookupForChange)
			return stored.ref, warning, err
		}},
		{"create cluster", "", func(client *ccrClient, root *ccrRoot) (CloudCredRef, string, error) {
			return ResolveCloudCredential(t.Context(), ccrFactory{c: client}, ccrRoots{root: root, err: row.rootErr}, row.typed, lookupForChange)
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			client := row.client()
			root := &ccrRoot{serve: row.serve}
			if row.serve == nil {
				root.serve = ccrStatus(http.StatusInternalServerError)
			}
			ref, warning, err := run.call(client, root)
			row.check(t, ref, warning, err, run.verb, client, root)
		})
	}
}

// TestACloudCredentialWriteSelectsAmongTheSteveList asserts the lookup of
// patch, delete and create cluster for a caller whose Kubernetes list responds
// with 403: the code, the exit code, the message, the candidates, the hint, the
// warning and the GETs of every case of a Steve list that has the id, lacks it,
// is refused, fails with a status, a transport error, a malformed body or a
// failed Root(), or has a value, and of a value that is a display name, an id
// and a display name, or no Secret name; and, for an administrator, the
// same values in the list that responds with 200. A GET that responds with 403
// after a Steve list that lacks the id is NOT_FOUND, and an administrator's
// stays RBAC with the hint.
func TestACloudCredentialWriteSelectsAmongTheSteveList(t *testing.T) {
	t.Parallel()
	const missing = "cloud credential not found: cc-abcde"
	const displayText = "cloud credential not found: prod; the command takes the credential id, and prod is a display name"
	const ambiguousText = "2 cloud credentials match 'prod': one has it as its id and the others have it as their display name; to use one, give its id as cattle-global-data:<id>"
	const warning = "the CLI did not check whether another cloud credential has the display name 'cc-abcde', because the list through the Steve API failed"
	hasID := ccrList(ccwrSteveItem(ccpID, "prod"))
	lacksID := ccrList(ccwrSteveItem("cc-other", "other"))
	other := []clierr.Candidate{{ID: "cattle-global-data:cc-other", Name: "other"}}
	listedProd := []clierr.Candidate{{ID: "cattle-global-data:" + ccpID, Name: "prod"}}
	refusal := func(name string) string { return credentialGetRefusal(name).(*clierr.Error).Message }
	gotten := []string{ccpID}
	otherValue := ccwrSteveItem("cc-other", "other")
	otherValue["data"].(map[string]any)["amazonec2credentialConfig-secretKey"] = ccrValue

	rows := []ccwrRow{
		{name: "Steve has the id, the GET responds with 200", serve: hasID, get: "200", gets: gotten},
		{name: "Steve has the id, the GET responds with 404", serve: hasID, get: "404", gets: gotten, code: clierr.CodeNotFound, exit: 4, message: missing},
		{name: "Steve has the id, the Secret is no credential", serve: hasID, get: "plain", gets: gotten, code: clierr.CodeNotFound, exit: 4, message: missing},
		{name: "Steve has the id, the GET responds with 403", serve: hasID, get: "403", gets: gotten, code: clierr.CodeRBAC, exit: 6, message: refusal(ccpID), hint: "get"},
		{name: "Steve has the id, the GET responds with 409", serve: hasID, get: "409", gets: gotten, code: clierr.CodeConflict, exit: 5, message: "the object has been modified"},
		{name: "Steve has the id, the GET responds with 500", serve: hasID, get: "500", gets: gotten, code: clierr.CodeGeneric, exit: 1, message: "the server responded with 500"},
		{name: "Steve lacks the id, the GET responds with 200", serve: lacksID, get: "200", gets: gotten},
		{name: "Steve is empty, the GET responds with 200", serve: ccrList(), get: "200", gets: gotten},
		{name: "Steve lacks the id, the GET responds with 404", serve: lacksID, get: "404", gets: gotten, code: clierr.CodeNotFound, exit: 4, message: ccwrAmong + ccpID, candidates: other, hint: "list"},
		{name: "Steve lacks the id, the GET responds with 403", serve: lacksID, get: "403", gets: gotten, code: clierr.CodeNotFound, exit: 4, message: ccwrAmong + ccpID, candidates: other, hint: "list"},
		{name: "Steve lacks the id, the GET responds with 409", serve: lacksID, get: "409", gets: gotten, code: clierr.CodeConflict, exit: 5, message: "the object has been modified"},
		{name: "Steve lacks the id, the GET responds with 500", serve: lacksID, get: "500", gets: gotten, code: clierr.CodeGeneric, exit: 1, message: "the server responded with 500"},
		{name: "Steve responds with 403, the GET responds with 200", serve: ccrStatus(http.StatusForbidden), get: "200", gets: gotten},
		{name: "Steve responds with 404, the GET responds with 200", serve: ccrStatus(http.StatusNotFound), get: "200", gets: gotten},
		{name: "Steve responds with 403, the GET responds with 404", serve: ccrStatus(http.StatusForbidden), get: "404", gets: gotten, code: clierr.CodeNotFound, exit: 4, message: missing},
		{name: "Steve responds with 403, the GET responds with 403", serve: ccrStatus(http.StatusForbidden), get: "403", gets: gotten, code: clierr.CodeRBAC, exit: 6, message: refusal(ccpID), hint: "get"},
		{name: "Steve responds with 500, the GET responds with 200", serve: ccrStatus(http.StatusInternalServerError), get: "200", gets: gotten, warning: warning},
		{name: "Steve responds with 500, the GET responds with 404", serve: ccrStatus(http.StatusInternalServerError), get: "404", gets: gotten, code: clierr.CodeNotFound, exit: 4, message: missing},
		{name: "Steve responds with 500, the GET responds with 403", serve: ccrStatus(http.StatusInternalServerError), get: "403", gets: gotten, code: clierr.CodeRBAC, exit: 6, message: refusal(ccpID), hint: "get", warning: warning},
		{name: "Steve responds with 404, the GET responds with 403", serve: ccrStatus(http.StatusNotFound), get: "403", gets: gotten, code: clierr.CodeRBAC, exit: 6, message: refusal(ccpID), hint: "get"},
		{name: "Steve has a value", serve: ccrList(ccwrValueItem()), get: "200", code: clierr.CodeGeneric, exit: 1, message: credentialValueRefusal},
		{name: "Steve has a value in another credential", serve: ccrList(ccwrSteveItem(ccpID, "prod"), otherValue), get: "200", code: clierr.CodeGeneric, exit: 1, message: credentialValueRefusal},
		{name: "the namespaced id", typed: "cattle-global-data:" + ccpID, serve: ccrList(ccwrSteveItem(ccpID, "prod"), ccwrSteveItem("cc-zzzzz", ccpID)), get: "200", gets: gotten},
		{name: "a display name, the GET responds with 404", typed: "prod", serve: hasID, get: "404", gets: []string{"prod"}, code: clierr.CodeNotFound, exit: 4, message: displayText, candidates: listedProd, hint: "list"},
		{name: "a display name, the GET responds with 403", typed: "prod", serve: hasID, get: "403", gets: []string{"prod"}, code: clierr.CodeNotFound, exit: 4, message: displayText, candidates: listedProd, hint: "list"},
		{name: "a display name, the GET responds with 200", typed: "prod", serve: hasID, get: "200", gets: []string{"prod"}, code: clierr.CodeAmbiguousSelection, exit: 2, message: ambiguousText,
			candidates: []clierr.Candidate{{ID: "cattle-global-data:" + ccpID, Name: "prod"}, {ID: "cattle-global-data:prod", Name: "prod"}}},
		{name: "an id and a display name", serve: ccrList(ccwrSteveItem(ccpID, "prod"), ccwrSteveItem("cc-zzzzz", ccpID)), get: "200", code: clierr.CodeAmbiguousSelection, exit: 2,
			message:    "2 cloud credentials match 'cc-abcde': one has it as its id and the others have it as their display name; to use one, give its id as cattle-global-data:<id>",
			candidates: []clierr.Candidate{{ID: "cattle-global-data:" + ccpID, Name: "prod"}, {ID: "cattle-global-data:cc-zzzzz", Name: ccpID}}},
		{name: "a value that is no Secret name", typed: "AWS Prod", serve: hasID, get: "200", code: clierr.CodeNotFound, exit: 4, message: ccwrAmong + "AWS Prod", candidates: listedProd, hint: "list"},

		{name: "an administrator, the list has the id", listed: []*unstructured.Unstructured{ccwrObject(ccpID)}, get: "404"},
		{name: "an administrator, the GET responds with 200", listed: []*unstructured.Unstructured{ccwrObject("cc-other")}, get: "200", gets: gotten},
		{name: "an administrator, the GET responds with 404", listed: []*unstructured.Unstructured{ccwrObject("cc-other")}, get: "404", gets: gotten, code: clierr.CodeNotFound, exit: 4, message: missing,
			candidates: []clierr.Candidate{{ID: "cattle-global-data:cc-other", Name: "prod"}}, hint: "list"},
		{name: "an administrator, the GET responds with 403", listed: []*unstructured.Unstructured{ccwrObject("cc-other")}, get: "403", gets: gotten, code: clierr.CodeRBAC, exit: 6, message: refusal(ccpID), hint: "get"},
		{name: "an administrator, a display name and a GET that responds with 200", typed: "prod", listed: []*unstructured.Unstructured{ccwrObject(ccpID)}, get: "200", gets: []string{"prod"}, code: clierr.CodeAmbiguousSelection, exit: 2, message: ambiguousText,
			candidates: []clierr.Candidate{{ID: "cattle-global-data:" + ccpID, Name: "prod"}, {ID: "cattle-global-data:prod", Name: "prod"}}},
	}
	for _, failure := range []struct {
		name    string
		serve   func(string) ([]byte, error)
		rootErr error
	}{
		{"Steve fails with a transport error", func(string) ([]byte, error) { return nil, errors.New("connection reset") }, nil},
		{"Steve responds with a malformed body", ccrPages(map[string]any{ccrStevePath: "{"}), nil},
		{"Root() fails", ccrStatus(http.StatusInternalServerError), errors.New("no root client")},
	} {
		rows = append(rows,
			ccwrRow{name: failure.name + ", the GET responds with 200", serve: failure.serve, rootErr: failure.rootErr, get: "200", gets: gotten, warning: warning},
			ccwrRow{name: failure.name + ", the GET responds with 404", serve: failure.serve, rootErr: failure.rootErr, get: "404", gets: gotten, code: clierr.CodeNotFound, exit: 4, message: missing},
			ccwrRow{name: failure.name + ", the GET responds with 403", serve: failure.serve, rootErr: failure.rootErr, get: "403", gets: gotten, code: clierr.CodeRBAC, exit: 6, message: refusal(ccpID), hint: "get", warning: warning},
		)
	}
	for _, row := range rows {
		if row.typed == "" {
			row.typed = ccpID
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ccwrRuns(t, row)
		})
	}
}

// TestTheDisplayNameCheckReadsThroughSteveAfterA403 asserts the display name
// check of create (CONFLICT) and patch (VALIDATION, the credential that is
// patched may keep its name): the error of a name in use, the warning of a list
// that was not checked or that has only the credentials the caller has
// permission to get, and the Steve requests, which an administrator, a missing
// root client and an error that has no HTTP status 403 send none of.
func TestTheDisplayNameCheckReadsThroughSteveAfterA403(t *testing.T) {
	t.Parallel()
	const inUse = "a cloud credential with the display name \"prod\" exists (id cc-other); choose another display name, because two credentials with one display name are hard to tell apart"
	both := ccrList(ccwrSteveItem(ccpID, "own"), ccwrSteveItem("cc-other", "prod"))
	listed := listOf(secretObj(ccpID, map[string]string{displayNameAnnotation: "own"}, nil), secretObj("cc-other", map[string]string{displayNameAnnotation: "prod"}, nil))
	serverError := clierr.New(clierr.CodeGeneric, "the server responded with 500")
	noStatus := clierr.New(clierr.CodeRBAC, "forbidden")
	steveAsked := []string{ccrStevePath}

	rows := []struct {
		name    string
		k8sErr  error
		serve   func(string) ([]byte, error)
		rootErr error
		noRoots bool
		typed   string

		inUse    bool
		warning  string
		requests []string
		same     error
		refusal  bool
	}{
		{name: "an administrator, the name is in use", typed: "prod", inUse: true},
		{name: "an administrator, the name is free", typed: "fresh"},
		{name: "an administrator, another error", k8sErr: serverError, typed: "prod", same: serverError},
		{name: "an error that has no HTTP status", k8sErr: noStatus, typed: "prod", serve: both, warning: displayNameListRefused},
		{name: "no root client", k8sErr: ccdForbidden(), noRoots: true, typed: "prod", warning: displayNameListRefused},
		{name: "Steve has the name", k8sErr: ccdForbidden(), serve: both, typed: "prod", inUse: true, requests: steveAsked},
		{name: "Steve lacks the name", k8sErr: ccdForbidden(), serve: both, typed: "fresh", warning: displayNameCheckedSteve, requests: steveAsked},
		{name: "Steve is empty", k8sErr: ccdForbidden(), serve: ccrList(), typed: "prod", warning: displayNameCheckedSteve, requests: steveAsked},
		{name: "Steve responds with 403", k8sErr: ccdForbidden(), serve: ccrStatus(http.StatusForbidden), typed: "prod", warning: displayNameListRefused, requests: steveAsked},
		{name: "Steve responds with 404", k8sErr: ccdForbidden(), serve: ccrStatus(http.StatusNotFound), typed: "prod", warning: displayNameListRefused, requests: steveAsked},
		{name: "Steve responds with 500", k8sErr: ccdForbidden(), serve: ccrStatus(http.StatusInternalServerError), typed: "prod", warning: displayNameSteveFailed, requests: steveAsked},
		{name: "a transport error", k8sErr: ccdForbidden(), serve: func(string) ([]byte, error) { return nil, errors.New("connection reset") }, typed: "prod", warning: displayNameSteveFailed, requests: steveAsked},
		{name: "a malformed body", k8sErr: ccdForbidden(), serve: ccrPages(map[string]any{ccrStevePath: "{"}), typed: "prod", warning: displayNameSteveFailed, requests: steveAsked},
		{name: "a failing root client", k8sErr: ccdForbidden(), serve: both, rootErr: errors.New("no root client"), typed: "prod", warning: displayNameSteveFailed},
		{name: "Steve has a value", k8sErr: ccdForbidden(), serve: ccrList(ccwrValueItem()), typed: "prod", refusal: true, requests: steveAsked},
	}
	for _, mode := range []struct{ name, code, except string }{{"create", clierr.CodeConflict, ""}, {"patch", clierr.CodeValidation, ccpID}} {
		for _, row := range rows {
			t.Run(mode.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				client := &fakeClient{list: listed, listErr: row.k8sErr}
				root := &ccrRoot{serve: row.serve}
				var roots engine.RootClientFactory = ccrRoots{root: root, err: row.rootErr}
				if row.noRoots {
					roots = nil
				}
				warnings, err := checkDisplayName(t.Context(), client, roots, mode.code, row.typed, mode.except)
				assert.Equal(t, row.requests, root.requested())
				switch {
				case row.same != nil:
					assert.Same(t, row.same, err)
				case row.refusal:
					require.ErrorIs(t, err, cloudcredfields.ErrValueNotLeftOut)
					ce, ok := errors.AsType[*clierr.Error](err)
					require.True(t, ok, "%v", err)
					assert.Equal(t, clierr.CodeGeneric, ce.Code)
					assert.Equal(t, credentialValueRefusal, ce.Message)
					assert.Empty(t, warnings)
				case row.inUse:
					ce, ok := errors.AsType[*clierr.Error](err)
					require.True(t, ok, "%v", err)
					assert.Equal(t, mode.code, ce.Code)
					assert.Equal(t, inUse, ce.Message)
					assert.Equal(t, clierr.Rancher+" get cloud-credential", ce.Hint)
					assert.Empty(t, warnings)
				default:
					require.NoError(t, err)
					if row.warning == "" {
						assert.Empty(t, warnings)
					} else {
						assert.Equal(t, []string{row.warning}, warnings)
					}
				}
			})
		}
	}

	t.Run("the patched credential keeps its own name", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, code, except string
			serve              func(string) ([]byte, error)
			k8sErr             error
			warning            string
		}{
			{"the list", clierr.CodeValidation, ccpID, nil, nil, ""},
			{"Steve", clierr.CodeValidation, ccpID, both, ccdForbidden(), displayNameCheckedSteve},
		} {
			warnings, err := checkDisplayName(t.Context(), &fakeClient{list: listed, listErr: tc.k8sErr}, ccrRoots{root: &ccrRoot{serve: tc.serve}}, tc.code, "own", tc.except)
			require.NoError(t, err, tc.name)
			if tc.warning == "" {
				assert.Empty(t, warnings, tc.name)
			} else {
				assert.Equal(t, []string{tc.warning}, warnings, tc.name)
			}
		}
		_, err := checkDisplayName(t.Context(), &fakeClient{list: listed}, nil, clierr.CodeConflict, "own", "")
		require.ErrorContains(t, err, "exists (id cc-abcde)")
	})
}
