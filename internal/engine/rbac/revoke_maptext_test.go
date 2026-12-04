package rbac

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/remedytest"
)

// revokeFields classifies every text field of RevokePartialFailure: the
// failed delete's message, in Failed and in Objects, is the text of the error
// it failed with and can have a remedy command in it; the binding names and
// roles are the server's; the kind, outcome and code are the CLI's own words.
var revokeFields = remedytest.FieldLists{
	Remedy: []string{"Failed.Message", "Objects[].Message"},
	Server: []string{"Deleted[]", "Failed.Name", "Unattempted[]", "Objects[].Name", "Objects[].Role"},
	Other:  []string{"Failed.Code", "Objects[].Kind", "Objects[].Outcome", "Objects[].Code"},
}

// TestRevokePartialFailureTextFieldsAreAllClassified asserts every text
// field of the type is in exactly one of the three lists.
func TestRevokePartialFailureTextFieldsAreAllClassified(t *testing.T) {
	t.Parallel()
	remedytest.AssertEveryFieldClassified(t, reflect.TypeFor[RevokePartialFailure](), revokeFields)
}

// TestRevokePartialFailureMapTextMapsOnlyTheMessage asserts MapText
// rewrites the message of the failed delete and the message in Objects, each
// of which can have a remedy command in it, and no other field the lists name.
func TestRevokePartialFailureMapTextMapsOnlyTheMessage(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[RevokePartialFailure]()
	planted := remedytest.PlantMarked(t, typ).Interface().(RevokePartialFailure)
	const prefix = " --config '/d'"
	got, ok := planted.MapText(func(s string) string { return clierr.ExpandRemedies(s, prefix) }).(RevokePartialFailure)
	require.True(t, ok)
	remedytest.AssertMappedAsListed(t, planted, got, revokeFields, revokeFields.Remedy, prefix)
	assert.Contains(t, planted.Failed.Message, clierr.RemedyMarker, "the original is untouched")
}
