package auth

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/ui"
)

// loginFlags are the flags the schema golden lists for auth login, with their
// dashes, and the global flags. The golden is read by path because the
// package holding the schema tests imports this one.
func loginFlags(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "cli", "testdata", "schema.golden.json"))
	require.NoError(t, err)
	var golden struct {
		Commands []struct {
			Name  string `json:"name"`
			Flags []struct {
				Name string `json:"name"`
			} `json:"flags"`
		} `json:"commands"`
		GlobalFlags []struct {
			Name string `json:"name"`
		} `json:"globalFlags"`
	}
	require.NoError(t, json.Unmarshal(raw, &golden))
	flags := map[string]bool{}
	for _, g := range golden.GlobalFlags {
		for _, f := range regexp.MustCompile(`--[a-z][a-z0-9-]*`).FindAllString(g.Name, -1) {
			flags[f] = true
		}
	}
	found := false
	for _, c := range golden.Commands {
		if c.Name == "auth login" {
			found = true
			for _, f := range c.Flags {
				flags["--"+f.Name] = true
			}
		}
	}
	require.True(t, found, "the schema has no auth login")
	return flags
}

var (
	pastedCommandRE = regexp.MustCompile(`(?:` + regexp.QuoteMeta(clierr.Rancher) + `|` + regexp.QuoteMeta(clierr.RancherOwnProfile) + `)[^;]*`)
	flagInProseRE   = regexp.MustCompile(`--[a-z][a-z0-9-]*`)
)

// assertOnlyLoginFlags asserts the prose of text, without its pasted rancher
// commands (which the conformance tests check against their own commands),
// names only flags auth login has.
func assertOnlyLoginFlags(t *testing.T, text string) {
	t.Helper()
	have := loginFlags(t)
	for _, f := range flagInProseRE.FindAllString(pastedCommandRE.ReplaceAllString(text, ""), -1) {
		assert.True(t, have[f], "the text names %s, which auth login does not have: %q", f, text)
	}
}

// refusalKind is a way auth login refuses a sign-in that carries a remedy:
// the --auth-provider value, whether --no-input is given, the code, the
// refusal's own text, and the text that leads to the remedy's command.
type refusalKind struct {
	name     string
	provider string
	noInput  bool
	code     string
	refusal  string
	lead     string
}

const (
	leadTerminal = "; run in a terminal, or to log in with an API token, pipe it to: "
	leadNoInput  = "; run without --no-input, or to log in with an API token, pipe it to: "
	leadAPIToken = "; to log in with an API token, pipe it to: "
)

var refusalKinds = []refusalKind{
	{"no terminal", "localProvider", false, clierr.CodeAuth,
		"interactive login required for auth config local", leadTerminal},
	{"--no-input at the password prompt", "localProvider", true, clierr.CodeAuth,
		"interactive login required for auth config local", leadNoInput},
	{"--no-input for a SAML auth config", "oktaProvider", true, clierr.CodeAuth,
		"interactive login required for auth config okta", leadNoInput},
	{"--no-input for an OAuth auth config", "azureADProvider", true, clierr.CodeAuth,
		"interactive login required for auth config azuread", leadNoInput},
	{"an auth config this CLI cannot sign in with", "corp-gh", true, clierr.CodeCapabilityUnsupported,
		"--auth-provider corp-gh names an auth config this CLI cannot sign in with: corp-gh (githubProvider); " +
			"advertised by the server but not supported by this CLI: githubProvider (server change requested: rancher/rancher#57034); " +
			"to sign in as a user of one of them, create an API token in the Rancher UI and log in with it using auth login --token-stdin",
		leadAPIToken},
}

