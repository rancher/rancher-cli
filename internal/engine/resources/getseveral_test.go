package resources

import (
	"context"
	"encoding/json"
	"testing"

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

// kruntimeRaw is the object of a table row: the metadata of the object called
// name.
func kruntimeRaw(name string) kruntime.RawExtension {
	return kruntime.RawExtension{Object: &metav1.PartialObjectMetadata{Name: name}}
}

// namedClient returns the object of a name for a Get, or the error errs has
// for it, and a NOT_FOUND for any other name. It records the names it is asked
// for, in order. GetTable returns a table of one row named after the object.
type namedClient struct {
	memClient
	errs map[string]error
	got  []string
}

func (c *namedClient) Get(_ context.Context, _ schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	c.got = append(c.got, ns+"/"+name)
	if err, ok := c.errs[name]; ok {
		return nil, err
	}
	for i := range c.items {
		if c.items[i].GetName() == name {
			return &c.items[i], nil
		}
	}
	return nil, clierr.New(clierr.CodeNotFound, "pod not found: "+name)
}

func (c *namedClient) GetTable(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (engine.TableAnswer, error) {
	if _, err := c.Get(ctx, gvr, ns, name); err != nil {
		return engine.TableAnswer{}, err
	}
	return engine.TableAnswer{Table: &metav1.Table{
		ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name", Type: "string"}, {Name: "Status", Type: "string"}},
		Rows:              []metav1.TableRow{{Cells: []any{name, "Active"}}},
	}}, nil
}

// textTableInput is an input whose output is a text table.
type textTableInput struct{ input }

func (textTableInput) TextTable() bool { return true }

func podInput(names ...string) input {
	return input{args: names, s: map[string]string{"cluster": "c1", "namespace": "ns1"}}
}

func dataNames(t *testing.T, res runtime.Result) []string {
	t.Helper()
	raw, err := json.Marshal(res.Data)
	require.NoError(t, err)
	var objs []map[string]any
	require.NoError(t, json.Unmarshal(raw, &objs), "several names give an array")
	names := make([]string, len(objs))
	for i, o := range objs {
		names[i] = (&unstructured.Unstructured{Object: o}).GetName()
	}
	return names
}

// TestGetSeveralNamesReturnsAListInTheOrderTyped asserts that a get of several
// names reads each name once, in the order typed, and returns a list of the
// objects in that order.
func TestGetSeveralNamesReturnsAListInTheOrderTyped(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "pod")
	c := &namedClient{items: []unstructured.Unstructured{podObj("a"), podObj("b"), podObj("c")}}
	res := execGet(t, NewGet(k, &recFactory{client: c}), podInput("c", "a", "b"))
	assert.Equal(t, "PodList", res.Kind)
	assert.Equal(t, []string{"c", "a", "b"}, dataNames(t, res))
	assert.Equal(t, []string{"ns1/c", "ns1/a", "ns1/b"}, c.got)
}

// TestGetOneMissingNameReturnsTheErrorOfThatName asserts that when one of
// several names is missing, the command fails with the error a get of that
// name alone gives, and returns no object.
func TestGetOneMissingNameReturnsTheErrorOfThatName(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "pod")
	items := []unstructured.Unstructured{podObj("a"), podObj("b")}
	alone := &namedClient{items: items}
	_, want := NewGet(k, &recFactory{client: alone}).(runtime.ReadCommand).Execute(t.Context(), podInput("x"), nil)
	require.Error(t, want)

	c := &namedClient{items: items}
	res, err := NewGet(k, &recFactory{client: c}).(runtime.ReadCommand).Execute(t.Context(), podInput("a", "x", "b"), nil)
	assert.Equal(t, want, err)
	assert.Nil(t, res.Data)
	assert.Equal(t, []string{"ns1/a", "ns1/x", "ns1/b"}, c.got)
}

// TestGetSeveralMissingNamesAreListedInTheOrderTyped asserts that two or more
// missing names give one NOT_FOUND that lists the first five in the order
// typed, counts the rest, and has the command that lists the kind as the hint.
func TestGetSeveralMissingNamesAreListedInTheOrderTyped(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "pod")
	c := &namedClient{items: []unstructured.Unstructured{podObj("a")}}
	res, err := NewGet(k, &recFactory{client: c}).(runtime.ReadCommand).Execute(t.Context(),
		podInput("m6", "a", "m5", "m4", "m3", "m2", "m1"), nil)
	ce := asClierr(t, err)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	assert.Equal(t, 4, ce.ExitCode())
	assert.Equal(t, "6 of the 7 pods you named were not found: 'm6', 'm5', 'm4', 'm3', 'm2' and 1 more", ce.Message)
	assert.Equal(t, clierr.Rancher+" get pods --cluster 'c1'", ce.Hint)
	assert.Empty(t, ce.Candidates)
	assert.Nil(t, res.Data)
}

