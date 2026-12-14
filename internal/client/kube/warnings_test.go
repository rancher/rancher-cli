package kube

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

// warningRecorder is a warning handler that keeps every text it is given.
type warningRecorder struct {
	mu    sync.Mutex
	texts []string
}

func (r *warningRecorder) HandleWarningHeader(_ int, _ string, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.texts = append(r.texts, text)
}

func (r *warningRecorder) HandleWarningHeaderWithContext(_ context.Context, code int, agent string, text string) {
	r.HandleWarningHeader(code, agent, text)
}

func (r *warningRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.texts
	r.texts = nil
	return out
}

// recordDefaultWarnings replaces client-go's process-wide warning handler,
// the one that logs, with a recorder until the test ends. A test that calls
// it is not parallel.
func recordDefaultWarnings(t *testing.T) *warningRecorder {
	t.Helper()
	rec := &warningRecorder{}
	rest.SetDefaultWarningHandlerWithContext(rec)
	t.Cleanup(func() { rest.SetDefaultWarningHandlerWithContext(rest.WarningLogger{}) })
	return rec
}

// warningServer answers every request with an empty JSON object and the
// Warning headers in warnings, each with code 299.
func warningServer(t *testing.T, warnings ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for _, text := range warnings {
			w.Header().Add("Warning", "299 - "+strconv.Quote(text))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// kubeClientRequests has a row for each function of this package that builds
// a client-go client, by the function's name: the requests that client
// sends, each built from rc and sent with ctx.
// TestEveryClientConstructorSetsTheWarningHandler compares the rows with the
// functions it finds.
var kubeClientRequests = map[string]map[string]func(t *testing.T, ctx context.Context, rc *rest.Config){
	"Dynamic": {
		"get": func(t *testing.T, ctx context.Context, rc *rest.Config) {
			t.Helper()
			c, err := Dynamic(rc)
			require.NoError(t, err)
			_, _ = c.Resource(configMaps).Namespace("d").Get(ctx, "x", metav1.GetOptions{})
		},
		"watch": func(t *testing.T, ctx context.Context, rc *rest.Config) {
			t.Helper()
			c, err := Dynamic(rc)
			require.NoError(t, err)
			if w, err := c.Resource(configMaps).Watch(ctx, metav1.ListOptions{}); err == nil {
				w.Stop()
			}
		},
	},
	"Discovery": {
		"version": func(t *testing.T, ctx context.Context, rc *rest.Config) {
			t.Helper()
			c, err := Discovery(rc)
			require.NoError(t, err)
			_, _ = c.RESTClient().Get().AbsPath("/version").Do(ctx).Raw()
		},
	},
	"TableClient": {
		"get": func(t *testing.T, ctx context.Context, rc *rest.Config) {
			t.Helper()
			c, err := TableClient(rc)
			require.NoError(t, err)
			_ = c.Get().AbsPath("api", "v1", "pods").Do(ctx).Error()
		},
	},
	"Clientset": {
		"get": func(t *testing.T, ctx context.Context, rc *rest.Config) {
			t.Helper()
			c, err := Clientset(rc)
			require.NoError(t, err)
			_, _ = c.CoreV1().Namespaces().Get(ctx, "ns", metav1.GetOptions{})
		},
	},
}

// eachKubeClientRequest calls f for every request of kubeClientRequests,
// with the name of its client and of the request.
func eachKubeClientRequest(f func(name string, send func(t *testing.T, ctx context.Context, rc *rest.Config))) {
	for _, client := range slices.Sorted(maps.Keys(kubeClientRequests)) {
		for _, request := range slices.Sorted(maps.Keys(kubeClientRequests[client])) {
			f(client+" "+request, kubeClientRequests[client][request])
		}
	}
}

// TestEveryKubeClientKeepsServerWarningsInTheRun asserts every client this
// package builds keeps the server's warnings in the ServerWarnings of the
// request's context, each text once however often the server sends it, and
// never hands one to client-go's default handler, which logs a raw line on
// stderr. Not parallel: it replaces the process-wide default handler.
func TestEveryKubeClientKeepsServerWarningsInTheRun(t *testing.T) {
	logged := recordDefaultWarnings(t)
	srv := warningServer(t, "batch/v1beta1 CronJob is deprecated", "a second warning")
	eachKubeClientRequest(func(name string, send func(t *testing.T, ctx context.Context, rc *rest.Config)) {
		t.Run(name, func(t *testing.T) {
			for cfgName, rc := range map[string]*rest.Config{
				"a config with no handler": {Host: srv.URL, Transport: srv.Client().Transport},
				"RESTConfig":               restConfigFor(t, srv),
			} {
				w := &ServerWarnings{}
				ctx := WithServerWarnings(t.Context(), w)
				send(t, ctx, rc)
				send(t, ctx, rc)
				assert.Equal(t, []string{
					ServerWarningPrefix + "batch/v1beta1 CronJob is deprecated",
					ServerWarningPrefix + "a second warning",
				}, w.DrainNotices(), cfgName)
				assert.Empty(t, logged.take(), "%s: the default handler logs", cfgName)
			}
		})
	})
}

// restConfigFor is RESTConfig for srv's address, with srv's own transport.
func restConfigFor(t *testing.T, srv *httptest.Server) *rest.Config {
	t.Helper()
	rc, err := RESTConfig(config.Effective{URL: srv.URL, Token: "id:secret"}, "local")
	require.NoError(t, err)
	rc.Host = srv.URL
	rc.Transport, rc.WrapTransport = srv.Client().Transport, nil
	return rc
}

// TestServerWarningsWithoutARunAreDropped asserts a request whose context
// carries no ServerWarnings, as a shell completion's lookup has, drops the
// server's warning and logs nothing. Not parallel: it replaces the
// process-wide default handler.
func TestServerWarningsWithoutARunAreDropped(t *testing.T) {
	logged := recordDefaultWarnings(t)
	srv := warningServer(t, "deprecated")
	eachKubeClientRequest(func(name string, send func(t *testing.T, ctx context.Context, rc *rest.Config)) {
		send(t, t.Context(), &rest.Config{Host: srv.URL, Transport: srv.Client().Transport})
		assert.Empty(t, logged.take(), name)
	})
}

// TestDefaultWarningHandlerKeepsServerWarningsInTheRun asserts that after
// SetDefaultWarningHandler a client built from a config without a handler,
// outside this package's constructors, keeps the server's warnings in the
// run: client-go hands each warning to one handler, its default, which is
// then serverWarningHandler and never logs. Not parallel: it replaces the
// process-wide default handler.
func TestDefaultWarningHandlerKeepsServerWarningsInTheRun(t *testing.T) {
	SetDefaultWarningHandler()
	t.Cleanup(func() { rest.SetDefaultWarningHandlerWithContext(rest.WarningLogger{}) })
	srv := warningServer(t, "deprecated")
	c, err := dynamic.NewForConfigAndClient(&rest.Config{Host: srv.URL}, srv.Client())
	require.NoError(t, err)
	w := &ServerWarnings{}
	_, _ = c.Resource(configMaps).Namespace("d").Get(WithServerWarnings(t.Context(), w), "x", metav1.GetOptions{})
	assert.Equal(t, []string{ServerWarningPrefix + "deprecated"}, w.DrainNotices())
}

// TestKubeClientsKeepTheHandlerOfTheConfig asserts a config that has a
// warning handler of its own keeps it: the client hands the warning to that
// handler, not to the run.
func TestKubeClientsKeepTheHandlerOfTheConfig(t *testing.T) {
	t.Parallel()
	srv := warningServer(t, "deprecated")
	eachKubeClientRequest(func(name string, send func(t *testing.T, ctx context.Context, rc *rest.Config)) {
		own := &warningRecorder{}
		w := &ServerWarnings{}
		send(t, WithServerWarnings(t.Context(), w), &rest.Config{Host: srv.URL, Transport: srv.Client().Transport, WarningHandler: own})
		assert.Equal(t, []string{"deprecated"}, own.take(), name)
		assert.Empty(t, w.DrainNotices(), name)
	})
}

// TestServerWarningsKeepEachTextOnce asserts the warnings of a run keep the
// order they first came in, each text once also after a drain, each starting
// with ServerWarningPrefix, and leave out a code other than 299 and an empty
// text, as client-go's own handler does.
func TestServerWarningsKeepEachTextOnce(t *testing.T) {
	t.Parallel()
	w := &ServerWarnings{}
	ctx := WithServerWarnings(t.Context(), w)
	h := serverWarningHandler{}
	h.HandleWarningHeaderWithContext(ctx, 299, "-", "b")
	h.HandleWarningHeaderWithContext(ctx, 299, "-", "a")
	h.HandleWarningHeaderWithContext(ctx, 299, "-", "b")
	h.HandleWarningHeaderWithContext(ctx, 199, "-", "c")
	h.HandleWarningHeaderWithContext(ctx, 299, "-", "")
	assert.Equal(t, []string{ServerWarningPrefix + "b", ServerWarningPrefix + "a"}, w.DrainNotices())
	h.HandleWarningHeaderWithContext(ctx, 299, "-", "a")
	h.HandleWarningHeaderWithContext(ctx, 299, "-", "d")
	assert.Equal(t, []string{ServerWarningPrefix + "d"}, w.DrainNotices())
	assert.Empty(t, w.DrainNotices())
}

// clientGoPrefix is the import path prefix of client-go's packages.
const clientGoPrefix = "k8s.io/client-go/"

// notClientConstructors are client-go functions whose names have the shape
// of a constructor but that build no client-go client, with the reason.
var notClientConstructors = map[string]string{
	"HTTPClientFor": "builds the http.Client a client-go client sends its requests with; the client reads the warning handler from its own config",
	"TransportFor":  "builds the http.RoundTripper of such an http.Client; the client reads the warning handler from its own config",
}

// isClientConstructor reports whether name, a function of a client-go
// package, builds a client: its name starts with New or has For, the shape
// test/conformance/clientscan_test.go refuses outside this package.
func isClientConstructor(name string) bool {
	if _, ok := notClientConstructors[name]; ok {
		return false
	}
	return strings.HasPrefix(name, "New") || strings.Contains(name, "For")
}

// clientConstructorUses returns, for each top-level declaration of f that
// uses a client-go constructor (a call or a function value), the
// declaration's name and whether every such use takes its config from
// withServerWarnings: an argument of the call is a call of
// withServerWarnings, or of rest.CopyConfig on such a value, or a local
// variable assigned from one. A call of withServerWarnings whose result
// does not reach the constructor does not count, and a function value never
// does. A dot import of a client-go package hides the selector the scan
// reads: it is an entry "import . <path>" with false.
func clientConstructorUses(f *ast.File) map[string]bool {
	out := map[string]bool{}
	names := map[string]bool{}
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if !strings.HasPrefix(path, clientGoPrefix) {
			continue
		}
		name := path[strings.LastIndex(path, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name == "." {
			out["import . "+path] = false
		}
		names[name] = true
	}
	isClientGoFunc := func(e ast.Expr, accept func(name string) bool) bool {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := sel.X.(*ast.Ident)
		return ok && names[pkg.Name] && accept(sel.Sel.Name)
	}
	scan := func(name string, n ast.Node) {
		fromHandler := map[string]bool{}
		var carries func(e ast.Expr) bool
		carries = func(e ast.Expr) bool {
			switch x := e.(type) {
			case *ast.ParenExpr:
				return carries(x.X)
			case *ast.Ident:
				return fromHandler[x.Name]
			case *ast.CallExpr:
				if fun, ok := x.Fun.(*ast.Ident); ok && fun.Name == "withServerWarnings" {
					return true
				}
				isCopy := isClientGoFunc(x.Fun, func(name string) bool { return name == "CopyConfig" })
				return isCopy && len(x.Args) == 1 && carries(x.Args[0])
			}
			return false
		}
		bind := func(ids []string, values []ast.Expr) {
			for i, id := range ids {
				if len(ids) == len(values) && carries(values[i]) {
					fromHandler[id] = true
				}
			}
		}
		builds, handled := false, true
		calls := map[ast.Expr]bool{}
		ast.Inspect(n, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				var lhs []string
				for _, e := range x.Lhs {
					id, _ := e.(*ast.Ident)
					if id == nil {
						lhs = append(lhs, "_")
					} else {
						lhs = append(lhs, id.Name)
					}
				}
				bind(lhs, x.Rhs)
			case *ast.ValueSpec:
				var lhs []string
				for _, id := range x.Names {
					lhs = append(lhs, id.Name)
				}
				bind(lhs, x.Values)
			case *ast.CallExpr:
				if isClientGoFunc(x.Fun, isClientConstructor) {
					calls[x.Fun] = true
					builds = true
					handled = handled && slices.ContainsFunc(x.Args, carries)
				}
			case *ast.SelectorExpr:
				if isClientGoFunc(x, isClientConstructor) && !calls[x] {
					builds, handled = true, false
				}
			}
			return true
		})
		if builds {
			out[name] = handled
		}
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			scan(d.Name.Name, d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					var vars []string
					for _, id := range vs.Names {
						vars = append(vars, id.Name)
					}
					scan(strings.Join(vars, ","), vs)
				}
			}
		}
	}
	return out
}

