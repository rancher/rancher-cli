package install_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redirectRoutes are the routes of dlRoutes whose failing request is the
// second request, the one sent to the Location of a redirect.
func redirectRoutes() []dlRoute {
	return slices.DeleteFunc(slices.Clone(dlRoutes), func(r dlRoute) bool { return !r.redirect })
}

// firstRequestRoutes are the routes of dlRoutes whose failing request is the
// first request of a try.
func firstRequestRoutes() []dlRoute {
	return slices.DeleteFunc(slices.Clone(dlRoutes), func(r dlRoute) bool { return r.redirect })
}

// locationQuery is the query of a redirect Location, written with escapes
// that must reach the server exactly as the server wrote them.
type locationQuery struct {
	name  string
	query string
}

var locationQueries = []locationQuery{
	{name: "Escapes", query: "x=%2B%2F%3D%3A%3B%26%2C%40z&sig=AB%2BCD%2FEF%3D"},
	{name: "PercentAndSpace", query: "p=%25%20z&sig=AB%25CD%20EF"},
}

// locationForm is the way a redirect names its target: a full URL, or a path
// and query on the host that sent the redirect.
type locationForm struct {
	name     string
	relative bool
}

var locationForms = []locationForm{
	{name: "Absolute"},
	{name: "Relative", relative: true},
}

// unfollowedForm is a Location the installer does not follow: a path that
// starts with //, and the relative forms that do not start with one /.
type unfollowedForm struct {
	name     string
	location func(defaultLocation, query string) string
}

var unfollowedForms = []unfollowedForm{
	{name: "NetworkPath", location: func(defaultLocation, query string) string {
		location, _, _ := strings.Cut(defaultLocation, "?")
		return "//" + strings.TrimPrefix(location, "https://") + "?" + query
	}},
	{name: "QueryOnly", location: func(_, query string) string { return "?" + query }},
	{name: "PathRelative", location: func(_, query string) string { return "next/file?" + query }},
	{name: "DotSegments", location: func(_, query string) string { return "../next/file?" + query }},
}

// locationOverride is a stub Location override that replaces the query of the
// default Location with query, and cuts the scheme and host off it for a
// relative form.
func locationOverride(form locationForm, query string) func(string) string {
	return func(defaultLocation string) string {
		location, _, _ := strings.Cut(defaultLocation, "?")
		if form.relative {
			_, path, _ := strings.Cut(strings.TrimPrefix(location, "https://"), "/")
			location = "/" + path
		}
		return location + "?" + query
	}
}

// TestInstallShSecondRequestLineIsTheLocationByteForByte asserts that the
// second request of install.sh, the one sent to the Location of a redirect
// on each route that has one, reaches the server with the target the server
// wrote in the Location, for a full URL and for a path and query, and for
// queries that hold escapes. The first request is sent once.
func TestInstallShSecondRequestLineIsTheLocationByteForByte(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, "install.sh needs a POSIX shell")
	asset := dlAssets()[0]
	for _, r := range redirectRoutes() {
		for _, form := range locationForms {
			for _, q := range locationQueries {
				t.Run(r.name+"/"+form.name+"/"+q.name, func(t *testing.T) {
					t.Parallel()
					var path, first string
					d := runDownloadInstall(t, r, dlOpts{tokenEnv: dlTokenEnv(r)}, func(s *stub) {
						id := dlAssetID(t, s, asset)
						path = r.failingPath(s, id, asset)
						first = r.firstPath(id, asset)
						s.setRedirectLocation(locationOverride(form, q.query))
					})
					require.Equalf(t, 0, d.code, "stderr: %s", d.errOut)
					d.assertInstalled(t)
					assert.Equal(t, []string{path + "?" + q.query}, d.s.cdnTargets(path),
						"install.sh must send the second request to the Location as the server wrote it")
					assert.Equal(t, 1, d.s.pathRequestCount(first), "the first request is sent once")
					d.assertNoSecrets(t, dlToken)
					assert.NotContains(t, d.out+d.errOut, strings.SplitN(q.query, "&", 2)[0])
				})
			}
		}
	}
}

