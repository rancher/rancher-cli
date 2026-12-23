package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/credhelper"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveCA(t *testing.T) {
	t.Parallel()
	pem := "-----BEGIN CERTIFICATE-----\nabc\n-----END CERTIFICATE-----\n"
	got, err := ResolveCA(pem)
	require.NoError(t, err)
	assert.Equal(t, pem, got, "inline PEM passes through")

	dir := t.TempDir()
	path := filepath.Join(dir, "ca.pem")
	require.NoError(t, os.WriteFile(path, []byte(pem), 0600))
	got, err = ResolveCA(path)
	require.NoError(t, err)
	assert.Equal(t, pem, got, "path is read to PEM")

	got, err = ResolveCA("")
	require.NoError(t, err)
	assert.Empty(t, got)
}

// stubStore is a CredStore whose GetToken returns a fixed token/error, for
// exercising Effective's credential-store error handling.
type stubStore struct {
	token    string
	tokenErr error
}

func (s stubStore) GetToken(ServerRef) (string, error) { return s.token, s.tokenErr }
func (s stubStore) SetToken(ServerRef, string) error   { return nil }
func (s stubStore) SetTokenWithOutcome(ServerRef, string, PriorCredential) (CommitOutcome, error) {
	return CommitOutcome{Backend: clierr.BackendFile, State: CommitCommitted, PriorSource: clierr.PriorNone}, nil
}
func (s stubStore) DeleteToken(ServerRef) error { return nil }
func (s stubStore) GetCachedCred(string, *CacheAnchor) (string, time.Time, error) {
	return "", time.Time{}, nil
}
func (s stubStore) GetCachedCredDetail(string, *CacheAnchor) (CachedCredDetail, error) {
	return CachedCredDetail{}, ErrNoToken
}
func (s stubStore) MarkCachedCredReady(string, string, string) (bool, error) { return false, nil }

func (s stubStore) ClaimCachedCredCheck(string, string, time.Duration) (bool, error) {
	return false, nil
}
func (s stubStore) MarkCachedCredRefused(string, string, RefusedAnswer, bool) (bool, error) {
	return false, nil
}
func (s stubStore) ClearCachedCredRefused(string, string) (bool, error) { return false, nil }
func (s stubStore) ReplaceRefusedCachedCred(string, ReplaceRequest) (ReplaceResult, error) {
	return ReplaceKeyChanged, nil
}
func (s stubStore) SetCachedCred(string, string, time.Time, string, string, string, CacheBinding) error {
	return nil
}
func (s stubStore) DeleteAllCachedCreds(...string) error                                { return nil }
func (s stubStore) ListCachedCreds() ([]CachedCredInfo, error)                          { return nil, nil }
func (s stubStore) HoldCachedCreds(func([]CachedRecord, []*CacheReadError) error) error { return nil }
func (s stubStore) DeleteCachedCredsIfUnchanged(map[string]string) ([]string, []string, error) {
	return nil, nil, nil
}
func (s stubStore) ResolvedBackend() (string, bool) { return "", true }

func TestEffectiveSurfacesStoreError(t *testing.T) {
	t.Parallel()
	c := &Config{
		DefaultProfile: "acme",
		Profiles:       map[string]Server{"acme": {URL: "https://r.ex"}},
	}
	t.Run("non-ErrNoToken failure surfaces as credential store error", func(t *testing.T) {
		t.Parallel()
		_, err := c.Effective(stubStore{tokenErr: errors.New("keyring: dbus unavailable")})
		require.Error(t, err)
		assert.ErrorContains(t, err, "credential store:")
	})
	t.Run("ErrNoToken leaves an empty token and no error", func(t *testing.T) {
		t.Parallel()
		eff, err := c.Effective(stubStore{tokenErr: ErrNoToken})
		require.NoError(t, err)
		assert.Empty(t, eff.Token)
	})
}

func TestEffectiveFromFile(t *testing.T) {
	store := NewFileStore(t.TempDir())
	require.NoError(t, store.SetToken(ServerRef{Name: "acme"}, "id:secret"))
	c := &Config{
		DefaultProfile: "acme",
		Profiles:       map[string]Server{"acme": {URL: "https://r.ex", CA: "PEM"}},
	}
	t.Run("file values", func(t *testing.T) {
		eff, err := c.Effective(store)
		require.NoError(t, err)
		assert.Equal(t, "https://r.ex", eff.URL)
		assert.Equal(t, "id:secret", eff.Token)
	})
	t.Run("env token bypasses store and overrides", func(t *testing.T) {
		t.Setenv("RANCHER_CLI_TOKEN", "env-id:env-secret")
		eff, err := c.Effective(store)
		require.NoError(t, err)
		assert.Equal(t, "env-id:env-secret", eff.Token)
	})
}

