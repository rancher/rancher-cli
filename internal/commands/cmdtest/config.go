package cmdtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// CAPem1 and CAPem2 are two distinct, syntactically shaped CA PEM values
// for tests that compare or swap a server entry's CA.
const (
	CAPem1 = "-----BEGIN CERTIFICATE-----\nMIIB...one\n-----END CERTIFICATE-----\n"
	CAPem2 = "-----BEGIN CERTIFICATE-----\nMIIB...two\n-----END CERTIFICATE-----\n"
)

// CertificatePEM generates a new self-signed CA certificate that parses and
// returns it as PEM text. Every call produces a different certificate.
func CertificatePEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// FilePolicyDir returns a config dir pinned to the file credential store,
// so a login's store re-pin is a no-op and never probes or writes the real
// OS keychain, together with the file store over that dir.
func FilePolicyDir(t *testing.T) (string, config.CredStore) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		CredentialStore: "file",
		Profiles:        map[string]config.Server{},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	return dir, config.NewFileStore(dir)
}

// ConfigYAML is the text of a config.yaml of the version this build reads
// and writes: the version line, then body, the rest of the file. A fixture
// written with it is read the way a file the CLI wrote is; one without the
// version line is an earlier version's file, which every command refuses.
func ConfigYAML(body string) string {
	return fmt.Sprintf("version: %d\n", config.ConfigVersion) + body
}

// WriteConfigYAML writes ConfigYAML(body) as the config.yaml of dir.
func WriteConfigYAML(t *testing.T, dir, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(ConfigYAML(body)), 0o600))
}

// SetEntry writes s as the entry name of cfg, in the map of its kind: the
// plugin logins for a name under config.ExecLoginPrefix or an entry that
// carries the provenance execLogin, the profiles for any other. An entry
// whose kind changed moves. A profile does not keep the provenance
// execLogin across a write (signedInWithSkipVerify neither): a fixture's
// plugin login must never land among the profiles. A config holding a plugin
// login whose name does not start with config.ExecLoginPrefix is refused when
// it is read back.
func SetEntry(cfg *config.Config, name string, s config.Server) {
	cfg.DeleteEntry(name)
	if s.Provenance != clierr.ProvenanceExecLogin || config.IsExecLoginEntryName(name) {
		cfg.SetEntry(name, s)
		return
	}
	if cfg.PluginLogins == nil {
		cfg.PluginLogins = map[string]config.Server{}
	}
	cfg.PluginLogins[name] = s
}

// WithEntries writes each of entries into cfg with SetEntry and returns cfg.
func WithEntries(cfg *config.Config, entries map[string]config.Server) *config.Config {
	for name, s := range entries {
		SetEntry(cfg, name, s)
	}
	return cfg
}

// WriteCAFile writes contents to ca.pem in a fresh temp dir and returns
// the path, for flags that take a CA file.
func WriteCAFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

// CacheAnchor is the anchor the root hook builds in production: the
// binding stamp read first, the config loaded after it. The order is the
// point - a stamp read after the load could not tell a reader that its
// snapshot was overtaken.
func CacheAnchor(t *testing.T, dir string) *config.CacheAnchor {
	t.Helper()
	anchor := config.NewCacheAnchor(dir)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	return anchor.WithConfig(cfg)
}
