package complete

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/completion/completiontest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const kubernetesCredsPath = "/k8s/clusters/local/api/v1/namespaces/cattle-global-data/secrets"

// steveAdministratorBody lists four credentials as Steve lists them with
// excludeValues=data: an amazonec2 credential, an s3 credential, an alibaba
// credential, and one whose display name is the id of the first.
const steveAdministratorBody = `{"data":[
	{"metadata":{"name":"cc-aws1","annotations":{"field.cattle.io/name":"aws-prod"}},"data":{"amazonec2credentialConfig-accessKey":"","amazonec2credentialConfig-secretKey":""}},
	{"metadata":{"name":"cc-s3","annotations":{"field.cattle.io/name":"backup"}},"data":{"s3credentialConfig-secretKey":""}},
	{"metadata":{"name":"cc-ali","annotations":{"field.cattle.io/name":"ali"}},"data":{"alibabacredentialConfig-accessKeySecret":""}},
	{"metadata":{"name":"cc-shadow","annotations":{"field.cattle.io/name":"cc-aws1"}}}
]}`

// steveUserBody lists the one credential of the caller with the User global
// role.
const steveUserBody = `{"data":[
	{"metadata":{"name":"cc-aws1","annotations":{"field.cattle.io/name":"aws-prod"}},"data":{"amazonec2credentialConfig-accessKey":"","amazonec2credentialConfig-secretKey":""}}
]}`

// steveUserPagedBody is steveUserBody with a continue token.
const steveUserPagedBody = `{"continue":"next","data":[
	{"metadata":{"name":"cc-aws1","annotations":{"field.cattle.io/name":"aws-prod"}},"data":{"amazonec2credentialConfig-accessKey":"","amazonec2credentialConfig-secretKey":""}}
]}`

// kubernetesCredsBody is the Kubernetes list of the same Secrets, with values,
// that a completion that reads it would offer.
const kubernetesCredsBody = `{"items":[
	{"metadata":{"name":"cc-kube","annotations":{"field.cattle.io/name":"kube-only"}},"data":{"amazonec2credentialConfig-accessKey":"eA=="}}
]}`

// credentialSiteNames are the six sites that list the credentials.
var credentialSiteNames = []string{"get", "patch", "delete", "create cluster", "patch --set", "patch --from-file"}

// credentialListCallers maps each function of the package that uses
// steveCredentials to the sites that run it.
var credentialListCallers = map[string][]string{
	"completeCloudCredentials": {"get"},
	"completeCredentialIDs":    {"patch", "delete", "create cluster"},
	"storedDriverPrefix":       {"patch --set", "patch --from-file"},
}

// steveCredentialRow is one site of a credential completion and what it offers
// and requests for each caller that the row names.
type steveCredentialRow struct {
	site   string
	name   string
	source completion.Source
	req    completion.Request
	want   map[string]steveWant
}

// steveWant is the candidates and the requests of one caller.
type steveWant struct {
	names    []string
	requests []string
}

const (
	callerAdministrator = "administrator"
	callerUser          = "User global role"
	callerPaged         = "User global role, a page with a continue token"
)

func steveCredentialRows() []steveCredentialRow {
	user := func(names []string, more ...string) map[string]steveWant {
		w := steveWant{names: names, requests: append([]string{cloudCredsRequest}, more...)}
		return map[string]steveWant{callerUser: w, callerPaged: w}
	}
	with := func(m map[string]steveWant, caller string, w steveWant) map[string]steveWant {
		m[caller] = w
		return m
	}
	list := []string{cloudCredsRequest}
	listAndDrivers := []string{cloudCredsRequest, nodeDriversPath}
	return []steveCredentialRow{
		{site: "get", name: "get", source: GetCloudCredentialSource(), req: completion.Request{Index: 0},
			want: with(user([]string{"cc-aws1", "aws-prod"}), callerAdministrator,
				steveWant{names: []string{"cc-aws1", "aws-prod", "cc-s3", "backup", "cc-ali", "ali", "cc-shadow"}, requests: list})},
		{site: "patch", name: "patch", source: PatchCloudCredentialSource(), req: completion.Request{Index: 0},
			want: with(user([]string{"cc-aws1"}), callerAdministrator,
				steveWant{names: []string{"cc-s3", "cc-ali", "cc-shadow"}, requests: list})},
		{site: "delete", name: "delete", source: DeleteCloudCredentialSource(), req: completion.Request{Index: 0},
			want: with(user([]string{"cc-aws1"}), callerAdministrator,
				steveWant{names: []string{"cc-s3", "cc-ali", "cc-shadow"}, requests: list})},
		{site: "create cluster", name: "create cluster", source: CreateClusterSource(), req: completion.Request{Flag: "cloud-credential"},
			want: with(user([]string{"cc-aws1"}), callerAdministrator,
				steveWant{names: []string{"cc-s3", "cc-ali", "cc-shadow"}, requests: list})},
		{site: "patch --set", name: "patch --set", source: PatchCloudCredentialSource(),
			req:  completion.Request{Flag: "set", Positionals: []string{"cc-aws1"}},
			want: user([]string{"accessKey", "defaultRegion"}, nodeDriversPath)},
		{site: "patch --set", name: "patch --set of the id that has a prefix", source: PatchCloudCredentialSource(),
			req:  completion.Request{Flag: "set", Positionals: []string{"cattle-global-data:cc-aws1"}},
			want: map[string]steveWant{callerAdministrator: {names: []string{"accessKey", "defaultRegion"}, requests: listAndDrivers}}},
		{site: "patch --set", name: "patch --set of an s3 credential", source: PatchCloudCredentialSource(),
			req: completion.Request{Flag: "set", Positionals: []string{"cc-s3"}},
			want: map[string]steveWant{callerAdministrator: {
				names:    []string{"accessKey", "defaultBucket", "defaultEndpoint", "defaultEndpointCA", "defaultFolder", "defaultRegion", "defaultSkipSSLVerify"},
				requests: list}}},
		{site: "patch --from-file", name: "patch --from-file", source: PatchCloudCredentialSource(),
			req:  completion.Request{Flag: "from-file", Positionals: []string{"cc-aws1"}},
			want: user([]string{"secretKey"}, nodeDriversPath)},
		{site: "patch --from-file", name: "patch --from-file of an alibaba credential", source: PatchCloudCredentialSource(),
			req:  completion.Request{Flag: "from-file", Positionals: []string{"cc-ali"}},
			want: map[string]steveWant{callerAdministrator: {names: []string{"accessKeySecret"}, requests: []string{cloudCredsRequest, operatorsPath}}}},
	}
}

