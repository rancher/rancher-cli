package token

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReferenceListsEveryFieldOfANotRevokedToken asserts the shape that
// REFERENCE.md gives for the items of notRevoked lists every json field of
// NotRevokedToken, and that it says what afterRecovery has.
func TestReferenceListsEveryFieldOfANotRevokedToken(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "..", "REFERENCE.md"))
	require.NoError(t, err)
	doc := strings.Join(strings.Fields(string(b)), " ")
	_, rest, ok := strings.Cut(doc, "- `notRevoked`: `{")
	require.True(t, ok, "REFERENCE.md has no shape for the items of notRevoked")
	shape, _, ok := strings.Cut(rest, "}`")
	require.True(t, ok)
	fields := strings.Split(shape, ", ")
	typ := reflect.TypeFor[NotRevokedToken]()
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		assert.Truef(t, slicesHasField(fields, name), "the shape of notRevoked in REFERENCE.md has no field %s", name)
	}
	assert.Contains(t, doc, "`afterRecovery` is the sentence after the last command of `recovery` for an ext token")
}

// slicesHasField reports whether a field list has the field name, with or
// without the question mark that marks an optional field.
func slicesHasField(fields []string, name string) bool {
	for _, f := range fields {
		if strings.TrimSuffix(strings.TrimSpace(f), "?") == name {
			return true
		}
	}
	return false
}

// TestReferenceGivesTheDescriptionConditionForAHostThatCannotBePrinted asserts
// REFERENCE.md says what the read's description must show for a token with no
// uid, for a machine name that can be printed and for one that cannot.
func TestReferenceGivesTheDescriptionConditionForAHostThatCannotBePrinted(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "..", "REFERENCE.md"))
	require.NoError(t, err)
	doc := strings.Join(strings.Fields(string(b)), " ")
	assert.Contains(t, doc, "the condition on the description is only that it starts with `cli.rancher.io login @ `")
}
