package resources

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// kubeStatus is the error the cluster client returns for a Kubernetes Status
// response with code and reason.
func kubeStatus(code int, reason, message string) error {
	body, _ := json.Marshal(map[string]any{"kind": "Status", "apiVersion": "v1", "metadata": map[string]any{},
		"status": "Failure", "message": message, "reason": reason, "code": code})
	return clierr.FromResponse("", http.MethodGet, code, body, nil)
}

// perNamespaceClient refuses every list across all namespaces with acrossErr
// and, for a list of one namespace, returns that namespace's items, table or
// error. It records the namespace of every request and the most requests that
// ran at once.
type perNamespaceClient struct {
	memClient
	acrossErr error
	items     map[string][]unstructured.Unstructured
	tables    map[string]engine.TableAnswer
	failures  map[string]error
	delay     time.Duration

	mu            sync.Mutex
	calls         []string
	selectors     []string
	running, most atomic.Int32
}

func (c *perNamespaceClient) enter(ns, selector string) {
	c.mu.Lock()
	c.calls = append(c.calls, ns)
	c.selectors = append(c.selectors, selector)
	c.mu.Unlock()
	n := c.running.Add(1)
	for {
		m := c.most.Load()
		if n <= m || c.most.CompareAndSwap(m, n) {
			break
		}
	}
	if c.delay > 0 {
		time.Sleep(c.delay)
	}
}

func (c *perNamespaceClient) List(_ context.Context, _ schema.GroupVersionResource, ns, selector string) (*unstructured.UnstructuredList, error) {
	c.enter(ns, selector)
	defer c.running.Add(-1)
	if ns == "" {
		return nil, c.acrossErr
	}
	if err := c.failures[ns]; err != nil {
		return nil, err
	}
	return &unstructured.UnstructuredList{Items: c.items[ns]}, nil
}

func (c *perNamespaceClient) ListTable(_ context.Context, _ schema.GroupVersionResource, ns, selector string) (engine.TableAnswer, error) {
	c.enter(ns, selector)
	defer c.running.Add(-1)
	if ns == "" {
		return engine.TableAnswer{}, c.acrossErr
	}
	if err := c.failures[ns]; err != nil {
		return engine.TableAnswer{}, err
	}
	return c.tables[ns], nil
}

func (c *perNamespaceClient) requested() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

// requestedSelectors returns the label selector of every request, in the order
// the requests were recorded with requested.
func (c *perNamespaceClient) requestedSelectors() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.selectors)
}

func namespacedObject(ns, name string) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": name, "namespace": ns}}}
}

func forbiddenAcross(resource string) error {
	return kubeStatus(http.StatusForbidden, "Forbidden", resource+" is forbidden: User \"u-caller\" cannot list resource \""+resource+"\" in API group \"\" at the cluster scope")
}

var namespacesInput = input{s: map[string]string{"cluster": "prod", "project": "web"}}

func namespacesFactory(client engine.ClusterClient) *recFactory {
	return &recFactory{client: client, resolve: map[string]string{"prod": "c-abc"}}
}

// inputs are the two forms of the input of a list under --project: the JSON
// and name formats, and a text table.
var inputs = map[string]runtime.Input{
	"objects":    namespacesInput,
	"text table": tableInput{input: namespacesInput, textTable: true},
}

