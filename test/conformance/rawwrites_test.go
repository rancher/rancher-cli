package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawRequestBuilder is a function that builds an HTTP request from a method
// argument: net/http's two constructors, and the functions of this module
// that take the method from their caller and pass it to one of them. The scan
// reads a call of a builder with the method its caller gives. It does not
// read the call inside a builder that passes on the builder's own method
// parameter.
type rawRequestBuilder struct {
	// dir is the package directory of a builder of this module, "" for
	// net/http.
	dir string
	// importPath is the path other packages import the builder from, "" for
	// a builder they cannot call (an unexported function or a method).
	importPath string
	// name is the function's name as a call writes it: X.name or name.
	name string
	// decl is the name of the builder's declaration in dir, as funcDeclName
	// gives it; "" for net/http.
	decl string
	// method is the index of the method argument.
	method int
	// ctx is the index of the context argument, -1 for a builder that
	// takes none.
	ctx int
}

// rawRequestBuilders lists every function that builds a raw write request, one
// the CLI sends through net/http and not through client-go.
// The field-manager scans refuse every other way to build one: a request
// literal with a Method key, a write to its Method field, http.Client's Post
// and PostForm, and a call of a net/http constructor outside the functions
// they list.
var rawRequestBuilders = []rawRequestBuilder{
	{importPath: "net/http", name: "NewRequest", method: 0, ctx: -1},
	{importPath: "net/http", name: "NewRequestWithContext", method: 1, ctx: 0},
	{dir: "internal/client/kube", importPath: "github.com/rancher/rancher-cli/internal/client/kube", name: "NewWriteRequest", decl: "NewWriteRequest", method: 1, ctx: 0},
	{dir: "internal/cli", name: "newNodeActionRequest", decl: "nodeActionClient.newNodeActionRequest", method: 1, ctx: 0},
	{dir: "internal/cli", name: "newCloudCredentialRequest", decl: "newCloudCredentialRequest", method: 1, ctx: 0},
	{dir: "cmd/rancher-credential-vault", name: "do", decl: "vaultHandler.do", method: 0, ctx: -1},
}

// rawWriteExceptions are the functions that build a write request and do not
// record whether it was sent, each with the reason it needs no unknown result:
// what it sends and from which commands, and why a lost response to it leaves
// nothing the user must check before running the command again. A new write
// belongs on this list only when the same kind of reason holds for it.
var rawWriteExceptions = []struct {
	file, function, reason string
}{
	{"internal/client/provider/review.go", "dynamicClient.PostReview", "posts a SubjectAccessReview, SelfSubjectAccessReview or SelfSubjectRulesReview for the access and inspect commands, the plans of app install, upgrade and uninstall, node drain and node stop-drain through Rancher's node action, delete project and create cloud-credential: the server stores no object for a review, and a lost response changed nothing"},
	{"internal/token/directwait.go", "probeDirect", "posts a SelfSubjectReview for auth get-token while it waits for a new token to work on the cluster: the server stores no object for it, and a lost response changed nothing"},
	{"internal/token/owner.go", "requestOwner", "posts a SelfSubjectReview for auth get-token to read whose token a new sign-in made: the server stores no object for it, and a lost response changed nothing"},
	{"internal/token/token.go", "basicAuth", "posts the sign-in to Rancher's /v1-public/login for auth login and for the sign-in of auth get-token: a lost response leaves at most a session token whose value the CLI never received, running the command again signs in again and creates another, and no object the user named changes"},
	{"internal/token/oauth.go", "rancherLogin", "posts the sign-in with an identity provider token to Rancher's /v1-public/login for auth login and for the sign-in of auth get-token: a lost response leaves at most a session token whose value the CLI never received, running the command again signs in again and creates another, and no object the user named changes"},
	{"internal/token/token.go", "samlAuth", "deletes the auth token a SAML sign-in of auth login or auth get-token polls on Rancher's /v1-public/authtokens, after the CLI read it: a failed or lost delete is a notice, the sign-in goes on, and the auth token is never read again"},
	{"internal/token/token.go", "CreateDerivedToken", "creates the derived token of auth login, of the sign-in of auth get-token and of the cluster token of auth get-token: a lost response leaves at most a token whose value the CLI never received, running the command again creates another, and no object the user named changes"},
	{"internal/token/clustertoken.go", "createV3ClusterToken", "creates the cluster token of auth get-token on Rancher's /v3/tokens: a lost response leaves at most a token whose value the CLI never received, the next auth get-token creates another, and no object the user named changes"},
	{"internal/token/revoke.go", "revokeToken", "sends the DELETE of a token the CLI created for its own use, through Rancher's proxy to the local cluster, for auth logout, auth delete-profile, the clean-up and retirement of auth login and the clean-up of auth get-token: a lost response is a failed revoke in the command's report, and when running the command again sends the DELETE of a token already deleted, the 404 response to it is reported as already gone"},
	{"internal/token/revoke.go", "postLogout", "posts Rancher's /v1/logout of the CLI's own session token for revokeToken: after a lost response revokeToken sends the delete of the same token, whose response decides the outcome"},
	{"internal/telemetrysend/request.go", "newRequest", "posts stored telemetry events to the telemetry endpoint, not to Rancher or Kubernetes, for telemetry upload and the upload after a command: a request with no response keeps its events to send again, and no Rancher or Kubernetes object changes"},
	{"cmd/rancher-credential-vault/vault.go", "vaultHandler.Store", "stores a credential in HashiCorp Vault for the Vault credential helper, a separate program run by the credential store: a store sent again writes the same value, and the helper's protocol reports only success or failure"},
	{"cmd/rancher-credential-vault/vault.go", "vaultHandler.Erase", "deletes a credential from HashiCorp Vault for the Vault credential helper, a separate program run by the credential store: an erase sent again deletes nothing more, and the helper's protocol reports only success or failure"},
}

