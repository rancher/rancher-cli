package token

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// browserSignInServers are a Rancher server that serves an okta and an Azure
// AD auth config, and the identity provider that the Azure AD config uses.
// The Rancher server counts the requests it gets other than the list of auth
// configs; the identity provider counts the connections made to it, because
// the command's own client does not trust its certificate and a request never
// gets past the handshake. Every one starts or continues a sign-in.
type browserSignInServers struct {
	rancher         *httptest.Server
	rancherRequests *atomic.Int32
	idpConnections  *atomic.Int32
}

func newBrowserSignInServers(t *testing.T) browserSignInServers {
	t.Helper()
	s := browserSignInServers{rancherRequests: &atomic.Int32{}, idpConnections: &atomic.Int32{}}
	idp := httptest.NewUnstartedServer(http.NotFoundHandler())
	idp.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			s.idpConnections.Add(1)
		}
	}
	idp.Config.ErrorLog = log.New(io.Discard, "", 0)
	idp.StartTLS()
	t.Cleanup(idp.Close)
	s.rancher = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v1-public/authproviders") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"type":"oktaProvider","id":"okta"},{"type":"azureADProvider","id":"azuread","authUrl":"` + idp.URL + `/authorize","deviceAuthUrl":"` + idp.URL + `/devicecode","tokenUrl":"` + idp.URL + `/token"}]}`))
			return
		}
		s.rancherRequests.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(s.rancher.Close)
	return s
}

// browserSignInFlowRows are the browser sign-ins, as the flags that reach each.
var browserSignInFlowRows = []struct {
	name  string
	extra map[string]string
}{
	{"SAML", map[string]string{"auth-provider": "oktaProvider"}},
	{"OAuth auth-code", map[string]string{"auth-provider": "azureADProvider", "auth-flow": "authcode"}},
	{"OAuth device-code", map[string]string{"auth-provider": "azureADProvider", "auth-flow": "devicecode"}},
}

// TestEveryBrowserSignInIsRefusedWithNoTerminal asserts that with neither
// stdin nor stderr a terminal, and with --no-input, every browser sign-in of
// every command that reaches one is refused as AUTH with the remedies of the
// command, at once, before any request to Rancher or connection to the
// identity provider that starts the sign-in and without opening a browser.
func TestEveryBrowserSignInIsRefusedWithNoTerminal(t *testing.T) {
	isolateIdPCalls(t)
	for _, variant := range []struct {
		name     string
		prompter func(stderr io.Writer) *ui.Prompter
		reason   string
	}{
		{"no terminal", func(stderr io.Writer) *ui.Prompter { return ui.New(stderr, strings.NewReader(""), false, false) }, "this call has no terminal"},
		{"--no-input", func(stderr io.Writer) *ui.Prompter { return ui.New(stderr, strings.NewReader(""), true, true) }, "this call has --no-input"},
	} {
		for _, c := range idpCalls {
			for _, flow := range browserSignInFlowRows {
				t.Run(variant.name+", "+c.name+", "+flow.name, func(t *testing.T) {
					s := newBrowserSignInServers(t)
					opens := &pageOpens{}
					ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
					defer cancel()
					start := time.Now()
					_, _, err := runIdPCallWith(ctx, t, c, s.rancher, flow.extra, opens.open, variant.prompter)
					assert.Zero(t, s.rancherRequests.Load(), "no request to Rancher that starts a sign-in")
					assert.Zero(t, s.idpConnections.Load(), "no connection to the identity provider")
					assert.Empty(t, opens.opened(), "no browser opens")
					assert.Less(t, time.Since(start), 10*time.Second, "the refusal does not wait")
					ce, ok := errors.AsType[*clierr.Error](err)
					require.True(t, ok, "got %v", err)
					assert.Equal(t, clierr.CodeAuth, ce.Code)
					assert.Equal(t, 3, ce.ExitCode())
					require.ErrorContains(t, err, "interactive login required")
					require.ErrorContains(t, err, variant.reason)
					require.ErrorContains(t, err, "--token-stdin", "the remedy of the command")
				})
			}
		}
	}
}

// TestAMistypedAuthFlowIsAValidationErrorWithNoTerminal asserts that a value
// of --auth-flow outside the declared ones is VALIDATION, not the refusal for
// want of a terminal, on every command that signs in: the value is checked
// before the terminal.
func TestAMistypedAuthFlowIsAValidationErrorWithNoTerminal(t *testing.T) {
	isolateIdPCalls(t)
	for _, c := range idpCalls {
		t.Run(c.name, func(t *testing.T) {
			s := newBrowserSignInServers(t)
			_, _, err := runIdPCallWith(t.Context(), t, c, s.rancher, map[string]string{"auth-provider": "azureADProvider", "auth-flow": "devcode"}, noBrowserOpen,
				func(stderr io.Writer) *ui.Prompter { return ui.New(stderr, strings.NewReader(""), false, false) })
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			require.ErrorContains(t, err, "--auth-flow value is not one of")
			assert.NotContains(t, err.Error(), "interactive login required")
		})
	}
}

