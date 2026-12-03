package config

import (
	"errors"
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestAFailedLoginPutsBackTheCAOfTheOtherProfilesAtItsServer asserts that a
// login whose trust step set a new CA for the two other profiles at its
// server (alpha and beta, the URL spelled two ways) and then failed leaves
// both with the CA and fingerprint they had, and a profile at another server
// as it was: a new profile whose commit fails, a new profile given a CA, as
// auth login --url --cacert gives it, whose commit may have stored the
// credential (the profile is kept, logged out, with the CA the other profiles
// hold), and an accepted certificate whose write fails after the commit.
func TestAFailedLoginPutsBackTheCAOfTheOtherProfilesAtItsServer(t *testing.T) {
	failing := fileOpen(failStore{out: CommitOutcome{State: clierr.CredentialNotWritten}, err: errors.New("backend refused")})
	maybe := fileOpen(failStore{out: CommitOutcome{State: CommitPossiblyCommitted}, err: errors.New("backend timed out")})
	for _, tc := range []struct {
		name string
		in   PersistLoginInput
		step string
		// failure is the text of the error the login ends with.
		failure string
		// kept is true when the failed login keeps the profile gamma.
		kept bool
	}{
		{name: "a new profile whose commit fails", in: PersistLoginInput{
			Name: "gamma", CanonicalURL: "https://r.ex", CA: "/ca/new.pem", OwnsEntry: true, OpenStore: failing,
		}, failure: "backend refused"},
		{name: "a new profile given a CA whose commit may have stored the credential", in: PersistLoginInput{
			Name: "gamma", CanonicalURL: "https://r.ex", OwnsEntry: true, OpenStore: maybe,
			PendingTrust: &PendingTrust{CA: "/ca/new.pem", Fingerprint: "ff"},
		}, failure: "backend timed out", kept: true},
		{name: "an accepted certificate whose write fails", in: PersistLoginInput{
			Name: "alpha", CanonicalURL: "https://r.ex", OpenStore: OpenResolvedStore,
			PendingTrust: &PendingTrust{CA: "-----BEGIN CERTIFICATE-----\nnew\n-----END CERTIFICATE-----\n", Fingerprint: "ff"},
		}, step: "trust", failure: "config directory is full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvCredentialStore, "")
			keyring.MockInit()
			dir := t.TempDir()
			before := map[string]Server{
				"alpha": {URL: "https://r.ex", CA: "/ca/old.pem", CAFingerprint: "aa"},
				"beta":  {URL: "https://R.ex:443", CA: "/ca/old.pem", CAFingerprint: "aa"},
				"other": {URL: "https://two.ex", CA: "/ca/two.pem"},
			}
			cfg := &Config{CredentialStore: "file", Profiles: maps.Clone(before)}
			cfg.SetPath(FilePath(dir))
			require.NoError(t, cfg.Write())
			if tc.step != "" {
				t.Cleanup(SetPersistWriteHookForTest(func(step string) error {
					if step == tc.step {
						return errors.New("config directory is full")
					}
					return nil
				}))
			}
			in := tc.in
			in.Bearer, in.Provenance = "id:new", clierr.ProvenanceDerived
			in.Policy, in.ObservedDeclaration, in.Declaration = "file", "file", DeclarationFor("file", "", "file")

			_, err := PersistLoginCredential(t.Context(), dir, in)
			require.ErrorContains(t, err, tc.failure)

			after, lerr := Load(FilePath(dir))
			require.NoError(t, lerr)
			for _, n := range []string{"alpha", "beta", "other"} {
				p := after.Profiles[n]
				want := before[n]
				assert.Equal(t, ServerTrust{CA: want.CA, Fingerprint: want.CAFingerprint}, ServerTrust{CA: p.CA, Fingerprint: p.CAFingerprint}, n)
			}
			if !tc.kept {
				assert.NotContains(t, after.Profiles, "gamma", "the profile the failed login created is gone")
				return
			}
			g := after.Profiles["gamma"]
			assert.Equal(t, ServerTrust{CA: "/ca/old.pem", Fingerprint: "aa"}, ServerTrust{CA: g.CA, Fingerprint: g.CAFingerprint}, "the kept profile holds the CA of the other profiles at its server")
			assert.Nil(t, g.TokenRef, "the kept profile names no token")
			require.NoError(t, after.CheckServerCA("gamma"), "one CA at the server")
		})
	}
}

// TestAKeptProfileAloneAtItsServerKeepsTheCAItsLoginWasGiven asserts that a
// new profile given a CA (PendingTrust, as auth login --url --cacert gives
// it), alone at its server, whose commit may have stored the credential is
// kept, logged out, with that CA and fingerprint, and a profile at another
// server keeps its own. Mutation: give the kept profile the CA of a create
// (none here).
func TestAKeptProfileAloneAtItsServerKeepsTheCAItsLoginWasGiven(t *testing.T) {
	t.Setenv(EnvCredentialStore, "")
	keyring.MockInit()
	dir := t.TempDir()
	cfg := &Config{CredentialStore: "file", Profiles: map[string]Server{"other": {URL: "https://two.ex", CA: "/ca/two.pem"}}}
	cfg.SetPath(FilePath(dir))
	require.NoError(t, cfg.Write())
	in := PersistLoginInput{Name: "new", CanonicalURL: "https://private.ex", OwnsEntry: true,
		OpenStore:    fileOpen(failStore{out: CommitOutcome{State: CommitPossiblyCommitted}, err: errors.New("backend timed out")}),
		PendingTrust: &PendingTrust{CA: "/ca/private.pem", Fingerprint: "pp"},
		Bearer:       "id:new", Provenance: clierr.ProvenanceUserSupplied,
		Policy: "file", ObservedDeclaration: "file", Declaration: DeclarationFor("file", "", "file")}
	_, err := PersistLoginCredential(t.Context(), dir, in)
	require.ErrorContains(t, err, "backend timed out")

	after, err := Load(FilePath(dir))
	require.NoError(t, err)
	kept, ok := after.LookupEntry("new")
	require.True(t, ok, "the profile is kept as the handle of the credential")
	assert.Equal(t, ServerTrust{CA: "/ca/private.pem", Fingerprint: "pp"}, ServerTrust{CA: kept.CA, Fingerprint: kept.CAFingerprint})
	assert.Nil(t, kept.TokenRef)
	assert.Equal(t, "/ca/two.pem", after.Entry("other").CA)
}
