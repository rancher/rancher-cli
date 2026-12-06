package access

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/rancher/rancher-cli/internal/client/kube"
	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/rbac"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// usersRefusedServer is Rancher's management API for a caller who may not
// read users (Rancher's cluster-owner role): every read of users answers the
// 403 Kubernetes answers. It records each request as "METHOD path".
type usersRefusedServer struct {
	mu       sync.Mutex
	requests []string
	// listUnavailable answers the list of users 503 instead of the 403.
	listUnavailable bool
}

func (s *usersRefusedServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/k8s/clusters/local/apis/management.cattle.io/v3/")
	s.mu.Lock()
	s.requests = append(s.requests, r.Method+" "+path)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	name, verb := strings.TrimPrefix(path, "users/"), "get"
	subject := fmt.Sprintf("users.management.cattle.io %q", name)
	if path == "users" {
		subject, verb = "users.management.cattle.io", "list"
	}
	if !strings.HasPrefix(path, "users") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if path == "users" && s.listUnavailable {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "ServiceUnavailable", "code": http.StatusServiceUnavailable,
			"message": "the server is currently unable to handle the request",
		})
		return
	}
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": http.StatusForbidden,
		"message": fmt.Sprintf(`%s is forbidden: User %q cannot %s resource "users" in API group "management.cattle.io" at the cluster scope`, subject, unreadCallerID, verb),
	})
}

func (s *usersRefusedServer) log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// usersRefusedLocal is the management cluster client of a caller who may
// not read users: reads of users go through the real provider client to
// usersRefusedServer, and the refusal reaches the code through the real
// error mapping; every other request goes to the fake.
type usersRefusedLocal struct {
	*fakeClient
	users engine.ClusterClient
}

func (c usersRefusedLocal) Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if gvr.Resource == "users" {
		return c.users.Get(ctx, gvr, ns, name)
	}
	return c.fakeClient.Get(ctx, gvr, ns, name)
}

func (c usersRefusedLocal) List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	if gvr.Resource == "users" {
		return c.users.List(ctx, gvr, ns, selector)
	}
	return c.fakeClient.List(ctx, gvr, ns, selector)
}

// refuseUsers wraps fake as the management client of a caller who may not
// read users, and returns the server that refuses them.
func refuseUsers(t *testing.T, fake *fakeClient) (usersRefusedLocal, *usersRefusedServer) {
	t.Helper()
	return serveUsers(t, fake, &usersRefusedServer{})
}

// serveUsers wraps fake as the management client whose reads of users srv
// answers.
func serveUsers(t *testing.T, fake *fakeClient, srv *usersRefusedServer) (usersRefusedLocal, *usersRefusedServer) {
	t.Helper()
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}))
	rc, err := kube.RESTConfig(config.Effective{URL: ts.URL, CA: caPEM, Token: "id:secret"}, engine.LocalCluster)
	require.NoError(t, err)
	client, err := provider.NewClusterClient(rc, engine.LocalCluster)
	require.NoError(t, err)
	return usersRefusedLocal{fakeClient: fake, users: client}, srv
}

// accessCommands is every access command, built over the given clients.
var accessCommands = map[string]func(engine.ClusterClientFactory, engine.RootClientFactory, engine.ClusterClient) runtime.Command{
	"NewCan": NewCan, "NewExplain": NewExplain, "NewList": NewList,
	"NewClusters": NewClusters, "NewProjects": NewProjects, "NewWhoCan": NewWhoCan,
}

// unreadUserID looks like an id Rancher generates for a user.
const unreadUserID = "u-7q9kc"

// unreadCallerID is the caller, a user who may not read users; it looks
// like an id Rancher generates, and --as with it continues unread too.
const unreadCallerID = "u-h8nw2"

// unreadPath is how the cluster answers the question about the --as user.
type unreadPath string

const (
	// pathImpersonated: the proxy admits the impersonation.
	pathImpersonated unreadPath = "impersonated"
	// pathSAR: the proxy refuses the impersonation, and the question is a
	// SubjectAccessReview the caller posts (can and explain).
	pathSAR unreadPath = "subjectAccessReview"
	// pathNoAccess: the proxy says the user has no access to the cluster
	// (can, explain and list).
	pathNoAccess unreadPath = "noClusterAccess"
)

// unreadPaths are the paths each command that takes --as answers by.
var unreadPaths = map[string][]unreadPath{
	"access can":      {pathImpersonated, pathSAR, pathNoAccess},
	"access explain":  {pathImpersonated, pathSAR, pathNoAccess},
	"access list":     {pathImpersonated, pathNoAccess},
	"access clusters": {pathImpersonated},
	"access projects": {pathImpersonated},
}

