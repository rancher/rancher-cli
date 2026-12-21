package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// goDefaultsMinor is the lowest minor version of Go 1 that the go line of
// go.mod may have. The go line selects the default GODEBUG settings of every
// binary and test binary of the module; below 1.26 the defaults leave out the
// two hybrid key exchange groups that Go 1.26 turned on (SecP256r1MLKEM768 and
// SecP384r1MLKEM1024).
const goDefaultsMinor = 26

// goDebugDirective is the text of a GODEBUG directive in a Go file. It is
// written in two parts so that no line of this file starts with it.
const goDebugDirective = "//go:" + "debug"

// tlsFieldAdvice maps each tls.Config field that non-test code must leave at
// Go's default to the sentence that says why. The scan has no type
// information; it refuses these names as a key in a composite literal and as
// the left side of an assignment, on any type.
var tlsFieldAdvice = map[string]string{
	"CurvePreferences":      "Go's defaults choose the key exchange groups",
	"MaxVersion":            "Go's defaults choose the maximum TLS version",
	"CipherSuites":          "Go's defaults choose the cipher suites",
	"VerifyConnection":      "Go's default verification checks the server certificate",
	"VerifyPeerCertificate": "Go's default verification checks the server certificate",
	"MinVersion":            "the minimum TLS version must be tls.VersionTLS12",
}

// tlsFieldAllowlist maps the path of a non-test file that may set one of the
// fields above to the reason. Each row must be for a file that exists.
var tlsFieldAllowlist = map[string]string{}

// tlsSettingNames are the GODEBUG settings of crypto/tls. Non-test code, build
// scripts and workflows must not write them; each one changes a default of
// crypto/tls: the key exchange groups and their order, the key exchange and
// authentication policy, SHA-1 signatures or the largest RSA key.
var tlsSettingNames = []string{
	"tlsmlkem",
	"tlssecpmlkem",
	"tlskex",
	"tlsdemote256ecc",
	"tlsauth",
	"tlsmaxrsasize",
	"tlssha1",
}

// releaseBuildFiles are the files that build the released binaries.
var releaseBuildFiles = []string{
	"scripts/build",
	"scripts/release-build",
	".github/workflows/release.yaml",
}

// tlsImportNames returns the names under which f imports crypto/tls: "tls"
// for a plain import, the alias for an aliased one, "." for a dot import.
func tlsImportNames(f *ast.File) []string {
	var names []string
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != "crypto/tls" {
			continue
		}
		switch {
		case imp.Name == nil:
			names = append(names, "tls")
		case imp.Name.Name != "_":
			names = append(names, imp.Name.Name)
		}
	}
	return names
}

// isTLS12 reports whether value is the constant tls.VersionTLS12, written with
// one of the names that the file gives crypto/tls.
func isTLS12(value ast.Expr, names []string) bool {
	switch v := value.(type) {
	case *ast.SelectorExpr:
		id, ok := v.X.(*ast.Ident)
		return ok && v.Sel.Name == "VersionTLS12" && slices.Contains(names, id.Name)
	case *ast.Ident:
		return v.Name == "VersionTLS12" && slices.Contains(names, ".")
	}
	return false
}

// scanTLSFields reports each place where the non-test file f sets a TLS
// field that must stay at Go's default. The test-support packages and the
// paths of allowlist are skipped.
func scanTLSFields(fset *token.FileSet, path string, f *ast.File, allowlist map[string]string) []string {
	if inTestSupport(path) {
		return nil
	}
	if _, ok := allowlist[path]; ok {
		return nil
	}
	names := tlsImportNames(f)
	var out []string
	check := func(pos token.Pos, name string, value ast.Expr) {
		advice, ok := tlsFieldAdvice[name]
		if !ok {
			return
		}
		if name == "MinVersion" && value != nil && isTLS12(value, names) {
			return
		}
		out = append(out, fmt.Sprintf("%s:%d sets %s: %s. Remove it, or add the file with a reason to tlsFieldAllowlist in test/conformance/cryptodefaults_test.go",
			path, fset.Position(pos).Line, name, advice))
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.KeyValueExpr:
			if id, ok := x.Key.(*ast.Ident); ok {
				check(x.Pos(), id.Name, x.Value)
			}
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				var value ast.Expr
				if len(x.Lhs) == len(x.Rhs) {
					value = x.Rhs[i]
				}
				check(lhs.Pos(), sel.Sel.Name, value)
			}
		}
		return true
	})
	return out
}

