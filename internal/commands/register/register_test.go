package register

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testfs"
)

func TestCanonicalizeServerURLNormalizes(t *testing.T) {
	canonical, err := CanonicalizeServerURL("HTTPS://Example.com:443/ignored", "")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com", canonical)
}

func TestCanonicalizeServerURLInvalidURL(t *testing.T) {
	_, err := CanonicalizeServerURL("not-a-url", "")
	ce, ok := err.(*clierr.Error)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
}

// TestCanonicalizeServerURLRefusesAndLeavesTheURLOut asserts that a URL with
// userinfo, one that does not parse and one with an unsupported scheme are
// refused as VALIDATION, that the message names where the URL came from (--url,
// or the stored entry) and that no part of the URL appears in it.
func TestCanonicalizeServerURLRefusesAndLeavesTheURLOut(t *testing.T) {
	const canary = "CaNaRy-9x"
	const (
		userinfo = "it holds a user name or password"
		badPort  = "it is not a valid URL"
		noScheme = "it must be absolute (scheme://host)"
		scheme   = "its scheme is not http or https"
	)
	for _, tc := range []struct{ name, raw, reason string }{
		{"userinfo", "https://u:" + canary + "@rancher.invalid", userinfo},
		{"a user name alone", "https://" + canary + "@rancher.invalid", userinfo},
		{"userinfo and a bad port", "https://u:" + canary + "@rancher.invalid:abc", badPort},
		{"a slash in the password", "https://u:CaNaRy/9x@rancher.invalid:abc", badPort},
		{"no scheme", "u:" + canary + "@rancher.invalid:1", noScheme},
		{"a scheme-relative URL", "//u:" + canary + "@rancher.invalid", userinfo},
		{"an unsupported scheme", "ftp://rancher.invalid/" + canary, scheme},
	} {
		repair := "give a URL like https://host, without a user name or password"
		if tc.reason == scheme {
			repair = "use http:// or https://"
		}
		for _, entry := range []string{"", "prod"} {
			t.Run(tc.name+" "+entry, func(t *testing.T) {
				_, err := CanonicalizeServerURL(tc.raw, entry)
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				if entry == "" {
					assert.Equal(t, "the server URL in --url cannot be used: "+tc.reason+"; "+repair, ce.Message)
				} else {
					assert.Equal(t, "the server URL in profile 'prod' cannot be used: "+tc.reason+"; "+moveText("prod"), ce.Message)
				}
				lower := strings.ToLower(ce.Message)
				for _, part := range []string{"canary", "rancher.invalid"} {
					assert.NotContains(t, lower, part)
				}
			})
		}
	}
}

// TestCanonicalizeServerURLRefusesAnAtSignAfterTheHost asserts that a URL
// with an @ after the host (in the path, the query or the fragment) is
// refused as VALIDATION with exit status 2, with the repair of the origin it
// came from, and that no part of the URL after the host appears in the
// message or the hint.
func TestCanonicalizeServerURLRefusesAnAtSignAfterTheHost(t *testing.T) {
	const reason = "it holds an @ after the host, which usually means a password with a /, ? or # in it"
	for _, tc := range []struct{ name, raw, after string }{
		{"a password with a slash", "https://admin:1234/CaNaRy-9x@rancher.invalid", "CaNaRy-9x"},
		{"a password with a question mark", "https://admin:1234?CaNaRy-9x@rancher.invalid", "CaNaRy-9x"},
		{"a password with a hash", "https://admin:1234#CaNaRy-9x@rancher.invalid", "CaNaRy-9x"},
		{"an at sign in the path", "https://rancher.invalid/CaNaRy-9x@x", "CaNaRy-9x"},
		{"an at sign in the query", "https://rancher.invalid/?e=CaNaRy-9x@x", "CaNaRy-9x"},
		{"an at sign in the fragment", "https://rancher.invalid/#CaNaRy-9x@x", "CaNaRy-9x"},
	} {
		for _, entry := range []string{"", "prod"} {
			t.Run(tc.name+" "+entry, func(t *testing.T) {
				_, err := CanonicalizeServerURL(tc.raw, entry)
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Equal(t, 2, ce.ExitCode())
				if entry == "" {
					assert.Equal(t, "the server URL in --url cannot be used: "+reason+
						"; give a URL like https://host, without a user name or password", ce.Message)
				} else {
					assert.Equal(t, "the server URL in profile 'prod' cannot be used: "+reason+"; "+moveText("prod"), ce.Message)
				}
				for _, text := range []string{ce.Message, ce.Hint} {
					assert.NotContains(t, text, tc.after)
					assert.NotContains(t, text, "rancher.invalid")
					assert.NotContains(t, text, "1234")
					assert.NotContains(t, text, "admin")
				}
			})
		}
	}
}

