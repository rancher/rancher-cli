package projects

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// fleetNamespaceNames are the names kinds.IsFleetNamespace matches.
var fleetNamespaceNames = []string{"fleet-local", "fleet-default", "cattle-fleet-clusters-system"}

// fleetRefusals is, for each function of the package that calls
// SetMembership, the refusal it returns for a Fleet namespace, as a format
// with the namespace name.
var fleetRefusals = map[string]string{
	"addNamespaceCmd.Plan":    "%s is a Fleet namespace; project add-namespace does not add it",
	"createNamespaceCmd.Plan": "%s is a Fleet namespace; create namespace --project does not add it to a project",
	"moveNamespaceCmd.Plan":   "%s is a Fleet namespace; project move-namespace does not move it",
}

// fleetRefusalAllowlist is, for each function of the package that calls
// ClearMembership but not SetMembership, the reason it accepts a Fleet
// namespace.
var fleetRefusalAllowlist = map[string]string{
	"removeNamespaceCmd.Plan": "it clears the project fields of a namespace and sets none; it accepts a Fleet namespace in a project",
}

// fleetLabeled returns a namespace with the given name, in project projectID
// (in no project when projectID is empty), with the label
// fleet.cattle.io/managed set to value.
func fleetLabeled(name, projectID, value string) *unstructured.Unstructured {
	ns := namespaceObj(name, projectID)
	_ = unstructured.SetNestedField(ns.Object, value, "metadata", "labels", "fleet.cattle.io/managed")
	return ns
}

// TestEveryMembershipWriteCallerRefusesAFleetNamespaceOrIsListed asserts
// each function of the package that calls SetMembership or ClearMembership
// has a refusal text in fleetRefusals (when it calls SetMembership) or a row
// in fleetRefusalAllowlist (when it calls only ClearMembership), and that
// each entry of both tables is such a function. The scan sees a call of
// SetMembership or ClearMembership only by its identifier; a call through a
// function value is not seen.
func TestEveryMembershipWriteCallerRefusesAFleetNamespaceOrIsListed(t *testing.T) {
	t.Parallel()
	setters := callersOf(t, ".", "SetMembership")
	callers := membershipWriteCallers(t, ".")
	require.NotEmpty(t, setters)

	var refused, listed []string
	for _, caller := range callers {
		_, isRefused := fleetRefusals[caller]
		_, isListed := fleetRefusalAllowlist[caller]
		assert.True(t, isRefused != isListed, "%s calls SetMembership or ClearMembership: it needs a refusal in fleetRefusals or a row in fleetRefusalAllowlist, and not both", caller)
		if slices.Contains(setters, caller) {
			assert.False(t, isListed, "%s calls SetMembership: it cannot be in fleetRefusalAllowlist", caller)
		}
		if isRefused {
			refused = append(refused, caller)
		}
		if isListed {
			listed = append(listed, caller)
		}
	}
	assert.Len(t, refused, len(fleetRefusals), "each entry of fleetRefusals is a function that calls SetMembership or ClearMembership")
	assert.Len(t, listed, len(fleetRefusalAllowlist), "each row of fleetRefusalAllowlist is a function that calls SetMembership or ClearMembership")
	for caller, why := range fleetRefusalAllowlist {
		assert.NotEmpty(t, why, "%s needs a reason", caller)
	}
}

// TestEveryCommandThatSetsMembershipRefusesAFleetNamespace asserts that each
// command that calls SetMembership (each has a row in membershipWriteCases)
// returns its refusal, before any request that writes, for each Fleet
// namespace name in no project. A command that reads the namespace also
// returns it for a namespace in another project or in the target project,
// and for the label fleet.cattle.io/managed with the value "true". A
// namespace with that label set to another value, or with a similar name, is
// planned as any other.
func TestEveryCommandThatSetsMembershipRefusesAFleetNamespace(t *testing.T) {
	t.Parallel()
	setters := callersOf(t, ".", "SetMembership")
	require.NotEmpty(t, setters)

	var checked []string
	for _, tc := range membershipWriteCases() {
		if !slices.Contains(setters, tc.plan) {
			continue
		}
		checked = append(checked, tc.plan)
		refusal, ok := fleetRefusals[tc.plan]
		require.True(t, ok, "%s needs an entry in fleetRefusals", tc.plan)

		type fleetCase struct {
			name  string
			ns    *unstructured.Unstructured
			fleet bool
		}
		projects := []struct{ name, id string }{{"in no project", ""}}
		if tc.ns != nil {
			projects = append(projects, struct{ name, id string }{"in another project", "p-2"}, struct{ name, id string }{"in the target project", "p-1"})
		}
		var cases []fleetCase
		for _, p := range projects {
			for _, name := range fleetNamespaceNames {
				cases = append(cases, fleetCase{name: name + " " + p.name, ns: served(namespaceObj(name, p.id)), fleet: true})
			}
			if tc.ns != nil {
				cases = append(cases, fleetCase{name: "label true " + p.name, ns: served(fleetLabeled("team-b", p.id, "true")), fleet: true})
			}
		}
		if tc.ns != nil {
			cases = append(cases, fleetCase{name: "label false", ns: served(fleetLabeled("team-c", "", "false"))})
		}
		cases = append(cases, fleetCase{name: "similar name", ns: served(namespaceObj("cattle-fleet-system", ""))})

		for _, c := range cases {
			t.Run(tc.name+": "+c.name, func(t *testing.T) {
				t.Parallel()
				name := c.ns.GetName()
				var existing *unstructured.Unstructured
				if tc.ns != nil {
					existing = c.ns
				}
				client, srv := newNamespaceClient(t, existing)
				input := in{s: tc.input.s, a: []string{name}}
				_, exec, err := planMembership(t, projectCtx(t, "p-1"), tc.command(stubFactory{c: client}), input)
				if !c.fleet {
					require.NoError(t, err)
					require.NotNil(t, exec)
					return
				}
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "got %v", err)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Equal(t, fmt.Sprintf(refusal, name), ce.Message)
				assert.Nil(t, exec)
				if tc.ns == nil {
					assert.Empty(t, srv.requests(), "no request")
					return
				}
				assert.Equal(t, []string{http.MethodGet + " " + namespacesPath + "/" + name}, srv.requests(), "only the read of the namespace")
			})
		}
	}
	assert.ElementsMatch(t, setters, checked, "every function that calls SetMembership has a row in membershipWriteCases")
}

