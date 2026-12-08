package projects

import (
	"context"
	"slices"
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// TestEveryCommandThatSetsMembershipWarnsOfTheResourceQuota asserts that
// each command that calls SetMembership (the functions the scan of the source
// finds, each with a row in membershipWriteCases), run on a namespace in no
// project, has the preview warning of the ResourceQuota and LimitRange when
// the target project sets resourceQuota or containerDefaultResourceLimit, or
// the namespace has its own resource quota or default container resource
// limit annotation, and none otherwise; and that none of them warns for a
// namespace already in the target project. The warning text of project
// add-namespace is the text of project move-namespace; create namespace
// --project has its own text.
// The scan reads this package only; test/conformance fails on a use of
// SetMembership or ClearMembership anywhere else.
func TestEveryCommandThatSetsMembershipWarnsOfTheResourceQuota(t *testing.T) {
	t.Parallel()
	setters := callersOf(t, ".", "SetMembership")
	require.NotEmpty(t, setters)

	withAnnotation := func(key string) func(*unstructured.Unstructured) {
		return func(ns *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(ns.Object, `{"limit":{"limitsCpu":"1"}}`, "metadata", "annotations", key)
		}
	}
	tests := []struct {
		name string
		// target is the project the command writes the namespace into.
		target runtime.Project
		// annotate sets annotations of the namespace the command reads; the
		// test skips such a row for a command that creates the namespace, which
		// has no annotation of its own.
		annotate func(*unstructured.Unstructured)
		want     bool
	}{
		{name: "target with a resource quota", target: runtime.Project{ResourceQuota: true}, want: true},
		{name: "target with default container resource limits", target: runtime.Project{ContainerDefaultResourceLimit: true}, want: true},
		{name: "namespace with its own resource quota", annotate: withAnnotation("field.cattle.io/resourceQuota"), want: true},
		{name: "namespace with its own default container resource limit", annotate: withAnnotation("field.cattle.io/containerDefaultResourceLimit"), want: true},
		{name: "no resource quota anywhere"},
	}

	var checked []string
	for _, tc := range membershipWriteCases() {
		if !slices.Contains(setters, tc.plan) {
			continue
		}
		checked = append(checked, tc.plan)
		wantWarning := moveResourceQuotaWarning
		if tc.plan == "createNamespaceCmd.Plan" {
			wantWarning = createResourceQuotaWarningText
		}
		for _, tt := range tests {
			if tt.annotate != nil && tc.ns == nil {
				continue
			}
			t.Run(tc.name+": "+tt.name, func(t *testing.T) {
				t.Parallel()
				client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{}}
				if tc.ns != nil {
					ns := namespaceObj("team-a", "")
					if tt.annotate != nil {
						tt.annotate(ns)
					}
					client.namespaces["team-a"] = ns
				}
				eff, _, err := planMembership(t, quotaCtx(t, tt.target), tc.command(stubFactory{c: client}), tc.input)
				require.NoError(t, err)
				if tt.want {
					assert.Equal(t, []string{wantWarning}, eff.Warnings)
					return
				}
				assert.Empty(t, eff.Warnings)
			})
		}
		if tc.ns == nil {
			continue
		}
		t.Run(tc.name+": already in the target project", func(t *testing.T) {
			t.Parallel()
			ns := namespaceObj("team-a", "p-1")
			withAnnotation("field.cattle.io/resourceQuota")(ns)
			client := &membershipClient{namespaces: map[string]*unstructured.Unstructured{"team-a": ns}}
			eff, _, err := planMembership(t, quotaCtx(t, runtime.Project{ResourceQuota: true, ContainerDefaultResourceLimit: true}), tc.command(stubFactory{c: client}), tc.input)
			require.NoError(t, err)
			assert.Empty(t, eff.Warnings)
		})
	}
	assert.ElementsMatch(t, setters, checked, "every function that calls SetMembership has a row in membershipWriteCases")
}

// createResourceQuotaWarningText is the preview warning of create namespace
// --project for team-a and project p-1 when a resource quota or default
// container resource limits apply.
const createResourceQuotaWarningText = "Rancher can create team-a's ResourceQuota and LimitRange from p-1's defaults: the ResourceQuota when p-1 sets a resource quota and a default resource quota for namespaces, the LimitRange when p-1 sets default container resource limits"

// quotaCtx carries project p-1 on cluster c-x with the resource fields of
// target, as the pipeline resolves a typed --project.
func quotaCtx(t *testing.T, target runtime.Project) context.Context {
	t.Helper()
	target.Cluster, target.ID, target.DisplayName = "c-x", "p-1", "web"
	return runtime.WithProject(t.Context(), target)
}
