package resources

import (
	"context"
	"errors"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// TestGuardedDeleteWithObjectWarningsPassesTheObjectItReadAndTheEffectCluster
// asserts that objectWarnings gets the object that the delete read, with its
// resourceVersion, and the cluster of the Effect, and that its warnings follow
// the fixed warnings of the command.
func TestGuardedDeleteWithObjectWarningsPassesTheObjectItReadAndTheEffectCluster(t *testing.T) {
	t.Parallel()
	client := &delClient{obj: objWithRV("web", "42")}
	fac := &recFactory{client: client, resolve: map[string]string{"prod": "c-abc"}}
	var calls int
	var seen *unstructured.Unstructured
	var seenCluster string
	cmd := NewGuardedDeleteWithObjectWarnings(mustKind(t, "pod"), fac, nil,
		func(_ context.Context, obj *unstructured.Unstructured, effectCluster string) []string {
			calls++
			seen, seenCluster = obj, effectCluster
			return []string{"first of " + obj.GetName(), "second"}
		}, "fixed")

	eff, exec, err := planDelete(t, cmd, input{args: []string{"web"}, s: map[string]string{"cluster": "prod", "namespace": "team-a"}})
	require.NoError(t, err)
	require.NotNil(t, exec)
	assert.Equal(t, 1, calls)
	require.NotNil(t, seen)
	assert.Equal(t, "web", seen.GetName())
	assert.Equal(t, "42", seen.GetResourceVersion())
	assert.Equal(t, "c-abc", seenCluster)
	assert.Equal(t, "c-abc", eff.Cluster)
	assert.Equal(t, []string{"fixed", "first of web", "second"}, eff.Warnings)
}

// TestGuardedDeleteWithObjectWarningsIsNotCalledWhenTheGuardRefusesOrThePlanFails
// asserts that objectWarnings is called only for a plan that succeeded: a
// refusal of the guard and a failed dry-run end the plan before it.
func TestGuardedDeleteWithObjectWarningsIsNotCalledWhenTheGuardRefusesOrThePlanFails(t *testing.T) {
	t.Parallel()
	in := input{args: []string{"web"}, s: map[string]string{"cluster": "prod", "namespace": "team-a"}}
	refuse := func(context.Context, runtime.Input) error { return clierr.New(clierr.CodeValidation, "no") }
	for name, tc := range map[string]struct {
		client *delClient
		guard  func(context.Context, runtime.Input) error
	}{
		"the guard refuses": {&delClient{obj: objWithRV("web", "42")}, refuse},
		"the dry-run fails": {&delClient{obj: objWithRV("web", "42"), dryRunErr: clierr.New(clierr.CodeRBAC, "forbidden")}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls int
			cmd := NewGuardedDeleteWithObjectWarnings(mustKind(t, "pod"), &recFactory{client: tc.client}, tc.guard,
				func(context.Context, *unstructured.Unstructured, string) []string { calls++; return []string{"w"} })
			_, exec, err := planDelete(t, cmd, in)
			require.Error(t, err)
			assert.Nil(t, exec)
			assert.Zero(t, calls)
		})
	}
}

// TestGuardedDeleteWithObjectWarningsAddsNothingForAnObjectTheCallerCannotGet
// asserts that the uid path, which reads no object, does not call
// objectWarnings and keeps the warnings that it has.
func TestGuardedDeleteWithObjectWarningsAddsNothingForAnObjectTheCallerCannotGet(t *testing.T) {
	t.Parallel()
	refused := apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "web",
		errors.New(`User "u" cannot get resource "pods" in API group "" in the namespace "team-a"`))
	client := &uidDelClient{delClient: &delClient{getErr: refused}}
	var calls int
	cmd := NewGuardedDeleteWithObjectWarnings(mustKind(t, "pod"), &recFactory{client: client}, nil,
		func(context.Context, *unstructured.Unstructured, string) []string {
			calls++
			return []string{"object warning"}
		}, "fixed")

	eff, exec, err := planDelete(t, cmd, input{args: []string{"web"}, s: map[string]string{"cluster": "prod", "namespace": "team-a"}})
	require.NoError(t, err)
	require.NotNil(t, exec)
	assert.Equal(t, "u1", eff.UID, "the delete took the uid path")
	assert.Zero(t, calls)
	assert.NotContains(t, eff.Warnings, "object warning")
	assert.Contains(t, eff.Warnings, "fixed")
}
