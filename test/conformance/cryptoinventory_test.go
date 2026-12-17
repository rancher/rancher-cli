package conformance

import (
	"fmt"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testSupportPackages are the packages (each with everything below it) that
// exist only for tests. The cryptography scans leave them out: their
// cryptography never ships in a released binary. Non-test code must never
// import them, which TestCryptoInventoryTestSupportNotImported asserts.
var testSupportPackages = []string{
	"internal/commands/cmdtest",
	"internal/remedytest",
	"internal/testrancher",
}

// inTestSupport reports whether the slash-separated path is in one of the
// test-support packages or below one.
func inTestSupport(file string) bool {
	return slices.ContainsFunc(testSupportPackages, func(p string) bool {
		return strings.HasPrefix(file, p+"/")
	})
}

const (
	cryptographyHeading = "## Cryptography"
	packageTableHeader  = "| Package | Use ids |"
	useTableHeader      = "| Id | Use | Where | Algorithm | Post-quantum |"
)

var inventoryIDPattern = regexp.MustCompile("^I[0-9]+$")

// isCryptoImport reports whether an import path is the crypto package, a
// package below it, or a package of golang.org/x/crypto.
func isCryptoImport(p string) bool {
	return p == "crypto" || strings.HasPrefix(p, "crypto/") ||
		p == "golang.org/x/crypto" || strings.HasPrefix(p, "golang.org/x/crypto/")
}

// importedCryptoPackages maps each crypto package that a non-test file
// outside the test-support packages imports to the first file that imports it.
func importedCryptoPackages(tree parsedSourceTree) map[string]string {
	imported := map[string]string{}
	for i, f := range tree.files {
		if inTestSupport(tree.paths[i]) {
			continue
		}
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil || !isCryptoImport(p) {
				continue
			}
			if _, seen := imported[p]; !seen {
				imported[p] = tree.paths[i]
			}
		}
	}
	return imported
}

// packageRow is one row of the table of packages.
type packageRow struct {
	name string
	ids  string
}

// cryptographySection is what the tests read from the Cryptography section
// of ARCHITECTURE.md.
type cryptographySection struct {
	packages []packageRow
	useIDs   []string
}

