package engine

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hideSecret is the filter of these tests: it hides one value.
func hideSecret(s string) string { return strings.ReplaceAll(s, "s3cr3t-value", "<hidden>") }

// TestFilterErrorKeepsOutcomeUnknown asserts that an error whose result is
// unknown keeps OutcomeUnknown through FilterError and stays not retryable,
// with the value hidden in its message, and that any other error keeps its
// retry advice and gets no OutcomeUnknown.
func TestFilterErrorKeepsOutcomeUnknown(t *testing.T) {
	t.Parallel()
	read := clierr.NewCommand("get operations").FlagValue("--namespace", "web")
	lost := clierr.UnknownOutcome("the request for release 'web'", "the server responded with 500: bad s3cr3t-value", io.EOF, read)
	ce, ok := errors.AsType[*clierr.Error](FilterError(lost, hideSecret))
	require.True(t, ok)
	assert.True(t, ce.OutcomeUnknown)
	assert.False(t, ce.RetryableInOutput())
	assert.Equal(t, clierr.CodeGeneric, ce.Code)
	assert.Contains(t, ce.Message, "bad <hidden>")
	assert.NotContains(t, ce.Message, "s3cr3t-value")

	known, ok := errors.AsType[*clierr.Error](FilterError(clierr.Retryable(clierr.CodeGeneric, "busy s3cr3t-value"), hideSecret))
	require.True(t, ok)
	assert.False(t, known.OutcomeUnknown)
	assert.True(t, known.Retryable)
	assert.Equal(t, "busy <hidden>", known.Message)
}

// TestFilteredOutcomeHidesTheValuesOfAResponse asserts that FilteredOutcome
// rebuilds the error of a response from its body after the filter, with the
// status kept and the value hidden in the text clierr.OutcomeCause gives, and
// returns the error of a failure with no response as it is.
func TestFilteredOutcomeHidesTheValuesOfAResponse(t *testing.T) {
	t.Parallel()
	body := []byte(`{"type":"error","message":"bad s3cr3t-value here"}`)
	u := &ActionOutcomeUnknown{Err: clierr.ResponseError(http.MethodPut, http.StatusInternalServerError, body), Body: body}
	shown := FilteredOutcome(http.MethodPut, u, hideSecret)
	status, ok := clierr.HTTPStatus(shown)
	require.True(t, ok)
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.Equal(t, "the server responded with 500: bad <hidden> here", clierr.OutcomeCause(shown))
	assert.NotContains(t, shown.Error(), "s3cr3t-value")

	lost := &ActionOutcomeUnknown{Err: io.ErrUnexpectedEOF}
	assert.Equal(t, io.ErrUnexpectedEOF, FilteredOutcome(http.MethodPut, lost, hideSecret))
}