// scanGoMod reports the lines of a go.mod text that change Go's defaults: a
// godebug line (or block), a go line below 1.26 and a missing go line. It
// accepts CRLF line ends and trailing comments.
func scanGoMod(text string) []string {
	var out []string
	goLine := 0
	version := ""
	for i, line := range strings.Split(text, "\n") {
		if before, _, found := strings.Cut(line, "//"); found {
			line = before
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "godebug":
			out = append(out, fmt.Sprintf("go.mod:%d has a godebug line; remove it so that Go's defaults stay on", i+1))
		case "go":
			if goLine == 0 && len(fields) > 1 {
				goLine, version = i+1, fields[1]
			}
		}
	}
	if goLine == 0 {
		return append(out, "go.mod has no go line; add one with go 1.26 or newer so that the binary keeps Go's default key exchange groups")
	}
	major, rest, _ := strings.Cut(version, ".")
	digits := rest
	if end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }); end >= 0 {
		digits = rest[:end]
	}
	majorNumber, majorErr := strconv.Atoi(major)
	minor, minorErr := strconv.Atoi(digits)
	if majorErr != nil || minorErr != nil || majorNumber < 1 || (majorNumber == 1 && minor < goDefaultsMinor) {
		out = append(out, fmt.Sprintf("go.mod:%d has go %s; raise it to 1.%d or newer so that the binary keeps Go's default key exchange groups", goLine, version, goDefaultsMinor))
	}
	return out
}

// scanGoDebugDirective reports the lines of a Go file that start a GODEBUG
// directive. A directive applies to the binary of the main package that it is
// in and changes the defaults that the CLI's clients rely on.
func scanGoDebugDirective(path, text string) []string {
	var out []string
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), goDebugDirective) {
			out = append(out, fmt.Sprintf("%s:%d has a GODEBUG directive; remove it so that Go's defaults stay on", path, i+1))
		}
	}
	return out
}

// settingNameAllowlist maps the path of a file that may write a GODEBUG
// setting name of crypto/tls, as a word of its own, to the reason. Each row
// must be for a file that exists and is not a test file.
var settingNameAllowlist = map[string]string{
	"internal/client/httpx/tlskex.go": "the one file that spells the GODEBUG settings of crypto/tls; it reads them and returns the text of the warning and of the note",
}

// settingNamePattern matches a setting name as a whole word; an identifier
// that only contains a name (tlsAuthority) does not match.
var settingNamePattern = regexp.MustCompile("(?i)\\b(" + strings.Join(tlsSettingNames, "|") + ")\\b")

// settingNamesIn returns the GODEBUG settings of crypto/tls that appear in
// text as a whole word, in lower case.
func settingNamesIn(text string) []string {
	var found []string
	for _, m := range settingNamePattern.FindAllString(text, -1) {
		if name := strings.ToLower(m); !slices.Contains(found, name) {
			found = append(found, name)
		}
	}
	return found
}

// allowlistProblems returns one message for each row of an allowlist that is
// for a file missing from files, for a test file, or (when goOnly is set) for
// a file that is not Go, and one for each row that has no reason.
func allowlistProblems(table string, allowlist map[string]string, files []string, goOnly bool) []string {
	var out []string
	for _, path := range slices.Sorted(maps.Keys(allowlist)) {
		switch {
		case !slices.Contains(files, path):
			out = append(out, fmt.Sprintf("%s has a row for %s, which is not a file of the repository; fix or remove the row", table, path))
		case strings.HasSuffix(path, "_test.go"):
			out = append(out, fmt.Sprintf("%s has a row for %s, which is a test file; the scan reads no test file", table, path))
		case goOnly && !strings.HasSuffix(path, ".go"):
			out = append(out, fmt.Sprintf("%s has a row for %s, which is not a Go file", table, path))
		}
		if strings.TrimSpace(allowlist[path]) == "" {
			out = append(out, fmt.Sprintf("%s has no reason for %s; give one", table, path))
		}
	}
	return out
}