// A RANCHER_CLI_URL override pointing at a DIFFERENT server than
// the stored context's must never carry that stored server's CA or display
// name into the new Effective - every command through Effective (get,
// create, patch, delete, auth status, kubeconfig) shares this one choke
// point, not just kubeconfig.
// An explicit default port (:443 https, :80 http) spelled out
// on one side and omitted on the other is the same server, not divergence -
// the third normalization axis to recur here (after case, then trailing
// slash), asserted in one exported matrix so a fourth lands in one place too.
func TestSameServerURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		a, b string
		want bool
	}{
		{"identical", "https://r.ex", "https://r.ex", true},
		{"trailing slash", "https://r.ex", "https://r.ex/", true},
		{"scheme case", "HTTPS://r.ex", "https://r.ex", true},
		{"host case", "https://R.EX", "https://r.ex", true},
		{"different host", "https://r.ex", "https://other.ex", false},
		{"different scheme", "https://r.ex", "http://r.ex", false},

		{"implicit vs explicit default https port", "https://r.ex", "https://r.ex:443", true},
		{"implicit vs explicit default http port", "http://r.ex", "http://r.ex:80", true},
		{"explicit non-default port vs none", "https://r.ex", "https://r.ex:8443", false},
		{"explicit default port on the wrong scheme is not default", "https://r.ex:80", "https://r.ex", false},
		{"both explicit default port", "https://r.ex:443", "https://r.ex:443", true},
		{"both explicit same non-default port", "https://r.ex:8443", "https://r.ex:8443", true},

		{"IPv6 no port both sides", "https://[::1]", "https://[::1]", true},
		{"IPv6 implicit vs explicit default port", "https://[::1]", "https://[::1]:443", true},
		{"IPv6 explicit non-default port vs none", "https://[::1]", "https://[::1]:8443", false},
		{"IPv6 both explicit same non-default port", "https://[::1]:8443", "https://[::1]:8443", true},

		{"empty vs non-empty (no stored context)", "https://r.ex", "", false},
		{"both empty", "", "", true},
		{"malformed falls back to exact equality - mismatch", "not a url: ::", "https://r.ex", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, SameServerURL(tt.a, tt.b), "%q vs %q", tt.a, tt.b)
		})
	}
}

func TestEffectiveClearsCAAndNameOnDivergentEnvURL(t *testing.T) {
	store := NewFileStore(t.TempDir())
	require.NoError(t, store.SetToken(ServerRef{Name: "prod"}, "id:secret"))
	c := &Config{
		DefaultProfile: "prod",
		Profiles:       map[string]Server{"prod": {URL: "https://prod.example.com", CA: "PROD-CA"}},
	}

	t.Run("divergent RANCHER_CLI_URL clears the stored CA and server name", func(t *testing.T) {
		t.Setenv("RANCHER_CLI_URL", "https://staging.example.com")
		eff, err := c.Effective(store)
		require.NoError(t, err)
		assert.Equal(t, "https://staging.example.com", eff.URL)
		assert.Empty(t, eff.CA, "must never pair the stored CA with a server it was never issued for")
		assert.Empty(t, eff.ServerName, "must not carry the stored display name to a different server")
	})

	t.Run("RANCHER_CLI_CACERT still applies after a divergent RANCHER_CLI_URL clears the stored CA", func(t *testing.T) {
		t.Setenv("RANCHER_CLI_URL", "https://staging.example.com")
		t.Setenv("RANCHER_CLI_CACERT", "STAGING-CA")
		eff, err := c.Effective(store)
		require.NoError(t, err)
		assert.Equal(t, "STAGING-CA", eff.CA)
	})

	t.Run("trailing slash on the same server is not divergence", func(t *testing.T) {
		t.Setenv("RANCHER_CLI_URL", "https://prod.example.com/")
		eff, err := c.Effective(store)
		require.NoError(t, err)
		assert.Equal(t, "PROD-CA", eff.CA, "same server (trailing slash) must keep the stored CA")
		assert.Equal(t, "prod", eff.ServerName)
	})

	t.Run("case-different scheme/host on the same server is not divergence", func(t *testing.T) {
		t.Setenv("RANCHER_CLI_URL", "HTTPS://PROD.example.com")
		eff, err := c.Effective(store)
		require.NoError(t, err)
		assert.Equal(t, "PROD-CA", eff.CA)
		assert.Equal(t, "prod", eff.ServerName)
	})

	t.Run("no RANCHER_CLI_URL at all is unaffected", func(t *testing.T) {
		eff, err := c.Effective(store)
		require.NoError(t, err)
		assert.Equal(t, "PROD-CA", eff.CA)
		assert.Equal(t, "prod", eff.ServerName)
	})
}