// tableCells splits a Markdown table row into trimmed cells.
func tableCells(line string) []string {
	line = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "|"), "|")
	cells := strings.Split(line, "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

// isSeparatorRow reports whether every cell of a table row is dashes.
func isSeparatorRow(cells []string) bool {
	for _, c := range cells {
		if c == "" || strings.Trim(c, "-:") != "" {
			return false
		}
	}
	return true
}

// tableRows returns the cells of each row of the table with the given header
// row: the rows after the header up to the first line that does not start
// with "|", without the separator row. The header must occur exactly once.
func tableRows(lines []string, header string) ([][]string, error) {
	start := -1
	for i, line := range lines {
		if line != header {
			continue
		}
		if start >= 0 {
			return nil, fmt.Errorf("the Cryptography section has more than one table with the header %q", header)
		}
		start = i
	}
	if start < 0 {
		return nil, fmt.Errorf("the Cryptography section has no table with the header %q", header)
	}
	var rows [][]string
	for _, line := range lines[start+1:] {
		if !strings.HasPrefix(line, "|") {
			break
		}
		cells := tableCells(line)
		if isSeparatorRow(cells) {
			continue
		}
		rows = append(rows, cells)
	}
	return rows, nil
}

// parseCryptography reads the Cryptography section of an ARCHITECTURE.md
// text: the section runs from its heading to the next line that starts with
// "## ". It strips a trailing carriage return from every line.
func parseCryptography(doc string) (cryptographySection, error) {
	var lines []string
	for line := range strings.SplitSeq(doc, "\n") {
		lines = append(lines, strings.TrimSuffix(line, "\r"))
	}
	start := -1
	for i, line := range lines {
		if line != cryptographyHeading {
			continue
		}
		if start >= 0 {
			return cryptographySection{}, fmt.Errorf("ARCHITECTURE.md has more than one line %q", cryptographyHeading)
		}
		start = i
	}
	if start < 0 {
		return cryptographySection{}, fmt.Errorf("ARCHITECTURE.md has no line %q", cryptographyHeading)
	}
	section := lines[start+1:]
	for i, line := range section {
		if strings.HasPrefix(line, "## ") {
			section = section[:i]
			break
		}
	}
	var out cryptographySection
	packages, err := tableRows(section, packageTableHeader)
	if err != nil {
		return out, err
	}
	for _, cells := range packages {
		row := packageRow{name: strings.ReplaceAll(cells[0], "`", "")}
		if len(cells) > 1 {
			row.ids = cells[1]
		}
		out.packages = append(out.packages, row)
	}
	uses, err := tableRows(section, useTableHeader)
	if err != nil {
		return out, err
	}
	for _, cells := range uses {
		out.useIDs = append(out.useIDs, cells[0])
	}
	return out, nil
}

// checkCryptography compares the section with the crypto packages that
// non-test code imports and returns one message for each difference.
func checkCryptography(section cryptographySection, imported map[string]string) []string {
	var out []string
	ids := map[string]bool{}
	for _, id := range section.useIDs {
		switch {
		case !inventoryIDPattern.MatchString(id):
			out = append(out, fmt.Sprintf("the table of uses has the id %q; an id is the letter I and a number, such as I1", id))
		case ids[id]:
			out = append(out, fmt.Sprintf("the table of uses has the id %s twice; give each row its own id", id))
		}
		ids[id] = true
	}
	rows := map[string]bool{}
	for _, row := range section.packages {
		if rows[row.name] {
			out = append(out, fmt.Sprintf("the table of packages has two rows for %s; keep one", row.name))
		}
		rows[row.name] = true
		if _, ok := imported[row.name]; !ok {
			out = append(out, fmt.Sprintf("the table of packages has a row for %s, but no non-test file imports it; remove the row", row.name))
		}
		if row.ids == "" {
			out = append(out, fmt.Sprintf("the table of packages has no use ids for %s; list the ids of the uses, separated by \", \"", row.name))
			continue
		}
		for id := range strings.SplitSeq(row.ids, ", ") {
			switch {
			case !inventoryIDPattern.MatchString(id):
				out = append(out, fmt.Sprintf("the row of %s has %q; write each id of the table of uses on its own, separated by \", \" (no ranges)", row.name, id))
			case !ids[id]:
				out = append(out, fmt.Sprintf("the row of %s has the id %s, which the table of uses does not have", row.name, id))
			}
		}
	}
	for _, pkg := range sortedImports(imported) {
		if !rows[pkg] {
			out = append(out, fmt.Sprintf("%s imports %s, which has no row in the Cryptography section of ARCHITECTURE.md; add a use row if it is a new use, then a row to the table of packages", imported[pkg], pkg))
		}
	}
	return out
}

func sortedImports(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}

const cryptographyFixture = "# Title\n\nintro\n\n## Cryptography\n\ntext\n\n" +
	"| Id | Use | Where | Algorithm | Post-quantum |\n|---|---|---|---|---|\n" +
	"| I1 | a | b | c | yes |\n| I2 | a | b | c | no |\n\n" +
	"| Package | Use ids |\n|---|---|\n" +
	"| BTcrypto/randBT | I1 |\n| BTcrypto/tlsBT | I1, I2 |\n\n" +
	"closing\n\n## Next\n"

// TestCryptoInventoryFixtures asserts the table parser and the comparison
// from documents: the passing document, CRLF, and each failure.
func TestCryptoInventoryFixtures(t *testing.T) {
	t.Parallel()
	both := map[string]string{"crypto/rand": "a.go", "crypto/tls": "b.go"}
	withMD5 := map[string]string{"crypto/rand": "a.go", "crypto/tls": "b.go", "crypto/md5": "internal/x/y.go"}
	const tlsRow = "| BTcrypto/tlsBT | I1, I2 |\n"
	const randRow = "| BTcrypto/randBT | I1 |"
	const packageHeader = "| Package | Use ids |"
	afterSection := strings.Replace(cryptographyFixture, "## Next\n", "## Next\n\n"+packageHeader+"\n|---|---|\n| x | I1 |\n", 1)
	cases := []struct {
		name     string
		doc      string
		imported map[string]string
		parseErr string
		want     []string
	}{
		{"matching document", cryptographyFixture, both, "", nil},
		{"CRLF line ends", strings.ReplaceAll(cryptographyFixture, "\n", "\r\n"), both, "", nil},
		{"a package with no row", cryptographyFixture, withMD5, "", []string{"internal/x/y.go imports crypto/md5, which has no row"}},
		{"a row for a package that nothing imports", cryptographyFixture, map[string]string{"crypto/rand": "a.go"}, "", []string{"a row for crypto/tls, but no non-test file imports it"}},
		{"a duplicate row", strings.Replace(cryptographyFixture, tlsRow, tlsRow+"| BTcrypto/tlsBT | I1 |\n", 1), both, "", []string{"two rows for crypto/tls"}},
		{"an empty second column", strings.Replace(cryptographyFixture, randRow, "| BTcrypto/randBT | |", 1), both, "", []string{"no use ids for crypto/rand"}},
		{"a range of ids", strings.Replace(cryptographyFixture, "I1, I2 |", "I1-I2 |", 1), both, "", []string{"has \"I1-I2\""}},
		{"an id that the table of uses does not have", strings.Replace(cryptographyFixture, "I1, I2 |", "I1, I9 |", 1), both, "", []string{"has the id I9, which the table of uses does not have"}},
		{"a duplicate use id", strings.Replace(cryptographyFixture, "| I2 | a |", "| I1 | a |", 1), both, "", []string{"the id I1 twice"}},
		{"a use id of another shape", strings.Replace(cryptographyFixture, "| I2 | a |", "| X2 | a |", 1), both, "", []string{"the id \"X2\""}},
		{"no heading", strings.Replace(cryptographyFixture, "## Cryptography", "## Crypto", 1), both, "no line", nil},
		{"two headings", cryptographyFixture + "\n## Cryptography\n", both, "more than one line", nil},
		{"a renamed package header", strings.Replace(cryptographyFixture, packageHeader, "| Pkg | Use ids |", 1), both, "no table with the header", nil},
		{"a renamed use header", strings.Replace(cryptographyFixture, "| Id | Use |", "| # | Use |", 1), both, "no table with the header", nil},
		{"two package tables", strings.Replace(cryptographyFixture, "closing", packageHeader+"\n|---|---|\n"+randRow+"\n", 1), both, "more than one table", nil},
		{"a package table only after the section", strings.Replace(afterSection, packageHeader+"\n|---|---|\n"+randRow+"\n"+tlsRow+"\n", "", 1), both, "no table with the header", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			section, err := parseCryptography(strings.ReplaceAll(tc.doc, "BT", "`"))
			if tc.parseErr != "" {
				require.ErrorContains(t, err, tc.parseErr)
				return
			}
			require.NoError(t, err)
			got := checkCryptography(section, tc.imported)
			if len(tc.want) == 0 {
				assert.Empty(t, got)
				return
			}
			joined := strings.Join(got, "\n")
			for _, want := range tc.want {
				assert.Contains(t, joined, want)
			}
		})
	}
}