// refusalServer answers the list of auth configs with one of each kind of
// refusal of refusalKinds. A non-nil fix serves TLS with its certificate.
func refusalServer(t *testing.T, fix *tlsFixture) *httptest.Server {
	t.Helper()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v1-public/authproviders"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"local","type":"localProvider"},{"id":"okta","type":"oktaProvider"},` +
				`{"id":"azuread","type":"azureADProvider"},{"id":"corp-gh","type":"githubProvider"}]}`))
		case r.URL.Path == "/rancherversion":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Version":"v2.20.0"}`))
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewUnstartedServer(h)
	if fix != nil {
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{fix.cert}}
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return srv
}

// serverWithCA is refusalServer for a login that names the server's CA: a TLS
// server with a certificate of its own and the path of a file holding it, or a
// plain server and no path.
func serverWithCA(t *testing.T, private bool) (*httptest.Server, string) {
	t.Helper()
	if !private {
		return refusalServer(t, nil), ""
	}
	fix := selfSignedFixture(t, "127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, []byte(fix.pem), 0o600))
	return refusalServer(t, &fix), caFile
}

func refuse(t *testing.T, dir string, store config.CredStore, in cmdtest.Input, noInput bool) *clierr.Error {
	t.Helper()
	_, err := newPlainLoginCmd(dir, store).Execute(t.Context(), in, ui.New(&bytes.Buffer{}, strings.NewReader(""), noInput, false))
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	return ce
}

// TestAuthLoginRefusalsNameOnlyItsFlagsAndCarryTheirRemedy asserts, for each
// refusal that carries a remedy - no terminal, --no-input, an auth config
// this CLI cannot sign in with - and for each path of auth login, the text
// auth login prints: every flag its prose names is a flag of auth login or a
// global flag (a pasted rancher command is left to the conformance tests),
// and the remedy is there. Paths: a profile that exists, and a new name with
// --url, with and without a private CA, where the piped login names --url
// and the --cacert it was given, ends the message and is the hint. The
// sign-in prompts that refuse after a terminal answered need a prompter that
// can prompt; the token package's tests cover them. Mutations: a flag auth
// login lacks in a lead, or in a text added after the call that adds the
// remedy; the remedy call removed.
func TestAuthLoginRefusalsNameOnlyItsFlagsAndCarryTheirRemedy(t *testing.T) {
	t.Parallel()
	for _, k := range refusalKinds {
		in := func(extra map[string]string, name string) cmdtest.Input {
			str := map[string]string{"auth-provider": k.provider}
			maps.Copy(str, extra)
			return cmdtest.Input{Str: str, Pos: []string{name}}
		}
		t.Run(k.name+", a profile that exists", func(t *testing.T) {
			t.Parallel()
			dir, store := cmdtest.FilePolicyDir(t)
			srv := refusalServer(t, nil)
			seedServer(t, dir, "prod", srv.URL, "", false)
			ce := refuse(t, dir, store, in(nil, "prod"), k.noInput)
			assert.Equal(t, k.code, ce.Code)
			assert.Equal(t, k.refusal+k.lead+pipedLoginHint("prod", srv.URL), ce.Message)
			assert.Equal(t, pipedLoginHint("prod", srv.URL), ce.Hint)
			assertOnlyLoginFlags(t, ce.Message)
		})
		for _, private := range []bool{false, true} {
			name := k.name + ", a new name with --url"
			if private {
				name += ", a private CA"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dir, store := cmdtest.FilePolicyDir(t)
				srv, caFile := serverWithCA(t, private)
				extra := map[string]string{"url": srv.URL}
				want := clierr.NewCommand(config.LoginWords).Arg("new").FlagValue("--url", config.CanonicalServerIdentity(srv.URL))
				if private {
					extra["cacert"] = caFile
					want = want.FlagValue("--cacert", caFile)
				}
				want = want.Flag("--token-stdin")
				ce := refuse(t, dir, store, in(extra, "new"), k.noInput)
				assert.Equal(t, k.code, ce.Code)
				assert.Equal(t, k.refusal+k.lead+want.String(), ce.Message)
				assert.Equal(t, want.String(), ce.Hint, "the login that works, not the one that was refused")
				assertOnlyLoginFlags(t, ce.Message)
			})
		}
	}
}