func TestEffectiveEnvOnlyNoFile(t *testing.T) {
	t.Setenv("RANCHER_CLI_URL", "https://env.ex")
	t.Setenv("RANCHER_CLI_TOKEN", "id:sec")
	eff, err := (&Config{}).Effective(NewFileStore(t.TempDir()))
	require.NoError(t, err)
	assert.Equal(t, "https://env.ex", eff.URL)
	assert.Equal(t, "id:sec", eff.Token)
}

// TestEffectiveUnsupportedSchemeSkipsStore asserts that
// Config.Effective never reads the
// credential store when the configured server URL uses an unsupported scheme.
// The token is left empty and no error is returned; the helper is never invoked.
func TestEffectiveUnsupportedSchemeSkipsStore(t *testing.T) {
	cfg := effectiveTestConfig("prod", "ftp://host")
	st := &recordingStore{name: "prod", token: "stored-token"}
	eff, err := cfg.Effective(st)
	require.NoError(t, err, "unsupported scheme must not cause an error from Effective")
	assert.Empty(t, eff.Token, "ftp:// URL must not trigger a store read")
	assert.Zero(t, st.getCalls, "store.GetToken must not be called for unsupported schemes")
}

// TestResolveDirWindowsDefault exercises the GOOS=windows final-fallback
// branch cross-platform via the goos seam: with no flag/env/XDG, the
// default must be os.UserConfigDir()/rancher (=%APPDATA%\rancher on a
// real Windows host) instead of ~/.config/rancher.
func TestResolveDirWindowsDefault(t *testing.T) {
	t.Setenv(EnvConfigDir, "")
	t.Setenv("XDG_CONFIG_HOME", "")
	orig := goos
	goos = "windows"
	t.Cleanup(func() { goos = orig })

	got, err := ResolveDir("")
	require.NoError(t, err)
	ucd, err := os.UserConfigDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(ucd, "rancher"), got)
}

// TestResolveDirWindowsPrecedenceUnchanged asserts that the Windows branch
// sits BELOW flag/env/XDG: an explicit XDG_CONFIG_HOME still wins.
func TestResolveDirWindowsPrecedenceUnchanged(t *testing.T) {
	t.Setenv(EnvConfigDir, "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))
	orig := goos
	goos = "windows"
	t.Cleanup(func() { goos = orig })

	got, err := ResolveDir("")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "rancher"), got)
}

// TestResolveDirWithSourceCanonical asserts that every source yields an
// absolute, cleaned path and names itself, whatever the caller's working
// directory and however the value is spelled.
func TestResolveDirWithSourceCanonical(t *testing.T) {
	work := t.TempDir()

	cases := []struct {
		name       string
		flag       string
		env        string
		xdg        string
		wantSource DirSource
		wantDir    func() string
	}{
		{
			name:       "relative flag from another working directory",
			flag:       "./x",
			wantSource: DirSourceFlag,
			wantDir:    func() string { return filepath.Join(work, "x") },
		},
		{
			name:       "flag with a redundant element",
			flag:       filepath.Join("x", "..", "x"),
			wantSource: DirSourceFlag,
			wantDir:    func() string { return filepath.Join(work, "x") },
		},
		{
			name:       "flag with a trailing separator",
			flag:       "x" + string(filepath.Separator),
			wantSource: DirSourceFlag,
			wantDir:    func() string { return filepath.Join(work, "x") },
		},
		{
			name:       "relative variable",
			env:        "y",
			wantSource: DirSourceEnv,
			wantDir:    func() string { return filepath.Join(work, "y") },
		},
		{
			name:       "xdg joins rancher",
			xdg:        filepath.Join(work, "xdg"),
			wantSource: DirSourceXDG,
			wantDir:    func() string { return filepath.Join(work, "xdg", "rancher") },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(work)
			t.Setenv(EnvConfigDir, tc.env)
			t.Setenv("XDG_CONFIG_HOME", tc.xdg)

			dir, source, err := ResolveDirWithSource(tc.flag)
			require.NoError(t, err)
			assert.Equal(t, tc.wantSource, source)
			assert.Equal(t, tc.wantDir(), dir)
			assert.True(t, filepath.IsAbs(dir))
		})
	}
}