// TestEveryClientConstructorSetsTheWarningHandler asserts every function of
// this package that builds a client-go client passes the result of
// withServerWarnings to the constructor, directly or through a local
// variable assigned from it: no client of the CLI falls back to client-go's
// default handler, which logs. Each such function has a row in
// kubeClientRequests. internal/client/kube is the only package that may
// build a client-go client (test/conformance/clientscan_test.go).
func TestEveryClientConstructorSetsTheWarningHandler(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	fset := token.NewFileSet()
	var builders []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for fn, handled := range clientConstructorUses(f) {
			builders = append(builders, fn)
			assert.True(t, handled, "%s:%s builds a client-go client from a config that does not go through withServerWarnings", e.Name(), fn)
		}
	}
	slices.Sort(builders)
	assert.Equal(t, slices.Sorted(maps.Keys(kubeClientRequests)), builders,
		"a new client constructor gets a row in kubeClientRequests")
}

// TestClientConstructorScanFindsAUseWithoutTheHandler asserts the scan
// reports a constructor called or used as a function value with no
// withServerWarnings whose result it receives, through an alias, another
// client-go package and a dot import too; a function that calls
// withServerWarnings and passes another config to the constructor; and
// nothing for a function that builds no client.
func TestClientConstructorScanFindsAUseWithoutTheHandler(t *testing.T) {
	t.Parallel()
	parse := func(src string) map[string]bool {
		f, err := parser.ParseFile(token.NewFileSet(), "f.go", src, parser.SkipObjectResolution)
		require.NoError(t, err)
		return clientConstructorUses(f)
	}
	for _, tc := range []struct {
		name, src string
		want      map[string]bool
	}{
		{"a call", "package p\nimport \"k8s.io/client-go/dynamic\"\nfunc F() { dynamic.NewForConfigAndClient(nil, nil) }", map[string]bool{"F": false}},
		{"an alias", "package p\nimport d \"k8s.io/client-go/dynamic\"\nfunc F() { d.NewForConfig(nil) }", map[string]bool{"F": false}},
		{"a call with the handler", "package p\nimport \"k8s.io/client-go/rest\"\nfunc F() { rest.RESTClientForConfigAndClient(withServerWarnings(nil), nil) }", map[string]bool{"F": true}},
		{"a local from the handler", "package p\nimport \"k8s.io/client-go/rest\"\nfunc F(rc *rest.Config) { c := rest.CopyConfig(withServerWarnings(rc)); c.ContentType = \"\"; rest.RESTClientForConfigAndClient(c, nil) }", map[string]bool{"F": true}},
		{"the handler called and another config passed", "package p\nimport (\n\"k8s.io/client-go/dynamic\"\n\"k8s.io/client-go/rest\"\n)\nfunc F(rc *rest.Config) { _ = withServerWarnings(rc); dynamic.NewForConfigAndClient(rc, nil) }", map[string]bool{"F": false}},
		{"a local not from the handler", "package p\nimport \"k8s.io/client-go/rest\"\nfunc F(rc *rest.Config) { _ = withServerWarnings(rc); c := rest.CopyConfig(rc); rest.RESTClientForConfigAndClient(c, nil) }", map[string]bool{"F": false}},
		{"one of two uses without the handler", "package p\nimport \"k8s.io/client-go/dynamic\"\nfunc F() { dynamic.NewForConfigAndClient(withServerWarnings(nil), nil); dynamic.NewForConfig(nil) }", map[string]bool{"F": false}},
		{"another client-go package", "package p\nimport \"k8s.io/client-go/metadata\"\nfunc F() { metadata.NewForConfigAndClient(nil, nil) }", map[string]bool{"F": false}},
		{"rest.RESTClientFor", "package p\nimport \"k8s.io/client-go/rest\"\nfunc RawREST(rc *rest.Config) (*rest.RESTClient, error) { return rest.RESTClientFor(rc) }", map[string]bool{"RawREST": false}},
		{"rest.NewRESTClient", "package p\nimport \"k8s.io/client-go/rest\"\nfunc F() { rest.NewRESTClient(nil, \"\", rest.ClientContentConfig{}, nil, nil) }", map[string]bool{"F": false}},
		{"a function value in a function", "package p\nimport \"k8s.io/client-go/rest\"\nfunc F() any { return rest.RESTClientFor }", map[string]bool{"F": false}},
		{"a function value in a variable", "package p\nimport \"k8s.io/client-go/dynamic\"\nvar build, other = dynamic.NewForConfig, 1", map[string]bool{"build,other": false}},
		{"a dot import", "package p\nimport . \"k8s.io/client-go/metadata\"\nfunc F() { NewForConfigAndClient(nil, nil) }", map[string]bool{"import . k8s.io/client-go/metadata": false}},
		{"no client", "package p\nimport \"k8s.io/client-go/rest\"\nfunc F() { rest.CopyConfig(nil); rest.HTTPClientFor(nil); rest.TransportFor(nil) }", map[string]bool{}},
	} {
		assert.Equal(t, tc.want, parse(tc.src), tc.name)
	}
}