// TestAddNamespaceRefusesAFleetNamespace asserts that a namespace Rancher's
// IsFleetNamespace function matches is refused with a VALIDATION error
// before any write or dry run: for each name that function matches and for
// the fleet.cattle.io/managed label with the value "true". The only request
// is the read of the namespace. The refusal applies whether the namespace is
// in another project, in no project or already in the target project, and
// replaces the hint to preview the move. A namespace in no project with that
// label set to another value, or with a similar name, is planned as any other.
func TestAddNamespaceRefusesAFleetNamespace(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		ns    *unstructured.Unstructured
		fleet bool
	}{
		{"fleet-local", namespaceObj("fleet-local", ""), true},
		{"fleet-default", namespaceObj("fleet-default", ""), true},
		{"cattle-fleet-clusters-system", namespaceObj("cattle-fleet-clusters-system", ""), true},
		{"label true", fleetLabeled("team-b", "", "true"), true},
		{"in another project", namespaceObj("fleet-default", "p-2"), true},
		{"already in the target project", namespaceObj("fleet-default", "p-1"), true},
		{"label false", fleetLabeled("team-c", "", "false"), false},
		{"similar name", namespaceObj("cattle-fleet-system", ""), false},
	}
	for _, tt := range tests {
		name := tt.ns.GetName()
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client, srv := newNamespaceClient(t, served(tt.ns))
			_, exec, err := planMembership(t, projectCtx(t, "p-1"), NewAddNamespace(stubFactory{c: client}), moveInput(name))
			if !tt.fleet {
				require.NoError(t, err)
				require.NotNil(t, exec)
				return
			}
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, name+" is a Fleet namespace; project add-namespace does not add it", ce.Message)
			assert.Empty(t, ce.Hint)
			assert.Nil(t, exec)
			assert.Equal(t, []string{http.MethodGet + " " + namespacesPath + "/" + name}, srv.requests(), "only the read of the namespace")
		})
	}
}

// TestCreateNamespaceWithProjectRefusesAFleetName asserts create namespace
// --project refuses each name kinds.IsFleetNamespace matches with a VALIDATION
// error before any request to the namespaces, and that the same name
// without --project, or a similar name with it, is planned as any other.
func TestCreateNamespaceWithProjectRefusesAFleetName(t *testing.T) {
	t.Parallel()
	for _, name := range fleetNamespaceNames {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, srv := newNamespaceClient(t, nil)
			_, exec, err := planMembership(t, projectCtx(t, "p-1"), NewCreateNamespace(stubFactory{c: client}), moveInput(name))
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, name+" is a Fleet namespace; create namespace --project does not add it to a project", ce.Message)
			assert.Nil(t, exec)
			assert.Empty(t, srv.requests(), "no request")
		})
		t.Run(name+" without a project", func(t *testing.T) {
			t.Parallel()
			client, _ := newNamespaceClient(t, nil)
			_, exec, err := planMembership(t, t.Context(), NewCreateNamespace(stubFactory{c: client}), in{s: map[string]string{"cluster": "c-x"}, a: []string{name}})
			require.NoError(t, err)
			require.NotNil(t, exec)
		})
	}
	t.Run("similar name", func(t *testing.T) {
		t.Parallel()
		client, _ := newNamespaceClient(t, nil)
		_, exec, err := planMembership(t, runtime.WithProject(t.Context(), runtime.Project{Cluster: "c-x", ID: "p-1", DisplayName: "web"}), NewCreateNamespace(stubFactory{c: client}), moveInput("cattle-fleet-system"))
		require.NoError(t, err)
		require.NotNil(t, exec)
	})
}
