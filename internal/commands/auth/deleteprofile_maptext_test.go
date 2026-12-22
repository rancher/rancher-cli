package auth

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/remedytest"
)

// deleteProfileFailureFields classifies every text field of
// DeleteProfileFailure: the error message of a certificate failure and the
// recovery commands have remedy commands in them; the server names, token names,
// entries, owner, cache keys and certificate facts come from the server or
// the user; the rest is the CLI's own wording and has no command.
var deleteProfileFailureFields = remedytest.FieldLists{
	Remedy: []string{"NotRevoked[].Error", "NotRevoked[].Recovery[]", "NotRevoked[].AfterRecovery"},
	Server: []string{
		"LeftCache[]", "Revoked[].Ref.Name", "Revoked[].Ref.UID", "Revoked[].Server",
		"NotRevoked[].Ref.Name", "NotRevoked[].Ref.UID", "NotRevoked[].Server", "NotRevoked[].Entry", "NotRevoked[].LoginAs",
		"NotRevoked[].Certificate.Fingerprint", "NotRevoked[].Certificate.Subject", "NotRevoked[].Certificate.Issuer",
		"NotRevoked[].Certificate.NotBefore", "NotRevoked[].Certificate.NotAfter",
	},
	Other: []string{
		"Revoked[].Ref.Kind", "Revoked[].Source",
		"NotRevoked[].Ref.Kind", "NotRevoked[].Source", "NotRevoked[].Reason", "NotRevoked[].Code",
		"NotRevoked[].Retry", "NotRevoked[].Certificate.Kind",
	},
}

// TestDeleteProfileFailureTextFieldsAreAllClassified asserts every text field
// of the payload is in exactly one of the three lists.
func TestDeleteProfileFailureTextFieldsAreAllClassified(t *testing.T) {
	t.Parallel()
	remedytest.AssertEveryFieldClassified(t, reflect.TypeFor[DeleteProfileFailure](), deleteProfileFailureFields)
}

// TestDeleteProfileFailureMapTextMapsOnlyTheRemedyFields asserts MapText
// rewrites the error message and recovery commands of every token that may
// still be live, and no other field, and leaves the original untouched.
func TestDeleteProfileFailureMapTextMapsOnlyTheRemedyFields(t *testing.T) {
	t.Parallel()
	planted := remedytest.PlantMarked(t, reflect.TypeFor[DeleteProfileFailure]()).Interface().(DeleteProfileFailure)
	const prefix = " --config '/d'"
	got, ok := planted.MapText(func(s string) string { return clierr.ExpandRemedies(s, prefix) }).(DeleteProfileFailure)
	require.True(t, ok)
	remedytest.AssertMappedAsListed(t, planted, got, deleteProfileFailureFields, deleteProfileFailureFields.Remedy, prefix)
	assert.Contains(t, planted.NotRevoked[0].Recovery[0], clierr.RemedyMarker, "the original is untouched")
}

// TestDeleteProfileFailureMapCommandsMapsTheRecovery asserts MapCommands
// rewrites each recovery command and leaves the error message as it is.
func TestDeleteProfileFailureMapCommandsMapsTheRecovery(t *testing.T) {
	t.Parallel()
	planted := remedytest.PlantMarked(t, reflect.TypeFor[DeleteProfileFailure]()).Interface().(DeleteProfileFailure)
	const prefix = " --config '/d'"
	got, ok := planted.MapCommands(func(s string) string { return clierr.ExpandRemedies(s, prefix) }).(DeleteProfileFailure)
	require.True(t, ok)
	remedytest.AssertMappedAsListed(t, planted, got, deleteProfileFailureFields, []string{"NotRevoked[].Recovery[]"}, prefix)
}