// TestServerWarningsReportedByTheCommandAreDropped asserts a text a command
// reported in its own words is dropped whether the server sent it before or
// sends it after the call, only a text equal to it drops (neither a longer
// text that contains it nor a different text), a text drained before the
// call stays shown, and a call on a context without a run does nothing.
func TestServerWarningsReportedByTheCommandAreDropped(t *testing.T) {
	t.Parallel()
	w := &ServerWarnings{}
	ctx := WithServerWarnings(t.Context(), w)
	h := serverWarningHandler{}
	send := func(text string) { h.HandleWarningHeaderWithContext(ctx, 299, "-", text) }
	send("shown before")
	assert.Equal(t, []string{ServerWarningPrefix + "shown before"}, w.DrainNotices())
	send("unknown field \"a\"")
	send("unknown field \"a\" and more")
	send("another warning")
	ReportedByCommand(ctx, "unknown field \"a\"")
	ReportedByCommand(ctx, "unknown field \"b\"")
	send("unknown field \"a\"")
	send("unknown field \"b\"")
	send("unknown field")
	send("shown before")
	assert.Equal(t, []string{
		ServerWarningPrefix + "unknown field \"a\" and more",
		ServerWarningPrefix + "another warning",
		ServerWarningPrefix + "unknown field",
	}, w.DrainNotices())
	assert.NotPanics(t, func() { ReportedByCommand(t.Context(), "text") })
}

