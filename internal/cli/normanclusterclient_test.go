package cli

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// normanClusterServer records every request the Norman cluster client sends
// and responds to each with its answer function.
type normanClusterServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	reqs   []nodeActionRequest
	answer func(w http.ResponseWriter, r *http.Request)
}

func newNormanClusterServer(t *testing.T, answer func(w http.ResponseWriter, r *http.Request)) *normanClusterServer {
	t.Helper()
	s := &normanClusterServer{answer: answer}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.reqs = append(s.reqs, nodeActionRequest{
			method: r.Method, escapedPath: r.URL.EscapedPath(), query: r.URL.RawQuery,
			authorized: r.Header.Get("Authorization"), accept: r.Header.Get("Accept"), contentType: r.Header.Get("Content-Type"), body: string(body),
		})
		s.mu.Unlock()
		s.answer(w, r)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *normanClusterServer) client() *normanClusterClient {
	return &normanClusterClient{base: s.srv.URL, token: "tok", hc: s.srv.Client()}
}

func (s *normanClusterServer) received() []nodeActionRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]nodeActionRequest(nil), s.reqs...)
}

// normanTestBody is a body with a strategy change and the annotations.
func normanTestBody() engine.NormanClusterBody {
	return engine.NormanClusterBody{
		Name: "Edge", ConfigKey: "k3sConfig",
		Changes:     map[string]any{"k3supgradeStrategy": map[string]any{"workerConcurrency": int64(2)}},
		Annotations: map[string]string{"rancher.io/imported-cluster-version-management": "system-default", "example.io/team": "edge"},
	}
}

// TestNormanClusterClient asserts the request of the Norman cluster client: one
// PUT of /v3/clusters/<id>, the id escaped as one path segment, with the
// bearer, a JSON body of the name, the config key and the annotations, Accept
// and Content-Type application/json, and no query: no dryRun, no _replace, no
// field manager. A 2xx is no error; a 500, a 502 and a 504, and an error once
// the request was written, are an unknown outcome; a 503 and every other
// refusal carry the status table's error and the request; a request that was
// not written is no unknown outcome. Nothing is sent twice.
func TestNormanClusterClient(t *testing.T) {
	t.Parallel()
	t.Run("the PUT", func(t *testing.T) {
		t.Parallel()
		s := newNormanClusterServer(t, answerWith(200, `{"id":"c-m-1"}`))
		require.NoError(t, s.client().UpdateCluster(t.Context(), "c-m-1", normanTestBody()))
		reqs := s.received()
		require.Len(t, reqs, 1)
		body := reqs[0].body
		reqs[0].body = ""
		assert.Equal(t, nodeActionRequest{method: "PUT", escapedPath: "/v3/clusters/c-m-1", authorized: "Bearer tok", accept: "application/json", contentType: "application/json"}, reqs[0])
		var doc map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &doc))
		assert.Equal(t, map[string]any{
			"name":        "Edge",
			"k3sConfig":   map[string]any{"k3supgradeStrategy": map[string]any{"workerConcurrency": float64(2)}},
			"annotations": map[string]any{"rancher.io/imported-cluster-version-management": "system-default", "example.io/team": "edge"},
		}, doc)
	})
	t.Run("a body with no annotations and no changes", func(t *testing.T) {
		t.Parallel()
		s := newNormanClusterServer(t, answerWith(200, `{}`))
		require.NoError(t, s.client().UpdateCluster(t.Context(), "c-m-1", engine.NormanClusterBody{Name: "Edge", ConfigKey: "rke2Config"}))
		var doc map[string]any
		require.NoError(t, json.Unmarshal([]byte(s.received()[0].body), &doc))
		assert.Equal(t, map[string]any{"name": "Edge"}, doc)
	})
	t.Run("the id is escaped as one path segment", func(t *testing.T) {
		t.Parallel()
		s := newNormanClusterServer(t, answerWith(200, `{}`))
		require.NoError(t, s.client().UpdateCluster(t.Context(), "c/m 1?dryRun=All", normanTestBody()))
		reqs := s.received()
		assert.Equal(t, "/v3/clusters/c%2Fm%201%3FdryRun=All", reqs[0].escapedPath)
		assert.Empty(t, reqs[0].query)
	})
	t.Run("one send on a 500, 502 and 504, an unknown outcome", func(t *testing.T) {
		t.Parallel()
		for _, status := range []int{500, 502, 504} {
			s := newNormanClusterServer(t, answerWith(status, `{"message":"boom"}`))
			err := s.client().UpdateCluster(t.Context(), "c-m-1", normanTestBody())
			var unknown *engine.ActionOutcomeUnknown
			require.ErrorAs(t, err, &unknown, status)
			got, ok := clierr.HTTPStatus(err)
			assert.True(t, ok)
			assert.Equal(t, status, got)
			assert.Len(t, s.received(), 1, "never retried")
		}
	})
	t.Run("an error after the request was written is an unknown outcome", func(t *testing.T) {
		t.Parallel()
		s := newNormanClusterServer(t, func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		})
		err := s.client().UpdateCluster(t.Context(), "c-m-1", normanTestBody())
		var unknown *engine.ActionOutcomeUnknown
		require.ErrorAs(t, err, &unknown)
		assert.Len(t, s.received(), 1)
	})
	t.Run("a request that was not written is no unknown outcome", func(t *testing.T) {
		t.Parallel()
		s := newNormanClusterServer(t, answerWith(200, `{}`))
		c := s.client()
		s.srv.Close()
		err := c.UpdateCluster(t.Context(), "c-m-1", normanTestBody())
		require.Error(t, err)
		_, isUnknown := errors.AsType[*engine.ActionOutcomeUnknown](err)
		assert.False(t, isUnknown, "nothing reached the server")
		require.ErrorContains(t, err, "PUT /v3/clusters/c-m-1 on the Rancher server: ")
	})
	t.Run("a refusal carries the status table's error and the request", func(t *testing.T) {
		t.Parallel()
		for status, code := range map[int]string{401: clierr.CodeAuth, 403: clierr.CodeRBAC, 404: clierr.CodeNotFound, 409: clierr.CodeConflict, 422: clierr.CodeValidation, 503: clierr.CodeGeneric} {
			s := newNormanClusterServer(t, answerWith(status, `{"type":"error","message":"refused"}`))
			err := s.client().UpdateCluster(t.Context(), "c-m-1", normanTestBody())
			var refused *engine.ActionRefused
			require.ErrorAs(t, err, &refused, status)
			assert.Equal(t, code, refused.Err.Code, status)
			require.NotNil(t, refused.Request)
			got, ok := clierr.HTTPStatus(err)
			assert.True(t, ok)
			assert.Equal(t, status, got)
			assert.Len(t, s.received(), 1)
		}
	})
}