// TestGetSeveralNamesAFailureOtherThanNotFoundIsTheOnlyErrorShown asserts
// that a failure other than NOT_FOUND stops the command and is the only error
// shown, whether a missing name comes before it or after it, and that the
// names after it are not read.
func TestGetSeveralNamesAFailureOtherThanNotFoundIsTheOnlyErrorShown(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "pod")
	refused := clierr.New(clierr.CodeRBAC, "pods \"r\" is forbidden")
	for _, tt := range []struct {
		name  string
		names []string
		got   []string
	}{
		{name: "missing, then refused", names: []string{"x", "r", "a"}, got: []string{"ns1/x", "ns1/r"}},
		{name: "refused, then missing", names: []string{"r", "x", "a"}, got: []string{"ns1/r"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := &namedClient{items: []unstructured.Unstructured{podObj("a")}, errs: map[string]error{"r": refused}}
			res, err := NewGet(k, &recFactory{client: c}).(runtime.ReadCommand).Execute(t.Context(), podInput(tt.names...), nil)
			ce := asClierr(t, err)
			assert.Equal(t, clierr.CodeRBAC, ce.Code)
			assert.Equal(t, 6, ce.ExitCode())
			assert.Nil(t, res.Data)
			assert.Equal(t, tt.got, c.got)
		})
	}
}

// TestGetSeveralNamesRefusesAWait asserts that --wait, --for and --timeout
// with two names are refused before any read.
func TestGetSeveralNamesRefusesAWait(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "pod")
	for _, tt := range []struct {
		flag string
		verb string
		in   func(input) input
	}{
		{"--wait", "waits for", func(i input) input {
			i.b = map[string]bool{"wait": true}
			i.isSet = map[string]bool{"wait": true}
			return i
		}},
		{"--for", "starts a wait for", func(i input) input { i.s["for"] = "condition=Ready"; return i }},
		{"--timeout", "starts a wait for", func(i input) input { i.s["timeout"] = "5m"; return i }},
	} {
		t.Run(tt.flag, func(t *testing.T) {
			t.Parallel()
			c := &namedClient{items: []unstructured.Unstructured{podObj("a"), podObj("b")}}
			_, err := NewGet(k, &recFactory{client: c}).(runtime.ReadCommand).Execute(t.Context(), tt.in(podInput("a", "b")), nil)
			ce := asClierr(t, err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, "get pod: "+tt.flag+" "+tt.verb+" one pod; give one name, or run the command once for each name", ce.Message)
			assert.Equal(t, "rancher get pod --help", ce.Hint)
			assert.Empty(t, c.got)
		})
	}
}

// TestGetSeveralNamesRefusesAWaitOnAKindWithAnID asserts that the refusal of a
// wait with two ids says id, not name.
func TestGetSeveralNamesRefusesAWaitOnAKindWithAnID(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "user")
	c := &namedClient{}
	in := input{args: []string{"u-1", "u-2"}, b: map[string]bool{"wait": true}, isSet: map[string]bool{"wait": true}}
	_, err := NewGet(k, &recFactory{client: c}).(runtime.ReadCommand).Execute(t.Context(), in, nil)
	ce := asClierr(t, err)
	assert.Equal(t, "get user: --wait waits for one user; give one id, or run the command once for each id", ce.Message)
	assert.Empty(t, c.got)
}

// TestGetSeveralNamesAFailureOfRoutingIsTheOnlyErrorShown asserts that a
// failure of routing the get, here a cluster id or name that no cluster has
// (NOT_FOUND, like a missing name), is returned as a get of one name returns
// it: not counted as missing names, and with no read of any name.
func TestGetSeveralNamesAFailureOfRoutingIsTheOnlyErrorShown(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "pod")
	noCluster := clierr.New(clierr.CodeNotFound, "no cluster has the id or name \"nope\"")
	in := func(names ...string) input {
		i := podInput(names...)
		i.s["cluster"] = "nope"
		return i
	}
	newFactory := func() (*recFactory, *namedClient) {
		c := &namedClient{items: []unstructured.Unstructured{podObj("a"), podObj("b")}}
		return &recFactory{client: c, resolveErr: map[string]error{"nope": noCluster}}, c
	}
	f, _ := newFactory()
	_, want := NewGet(k, f).(runtime.ReadCommand).Execute(t.Context(), in("a"), nil)
	require.Equal(t, noCluster, want)

	f, c := newFactory()
	_, err := NewGet(k, f).(runtime.ReadCommand).Execute(t.Context(), in("a", "b"), nil)
	assert.Equal(t, want, err)
	assert.Empty(t, c.got)
}