// unreadRemedyCluster is the cluster each command names in the remedy: the
// resolved cluster id, or the placeholder when the command was given none.
var unreadRemedyCluster = map[string]string{
	"access can":      "--cluster 'c-phmj7'",
	"access explain":  "--cluster 'c-phmj7'",
	"access list":     "--cluster 'c-phmj7'",
	"access clusters": "--cluster <cluster>",
	"access projects": "--cluster <cluster>",
}

// unreadOptions vary the run of runUnread.
type unreadOptions struct {
	// cluster is the --cluster value of access projects.
	cluster string
	// listUnavailable answers the list of users 503.
	listUnavailable bool
	// cachedGroup is a group Rancher has cached for the --as user id.
	cachedGroup string
	// user is a Rancher user the management cluster serves, by id and in the
	// list of users, instead of refusing the read of users.
	user *unstructured.Unstructured
}

// managementClient is the management cluster client of a run: the fake with
// every read of users refused, or, when o has a user, the fake serving it.
func (o unreadOptions) managementClient(t *testing.T, fake *fakeClient, srv *usersRefusedServer) (engine.ClusterClient, *usersRefusedServer) {
	t.Helper()
	if o.user == nil {
		return serveUsers(t, fake, srv)
	}
	fake.Objects[o.user.GetName()] = o.user
	users := fake.Lists["users||"]
	if users == nil {
		users = &unstructured.UnstructuredList{}
		fake.Lists["users||"] = users
	}
	users.Items = append(users.Items, *o.user)
	return fake, nil
}

// unreadRun is one run of an access command over a caller who may not read
// users.
type unreadRun struct {
	res     runtime.Result
	err     error
	factory *fakeFactory
	users   *usersRefusedServer
}

// sentUsers is every user the run named to a server as the subject of a
// question: each impersonated user, and the user of each
// SubjectAccessReview.
func (r unreadRun) sentUsers() []string {
	out := slices.Clone(r.factory.Impersonated)
	clients := []*fakeClient{r.factory.caller}
	for _, c := range r.factory.impersonated {
		clients = append(clients, c)
	}
	for _, c := range r.factory.clusters {
		clients = append(clients, c)
	}
	for _, c := range clients {
		c.mu.Lock()
		for _, req := range c.Reviews {
			if req.Kind != engine.ReviewSubjectAccess {
				continue
			}
			if user, ok, _ := unstructured.NestedString(req.Object.Object, "spec", "user"); ok {
				out = append(out, user)
			}
		}
		c.mu.Unlock()
	}
	return out
}

// identityAndNote is the identity the answer was asked as and its note.
func (r unreadRun) identityAndNote(t *testing.T, name string) (Identity, string) {
	t.Helper()
	switch name {
	case "access can":
		out := decodeCan(t, r.res)
		return out.Identity, out.Note
	case "access explain":
		out := decodeExplain(t, r.res)
		return out.Identity, out.Note
	case "access list":
		out := decodeList(t, r.res)
		return out.Identity, out.Note
	case "access clusters":
		return decodeClusters(t, r.res).Identity, ""
	default:
		return decodeProjects(t, r.res).Identity, ""
	}
}

// runUnread runs the command name with --as as over a caller who may not
// read users; id is the user id the run names, the cluster answers by path.
// A subject the proxy admits answers its identity review with its own name,
// as Rancher's proxy does for a user id.
func runUnread(t *testing.T, name string, path unreadPath, as, id string) unreadRun {
	t.Helper()
	return runUnreadWith(t, name, path, as, id, unreadOptions{})
}

