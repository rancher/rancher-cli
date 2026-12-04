package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// sourceRows is a record and a store policy for each value of
// CredentialSources that CredentialSourceOf gives, with the value expected.
// A value of the list with no row fails
// TestEveryCredentialSourceHasARow, unless sourcesTheRecordCannotGive
// names it.
var sourceRows = []struct {
	name   string
	s      Server
	policy string
	want   CredentialSource
}{
	{"a recorded login", Server{Provenance: clierr.ProvenanceDerived, TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t"}}, "keychain", CredentialStored},
	{"a pasted token", Server{Provenance: clierr.ProvenanceUserSupplied}, "file", CredentialStored},
	{"a credential helper", Server{Provenance: clierr.ProvenanceUserSupplied}, "exec:fake", CredentialHelper},
	{"a logged-out profile", Server{Provenance: clierr.ProvenanceDerived, LoggedOutAt: "2026-01-01T00:00:00Z"}, "keychain", CredentialNone},
	{"a profile logged out under a helper", Server{LoggedOutAt: "2026-01-01T00:00:00Z"}, "exec:fake", CredentialNone},
	{"no recorded login", Server{}, "keychain", CredentialNone},
}

// sourcesTheRecordCannotGive are the values of CredentialSources no record
// gives, with the reason.
var sourcesTheRecordCannotGive = map[CredentialSource]string{
	CredentialFromToken: "the list reads no credential; only a run with RANCHER_CLI_TOKEN set gives it",
}

// TestEveryCredentialSourceHasARow asserts each row of sourceRows and that
// every value of CredentialSources has a row or a reason it has none.
func TestEveryCredentialSourceHasARow(t *testing.T) {
	t.Parallel()
	covered := map[CredentialSource]bool{}
	for _, row := range sourceRows {
		got, helper := CredentialSourceOf(row.s, row.policy)
		assert.Equal(t, row.want, got, row.name)
		assert.Contains(t, CredentialSources, got, row.name)
		assert.Equal(t, row.want == CredentialHelper, helper != "", row.name)
		covered[got] = true
	}
	for _, v := range CredentialSources {
		_, reason := sourcesTheRecordCannotGive[v]
		assert.True(t, covered[v] || reason, "%s has no row in sourceRows and no reason in sourcesTheRecordCannotGive", v)
		assert.False(t, covered[v] && reason, "%s has a row and a reason", v)
	}
}

// TestCredentialSourcesListsEveryConstant asserts that CredentialSources
// lists every constant of type CredentialSource the package declares, each
// once, and nothing else: a constant left out of the list would be a source
// no test closes over.
func TestCredentialSourcesListsEveryConstant(t *testing.T) {
	t.Parallel()
	var declared []string
	for _, block := range constBlocksOfType(t, "CredentialSource") {
		declared = append(declared, block...)
	}
	var listed []string
	f, err := parser.ParseFile(token.NewFileSet(), "profilereport.go", nil, parser.SkipObjectResolution)
	require.NoError(t, err)
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "CredentialSources" {
			return true
		}
		require.Len(t, vs.Values, 1)
		lit, ok := vs.Values[0].(*ast.CompositeLit)
		require.True(t, ok, "CredentialSources is a slice literal")
		for _, el := range lit.Elts {
			id, ok := el.(*ast.Ident)
			require.True(t, ok, "every element of CredentialSources names a constant")
			listed = append(listed, id.Name)
		}
		return false
	})
	require.NotEmpty(t, listed, "CredentialSources is declared in profilereport.go")
	assert.Len(t, CredentialSources, len(listed))
	assert.ElementsMatch(t, declared, listed, "every constant of type CredentialSource is in CredentialSources, once")
}

// sourceFields are the fields of Server that change the source of a record,
// with the policy under which each does; every other field must not.
var sourceFields = map[string]string{"Provenance": "keychain", "TokenRef": "keychain", "LoggedOutAt": "exec:fake"}

// TestOnlyTheListedFieldsDecideTheCredentialSource asserts, for every
// field of Server set on an empty record, that the source changes for the
// fields of sourceFields and for no other: a field added to the record
// that changes the source fails until it has a row.
func TestOnlyTheListedFieldsDecideTheCredentialSource(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[Server]()
	var seen []string
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		for _, policy := range []string{"keychain", "exec:fake"} {
			var s Server
			v := reflect.ValueOf(&s).Elem().Field(i)
			setNonZero(t, v)
			base, _ := CredentialSourceOf(Server{}, policy)
			got, _ := CredentialSourceOf(s, policy)
			if got != base {
				seen = append(seen, f.Name+"@"+policy)
			}
		}
	}
	var want []string
	for name, policy := range sourceFields {
		want = append(want, name+"@"+policy)
	}
	slices.Sort(want)
	slices.Sort(seen)
	assert.Equal(t, want, seen)
}

// setNonZero sets v to a value that is not its zero value.
func setNonZero(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	case reflect.Struct:
		require.Positive(t, v.NumField())
		setNonZero(t, v.Field(0))
	default:
		require.Failf(t, "unhandled kind", "%s", v.Kind())
	}
}
