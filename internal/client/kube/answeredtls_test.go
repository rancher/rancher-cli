package kube

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/config"
)

// stateRoundTripper answers every request with a response that carries state
// as its TLS state, or fails it with err.
type stateRoundTripper struct {
	state *tls.ConnectionState
	err   error
}

func (s stateRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, TLS: s.state}, nil
}

// TestLastAnsweredTLSFollowsTheLastRequest asserts that one record reads the
// TLS state of the last request of its call: a TLS response sets it, a
// following plain response clears it, a following failed request leaves none,
// and a TLS response after that sets it again.
func TestLastAnsweredTLSFollowsTheLastRequest(t *testing.T) {
	t.Parallel()
	first := &tls.ConnectionState{Version: tls.VersionTLS13, CurveID: tls.X25519MLKEM768}
	second := &tls.ConnectionState{Version: tls.VersionTLS12, CurveID: tls.X25519}
	ctx := WithAnswers(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://r.example/version", nil)
	require.NoError(t, err)

	steps := []struct {
		name string
		next stateRoundTripper
		want *tls.ConnectionState
	}{
		{"a TLS response", stateRoundTripper{state: first}, first},
		{"a plain response after it", stateRoundTripper{}, nil},
		{"a TLS response again", stateRoundTripper{state: first}, first},
		{"a failed request after it", stateRoundTripper{err: errors.New("refused")}, nil},
		{"another TLS response", stateRoundTripper{state: second}, second},
	}
	for _, step := range steps {
		_, _ = recordAnswered(step.next).RoundTrip(req)
		assert.Same(t, step.want, LastAnsweredTLS(ctx), step.name)
	}
}

// TestLastAnsweredTLSBelongsToItsRecord asserts that two records of one call
// do not share a state, and that a context with no record reads none and
// keeps none.
func TestLastAnsweredTLSBelongsToItsRecord(t *testing.T) {
	t.Parallel()
	state := &tls.ConnectionState{Version: tls.VersionTLS13}
	call := WithAnswers(t.Context())
	own := WithNewAnswers(call)
	req, err := http.NewRequestWithContext(own, http.MethodGet, "https://r.example/version", nil)
	require.NoError(t, err)
	_, err = recordAnswered(stateRoundTripper{state: state}).RoundTrip(req)
	require.NoError(t, err)
	assert.Same(t, state, LastAnsweredTLS(own))
	assert.Nil(t, LastAnsweredTLS(call), "the state is in the record of the request, not in the record of the call")

	bare, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://r.example/version", nil)
	require.NoError(t, err)
	_, err = recordAnswered(stateRoundTripper{state: state}).RoundTrip(bare)
	require.NoError(t, err)
	assert.Nil(t, LastAnsweredTLS(t.Context()))
}

// TestLastAnsweredTLSOfARealConnection asserts that a request sent through a
// RESTConfig records the state of the server's connection (TLS 1.3, a
// post-quantum group, the certificate of the server) for an https server, and
// records none for an http server.
func TestLastAnsweredTLSOfARealConnection(t *testing.T) {
	t.Parallel()
	t.Run("https", func(t *testing.T) {
		t.Parallel()
		srv := newHeaderServer(t)
		rc, err := RESTConfig(config.Effective{URL: srv.URL, Token: "id:secret", CA: srv.ca}, "local")
		require.NoError(t, err)
		hc, err := HTTPClient(rc)
		require.NoError(t, err)
		ctx := WithAnswers(t.Context())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rc.Host+"/version", nil)
		require.NoError(t, err)
		resp, err := hc.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()

		state := LastAnsweredTLS(ctx)
		require.NotNil(t, state)
		assert.Equal(t, uint16(tls.VersionTLS13), state.Version)
		assert.Equal(t, tls.X25519MLKEM768, state.CurveID)
		require.NotEmpty(t, state.PeerCertificates)
		assert.True(t, state.PeerCertificates[0].Equal(srv.Certificate()))
	})
	t.Run("http", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{}`))
		}))
		t.Cleanup(srv.Close)
		rc, err := RESTConfig(config.Effective{URL: srv.URL, Token: "id:secret"}, "local")
		require.NoError(t, err)
		rc.Transport = srv.Client().Transport
		hc, err := HTTPClient(rc)
		require.NoError(t, err)
		ctx := WithAnswers(t.Context())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rc.Host+"/version", nil)
		require.NoError(t, err)
		resp, err := hc.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		status, answered := LastAnsweredStatus(ctx)
		require.True(t, answered)
		assert.Equal(t, http.StatusOK, status)
		assert.Nil(t, LastAnsweredTLS(ctx))
	})
}
