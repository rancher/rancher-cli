package install_test

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// windowsDlAssets are the three release assets install.ps1 downloads.
func windowsDlAssets() []string {
	return []string{"rancher-" + windowsPlat + ".exe", "rancher-credential-vault-" + windowsPlat + ".exe", "SHA256SUMS"}
}

// windowsDlRun is one install.ps1 run of the release against the stub.
type windowsDlRun struct {
	s      *stub
	home   winHome
	out    string
	errOut string
	code   int
}

// runWindowsDownload runs install.ps1 with the failures registered by setup
// and the route's stub configuration.
func runWindowsDownload(t *testing.T, sh powerShell, r dlRoute, env []string, ghDir string, setup func(s *stub)) windowsDlRun {
	t.Helper()
	s := newStub(t)
	writeWindowsRelease(t, s, dlTag)
	s.setLatest(dlTag)
	r.setup(s)
	setup(s)
	if ghDir != "" {
		env = append(env, "PATH="+hermeticPath(ghDir))
	}
	home := newWinHome(t)
	out, errOut, code := runInstallPs(t, s, sh, home, env)
	return windowsDlRun{s: s, home: home, out: out, errOut: errOut, code: code}
}

func (d windowsDlRun) assertNoSecrets(t *testing.T) {
	t.Helper()
	for _, secret := range []string{dlToken, "sig=", "SECRETSIG", "x=%2B", "p=%25"} {
		assert.NotContains(t, d.out, secret)
		assert.NotContains(t, d.errOut, secret)
	}
	assert.Zero(t, d.s.cdnAuthorizedCount(), "no request to the redirect URL carries an Authorization header")
}

// TestWindowsDownloadFailsOnceThenSucceeds asserts that on every route
// whose failing request is the first request of a try, each asset is retried
// once: the first request answers 403, the install ends 0 with the usual
// result, and a warning on stderr names the asset and the status. The routes
// that fail on the second request are in TestWindowsRefusedLinkIsSentAgain.
func TestWindowsDownloadFailsOnceThenSucceeds(t *testing.T) {
	t.Parallel()
	type row struct {
		route dlRoute
		asset string
	}
	assets := windowsDlAssets()
	var rows []row
	for _, asset := range assets {
		rows = append(rows, row{dlRoutes[0], asset})
	}
	rows = append(rows, row{dlRoutes[1], assets[0]}, row{dlRoutes[2], assets[0]})
	for _, sh := range powerShells(t) {
		for _, rw := range rows {
			t.Run(sh.name+"/"+rw.route.name+"/"+rw.asset, func(t *testing.T) {
				t.Parallel()
				var path string
				d := runWindowsDownload(t, sh, rw.route, dlTokenEnv(rw.route), "", func(s *stub) {
					path = rw.route.failingPath(s, dlAssetID(t, s, rw.asset), rw.asset)
					s.failPath(path, 403)
				})
				require.Equalf(t, 0, d.code, "stderr: %s", d.errOut)
				assert.Contains(t, d.out, "installed: rancher version "+dlTag)
				assertJunctionTo(t, d.home.binDir(), filepath.Join(d.home.versionsDir(), dlTag))
				assert.Equal(t, dlTag, readReceipt(t, d.home)["tag"])
				want := fmt.Sprintf("warning: download of %s failed (HTTP 403); retrying once", rw.asset)
				assert.Equal(t, 1, strings.Count(d.errOut, want), d.errOut)
				assert.Equal(t, 2, d.s.pathRequestCount(path), "one failed request and one retry")
				d.assertNoSecrets(t)
			})
		}
	}
}