// TestServerWarningsOfOneRunComeFromManyGoroutines asserts requests sent
// from many goroutines with the context of one run, each draining the run's
// warnings between requests, keep every text exactly once. Run with the race
// detector, it fails when the collector has no lock.
func TestServerWarningsOfOneRunComeFromManyGoroutines(t *testing.T) {
	t.Parallel()
	var texts []string
	for i := range 20 {
		texts = append(texts, fmt.Sprintf("warning %d", i))
	}
	srv := warningServer(t, texts...)
	rc := restConfigFor(t, srv)
	w := &ServerWarnings{}
	ctx := WithServerWarnings(t.Context(), w)
	var mu sync.Mutex
	var got []string
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			c, err := Dynamic(rc)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = c.Resource(configMaps).Namespace("d").Get(ctx, "x", metav1.GetOptions{})
			d, err := Discovery(rc)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = d.RESTClient().Get().AbsPath("/apis").Do(ctx).Raw()
			mu.Lock()
			got = append(got, w.DrainNotices()...)
			mu.Unlock()
		})
	}
	wg.Wait()
	got = append(got, w.DrainNotices()...)
	var want []string
	for _, text := range texts {
		want = append(want, ServerWarningPrefix+text)
	}
	slices.Sort(got)
	slices.Sort(want)
	assert.Equal(t, want, got)
}

