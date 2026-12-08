package projects

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/client/kube"
	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// namespaceWrite is one write request the namespace server received.
type namespaceWrite struct {
	method string
	dryRun bool
	body   map[string]any
}

// namespaceServer is an httptest Kubernetes API that serves one namespace
// by GET and records every write to the namespaces collection, responding to
// each with the object it was sent.
type namespaceServer struct {
	mu     sync.Mutex
	ns     map[string]any
	writes []namespaceWrite
	reqs   []string
}

const namespacesPath = "/k8s/clusters/c-x/api/v1/namespaces"

func (s *namespaceServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.reqs = append(s.reqs, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if !strings.HasPrefix(r.URL.Path, namespacesPath) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		return
	}
	if r.Method == http.MethodGet {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.ns == nil {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
			return
		}
		_ = json.NewEncoder(w).Encode(s.ns)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	s.mu.Lock()
	s.writes = append(s.writes, namespaceWrite{method: r.Method, dryRun: r.URL.Query().Get("dryRun") != "", body: body})
	s.mu.Unlock()
	if r.Method == http.MethodPost {
		w.WriteHeader(http.StatusCreated)
	}
	_, _ = w.Write(raw)
}

// requests lists every request the server received, as "METHOD path".
func (s *namespaceServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reqs...)
}

func (s *namespaceServer) recorded() []namespaceWrite {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]namespaceWrite(nil), s.writes...)
}

// newNamespaceClient starts a namespace server holding ns (none when nil)
// and returns the real cluster client of cluster c-x aimed at it.
func newNamespaceClient(t *testing.T, ns *unstructured.Unstructured) (engine.ClusterClient, *namespaceServer) {
	t.Helper()
	s := &namespaceServer{}
	if ns != nil {
		s.ns = ns.Object
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	rc, err := kube.RESTConfig(config.Effective{URL: srv.URL, Token: "id:secret"}, "c-x")
	require.NoError(t, err)
	rc.Transport = srv.Client().Transport
	client, err := provider.NewClusterClient(rc, "c-x")
	require.NoError(t, err)
	return client, s
}

// served is ns with the apiVersion and kind the Kubernetes API serves it
// with.
func served(ns *unstructured.Unstructured) *unstructured.Unstructured {
	ns.SetAPIVersion("v1")
	ns.SetKind("Namespace")
	return ns
}

// jsonObject is obj as it reads back from JSON, for a comparison with a
// decoded request body.
func jsonObject(t *testing.T, obj *unstructured.Unstructured) map[string]any {
	t.Helper()
	raw, err := json.Marshal(obj.Object)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// membershipWriteCase is one command that composes a membership write: the
// namespace the server holds (nil for a create), the input, and the object
// the command must send, built with SetMembership or ClearMembership.
type membershipWriteCase struct {
	name string
	// plan is the name of the function of the package that composes the
	// write, as membershipWriteCallers reports it.
	plan    string
	command func(engine.ClusterClientFactory) runtime.Command
	ns      *unstructured.Unstructured
	input   in
	want    func() *unstructured.Unstructured
}

// membershipWriteCases lists every command that composes a membership
// write: create namespace --project, project add-namespace, project
// move-namespace and project remove-namespace.
func membershipWriteCases() []membershipWriteCase {
	inProject := func() *unstructured.Unstructured { return served(namespaceObj("team-a", "p-2")) }
	inNone := func() *unstructured.Unstructured { return served(namespaceObj("team-a", "")) }
	set := func(base func() *unstructured.Unstructured) func() *unstructured.Unstructured {
		return func() *unstructured.Unstructured {
			obj := base()
			SetMembership(obj, "c-x", "p-1")
			return obj
		}
	}
	cleared := func(base func() *unstructured.Unstructured) func() *unstructured.Unstructured {
		return func() *unstructured.Unstructured {
			obj := base()
			ClearMembership(obj)
			return obj
		}
	}
	target := in{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{"team-a"}}
	onCluster := in{s: map[string]string{"cluster": "c-x"}, a: []string{"team-a"}}
	return []membershipWriteCase{
		{name: "create namespace --project", plan: "createNamespaceCmd.Plan", command: NewCreateNamespace, input: target,
			want: set(func() *unstructured.Unstructured {
				return &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "team-a"},
				}}
			})},
		{name: "project add-namespace", plan: "addNamespaceCmd.Plan", command: NewAddNamespace, ns: inNone(), input: target, want: set(inNone)},
		{name: "project move-namespace", plan: "moveNamespaceCmd.Plan", command: func(c engine.ClusterClientFactory) runtime.Command { return NewMoveNamespace(c, completion.Source{}) }, ns: inProject(), input: target, want: set(inProject)},
		{name: "project remove-namespace", plan: "removeNamespaceCmd.Plan", command: NewRemoveNamespace, ns: inProject(), input: onCluster, want: cleared(inProject)},
	}
}