// TestResolveDirWithSourceDefault asserts the fourth source: with none of
// the CLI's three inputs set, the platform default answers and names
// itself.
func TestResolveDirWithSourceDefault(t *testing.T) {
	t.Setenv(EnvConfigDir, "")
	t.Setenv("XDG_CONFIG_HOME", "")

	dir, source, err := ResolveDirWithSource("")
	require.NoError(t, err)
	assert.Equal(t, DirSourceDefault, source)

	def, err := PlatformDefaultDir()
	require.NoError(t, err)
	assert.Equal(t, def, dir)
}

// skipWithoutSymlinks skips a test that needs symlinks or real permission
// bits, neither of which an unprivileged Windows run provides.
func skipWithoutSymlinks(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlinks and permission bits need a privileged Windows run")
	}
}

// TestResolveDirWithSourceKeepsSymlink asserts that a directory reached
// through a symlink keeps the spelling the caller used: the canonical
// value is absolute and cleaned, never resolved through links.
func TestResolveDirWithSourceKeepsSymlink(t *testing.T) {
	skipWithoutSymlinks(t)
	t.Setenv(EnvConfigDir, "")
	t.Setenv("XDG_CONFIG_HOME", "")

	base := t.TempDir()
	target := filepath.Join(base, "target")
	require.NoError(t, os.Mkdir(target, 0700))
	link := filepath.Join(base, "link")
	require.NoError(t, os.Symlink(target, link))

	dir, source, err := ResolveDirWithSource(link)
	require.NoError(t, err)
	assert.Equal(t, DirSourceFlag, source)
	assert.Equal(t, link, dir)
}

