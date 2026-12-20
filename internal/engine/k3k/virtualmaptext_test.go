package k3k

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/remedytest"
)

// virtualClusterObjectsFields classifies every text field of
// VirtualClusterObjects: an object's message is the text of the error its
// write failed with and can have a remedy command; the names are the
// server's; the kind, outcome and code are the CLI's own words.
var virtualClusterObjectsFields = remedytest.FieldLists{
	Remedy: []string{"Objects[].Message"},
	Server: []string{"Objects[].Name", "Objects[].Role"},
	Other:  []string{"Objects[].Kind", "Objects[].Outcome", "Objects[].Code"},
}

// virtualClusterDeleteFailureFields classifies every text field of
// VirtualClusterDeleteFailure: an object's message is the text of the error
// its delete failed with and can have a remedy command, as can the recovery
// of the committed details; the names are the server's; the kind, outcome
// and code are the CLI's own words.
var virtualClusterDeleteFailureFields = remedytest.FieldLists{
	Remedy: []string{"Objects[].Message", "CommittedContextDetails.Recovery"},
	Server: []string{"Objects[].Name", "Objects[].Role", "CommittedContextDetails.ResourceName", "CommittedContextDetails.SecretName"},
	Other:  []string{"Objects[].Kind", "Objects[].Outcome", "Objects[].Code", "CommittedContextDetails.ResourceKind"},
}

// TestVirtualClusterObjectsMapTextFieldsAreAllClassified asserts every text
// field of the type is in exactly one of the three lists.
func TestVirtualClusterObjectsMapTextFieldsAreAllClassified(t *testing.T) {
	t.Parallel()
	remedytest.AssertEveryFieldClassified(t, reflect.TypeFor[VirtualClusterObjects](), virtualClusterObjectsFields)
}

// TestVirtualClusterObjectsMapTextMapsOnlyTheMessages asserts MapText
// rewrites the message of every object, which can have a remedy command, and
// no other field the lists name.
func TestVirtualClusterObjectsMapTextMapsOnlyTheMessages(t *testing.T) {
	t.Parallel()
	planted := remedytest.PlantMarked(t, reflect.TypeFor[VirtualClusterObjects]()).Interface().(VirtualClusterObjects)
	const prefix = " --config '/d'"
	got, ok := planted.MapText(func(s string) string { return clierr.ExpandRemedies(s, prefix) }).(VirtualClusterObjects)
	require.True(t, ok)
	remedytest.AssertMappedAsListed(t, planted, got, virtualClusterObjectsFields, virtualClusterObjectsFields.Remedy, prefix)
	assert.Contains(t, planted.Objects[0].Message, clierr.RemedyMarker, "the original is untouched")
}

// TestVirtualClusterDeleteFailureMapTextFieldsAreAllClassified asserts every
// text field of the type is in exactly one of the three lists.
func TestVirtualClusterDeleteFailureMapTextFieldsAreAllClassified(t *testing.T) {
	t.Parallel()
	remedytest.AssertEveryFieldClassified(t, reflect.TypeFor[VirtualClusterDeleteFailure](), virtualClusterDeleteFailureFields)
}

// TestVirtualClusterDeleteFailureMapTextMapsOnlyTheMessages asserts MapText
// rewrites the message of every object and the recovery of the committed
// details, which can have a remedy command, and no other field the lists
// name.
func TestVirtualClusterDeleteFailureMapTextMapsOnlyTheMessages(t *testing.T) {
	t.Parallel()
	planted := remedytest.PlantMarked(t, reflect.TypeFor[VirtualClusterDeleteFailure]()).Interface().(VirtualClusterDeleteFailure)
	const prefix = " --config '/d'"
	got, ok := planted.MapText(func(s string) string { return clierr.ExpandRemedies(s, prefix) }).(VirtualClusterDeleteFailure)
	require.True(t, ok)
	remedytest.AssertMappedAsListed(t, planted, got, virtualClusterDeleteFailureFields, virtualClusterDeleteFailureFields.Remedy, prefix)
	assert.Contains(t, planted.Objects[0].Message, clierr.RemedyMarker, "the original is untouched")
	require.NotNil(t, planted.CommittedContextDetails)
	assert.Contains(t, planted.Recovery, clierr.RemedyMarker, "the original committed details are untouched")
	assert.NotSame(t, planted.CommittedContextDetails, got.CommittedContextDetails, "MapText maps a copy of the committed details")
}

// TestVirtualClusterDeleteFailureMapTextWithoutCommittedDetails asserts
// MapText keeps a nil committed pointer nil.
func TestVirtualClusterDeleteFailureMapTextWithoutCommittedDetails(t *testing.T) {
	t.Parallel()
	got, ok := VirtualClusterDeleteFailure{}.MapText(func(s string) string { return s + "!" }).(VirtualClusterDeleteFailure)
	require.True(t, ok)
	assert.Nil(t, got.CommittedContextDetails)
}
