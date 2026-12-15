package resources

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func steveNamespaceItem(name string) map[string]any {
	return map[string]any{"id": name, "type": "namespace", "links": map[string]any{"self": "https://rancher.invalid/" + name},
		"metadata": map[string]any{"name": name}, "apiVersion": "v1", "kind": "Namespace"}
}

// TestNamespacesAfterForbiddenReadsSteveOnlyAfterAKubernetes403 asserts that
// the namespaces are the Kubernetes API's list when it returns one, the Steve API's
// namespaces (in the order of their names, in the Kubernetes shape, from the
// namespaces of the given cluster) after a 403 with a Kubernetes Status, and
// the Kubernetes API's error, with no Steve request, after any other response.
func TestNamespacesAfterForbiddenReadsSteveOnlyAfterAKubernetes403(t *testing.T) {
	t.Parallel()
	steveResponses := func(string, int) (int, any) {
		return http.StatusOK, steveCollection(steveNamespaceItem("ns-b"), steveNamespaceItem("ns-a"))
	}

	t.Run("the Kubernetes API returns the list", func(t *testing.T) {
		t.Parallel()
		client := &memClient{items: []unstructured.Unstructured{namespacedObject("", "kube-system")}}
		root := &steveRoot{serve: steveResponses}
		items, viaSteve, err := NamespacesAfterForbidden(t.Context(), &steveFactory{client: client, root: root}, nil, "c-abc")
		require.NoError(t, err)
		assert.False(t, viaSteve)
		assert.Len(t, items, 1)
		assert.Empty(t, root.requested())
	})

	t.Run("a 403 with a Kubernetes Status", func(t *testing.T) {
		t.Parallel()
		client := &refusedClient{listErr: forbiddenAcross("namespaces")}
		root := &steveRoot{serve: steveResponses}
		fac := &steveFactory{client: client, root: root}
		items, viaSteve, err := NamespacesAfterForbidden(t.Context(), fac, fac, "c-abc")
		require.NoError(t, err)
		assert.True(t, viaSteve)
		require.Len(t, items, 2)
		assert.Equal(t, []string{"ns-a", "ns-b"}, []string{items[0].GetName(), items[1].GetName()})
		for _, item := range items {
			assert.NotContains(t, item.Object, "links", "the Steve fields are removed")
			assert.NotContains(t, item.Object, "id")
		}
		assert.Equal(t, []string{steveNamespacesPath}, root.requested())
	})

	for name, refusal := range map[string]error{
		"401":              kubeStatus(http.StatusUnauthorized, "Unauthorized", "no"),
		"404":              kubeStatus(http.StatusNotFound, "NotFound", "no"),
		"500":              kubeStatus(http.StatusInternalServerError, "InternalError", "no"),
		"403 with no body": clierr.FromResponse("", http.MethodGet, http.StatusForbidden, []byte("denied"), nil),
		"no status":        clierr.New(clierr.CodeRBAC, "namespaces is forbidden"),
	} {
		t.Run("another response: "+name, func(t *testing.T) {
			t.Parallel()
			root := &steveRoot{serve: steveResponses}
			fac := &steveFactory{client: &refusedClient{listErr: refusal}, root: root}
			_, _, err := NamespacesAfterForbidden(t.Context(), fac, fac, "c-abc")
			assert.Same(t, refusal, err)
			assert.Empty(t, root.requested())
			assert.Zero(t, fac.rootCalls, "no root client is asked for")
		})
	}

	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run("the Steve API responds "+http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			refusal := forbiddenAcross("namespaces")
			root := &steveRoot{serve: func(string, int) (int, any) { return status, nil }}
			fac := &steveFactory{client: &refusedClient{listErr: refusal}, root: root}
			_, _, err := NamespacesAfterForbidden(t.Context(), fac, fac, "c-abc")
			assert.Same(t, refusal, err, "the error is the Kubernetes API's")
		})
	}

	t.Run("no root client", func(t *testing.T) {
		t.Parallel()
		refusal := forbiddenAcross("namespaces")
		_, _, err := NamespacesAfterForbidden(t.Context(), &recFactory{client: &refusedClient{listErr: refusal}}, nil, "c-abc")
		assert.Same(t, refusal, err)
	})
}

// TestNamespacesAfterForbiddenTakesNoClient asserts that no parameter of
// NamespacesAfterForbidden is a client. The function gets its client from the
// factory; a caller cannot hand it the client of another user.
func TestNamespacesAfterForbiddenTakesNoClient(t *testing.T) {
	t.Parallel()
	fn := reflect.TypeOf(NamespacesAfterForbidden)
	clientType := reflect.TypeFor[engine.ClusterClient]()
	for i := range fn.NumIn() {
		param := fn.In(i)
		assert.False(t, param.Implements(clientType), "parameter %d (%s) is a ClusterClient", i, param)
	}
}
