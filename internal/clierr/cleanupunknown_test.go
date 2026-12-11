package clierr

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestAFateLineSaysACleanupResultIsUnknown asserts the text line of a token
// whose delete has an unknown result says so with the error of the request,
// as the line of a failed delete gives its error, and that the line of a
// failed delete is unchanged.
func TestAFateLineSaysACleanupResultIsUnknown(t *testing.T) {
	t.Parallel()
	ref := &TokenRef{Kind: TokenKindExt, Name: "token-a"}
	unknown := &TokenFate{Outcome: CreateKnown, Ref: ref, Cleanup: &RevokeOutcome{Result: ResultUnknown, Error: "502 Bad Gateway"}}
	assert.Equal(t, "derived token ext/token-a: known; cleanup result unknown: 502 Bad Gateway", fateLine(LabelPart("derived token"), unknown).String())
	failed := &TokenFate{Outcome: CreateKnown, Ref: ref, Cleanup: &RevokeOutcome{Result: ResultFailed, Error: "403 Forbidden"}}
	assert.Equal(t, "derived token ext/token-a: known; cleanup failed: 403 Forbidden", fateLine(LabelPart("derived token"), failed).String())
}