// TestPlatformDefaultDirIgnoresCLIInputs asserts that the default is
// computed with the CLI's own three inputs cleared, so a run under a flag
// or a variable can still ask where the default would be.
func TestPlatformDefaultDirIgnoresCLIInputs(t *testing.T) {
	t.Setenv(EnvConfigDir, "")
	t.Setenv("XDG_CONFIG_HOME", "")
	want, err := PlatformDefaultDir()
	require.NoError(t, err)

	t.Setenv(EnvConfigDir, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	got, err := PlatformDefaultDir()
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// pointDefaultDirAtTempDir sends the platform default directory into a
// temporary tree, so a test that has to create the default cannot touch
// the real one. Each platform reads a different variable for it: HOME
// everywhere else, %APPDATA% on Windows, which is what os.UserConfigDir
// answers from. USERPROFILE and LOCALAPPDATA ride along because the same
// Windows process derives them from the same profile.
func pointDefaultDirAtTempDir(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
}

// TestIsDefaultDir asserts the comparison that decides whether a
// directory has to be recorded: the default itself and any spelling that
// reaches it answer true, another directory answers false.
func TestIsDefaultDir(t *testing.T) {
	t.Setenv(EnvConfigDir, "")
	t.Setenv("XDG_CONFIG_HOME", "")
	pointDefaultDirAtTempDir(t)

	def, err := PlatformDefaultDir()
	require.NoError(t, err)

	isDefault, err := IsDefaultDir(def)
	require.NoError(t, err)
	assert.True(t, isDefault)

	other := t.TempDir()
	isDefault, err = IsDefaultDir(other)
	require.NoError(t, err)
	assert.False(t, isDefault)

	t.Run("a symlink to the default directory is the default directory", func(t *testing.T) {
		skipWithoutSymlinks(t)
		require.NoError(t, os.MkdirAll(def, 0700))
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink(def, link))
		isDefault, err := IsDefaultDir(link)
		require.NoError(t, err)
		assert.True(t, isDefault)
	})
}

// effectiveTestConfig is a one-server config with the current-server pointer set.
func effectiveTestConfig(name, url string) *Config {
	return &Config{
		DefaultProfile: name,
		Profiles:       map[string]Server{name: {URL: url}},
	}
}

// recordingStore serves one token and counts GetToken calls; the other
// CredStore methods are inherited from an embedded file store that is never
// reached in these tests.
type recordingStore struct {
	CredStore
	name, token string
	getCalls    int
}

func (r *recordingStore) GetToken(ref ServerRef) (string, error) {
	r.getCalls++
	if ref.Name == r.name {
		return r.token, nil
	}
	return "", ErrNoToken
}

// failingStore errors on every token read - stands in for a broken helper.
type failingStore struct{ CredStore }

func (failingStore) GetToken(ServerRef) (string, error) {
	return "", errors.New("helper exploded")
}

func TestEffectiveEnvTokenSkipsStore(t *testing.T) {
	t.Setenv(EnvToken, "env-id:env-secret")
	cfg := effectiveTestConfig("prod", "https://rancher.example.com")
	eff, err := cfg.Effective(failingStore{})
	require.NoError(t, err, "env token must bypass the store entirely")
	assert.Equal(t, "env-id:env-secret", eff.Token)
}

func TestEffectiveDivergentURLDoesNotReadStoredToken(t *testing.T) {
	t.Setenv(EnvURL, "https://other.example.com")
	cfg := effectiveTestConfig("prod", "https://rancher.example.com")
	st := &recordingStore{name: "prod", token: "stored-id:stored-secret"}
	eff, err := cfg.Effective(st)
	require.NoError(t, err)
	assert.Empty(t, eff.Token, "stored token must not leak to a divergent host")
	assert.Zero(t, st.getCalls, "store must not be read at all on divergence")
}

func TestEffectiveEquivalentURLStillReadsToken(t *testing.T) {
	t.Setenv(EnvURL, "HTTPS://RANCHER.example.com:443")
	cfg := effectiveTestConfig("prod", "https://rancher.example.com")
	st := &recordingStore{name: "prod", token: "stored-id:stored-secret"}
	eff, err := cfg.Effective(st)
	require.NoError(t, err)
	assert.Equal(t, "stored-id:stored-secret", eff.Token)
}

func TestSameServerURLMatchesCanonicalForm(t *testing.T) {
	t.Parallel()
	// Equivalence per SameServerURL must be exactly equality of
	// credhelper.CanonicalServerURL outputs - one algorithm, no drift.
	a, b := "HTTPS://EXAMPLE.com:443/path", "https://example.com"
	ca, err := credhelper.CanonicalServerURL(a)
	require.NoError(t, err)
	cb, err := credhelper.CanonicalServerURL(b)
	require.NoError(t, err)
	assert.Equal(t, ca, cb)
	assert.True(t, SameServerURL(a, b))
	// Malformed inputs fall back to exact equality.
	assert.True(t, SameServerURL("not a url", "not a url"))
	assert.False(t, SameServerURL("not a url", "https://example.com"))
}

// TestEffectiveKeepsKnownServersWithResolvedContext asserts the server
// inventory survives context resolution: the resolved-context branch used
// to rebuild eff as a struct literal, zeroing KnownServers. The inventory
// must be present in BOTH states - resolved
// context and no context - because kube.RESTConfig consumes it exactly when
// the URL came out empty (e.g. a hand-edited server entry with no URL).
func TestEffectiveKeepsKnownServersWithResolvedContext(t *testing.T) {
	store := NewFileStore(t.TempDir())
	c := &Config{
		DefaultProfile: "acme",
		Profiles: map[string]Server{
			"acme":  {URL: "https://r.ex"},
			"other": {URL: "https://o.ex"},
		},
	}
	eff, err := c.Effective(store)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"acme": "https://r.ex", "other": "https://o.ex"},
		eff.KnownProfiles, "inventory survives the resolved-context branch")

	c.DefaultProfile = ""
	eff, err = c.Effective(store)
	require.NoError(t, err)
	assert.Equal(t, "", eff.URL)
	assert.Len(t, eff.KnownProfiles, 2, "inventory present when no default profile resolves")
}