// rawWriteHit is one place a write request is built: a call of a builder
// whose method is a write or is not a constant, or a reference to a builder
// that is not a call. traced is true when the place records the write: the
// context argument of its builder is a context that httpx.TraceWrite returned
// in the same declaration, and that declaration calls the function TraceWrite
// returned.
type rawWriteHit struct {
	function, what, at string
	traced             bool
}

// rawReadMethods are the methods whose request changes nothing.
var rawReadMethods = []string{"GET", "HEAD", "OPTIONS"}

// rawMethod is the method argument as written: the text of a string literal
// or of a net/http Method constant (bare under a dot import), "" for anything
// else.
func rawMethod(e ast.Expr, httpName string) string {
	switch x := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		if s, err := strconv.Unquote(x.Value); err == nil {
			return strings.ToUpper(s)
		}
	case *ast.Ident:
		if m, ok := strings.CutPrefix(x.Name, "Method"); ok && httpName == "." {
			return strings.ToUpper(m)
		}
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && id.Name == httpName {
			if m, ok := strings.CutPrefix(x.Sel.Name, "Method"); ok {
				return strings.ToUpper(m)
			}
		}
	}
	return ""
}

// builderAt returns the builder e names in a file of dir, which imports the
// packages of the builders as importNames gives them: "." for a dot import,
// whose builders a bare name calls.
func builderAt(e ast.Expr, dir string, importNames map[string]string) (rawRequestBuilder, bool) {
	for _, b := range rawRequestBuilders {
		switch x := e.(type) {
		case *ast.SelectorExpr:
			if x.Sel.Name != b.name {
				continue
			}
			if id, ok := x.X.(*ast.Ident); ok && b.importPath != "" && importNames[b.importPath] != "" && id.Name == importNames[b.importPath] && dir != b.dir {
				return b, true
			}
			if b.dir == dir && b.importPath == "" {
				// A method or a function of the same package called through a
				// receiver.
				return b, true
			}
		case *ast.Ident:
			if x.Name != b.name {
				continue
			}
			if b.dir != "" && b.dir == dir {
				return b, true
			}
			if b.importPath != "" && importNames[b.importPath] == "." && dir != b.dir {
				return b, true
			}
		}
	}
	return rawRequestBuilder{}, false
}