// runUnreadWith is runUnread with options.
func runUnreadWith(t *testing.T, name string, path unreadPath, as, id string, o unreadOptions) unreadRun {
	t.Helper()
	users := &usersRefusedServer{listUnavailable: o.listUnavailable}
	impersonated := func(script ...scripted) map[string]*fakeClient {
		switch path {
		case pathSAR:
			script = []scripted{{resp: http403(`{"message":"not allowed to impersonate user"}`)}}
		case pathNoAccess:
			script = []scripted{{resp: http403("")}}
		default:
			script = append([]scripted{{resp: whoamiResp(id)}}, script...)
		}
		return map[string]*fakeClient{id: {script: script}}
	}
	var (
		cmd runtime.Command
		f   *fakeFactory
		in  runtime.Input
		srv *usersRefusedServer
	)
	switch name {
	case "access can", "access explain", "access list":
		answer := scripted{resp: sar(true, "")}
		if name == "access list" {
			answer = scripted{resp: review(engine.ReviewSelfSubjectRules, map[string]any{})}
		}
		// The caller answers its own question, and the
		// SubjectAccessReview posted when the proxy refuses the
		// impersonation.
		f = canFactory(unreadCallerID, answer)
		if path == pathSAR {
			f.caller.script[1] = sarSubject(true)
		}
		f.caller.Lists["rolebindings|team-a|"] = &unstructured.UnstructuredList{}
		f.caller.Lists["clusterrolebindings||"] = &unstructured.UnstructuredList{}
		if o.cachedGroup != "" {
			f.caller.Objects[id+"-attr"] = userAttrObj(id, o.cachedGroup)
		}
		var local engine.ClusterClient
		local, srv = o.managementClient(t, f.caller, users)
		strs := map[string]string{"namespace": "team-a", "as": as}
		switch name {
		case "access can":
			f.impersonated = impersonated(scripted{resp: sar(true, "")})
			cmd, in = NewCan(f, attrRootsFor(f.caller), local), canInput(strs, "get", "pods")
		case "access explain":
			f.impersonated = impersonated(scripted{resp: sar(false, "")})
			cmd, in = NewExplain(f, attrRootsFor(f.caller), local), canInput(strs, "get", "pods")
		default:
			f.impersonated = impersonated(scripted{resp: review(engine.ReviewSelfSubjectRules, map[string]any{})})
			cmd, in = NewList(f, attrRootsFor(f.caller), local), canInput(strs)
		}
	case "access clusters":
		fake := provenanceFixture()
		fake.script = []scripted{{resp: whoamiResp(unreadCallerID, "system:authenticated")}}
		f = &fakeFactory{caller: fake, impersonated: impersonated()}
		var local engine.ClusterClient
		local, srv = o.managementClient(t, fake, users)
		steveSrv := clustersServer(t, steveItem("c-prod", "prod"))
		cmd, in = &clustersCmd{clients: f, roots: rootsOver(fakeRootClient{steveSrv}, fake), local: local}, clustersInput(as, "")
	case "access projects":
		fake := provenanceFixture()
		fake.script = []scripted{{resp: whoamiResp(unreadCallerID, "system:authenticated")}}
		f = &fakeFactory{caller: fake, impersonated: impersonated(scripted{resp: sar(true, "")}),
			clusters: map[string]*fakeClient{"c-1": {script: []scripted{{resp: whoamiResp(unreadCallerID)}, {resp: sar(true, "")}}}}}
		var local engine.ClusterClient
		local, srv = o.managementClient(t, fake, users)
		steveSrv := steveServer(t, map[string]*stevePage{
			steveClustersPath:          page(steveItem("c-1", "prod")),
			steveProjectsPath:          page(steveProject("c-1", "p-a", "Payments")),
			steveNamespacesPath("c-1"): page(steveNamespace("c-1", "pay1", "p-a")),
		})
		cmd, in = &projectsCmd{clustersCmd{clients: f, roots: rootsOver(fakeRootClient{steveSrv}, fake), local: local}}, projectsInput(o.cluster, as, "")
	default:
		t.Fatalf("no fixture for %s", name)
	}
	res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), in, nil)
	return unreadRun{res: res, err: err, factory: f, users: srv}
}