// TestWindowsDownloadFailsTwiceNamesStatusURLAndTokenSource asserts the
// error of a download that fails twice on each path: the asset, the URL
// requested, the redirect URL without its query string, the status of the
// second try or the transport error, the tag hint only for two 404 answers
// from the release download URL, and the source of the token exactly when
// the download used one.
func TestWindowsDownloadFailsTwiceNamesStatusURLAndTokenSource(t *testing.T) {
	t.Parallel()
	shells := powerShells(t)
	assets := windowsDlAssets()
	cli, helper, sums := assets[0], assets[1], assets[2]
	ghDir, _, ghEnv := ghStubDir(t, "token")
	cases := []struct {
		name   string
		route  dlRoute
		asset  string
		status int
		env    []string // replaces the route's token variables when set
		ghDir  string
		source string // the token source the error names; "" = anonymous
	}{
		{name: "BrowserAnonymous404", route: dlRoutes[0], asset: cli, status: 404},
		{name: "BrowserWithToken404", route: dlRoutes[1], asset: cli, status: 404, source: "GH_TOKEN"},
		{name: "APIEndpoint404", route: dlRoutes[2], asset: helper, status: 404, source: "GH_TOKEN"},
		{name: "APIRedirectURL404", route: dlRoutes[3], asset: sums, status: 404, source: "GH_TOKEN"},
		{name: "BrowserRedirectURL404", route: dlRoutes[4], asset: helper, status: 404},
		{name: "BrowserRedirectURLClosed", route: dlRoutes[4], asset: helper, status: dropConnection},
		{name: "APIRedirectURLClosed", route: dlRoutes[3], asset: cli, status: dropConnection, source: "GH_TOKEN"},
		{name: "APIEndpointNoLocation", route: dlRoutes[2], asset: helper, status: 302, source: "GH_TOKEN"},
		{name: "APIEndpointGithubToken", route: dlRoutes[2], asset: cli, status: 403,
			env: []string{"GITHUB_TOKEN=" + dlToken}, source: "GITHUB_TOKEN"},
		{name: "APIEndpointGhAuthToken", route: dlRoutes[2], asset: sums, status: 503,
			env: append([]string{"RANCHER_TEST_GH_TOKEN=" + dlToken}, ghEnv...), ghDir: ghDir, source: "gh auth token"},
	}
	for _, sh := range shells {
		for _, tc := range cases {
			t.Run(sh.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				env := tc.env
				if env == nil {
					env = dlTokenEnv(tc.route)
				}
				var path, id string
				d := runWindowsDownload(t, sh, tc.route, env, tc.ghDir, func(s *stub) {
					id = dlAssetID(t, s, tc.asset)
					path = tc.route.failingPath(s, id, tc.asset)
					// A closed connection fails every request: .NET sends a request
					// again by itself when the connection closes before a response,
					// so a count of closures would run out inside one try.
					s.failPathTimes(path, 100, tc.status)
				})
				require.NotEqual(t, 0, d.code)
				base := d.s.srv.URL
				from := base + dlReleaseAt + tc.asset
				if !tc.route.browser {
					from = base + dlAssetAt + id
				}
				want := "download failed: " + tc.asset + " from " + from
				if tc.route.redirect {
					want += ", redirected to " + tc.route.finalURL(base, id, tc.asset)
				}
				want += " ("
				if tc.status == dropConnection {
					assert.Regexp(t, regexp.QuoteMeta(want)+`no complete response after one retry: \S`, d.errOut)
				} else {
					assert.Contains(t, d.errOut, want+fmt.Sprintf("HTTP %d after one retry", tc.status))
				}
				assert.Equal(t, 1, strings.Count(d.errOut, "download failed"), d.errOut)

				if tc.status == 302 {
					assert.Contains(t, d.errOut, "; redirect with no Location")
				}
				hint := "tag '" + dlTag + "' has no asset with this name"
				if tc.route.browser && !tc.route.redirect && tc.status == 404 {
					assert.Contains(t, d.errOut, hint)
				} else {
					assert.NotContains(t, d.errOut, hint)
				}
				assert.NotContains(t, d.errOut, "no such asset")
				if tc.source != "" {
					assert.Contains(t, d.errOut, "the download used the token from "+tc.source)
				} else {
					assert.NotContains(t, d.errOut, "token")
				}
				if tc.status == dropConnection {
					// The installer retries once, as the one warning shows; .NET may
					// send the closed request more than once inside each try.
					assert.GreaterOrEqual(t, d.s.pathRequestCount(path), 2)
					assert.Equal(t, 1, strings.Count(d.errOut, "retrying once"), d.errOut)
					// The first request of each try is answered normally, so its
					// count is exact and shows two tries ran.
					assert.Equal(t, 2, d.s.pathRequestCount(tc.route.firstPath(id, tc.asset)), "two tries")
				} else {
					assert.Equal(t, 2, d.s.pathRequestCount(path), "one try and one retry")
				}
				d.assertNoSecrets(t)
			})
		}
	}
}