// steveCredentialServer serves a Steve list of the credentials, the node
// drivers, the kev2-operators setting with alibaba active, and the Kubernetes
// list that a regression would read.
func steveCredentialServer(t *testing.T, body string) *completiontest.Server {
	t.Helper()
	return completiontest.New(t, map[string]string{
		cloudCredsPath:      body,
		nodeDriversPath:     driversBody,
		operatorsPath:       `{"value":"[{\"name\":\"alibaba\",\"active\":true}]"}`,
		kubernetesCredsPath: kubernetesCredsBody,
	})
}

// connFor returns a connection with the allowance the source claims for req.
func connFor(t *testing.T, s *completiontest.Server, src completion.Source, req completion.Request) *completion.Connection {
	t.Helper()
	reqs, ok := src.Claim(req)
	require.True(t, ok)
	limit := 1
	if reqs.Allowance == completion.AllowanceTwo {
		limit = 2
	}
	return s.Conn(limit)
}

// TestCloudCredentialCompletionSendsOneSteveRequest asserts these facts for the
// six sites that list the credentials, for an administrator and for a caller
// with the User global role. The list is one Steve request with
// excludeValues=data and the Accept header application/json. The only other
// requests are the node drivers or the kev2-operators setting. The Kubernetes
// list is never requested, and the allowance is kept. The candidates are exact.
// A page with a continue token offers its first page only. A second subtest
// asserts that each function of the package that uses steveCredentials has rows
// here.
func TestCloudCredentialCompletionSendsOneSteveRequest(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{callerAdministrator: steveAdministratorBody, callerUser: steveUserBody, callerPaged: steveUserPagedBody}
	for _, row := range steveCredentialRows() {
		for caller, want := range row.want {
			t.Run(row.name+"/"+caller, func(t *testing.T) {
				t.Parallel()
				s := steveCredentialServer(t, bodies[caller])
				conn := connFor(t, s, row.source, row.req)
				got := row.source.Complete(t.Context(), conn, row.req)
				assert.Equal(t, want.names, got.Names)
				assert.Equal(t, want.requests, s.Requested())
				for _, accept := range s.Accepts() {
					assert.Equal(t, "application/json", accept)
				}
				assert.False(t, conn.Exceeded())
				assert.NotContains(t, s.Requested(), kubernetesCredsPath)
			})
		}
	}

	t.Run("every caller of steveCredentials has a site row", func(t *testing.T) {
		t.Parallel()
		entries, err := os.ReadDir(".")
		require.NoError(t, err)
		found := map[string]bool{}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			for _, function := range callersOf(t, name, nil, "steveCredentials") {
				found[function] = true
			}
		}
		for function := range found {
			assert.Contains(t, credentialListCallers, function, "%s uses steveCredentials and has no row in credentialListCallers", function)
		}
		for function, sites := range credentialListCallers {
			assert.True(t, found[function], "%s has rows and does not use steveCredentials", function)
			for _, site := range sites {
				assert.Contains(t, credentialSiteNames, site, "%s names %q, which is not a site", function, site)
			}
		}
	})

	t.Run("the scan finds the callers of a function", func(t *testing.T) {
		t.Parallel()
		src := "package p\n\nfunc a() { _, _ = steveCredentials(ctx, conn) }\n\nfunc b() { c() }\n\nvar v = func() { steveCredentials(ctx, conn) }\n\nfunc d() { list := steveCredentials; _, _ = list(ctx, conn) }\n\nfunc steveCredentials() { steveCredentials() }\n"
		assert.Equal(t, []string{"a", "", "d"}, callersOf(t, "p.go", src, "steveCredentials"))
	})
}

