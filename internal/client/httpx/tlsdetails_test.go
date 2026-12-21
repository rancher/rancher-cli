package httpx

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mldsaName is the start of the name of an ML-DSA parameter set.
const mldsaName = "ML-DSA-"

// certificateWith creates a self-signed certificate for a key and returns it
// parsed, as a connection state holds it.
func certificateWith(t *testing.T, key crypto.Signer) *x509.Certificate {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "details.example"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return cert
}

// TestTLSDetailsReportTheCertificateKeyOfEveryKeyType asserts the text of the
// certificate key for a certificate of each key type that x509 parses: RSA
// with its bit length, ECDSA with its curve, Ed25519, and ML-DSA with its
// parameter set.
func TestTLSDetailsReportTheCertificateKeyOfEveryKeyType(t *testing.T) {
	t.Parallel()
	mustRSA := func(bits int) func(*testing.T) crypto.Signer {
		return func(t *testing.T) crypto.Signer {
			t.Helper()
			key, err := rsa.GenerateKey(rand.Reader, bits)
			require.NoError(t, err)
			return key
		}
	}
	mustECDSA := func(curve elliptic.Curve) func(*testing.T) crypto.Signer {
		return func(t *testing.T) crypto.Signer {
			t.Helper()
			key, err := ecdsa.GenerateKey(curve, rand.Reader)
			require.NoError(t, err)
			return key
		}
	}
	mustMLDSA := func(params mldsa.Parameters) func(*testing.T) crypto.Signer {
		return func(t *testing.T) crypto.Signer {
			t.Helper()
			key, err := mldsa.GenerateKey(params)
			if err != nil {
				t.Skipf("this build has no ML-DSA keys: %v", err)
			}
			return key
		}
	}
	cases := []struct {
		name string
		key  func(*testing.T) crypto.Signer
		want string
	}{
		{"RSA 2048", mustRSA(2048), "RSA 2048"},
		{"RSA 3072", mustRSA(3072), "RSA 3072"},
		{"ECDSA P-256", mustECDSA(elliptic.P256()), "ECDSA P-256"},
		{"ECDSA P-384", mustECDSA(elliptic.P384()), "ECDSA P-384"},
		{"ECDSA P-521", mustECDSA(elliptic.P521()), "ECDSA P-521"},
		{"Ed25519", func(t *testing.T) crypto.Signer {
			t.Helper()
			_, key, err := ed25519.GenerateKey(rand.Reader)
			require.NoError(t, err)
			return key
		}, "Ed25519"},
		{mldsaName + "44", mustMLDSA(mldsa.MLDSA44()), mldsaName + "44"},
		{mldsaName + "65", mustMLDSA(mldsa.MLDSA65()), mldsaName + "65"},
		{mldsaName + "87", mustMLDSA(mldsa.MLDSA87()), mldsaName + "87"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cert := certificateWith(t, tc.key(t))
			got := TLSDetailsOf(&tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}, nil)
			require.NotNil(t, got)
			require.NotNil(t, got.CertificateKey)
			assert.Equal(t, tc.want, *got.CertificateKey)
		})
	}
}

// TestTLSDetailsReportTheLeafCertificateKey asserts that the key reported is
// the key of the first certificate that the server sent, not of the issuer after it.
func TestTLSDetailsReportTheLeafCertificateKey(t *testing.T) {
	t.Parallel()
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	issuerKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	got := TLSDetailsOf(&tls.ConnectionState{PeerCertificates: []*x509.Certificate{certificateWith(t, leafKey), certificateWith(t, issuerKey)}}, nil)
	require.NotNil(t, got.CertificateKey)
	assert.Equal(t, "ECDSA P-256", *got.CertificateKey)
}

// TestTLSDetailsOfAConnectionState asserts the details that a state gives: the
// version and suite names that Go prints (a hex form for a suite that it has no
// name for), the key exchange name and whether it is post-quantum, a null key
// exchange when the state has no group, the form CurveID(n) for a group that Go
// has no name for, a null certificate key when the server sent no certificate, a
// godebug list that is empty and never null, and nil for a nil state.
func TestTLSDetailsOfAConnectionState(t *testing.T) {
	t.Parallel()
	str := func(s string) *string { return &s }
	cases := []struct {
		name  string
		state tls.ConnectionState
		want  TLSDetails
	}{
		{"TLS 1.3 with a hybrid group", tls.ConnectionState{Version: tls.VersionTLS13, CipherSuite: tls.TLS_AES_128_GCM_SHA256, CurveID: tls.X25519MLKEM768},
			TLSDetails{Version: "TLS 1.3", KeyExchange: str("X25519MLKEM768"), PostQuantum: true, CipherSuite: "TLS_AES_128_GCM_SHA256", Godebug: []string{}}},
		{"TLS 1.2 with X25519", tls.ConnectionState{Version: tls.VersionTLS12, CipherSuite: tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, CurveID: tls.X25519},
			TLSDetails{Version: "TLS 1.2", KeyExchange: str("X25519"), CipherSuite: "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256", Godebug: []string{}}},
		{"P-384", tls.ConnectionState{Version: tls.VersionTLS13, CipherSuite: tls.TLS_AES_256_GCM_SHA384, CurveID: tls.CurveP384},
			TLSDetails{Version: "TLS 1.3", KeyExchange: str("secp384r1"), CipherSuite: "TLS_AES_256_GCM_SHA384", Godebug: []string{}}},
		{"no group", tls.ConnectionState{Version: tls.VersionTLS12, CipherSuite: tls.TLS_RSA_WITH_AES_128_GCM_SHA256},
			TLSDetails{Version: "TLS 1.2", CipherSuite: "TLS_RSA_WITH_AES_128_GCM_SHA256", Godebug: []string{}}},
		{"a group that Go has no name for", tls.ConnectionState{Version: tls.VersionTLS13, CipherSuite: tls.TLS_AES_128_GCM_SHA256, CurveID: 31337},
			TLSDetails{Version: "TLS 1.3", KeyExchange: str("CurveID(31337)"), CipherSuite: "TLS_AES_128_GCM_SHA256", Godebug: []string{}}},
		{"a suite and a version that Go has no name for", tls.ConnectionState{Version: 0x1234, CipherSuite: 0xfefe, CurveID: tls.X25519},
			TLSDetails{Version: "0x1234", KeyExchange: str("X25519"), CipherSuite: "0xFEFE", Godebug: []string{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := TLSDetailsOf(&tc.state, nil)
			require.NotNil(t, got)
			assert.Equal(t, tc.want, *got)
		})
	}

	assert.Nil(t, TLSDetailsOf(nil, []string{"a=b"}), "a nil state has no details")

	got := TLSDetailsOf(&tls.ConnectionState{Version: tls.VersionTLS13}, []string{"a=1", "b=2"})
	assert.Equal(t, []string{"a=1", "b=2"}, got.Godebug)
}

// TestTLSDetailsEncodeAsAnObjectWithEveryField asserts the JSON of the
// details: every field is present, a key exchange and a certificate key that
// the state does not give are null, and godebug is an empty array, never null.
func TestTLSDetailsEncodeAsAnObjectWithEveryField(t *testing.T) {
	t.Parallel()
	got := TLSDetailsOf(&tls.ConnectionState{Version: tls.VersionTLS13, CipherSuite: tls.TLS_AES_128_GCM_SHA256}, nil)
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	assert.Equal(t, map[string]any{
		"version": "TLS 1.3", "keyExchange": nil, "postQuantum": false,
		"cipherSuite": "TLS_AES_128_GCM_SHA256", "certificateKey": nil, "godebug": []any{},
	}, decoded)
}