// TestEveryBrowserSignInWithAPersonWhoSeesTheLinkStarts asserts that with
// stderr as the only terminal, or the pipe of a Cygwin or MSYS terminal, each
// browser sign-in of each command gets past the check: it opens its page or
// sends its first request. The sign-in then fails on the servers this test
// serves, which have no sign-in to finish.
func TestEveryBrowserSignInWithAPersonWhoSeesTheLinkStarts(t *testing.T) {
	isolateIdPCalls(t)
	restore := SetSAMLTimingForTest(time.Second, 5*time.Millisecond)
	t.Cleanup(restore)
	for _, variant := range []struct {
		name     string
		prompter func(stderr io.Writer) *ui.Prompter
	}{
		{"stderr", func(stderr io.Writer) *ui.Prompter {
			return ui.New(stderr, strings.NewReader(""), false, false).WithErrTerminal(true)
		}},
		{"a Cygwin or MSYS terminal pipe", func(stderr io.Writer) *ui.Prompter {
			return ui.New(stderr, strings.NewReader(""), false, false).WithCygwinTerminal(func() bool { return true })
		}},
	} {
		for _, c := range idpCalls {
			for _, flow := range browserSignInFlowRows {
				t.Run(variant.name+", "+c.name+", "+flow.name, func(t *testing.T) {
					s := newBrowserSignInServers(t)
					opens := &pageOpens{}
					ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
					defer cancel()
					_, _, err := runIdPCallWith(ctx, t, c, s.rancher, flow.extra, opens.open, variant.prompter)
					assert.NotContains(t, err.Error(), "interactive login required")
					switch flow.name {
					case "SAML":
						assert.Positive(t, s.rancherRequests.Load(), "the sign-in sends its first request")
					case "OAuth auth-code":
						assert.NotEmpty(t, opens.opened(), "the browser opens")
					case "OAuth device-code":
						assert.Positive(t, s.idpConnections.Load(), "the sign-in connects to the identity provider")
					}
				})
			}
		}
	}
}

