package config

import (
	"errors"
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestARunByURLWithNoProfileTrustsTheProfilesAtThatServer asserts that a run
// that names no profile and reaches a server by RANCHER_CLI_URL, with
// RANCHER_CLI_TOKEN, connects with the CA of the profiles at that server,
// however its URL is spelled, and names the profile it came from; with no CA
// at a server only a kubectl login uses or no profile uses; and that two CAs
// at that server refuse the run before any credential read, unless
// RANCHER_CLI_CACERT gives the CA, which then replaces both.
func TestARunByURLWithNoProfileTrustsTheProfilesAtThatServer(t *testing.T) {
	for _, name := range []string{EnvCACert, EnvProfile} {
		t.Setenv(name, "")
	}
	t.Setenv(EnvToken, "env-id:env-secret")
	cfg := &Config{
		DefaultProfile: "gamma",
		Profiles: map[string]Server{
			"alpha": {URL: "https://one.example.com", CA: "/ca/a.pem"},
			"gamma": {URL: "https://two.example.com", CA: "/ca/c.pem"},
		},
		PluginLogins: map[string]Server{ExecLoginPrefix + "three": {URL: "https://three.example.com", CA: "/ca/d.pem"}},
	}
	for _, tc := range []struct{ name, url, ca, profile string }{
		{"a server profiles use", "https://ONE.example.com:443", "/ca/a.pem", "alpha"},
		{"a server only a kubectl login uses", "https://three.example.com", "", ""},
		{"a server no profile uses", "https://four.example.com", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvURL, tc.url)
			st := &recordingStore{}
			eff, err := cfg.EffectiveFor(st, Selection{})
			require.NoError(t, err)
			assert.Equal(t, tc.ca, eff.CA)
			assert.Equal(t, tc.profile, eff.CASource.Entry)
			assert.Equal(t, "env-id:env-secret", eff.Token)
			assert.Zero(t, st.getCalls, "no stored credential is read")
		})
	}
	t.Run("a server whose profiles hold two CAs", func(t *testing.T) {
		two := *cfg
		two.Profiles = maps.Clone(cfg.Profiles)
		two.Profiles["beta"] = Server{URL: "https://one.example.com/", CA: "/ca/b.pem"}
		t.Setenv(EnvURL, "https://one.example.com")
		st := &recordingStore{}
		_, err := two.EffectiveFor(st, Selection{})
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.Contains(t, ce.Message, "('alpha', 'beta') have different CAs in config.yaml")
		assert.Zero(t, st.getCalls, "no credential is read")

		t.Setenv(EnvCACert, "/ca/env.pem")
		eff, err := two.EffectiveFor(&recordingStore{}, Selection{})
		require.NoError(t, err, "RANCHER_CLI_CACERT gives the CA")
		assert.Equal(t, "/ca/env.pem", eff.CA)
	})
}