// callersOf returns the name of each declaration of the Go source of path (read
// from the file when src is nil) that uses the identifier name, once for each
// use, a call or a value; a use outside a function has the name "". The
// declaration of a function called name is not a use.
func callersOf(t *testing.T, path string, src any, name string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	require.NoError(t, err)
	var callers []string
	for _, decl := range file.Decls {
		function := ""
		if fd, ok := decl.(*ast.FuncDecl); ok {
			if fd.Name.Name == name {
				continue
			}
			function = fd.Name.Name
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == name {
				callers = append(callers, function)
			}
			return true
		})
	}
	return callers
}

// refusalServer serves the Steve list body, or an empty response with status
// when status is not 0, and is closed before the call when closed is true.
func refusalServer(t *testing.T, body string, status int, closed bool) *completiontest.Server {
	t.Helper()
	if status != 0 {
		return completiontest.NewStatus(t, status)
	}
	s := steveCredentialServer(t, body)
	if closed {
		s.HTTP.Close()
	}
	return s
}

// TestCloudCredentialCompletionRefusesAValue asserts that each of the six sites
// offers nothing and sends no second request in these cases:
//   - the Steve list has a value of data that is not "" (a string, null, a
//     number or an object, in the first item)
//   - the Steve API responds with 403, 404 or 500
//   - the body does not decode, a field of a wrong type in an item included
//   - the Steve API cannot be reached
//   - the list is empty
//
// No form of a value is in the result.
func TestCloudCredentialCompletionRefusesAValue(t *testing.T) {
	t.Parallel()
	sites := []struct {
		name   string
		source completion.Source
		req    completion.Request
	}{
		{"get", GetCloudCredentialSource(), completion.Request{Index: 0}},
		{"patch", PatchCloudCredentialSource(), completion.Request{Index: 0}},
		{"delete", DeleteCloudCredentialSource(), completion.Request{Index: 0}},
		{"create cluster", CreateClusterSource(), completion.Request{Flag: "cloud-credential"}},
		{"patch --set", PatchCloudCredentialSource(), completion.Request{Flag: "set", Positionals: []string{"cc-a"}}},
		{"patch --from-file", PatchCloudCredentialSource(), completion.Request{Flag: "from-file", Positionals: []string{"cc-a"}}},
	}
	withValue := func(value string) string {
		return `{"data":[{"metadata":{"name":"cc-a"},"data":{"amazonec2credentialConfig-accessKey":` + value + `}},
			{"metadata":{"name":"cc-b"},"data":{"amazonec2credentialConfig-accessKey":""}}]}`
	}
	cases := []struct {
		name   string
		body   string
		status int
		closed bool
		value  bool
	}{
		{name: "a string value", body: withValue(`"eA=="`), value: true},
		{name: "a null value", body: withValue("null"), value: true},
		{name: "a number value", body: withValue("5"), value: true},
		{name: "an object value", body: withValue("{}"), value: true},
		{name: "a 403", status: 403},
		{name: "a 404", status: 404},
		{name: "a 500", status: 500},
		{name: "a body that is not JSON", body: "not json"},
		{name: "a data field that is not a list", body: `{"data":{}}`},
		{name: "a name that is not a string", body: `{"data":[{"metadata":{"name":5}}]}`},
		{name: "a data field that is not an object", body: `{"data":[{"metadata":{"name":"cc-a"},"data":[]}]}`},
		{name: "a display name that is not a string", body: `{"data":[{"metadata":{"name":"cc-a","annotations":{"field.cattle.io/name":5}}}]}`},
		{name: "an empty list", body: `{"data":[]}`},
		{name: "a server that is closed", body: steveUserBody, closed: true},
	}
	for _, site := range sites {
		for _, tc := range cases {
			t.Run(site.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				s := refusalServer(t, tc.body, tc.status, tc.closed)
				conn := connFor(t, s, site.source, site.req)
				got := site.source.Complete(t.Context(), conn, site.req)
				assert.Empty(t, got.Names)
				assert.Empty(t, got.Descriptions)
				assert.Empty(t, got.Spellings)
				assert.Empty(t, got.Prefix)
				assert.Equal(t, 1, conn.Used(), "one request, and no second path")
				assert.False(t, conn.Exceeded())
				if !tc.closed {
					assert.Equal(t, []string{cloudCredsRequest}, s.Requested())
				} else {
					assert.Empty(t, s.Requested())
				}
				if tc.value {
					for _, form := range []string{"eA==", "x"} {
						assert.NotContains(t, fmt.Sprint(got.Names, got.Descriptions, got.Spellings, got.Prefix), form)
					}
				}
			})
		}
	}
}
