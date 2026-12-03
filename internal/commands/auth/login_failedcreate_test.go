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

// possiblyCommittedStore is a store whose write cannot be confirmed.
type possiblyCommittedStore struct{ config.CredStore }

func (possiblyCommittedStore) SetTokenWithOutcome(config.ServerRef, string, config.PriorCredential) (config.CommitOutcome, error) {
	return config.CommitOutcome{Backend: clierr.BackendFile, State: config.CommitPossiblyCommitted, PriorSource: clierr.PriorUnknown},
		errors.New("the store did not confirm the write")
}

// createWithCACert is auth login new --url <server> --cacert <file>
// --token-stdin against a TLS server no profile uses, and the CA file.
func createWithCACert(t *testing.T) (in cmdtest.Input, server, caPath string) {
	t.Helper()
	fix := selfSignedFixture(t, "127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	srv := newTLSFake(t, fix)
	caPath = filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caPath, []byte(fix.pem), 0o600))
	return cmdtest.Input{Str: map[string]string{"url": srv.URL, "cacert": caPath}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"new"}},
		config.CanonicalServerIdentity(srv.URL), caPath
}

// TestAFirstLoginWhoseCAWriteAndRestoreFailNamesTheLoginAgain asserts a
// first login given --cacert whose CA write after the credential was stored
// fails, and whose restore of the earlier credential fails too: the profile
// it created is removed, and the recovery names no command for that profile
// (no auth logout, which no profile of the name would accept), says the
// profile was not created and names the login again, with --url and
// --cacert. Mutation: keep the logout as the credential's recovery.
func TestAFirstLoginWhoseCAWriteAndRestoreFailNamesTheLoginAgain(t *testing.T) {
	in, server, caPath := createWithCACert(t)
	dir, store := cmdtest.FilePolicyDir(t)
	t.Cleanup(config.SetPersistWriteHookForTest(func(step string) error {
		if step == "trust" {
			return errors.New("config directory is full")
		}
		return nil
	}))
	_, err := tlsLoginCmd(dir, &compensationFailingStore{CredStore: store, compErr: errors.New("restore refused")}).Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("id:sec"), false, true))
	_, d := decodeLoginFailure(t, err)
	assert.Equal(t, clierr.CredentialCompensationFailed, d.CredentialState)
	require.NotNil(t, d.CredentialRecovery)
	again := clierr.NewCommand(config.LoginWords).Arg("new").FlagValue("--url", server).FlagValue("--cacert", caPath)
	assert.Equal(t, again.Field(), d.CredentialRecovery.Command)
	require.Contains(t, d.Recovery, "profile 'new' was not created; log in again with: "+again.String())
	assert.NotContains(t, d.Recovery, "auth logout")
	cfg, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.False(t, cfg.HasProfile("new"), "the profile the failed login created is removed")
}

// TestAFirstLoginWhoseStoreMayHoldTheCredentialCanBeRunAgain asserts a first
// login given --cacert, alone at its server, whose store cannot confirm the
// write: the profile is kept, logged out, with the CA the login was given,
// and running the same command again is not refused (the CA it gives is the
// one saved) and logs in.
func TestAFirstLoginWhoseStoreMayHoldTheCredentialCanBeRunAgain(t *testing.T) {
	t.Parallel()
	in, _, _ := createWithCACert(t)
	dir, store := cmdtest.FilePolicyDir(t)
	_, err := tlsLoginCmd(dir, possiblyCommittedStore{store}).Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("id:sec"), false, true))
	require.ErrorContains(t, err, "the store did not confirm the write")
	cfg, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	kept, ok := cfg.LookupEntry("new")
	require.True(t, ok, "the profile is kept as the handle of the credential")
	require.NotEmpty(t, kept.CA, "with the CA the login was given")

	_, err = tlsLoginCmd(dir, store).Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("id:sec"), false, true))
	require.NoError(t, err)
	cfg, lerr = config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Equal(t, kept.CA, cfg.Entry("new").CA)
}