// TestGetSeveralProjectsReadsTheIDAfterEachColon asserts that each name of a
// get of several projects typed as <cluster id>:<project id> is read by the
// id after the colon, in the order typed.
func TestGetSeveralProjectsReadsTheIDAfterEachColon(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "project")
	c := &namedClient{items: []unstructured.Unstructured{projectObj("p-1", "web", "c-x"), projectObj("p-2", "api", "c-x")}}
	f := &projectListerFactory{client: c, projects: []engine.ProjectRef{{ID: "p-1", DisplayName: "web"}, {ID: "p-2", DisplayName: "api"}}}
	res := execGet(t, NewGet(k, f), input{args: []string{"c-x:p-2", "c-x:p-1"}, s: map[string]string{"cluster": "c-x"}})
	assert.Equal(t, []string{"p-2", "p-1"}, dataNames(t, res))
	assert.Equal(t, []string{"c-x/p-2", "c-x/p-1"}, c.got)
}

// handleClient reads the objects it has by name, returns the NOT_FOUND error
// that kinds.NotFoundCurated builds for any other name, and lists the objects
// for the lookup by another field after a name is not found.
type handleClient struct {
	lookupClient
	kind kinds.Kind
}

func (c *handleClient) Get(_ context.Context, _ schema.GroupVersionResource, _, name string) (*unstructured.Unstructured, error) {
	for i := range c.objects {
		if c.objects[i].GetName() == name {
			return &c.objects[i], nil
		}
	}
	return nil, kinds.NotFoundCurated(c.kind, name, "")
}

// TestGetSeveralNamesOneMissingNameGetsTheLookupOfThatName asserts that one
// missing name of a kind whose objects can also be found by another field (its
// Handle) fails the command with the error, candidates and hint a get of that
// name alone gives, from one lookup; with two or more missing names no lookup
// runs.
func TestGetSeveralNamesOneMissingNameGetsTheLookupOfThatName(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "user")
	objects := []unstructured.Unstructured{handleUserObj("u-1", "alice", "Alice A"), handleUserObj("u-2", "bob", "Bob")}
	newClient := func() *handleClient {
		c := &handleClient{kind: k}
		c.objects = objects
		return c
	}
	_, alone := NewGet(k, &recFactory{client: newClient()}).(runtime.ReadCommand).Execute(t.Context(), input{args: []string{"alice"}}, nil)
	want := asClierr(t, alone)
	require.Equal(t, []clierr.Candidate{{ID: "u-1", Name: "Alice A"}}, want.Candidates)

	c := newClient()
	res, err := NewGet(k, &recFactory{client: c}).(runtime.ReadCommand).Execute(t.Context(), input{args: []string{"u-2", "alice"}}, nil)
	got := asClierr(t, err)
	assert.Equal(t, want.Message, got.Message)
	assert.Equal(t, want.Hint, got.Hint)
	assert.Equal(t, want.Candidates, got.Candidates)
	assert.Nil(t, res.Data)
	assert.Equal(t, 1, c.lists, "one lookup")

	c = newClient()
	_, err = NewGet(k, &recFactory{client: c}).(runtime.ReadCommand).Execute(t.Context(), input{args: []string{"alice", "u-2", "carol", "dave"}}, nil)
	got = asClierr(t, err)
	assert.Equal(t, "3 of the 4 users you named were not found: 'alice', 'carol', 'dave'", got.Message)
	assert.Empty(t, got.Candidates)
	assert.Zero(t, c.lists, "no lookup runs for several missing names")
}

// TestGetSeveralProjectsRefusedReadGetsTheLookupOfThatName asserts that when
// the read of one of several project names is refused (RBAC: a project member
// may read a project by its id only), the error is the one a get of that name
// alone gives, with the candidates and the hint the lookup by display name
// adds.
func TestGetSeveralProjectsRefusedReadGetsTheLookupOfThatName(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "project")
	refused := clierr.New(clierr.CodeRBAC, "projects.management.cattle.io \"web\" is forbidden")
	run := func(names ...string) error {
		c := &namedClient{items: []unstructured.Unstructured{projectObj("p-2", "api", "c-x")}, errs: map[string]error{"web": refused}}
		f := &projectListerFactory{client: c, projects: []engine.ProjectRef{{ID: "p-1", DisplayName: "web"}, {ID: "p-2", DisplayName: "api"}}}
		_, err := NewGet(k, f).(runtime.ReadCommand).Execute(t.Context(), input{args: names, s: map[string]string{"cluster": "c-x"}}, nil)
		return err
	}
	want := asClierr(t, run("web"))
	require.Equal(t, clierr.CodeRBAC, want.Code)
	require.Equal(t, []clierr.Candidate{{ID: "p-1", Name: "web"}}, want.Candidates)
	require.NotEmpty(t, want.Hint)

	got := asClierr(t, run("p-2", "web"))
	assert.Equal(t, want.Code, got.Code)
	assert.Equal(t, want.Message, got.Message)
	assert.Equal(t, want.Hint, got.Hint)
	assert.Equal(t, want.Candidates, got.Candidates)
}

