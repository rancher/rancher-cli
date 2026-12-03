package auth

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestALoginNeverStoresASecondCAAtOneServer asserts that a login that saves
// a CA for a server other profiles already use sets that CA on every profile
// there, however its URL is spelled, and leaves one CA at the server: an auth
// login --url --cacert that creates a profile, at a server whose profiles
// hold another CA and at one whose profiles hold none. A profile at another
// server keeps its CA. An auth login --url --cacert to an existing profile
// whose saved CA is another is refused with CONFLICT and changes no CA. A
// login never offers the trust prompt for a server a profile uses
// (TestALoginNeverPromptsForAServerAProfileUses).
func TestALoginNeverStoresASecondCAAtOneServer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// seededCA is the CA prod and staging hold before the login.
		seededCA string
		in       func(url, caPath string) cmdtest.Input
		answers  []string
	}{
		{"a create with --cacert", cmdtest.CAPem2, func(url, caPath string) cmdtest.Input {
			return cmdtest.Input{Str: map[string]string{"url": url, "cacert": caPath}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"beta"}}
		}, []string{"id:sec"}},
		{"a create with --cacert at a server whose profiles hold no CA", "", func(url, caPath string) cmdtest.Input {
			return cmdtest.Input{Str: map[string]string{"url": url, "cacert": caPath}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"beta"}}
		}, []string{"id:sec"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fix := selfSignedFixture(t, "127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
			srv := newTLSFake(t, fix)
			caPath := filepath.Join(t.TempDir(), "ca.pem")
			require.NoError(t, os.WriteFile(caPath, []byte(fix.pem), 0o600))

			dir, store := cmdtest.FilePolicyDir(t)
			seedServer(t, dir, "prod", srv.URL, tc.seededCA, false)
			seedServer(t, dir, "staging", srv.URL+"/", tc.seededCA, false)
			seedServer(t, dir, "other", "https://two.example.com", cmdtest.CAPem2, false)

			p := ui.New(&bytes.Buffer{}, newLineReader(tc.answers...), false, true)
			_, err := tlsLoginCmd(dir, store).Execute(t.Context(), tc.in(srv.URL, caPath), p)
			require.NoError(t, err)

			cfg, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			at := cfg.ProfilesAtServer(srv.URL)
			require.Contains(t, at, "prod")
			require.Contains(t, at, "staging")
			want := cfg.Entry("prod")
			assert.NotEqual(t, tc.seededCA, want.CA, "the login saved its CA")
			for _, name := range at {
				got := cfg.Entry(name)
				assert.Equal(t, want.CA, got.CA, "%s holds the server's CA", name)
				assert.Equal(t, want.CAFingerprint, got.CAFingerprint, "%s holds the server's fingerprint", name)
				require.NoError(t, cfg.CheckServerCA(name), "one CA at the server")
			}
			assert.Equal(t, cmdtest.CAPem2, cfg.Entry("other").CA, "a profile at another server keeps its CA")
		})
	}

	t.Run("a login to an existing profile with another --cacert", func(t *testing.T) {
		t.Parallel()
		fix := selfSignedFixture(t, "127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		srv := newTLSFake(t, fix)
		caPath := filepath.Join(t.TempDir(), "ca.pem")
		require.NoError(t, os.WriteFile(caPath, []byte(fix.pem), 0o600))
		dir, store := cmdtest.FilePolicyDir(t)
		seedServer(t, dir, "prod", srv.URL, cmdtest.CAPem2, false)
		seedServer(t, dir, "staging", srv.URL+"/", cmdtest.CAPem2, false)
		before := mustReadFile(t, config.FilePath(dir))

		in := cmdtest.Input{Str: map[string]string{"url": srv.URL, "cacert": caPath}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"prod"}}
		_, err := tlsLoginCmd(dir, store).Execute(t.Context(), in, cmdtest.StdinPrompter("id:sec\n"))
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeConflict, ce.Code)
		assert.Equal(t, before, mustReadFile(t, config.FilePath(dir)), "config.yaml is unchanged: no CA is written")
	})
}

// TestAFailedCreateWithCACertLeavesTheOtherProfilesCA asserts that an auth
// login --url --cacert that would create a profile at a server other profiles
// use, and whose credential cannot be stored, writes no profile and leaves
// the CA of the other profiles at that server as it was: at a server whose
// profiles hold another CA and at one whose profiles hold none.
func TestAFailedCreateWithCACertLeavesTheOtherProfilesCA(t *testing.T) {
	t.Parallel()
	for _, seededCA := range []string{cmdtest.CAPem2, ""} {
		t.Run("seeded CA "+map[bool]string{true: "none", false: "another"}[seededCA == ""], func(t *testing.T) {
			t.Parallel()
			fix := selfSignedFixture(t, "127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
			srv := newTLSFake(t, fix)
			caPath := filepath.Join(t.TempDir(), "ca.pem")
			require.NoError(t, os.WriteFile(caPath, []byte(fix.pem), 0o600))

			dir, store := cmdtest.FilePolicyDir(t)
			seedServer(t, dir, "prod", srv.URL, seededCA, false)
			seedServer(t, dir, "staging", srv.URL+"/", seededCA, false)
			before, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)

			cmd := tlsLoginCmd(dir, cmdtest.SetErrStore{CredStore: store, SetErr: errors.New("keychain refused")})
			in := cmdtest.Input{Str: map[string]string{"url": srv.URL, "cacert": caPath}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"beta"}}
			_, err = cmd.Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("id:sec"), false, true))
			require.ErrorContains(t, err, "keychain refused")

			after, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			assert.False(t, after.HasProfile("beta"), "the failed login wrote no profile")
			for _, name := range []string{"prod", "staging"} {
				assert.Equal(t, before.Entry(name).CA, after.Entry(name).CA, "%s keeps its CA", name)
				assert.Equal(t, before.Entry(name).CAFingerprint, after.Entry(name).CAFingerprint, "%s keeps its fingerprint", name)
			}
		})
	}
}
