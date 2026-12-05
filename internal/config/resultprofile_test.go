package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestEverySelectionSourceSaysHowTheProfileWasChosen asserts that every
// selection source has its own word for how the profile was chosen.
func TestEverySelectionSourceSaysHowTheProfileWasChosen(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for src := range selectionSourceEnd {
		w := chosenBy(src)
		assert.NotEmpty(t, w, "source %d", src)
		assert.False(t, seen[w], "two sources say %q", w)
		seen[w] = true
	}
}

// TestRunProfileForFollowsTheConnection asserts the profile object the
// builder gives for each selection, environment and record: the name and
// how it was chosen follow the connection, the user is given only for the
// profile's stored login, and a refused selection or connection gives the
// name and how it was chosen only.
func TestRunProfileForFollowsTheConnection(t *testing.T) {
	const url, other = "https://rancher.example.com", "https://other.example.com"
	stored := func(id string) Server {
		return Server{URL: url, User: User{Kind: UserKindUser, ID: id, Name: "login-name"}, Provenance: clierr.ProvenanceUserSupplied}
	}
	base := func() *Config {
		return &Config{DefaultProfile: "alice", Profiles: map[string]Server{
			"alice": stored("u-alice"),
			"bob":   {URL: url, Provenance: clierr.ProvenanceUserSupplied},
			"gone":  {URL: url, User: User{Kind: UserKindUser, ID: "u-gone"}, Provenance: clierr.ProvenanceUserSupplied, LoggedOutAt: "2026-01-01T00:00:00Z"},
			"never": {URL: url, User: User{Kind: UserKindUser, ID: "u-never"}},
		}, PluginLogins: map[string]Server{
			"exec-login-a": {URL: url, Provenance: clierr.ProvenanceExecLogin},
		}}
	}
	full := func(name, chosen string, user *User, source CredentialSource) *RunProfile {
		return &RunProfile{Name: name, URL: url, User: user, Source: source, ChosenBy: chosen}
	}
	alice := &User{Kind: UserKindUser, ID: "u-alice"}
	for _, tc := range []struct {
		name string
		cfg  func(*Config)
		env  map[string]string
		sel  Selection
		opts RunProfileOptions
		want *RunProfile
	}{
		{name: "the default", want: full("alice", "default", alice, CredentialStored)},
		{name: "by flag", sel: Selection{Name: "alice", Source: SelectedByFlag}, want: full("alice", "flag", alice, CredentialStored)},
		{name: "by variable", sel: Selection{Name: "alice", Source: SelectedByVariable}, want: full("alice", "variable", alice, CredentialStored)},
		{name: "by argument", sel: NewArgumentSelection("alice"), want: full("alice", "argument", alice, CredentialStored)},
		{name: "a profile with no recorded user", sel: NewArgumentSelection("bob"), want: full("bob", "argument", nil, CredentialStored)},
		{name: "a logged-out profile", sel: NewArgumentSelection("gone"), want: full("gone", "argument", nil, CredentialNone)},
		{name: "a logged-out profile under a credential helper", sel: NewArgumentSelection("gone"),
			cfg: func(c *Config) { c.CredentialStore = "exec:pass" }, want: full("gone", "argument", nil, CredentialNone)},
		{name: "a profile with no stored login", sel: NewArgumentSelection("never"), want: full("never", "argument", nil, CredentialNone)},
		{name: "a credential helper", cfg: func(c *Config) { c.CredentialStore = "exec:pass" },
			want: &RunProfile{Name: "alice", URL: url, Source: CredentialHelper, Helper: "pass", ChosenBy: "default"}},
		{name: "RANCHER_CLI_TOKEN", env: map[string]string{EnvToken: "t"}, want: full("alice", "default", nil, CredentialFromToken)},
		{name: "RANCHER_CLI_URL for the default's server", env: map[string]string{EnvURL: url + "/"}, want: &RunProfile{
			Name: "alice", URL: url, User: alice, Source: CredentialStored, ChosenBy: "default"}},
		{name: "RANCHER_CLI_URL for another server with the token", env: map[string]string{EnvURL: other, EnvToken: "t"},
			want: &RunProfile{URL: other, Source: CredentialFromToken}},
		{name: "RANCHER_CLI_URL for another server with no token", env: map[string]string{EnvURL: other}},
		{name: "no default profile", cfg: func(c *Config) { c.DefaultProfile = "" }},
		{name: "no default profile with the URL and the token", cfg: func(c *Config) { c.DefaultProfile = "" },
			env: map[string]string{EnvURL: other, EnvToken: "t"}, want: &RunProfile{URL: other, Source: CredentialFromToken}},
		{name: "an unknown name", sel: Selection{Name: "nobody", Source: SelectedByFlag},
			want: &RunProfile{Name: "nobody", ChosenBy: "flag", NameOnly: true}},
		{name: "a selection beside the token", sel: Selection{Name: "alice", Source: SelectedByVariable}, env: map[string]string{EnvToken: "t"},
			want: &RunProfile{Name: "alice", ChosenBy: "variable", NameOnly: true}},
		{name: "a selection beside another server's URL", sel: Selection{Name: "alice", Source: SelectedByFlag}, env: map[string]string{EnvURL: other},
			want: &RunProfile{Name: "alice", ChosenBy: "flag", NameOnly: true}},
		{name: "a refused URL", cfg: func(c *Config) {
			c.Profiles["alice"] = Server{URL: "https://user:pw@rancher.example.com", Provenance: clierr.ProvenanceUserSupplied}
		},
			want: &RunProfile{Name: "alice", ChosenBy: "default", NameOnly: true}},
		{name: "a store the variable contradicts", cfg: func(c *Config) { c.CredentialStore = "file" }, env: map[string]string{EnvCredentialStore: "keychain"},
			want: &RunProfile{Name: "alice", ChosenBy: "default", NameOnly: true}},
		{name: "a store the variable contradicts, with the token", cfg: func(c *Config) { c.CredentialStore = "file" },
			env: map[string]string{EnvCredentialStore: "keychain", EnvToken: "t"}, want: full("alice", "default", nil, CredentialFromToken)},
		{name: "two CAs at one server, by a profile's name", cfg: twoCAs, sel: NewArgumentSelection("alice"),
			want: &RunProfile{Name: "alice", ChosenBy: "argument", NameOnly: true}},
		{name: "two CAs at one server, by RANCHER_CLI_URL alone", cfg: func(c *Config) { twoCAs(c); c.DefaultProfile = "" },
			env: map[string]string{EnvURL: url, EnvToken: "t"}},
		{name: "two CAs at one server, by RANCHER_CLI_URL with RANCHER_CLI_CACERT", cfg: func(c *Config) { twoCAs(c); c.DefaultProfile = "" },
			env: map[string]string{EnvURL: url, EnvToken: "t", EnvCACert: "/ca.pem"}, want: &RunProfile{URL: url, Source: CredentialFromToken}},
		{name: "two CAs at one server, by name with RANCHER_CLI_CACERT", cfg: twoCAs, sel: NewArgumentSelection("alice"),
			env: map[string]string{EnvCACert: "/ca.pem"}, want: &RunProfile{Name: "alice", ChosenBy: "argument", NameOnly: true}},
		{name: "a plugin login's name, for a command that acts on plugin logins", sel: NewArgumentSelection("exec-login-a"),
			opts: RunProfileOptions{PluginLogins: true}, want: &RunProfile{Name: "exec-login-a", ChosenBy: "argument", NameOnly: true, PluginLogin: true}},
		{name: "a plugin login's name, for any other command", sel: NewArgumentSelection("exec-login-a"),
			want: &RunProfile{Name: "exec-login-a", ChosenBy: "argument", NameOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, v := range []string{EnvToken, EnvURL, EnvCACert, EnvCredentialStore, EnvProfile} {
				t.Setenv(v, tc.env[v])
			}
			cfg := base()
			if tc.cfg != nil {
				tc.cfg(cfg)
			}
			assert.Equal(t, tc.want, cfg.RunProfileFor(tc.sel, tc.opts))
		})
	}
}