// TestEveryAsCommandContinuesWithAnUnreadUserID asserts, for every access
// command that takes --as and every path its answer takes, against a server
// that refuses every read of users: a value shaped like a user id, and
// local://<id> of an id of any shape, continue with the id as the subject
// and the warning that it was not checked; a SubjectAccessReview about it
// carries the two system groups and the groups Rancher has cached for the
// id; a user the CLI did not read is never said to have no
// ClusterRoleTemplateBinding, and its project membership is never said to
// be complete; the caller's own id takes the caller's answer with no
// warning; a username, an id of another shape and a principal of another
// provider fail with Rancher's refusal and the remedy that names the
// cluster (the resolved id when the command was given one), and are never
// sent to a server as a user; local://<id> whose list of users fails with
// anything but a refusal fails with that error and asks nothing.
func TestEveryAsCommandContinuesWithAnUnreadUserID(t *testing.T) {
	var withAs []string
	for _, build := range accessCommands {
		d := build(nil, nil, nil).Describe()
		if slices.ContainsFunc(d.Flags, func(f runtime.ArgSpec) bool { return f.Name == flagAs }) {
			withAs = append(withAs, d.Name)
		}
	}
	slices.Sort(withAs)
	require.Equal(t, []string{"access can", "access clusters", "access explain", "access list", "access projects"}, withAs,
		"a command that takes --as gets a fixture in runUnread")

	continuing := []struct{ as, id string }{
		{unreadUserID, unreadUserID},
		{"local://" + unreadUserID, unreadUserID},
		{"local://u-wrljjwo3n7", "u-wrljjwo3n7"},
	}
	for _, name := range withAs {
		for _, path := range unreadPaths[name] {
			for _, c := range continuing {
				t.Run(name+"/"+string(path)+"/"+c.as, func(t *testing.T) {
					run := runUnreadWith(t, name, path, c.as, c.id, unreadOptions{cachedGroup: "okta_group://eng"})
					require.NoError(t, run.err)
					assert.Contains(t, run.res.Warnings, unreadUserWarning(rancherUser{Typed: c.as, ID: c.id}))
					sent := run.sentUsers()
					require.NotEmpty(t, sent, "the question was asked about the subject")
					for _, u := range sent {
						assert.Equal(t, c.id, u, "the typed user id is the subject, exactly")
					}
					assert.NotEmpty(t, run.users.log(), "the CLI read users before it went on")
					identity, note := run.identityAndNote(t, name)
					switch path {
					case pathSAR:
						assert.Equal(t, IdentitySAR, identity)
						assert.Equal(t, [][]string{{"okta_group://eng", authenticatedGroup, cattleAuthenticated}}, run.sentGroups(),
							"the groups Rancher gives every user, and the cached groups of the id")
					case pathNoAccess:
						assert.Equal(t, c.id+" has no access to cluster c-phmj7; Rancher refuses the user before the cluster's own RBAC is asked", note, "no binding clause without a read of the user")
					}
					if name == "access projects" {
						out := decodeProjects(t, run.res)
						require.NotNil(t, out.MemberOf)
						assert.False(t, out.MemberOf.Complete, "the principal ids of a user id used unread were never read")
					}
				})
			}
		}
		for _, as := range []string{unreadCallerID, "local://" + unreadCallerID} {
			t.Run(name+"/caller/"+as, func(t *testing.T) {
				run := runUnread(t, name, pathImpersonated, as, unreadCallerID)
				require.NoError(t, run.err)
				assert.Zero(t, countPrefix(run.res.Warnings, "cannot read user "), "the caller's own answer carries no unread warning")
				identity, _ := run.identityAndNote(t, name)
				assert.Equal(t, IdentityCaller, identity)
				assert.Empty(t, run.factory.Impersonated, "the caller is never impersonated")
			})
		}
		remedies := []struct{ label, cluster, remedy string }{{"", "", unreadRemedyCluster[name]}}
		if name == "access projects" {
			remedies = append(remedies, struct{ label, cluster, remedy string }{"cluster prod/", "prod", "--cluster 'c-1'"})
		}
		for _, r := range remedies {
			for _, as := range []string{"alice", "u-abc12", "u-wrljjwo3n7", "github_user://1"} {
				t.Run(name+"/"+r.label+as, func(t *testing.T) {
					run := runUnreadWith(t, name, pathImpersonated, as, unreadUserID, unreadOptions{cluster: r.cluster})
					require.Error(t, run.err)
					ce, ok := errors.AsType[*clierr.Error](run.err)
					require.True(t, ok)
					assert.Equal(t, clierr.CodeRBAC, ce.Code)
					require.ErrorContains(t, run.err, "is forbidden: User \""+unreadCallerID+"\" cannot")
					require.ErrorContains(t, run.err, fmt.Sprintf("the CLI could not read users to find %q; pass the user id as local://<id>", as))
					require.ErrorContains(t, run.err, "get clusterroletemplatebindings "+r.remedy)
					require.ErrorContains(t, run.err, "get projectroletemplatebindings --project <project> "+r.remedy)
					assert.Empty(t, run.sentUsers(), "no question is asked about a value the CLI could not resolve")
				})
			}
		}
		t.Run(name+"/listUnavailable/local://"+unreadUserID, func(t *testing.T) {
			run := runUnreadWith(t, name, pathImpersonated, "local://"+unreadUserID, unreadUserID, unreadOptions{listUnavailable: true})
			require.Error(t, run.err)
			assert.False(t, rbac.IsRefusedRead(run.err), "the 503 is not a refusal")
			require.NotContains(t, run.err.Error(), "pass the user id", "only a refusal carries the remedy")
			log := run.users.log()
			require.GreaterOrEqual(t, len(log), 2)
			assert.Equal(t, []string{"GET users/" + unreadUserID, "GET users"}, log[len(log)-2:], "the user is read by id, then listed")
			assert.Empty(t, run.sentUsers(), "no question is asked when the list of users failed")
		})
	}
}

