package token

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// sentRequest is what a server saw of one request.
type sentRequest struct {
	method, path, contentType, auth string
	body                            []byte
}

// sentRequestLog is a server that responds to every request with 200 and keeps
// what it received.
type sentRequestLog struct {
	mu   sync.Mutex
	seen []sentRequest
}

func (l *sentRequestLog) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		l.mu.Lock()
		l.seen = append(l.seen, sentRequest{method: r.Method, path: r.URL.Path, contentType: r.Header.Get("Content-Type"), auth: r.Header.Get("Authorization"), body: body})
		l.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
}

func (l *sentRequestLog) requests() []sentRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]sentRequest(nil), l.seen...)
}

// TestRevokeTokenIsBoundByItsOwnBearerOrItsUID asserts the rule of
// revokeToken for each kind: a delete with the token's own bearer carries no
// body (a v3 token goes through the logout first); a delete with another
// token's bearer, which includes a v3-shaped bearer of the same name for an
// ext token, is a DELETE whose body, decoded as the API server decodes it,
// has the recorded uid as a precondition and the Background propagation
// policy, with the JSON content type; a token with no recorded uid is never
// deleted with another token's bearer and no request is sent, and neither is
// a v3 token, whatever its recorded uid.
func TestRevokeTokenIsBoundByItsOwnBearerOrItsUID(t *testing.T) {
	t.Parallel()
	const uid = "00000000-0000-4000-8000-0000000000aa"
	for _, tc := range []struct {
		name       string
		ref        TokenRef
		bearer     string
		wantResult RevokeResult
		// wantPath is the path of the one request; empty means none.
		wantPath, wantMethod string
		wantUID              bool
	}{
		{"an ext token with its own bearer", TokenRef{Kind: TokenKindExt, Name: "t-1", UID: uid}, "ext/t-1:s", ResultRevoked, ExtTokensPath + "/t-1", http.MethodDelete, false},
		{"an ext token with its own bearer and no uid", TokenRef{Kind: TokenKindExt, Name: "t-1"}, "ext/t-1:s", ResultRevoked, ExtTokensPath + "/t-1", http.MethodDelete, false},
		{"an ext token with another bearer and its uid", TokenRef{Kind: TokenKindExt, Name: "t-1", UID: uid}, "ext/t-2:s", ResultRevoked, ExtTokensPath + "/t-1", http.MethodDelete, true},
		{"an ext token with another bearer and no uid", TokenRef{Kind: TokenKindExt, Name: "t-1"}, "ext/t-2:s", ResultNotAttempted, "", "", false},
		{"an ext token with a v3-shaped bearer of its name and its uid", TokenRef{Kind: TokenKindExt, Name: "t-1", UID: uid}, "t-1:s", ResultRevoked, ExtTokensPath + "/t-1", http.MethodDelete, true},
		{"an ext token with a v3-shaped bearer of its name and no uid", TokenRef{Kind: TokenKindExt, Name: "t-1"}, "t-1:s", ResultNotAttempted, "", "", false},
		{"a v3 token with its own bearer", TokenRef{Kind: TokenKindV3, Name: "t-1"}, "t-1:s", ResultRevoked, LogoutPath, http.MethodPost, false},
		{"a v3 token with another bearer", TokenRef{Kind: TokenKindV3, Name: "t-1"}, "t-2:s", ResultNotAttempted, "", "", false},
		{"a v3 token with another bearer and a uid", TokenRef{Kind: TokenKindV3, Name: "t-1", UID: uid}, "t-2:s", ResultNotAttempted, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := &sentRequestLog{}
			srv := httptest.NewServer(log.handler())
			t.Cleanup(srv.Close)
			out := revokeToken(t.Context(), srv.Client(), srv.URL, tc.ref, tc.bearer)
			assert.Equal(t, tc.wantResult, out.Result)
			got := log.requests()
			if tc.wantPath == "" {
				assert.Empty(t, got, "no request is sent")
				want := errNoUID
				if tc.ref.UID != "" {
					want = errV3OtherBearer
				}
				assert.Equal(t, want, out.Error)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, tc.wantMethod, got[0].method)
			assert.Equal(t, tc.wantPath, got[0].path)
			assert.Equal(t, "Bearer "+tc.bearer, got[0].auth)
			if !tc.wantUID {
				assert.Empty(t, got[0].body, "a delete with the token's own bearer has no body")
				return
			}
			assert.Equal(t, "application/json", got[0].contentType)
			var opts metav1.DeleteOptions
			require.NoError(t, json.Unmarshal(got[0].body, &opts))
			assert.Equal(t, "DeleteOptions", opts.Kind)
			assert.Equal(t, "v1", opts.APIVersion)
			require.NotNil(t, opts.Preconditions)
			require.NotNil(t, opts.Preconditions.UID)
			assert.Equal(t, uid, string(*opts.Preconditions.UID))
			assert.Nil(t, opts.Preconditions.ResourceVersion)
			require.NotNil(t, opts.PropagationPolicy)
			assert.Equal(t, metav1.DeletePropagationBackground, *opts.PropagationPolicy)
		})
	}
}

// TestClassifyCreateReadsTheUIDOfAnExtToken asserts the create classifier
// records metadata.uid of an ext create response in the token's ref, and
// records none for a v3 response, which has no uid. A classifier that stops
// reading the uid fails it.
func TestClassifyCreateReadsTheUIDOfAnExtToken(t *testing.T) {
	t.Parallel()
	ext := []byte(`{"apiVersion":"ext.cattle.io/v1","kind":"Token","metadata":{"name":"t-1","uid":"00000000-0000-4000-8000-0000000000bb","resourceVersion":"1"},"status":{"bearerToken":"ext/t-1:s","expiresAt":"2030-01-01T00:00:00Z"}}`)
	kind, ok := LoginResponseShape(ext)
	require.True(t, ok)
	r := classifyCreate(&http.Response{StatusCode: 201}, ext, nil, true, "t", false, kind)
	require.NotNil(t, r.Ref)
	assert.Equal(t, TokenRef{Kind: TokenKindExt, Name: "t-1", UID: "00000000-0000-4000-8000-0000000000bb"}, *r.Ref)

	noUID := []byte(`{"apiVersion":"ext.cattle.io/v1","kind":"Token","metadata":{"name":"t-1","resourceVersion":"1"},"status":{"bearerToken":"ext/t-1:s","expiresAt":"2030-01-01T00:00:00Z"}}`)
	r = classifyCreate(&http.Response{StatusCode: 201}, noUID, nil, true, "t", false, kind)
	require.NotNil(t, r.Ref)
	assert.Empty(t, r.Ref.UID, "a response with no uid records none")

	v3 := []byte(`{"token":"token-x:k","id":"token-x","uuid":"1c1ca3e8-0000-4000-8000-000000000001","expiresAt":"2030-01-01T00:00:00Z"}`)
	r = classifyCreate(&http.Response{StatusCode: 201}, v3, nil, true, "t", true, TokenKindV3)
	require.NotNil(t, r.Ref)
	assert.Equal(t, TokenRef{Kind: TokenKindV3, Name: "token-x"}, *r.Ref, "a v3 token has no uid in its ref")
}