// twoCAs gives alice and bob, two profiles at one server, different CAs.
func twoCAs(c *Config) {
	a, b := c.Profiles["alice"], c.Profiles["bob"]
	a.CA, b.CA = "/a.pem", "/b.pem"
	c.Profiles["alice"], c.Profiles["bob"] = a, b
}

// TestWithoutStoredTokenKnowsNoUserAndNoCredential asserts that a profile
// whose store held no token says the credential source none and no user,
// and that a name-only object stays as it is.
func TestWithoutStoredTokenKnowsNoUserAndNoCredential(t *testing.T) {
	t.Parallel()
	p := &RunProfile{Name: "alice", URL: "https://r.example", User: &User{Kind: UserKindUser, ID: "u-1"}, Source: CredentialStored, ChosenBy: "flag"}
	assert.Equal(t, &RunProfile{Name: "alice", URL: "https://r.example", Source: CredentialNone, ChosenBy: "flag"}, p.WithoutStoredToken())
	assert.Equal(t, CredentialStored, p.Source, "the object it was built from is unchanged")
	nameOnly := &RunProfile{Name: "alice", ChosenBy: "flag", NameOnly: true}
	assert.Same(t, nameOnly, nameOnly.WithoutStoredToken())
	assert.Nil(t, (*RunProfile)(nil).WithoutStoredToken())
}

// TestRunProfileURLIsTheDisplayForm asserts that the object's url is the
// server URL as DisplayServerURL prints it, scheme and host only, for a
// profile URL with a path and a trailing slash and for RANCHER_CLI_URL.
func TestRunProfileURLIsTheDisplayForm(t *testing.T) {
	for _, name := range []string{EnvURL, EnvToken, EnvProfile, EnvCredentialStore} {
		t.Setenv(name, "")
	}
	raw := "https://Rancher.Example.com:8443/dashboard/"
	c := &Config{DefaultProfile: "prod", Profiles: map[string]Server{
		"prod": {URL: raw, Provenance: clierr.ProvenanceUserSupplied},
	}}
	p := c.RunProfileFor(Selection{}, RunProfileOptions{})
	require.NotNil(t, p)
	assert.Equal(t, DisplayServerURL(raw), p.URL)
	assert.NotEqual(t, raw, p.URL, "the raw URL is never the object's")

	t.Setenv(EnvURL, "https://other.example.com/x/")
	t.Setenv(EnvToken, "t")
	p = c.RunProfileFor(Selection{}, RunProfileOptions{})
	require.NotNil(t, p)
	assert.Equal(t, DisplayServerURL("https://other.example.com/x/"), p.URL)
	assert.NotEqual(t, "https://other.example.com/x/", p.URL)
}