const rawLocationHelper = "Get-RawLocation"

var (
	psFunctionHead    = regexp.MustCompile("^    function ([A-Za-z][A-Za-z0-9-]*)")
	psHeadersLocation = regexp.MustCompile(`(?i)\bHeaders\b.*\bLocation\b`)
	psLocationText    = regexp.MustCompile(`(?i)Location\w*\)?\s*\.\s*(?:ToString|AbsoluteUri)\b`)
	psHelperRead      = regexp.MustCompile(`^\s*\$\w+\s*=\s*\$\w+\.Headers\.Location\s*$`)

	// psLocationAllowed is the text of Get-RawLocation that may name the local
	// variable that holds the header value; every other use of it is a way to
	// turn the value into text under another name or form.
	psLocationAllowed = regexp.MustCompile(`(?i)\$location\s*=\s*\$Response\.Headers\.Location|-not\s+\$location\b|\$location\.(?:OriginalString|IsAbsoluteUri)\b`)
	psAbsoluteUri     = regexp.MustCompile(`\bAbsoluteUri\b`)
	psLocationUse     = regexp.MustCompile(`(?i)\$location\b`)
)

// splitRawLocationHelper returns the text of the function Get-RawLocation,
// from its declaration through the next line that is four spaces and a
// closing brace, and the text of the rest of the script, both without
// comment lines and without carriage returns. found is false when the
// script has no such function.
func splitRawLocationHelper(src string) (helper, rest string, found bool) {
	var inHelper, outside []string
	in := false
	for line := range strings.SplitSeq(src, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if m := psFunctionHead.FindStringSubmatch(line); m != nil && m[1] == rawLocationHelper {
			in, found = true, true
		}
		switch {
		case in:
			inHelper = append(inHelper, line)
			if line == "    }" {
				in = false
			}
		default:
			outside = append(outside, line)
		}
	}
	return strings.Join(inHelper, "\n"), strings.Join(outside, "\n"), found
}

// locationReadViolations lists the places where install.ps1 text reads a
// Location in a way that can change the link a redirect names. The script
// reads Headers.Location once, into a local variable of Get-RawLocation,
// which returns the OriginalString of it and uses the value in no other
// way, and nothing else in the script reads that header. No line of the
// script, the function included, calls ToString or AbsoluteUri on a Location
// or uses AbsoluteUri at all. It works on text in memory; the table below
// feeds it changed scripts.
func locationReadViolations(src string) []string {
	helper, rest, found := splitRawLocationHelper(src)
	if !found {
		return []string{"the script has no function " + rawLocationHelper + "; every Location must be read there"}
	}
	var out []string
	switch n := len(psHeadersLocation.FindAllString(helper, -1)); {
	case n != 1:
		out = append(out, fmt.Sprintf("%s reads Headers.Location in %d places; it reads it once, into a local variable", rawLocationHelper, n))
	default:
		ok := false
		for line := range strings.SplitSeq(helper, "\n") {
			ok = ok || psHelperRead.MatchString(line)
		}
		if !ok {
			out = append(out, rawLocationHelper+" must read Headers.Location into a local variable on a line of its own")
		}
	}
	if !strings.Contains(helper, ".OriginalString") {
		out = append(out, rawLocationHelper+" must return the OriginalString of the Location")
	}
	if strings.Contains(helper, "ToString") {
		out = append(out, rawLocationHelper+" calls ToString, which changes the escapes of a Location on .NET Framework")
	}
	if m := psHeadersLocation.FindString(rest); m != "" {
		out = append(out, "the script reads a Location header outside "+rawLocationHelper+": "+m)
	}
	if psAbsoluteUri.MatchString(helper + "\n" + rest) {
		out = append(out, "the script uses AbsoluteUri, which changes the escapes of a Location on .NET Framework")
	}
	if psLocationUse.MatchString(psLocationAllowed.ReplaceAllString(helper, "")) {
		out = append(out, rawLocationHelper+" uses the Location value other than through its OriginalString and IsAbsoluteUri")
	}
	if m := psLocationText.FindString(helper + "\n" + rest); m != "" {
		out = append(out, "the script calls ToString or AbsoluteUri on a Location: "+m)
	}
	return out
}