// TestGetSeveralNamesRefusesTwoNamesOfOneObject asserts that two typed names
// that resolve to one object are refused as one name given twice, naming both
// as typed: a project given as <cluster id>:<project id> and as the project
// id, and a cluster given by its display name and by its id.
func TestGetSeveralNamesRefusesTwoNamesOfOneObject(t *testing.T) {
	t.Parallel()
	t.Run("project", func(t *testing.T) {
		t.Parallel()
		k := mustKind(t, "project")
		c := &namedClient{items: []unstructured.Unstructured{projectObj("p-1", "web", "c-x")}}
		f := &projectListerFactory{client: c, projects: []engine.ProjectRef{{ID: "p-1", DisplayName: "web"}}}
		_, err := NewGet(k, f).(runtime.ReadCommand).Execute(t.Context(), input{args: []string{"c-x:p-1", "p-1"}, s: map[string]string{"cluster": "c-x"}}, nil)
		ce := asClierr(t, err)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.Equal(t, "get project: 'c-x:p-1' and 'p-1' name the same project; give each project once", ce.Message)
		assert.Equal(t, "rancher get project --help", ce.Hint)
	})
	t.Run("cluster", func(t *testing.T) {
		t.Parallel()
		k := mustKind(t, "cluster")
		c := &namedClient{items: []unstructured.Unstructured{clusterObj("c-aaa11", "prod", "active")}}
		f := &recFactory{client: c, resolve: map[string]string{"prod": "c-aaa11"}}
		_, err := NewGet(k, f).(runtime.ReadCommand).Execute(t.Context(), input{args: []string{"prod", "c-aaa11"}, s: map[string]string{"cluster": "local"}}, nil)
		ce := asClierr(t, err)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.Equal(t, "get cluster: 'prod' and 'c-aaa11' name the same cluster; give each cluster once", ce.Message)
		assert.Equal(t, []string{"/c-aaa11"}, c.got, "the first name is read once")
	})
}

// TestGetSeveralNamesJoinsTheServerTables asserts that a kind that prints the
// cluster's own table prints one table with a row per name, in the order
// typed.
func TestGetSeveralNamesJoinsTheServerTables(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "namespace")
	require.True(t, k.ServerTable)
	c := &namedClient{items: []unstructured.Unstructured{podObj("a"), podObj("b")}}
	in := textTableInput{input{args: []string{"b", "a"}, s: map[string]string{"cluster": "c1"}}}
	res, err := NewGet(k, &recFactory{client: c}).(runtime.ReadCommand).Execute(t.Context(), in, nil)
	require.NoError(t, err)
	assert.Equal(t, "NamespaceList", res.Kind)
	tab, ok := res.Data.(interface{ Rows() [][]string })
	require.True(t, ok)
	rows := tab.Rows()
	require.Len(t, rows, 2)
	assert.Equal(t, "b", rows[0][0])
	assert.Equal(t, "a", rows[1][0])
}

// TestMergeTableAnswers asserts that tables with the same columns are joined
// row by row, and that TableAnswers with different columns, or without a
// table, give the objects of every one and no table.
func TestMergeTableAnswers(t *testing.T) {
	t.Parallel()
	cols := []metav1.TableColumnDefinition{{Name: "Name", Type: "string"}}
	row := func(name string) metav1.TableRow {
		return metav1.TableRow{Cells: []any{name}, Object: kruntimeRaw(name)}
	}
	a := engine.TableAnswer{Table: &metav1.Table{ColumnDefinitions: cols, Rows: []metav1.TableRow{row("a")}}}
	b := engine.TableAnswer{Table: &metav1.Table{ColumnDefinitions: cols, Rows: []metav1.TableRow{row("b")}}}
	got := mergeTableAnswers([]engine.TableAnswer{a, b})
	require.NotNil(t, got.Table)
	require.Len(t, got.Table.Rows, 2)
	assert.Equal(t, "a", got.Table.Rows[0].Cells[0])
	assert.Equal(t, "b", got.Table.Rows[1].Cells[0])
	assert.Len(t, a.Table.Rows, 1, "the first TableAnswer is not changed")

	other := engine.TableAnswer{Table: &metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{{Name: "Name", Type: "string"}, {Name: "Age", Type: "string"}}, Rows: []metav1.TableRow{row("c")}}}
	items := engine.TableAnswer{Items: []unstructured.Unstructured{podObj("d")}}
	got = mergeTableAnswers([]engine.TableAnswer{a, other, items})
	assert.Nil(t, got.Table)
	names := make([]string, len(got.Items))
	for i := range got.Items {
		names[i] = got.Items[i].GetName()
	}
	assert.Equal(t, []string{"a", "c", "d"}, names)
}