func parseTLSSnippet(t *testing.T, path, src string, allowlist map[string]string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.AllErrors)
	require.NoError(t, err)
	return scanTLSFields(fset, path, f, allowlist)
}

// TestCryptoDefaultsTLSFieldFixtures asserts the field scan from source
// snippets: each refused field in each shape, and the forms that pass.
func TestCryptoDefaultsTLSFieldFixtures(t *testing.T) {
	t.Parallel()
	const header = "package p; import \"crypto/tls\"; "
	cases := []struct {
		name, path, src string
		allowlist       map[string]string
		reject          bool
	}{
		{"min version 1.2 in a literal", "internal/x/x.go", header + "var _ = &tls.Config{MinVersion: tls.VersionTLS12}", nil, false},
		{"min version 1.2 assigned", "internal/x/x.go", header + "func f(c *tls.Config) { c.MinVersion = tls.VersionTLS12 }", nil, false},
		{"min version 1.2 through an alias", "internal/x/x.go", "package p; import t \"crypto/tls\"; var _ = &t.Config{MinVersion: t.VersionTLS12}", nil, false},
		{"min version 1.2 through a dot import", "internal/x/x.go", "package p; import . \"crypto/tls\"; var _ = &Config{MinVersion: VersionTLS12}", nil, false},
		{"other fields", "internal/x/x.go", header + "var _ = &tls.Config{InsecureSkipVerify: true, ServerName: \"x\"}", nil, false},
		{"curve preferences in a literal", "internal/x/x.go", header + "var _ = &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}}", nil, true},
		{"curve preferences assigned", "internal/x/x.go", header + "func f(c *tls.Config) { c.CurvePreferences = nil }", nil, true},
		{"max version in a literal", "internal/x/x.go", header + "var _ = &tls.Config{MaxVersion: tls.VersionTLS12}", nil, true},
		{"max version assigned", "internal/x/x.go", header + "func f(c *tls.Config) { c.MaxVersion = tls.VersionTLS13 }", nil, true},
		{"cipher suites in a literal", "internal/x/x.go", header + "var _ = &tls.Config{CipherSuites: nil}", nil, true},
		{"cipher suites assigned", "internal/x/x.go", header + "func f(c *tls.Config) { c.CipherSuites = nil }", nil, true},
		{"verify connection in a literal", "internal/x/x.go", header + "var _ = &tls.Config{VerifyConnection: nil}", nil, true},
		{"verify connection assigned", "internal/x/x.go", header + "func f(c *tls.Config) { c.VerifyConnection = nil }", nil, true},
		{"verify peer certificate in a literal", "internal/x/x.go", header + "var _ = &tls.Config{VerifyPeerCertificate: nil}", nil, true},
		{"verify peer certificate assigned", "internal/x/x.go", header + "func f(c *tls.Config) { c.VerifyPeerCertificate = nil }", nil, true},
		{"min version 1.3 in a literal", "internal/x/x.go", header + "var _ = &tls.Config{MinVersion: tls.VersionTLS13}", nil, true},
		{"min version 1.3 assigned", "internal/x/x.go", header + "func f(c *tls.Config) { c.MinVersion = tls.VersionTLS13 }", nil, true},
		{"min version 1.0", "internal/x/x.go", header + "var _ = &tls.Config{MinVersion: tls.VersionTLS10}", nil, true},
		{"min version from a variable", "internal/x/x.go", header + "var v uint16; var _ = &tls.Config{MinVersion: v}", nil, true},
		{"min version assigned by a tuple", "internal/x/x.go", header + "func f(c *tls.Config) { c.MinVersion, c.ServerName = f2() }; func f2() (uint16, string) { return 0, \"\" }", nil, true},
		{"min version 1.2 of another package", "internal/x/x.go", "package p; import \"other/tls\"; var _ = &tls.Config{MinVersion: tls.VersionTLS12}", nil, true},
		{"field of a file that does not import crypto/tls", "internal/x/x.go", "package p; type c struct{ MaxVersion int }; var _ = c{MaxVersion: 1}", nil, true},
		{"aliased import with a refused field", "internal/x/x.go", "package p; import t \"crypto/tls\"; var _ = &t.Config{MaxVersion: t.VersionTLS13}", nil, true},
		{"path in the allowlist", "internal/x/x.go", header + "var _ = &tls.Config{CurvePreferences: nil}", map[string]string{"internal/x/x.go": "a reason"}, false},
		{"path next to a path in the allowlist", "internal/x/y.go", header + "var _ = &tls.Config{CurvePreferences: nil}", map[string]string{"internal/x/x.go": "a reason"}, true},
		{"test-support package", "internal/testrancher/tlsfixture.go", header + "var _ = &tls.Config{CurvePreferences: nil}", nil, false},
		{"package below a test-support package", "internal/testrancher/fidelity/x.go", header + "var _ = &tls.Config{MaxVersion: 1}", nil, false},
		{"command test helper", "internal/commands/cmdtest/x.go", header + "var _ = &tls.Config{CipherSuites: nil}", nil, false},
		{"package that only starts like a test-support path", "internal/testrancherx/x.go", header + "var _ = &tls.Config{CurvePreferences: nil}", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := parseTLSSnippet(t, tc.path, tc.src, tc.allowlist)
			if tc.reject {
				assert.NotEmpty(t, got, "expected a violation")
			} else {
				assert.Empty(t, got, "expected no violation")
			}
		})
	}
}