// sentGroups is the groups of each SubjectAccessReview the run posted about
// a user.
func (r unreadRun) sentGroups() [][]string {
	var out [][]string
	clients := []*fakeClient{r.factory.caller}
	for _, c := range r.factory.impersonated {
		clients = append(clients, c)
	}
	for _, c := range r.factory.clusters {
		clients = append(clients, c)
	}
	for _, c := range clients {
		c.mu.Lock()
		for _, req := range c.Reviews {
			if req.Kind != engine.ReviewSubjectAccess {
				continue
			}
			if _, ok, _ := unstructured.NestedString(req.Object.Object, "spec", "user"); ok {
				groups, _, _ := unstructured.NestedStringSlice(req.Object.Object, "spec", "groups")
				out = append(out, groups)
			}
		}
		c.mu.Unlock()
	}
	return out
}

// TestWhoCanAsksAboutTheBindingNameWhenUsersAreRefused asserts who-can over
// a server that refuses every read of users: each binding user is asked
// about by its binding name with system:authenticated only, no row carries
// an issue, a denied answer is unknown with the note "groups unknown", the
// run warns once, and the exit stays 0.
func TestWhoCanAsksAboutTheBindingNameWhenUsersAreRefused(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(false, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(true, aliceReason), sarAnswer(false, ""))
	local, srv := refuseUsers(t, f.caller)
	in := canInput(map[string]string{"namespace": "team-a"}, "get", "pods")
	in.bools = map[string]bool{"show-denied": true}
	res, err := NewWhoCan(f, attrRootsFor(f.caller), local).(runtime.ReadCommand).Execute(t.Context(), in, nil)
	require.NoError(t, err)
	out := decodeSubjects(t, res)
	assert.Equal(t, []string{"user-vwq4j"}, out.GroupsUnknown)
	for _, r := range out.Subjects {
		assert.Nil(t, r.Issue, r.Name)
	}
	alice := rowByName(t, out, "u-abc12")
	assert.Equal(t, DecisionAllowed, alice.Decision, "an allowed answer stands")
	assert.Empty(t, alice.DisplayName)
	admin := rowByName(t, out, "user-vwq4j")
	assert.Equal(t, DecisionUnknown, admin.Decision)
	assert.Equal(t, groupsUnknownNote, admin.Note)
	assert.Equal(t, GroupsAuthenticatedOnly, admin.GroupsFrom)
	assert.Equal(t, 1, countPrefix(res.Warnings, "cannot read Rancher users"), "one warning for the run")
	assert.Contains(t, res.Warnings, unreadUsersWarning(2))
	assert.Zero(t, out.Rollup.Issues)
	assert.Equal(t, 0, res.ExitStatus)
	assert.Equal(t, []string{"GET users/u-abc12", "GET users/user-vwq4j"}, srv.log(), "one read of each binding user, by its name, never a list")
	var users []string
	for _, req := range f.caller.Reviews {
		if req.Kind != engine.ReviewSubjectAccess {
			continue
		}
		if user, ok, _ := unstructured.NestedString(req.Object.Object, "spec", "user"); ok && !strings.HasPrefix(user, serviceAccountPrefix) {
			users = append(users, user)
			groups, _, _ := unstructured.NestedStringSlice(req.Object.Object, "spec", "groups")
			assert.Equal(t, []string{authenticatedGroup}, groups, user)
		}
	}
	assert.Equal(t, []string{"u-abc12", "user-vwq4j"}, users, "the names the bindings give, byte for byte")
}

func countPrefix(lines []string, prefix string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// TestAccessCommandsAreAllListed asserts accessCommands holds every
// constructor of an access command in the package (an exported function
// whose one result is a command type of the runtime package: Command,
// ReadCommand or any other): the tables over it then cover a new command.
func TestAccessCommandsAreAllListed(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	fset := token.NewFileSet()
	var found []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, e.Name(), nil, 0)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() || fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
				continue
			}
			sel, ok := fn.Type.Results.List[0].Type.(*ast.SelectorExpr)
			if !ok || !strings.HasSuffix(sel.Sel.Name, "Command") {
				continue
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "runtime" {
				found = append(found, fn.Name.Name)
			}
		}
	}
	slices.Sort(found)
	listed := make([]string, 0, len(accessCommands))
	for name := range accessCommands {
		listed = append(listed, name)
	}
	slices.Sort(listed)
	assert.Equal(t, listed, found, "every constructor of an access command is in accessCommands")
}