// TestEffectiveConnectionMatchesEffectiveWithoutTheCredential asserts that
// EffectiveConnection resolves the name, URL, CA and inventory exactly as
// Effective does, environment overrides included, and reads no credential: it
// takes no store, so a store that fails every read cannot affect it.
func TestEffectiveConnectionMatchesEffectiveWithoutTheCredential(t *testing.T) {
	c := &Config{
		DefaultProfile: "prod",
		Profiles: map[string]Server{
			"prod":    {URL: "https://prod.example.com", CA: "PROD-CA"},
			"prod-eu": {URL: "https://eu.example.com"},
		},
	}
	cases := []struct {
		name string
		env  map[string]string
	}{
		{name: "the current server alone"},
		{name: "a divergent URL clears the CA and name", env: map[string]string{"RANCHER_CLI_URL": "https://staging.example.com"}},
		{name: "the same URL keeps them", env: map[string]string{"RANCHER_CLI_URL": "https://prod.example.com/"}},
		{name: "a CA from the environment", env: map[string]string{"RANCHER_CLI_CACERT": "ENV-CA"}},
		{name: "a token in the environment does not change the connection", env: map[string]string{"RANCHER_CLI_TOKEN": "id:secret"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"RANCHER_CLI_URL", "RANCHER_CLI_CACERT", "RANCHER_CLI_TOKEN"} {
				t.Setenv(k, tc.env[k])
			}
			full, err := c.Effective(stubStore{token: "tok"})
			require.NoError(t, err)
			conn := c.EffectiveConnection()
			assert.Equal(t, full.ServerName, conn.ServerName)
			assert.Equal(t, full.URL, conn.URL)
			assert.Equal(t, full.CA, conn.CA)
			assert.Equal(t, full.CASource, conn.CASource)
			assert.Equal(t, full.KnownProfiles, conn.KnownProfiles)
			assert.Equal(t, full.KnownPluginLogins, conn.KnownPluginLogins)
			assert.Equal(t, full.ServersWithCA, conn.ServersWithCA)
			assert.Empty(t, conn.Token, "the connection carries no credential")
		})
	}
}

// TestEffectiveRefusesAnUnusableURLBeforeAnyStoreRead asserts that a current
// server entry whose URL holds userinfo or does not parse is refused with
// Effective{} and the refusal, before the token variable and before any read
// of the credential store (a stored token is never fetched, and an exec
// helper never runs, for a URL no command may use).
func TestEffectiveRefusesAnUnusableURLBeforeAnyStoreRead(t *testing.T) {
	for _, raw := range []string{"https://u:pwzq7@hostzq7", "https://hostzq7:abc", "hostzq7:8443"} {
		for _, token := range []string{"", "id:sec"} {
			t.Run(raw+"/"+token, func(t *testing.T) {
				t.Setenv(EnvURL, "")
				t.Setenv(EnvToken, token)
				st := &recordingStore{name: "prod", token: "stored-token"}
				eff, err := effectiveTestConfig("prod", raw).Effective(st)
				require.Error(t, err)
				assert.Equal(t, Effective{}, eff)
				assert.Zero(t, st.getCalls, "the credential store is never read")
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Contains(t, ce.Message, "the server URL in profile 'prod' cannot be used: ")
				assert.NotContains(t, ce.Message, "pwzq7")
				assert.NotContains(t, ce.Message, "hostzq7")
			})
		}
	}
}

// TestEffectiveChecksOnlyTheURLThatWins asserts that a bad entry URL under a
// good RANCHER_CLI_URL is never refused, a good entry under a bad variable
// is refused naming the variable, and EffectiveConnection records the
// refusal in URLErr beside the connection it still fills.
func TestEffectiveChecksOnlyTheURLThatWins(t *testing.T) {
	t.Setenv(EnvToken, "id:sec")
	t.Setenv(EnvURL, "https://good.ex")
	eff, err := effectiveTestConfig("prod", "https://u:pwzq7@hostzq7").Effective(&recordingStore{})
	require.NoError(t, err)
	assert.Equal(t, "https://good.ex", eff.URL)
	require.NoError(t, eff.URLErr)

	t.Setenv(EnvURL, "https://u:pwzq7@hostzq7")
	conn := effectiveTestConfig("prod", "https://good.ex").EffectiveConnection()
	require.Error(t, conn.URLErr)
	require.ErrorContains(t, conn.URLErr, "the server URL in "+EnvURL+" cannot be used: ")
	assert.Equal(t, "https://u:pwzq7@hostzq7", conn.URL, "the connection is filled as before")
	_, err = effectiveTestConfig("prod", "https://good.ex").Effective(&recordingStore{})
	require.ErrorContains(t, err, "the server URL in "+EnvURL+" cannot be used: ")
	assert.NotContains(t, err.Error(), "pwzq7")
}