// TestPrepareRegistrationRejectsUnsupportedScheme asserts that a scheme
// CanonicalServerURL accepts but config.Effective's credential-read path
// would later refuse (anything but http/https) must never reach a
// committed entry or token - it would otherwise commit successfully and
// then silently withhold the stored credential on every later command,
// surfacing as an unexplained NOT_LOGGED_IN.
func TestPrepareRegistrationRejectsUnsupportedScheme(t *testing.T) {
	_, err := Prepare(context.Background(), nil, "ftp://host", "")
	ce, ok := err.(*clierr.Error)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, "the server URL in --url cannot be used: its scheme is not http or https; use http:// or https://", ce.Message)
}

func TestPrepareRegistrationResolvesPathCAOnlyForHTTPS(t *testing.T) {
	path := cmdtest.WriteCAFile(t, cmdtest.CAPem1)

	p, err := Prepare(context.Background(), nil, "https://example.com", path)
	require.NoError(t, err)
	assert.Equal(t, cmdtest.CAPem1, p.CABytes)

	p2, err := Prepare(context.Background(), nil, "http://example.com", path)
	require.NoError(t, err)
	assert.Empty(t, p2.CABytes, "a stale/unreadable stored CA path must never break an http registration")
}

func TestPrepareRegistrationTLSTrustIsFatal(t *testing.T) {
	fatal := clierr.New(clierr.CodeTLSTrust, "untrusted")
	preflight := func(context.Context, string, string) (string, error) { return "", fatal }
	_, err := Prepare(context.Background(), preflight, "https://example.com", "")
	assert.Same(t, fatal, err)
}

func TestPrepareRegistrationVersionWarning(t *testing.T) {
	preflight := func(context.Context, string, string) (string, error) { return "2.10.0", nil }
	p, err := Prepare(context.Background(), preflight, "https://example.com", "")
	require.NoError(t, err)
	assert.Contains(t, p.VersionWarning, config.MinRancherVersion)
}

func TestPrepareRegistrationUnknownVersionOnConnectivityFailure(t *testing.T) {
	// TLSPreflight's own warn-only posture: a connectivity failure
	// returns ("", nil), never an error.
	preflight := func(context.Context, string, string) (string, error) { return "", nil }
	p, err := Prepare(context.Background(), preflight, "https://example.com", "")
	require.NoError(t, err)
	assert.Equal(t, config.UnknownServerVersionWarning, p.VersionWarning)
}

// --- commitCreate ---

// TestCheckGivenCAConflictHintsCacert asserts that another CA for a profile
// at the same URL hints auth set-server-ca with --cacert, never --url.
func TestCheckGivenCAConflictHintsCacert(t *testing.T) {
	path := writeCAFile(t, cmdtest.CAPem2)
	probe := Probe{CanonicalURL: "https://qa1.example.com", CASelector: path, CABytes: cmdtest.CAPem2}

	_, err := CheckGivenCA("qa1", config.Server{URL: "https://qa1.example.com", CA: cmdtest.CAPem1}, probe)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.Contains(t, ce.Message, "has a different CA saved")
	assert.Equal(t, clierr.RancherOwnProfile+" auth set-server-ca 'qa1' --cacert "+clierr.ShellQuote(path), ce.Hint)
}

// moveText is the text that closes the refusal of the URL of profile name: the
// two commands that move the profile to a new address.
func moveText(name string) string {
	return clierr.Text(clierr.Lead("<url> is the server's address; move the profile to it with: "),
		clierr.NewSequence().
			Then("", clierr.NewCommand(config.DeleteProfileWords).Arg(name)).
			Then("then ", clierr.NewCommand(config.LoginWords).Arg(name).FlagText(" --url <url>")))
}

// writeCAFile writes pem to a file in a temporary directory and returns its
// path.
func writeCAFile(t *testing.T, pem string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(path, []byte(pem), 0o600))
	return path
}

// TestCheckGivenCAConflictLeavesOutTheCommandForACASelectorThatCannotBePrinted
// asserts that a --cacert selector that holds a PEM (its newlines cannot be
// printed in a command), a quote, a right single quotation mark, a zero width
// space or two backslashes leaves the set-server-ca command out: no hint, the
// conflict message kept, and the note once.
func TestCheckGivenCAConflictLeavesOutTheCommandForACASelectorThatCannotBePrinted(t *testing.T) {
	dir := t.TempDir()
	filePath := func(t *testing.T, name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(cmdtest.CAPem2), 0o600))
		return path
	}
	for name, selector := range map[string]func(t *testing.T) string{
		"an inline PEM":            func(*testing.T) string { return cmdtest.CAPem2 },
		"a quote":                  func(t *testing.T) string { t.Helper(); return filePath(t, "it's.pem") },
		"a right single quotation": func(t *testing.T) string { t.Helper(); return filePath(t, "it\u2019s.pem") },
		"a zero width space":       func(t *testing.T) string { t.Helper(); return filePath(t, "ca\u200b.pem") },
		"two backslashes": func(t *testing.T) string {
			t.Helper()
			testfs.SkipOnWindows(t, "a backslash is a path separator")
			return filePath(t, `a\\b.pem`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			probe := Probe{CanonicalURL: "https://qa1.example.com", CASelector: selector(t), CABytes: cmdtest.CAPem2}
			_, err := CheckGivenCA("qa1", config.Server{URL: "https://qa1.example.com", CA: cmdtest.CAPem1}, probe)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			require.Equal(t, clierr.CodeConflict, ce.Code, ce.Message)
			assert.Empty(t, ce.Hint)
			assert.Contains(t, ce.Message, "has a different CA saved")
			assert.NotContains(t, ce.Message, "auth set-server-ca")
			assert.Equal(t, 1, strings.Count(ce.Message, clierr.LeftOutNote))
			assert.True(t, strings.HasSuffix(ce.Message, "; to log in to another server, use a different profile name; "+clierr.LeftOutNote), ce.Message)
		})
	}
}

