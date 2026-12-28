package steve

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// valueParts are the bytes of a value that the bodies of
// TestNoReaderErrorHasTheTextOfTheBody carry, and the words of a JSON decode
// error.
var valueParts = []string{"Qv7", "12zW", "invalid character", "cannot unmarshal", "json:", "escape"}

// bodiesWithAValue are bodies with a value whose bytes are valueParts: one
// that is not valid JSON because of an invalid escape inside the value, which
// every reader refuses, one whose page has a field of the wrong type, and one
// whose item has a field of the wrong type. A reader of one object accepts
// the last two as an object.
var bodiesWithAValue = map[string]struct {
	raw          string
	refusedByAll bool
}{
	"an invalid escape inside a value": {`{"data":[{"id":"c-1","metadata":{"name":"c-1","namespace":"ns"},"spec":{"v":"Qv7\u12zW"}}],"count":1,"revision":"1"}`, true},
	"a page field of the wrong type":   {`{"data":"Qv7-12zW","count":1,"revision":"1"}`, false},
	"an item field of the wrong type":  {`{"data":[{"id":5,"metadata":{"name":5,"namespace":"ns"},"spec":{"displayName":7,"v":"Qv7-12zW"}}],"count":1,"revision":"1"}`, false},
}

// refusingCluster is a cluster client whose namespace list is refused. A
// project's namespaces are then read through Steve.
type refusingCluster struct{ engine.ClusterClient }

func (refusingCluster) List(context.Context, schema.GroupVersionResource, string, string) (*unstructured.UnstructuredList, error) {
	return nil, clierr.New(clierr.CodeRBAC, "namespaces is forbidden")
}

// steveReaders runs each reader of the package with get, by the name of the
// function or "<type>.<method>".
var steveReaders = map[string]func(ctx context.Context, get Getter) error{
	"ReadCollection": func(ctx context.Context, get Getter) error {
		_, err := ReadCollection(ctx, get, Request{Type: "x"}, func(string, int, json.RawMessage) (string, string, error) { return "x", "x", nil })
		return err
	},
	"Clusters":       func(ctx context.Context, get Getter) error { _, err := Clusters(ctx, get); return err },
	"ClustersOnce":   func(ctx context.Context, get Getter) error { _, err := ClustersOnce(ctx, get); return err },
	"ClusterObjects": func(ctx context.Context, get Getter) error { _, err := ClusterObjects(ctx, get); return err },
	"ProjectObjects": func(ctx context.Context, get Getter) error { _, err := ProjectObjects(ctx, get, "c-1"); return err },
	"TypeObjects": func(ctx context.Context, get Getter) error {
		_, err := TypeObjects(ctx, get, "secrets", "ns")
		return err
	},
	"NamespaceObjects": func(ctx context.Context, get Getter) error {
		_, err := NamespaceObjects(ctx, get, "c-1")
		return err
	},
	"GetNamespaceObject": func(ctx context.Context, get Getter) error {
		_, err := GetNamespaceObject(ctx, get, "c-1", "c-1")
		return err
	},
	"GetTypeObject": func(ctx context.Context, get Getter) error {
		_, err := GetTypeObject(ctx, get, "secrets", "ns", "c-1")
		return err
	},
	"GetProject":       func(ctx context.Context, get Getter) error { _, err := GetProject(ctx, get, "c-1", "p-1"); return err },
	"GetClusterObject": func(ctx context.Context, get Getter) error { _, err := GetClusterObject(ctx, get, "c-1"); return err },
	"GetCluster":       func(ctx context.Context, get Getter) error { _, err := GetCluster(ctx, get, "c-1"); return err },
	"Projects":         func(ctx context.Context, get Getter) error { _, err := Projects(ctx, get, ""); return err },
	"ResolveCluster": func(ctx context.Context, get Getter) error {
		_, _, err := ResolveCluster(ctx, get, nil, "c-1", ClusterText("c-1"))
		return err
	},
	"ResolveProject": func(ctx context.Context, get Getter) error {
		_, _, err := ResolveProject(ctx, get, nil, "c-1", "p-1")
		return err
	},
	"ResolveProjectArgument": func(ctx context.Context, get Getter) error {
		_, _, err := ResolveProjectArgument(ctx, get, nil, "c-1", "p-1")
		return err
	},
	"ResolveProjectFlag": func(ctx context.Context, get Getter) error {
		_, _, err := ResolveProjectFlag(ctx, get, nil, "", "p-1")
		return err
	},
	"ProjectNamespaces": func(ctx context.Context, get Getter) error {
		_, err := ProjectNamespaces(ctx, refusingCluster{}, get, "c-1", "p-1")
		return err
	},
	"ProjectNamespaceObjects": func(ctx context.Context, get Getter) error {
		_, _, err := ProjectNamespaceObjects(ctx, refusingCluster{}, get, "c-1", "p-1")
		return err
	},
	"UserAttributes.Get": func(ctx context.Context, get Getter) error {
		_, _, err := NewUserAttributes(get, &uaLocal{answer: uaReview(true)}).Get(ctx, "u-1")
		return err
	},
	"UserAttributes.List": func(ctx context.Context, get Getter) error {
		_, err := NewUserAttributes(get, &uaLocal{answer: uaReview(true)}).List(ctx)
		return err
	},
}

