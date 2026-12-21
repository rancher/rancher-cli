package provider

import (
	"crypto/tls"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/config"
)

// TestPreflightResultHoldsTheTLSStateOfTheVersionRequest asserts that the
// result of Preflight against a TLS server holds the state of the connection
// that served the version request: the server's TLS version and the key
// exchange group that it chose.
func TestPreflightResultHoldsTheTLSStateOfTheVersionRequest(t *testing.T) {
	t.Parallel()
	srv, caPEM := discoveryServer(t)
	got, err := Preflight(t.Context(), config.Effective{URL: srv.URL, CA: caPEM, Token: "id:secret"})
	require.NoError(t, err)
	require.NotNil(t, got.TLS)
	assert.Equal(t, uint16(tls.VersionTLS13), got.TLS.Version)
	assert.Equal(t, tls.X25519MLKEM768, got.TLS.CurveID)
	require.NotEmpty(t, got.TLS.PeerCertificates)
	assert.True(t, got.TLS.PeerCertificates[0].Equal(srv.Certificate()))
}