// TestADeviceCodeSignInOpensOnlyTheCompleteAddressOfItsPage asserts that the
// device-code flow prints its page and code as it always did, and opens the
// verification_uri_complete only when it is https, has no user part and has
// the host and port of the page it printed; that an open that fails prints
// one notice with the reason and the sign-in goes on; and that the page is
// printed before the browser is asked to open.
func TestADeviceCodeSignInOpensOnlyTheCompleteAddressOfItsPage(t *testing.T) {
	t.Parallel()
	const page = "https://login.example/device"
	for _, tc := range []struct {
		name string
		// verification is the page the identity provider gives; page when empty.
		verification string
		complete     string
		openErr      error
		wantOpen     bool
		notice       string
	}{
		{"an address with the host and port of the page", "", page + "?user_code=ABCD", nil, true, ""},
		{"an address with the port of the page written out", "", "https://login.example:443/device?user_code=ABCD", nil, true, ""},
		{"a page with its port written out", "https://login.example:443/device", page + "?user_code=ABCD", nil, true, ""},
		{"a host in another case", "", "https://Login.Example/device?user_code=ABCD", nil, true, ""},
		{"a page with a host in another case", "https://LOGIN.example/device", page + "?user_code=ABCD", nil, true, ""},
		{"a host with a trailing dot", "", "https://login.example./device?user_code=ABCD", nil, true, ""},
		{"a page with a host with a trailing dot", "https://login.example./device", page + "?user_code=ABCD", nil, true, ""},
		{"a host with two trailing dots", "", "https://login.example../device?user_code=ABCD", nil, false, ""},
		{"a port of the page that is not 443", "https://login.example:8443/device", "https://login.example:8443/device?user_code=ABCD", nil, true, ""},
		{"another host", "", "https://other.example/device?user_code=ABCD", nil, false, ""},
		{"another host after a user part", "", "https://login.example@phish.example/x?user_code=ABCD", nil, false, ""},
		{"another port", "", "https://login.example:8443/device?user_code=ABCD", nil, false, ""},
		{"another port against a page that has one", "https://login.example:8443/device", "https://login.example:9443/device?user_code=ABCD", nil, false, ""},
		{"port 443 against a page with another port", "https://login.example:8443/device", page + "?user_code=ABCD", nil, false, ""},
		{"a user part", "", "https://user@login.example/device?user_code=ABCD", nil, false, ""},
		{"http", "", "http://login.example/device?user_code=ABCD", nil, false, ""},
		{"a page with http and an address with https", "http://login.example/device", page + "?user_code=ABCD", nil, false, ""},
		{"another scheme", "", "javascript:alert(1)", nil, false, ""},
		{"no address", "", "", nil, false, ""},
		{"an empty host with a port", "https:///d", "https://:443/d?code=X", nil, false, ""},
		{"a host that is only a dot", "https://./d", "https://./d?code=X", nil, false, ""},
		{"an address that does not open", "", page + "?user_code=ABCD", errors.New("no display"), true, "The browser did not open (no display). Open the link above by hand."},
		{"a reason that has the link", "", page + "?user_code=ABCD", &url.Error{Op: "start", URL: page + "?user_code=ABCD", Err: errors.New("no display")}, true, "The browser did not open (no display). Open the link above by hand."},
		{"a reason that is only the link", "", page + "?user_code=ABCD", errors.New(page + "?user_code=ABCD"), true, "The browser did not open. Open the link above by hand."},
		{"a reason that is only the link in a url error", "", page + "?user_code=ABCD", &url.Error{Op: "start", URL: page + "?user_code=ABCD", Err: errors.New(page + "?user_code=ABCD")}, true, "The browser did not open. Open the link above by hand."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			verification := cmp.Or(tc.verification, page)
			var tokenRequests atomic.Int32
			idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/idp/devicecode":
					body := map[string]any{"device_code": "device", "user_code": "ABCD", "verification_uri": verification, "expires_in": 60, "interval": 1}
					if tc.complete != "" {
						body["verification_uri_complete"] = tc.complete
					}
					writeTestJSON(w, http.StatusOK, body)
				default:
					tokenRequests.Add(1)
					writeTestJSON(w, http.StatusBadRequest, map[string]any{"error": "access_denied"})
				}
			}))
			t.Cleanup(idp.Close)
			provider := azureProvider(idp.URL+"/idp/authorize", idp.URL+"/idp/devicecode", idp.URL+"/idp/token")
			p := newEventPrompter(ui.New(io.Discard, nil, false, true))
			opens := &pageOpens{err: tc.openErr}
			input := &loginInput{server: "https://rancher.invalid", authProvider: "azureADProvider", idpClient: idp.Client(), openPage: func(page string) error {
				assert.GreaterOrEqual(t, p.at("To sign in, use a web browser to open the page "+verification+" and enter the code ABCD"), 0, "the page and the code are printed before the open; events %q", p.events)
				return opens.open(page)
			}}
			_, err := oauthDeviceCodeAuth(t.Context(), idp.Client(), input, provider, p)
			require.Error(t, err, "the identity provider denies the access token request")
			assert.Positive(t, tokenRequests.Load(), "the sign-in goes on after the open")
			if tc.wantOpen {
				assert.Equal(t, []string{tc.complete}, opens.opened())
			} else {
				assert.Empty(t, opens.opened())
			}
			if tc.notice == "" {
				assert.Equal(t, -1, p.at("The browser did not open"), "events %q", p.events)
				return
			}
			assert.Equal(t, tc.notice, noticeWith(t, p, "The browser did not open"))
		})
	}
}

// TestASAMLSignInGoesOnWhenTheBrowserDoesNotOpen asserts that a SAML sign-in
// whose browser does not open prints the link, then one notice that says so
// with the reason, and completes when the page is opened by hand.
func TestASAMLSignInGoesOnWhenTheBrowserDoesNotOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, client := samlProviderFacadeInMemory(t, testrancher.Options{})
		p := newHandoffPrompter(t, func(id, pub string) { f.DepositAuthToken(id, pub) })
		opens := &pageOpens{err: errors.New("no display")}
		_, err := AcquireLoginCredential(t.Context(), client, LoginRequest{OpenPage: opens.open, CAFlag: "--cacert", Server: rancherOrigin, AuthProvider: "oktaProvider", ResponseType: "json"}, 0, p)
		require.NoError(t, err)
		assert.Equal(t, []string{p.signInURL}, opens.opened())
		const notice = "The browser did not open (no display). Open the link above by hand."
		assert.Contains(t, p.notices, notice)
		assert.Equal(t, 1, strings.Count(strings.Join(p.notices, "\n"), "The browser did not open"))
	})
}