// notSteveReaders are the exported functions of the package that take a
// Getter and read nothing themselves, with the reason.
var notSteveReaders = map[string]string{
	"NewUserAttributes": "builds the reader; its methods Get and List are rows of steveReaders",
}

// TestNoReaderErrorHasTheTextOfTheBody asserts, for every reader of the
// package, that the error of a body it refuses has no byte of a value in the
// body and no text of a JSON decode error, in its message and in every error
// of its cause chain, and that every reader refuses a body that is not valid
// JSON.
func TestNoReaderErrorHasTheTextOfTheBody(t *testing.T) {
	t.Parallel()
	for body, b := range bodiesWithAValue {
		get := func(context.Context, Request) ([]byte, error) { return []byte(b.raw), nil }
		for name, read := range steveReaders {
			t.Run(body+"/"+name, func(t *testing.T) {
				t.Parallel()
				err := read(t.Context(), get)
				if b.refusedByAll {
					require.Error(t, err)
				}
				for _, e := range errorChain(err) {
					for _, part := range valueParts {
						assert.NotContains(t, e.Error(), part)
					}
				}
			})
		}
	}
}

// errorChain returns err and every error that it wraps, through Unwrap() error
// and Unwrap() []error.
func errorChain(err error) []error {
	var out []error
	queue := []error{err}
	for len(queue) > 0 {
		e := queue[0]
		queue = queue[1:]
		if e == nil {
			continue
		}
		out = append(out, e)
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			queue = append(queue, u.Unwrap())
		case interface{ Unwrap() []error }:
			queue = append(queue, u.Unwrap()...)
		}
	}
	return out
}

// TestEveryReaderHasARowInTheBodyTextTable asserts that steveReaders has a row
// for every exported function of the package that takes a Getter and every
// exported method of UserAttributes, apart from notSteveReaders, and no row
// for anything else.
func TestEveryReaderHasARowInTheBodyTextTable(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	fset := token.NewFileSet()
	var readers []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || !fd.Name.IsExported() {
				continue
			}
			if fd.Recv != nil {
				if recv := receiverType(fd.Recv.List[0].Type); recv == "UserAttributes" {
					readers = append(readers, recv+"."+fd.Name.Name)
				}
				continue
			}
			if _, skip := notSteveReaders[fd.Name.Name]; !skip && takesGetter(fd) {
				readers = append(readers, fd.Name.Name)
			}
		}
	}
	slices.Sort(readers)
	assert.Equal(t, readers, slices.Sorted(maps.Keys(steveReaders)))
}

// receiverType is the name of the type of a method receiver.
func receiverType(x ast.Expr) string {
	if star, ok := x.(*ast.StarExpr); ok {
		x = star.X
	}
	if id, ok := x.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// takesGetter reports whether a parameter of fd has the type Getter.
func takesGetter(fd *ast.FuncDecl) bool {
	for _, p := range fd.Type.Params.List {
		if id, ok := p.Type.(*ast.Ident); ok && id.Name == "Getter" {
			return true
		}
	}
	return false
}

// TestTheCollectionReaderNamesWhatIsWrongWithTheBody asserts the fixed texts
// of a collection body that is not valid JSON and of one with an unexpected
// form.
func TestTheCollectionReaderNamesWhatIsWrongWithTheBody(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		`{"data":[{"v":"\q"}]`:   "unexpected response from /v1/x: not a steve collection: the body is not valid JSON",
		`{"data":"x","count":1}`: "unexpected response from /v1/x: not a steve collection: the body has an unexpected form",
	} {
		get := func(context.Context, Request) ([]byte, error) { return []byte(raw), nil }
		_, err := ReadCollection(t.Context(), get, Request{Type: "x"}, func(string, int, json.RawMessage) (string, string, error) { return "x", "x", nil })
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeGeneric, ce.Code)
		assert.Equal(t, want, ce.Message)
	}
}