// TestGetListsEachNamespaceOfTheProjectAfterA403ForEveryPlainRow asserts, for
// every downstream row with a plain namespace, that a list under --project
// without --namespace that the Kubernetes API refuses across all namespaces is
// followed by one list in each namespace of the project, and that the rows are
// joined in the order of the namespaces; for every such row that the server
// prints as a table, the same in a text table, whose rows are the rows of the
// tables of the namespaces under one set of columns.
func TestGetListsEachNamespaceOfTheProjectAfterA403ForEveryPlainRow(t *testing.T) {
	t.Parallel()
	checked, tables := 0, 0
	for _, k := range kinds.All() {
		if k.Scope != kinds.Downstream || k.Policy != kinds.NSPlain {
			continue
		}
		checked++
		t.Run(k.Key, func(t *testing.T) {
			t.Parallel()
			client := &perNamespaceClient{acrossErr: forbiddenAcross(k.GVR.Resource), items: map[string][]unstructured.Unstructured{
				"ns-a": {namespacedObject("ns-a", "a1"), namespacedObject("ns-a", "a2")},
				"ns-b": {namespacedObject("ns-b", "b1")},
			}}
			ctx, _ := projectContext(t, "ns-b", "ns-a")
			res, err := NewGet(k, namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx, namespacesInput, nil)
			require.NoError(t, err)
			assert.Equal(t, []string{"ns-a/a1", "ns-a/a2", "ns-b/b1"}, namesOf(decodeList(t, res)))
			calls := client.requested()
			require.Len(t, calls, 3)
			assert.Equal(t, "", calls[0], "the list across all namespaces is sent first")
			assert.ElementsMatch(t, []string{"ns-a", "ns-b"}, calls[1:])
		})
		if !k.ServerTable {
			continue
		}
		tables++
		t.Run(k.Key+" as a text table", func(t *testing.T) {
			t.Parallel()
			columns := []string{"Name", "Namespace"}
			client := &perNamespaceClient{acrossErr: forbiddenAcross(k.GVR.Resource), tables: map[string]engine.TableAnswer{
				"ns-a": podTable(columns, []any{"a1", "ns-a"}, []any{"a2", "ns-a"}),
				"ns-b": podTable(columns, []any{"b1", "ns-b"}),
			}}
			ctx, _ := projectContext(t, "ns-b", "ns-a")
			res, err := NewGet(k, namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx, inputs["text table"], nil)
			require.NoError(t, err)
			st, ok := res.Data.(serverTable)
			require.True(t, ok, "got %T", res.Data)
			assert.Equal(t, [][]string{{"ns-a", "a1", "ns-a"}, {"ns-a", "a2", "ns-a"}, {"ns-b", "b1", "ns-b"}}, st.Rows())
			calls := client.requested()
			require.Len(t, calls, 3)
			assert.Equal(t, "", calls[0], "the table across all namespaces is requested first")
			assert.ElementsMatch(t, []string{"ns-a", "ns-b"}, calls[1:])
		})
	}
	assert.Positive(t, checked)
	assert.Positive(t, tables, "at least one row prints the server's table")
}

// TestGetListsNoNamespaceAfterAResponseOtherThanAKubernetes403 asserts that a
// 401, 404 or 500 with a Kubernetes Status, a 403 whose body is not a Status
// and an error with no status leave the list across all namespaces as the
// response, for the objects and for a text table: no namespace is listed and the
// error is returned as it is.
func TestGetListsNoNamespaceAfterAResponseOtherThanAKubernetes403(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{
		"401":              kubeStatus(http.StatusUnauthorized, "Unauthorized", "no"),
		"404":              kubeStatus(http.StatusNotFound, "NotFound", "no"),
		"500":              kubeStatus(http.StatusInternalServerError, "InternalError", "no"),
		"403 with no body": clierr.FromResponse("", http.MethodGet, http.StatusForbidden, []byte("denied"), nil),
		"no status":        clierr.New(clierr.CodeRBAC, "pods is forbidden"),
	} {
		for form, in := range inputs {
			t.Run(name+" "+form, func(t *testing.T) {
				t.Parallel()
				client := &perNamespaceClient{acrossErr: refusal, items: map[string][]unstructured.Unstructured{"ns-a": {namespacedObject("ns-a", "a1")}}}
				ctx, _ := projectContext(t, "ns-a", "ns-b")
				_, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx, in, nil)
				require.Error(t, err)
				assert.Same(t, refusal, err)
				assert.Equal(t, []string{""}, client.requested())
			})
		}
	}
}

// TestGetListsNoNamespaceWithoutAProjectOrWithANamespace asserts that the list
// of a refused caller is returned as it is when --project is not set, and that
// --namespace lists that namespace only.
func TestGetListsNoNamespaceWithoutAProjectOrWithANamespace(t *testing.T) {
	t.Parallel()
	refusal := forbiddenAcross("pods")
	client := &perNamespaceClient{acrossErr: refusal}
	_, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(t.Context(), input{s: map[string]string{"cluster": "prod"}}, nil)
	assert.Same(t, refusal, err)
	assert.Equal(t, []string{""}, client.requested())

	client = &perNamespaceClient{acrossErr: refusal, items: map[string][]unstructured.Unstructured{"ns-a": {namespacedObject("ns-a", "a1")}}}
	ctx, _ := projectContext(t, "ns-a", "ns-b")
	res, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx,
		input{s: map[string]string{"cluster": "prod", "project": "web", "namespace": "ns-a"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"ns-a/a1"}, namesOf(decodeList(t, res)))
	assert.Equal(t, []string{"ns-a"}, client.requested())
}

// TestGetReturnsTheErrorOfTheFirstNamespaceInOrderThatFails asserts that when
// the lists of two namespaces are refused, the error is that of the first of
// them in the order of the namespaces, and that it says which namespace.
func TestGetReturnsTheErrorOfTheFirstNamespaceInOrderThatFails(t *testing.T) {
	t.Parallel()
	client := &perNamespaceClient{
		acrossErr: forbiddenAcross("pods"),
		failures: map[string]error{
			"ns-b": kubeStatus(http.StatusForbidden, "Forbidden", "pods is forbidden: cannot list resource \"pods\" in the namespace \"ns-b\""),
			"ns-c": kubeStatus(http.StatusForbidden, "Forbidden", "pods is forbidden: cannot list resource \"pods\" in the namespace \"ns-c\""),
		},
	}
	ctx, _ := projectContext(t, "ns-c", "ns-b", "ns-a")
	_, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx, namespacesInput, nil)
	require.ErrorContains(t, err, `in the namespace "ns-b"`)
	assert.Len(t, client.requested(), 4, "every namespace is listed, whichever fails")
}

