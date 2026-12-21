package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"sync"
	"time"

	"github.com/rancher/rancher-cli/internal/client/provider"
)

// fakeTLSState is the TLS state that the fakes of the version probe return:
// TLS 1.3, X25519MLKEM768, TLS_AES_128_GCM_SHA256 and a leaf certificate with
// an ECDSA P-256 key. The fakes that need a connection state use this one
// state so that they add no TLS warning to the tests that count warnings.
var fakeTLSState = sync.OnceValue(func() *tls.ConnectionState {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "status.example"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		panic(err)
	}
	return &tls.ConnectionState{
		Version:          tls.VersionTLS13,
		CipherSuite:      tls.TLS_AES_128_GCM_SHA256,
		CurveID:          tls.X25519MLKEM768,
		PeerCertificates: []*x509.Certificate{cert},
	}
})

// probeResult is the result of a version probe that succeeded over TLS 1.3 with
// the state of fakeTLSState.
func probeResult(version string) provider.PreflightResult {
	return provider.PreflightResult{GitVersion: version, TLS: fakeTLSState()}
}