// TestCryptoInventoryImportFixtures asserts which import paths count as
// cryptography and which paths are test support.
func TestCryptoInventoryImportFixtures(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"crypto", "crypto/md5", "crypto/x509/pkix", "golang.org/x/crypto", "golang.org/x/crypto/argon2"} {
		assert.True(t, isCryptoImport(p), p)
	}
	for _, p := range []string{"cryptography", "golang.org/x/cryptoutil", "github.com/x/crypto/y", "hash/fnv", "math/rand"} {
		assert.False(t, isCryptoImport(p), p)
	}
	assert.True(t, inTestSupport("internal/testrancher/fidelity/x.go"))
	assert.True(t, inTestSupport("internal/testrancher/x.go"))
	assert.True(t, inTestSupport("internal/remedytest/textfields.go"))
	assert.False(t, inTestSupport("internal/testrancherx/x.go"))
	assert.False(t, inTestSupport("internal/token/token.go"))
}

// TestCryptoInventoryMatchesImports asserts that the table of packages in
// ARCHITECTURE.md lists every crypto package that non-test code outside the
// test-support packages imports, lists no other package, and that every use id
// in it is a row of the table of uses.
func TestCryptoInventoryMatchesImports(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	doc, err := os.ReadFile("ARCHITECTURE.md")
	require.NoError(t, err)
	section, err := parseCryptography(string(doc))
	require.NoError(t, err)
	imported := importedCryptoPackages(tree)
	require.NotEmpty(t, imported, "no crypto import was found; the scan reads nothing")
	for _, violation := range checkCryptography(section, imported) {
		t.Error(violation)
	}
}

// TestCryptoInventoryTestSupportList asserts that every listed test-support
// package is a directory of the repository with at least one non-test Go file.
// A renamed package then fails the test instead of leaving the list pointing
// at nothing.
func TestCryptoInventoryTestSupportList(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	for _, p := range testSupportPackages {
		found := slices.ContainsFunc(files, func(file string) bool {
			return path.Dir(file) == p && strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go")
		})
		assert.True(t, found, "testSupportPackages lists %s, which has no non-test Go file; fix or remove the row", p)
	}
}

// TestCryptoInventoryTestSupportNotImported asserts that no non-test file
// outside the test-support packages imports one of them. Without such an
// import, leaving them out of the cryptography scans cannot hide code that
// ships.
func TestCryptoInventoryTestSupportNotImported(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	for i, f := range tree.files {
		if inTestSupport(tree.paths[i]) {
			continue
		}
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			for _, support := range testSupportPackages {
				if p == modulePrefix+support || strings.HasPrefix(p, modulePrefix+support+"/") {
					t.Errorf("%s imports %s, a package that exists only for tests", tree.paths[i], p)
				}
			}
		}
	}
}