// TestCheckGivenCAConflictHintsClearCacert asserts the system-roots case:
// set-server-ca has no --cacert "" spelling, so the hint is --clear-cacert.
func TestCheckGivenCAConflictHintsClearCacert(t *testing.T) {
	_, err := CheckGivenCA("qa1", config.Server{URL: "https://qa1.example.com", CA: "/old.pem"},
		Probe{CanonicalURL: "https://qa1.example.com", CASelector: ""})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.Equal(t, clierr.RancherOwnProfile+" auth set-server-ca 'qa1' --clear-cacert", ce.Hint)
}

// TestRecheckCAReportsAChangedOrMissingCAFile asserts that RecheckCA holds
// for a CA file whose bytes are those the probe used, and fails for one
// rewritten or removed since the probe.
func TestRecheckCAReportsAChangedOrMissingCAFile(t *testing.T) {
	probeOf := func(path string) Probe {
		return Probe{CanonicalURL: "https://qa1.example.com", CASelector: path, CABytes: cmdtest.CAPem1}
	}
	t.Run("unchanged", func(t *testing.T) {
		same, err := RecheckCA(probeOf(cmdtest.WriteCAFile(t, cmdtest.CAPem1)))
		require.NoError(t, err)
		assert.True(t, same)
	})
	t.Run("rewritten", func(t *testing.T) {
		path := cmdtest.WriteCAFile(t, cmdtest.CAPem1)
		require.NoError(t, os.WriteFile(path, []byte(cmdtest.CAPem2), 0o600))
		same, _ := RecheckCA(probeOf(path))
		assert.False(t, same)
	})
	t.Run("removed", func(t *testing.T) {
		path := cmdtest.WriteCAFile(t, cmdtest.CAPem1)
		require.NoError(t, os.Remove(path))
		same, err := RecheckCA(probeOf(path))
		assert.False(t, same)
		require.Error(t, err)
	})
	t.Run("system roots", func(t *testing.T) {
		same, err := RecheckCA(Probe{CanonicalURL: "https://qa1.example.com"})
		require.NoError(t, err)
		assert.True(t, same)
	})
}

// TestServerCandidatesAreSortedByName asserts every configured server is a
// candidate, in name order, whatever order the map yields.
func TestServerCandidatesAreSortedByName(t *testing.T) {
	servers := map[string]config.Server{}
	for _, n := range []string{"hotel", "alpha", "golf", "charlie", "echo", "bravo", "foxtrot", "delta"} {
		servers[n] = config.Server{URL: "https://" + n + ".example.com"}
	}
	cands := ServerCandidates(cmdtest.WithEntries(&config.Config{}, servers))
	require.Len(t, cands, 8)
	var ids []string
	for _, c := range cands {
		assert.Equal(t, c.ID, c.Name)
		ids = append(ids, c.ID)
	}
	assert.True(t, slices.IsSorted(ids), "candidates are in name order: %v", ids)
	assert.Equal(t, []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel"}, ids)
}

// TestServerNotFoundCarriesSortedServers asserts the NOT_FOUND error names
// the unknown server and lists every configured one, sorted.
func TestServerNotFoundCarriesSortedServers(t *testing.T) {
	cfg := &config.Config{Profiles: map[string]config.Server{"b": {URL: "https://b"}, "a": {URL: "https://a"}}}
	e := ServerNotFound(cfg, "ghost")
	assert.Equal(t, clierr.CodeNotFound, e.Code)
	require.ErrorContains(t, e, "no profile named 'ghost'")
	assert.Equal(t, []clierr.Candidate{{ID: "a", Name: "a"}, {ID: "b", Name: "b"}}, e.Candidates)
}

// TestCheckGivenCAConflictHintPutsDoubleDashBeforeADashedName asserts the
// CA conflict hint of a profile whose name starts with a dash: the flags
// first and the name after "--".
func TestCheckGivenCAConflictHintPutsDoubleDashBeforeADashedName(t *testing.T) {
	path := writeCAFile(t, cmdtest.CAPem2)
	_, err := CheckGivenCA("-x", config.Server{URL: "https://qa1.example.com", CA: cmdtest.CAPem1},
		Probe{CanonicalURL: "https://qa1.example.com", CASelector: path, CABytes: cmdtest.CAPem2})
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.RancherOwnProfile+" auth set-server-ca --cacert "+clierr.ShellQuote(path)+" -- '-x'", ce.Hint)
}