const (
	refusedLinkAdvice     = " - the download link was refused; wait a minute, then try again"
	refusedLinkPwshAdvice = ", or run the installer in PowerShell 7 (pwsh)"
	tokenAside            = "or the GitHub token is expired or lacks access"
)

// sentAgainWarning is the warning of one request sent again to the download
// link of an asset, and wholeTryWarning the one of the second try.
func sentAgainWarning(asset string) string {
	return "download of " + asset + " failed (HTTP 403 from the download link); sending the request again"
}

func wholeTryWarning(asset string, status int) string {
	return fmt.Sprintf("download of %s failed (HTTP %d); retrying once", asset, status)
}

// TestWindowsSecondRequestLineIsTheLocationByteForByte asserts that, on
// every route that redirects and in each PowerShell host, the second request
// reaches the server with the request target of the Location the server
// wrote, whether the Location is a full URL or a path and query, and whether
// the query holds the escapes of a signed link or a percent sign and a space.
// The first request is sent once.
func TestWindowsSecondRequestLineIsTheLocationByteForByte(t *testing.T) {
	t.Parallel()
	asset := windowsDlAssets()[0]
	for _, sh := range powerShells(t) {
		for _, r := range redirectRoutes() {
			for _, form := range locationForms {
				for _, q := range locationQueries {
					t.Run(sh.name+"/"+r.name+"/"+form.name+"/"+q.name, func(t *testing.T) {
						t.Parallel()
						var path, first string
						d := runWindowsDownload(t, sh, r, dlTokenEnv(r), "", func(s *stub) {
							id := dlAssetID(t, s, asset)
							path = r.failingPath(s, id, asset)
							first = r.firstPath(id, asset)
							s.setRedirectLocation(locationOverride(form, q.query))
						})
						require.Equalf(t, 0, d.code, "stderr: %s", d.errOut)
						assert.Contains(t, d.out, "installed: rancher version "+dlTag)
						assert.Equal(t, []string{path + "?" + q.query}, d.s.cdnTargets(path),
							"the second request must be sent to the Location as the server wrote it")
						assert.Equal(t, 1, d.s.pathRequestCount(first), "the first request is sent once")
						d.assertNoSecrets(t)
					})
				}
			}
		}
	}
}

// TestWindowsRefusedLinkIsSentAgain asserts that when the download link
// answers HTTP 403, the request for it is sent again without starting the
// download over, at most three times, with a wait that doubles between the
// requests, before the second try starts from the first request; and that the
// install ends 0 when any of those requests succeeds. Only a lower bound of
// each wait is asserted, because a request adds time and never removes it.
func TestWindowsRefusedLinkIsSentAgain(t *testing.T) {
	t.Parallel()
	assets := windowsDlAssets()
	type row struct {
		route    dlRoute
		asset    string
		refusals int
	}
	var rows []row
	for refusals := 1; refusals <= 4; refusals++ {
		for _, r := range redirectRoutes() {
			list := assets[:1]
			if refusals == 1 && !r.browser {
				list = assets
			}
			for _, asset := range list {
				rows = append(rows, row{r, asset, refusals})
			}
		}
	}
	for _, sh := range powerShells(t) {
		for _, rw := range rows {
			t.Run(fmt.Sprintf("%s/%s/%s/Refused%d", sh.name, rw.route.name, rw.asset, rw.refusals), func(t *testing.T) {
				t.Parallel()
				const delay = 0.4
				timed := rw.refusals == 3
				env := dlTokenEnv(rw.route)
				if timed {
					env = append(slices.Clone(env), fmt.Sprintf("RANCHER_CLI_INSTALL_TEST_RETRY_DELAY=%v", delay))
				}
				var path, first string
				d := runWindowsDownload(t, sh, rw.route, env, "", func(s *stub) {
					id := dlAssetID(t, s, rw.asset)
					path = rw.route.failingPath(s, id, rw.asset)
					first = rw.route.firstPath(id, rw.asset)
					s.failPathTimes(path, rw.refusals, 403)
				})
				tries := 1
				if rw.refusals > 3 {
					tries = 2
				}
				require.Equalf(t, 0, d.code, "stderr: %s", d.errOut)
				assert.Contains(t, d.out, "installed: rancher version "+dlTag)
				assert.Equal(t, rw.refusals+1, d.s.pathRequestCount(path), "every refused request and the one that succeeds")
				assert.Equal(t, tries, d.s.pathRequestCount(first), "the first request of each try")
				assert.Equal(t, min(rw.refusals, 3), strings.Count(d.errOut, sentAgainWarning(rw.asset)), d.errOut)
				assert.Equal(t, tries-1, strings.Count(d.errOut, wholeTryWarning(rw.asset, 403)), d.errOut)
				if timed {
					requests := d.s.cdnRequestsFor(path)
					require.Len(t, requests, rw.refusals+1)
					for k := 1; k <= rw.refusals; k++ {
						wait := 0.5 * delay * float64(int(1)<<(k-1))
						least := time.Duration(0.8 * wait * float64(time.Second))
						assert.GreaterOrEqual(t, requests[k].at.Sub(requests[k-1].at), least,
							"the wait before request %d to the download link is too short", k+1)
					}
				}
				d.assertNoSecrets(t)
			})
		}
	}
}