// TestCryptoDefaultsTLSFieldMessage asserts that a violation gives the file,
// the line, the field and what to do.
func TestCryptoDefaultsTLSFieldMessage(t *testing.T) {
	t.Parallel()
	got := parseTLSSnippet(t, "internal/x/x.go", "package p\nimport \"crypto/tls\"\nvar _ = &tls.Config{\n\tCurvePreferences: nil,\n}\n", nil)
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "internal/x/x.go:4 sets CurvePreferences")
	assert.Contains(t, got[0], "Go's defaults choose the key exchange groups")
	assert.Contains(t, got[0], "tlsFieldAllowlist")
}

// TestCryptoDefaultsTLSFieldsOutsideAllowlist asserts that no non-test file
// of the CLI, outside the test-support packages and the allowlist, sets a TLS
// field that changes what Go negotiates.
func TestCryptoDefaultsTLSFieldsOutsideAllowlist(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	for i, f := range tree.files {
		for _, violation := range scanTLSFields(tree.fset, tree.paths[i], f, tlsFieldAllowlist) {
			t.Error(violation)
		}
	}
}

// TestCryptoDefaultsAllowlistFixtures asserts the allowlist check from rows: a
// row for a file of the repository passes, and a missing file, a test file, a
// file that is not Go where Go is required and an empty reason fail.
func TestCryptoDefaultsAllowlistFixtures(t *testing.T) {
	t.Parallel()
	files := []string{"internal/x/x.go", "internal/x/x_test.go", "scripts/build"}
	cases := []struct {
		name      string
		allowlist map[string]string
		goOnly    bool
		want      string
	}{
		{"an empty allowlist", nil, true, ""},
		{"a Go file with a reason", map[string]string{"internal/x/x.go": "a reason"}, true, ""},
		{"a script with a reason where any file may be named", map[string]string{"scripts/build": "a reason"}, false, ""},
		{"a file that is not in the repository", map[string]string{"internal/x/missing.go": "a reason"}, true, "not a file of the repository"},
		{"a test file", map[string]string{"internal/x/x_test.go": "a reason"}, true, "is a test file"},
		{"a script where Go is required", map[string]string{"scripts/build": "a reason"}, true, "not a Go file"},
		{"an empty reason", map[string]string{"internal/x/x.go": " "}, true, "no reason"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := allowlistProblems("testAllowlist", tc.allowlist, files, tc.goOnly)
			if tc.want == "" {
				assert.Empty(t, got)
				return
			}
			require.NotEmpty(t, got)
			assert.Contains(t, strings.Join(got, "\n"), tc.want)
		})
	}
}

