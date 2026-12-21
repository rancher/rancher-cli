package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
)

// negotiationServer is a TLS server that answers the version request of auth
// status, counts the requests that it gets by method and path, and keeps the TLS
// state of the connection that carried the version request, as the server
// sees it.
type negotiationServer struct {
	*httptest.Server
	ca string

	mu      sync.Mutex
	counts  map[string]int
	version *tls.ConnectionState
}

const (
	versionPath   = "/k8s/clusters/local/version"
	selfUsersPath = "/k8s/clusters/local/apis/ext.cattle.io/v1/selfusers"
)

// newNegotiationServer starts a TLS server with cfg and, when cert is not nil,
// that certificate in place of the one of httptest.
func newNegotiationServer(t *testing.T, cfg *tls.Config, cert *tls.Certificate) *negotiationServer {
	t.Helper()
	s := &negotiationServer{counts: map[string]int{}}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.counts[r.Method+" "+r.URL.Path]++
		if r.URL.Path == versionPath {
			s.version = r.TLS
		}
		s.mu.Unlock()
		switch r.URL.Path {
		case versionPath:
			_, _ = w.Write([]byte(`{"major":"1","minor":"31","gitVersion":"v1.31.0"}`))
		case "/rancherversion":
			_, _ = w.Write([]byte(`{"Version":"v2.15.0"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	s.TLS = cfg
	if s.TLS == nil {
		s.TLS = &tls.Config{}
	}
	if cert != nil {
		s.TLS.Certificates = []tls.Certificate{*cert}
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	s.ca = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}))
	return s
}

// serverCertificate creates a self-signed certificate for 127.0.0.1 with key,
// a certificate that the CLI trusts as its own CA.
func serverCertificate(t *testing.T, key crypto.Signer) *tls.Certificate {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "status.example"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	require.NoError(t, err)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// checkRun is the output of one auth status run, decoded from its envelope.
type checkRun struct {
	tls      map[string]any
	warnings []string
	stdout   string
	stderr   string
}

// runCheck runs auth status for a profile of server url with the CA, with the
// real probes, in the format ("json" or "" for text), with GODEBUG empty.
func runCheck(t *testing.T, cmd *authCheckCmd, format string) checkRun {
	t.Helper()
	var out, errBuf bytes.Buffer
	_, ce := runtime.Run(t.Context(), cmd, cmdtest.Input{}, runtime.IO{Out: &out, Err: &errBuf, Format: format}, safety.Binding{})
	require.Nil(t, ce)
	got := checkRun{stdout: out.String(), stderr: errBuf.String()}
	if format == "json" {
		var env struct {
			Data struct {
				TLS map[string]any `json:"tls"`
			} `json:"data"`
			Warnings []string `json:"warnings"`
		}
		require.NoError(t, json.Unmarshal(out.Bytes(), &env))
		got.tls, got.warnings = env.Data.TLS, env.Warnings
	}
	return got
}

// realStatusCmd is auth status for a profile of the server at url with the CA,
// with the real probes of the package.
func realStatusCmd(t *testing.T, url, ca string) *authCheckCmd {
	t.Helper()
	t.Setenv("GODEBUG", "")
	t.Setenv(config.EnvToken, "")
	t.Setenv(config.EnvURL, "")
	dir := seedAuthedDir(t)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	cfg.Profiles = map[string]config.Server{"default": {URL: url, CA: ca}}
	require.NoError(t, cfg.Write())
	store := config.NewFileStore(dir)
	require.NoError(t, store.SetToken(config.ServerRef{Name: "default", URL: url}, "id:secret"))
	return NewCheck(dir, store).(*authCheckCmd)
}

// publicKeyText is the certificate key text of a public key, written out
// independently of the code under test.
func publicKeyText(t *testing.T, pub crypto.PublicKey) string {
	t.Helper()
	switch k := pub.(type) {
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case *mldsa.PublicKey:
		return k.Parameters().String()
	}
	t.Fatalf("unexpected key type %T", pub)
	return ""
}

// TestAuthStatusReportsWhatTheVersionRequestNegotiated asserts, against real
// TLS servers through the real version probe, that data.tls of the envelope
// holds the version, key exchange group, cipher suite and certificate key of
// the connection that carried the version request, as the server saw them;
// that the version request is sent once; and that godebug is an empty array.
func TestAuthStatusReportsWhatTheVersionRequestNegotiated(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 3072)
	require.NoError(t, err)
	p384Key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)

	cases := []struct {
		name              string
		config            *tls.Config
		cert              func(t *testing.T) *tls.Certificate
		version           string
		keyExchange       string
		curve             tls.CurveID
		postQuantum       bool
		certKey           string
		certKeyFromServer bool
	}{
		{name: "Go defaults", version: "TLS 1.3", keyExchange: "X25519MLKEM768", curve: tls.X25519MLKEM768, postQuantum: true, certKeyFromServer: true},
		{name: "TLS 1.2", config: &tls.Config{MaxVersion: tls.VersionTLS12}, version: "TLS 1.2", keyExchange: "secp384r1", curve: tls.CurveP384, certKeyFromServer: true},
		{name: "X25519 only", config: &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}}, version: "TLS 1.3", keyExchange: "X25519", curve: tls.X25519, certKeyFromServer: true},
		{name: "SecP384r1MLKEM1024 only", config: &tls.Config{CurvePreferences: []tls.CurveID{tls.SecP384r1MLKEM1024}}, version: "TLS 1.3", keyExchange: "SecP384r1MLKEM1024", curve: tls.SecP384r1MLKEM1024, postQuantum: true, certKeyFromServer: true},
		{name: "RSA 3072 certificate", cert: func(t *testing.T) *tls.Certificate {
			t.Helper()
			return serverCertificate(t, rsaKey)
		}, version: "TLS 1.3", keyExchange: "X25519MLKEM768", curve: tls.X25519MLKEM768, postQuantum: true, certKey: "RSA 3072"},
		{name: "ECDSA P-384 certificate", cert: func(t *testing.T) *tls.Certificate {
			t.Helper()
			return serverCertificate(t, p384Key)
		}, version: "TLS 1.3", keyExchange: "X25519MLKEM768", curve: tls.X25519MLKEM768, postQuantum: true, certKey: "ECDSA P-384"},
		{name: "ML-DSA certificate", cert: func(t *testing.T) *tls.Certificate {
			t.Helper()
			key, err := mldsa.GenerateKey(mldsa.MLDSA65())
			if err != nil {
				t.Skipf("this build has no ML-DSA keys: %v", err)
			}
			return serverCertificate(t, key)
		}, version: "TLS 1.3", keyExchange: "X25519MLKEM768", curve: tls.X25519MLKEM768, postQuantum: true, certKey: "ML-DSA-" + "65"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cert *tls.Certificate
			if tc.cert != nil {
				cert = tc.cert(t)
			}
			srv := newNegotiationServer(t, tc.config, cert)
			got := runCheck(t, realStatusCmd(t, srv.URL, srv.ca), "json")

			srv.mu.Lock()
			defer srv.mu.Unlock()
			require.NotNil(t, srv.version, "the server saw the version request")
			assert.Equal(t, 1, srv.counts["GET "+versionPath], "the version request is sent once")

			certKey := tc.certKey
			if tc.certKeyFromServer {
				certKey = publicKeyText(t, srv.Certificate().PublicKey)
			}
			require.NotNil(t, got.tls, "data.tls is an object")
			assert.Equal(t, map[string]any{
				"version":        tc.version,
				"keyExchange":    tc.keyExchange,
				"postQuantum":    tc.postQuantum,
				"cipherSuite":    tls.CipherSuiteName(srv.version.CipherSuite),
				"certificateKey": certKey,
				"godebug":        []any{},
			}, got.tls)
			assert.Equal(t, tls.VersionName(srv.version.Version), got.tls["version"])
			assert.Equal(t, tc.curve, srv.version.CurveID, "the group that the server saw")
			for _, w := range got.warnings {
				assert.NotContains(t, w, "TLS", "a normal connection gives no TLS warning")
				assert.NotContains(t, w, "GODEBUG")
			}
		})
	}
}

// TestAuthStatusSendsTheSameRequestsAsBefore asserts the paths that auth
// status requests from a TLS server and how often: the version request once,
// the Rancher version request once, and no request for the TLS details.
func TestAuthStatusSendsTheSameRequestsAsBefore(t *testing.T) {
	srv := newNegotiationServer(t, nil, nil)
	runCheck(t, realStatusCmd(t, srv.URL, srv.ca), "json")
	srv.mu.Lock()
	defer srv.mu.Unlock()
	assert.Equal(t, map[string]int{
		"GET " + versionPath:    1,
		"GET /rancherversion":   1,
		"GET /v3/tokens/id":     1,
		"POST " + selfUsersPath: 1,
	}, srv.counts)
}

// TestAuthStatusTextHasATLSSection asserts the text view of a run against a
// real server: a TLS section between VERSIONS and IDENTITY with the four
// lines, and no note.
func TestAuthStatusTextHasATLSSection(t *testing.T) {
	srv := newNegotiationServer(t, nil, nil)
	got := runCheck(t, realStatusCmd(t, srv.URL, srv.ca), "")
	srv.mu.Lock()
	defer srv.mu.Unlock()
	want := fmt.Sprintf("\nTLS\n  version: TLS 1.3\n  keyExchange: X25519MLKEM768 (post-quantum)\n  cipherSuite: %s\n  certificateKey: %s\n\nIDENTITY\n",
		tls.CipherSuiteName(srv.version.CipherSuite), publicKeyText(t, srv.Certificate().PublicKey))
	assert.Contains(t, got.stdout, want)
	assert.Contains(t, got.stdout, "supported: true\n"+want[:len("\nTLS\n")])
	assert.NotContains(t, got.stdout, "note:")
}

// fakeProbe is a status command whose version probe returns result and whose
// GODEBUG value is value, and whose other probes return a value with no error.
func fakeProbe(t *testing.T, url string, result provider.PreflightResult, godebug string) *authCheckCmd {
	t.Helper()
	t.Setenv(config.EnvToken, "ext/derived-1:secretvalue")
	t.Setenv(config.EnvURL, "")
	dir := seedAuthedDir(t)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	cfg.Profiles = map[string]config.Server{"default": {URL: url}}
	require.NoError(t, cfg.Write())
	return &authCheckCmd{
		dir: dir, store: config.NewFileStore(dir),
		preflight:      func(context.Context, config.Effective) (provider.PreflightResult, error) { return result, nil },
		godebug:        func() string { return godebug },
		rancherVersion: alwaysOKVersion,
		identity:       func(context.Context, config.Effective) (string, error) { return "u-1", nil },
		token: func(_ context.Context, _ config.Effective, name string) (provider.TokenMetadata, error) {
			return provider.TokenMetadata{Name: name, Kind: "session", Provider: "local"}, nil
		},
	}
}

// TestAuthStatusWarnsWhenThereAreNoTLSDetails asserts that the state of the
// connection decides whether auth status warns, and the scheme of the server
// URL only chooses the words: no state with an http URL warns that the
// connection is not encrypted, no state with an https URL warns that the
// connection reported no details, and a state gives details and no warning
// whatever the scheme; with no state, tls is null and the text view shows
// tls: unavailable.
func TestAuthStatusWarnsWhenThereAreNoTLSDetails(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		result  provider.PreflightResult
		warning string
	}{
		{"http with no state", "http://rancher.test.invalid", provider.PreflightResult{GitVersion: "v1.31.0"}, "the server URL is http: the connection is not encrypted"},
		{"https with no state", "https://rancher.test.invalid", provider.PreflightResult{GitVersion: "v1.31.0"}, "the connection reported no TLS details"},
		{"http with a state", "http://rancher.test.invalid", probeResult("v1.31.0"), ""},
		{"https with a state", "https://rancher.test.invalid", probeResult("v1.31.0"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runCheck(t, fakeProbe(t, tc.url, tc.result, ""), "json")
			if tc.warning == "" {
				assert.NotNil(t, got.tls)
				assert.Empty(t, got.warnings)
				return
			}
			assert.Nil(t, got.tls, "tls is null")
			assert.Equal(t, []string{tc.warning}, got.warnings)

			text := runCheck(t, fakeProbe(t, tc.url, tc.result, ""), "")
			assert.Contains(t, text.stdout, "\nTLS\n  tls: unavailable\n")
			assert.Contains(t, text.stderr, "# warning: "+tc.warning)
		})
	}
}

// TestAuthStatusKeepsTheTLSWarningsAfterTheOthers asserts the order of the
// warnings: the version, identity and token warnings come first, then the
// warning for a connection with no details.
func TestAuthStatusKeepsTheTLSWarningsAfterTheOthers(t *testing.T) {
	cmd := fakeProbe(t, "http://rancher.test.invalid", provider.PreflightResult{GitVersion: "v1.31.0"}, "")
	cmd.identity = func(context.Context, config.Effective) (string, error) {
		return "", fmt.Errorf("identity probe failed")
	}
	got := runCheck(t, cmd, "json")
	require.Len(t, got.warnings, 2)
	assert.Contains(t, got.warnings[0], "identity")
	assert.Equal(t, "the server URL is http: the connection is not encrypted", got.warnings[1])
}

// TestAuthStatusReportsTheGodebugSettings asserts the warning, the note and
// the godebug list for a GODEBUG value: a setting that turns off a
// post-quantum group gives a warning (in the envelope and on stderr) that has
// the setting and a remedy with no shell command in it, and is in
// data.tls.godebug; a setting that only restricts gives a note line in the
// text and no warning; no setting gives neither.
func TestAuthStatusReportsTheGodebugSettings(t *testing.T) {
	mlkemOff := "tls" + "mlkem=0"
	kexPQ := "tls" + "kex=pq"
	t.Run("a setting that turns a group off", func(t *testing.T) {
		got := runCheck(t, fakeProbe(t, "https://rancher.test.invalid", probeResult("v1.31.0"), mlkemOff), "json")
		require.Len(t, got.warnings, 1)
		assert.Contains(t, got.warnings[0], mlkemOff)
		assert.Contains(t, got.warnings[0], "remove "+mlkemOff+" from the GODEBUG environment variable")
		assert.Equal(t, []any{mlkemOff}, got.tls["godebug"])

		text := runCheck(t, fakeProbe(t, "https://rancher.test.invalid", probeResult("v1.31.0"), mlkemOff), "")
		assert.Contains(t, text.stderr, "# warning: "+got.warnings[0])
		assert.NotContains(t, text.stdout, "note:")
	})
	t.Run("a setting that restricts", func(t *testing.T) {
		got := runCheck(t, fakeProbe(t, "https://rancher.test.invalid", probeResult("v1.31.0"), kexPQ), "json")
		assert.Empty(t, got.warnings)
		assert.Equal(t, []any{kexPQ}, got.tls["godebug"])

		text := runCheck(t, fakeProbe(t, "https://rancher.test.invalid", probeResult("v1.31.0"), kexPQ), "")
		assert.Contains(t, text.stdout, "\n  note: GODEBUG sets "+kexPQ+", which allows only the post-quantum key exchange groups\n")
		assert.NotContains(t, text.stderr, "warning")
	})
	t.Run("no setting", func(t *testing.T) {
		got := runCheck(t, fakeProbe(t, "https://rancher.test.invalid", probeResult("v1.31.0"), "panicnil=1"), "json")
		assert.Empty(t, got.warnings)
		assert.Equal(t, []any{}, got.tls["godebug"])
		text := runCheck(t, fakeProbe(t, "https://rancher.test.invalid", probeResult("v1.31.0"), ""), "")
		assert.NotContains(t, text.stdout, "note:")
	})
}