// TestWindowsOnlyHTTP403IsSentAgain asserts that no other failure of the
// download link is sent again without starting the download over (HTTP 404,
// HTTP 503 and a closed connection get the one request of each try, as
// before), and that an HTTP 403 of the first request of a try is not sent
// again that way either.
func TestWindowsOnlyHTTP403IsSentAgain(t *testing.T) {
	t.Parallel()
	asset := windowsDlAssets()[0]
	type row struct {
		route  dlRoute
		status int
	}
	var rows []row
	for _, r := range redirectRoutes() {
		rows = append(rows, row{r, 404}, row{r, 503}, row{r, dropConnection})
	}
	for _, r := range firstRequestRoutes() {
		rows = append(rows, row{r, 403})
	}
	for _, sh := range powerShells(t) {
		for _, rw := range rows {
			t.Run(sh.name+"/"+rw.route.name+"/"+dlStatusName(rw.status), func(t *testing.T) {
				t.Parallel()
				var path, first string
				d := runWindowsDownload(t, sh, rw.route, dlTokenEnv(rw.route), "", func(s *stub) {
					id := dlAssetID(t, s, asset)
					path = rw.route.failingPath(s, id, asset)
					first = rw.route.firstPath(id, asset)
					s.failPathTimes(path, 100, rw.status)
				})
				require.NotEqual(t, 0, d.code)
				if rw.status == dropConnection {
					// .NET sends a request again by itself when the connection
					// closes before a response.
					assert.GreaterOrEqual(t, d.s.pathRequestCount(path), 2)
				} else {
					assert.Equal(t, 2, d.s.pathRequestCount(path), "one request in each of the two tries")
				}
				assert.Equal(t, 2, d.s.pathRequestCount(first), "two tries")
				assert.Equal(t, 1, strings.Count(d.errOut, "retrying once"), d.errOut)
				assert.NotContains(t, d.errOut, "from the download link")
				assert.NotContains(t, d.errOut, refusedLinkAdvice)
				d.assertNoSecrets(t)
			})
		}
	}
}