// TestServerWarningsAreNotLogged asserts no client of this package writes a
// server warning to the process's standard error, where client-go's logger
// writes it, with a run and without one, through the client's own handler
// and through the process-wide default. Not parallel: it replaces the
// standard error and the process-wide default handler.
func TestServerWarningsAreNotLogged(t *testing.T) {
	SetDefaultWarningHandler()
	t.Cleanup(func() { rest.SetDefaultWarningHandlerWithContext(rest.WarningLogger{}) })
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	original := os.Stderr
	os.Stderr = writer
	t.Cleanup(func() { os.Stderr = original })
	logged := make(chan string)
	go func() {
		out, _ := io.ReadAll(reader)
		logged <- string(out)
	}()
	srv := warningServer(t, "batch/v1beta1 CronJob is deprecated")
	eachKubeClientRequest(func(_ string, send func(t *testing.T, ctx context.Context, rc *rest.Config)) {
		for _, ctx := range []context.Context{t.Context(), WithServerWarnings(t.Context(), &ServerWarnings{})} {
			send(t, ctx, &rest.Config{Host: srv.URL, Transport: srv.Client().Transport})
			send(t, ctx, restConfigFor(t, srv))
		}
	})
	os.Stderr = original
	require.NoError(t, writer.Close())
	assert.Empty(t, <-logged)
	require.NoError(t, reader.Close())
}
