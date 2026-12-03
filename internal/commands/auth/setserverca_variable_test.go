package auth

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/commands/register"
	"github.com/rancher/rancher-cli/internal/config"
)

// markedProfile seeds a profile with no CA that records a login made with
// RANCHER_CLI_CACERT.
func markedProfile(t *testing.T, dir, name, url string) {
	t.Helper()
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	cmdtest.SetEntry(cfg, name, config.Server{URL: url, CAFromEnvironment: true})
	cfg.DefaultProfile = name
	require.NoError(t, cfg.Write())
}

// TestSetServerCAClearsTheVariableRecord asserts the CA changes drop the record
// that a login connected with RANCHER_CLI_CACERT: --cacert, and --clear-cacert
// on a marked profile with no CA, change the profile and clear the record, and
// --clear-cacert on a profile that is not marked changes nothing.
func TestSetServerCAClearsTheVariableRecord(t *testing.T) {
	const url = "https://qa1.example.com"
	for _, tc := range []struct {
		name string
		in   cmdtest.Input
	}{
		{"--cacert", cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}}},
		{"--clear-cacert", cmdtest.Input{Flag: map[string]bool{"clear-cacert": true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := cmdtest.FilePolicyDir(t)
			markedProfile(t, dir, "qa1", url)
			tc.in.Pos = []string{"qa1"}
			res, err := newSetServerCA(dir).Execute(t.Context(), tc.in, nil)
			require.NoError(t, err)
			assert.Equal(t, []string{"qa1"}, res.Data.(map[string]any)["changed"])
			cfg, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			assert.False(t, cfg.Entry("qa1").CAFromEnvironment)
		})
	}

	t.Run("--clear-cacert on a profile that is not marked changes nothing", func(t *testing.T) {
		dir, _ := cmdtest.FilePolicyDir(t)
		seedServer(t, dir, "qa1", url, "", false)
		res, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Flag: map[string]bool{"clear-cacert": true}, Pos: []string{"qa1"}}, nil)
		require.NoError(t, err)
		assert.Equal(t, []string{}, res.Data.(map[string]any)["changed"])
	})
}

// TestSetServerCAClearsTheFingerprintOfAnAcceptedCertificate asserts a changed
// CA drops the fingerprint a trust prompt recorded for the profile, since the
// fingerprint belonged to the CA it replaces.
func TestSetServerCAClearsTheFingerprintOfAnAcceptedCertificate(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	cmdtest.SetEntry(cfg, "qa1", config.Server{URL: "https://qa1.example.com", CA: cmdtest.CAPem1, CAFingerprint: "f0"})
	require.NoError(t, cfg.Write())

	_, err = newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem2}, Pos: []string{"qa1"}}, nil)
	require.NoError(t, err)
	after, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, cmdtest.CAPem2, after.Entry("qa1").CA)
	assert.Empty(t, after.Entry("qa1").CAFingerprint)
}

// TestSetServerCANeverReadsTheVariable asserts the command connects with the
// CA it is given, never with RANCHER_CLI_CACERT: --cacert checks the server
// with that CA, --clear-cacert with the system roots, and the unknown-authority
// error is the same text with the variable set and unset.
func TestSetServerCANeverReadsTheVariable(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	t.Cleanup(srv.Close)
	serverPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))

	var seen []string
	capture := func(_ context.Context, _, ca string) (string, error) {
		seen = append(seen, ca)
		return "", nil
	}
	t.Setenv(config.EnvCACert, serverPEM)

	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", "", false)
	saved := cmdtest.WriteCAFile(t, cmdtest.CAPem1)
	_, err := (&setServerCACmd{dir: dir, tlsPreflight: capture}).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": saved}, Pos: []string{"qa1"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{cmdtest.CAPem1}, seen, "--cacert connects with the CA it is given, not the variable")

	seen = nil
	_, err = (&setServerCACmd{dir: dir, tlsPreflight: capture}).Execute(t.Context(), cmdtest.Input{Flag: map[string]bool{"clear-cacert": true}, Pos: []string{"qa1"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{""}, seen, "--clear-cacert connects with the system roots, not the variable")

	failure := func(t *testing.T) *clierr.Error {
		t.Helper()
		d, _ := cmdtest.FilePolicyDir(t)
		seedServer(t, d, "qa1", srv.URL, "", false)
		other := cmdtest.WriteCAFile(t, cmdtest.CertificatePEM(t))
		_, err := (&setServerCACmd{dir: d, tlsPreflight: register.TLSPreflight}).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": other}, Pos: []string{"qa1"}}, nil)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		return ce
	}
	withVariable := failure(t)
	t.Setenv(config.EnvCACert, "")
	withoutVariable := failure(t)
	assert.Equal(t, clierr.CodeTLSTrust, withVariable.Code)
	assert.Equal(t, withoutVariable.Message, withVariable.Message, "the variable changes nothing about the failure")
}
