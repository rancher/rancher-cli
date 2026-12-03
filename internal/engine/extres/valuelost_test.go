package extres

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// lostCreate is the error the cluster client returns for a create of the
// kind key, which sends no name, when the request was sent and the response
// was lost.
func lostCreate(key, resource string) *clierr.Error {
	k, _ := kinds.Lookup(key)
	return clierr.UnknownOutcome("the request to create "+resource, "the connection failed", io.EOF, kinds.ReadCommand(k, "", "", "local"))
}

// labelRecorder is a fakeClient that records the labels of the object of
// every create, the dry run first.
type labelRecorder struct {
	*fakeClient
	labels []map[string]string
}

func (r *labelRecorder) Create(ctx context.Context, gvr schema.GroupVersionResource, ns string, obj *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	r.labels = append(r.labels, obj.GetLabels())
	return r.fakeClient.Create(ctx, gvr, ns, obj, dryRun)
}

// labelFactory gives the labelRecorder as the client of every cluster.
type labelFactory struct {
	stubFactory
	r *labelRecorder
}

func (f labelFactory) Cluster(context.Context, string) (engine.ClusterClient, error) { return f.r, nil }

// requestIDCommands are the two commands that set the request-id label, with
// the get of their kind by that label, the hint after a lost response, and
// the text they add to its message.
var requestIDCommands = []struct {
	name string
	cmd  func(engine.ClusterClientFactory) runtime.Command
	lost *clierr.Error
	list func(id string) string
	want func(id string) string
}{
	{"create token", NewCreateToken, lostCreate("token", "tokens.ext.cattle.io"), func(id string) string {
		return clierr.Rancher + " get token --selector 'cli.rancher.io/request-id=" + id + "' -o yaml"
	}, func(id string) string {
		return "; if the request created a token, its bearer token was never shown and cannot be read later; list it with: " +
			clierr.Rancher + " get token --selector 'cli.rancher.io/request-id=" + id + "' -o yaml; <name> is the name that list shows, and to delete the token add --apply --yes after reading the preview of: " +
			clierr.Rancher + " delete token <name> --dry-run"
	}},
	{"create kubeconfig", NewCreateKubeconfig, lostCreate("kubeconfig", "kubeconfigs.ext.cattle.io"), func(id string) string {
		return clierr.Rancher + " get kubeconfig --selector 'cli.rancher.io/request-id=" + id + "' -o yaml"
	}, func(id string) string {
		return "; if the request created a kubeconfig, its content was never shown and cannot be read later; list it with: " +
			clierr.Rancher + " get kubeconfig --selector 'cli.rancher.io/request-id=" + id + "' -o yaml; <name> is the name that list shows, and to delete the kubeconfig add --apply --yes after reading the preview of: " +
			clierr.Rancher + " delete kubeconfig <name> --dry-run"
	}},
}

// runRequestIDCommand plans and runs cmd against a client whose real create
// returns realCreateErr, and returns the labels of the dry run and of the
// real create and the error of the run.
func runRequestIDCommand(t *testing.T, cmd func(engine.ClusterClientFactory) runtime.Command, realCreateErr error) ([]map[string]string, error) {
	t.Helper()
	r := &labelRecorder{fakeClient: &fakeClient{realCreateErr: realCreateErr, name: "created-1"}}
	mc, ok := cmd(labelFactory{r: r}).(runtime.MutatingCommand)
	require.True(t, ok)
	_, exec, err := mc.Plan(t.Context(), in{s: map[string]string{"description": "ci"}})
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.Len(t, r.labels, 2, "a dry run and a real create")
	return r.labels, err
}

// TestACreateWhoseValueIsShownOnceSaysWhatALostResponseLeaves asserts that
// create token and create kubeconfig, whose create response holds the only
// copy of the value they show once, keep the unknown-outcome error of a
// create whose response was lost and add that the value of an object the
// request created was never shown and cannot be read later, with the list
// that finds exactly that object, the selector of the request-id label with
// the value the create sent, which is also the hint.
func TestACreateWhoseValueIsShownOnceSaysWhatALostResponseLeaves(t *testing.T) {
	t.Parallel()
	for _, tt := range requestIDCommands {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			labels, err := runRequestIDCommand(t, tt.cmd, tt.lost)
			id := labels[1][requestIDLabel]
			require.NotEmpty(t, id, "the real create sends the request-id label")
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.True(t, ce.OutcomeUnknown)
			assert.False(t, ce.RetryableInOutput())
			assert.Equal(t, tt.list(id), ce.Hint, "the hint is the get of the objects with the label value the create sent")
			assert.Equal(t, tt.lost.Message+tt.want(id), ce.Message)
			require.ErrorIs(t, err, io.EOF, "the create's error stays the cause")
		})
	}
}

// TestACreateWhoseValueIsShownOnceSendsOneRequestIDPerRun asserts that create
// token and create kubeconfig send the request-id label with the same value
// in the dry run and the real create (the preview shows the label the create
// sends), and with another value on another run.
func TestACreateWhoseValueIsShownOnceSendsOneRequestIDPerRun(t *testing.T) {
	t.Parallel()
	for _, tt := range requestIDCommands {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			first, _ := runRequestIDCommand(t, tt.cmd, nil)
			second, _ := runRequestIDCommand(t, tt.cmd, nil)
			for _, labels := range [][]map[string]string{first, second} {
				assert.NotEmpty(t, labels[0][requestIDLabel], "the dry run sends the label")
				assert.Equal(t, labels[0][requestIDLabel], labels[1][requestIDLabel], "the real create sends the label of the dry run")
			}
			assert.NotEqual(t, first[0][requestIDLabel], second[0][requestIDLabel], "each run sends its own value")
		})
	}
}

// TestACreateWhoseValueIsShownOnceKeepsAnErrorWithAKnownResult asserts that
// an error of the create that is not an unknown result is returned as it is,
// for create token and create kubeconfig, and that the refusal create
// kubeconfig makes of the request-token lookup of a Rancher before 2.15 gains
// no text about a value that was never shown and cannot be read later.
func TestACreateWhoseValueIsShownOnceKeepsAnErrorWithAKnownResult(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		cmd  func(engine.ClusterClientFactory) runtime.Command
		err  *clierr.Error
	}{
		{"create token", NewCreateToken, clierr.New(clierr.CodeRBAC, "tokens.ext.cattle.io is forbidden")},
		{"create kubeconfig", NewCreateKubeconfig, clierr.New(clierr.CodeRBAC, "kubeconfigs.ext.cattle.io is forbidden")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := runRequestIDCommand(t, tt.cmd, tt.err)
			assert.Same(t, tt.err, err)
		})
	}
	t.Run("create kubeconfig refused for the request-token lookup", func(t *testing.T) {
		t.Parallel()
		var asks int
		client := &fakeClient{realCreateErr: lookupForbidden(t)}
		factory := versionFactory{c: client, version: "v2.14.5", login: "prod", versionAsks: &asks}
		_, exec, err := planKubeconfig(t, NewCreateKubeconfig(factory), in{s: map[string]string{}})
		require.NoError(t, err)
		_, err = exec(t.Context())
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok)
		assert.Equal(t, clierr.CodeCapabilityUnsupported, ce.Code)
		assert.False(t, ce.OutcomeUnknown)
		refusal, ok := errors.AsType[*clierr.Error](refuseUnsupportedTokenLookup(t.Context(), factory, lookupForbidden(t)))
		require.True(t, ok)
		assert.Equal(t, refusal.Message, ce.Message, "the refusal gains no text")
		assert.NotContains(t, ce.Message, "was never shown and cannot be read later")
	})
}