// TestCryptoDefaultsAllowlistRowsAreForExistingFiles asserts that every row of
// both allowlists is for a file of the repository that the scan reads and has
// a reason.
func TestCryptoDefaultsAllowlistRowsAreForExistingFiles(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	for _, problem := range allowlistProblems("tlsFieldAllowlist", tlsFieldAllowlist, files, true) {
		t.Error(problem)
	}
	for _, problem := range allowlistProblems("settingNameAllowlist", settingNameAllowlist, files, false) {
		t.Error(problem)
	}
}

// TestCryptoDefaultsGoModFixtures asserts the go.mod check from texts.
func TestCryptoDefaultsGoModFixtures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, text string
		want       string
	}{
		{"go 1.26", "module m\n\ngo 1.26\n", ""},
		{"go 1.26.3", "module m\n\ngo 1.26.3\n", ""},
		{"go 1.27.5", "module m\n\ngo 1.27.5\n", ""},
		{"go 1.30", "module m\n\ngo 1.30\n", ""},
		{"a release candidate", "module m\n\ngo 1.27rc1\n", ""},
		{"a trailing comment", "module m\n\ngo 1.27.5 // the toolchain\n", ""},
		{"CRLF line ends", "module m\r\n\r\ngo 1.27.5\r\n\r\nrequire x v1\r\n", ""},
		{"a module path that starts with go", "module m\n\ngo 1.27.5\n\nrequire (\n\tgo.uber.org/zap v1.0.0\n)\n", ""},
		{"go 1.25", "module m\n\ngo 1.25\n", "go 1.25"},
		{"go 1.25.4", "module m\n\ngo 1.25.4\n", "go 1.25.4"},
		{"go 1.9", "module m\n\ngo 1.9\n", "go 1.9"},
		{"go 1.23 with CRLF", "module m\r\n\r\ngo 1.23\r\n", "go 1.23"},
		{"a go line with no version", "module m\n\ngo\n", "no go line"},
		{"a missing go line", "module m\n\nrequire x v1\n", "no go line"},
		{"a godebug line", "module m\n\ngo 1.27.5\n\ngodebug tlssecpmlkem=0\n", "godebug line"},
		{"a godebug block", "module m\n\ngo 1.27.5\n\ngodebug (\n\ttlsmlkem=0\n)\n", "go.mod:5 has a godebug line"},
		{"a godebug line with CRLF", "module m\r\n\r\ngo 1.27.5\r\n\r\ngodebug x=1\r\n", "godebug line"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := scanGoMod(tc.text)
			if tc.want == "" {
				assert.Empty(t, got)
				return
			}
			require.NotEmpty(t, got)
			assert.Contains(t, strings.Join(got, "\n"), tc.want)
		})
	}
}

// TestCryptoDefaultsGoMod asserts that go.mod keeps Go's defaults: a go line
// of 1.26 or newer and no godebug line.
func TestCryptoDefaultsGoMod(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile("go.mod")
	require.NoError(t, err)
	for _, violation := range scanGoMod(string(text)) {
		t.Error(violation)
	}
}

