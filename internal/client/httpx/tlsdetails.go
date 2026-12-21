package httpx

import (
	"crypto/ecdsa"
	"crypto/mldsa"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"fmt"
)

// TLSDetails is what a TLS connection negotiated and the key of the
// certificate that the server presented. KeyExchange and CertificateKey are nil
// when the connection state has no value for them.
type TLSDetails struct {
	Version        string   `json:"version"`
	KeyExchange    *string  `json:"keyExchange"`
	PostQuantum    bool     `json:"postQuantum"`
	CipherSuite    string   `json:"cipherSuite"`
	CertificateKey *string  `json:"certificateKey"`
	Godebug        []string `json:"godebug"`
}

// TLSDetailsOf describes a connection state and returns nil for a nil state.
// godebug is the Settings list that ReadGodebug returns (see GodebugEffect);
// it is never nil in the result. KeyExchange is nil when the state has no group
// (a handshake with an RSA key exchange), and CertificateKey is nil when the
// server sent no certificate.
func TLSDetailsOf(state *tls.ConnectionState, godebug []string) *TLSDetails {
	if state == nil {
		return nil
	}
	d := &TLSDetails{
		Version:     tls.VersionName(state.Version),
		CipherSuite: tls.CipherSuiteName(state.CipherSuite),
		Godebug:     append([]string{}, godebug...),
	}
	if state.CurveID != 0 {
		name := KeyExchangeName(state.CurveID)
		d.KeyExchange = &name
		d.PostQuantum = PostQuantum(state.CurveID)
	}
	if len(state.PeerCertificates) > 0 {
		key := certificateKeyOf(state.PeerCertificates[0])
		d.CertificateKey = &key
	}
	return d
}

// certificateKeyOf gives the type and size of the public key of cert: RSA with
// its bit length, ECDSA with its curve, ML-DSA with its parameter set, and for
// any other key the name that x509 gives the algorithm.
func certificateKeyOf(cert *x509.Certificate) string {
	switch k := cert.PublicKey.(type) {
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case *mldsa.PublicKey:
		return k.Parameters().String()
	}
	return cert.PublicKeyAlgorithm.String()
}