// membershipWriteCallers returns the functions and methods of the
// non-test files of the package in dir that call SetMembership or
// ClearMembership, named Recv.Name for a method and Name otherwise.
func membershipWriteCallers(t *testing.T, dir string) []string {
	t.Helper()
	return callersOf(t, dir, "SetMembership", "ClearMembership")
}

// callersOf returns the functions and methods of the non-test files of the
// package in dir that call a function of the given names, named Recv.Name
// for a method and Name otherwise.
func callersOf(t *testing.T, dir string, callees ...string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var callers []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			calls := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if id, ok := call.Fun.(*ast.Ident); ok && slices.Contains(callees, id.Name) {
						calls = true
					}
				}
				return !calls
			})
			if !calls {
				continue
			}
			name := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				recv := fd.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			callers = append(callers, name)
		}
	}
	slices.Sort(callers)
	return callers
}

// TestEveryMembershipWriteCallerHasARowInTheWriteTable asserts the
// functions of the package that call SetMembership or ClearMembership are
// exactly the functions the write table names: a command that composes a
// membership write has a row, and a row lists a function that still does.
func TestEveryMembershipWriteCallerHasARowInTheWriteTable(t *testing.T) {
	t.Parallel()
	var rows []string
	for _, tc := range membershipWriteCases() {
		require.NotEmpty(t, tc.plan, "row %q lists the function that composes its write", tc.name)
		rows = append(rows, tc.plan)
	}
	slices.Sort(rows)
	assert.Equal(t, rows, membershipWriteCallers(t, "."),
		"a function that calls SetMembership or ClearMembership needs a row in membershipWriteCases, and a row needs a function that calls one")
}

// TestEveryMembershipWriteIsTheOneSetMembershipComposes asserts, for every
// command that composes a membership write, that each write it sends to a
// real server, the dry-run and the write, carries exactly the object
// SetMembership or ClearMembership makes of the namespace read (or of the
// namespace built, for create namespace).
func TestEveryMembershipWriteIsTheOneSetMembershipComposes(t *testing.T) {
	t.Parallel()
	for _, tc := range membershipWriteCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, srv := newNamespaceClient(t, tc.ns)
			_, exec, err := planMembership(t, projectCtx(t, "p-1"), tc.command(stubFactory{c: client}), tc.input)
			require.NoError(t, err)
			require.NotNil(t, exec)
			_, err = exec(t.Context())
			require.NoError(t, err)

			writes := srv.recorded()
			require.NotEmpty(t, writes)
			want := jsonObject(t, tc.want())
			var applied int
			for _, w := range writes {
				assert.Equal(t, want, w.body, "a %s (dry run %t) sends what the membership helpers compose", w.method, w.dryRun)
				if !w.dryRun {
					applied++
				}
			}
			assert.Equal(t, 1, applied, "one write that is not a dry run")
		})
	}
}

// TestMoveNamespaceIsOneWriteThatKeepsTheProjectFields asserts a move
// sends one dry-run and one write, and that no request it sends leaves the
// namespace without the project fields.
func TestMoveNamespaceIsOneWriteThatKeepsTheProjectFields(t *testing.T) {
	t.Parallel()
	client, srv := newNamespaceClient(t, served(namespaceObj("team-a", "p-2")))
	_, exec, err := planMembership(t, projectCtx(t, "p-1"), NewMoveNamespace(stubFactory{c: client}, completion.Source{}),
		in{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{"team-a"}})
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)

	want := served(namespaceObj("team-a", "p-2"))
	SetMembership(want, "c-x", "p-1")
	writes := srv.recorded()
	require.Len(t, writes, 2, "one dry-run, then one write")
	assert.True(t, writes[0].dryRun)
	assert.False(t, writes[1].dryRun)
	for _, w := range writes {
		assert.Equal(t, http.MethodPut, w.method)
		assert.True(t, IsMember(&unstructured.Unstructured{Object: w.body}, "c-x", "p-1"), "every request names the target project")
		assert.Equal(t, jsonObject(t, want), w.body, "every request carries the project fields SetMembership writes")
	}
}
