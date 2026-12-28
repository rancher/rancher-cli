package user

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const steveRoleTemplatesPath = "/v1/management.cattle.io.roletemplates"

// proxyRefusal is the error of Rancher's proxy to the local cluster for a
// caller who cannot get the local cluster: a 403 with no Kubernetes Status.
func proxyRefusal() error {
	status := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusForbidden}}
	return clierr.New(clierr.CodeRBAC, "the server refused the request").WithCause(status)
}

// steveRoleTemplates is a root client that serves the role templates the way
// the Steve API lists them, with the objects under data, and counts the
// requests. refuse, when not zero, is the status of every response.
type steveRoleTemplates struct {
	mu     sync.Mutex
	items  []map[string]any
	refuse int
	paths  []string
}

func (s *steveRoleTemplates) GetJSON(_ context.Context, path string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = append(s.paths, path)
	if s.refuse == 0 && path == steveRoleTemplatesPath {
		return json.Marshal(map[string]any{"type": "collection", "data": s.items, "count": len(s.items), "revision": "1"})
	}
	status := http.StatusNotFound
	if s.refuse != 0 {
		status = s.refuse
	}
	return nil, clierr.FromResponse("rancher root GET "+path, http.MethodGet, status, nil, &clierr.Request{})
}

func (s *steveRoleTemplates) Root() (engine.RootClient, error) { return s, nil }

func (s *steveRoleTemplates) requested() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

// steveCandidateTemplates are the role templates of lockedCandidateTemplates,
// as Steve lists them.
func steveCandidateTemplates() []map[string]any {
	var out []map[string]any
	for _, rt := range lockedCandidateTemplates() {
		obj := map[string]any{
			"id": rt.GetName(), "type": "management.cattle.io.roletemplate", "links": map[string]any{"self": "x"},
			"metadata": map[string]any{"name": rt.GetName(), "fields": []any{rt.GetName()}, "relationships": nil},
		}
		for k, v := range rt.Object {
			if k != "metadata" {
				obj[k] = v
			}
		}
		out = append(out, obj)
	}
	return out
}

func planWithRoots(t *testing.T, client engine.ClusterClient, roots engine.RootClientFactory, in runtime.Input) error {
	t.Helper()
	cmd := NewCreate(stubUserFactory{c: client}, roots, fakeSrc{body: []byte(testPassword)}).(runtime.MutatingCommand)
	_, _, err := cmd.Plan(t.Context(), in)
	return err
}

// TestCreateUserGlobalRoleCandidatesReadRoleTemplatesThroughSteve asserts that
// the candidates of a NOT_FOUND error of --global-role, for a caller that
// Rancher's proxy to the local cluster refuses the role templates, include a
// global role that inherits an unlocked role template, which they leave out
// when the role templates are read from the Kubernetes API only, and leave out
// one that inherits a locked or a missing one. The role templates are read
// once, through the Steve API; a Steve refusal leaves the global roles that
// inherit no role template.
// Mutation: listRoleTemplateObjects lists with the client; the nil check of
// roots is removed.
func TestCreateUserGlobalRoleCandidatesReadRoleTemplatesThroughSteve(t *testing.T) {
	t.Parallel()
	all := []string{
		"global-open", "global-empty-list", "global-inherits-open", "global-inherits-hidden",
		"global-inherits-false", "global-inherits-parent-of-locked",
	}
	tests := []struct {
		name      string
		steve     *steveRoleTemplates
		noRoots   bool
		want      []string
		wantPaths []string
	}{
		{name: "Steve lists the role templates", steve: &steveRoleTemplates{items: steveCandidateTemplates()}, want: all, wantPaths: []string{steveRoleTemplatesPath}},
		{name: "Steve refuses", steve: &steveRoleTemplates{refuse: http.StatusForbidden}, want: []string{"global-open", "global-empty-list"}, wantPaths: []string{steveRoleTemplatesPath}},
		{name: "no root client", steve: &steveRoleTemplates{}, noRoots: true, want: []string{"global-open", "global-empty-list"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeUserClient{roles: lockedCandidateGlobalRoles(), roleTemplates: lockedCandidateTemplates(), roleTemplateListErr: proxyRefusal()}
			var roots engine.RootClientFactory = tt.steve
			if tt.noRoots {
				roots = nil
			}
			err := planWithRoots(t, client, roots, typedInput("zzz-none"))
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "want a *clierr.Error, got %v", err)
			assert.Equal(t, clierr.CodeNotFound, ce.Code)
			assert.Equal(t, tt.want, lockedCandidateIDs(ce))
			assert.Equal(t, tt.wantPaths, tt.steve.requested())
			assert.Equal(t, 1, client.roleTemplateListCalls, "the client is asked once and refused")
			assert.Empty(t, client.writes)
		})
	}
}
