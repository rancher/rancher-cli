package token

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/testrancher"
)

// TestEverySAMLSignInPathPrintsAURLTheDashboardSignInPageAccepts asserts that
// every sign-in path that starts a browser sign-in prints a sign-in URL the
// dashboard sign-in page accepts, whatever responseType the path sends to
// Rancher's login endpoint. The code that builds the sign-in URL ignores that
// value, so no sign-in path can change it. Not parallel: the rows shrink the
// package's SAML timing.
func TestEverySAMLSignInPathPrintsAURLTheDashboardSignInPageAccepts(t *testing.T) {
	restore := SetSAMLTimingForTest(time.Minute, time.Millisecond)
	t.Cleanup(restore)
	samlOpts := testrancher.Options{EnableSAMLAuthTokens: true, ExtraProviders: []string{"oktaProvider"}}
	for _, tc := range []struct {
		name  string
		reuse bool
		run   func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error
	}{
		{"loginAndGenerateCred with responseType json", false, func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error {
			_, err := loginAndGenerateCred(ctx, x.client(), withOpen(samlInput(x.url), open), p)
			return err
		}},
		{"loginAndGenerateCred with no responseType", false, func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error {
			input := withOpen(samlInput(x.url), open)
			input.responseType = ""
			_, err := loginAndGenerateCred(ctx, x.client(), input, p)
			return err
		}},
		{"AcquireLoginCredential with responseType json", false, func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error {
			_, err := AcquireLoginCredential(ctx, x.client(), LoginRequest{OpenPage: open, CAFlag: "--cacert", Server: x.url, AuthProvider: "oktaProvider", ResponseType: "json"}, 0, p)
			return err
		}},
		{"AcquireLoginCredential with no responseType", false, func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error {
			_, err := AcquireLoginCredential(ctx, x.client(), LoginRequest{OpenPage: open, CAFlag: "--cacert", Server: x.url, AuthProvider: "oktaProvider"}, 0, p)
			return err
		}},
		{"signInForClusterToken", false, func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error {
			input := &loginInput{caFlag: "--cacert", server: x.url, authProvider: "oktaProvider", openPage: open}
			_, err := signInForClusterToken(ctx, x.client(), input, "local", p)
			return err
		}},
		{"get-token with a cluster, token reuse off", false, func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error {
			in := x.input("local", "kc")
			in.s["auth-provider"] = "oktaProvider"
			cmd := x.command(x.store)
			cmd.openPage = open
			_, err := cmd.Execute(ctx, in, p)
			return err
		}},
		{"get-token with a cluster, token reuse on (the plugin login)", true, func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error {
			in := x.input("local", "kc")
			in.s["auth-provider"] = "oktaProvider"
			cmd := x.command(x.store)
			cmd.openPage = open
			_, err := cmd.Execute(ctx, in, p)
			return err
		}},
		{"legacy get-token with a cluster", false, func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error {
			cmd := x.command(x.store)
			cmd.openPage = open
			_, err := cmd.runWithParams(ctx, runParams{Server: x.url, Cluster: "local", AuthProvider: "oktaProvider", legacyShim: true}, p)
			return err
		}},
		{"legacy get-token with no cluster", false, func(ctx context.Context, open func(string) error, x *pluginFixture, p *handoffPrompter) error {
			cmd := x.command(x.store)
			cmd.openPage = open
			_, err := cmd.runWithParams(ctx, runParams{Server: x.url, AuthProvider: "oktaProvider", legacyShim: true}, p)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := newInMemoryPluginFixture(t, tc.reuse, samlOpts)
				p := newHandoffPrompter(t, func(id, key string) { x.f.DepositAuthToken(id, key) })
				opens := &pageOpens{}
				var printedAtOpen string
				opener := func(page string) error {
					printedAtOpen = p.signInURL
					return opens.open(page)
				}
				require.NoError(t, tc.run(t.Context(), opener, x, p))
				assert.Equal(t, []string{p.signInURL}, opens.opened(), "the browser opens the printed sign-in URL, once")
				assert.Equal(t, p.signInURL, printedAtOpen, "the sign-in URL is printed before the browser opens")
				// The prompter fails the test on a sign-in URL the dashboard
				// sign-in page would refuse, so a printed sign-in URL is an
				// accepted one.
				require.NotEmpty(t, p.signInURL, "no sign-in URL was printed")
			})
		})
	}
}

// withOpen returns input with open as the opener of its sign-in pages.
func withOpen(input *loginInput, open func(pageURL string) error) *loginInput {
	input.openPage = open
	return input
}