// TestGetListsAtMostFiveNamespacesAtATime asserts that a project with 12
// namespaces has at most 5 lists of a namespace running at once, for the
// objects and for a text table, and that all 12 are sent.
func TestGetListsAtMostFiveNamespacesAtATime(t *testing.T) {
	t.Parallel()
	for form, in := range inputs {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				members := make([]string, 12)
				items := map[string][]unstructured.Unstructured{}
				tables := map[string]engine.TableAnswer{}
				for i := range members {
					members[i] = "ns-" + strconv.Itoa(100+i)
					items[members[i]] = []unstructured.Unstructured{namespacedObject(members[i], "p")}
					tables[members[i]] = podTable([]string{"Name", "Namespace"}, []any{"p", members[i]})
				}
				client := &perNamespaceClient{acrossErr: forbiddenAcross("pods"), items: items, tables: tables, delay: time.Second}
				ctx, _ := projectContext(t, members...)
				_, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx, in, nil)
				require.NoError(t, err)
				assert.Len(t, client.requested(), 13, "the refused list and one list of each namespace")
				assert.Equal(t, int32(5), client.most.Load(), "at most 5 lists of a namespace run at once")
			})
		})
	}
}

// TestGetAProjectWithNoNamespaceListsNothingAfterA403 asserts that a refused
// caller of a project with no namespace gets an empty list and no warning, from
// the one refused list.
func TestGetAProjectWithNoNamespaceListsNothingAfterA403(t *testing.T) {
	t.Parallel()
	for _, textTable := range []bool{false, true} {
		client := &perNamespaceClient{acrossErr: forbiddenAcross("pods")}
		ctx, _ := projectContext(t)
		res, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx,
			tableInput{input: namespacesInput, textTable: textTable}, nil)
		require.NoError(t, err)
		assert.Empty(t, res.Warnings)
		assert.Empty(t, decodeList(t, res))
		assert.Len(t, client.requested(), 1)
	}
}

func podTable(columns []string, rows ...[]any) engine.TableAnswer {
	t := &metav1.Table{}
	for _, c := range columns {
		t.ColumnDefinitions = append(t.ColumnDefinitions, metav1.TableColumnDefinition{Name: c, Type: "string"})
	}
	for _, r := range rows {
		ns, _ := r[1].(string)
		name, _ := r[0].(string)
		t.Rows = append(t.Rows, metav1.TableRow{Cells: r, Object: kruntime.RawExtension{Object: &metav1.PartialObjectMetadata{Name: name, Namespace: ns}}})
	}
	return engine.TableAnswer{Table: t}
}

// TestGetJoinsTheTablesOfTheNamespacesInTheirOrder asserts that a text table
// under --project is the rows of every namespace's table, in the order of the
// namespaces, under the one set of columns.
func TestGetJoinsTheTablesOfTheNamespacesInTheirOrder(t *testing.T) {
	t.Parallel()
	columns := []string{"Name", "Namespace"}
	client := &perNamespaceClient{acrossErr: forbiddenAcross("pods"), tables: map[string]engine.TableAnswer{
		"ns-a": podTable(columns, []any{"a1", "ns-a"}),
		"ns-b": podTable(columns, []any{"b1", "ns-b"}, []any{"b2", "ns-b"}),
	}}
	ctx, _ := projectContext(t, "ns-b", "ns-a")
	res, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx,
		tableInput{input: namespacesInput, textTable: true}, nil)
	require.NoError(t, err)
	st, ok := res.Data.(serverTable)
	require.True(t, ok, "got %T", res.Data)
	assert.Equal(t, []string{"NAMESPACE", "NAME", "NAMESPACE"}, st.Columns())
	assert.Equal(t, [][]string{{"ns-a", "a1", "ns-a"}, {"ns-b", "b1", "ns-b"}, {"ns-b", "b2", "ns-b"}}, st.Rows())
}