// methodParam is the name of the parameter at index i of fd, "" when there is
// none.
func methodParam(fd *ast.FuncDecl, i int) string {
	n := 0
	for _, field := range fd.Type.Params.List {
		for _, name := range field.Names {
			if n == i {
				return name.Name
			}
			n++
		}
		if len(field.Names) == 0 {
			n++
		}
	}
	return ""
}

// findRawWrites parses the Go source of path (read from the file when src is
// nil), a file of package directory dir, and returns each place a write
// request is built: a call of a builder whose method is a write or is not a
// constant, except the call of a builder's own declaration that passes its
// method parameter on, and each reference to a builder that is not a call.
// traced is whether the builder's context argument is a name a TraceWrite
// call of the declaration assigned its first result to, and the declaration
// calls the name it assigned the second result to; a reference that is not a
// call is never traced. A closure belongs to the declaration it is written
// in.
func findRawWrites(path string, src any, dir string) ([]rawWriteHit, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	importNames := map[string]string{}
	for _, b := range rawRequestBuilders {
		if b.importPath != "" {
			importNames[b.importPath] = importName(file, b.importPath)
		}
	}
	httpName := importNames["net/http"]
	httpxName := importName(file, httpxPath)
	var hits []rawWriteHit
	for _, decl := range file.Decls {
		function, own := "", ""
		var fd *ast.FuncDecl
		if d, ok := decl.(*ast.FuncDecl); ok {
			fd, function = d, funcDeclName(d)
		}
		for _, b := range rawRequestBuilders {
			if fd != nil && b.dir == dir && b.decl == function {
				own = methodParam(fd, b.method)
			}
		}
		tracedContexts, reportCalled := traceWriteUses(decl, dir, httpxName)
		called := map[ast.Expr]bool{}
		var found []rawWriteHit
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fun := ast.Unparen(call.Fun)
			called[fun] = true
			if f, isSel := fun.(*ast.SelectorExpr); isSel {
				called[f.Sel] = true
			}
			b, ok := builderAt(fun, dir, importNames)
			if !ok || len(call.Args) <= b.method {
				return true
			}
			arg := call.Args[b.method]
			method := rawMethod(arg, httpName)
			if slices.Contains(rawReadMethods, method) {
				return true
			}
			if id, isIdent := ast.Unparen(arg).(*ast.Ident); isIdent && own != "" && id.Name == own {
				return true
			}
			what := method
			if what == "" {
				what = "a method that is not a constant"
			}
			traced := false
			if b.ctx >= 0 && len(call.Args) > b.ctx {
				if id, isIdent := ast.Unparen(call.Args[b.ctx]).(*ast.Ident); isIdent {
					traced = tracedContexts[id.Name] && reportCalled
				}
			}
			found = append(found, rawWriteHit{function: function, what: what + " through " + b.name, at: fset.Position(call.Pos()).String(), traced: traced})
			return true
		})
		ast.Inspect(decl, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok || called[e] {
				return true
			}
			if sel, isSel := e.(*ast.SelectorExpr); isSel {
				called[sel.Sel] = true
			}
			switch e.(type) {
			case *ast.SelectorExpr, *ast.Ident:
			default:
				return true
			}
			if b, ok := builderAt(e, dir, importNames); ok {
				if id, isIdent := e.(*ast.Ident); isIdent && fd != nil && id == fd.Name {
					return true
				}
				found = append(found, rawWriteHit{function: function, what: "a reference to " + b.name, at: fset.Position(e.Pos()).String()})
			}
			return true
		})
		hits = append(hits, found...)
	}
	return hits, nil
}

// isTraceWrite reports whether e is a call of httpx.TraceWrite in a file of
// dir that imports httpx as httpxName: a selector on that name, or a bare
// TraceWrite under a dot import or inside internal/client/httpx. A function
// of the same name in another package, which may record nothing, does not
// count.
func isTraceWrite(e ast.Expr, dir, httpxName string) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		id, isIdent := f.X.(*ast.Ident)
		return isIdent && httpxName != "" && httpxName != "." && id.Name == httpxName && f.Sel.Name == "TraceWrite"
	case *ast.Ident:
		return f.Name == "TraceWrite" && (httpxName == "." || dir == "internal/client/httpx")
	}
	return false
}