// TestCryptoDefaultsDirectiveFixtures asserts the directive scan from texts.
func TestCryptoDefaultsDirectiveFixtures(t *testing.T) {
	t.Parallel()
	directive := goDebugDirective + " tlsmlkem=0"
	cases := []struct {
		name, text string
		want       int
	}{
		{"above the package clause", directive + "\npackage main\n", 1},
		{"after a blank line", "package main\n\n" + directive + "\n", 1},
		{"with CRLF", directive + "\r\npackage main\r\n", 1},
		{"indented", "package main\n\t" + directive + "\n", 1},
		{"two directives", directive + "\n" + directive + "\npackage main\n", 2},
		{"a comment that mentions the word", "// a go:debug note\npackage main\n", 0},
		{"a string that holds the text", "package main\n\nvar s = \"" + directive + "\"\n", 0},
		{"no directive", "package main\n", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Len(t, scanGoDebugDirective("cmd/x/main.go", tc.text), tc.want)
		})
	}
	got := scanGoDebugDirective("cmd/x/main.go", "package main\n\n"+directive+"\n")
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "cmd/x/main.go:3")
}

// TestCryptoDefaultsNoDirective asserts that no Go file of the repository
// outside testdata, test files included, carries a GODEBUG directive. A
// directive in a test file of a main package changes only a test binary and
// would hide a change from the tests.
func TestCryptoDefaultsNoDirective(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	scanned := 0
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || inTestdata(path) {
			continue
		}
		text, err := os.ReadFile(path)
		require.NoError(t, err)
		scanned++
		for _, violation := range scanGoDebugDirective(path, string(text)) {
			t.Error(violation)
		}
	}
	assert.Positive(t, scanned, "no Go file was read")
}

// TestCryptoDefaultsSettingNameFixtures asserts the setting-name scan.
func TestCryptoDefaultsSettingNameFixtures(t *testing.T) {
	t.Parallel()
	for _, name := range tlsSettingNames {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, []string{name}, settingNamesIn("x := \""+name+"=0\""))
			assert.Equal(t, []string{name}, settingNamesIn("# the "+strings.ToUpper(name)+" setting"))
		})
	}
	assert.Empty(t, settingNamesIn("export GODEBUG=asyncpreemptoff=1"))
	assert.Empty(t, settingNamesIn("tls is a package name"))
	assert.Equal(t, []string{"tlsmlkem", "tlssha1"}, settingNamesIn("GODEBUG=tlsmlkem=0,tlssha1=1,tlsmlkem=0"))
	for _, text := range []string{"tlsAuthority", "var tlskexer", "x_tlsauth", "tlsauthority=1", "mytlskex"} {
		assert.Empty(t, settingNamesIn(text), text)
	}
}

// TestCryptoDefaultsNoSettingNames asserts that none of these files contains a
// GODEBUG setting of crypto/tls as a whole word, unless the allowlist has the
// file: a non-test Go file outside the test-support packages, a file under
// scripts/, the Makefile and a workflow.
func TestCryptoDefaultsNoSettingNames(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	scanned := 0
	for _, path := range files {
		inScope := false
		switch {
		case strings.HasSuffix(path, ".go"):
			inScope = !strings.HasSuffix(path, "_test.go") && !inTestdata(path) && !inTestSupport(path)
		case strings.HasPrefix(path, "scripts/"), path == "Makefile", strings.HasPrefix(path, ".github/workflows/"):
			inScope = true
		}
		if !inScope {
			continue
		}
		text, err := os.ReadFile(path)
		require.NoError(t, err)
		scanned++
		if _, ok := settingNameAllowlist[path]; ok {
			continue
		}
		for _, name := range settingNamesIn(string(text)) {
			t.Errorf("%s contains the GODEBUG setting %s; remove it so that Go's defaults stay on, or add the file with a reason to settingNameAllowlist in test/conformance/cryptodefaults_test.go", path, name)
		}
	}
	assert.Positive(t, scanned, "no file was read")
}

// TestCryptoDefaultsReleaseBuilds asserts that the files that build the
// released binaries exist and set no GODEBUG.
func TestCryptoDefaultsReleaseBuilds(t *testing.T) {
	t.Parallel()
	for _, path := range releaseBuildFiles {
		text, err := os.ReadFile(path)
		require.NoError(t, err, "%s builds the released binaries and the check reads it; update releaseBuildFiles when the file moves", path)
		assert.NotContains(t, string(text), "GODEBUG", "%s sets GODEBUG; remove it so that Go's defaults stay on", path)
	}
}