// TestGetFailsWhenTheTablesOfTheNamespacesHaveDifferentColumns asserts that
// two namespaces whose tables have different column definitions, or of which
// only one is a table, are an error and print no rows.
func TestGetFailsWhenTheTablesOfTheNamespacesHaveDifferentColumns(t *testing.T) {
	t.Parallel()
	for name, tables := range map[string]map[string]engine.TableAnswer{
		"different columns": {
			"ns-a": podTable([]string{"Name", "Namespace"}, []any{"a1", "ns-a"}),
			"ns-b": podTable([]string{"Name", "Status"}, []any{"b1", "ns-b"}),
		},
		"a table and a list": {
			"ns-a": podTable([]string{"Name", "Namespace"}, []any{"a1", "ns-a"}),
			"ns-b": {Items: []unstructured.Unstructured{namespacedObject("ns-b", "b1")}},
		},
		"a list and a table": {
			"ns-a": {Items: []unstructured.Unstructured{namespacedObject("ns-a", "a1")}},
			"ns-b": podTable([]string{"Name", "Namespace"}, []any{"b1", "ns-b"}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &perNamespaceClient{acrossErr: forbiddenAcross("pods"), tables: tables}
			ctx, _ := projectContext(t, "ns-a", "ns-b")
			_, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx,
				tableInput{input: namespacesInput, textTable: true}, nil)
			require.ErrorContains(t, err, "unexpected response from the Kubernetes API")
		})
	}
}

// TestJoinTableAnswersSaysWhichNamespaceHasTheTable asserts that the error for
// a table and a list says first which namespace has the table, whichever
// namespace comes first.
func TestJoinTableAnswersSaysWhichNamespaceHasTheTable(t *testing.T) {
	t.Parallel()
	table := podTable([]string{"Name", "Namespace"}, []any{"x", "ns-a"})
	list := engine.TableAnswer{Items: []unstructured.Unstructured{namespacedObject("ns-b", "b1")}}

	_, err := joinTableAnswers([]string{"ns-a", "ns-b"}, []engine.TableAnswer{table, list})
	require.ErrorContains(t, err, `the response for namespace "ns-a" is a table and the response for namespace "ns-b" is not`)
	_, err = joinTableAnswers([]string{"ns-a", "ns-b"}, []engine.TableAnswer{list, table})
	require.ErrorContains(t, err, `the response for namespace "ns-b" is a table and the response for namespace "ns-a" is not`)
}

// TestGetSendsTheLabelSelectorInEachNamespaceList asserts that the label
// selector of --selector is sent with the list, and with the table request, of
// every namespace of the project, as it is with the list across all namespaces.
func TestGetSendsTheLabelSelectorInEachNamespaceList(t *testing.T) {
	t.Parallel()
	selected := input{s: map[string]string{"cluster": "prod", "project": "web", "selector": "app=web"}}
	for form, in := range map[string]runtime.Input{"objects": selected, "text table": tableInput{input: selected, textTable: true}} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			columns := []string{"Name", "Namespace"}
			client := &perNamespaceClient{acrossErr: forbiddenAcross("pods"),
				items:  map[string][]unstructured.Unstructured{"ns-a": {namespacedObject("ns-a", "a1")}, "ns-b": {namespacedObject("ns-b", "b1")}},
				tables: map[string]engine.TableAnswer{"ns-a": podTable(columns, []any{"a1", "ns-a"}), "ns-b": podTable(columns, []any{"b1", "ns-b"})}}
			ctx, _ := projectContext(t, "ns-b", "ns-a")
			_, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx, in, nil)
			require.NoError(t, err)
			require.Len(t, client.requested(), 3)
			for i, selector := range client.requestedSelectors() {
				assert.Contains(t, selector, "app=web", "request %d, namespace %q", i, client.requested()[i])
			}
		})
	}
}

// TestGetNamespaceUnderProjectRefusedListsNoOtherNamespace asserts that when
// --namespace is set with --project and the Kubernetes API refuses the list of
// that namespace (403), the refusal is the result and no other namespace of the
// project is listed, for the objects and for a text table.
func TestGetNamespaceUnderProjectRefusedListsNoOtherNamespace(t *testing.T) {
	t.Parallel()
	one := input{s: map[string]string{"cluster": "prod", "project": "web", "namespace": "ns-a"}}
	for form, in := range map[string]runtime.Input{"objects": one, "text table": tableInput{input: one, textTable: true}} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			refusal := kubeStatus(http.StatusForbidden, "Forbidden", "pods is forbidden: cannot list resource \"pods\" in the namespace \"ns-a\"")
			client := &perNamespaceClient{failures: map[string]error{"ns-a": refusal}}
			ctx, _ := projectContext(t, "ns-b", "ns-a")
			_, err := NewGet(mustKind(t, "pod"), namespacesFactory(client)).(runtime.ReadCommand).Execute(ctx, in, nil)
			require.ErrorContains(t, err, `in the namespace "ns-a"`)
			assert.Equal(t, []string{"ns-a"}, client.requested(), "no other namespace is listed")
		})
	}
}