// traceWriteUses reads decl, a declaration of a file of dir that imports
// httpx as httpxName. It returns the names that decl assigns the first result
// of an httpx.TraceWrite call to (the traced contexts), and whether decl calls
// a name it assigns the second result to (the function that reports the
// write). A result assigned to the blank identifier, or kept in anything but
// a name, is not counted.
func traceWriteUses(decl ast.Decl, dir, httpxName string) (map[string]bool, bool) {
	contexts := map[string]bool{}
	reports := map[string]bool{}
	note := func(lhs []ast.Expr) {
		if len(lhs) != 2 {
			return
		}
		if id, ok := lhs[0].(*ast.Ident); ok && id.Name != "_" {
			contexts[id.Name] = true
		}
		if id, ok := lhs[1].(*ast.Ident); ok && id.Name != "_" {
			reports[id.Name] = true
		}
	}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Rhs) == 1 && isTraceWrite(x.Rhs[0], dir, httpxName) {
				note(x.Lhs)
			}
		case *ast.ValueSpec:
			if len(x.Values) == 1 && isTraceWrite(x.Values[0], dir, httpxName) {
				lhs := make([]ast.Expr, len(x.Names))
				for i, name := range x.Names {
					lhs[i] = name
				}
				note(lhs)
			}
		}
		return true
	})
	called := false
	ast.Inspect(decl, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, isIdent := ast.Unparen(call.Fun).(*ast.Ident); isIdent && reports[id.Name] {
				called = true
			}
		}
		return true
	})
	return contexts, called
}

// TestEveryRawHTTPWriteRecordsWhetherItWasSent asserts that every write
// request the CLI builds by hand, in a non-test Go file outside
// internal/testrancher and testdata, is built with the context that
// httpx.TraceWrite returned, in a function that calls the function TraceWrite
// returned. A response lost after such a request was sent then gives an
// unknown result, not a failure. A function listed in rawWriteExceptions with
// its reason is the only other case, and every listed function still builds
// such a request. Every builder this module adds is listed in
// rawRequestBuilders and still passes its method parameter to a builder; the
// scan reads its callers with the method they give.
//
// Limits: the scan matches names, not objects, and reads only the builder
// call. It does not catch a TraceWrite call inside an inner block whose ctx
// shadows the one the builder gets, or a request built with the traced context
// but sent as Do(req.WithContext(ctx)) with another context. It does not
// follow a traced context copied into another name, and it does not check what
// the function TraceWrite returned is called with. A request built through a
// function value that is not in the list is found where the builder is passed,
// not where it is called.
func TestEveryRawHTTPWriteRecordsWhetherItWasSent(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	var offenders []string
	seen := map[string]bool{}
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || inTestdata(path) || strings.HasPrefix(path, "internal/testrancher/") {
			continue
		}
		hits, perr := findRawWrites(path, nil, filepath.ToSlash(filepath.Dir(path)))
		require.NoError(t, perr, path)
		for _, hit := range hits {
			key := path + " " + hit.function
			seen[key] = true
			listed := slices.ContainsFunc(rawWriteExceptions, func(l struct{ file, function, reason string }) bool {
				return l.file+" "+l.function == key
			})
			if !listed && !hit.traced {
				offenders = append(offenders, fmt.Sprintf("%s: %s in %q (recorded by TraceWrite %t)", hit.at, hit.what, hit.function, hit.traced))
			}
		}
	}
	assert.Empty(t, offenders, "a write request built by hand is built with the context httpx.TraceWrite returned, its function calls the function TraceWrite returned, or its function is listed with its reason")
	for _, l := range rawWriteExceptions {
		assert.True(t, seen[l.file+" "+l.function], "%s %s is listed and no longer builds a write request; remove the entry", l.file, l.function)
	}
	for _, b := range rawRequestBuilders {
		if b.dir == "" {
			continue
		}
		assert.True(t, builderPassesItsMethod(t, files, b), "%s %s is listed as a request builder and no longer passes its method parameter to a builder; remove the entry", b.dir, b.decl)
	}
}

