package token

import (
	"errors"
	"net/url"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// The words before the link of a sign-in page. SAML keeps the words that
// scripts read the link by.
const (
	samlSignInLead     = "Login to Rancher Server at"
	authCodeSignInLead = "Sign in with the identity provider at"
)

// defaultOpenPage opens a sign-in page in the browser. Only the TestMain of a
// package whose tests reach a browser sign-in replaces it
// (SetDefaultPageOpenerForTest).
var defaultOpenPage openBrowserFunc = openBrowser

// SetDefaultPageOpenerForTest replaces the opener that browser sign-ins use
// when their input has none, and returns a function that puts the previous
// one back. A TestMain calls it before m.Run. Not for production.
func SetDefaultPageOpenerForTest(open func(pageURL string) error) (restore func()) {
	previous := defaultOpenPage
	defaultOpenPage = open
	return func() { defaultOpenPage = previous }
}

// pageOpener is what opens the sign-in page of this sign-in: the opener of
// the input, else the default.
func (in *loginInput) pageOpener() openBrowserFunc {
	if in.openPage != nil {
		return in.openPage
	}
	return defaultOpenPage
}

// showSignInPage prints the link to the sign-in page after lead, then opens
// it. The link is always printed first: a person can open it by hand when the
// browser does not open. It is the one place a SAML or an OAuth auth-code
// sign-in prints and opens its page.
func showSignInPage(p runtime.Prompter, lead, pageURL string, open openBrowserFunc) {
	p.Notice(clierr.Sprintf("\n%s %s \n", lead, output.FilterValue(pageURL)).Marked())
	openSignInPage(p, pageURL, open)
}

// openSignInPage opens the page and, when that fails, says so in one
// notice with the reason. It never ends the sign-in: the link is already
// printed.
func openSignInPage(p runtime.Prompter, pageURL string, open openBrowserFunc) {
	err := open(pageURL)
	if err == nil {
		return
	}
	reason := openFailureReason(err, pageURL)
	if reason == "" {
		p.Notice(clierr.Sprintf("The browser did not open. Open the link above by hand.").Marked())
		return
	}
	p.Notice(clierr.Sprintf("The browser did not open (%s). Open the link above by hand.", output.FilterValue(reason)).Marked())
}

// openFailureReason is the text of err without the link: a url.Error has
// the URL it failed on, and the page's link is printed already.
func openFailureReason(err error, pageURL string) string {
	if ue, ok := errors.AsType[*url.Error](err); ok && ue.Err != nil {
		err = ue.Err
	}
	return strings.TrimSpace(strings.ReplaceAll(err.Error(), pageURL, ""))
}

// isDeviceCodePage is true when the identity provider's complete address of a
// device code sign-in is one that is safe to open for the page the notice
// shows: both addresses are https, and the complete one has a host, no user
// part, and the host and port of verificationURI. Hosts are compared without regard to
// case and to one trailing dot, and a port that is not written is 443. The
// identity provider supplies both values, and openBrowser alone would also
// open http.
func isDeviceCodePage(complete, verificationURI string) bool {
	u, err := url.Parse(complete)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || pageHost(u) == "" || u.User != nil {
		return false
	}
	shown, err := url.Parse(verificationURI)
	if err != nil || shown.Scheme != "https" {
		return false
	}
	return pageHost(u) == pageHost(shown) && pagePort(u) == pagePort(shown)
}

// pageHost is the host of an https address in lower case and without one
// trailing dot.
func pageHost(u *url.URL) string {
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

// pagePort is the port of an https address: 443 when it has none.
func pagePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	return "443"
}
