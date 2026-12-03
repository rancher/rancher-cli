package config

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestTwoCAsAtOneServerRefuseOnlyTheProfilesThere asserts that when the
// profiles at one server (alpha and beta, the URL spelled two ways) hold
// different CAs, a resolution of either is VALIDATION naming both and the
// command that sets one CA, before any credential read, while a profile at
// another server (gamma) resolves with its stored token. A kubectl login at
// the same server with a CA of its own does not count as a second CA.
func TestTwoCAsAtOneServerRefuseOnlyTheProfilesThere(t *testing.T) {
	for _, name := range []string{EnvURL, EnvToken, EnvCACert, EnvProfile} {
		t.Setenv(name, "")
	}
	login := ExecLoginPrefix + "one"
	cfg := &Config{
		Profiles: map[string]Server{
			"alpha": {URL: "https://one.example.com", CA: "/ca/a.pem"},
			"beta":  {URL: "https://ONE.example.com:443", CA: "/ca/b.pem"},
			"gamma": {URL: "https://two.example.com", CA: "/ca/c.pem"},
		},
		PluginLogins: map[string]Server{login: {URL: "https://one.example.com", CA: "/ca/d.pem"}},
	}
	for _, name := range []string{"alpha", "beta"} {
		t.Run(name, func(t *testing.T) {
			st := &recordingStore{name: name, token: "stored-id:stored-secret"}
			sel, _ := NewSelection(name, true)
			_, err := cfg.EffectiveFor(st, sel)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Message, "('alpha', 'beta') have different CAs in config.yaml")
			assert.Contains(t, clierr.ExpandRemedies(ce.Message, ""), "rancher auth set-server-ca "+clierr.ShellQuote(name)+" --cacert <file>")
			assert.Zero(t, st.getCalls, "no credential is read")
		})
	}
	t.Run("gamma", func(t *testing.T) {
		st := &recordingStore{name: "gamma", token: "stored-id:stored-secret"}
		sel, _ := NewSelection("gamma", true)
		eff, err := cfg.EffectiveFor(st, sel)
		require.NoError(t, err)
		assert.Equal(t, "stored-id:stored-secret", eff.Token)
	})
	delete(cfg.Profiles, "beta")
	require.NoError(t, cfg.CheckServerCA("alpha"), "a kubectl login's own CA beside a profile is not a second CA")
}

// TestATrustWriteLeavesOneCAAtTheServer asserts that the CA writer, given a
// profile, sets the CA and the fingerprint of every profile at its server
// however the URL is spelled, clears caFromEnvironment on each, returns the
// names it changed in order and leaves one CA there; that a profile at
// another server and a kubectl login at the same server keep theirs; and
// that given a kubectl login it changes that login alone.
func TestATrustWriteLeavesOneCAAtTheServer(t *testing.T) {
	t.Parallel()
	login := ExecLoginPrefix + "one"
	cfg := &Config{
		Profiles: map[string]Server{
			"alpha": {URL: "https://one.example.com"},
			"beta":  {URL: "https://ONE.example.com:443", CAFromEnvironment: true},
			"delta": {URL: "https://one.example.com", CA: "/ca/new.pem", CAFingerprint: "ff"},
			"gamma": {URL: "https://two.example.com", CA: "/ca/c.pem"},
		},
		PluginLogins: map[string]Server{login: {URL: "https://one.example.com", CA: "/ca/d.pem"}},
	}
	trust := ServerTrust{CA: "/ca/new.pem", Fingerprint: "ff"}
	assert.Equal(t, []string{"alpha", "beta"}, cfg.SetEntryTrust("alpha", trust))
	for _, name := range []string{"alpha", "beta", "delta"} {
		p := cfg.Profiles[name]
		assert.Equal(t, trust, ServerTrust{CA: p.CA, Fingerprint: p.CAFingerprint}, name)
		assert.False(t, p.CAFromEnvironment, name)
		require.NoError(t, cfg.CheckServerCA(name))
	}
	assert.Equal(t, "/ca/c.pem", cfg.Profiles["gamma"].CA, "a profile at another server keeps its CA")
	assert.Equal(t, "/ca/d.pem", cfg.PluginLogins[login].CA, "a kubectl login keeps its own CA")

	assert.Equal(t, []string{login}, cfg.SetEntryTrust(login, ServerTrust{CA: "/ca/e.pem"}))
	assert.Equal(t, "/ca/e.pem", cfg.PluginLogins[login].CA)
	for _, name := range []string{"alpha", "beta", "delta"} {
		assert.Equal(t, "/ca/new.pem", cfg.Profiles[name].CA, "a kubectl login's CA is its own: %s keeps the server's", name)
	}
	assert.Nil(t, cfg.SetEntryTrust("nothing", trust), "a name that is no entry changes nothing")
}
