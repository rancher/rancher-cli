package token

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadTokenSaysWhatTheResponseShowsAboutTheRecordedUID asserts the result
// of a read of a token by name for each response, including a read of a record
// with no uid: a response that shows a token is never reported as another
// token or as the recorded one.
func TestReadTokenSaysWhatTheResponseShowsAboutTheRecordedUID(t *testing.T) {
	t.Parallel()
	const uid = "00000000-0000-4000-8000-0000000000cc"
	const response = `{"metadata":{"name":"t-1","uid":"00000000-0000-4000-8000-0000000000cc"}}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
		recUID string
		want   clierr.TokenRead
	}{
		{"no token of the name", http.StatusNotFound, "", uid, clierr.TokenReadGone},
		{"the recorded uid", http.StatusOK, response, uid, clierr.TokenReadSameUID},
		{"a different uid", http.StatusOK, response, "00000000-0000-4000-8000-0000000000dd", clierr.TokenReadOtherUID},
		{"a token and no recorded uid", http.StatusOK, response, "", clierr.TokenReadNoUID},
		{"a response with no uid", http.StatusOK, `{"metadata":{"name":"t-1"}}`, uid, clierr.TokenReadFailed},
		{"a response with no uid and no recorded uid", http.StatusOK, `{"metadata":{"name":"t-1"}}`, "", clierr.TokenReadFailed},
		{"a server error", http.StatusInternalServerError, "", uid, clierr.TokenReadFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, ExtTokensPath+"/t-1", r.URL.Path)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			read, _ := readToken(t.Context(), srv.Client(), srv.URL, TokenRef{Kind: TokenKindExt, Name: "t-1", UID: tc.recUID}, "ext/t-2:s")
			require.Equal(t, tc.want, read)
		})
	}
}