// TestWindowsFinalRefusedLinkSaysWhatToDo asserts that an install that ends
// with HTTP 403 from the download link says once to wait and try again, and,
// in Windows PowerShell 5.1 only, to run the installer in PowerShell 7 too;
// that the sentence about an expired GitHub token is left out of that error;
// and that no other failure carries the advice, including an HTTP 403 of the
// first request.
func TestWindowsFinalRefusedLinkSaysWhatToDo(t *testing.T) {
	t.Parallel()
	asset := windowsDlAssets()[0]
	tokenRedirect := dlRoute{name: "BrowserRedirectURLWithToken", token: true, browser: true, redirect: true, setup: func(s *stub) {
		// A token that cannot read the release metadata falls back to the
		// release download URLs, which redirect.
		s.setBrowserRedirect(true)
		s.setReleaseTagStatus(403)
	}}
	type row struct {
		route    dlRoute
		status   int
		advice   bool // the error carries the advice
		requests int  // requests of the failing path
	}
	var rows []row
	for _, r := range redirectRoutes() {
		rows = append(rows, row{r, 403, true, 8}, row{r, 404, false, 2}, row{r, 503, false, 2})
	}
	rows = append(rows, row{tokenRedirect, 403, true, 8}, row{tokenRedirect, 404, false, 2})
	for _, r := range firstRequestRoutes() {
		if r.token {
			rows = append(rows, row{r, 403, false, 2})
		}
	}
	for _, sh := range powerShells(t) {
		for _, rw := range rows {
			t.Run(sh.name+"/"+rw.route.name+"/"+dlStatusName(rw.status), func(t *testing.T) {
				t.Parallel()
				var path string
				d := runWindowsDownload(t, sh, rw.route, dlTokenEnv(rw.route), "", func(s *stub) {
					path = rw.route.failingPath(s, dlAssetID(t, s, asset), asset)
					s.failPathTimes(path, 100, rw.status)
				})
				require.NotEqual(t, 0, d.code)
				assert.Contains(t, d.errOut, fmt.Sprintf("HTTP %d after one retry", rw.status))
				assert.Equal(t, rw.requests, d.s.pathRequestCount(path))
				if rw.advice {
					assert.Equal(t, 1, strings.Count(d.errOut, refusedLinkAdvice), d.errOut)
					if sh.name == "powershell" {
						assert.Equal(t, 1, strings.Count(d.errOut, refusedLinkAdvice+refusedLinkPwshAdvice), d.errOut)
					} else {
						assert.NotContains(t, d.errOut, "PowerShell 7")
					}
				} else {
					assert.NotContains(t, d.errOut, "the download link was refused")
					assert.NotContains(t, d.errOut, "PowerShell 7")
				}
				if rw.route.browser && rw.route.token && !rw.advice {
					assert.Contains(t, d.errOut, tokenAside)
				} else {
					assert.NotContains(t, d.errOut, tokenAside)
				}
				d.assertNoSecrets(t)
			})
		}
	}
}

// TestWindowsUnfollowedLocationHasItsOwnMessage asserts that on every route
// that redirects and in each PowerShell host, a Location that starts with //
// or is a relative form that does not start with one / is not followed: the
// install ends with an error that says the redirect goes to a Location the
// installer does not follow, and not that the Location is missing; no request
// goes to that Location; and each of the two tries sends only its first
// request.
func TestWindowsUnfollowedLocationHasItsOwnMessage(t *testing.T) {
	t.Parallel()
	asset := windowsDlAssets()[0]
	for _, sh := range powerShells(t) {
		for _, r := range redirectRoutes() {
			for _, form := range unfollowedForms {
				t.Run(sh.name+"/"+r.name+"/"+form.name, func(t *testing.T) {
					t.Parallel()
					var path, first string
					d := runWindowsDownload(t, sh, r, dlTokenEnv(r), "", func(s *stub) {
						id := dlAssetID(t, s, asset)
						path = r.failingPath(s, id, asset)
						first = r.firstPath(id, asset)
						s.setRedirectLocation(func(defaultLocation string) string {
							return form.location(defaultLocation, locationQueries[0].query)
						})
					})
					require.NotEqual(t, 0, d.code)
					assert.Contains(t, d.errOut, "redirect to a Location the installer does not follow")
					assert.NotContains(t, d.errOut, "redirect with no Location")
					assert.Equal(t, 1, strings.Count(d.errOut, "download failed"), d.errOut)
					assert.Zero(t, d.s.pathRequestCount(path), "no request goes to a Location the installer does not follow")
					assert.Equal(t, 2, d.s.pathRequestCount(first), "two tries, each with one first request")
					d.assertNoSecrets(t)
				})
			}
		}
	}
}
