package httpx

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDefaultClientsNegotiatePostQuantumKeyExchange asserts that New and
// NewExternal offer the three hybrid key exchange groups of Go in order and
// negotiate TLS 1.3 with X25519MLKEM768 against a server with Go's default TLS
// configuration. The server only records the groups each client offers and
// keeps Go's default configuration. The test clears GODEBUG; the defaults then
// come from the go line of go.mod and the GODEBUG directives of the module, as
// they do for the released binary. It does not run in parallel because it sets
// an environment variable.
func TestDefaultClientsNegotiatePostQuantumKeyExchange(t *testing.T) {
	t.Setenv("GODEBUG", "")
	var mu sync.Mutex
	var offered []tls.CurveID
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.TLS = &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		mu.Lock()
		defer mu.Unlock()
		offered = hello.SupportedCurves
		return nil, nil
	}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	cert := srv.Certificate()
	pool := x509.NewCertPool()
	pool.AddCert(cert)

	rancher, err := New(Options{CACert: string(pemOf(t, cert))})
	require.NoError(t, err)
	external := NewExternal(DefaultTimeout)
	baseTransport(t, external).TLSClientConfig.RootCAs = pool

	hybridGroups := []tls.CurveID{tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024}
	for name, client := range map[string]*http.Client{"New": rancher, "NewExternal": external} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			offered = nil
			mu.Unlock()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
			require.NoError(t, err)
			resp, _, err := Do(client, req)
			require.NoError(t, err)
			require.NotNil(t, resp.TLS, "the response carries no TLS state")
			assert.Equal(t, tls.VersionName(tls.VersionTLS13), tls.VersionName(resp.TLS.Version),
				"the client negotiated another TLS version; look at the go line of go.mod and at any GODEBUG directive in the module")
			assert.Equal(t, tls.X25519MLKEM768.String(), resp.TLS.CurveID.String(),
				"the client negotiated another key exchange; look at the go line of go.mod and at any GODEBUG directive in the module")
			mu.Lock()
			defer mu.Unlock()
			require.GreaterOrEqual(t, len(offered), len(hybridGroups), "the client offered too few key exchange groups: %v", offered)
			assert.Equal(t, hybridGroups, offered[:len(hybridGroups)],
				"the client does not offer the three hybrid key exchange groups first, in order; look at the go line of go.mod (1.26 or newer) and at any GODEBUG directive in the module")
		})
	}
}