// TestInstallPs1ReadsEveryLocationFromOriginalString asserts, for LF and CRLF
// text, that install.ps1 reads the Location of a redirect in one place only,
// Get-RawLocation, which returns the OriginalString of it; that no other line
// reads the header in any spelling, calls ToString on a Location or uses
// AbsoluteUri anywhere; and that each way of breaking the rule is reported.
// It reads the script text and needs no Windows host; the Windows tests of
// the same rule send a redirect to Windows PowerShell and PowerShell 7.
func TestInstallPs1ReadsEveryLocationFromOriginalString(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "install.ps1"))
	require.NoError(t, err)
	lf := strings.ReplaceAll(string(raw), "\r\n", "\n")
	crlf := strings.ReplaceAll(lf, "\n", "\r\n")

	insertAfter := func(anchor, line string) string {
		require.Contains(t, lf, anchor)
		return strings.Replace(lf, anchor, anchor+"\n"+line, 1)
	}
	outside := "    function Get-UrlWithoutQuery([string]$U) {"
	inside := "    function Get-RawLocation($Response, [Uri]$RequestUri) {"

	cases := []struct {
		name string
		src  string
		want string // text of a violation; "" = none
	}{
		{name: "TheScript", src: lf},
		{name: "TheScriptWithCRLF", src: crlf},
		{name: "ACommentNamesTheHeader", src: insertAfter(outside, "        # Headers.Location.ToString() and $r.Location.AbsoluteUri are not used")},
		{name: "ToStringInTheHelper", src: strings.ReplaceAll(lf, ".OriginalString", ".ToString()"), want: "OriginalString"},
		{name: "ToStringOnAHashField", src: insertAfter(outside, "        $x = $r.Location.ToString()"), want: "calls ToString or AbsoluteUri on a Location"},
		{name: "ToStringOnAVariable", src: insertAfter(outside, "        $x = $location.ToString()"), want: "calls ToString or AbsoluteUri on a Location"},
		{name: "AbsoluteUriOutsideTheHelper", src: insertAfter(outside, "        $x = ([Uri]$U).AbsoluteUri"), want: "uses AbsoluteUri"},
		{name: "AnAliasOfTheLocationUsesAbsoluteUri", src: insertAfter(inside, "        $alias = $location\n        $x = $alias.AbsoluteUri"), want: "uses AbsoluteUri"},
		{name: "AnAliasOfTheLocationIsConvertedToText", src: insertAfter(inside, "        $x = [string]$location"), want: "uses the Location value"},
		{name: "TheLocationIsInterpolated", src: insertAfter(inside, "        $x = \"$location\""), want: "uses the Location value"},
		{name: "SecondReadOutsideTheHelper", src: insertAfter(outside, "        $x = $response.Headers.Location"), want: "outside " + rawLocationHelper},
		{name: "GetValuesOutsideTheHelper", src: insertAfter(outside, "        $x = $response.Headers.GetValues('Location')"), want: "outside " + rawLocationHelper},
		{name: "IndexedReadOutsideTheHelper", src: insertAfter(outside, "        $x = $response.Headers['Location']"), want: "outside " + rawLocationHelper},
		{name: "SecondReadInTheHelper", src: insertAfter(inside, "        $again = $Response.Headers.Location"), want: "reads Headers.Location in 2 places"},
		{name: "NoHelper", src: strings.ReplaceAll(lf, "function "+rawLocationHelper, "function Get-Other"), want: "no function " + rawLocationHelper},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := locationReadViolations(tc.src)
			if tc.want == "" {
				assert.Empty(t, got, "install.ps1 must read each Location through "+rawLocationHelper+" and send its OriginalString")
				return
			}
			assert.Contains(t, strings.Join(got, "\n"), tc.want, "the scan must report this way of reading a Location")
		})
	}
}