// builderPassesItsMethod reports whether the declaration of b in its package
// calls a builder with b's method parameter as the method.
func builderPassesItsMethod(t *testing.T, files []string, b rawRequestBuilder) bool {
	t.Helper()
	for _, path := range files {
		if filepath.ToSlash(filepath.Dir(path)) != b.dir || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		require.NoError(t, err, path)
		importNames := map[string]string{}
		for _, other := range rawRequestBuilders {
			if other.importPath != "" {
				importNames[other.importPath] = importName(file, other.importPath)
			}
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || funcDeclName(fd) != b.decl {
				continue
			}
			own := methodParam(fd, b.method)
			passes := false
			ast.Inspect(fd, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				inner, ok := builderAt(ast.Unparen(call.Fun), b.dir, importNames)
				if ok && len(call.Args) > inner.method {
					if id, isIdent := ast.Unparen(call.Args[inner.method]).(*ast.Ident); isIdent && id.Name == own {
						passes = true
					}
				}
				return true
			})
			return passes
		}
	}
	return false
}

// TestTheRawHTTPWriteScanFindsEveryCall asserts the rule of findRawWrites on
// small sources. It finds a write method called through a constructor of
// net/http, through kube.NewWriteRequest or through a builder of the package
// (a dot import too), a method that is not a constant, and a reference that is
// not a call, and reports for each whether it is recorded. A place is traced
// only when its builder gets the context TraceWrite returned and the
// declaration calls the function TraceWrite returned; it is not traced for a
// result thrown away, a report that is never called, a context that does not
// reach the builder, or a TraceWrite that is not the one of httpx. A read
// method, and a builder that passes its own method parameter on, are not
// found. A closure counts for the declaration it is written in.
func TestTheRawHTTPWriteScanFindsEveryCall(t *testing.T) {
	t.Parallel()
	const imp = "package p\n\nimport (\n\t\"net/http\"\n\n\t\"github.com/rancher/rancher-cli/internal/client/httpx\"\n\t\"github.com/rancher/rancher-cli/internal/client/kube\"\n)\n\n"
	for _, tc := range []struct {
		name, dir, src string
		want           []string
	}{
		{"a traced POST", "internal/p", imp + "func send(ctx C) { ctx, w := httpx.TraceWrite(ctx); _, err := http.NewRequestWithContext(ctx, http.MethodPost, \"u\", nil); w(err) }\n",
			[]string{"send POST through NewRequestWithContext true"}},
		{"a trace thrown away", "internal/p", imp + "func send(ctx C) { _, _ = httpx.TraceWrite(ctx); http.NewRequestWithContext(ctx, http.MethodPost, \"u\", nil) }\n",
			[]string{"send POST through NewRequestWithContext false"}},
		{"a report never called", "internal/p", imp + "func send(ctx C) { ctx, w := httpx.TraceWrite(ctx); http.NewRequestWithContext(ctx, http.MethodPost, \"u\", nil); _ = w }\n",
			[]string{"send POST through NewRequestWithContext false"}},
		{"a traced context that does not reach the builder", "internal/p", imp + "func send(ctx C) { tctx, w := httpx.TraceWrite(ctx); _ = tctx; _, err := http.NewRequestWithContext(ctx, http.MethodPost, \"u\", nil); w(err) }\n",
			[]string{"send POST through NewRequestWithContext false"}},
		{"a trace declared with var", "internal/p", imp + "func send(ctx C) { var tctx, w = httpx.TraceWrite(ctx); _, err := kube.NewWriteRequest(tctx, http.MethodPut, \"u\", nil); w(err) }\n",
			[]string{"send PUT through NewWriteRequest true"}},
		{"a builder of net/http under a dot import", "internal/p", "package p\n\nimport . \"net/http\"\n\nfunc send(ctx C) { NewRequestWithContext(ctx, MethodPost, \"u\", nil) }\n",
			[]string{"send POST through NewRequestWithContext false"}},
		{"a builder of kube under a dot import", "internal/p", "package p\n\nimport (\n\t\"net/http\"\n\n\t. \"github.com/rancher/rancher-cli/internal/client/kube\"\n)\n\nfunc send(ctx C) { NewWriteRequest(ctx, http.MethodPost, \"u\", nil) }\n",
			[]string{"send POST through NewWriteRequest false"}},
		{"a PUT with no trace", "internal/p", imp + "func send() { http.NewRequest(\"PUT\", \"u\", nil) }\n", []string{"send PUT through NewRequest false"}},
		{"a DELETE through kube", "internal/p", imp + "func (c *T) remove(ctx C) { kube.NewWriteRequest(ctx, http.MethodDelete, \"u\", nil) }\n", []string{"T.remove DELETE through NewWriteRequest false"}},
		{"a GET", "internal/p", imp + "func read(ctx C) { http.NewRequestWithContext(ctx, http.MethodGet, \"u\", nil) }\n", nil},
		{"a method that is not a constant", "internal/p", imp + "func send(ctx C, m string) { http.NewRequestWithContext(ctx, m, \"u\", nil) }\n",
			[]string{"send a method that is not a constant through NewRequestWithContext false"}},
		{"a builder of the package", "internal/cli", imp + "func (n *nodeActionClient) newNodeActionRequest(ctx C, method, path string, body B) { http.NewRequestWithContext(ctx, method, path, body) }\n" +
			"func (n *nodeActionClient) post(ctx C) { n.newNodeActionRequest(ctx, http.MethodPost, \"p\", nil) }\n" +
			"func (n *nodeActionClient) get(ctx C) { n.newNodeActionRequest(ctx, http.MethodGet, \"p\", nil) }\n",
			[]string{"nodeActionClient.post POST through newNodeActionRequest false"}},
		{"the same name in another package", "internal/q", imp + "func (n *T) newNodeActionRequest(ctx C, method string) { http.NewRequestWithContext(ctx, method, \"u\", nil) }\n",
			[]string{"T.newNodeActionRequest a method that is not a constant through NewRequestWithContext false"}},
		{"a builder passed as a value", "internal/p", imp + "func create(ctx C) { post(ctx, kube.NewWriteRequest) }\n", []string{"create a reference to NewWriteRequest false"}},
		{"a write in a closure", "internal/p", imp + "func send(ctx C) { ctx, w := httpx.TraceWrite(ctx); f := func() { http.NewRequestWithContext(ctx, http.MethodPatch, \"u\", nil) }; f(); w(nil) }\n",
			[]string{"send PATCH through NewRequestWithContext true"}},
		{"a builder with no context", "internal/p", imp + "func send(ctx C) { ctx, w := httpx.TraceWrite(ctx); http.NewRequest(http.MethodPatch, \"u\", nil); w(nil) }\n",
			[]string{"send PATCH through NewRequest false"}},
		{"a TraceWrite of the package", "internal/p", imp + "func TraceWrite(ctx C) (C, func(error) bool) { return ctx, func(error) bool { return true } }\n" +
			"func send(ctx C) { ctx, w := TraceWrite(ctx); _, err := http.NewRequestWithContext(ctx, http.MethodPost, \"u\", nil); w(err) }\n",
			[]string{"send POST through NewRequestWithContext false"}},
		{"a TraceWrite of another package", "internal/p", imp + "func send(ctx C) { ctx, w := kube.TraceWrite(ctx); _, err := http.NewRequestWithContext(ctx, http.MethodPost, \"u\", nil); w(err) }\n",
			[]string{"send POST through NewRequestWithContext false"}},
		{"httpx imported under another name", "internal/p", "package p\n\nimport (\n\t\"net/http\"\n\n\th \"github.com/rancher/rancher-cli/internal/client/httpx\"\n)\n\nfunc send(ctx C) { ctx, w := h.TraceWrite(ctx); _, err := http.NewRequestWithContext(ctx, http.MethodPost, \"u\", nil); w(err) }\n",
			[]string{"send POST through NewRequestWithContext true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hits, err := findRawWrites("p.go", tc.src, tc.dir)
			require.NoError(t, err)
			var got []string
			for _, h := range hits {
				got = append(got, fmt.Sprintf("%s %s %t", h.function, h.what, h.traced))
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
