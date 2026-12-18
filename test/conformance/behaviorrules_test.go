package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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

const (
	behaviorDoc      = "BEHAVIOR.md"
	behaviorMinRules = 14
)

var (
	behaviorGoName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)
	// behaviorExceptionWord matches a word in the name of an allowlist: a
	// list of commands, rows or calls that a test leaves out of its rule, or a
	// count of them.
	behaviorExceptionWord = regexp.MustCompile(`(?i)allowlist|allowed|exception|exempt|notchecked|notrun|nothere|without|unrowed|notrowed|needsget|dedicated|skip|refusalonly|serverreads`)
)

// behaviorNotAllowlists are the names that behaviorExceptionWord matches and
// that the tests of BEHAVIOR.md read, but that leave nothing out of a rule,
// each with the reason.
var behaviorNotAllowlists = map[string]string{
	"dedicatedReadsBeforeWrite": "the commands that read before they write, each with the hint of its refusal; a command in it follows rule 5 and must stop at the refused read",
	"ccdServerReads":            "the text of a warning that the preview of `delete cloud-credential` has; it leaves nothing out of rule 7",
}

// behaviorRule is one numbered rule of BEHAVIOR.md: its tests, each with the
// file written beside it, and the names on its "Exceptions:" lines.
type behaviorRule struct {
	number     int
	tests      [][2]string
	exceptions []string
}

// behaviorValueNames returns the names that a Go file declares with var or
// const, at package level or inside a function. The second result is false
// when the file cannot be read or parsed.
func behaviorValueNames(p string) ([]string, bool) {
	f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, false
	}
	var names []string
	ast.Inspect(f, func(n ast.Node) bool {
		if d, ok := n.(*ast.GenDecl); ok && (d.Tok == token.VAR || d.Tok == token.CONST) {
			for _, spec := range d.Specs {
				for _, name := range spec.(*ast.ValueSpec).Names {
					names = append(names, name.Name)
				}
			}
		}
		return true
	})
	return names, true
}

// behaviorLineFile returns the one file written in parentheses on a
// "Checked by:" or "Exceptions:" line of rule number of BEHAVIOR.md, or a
// problem when the line has no parentheses, empty ones or more than one pair.
func behaviorLineFile(rest, label string, number int) (string, string) {
	parens := surfaceParenthetical.FindAllStringSubmatch(rest, -1)
	switch {
	case len(parens) == 1 && strings.TrimSpace(parens[0][1]) == "":
		return "", fmt.Sprintf("%s: rule %d: the %q line has empty parentheses; write the file in them", behaviorDoc, number, label)
	case len(parens) == 1:
		return strings.TrimSpace(parens[0][1]), ""
	default:
		return "", fmt.Sprintf("%s: rule %d: the %q line must have one file in parentheses, and no other text in parentheses", behaviorDoc, number, label)
	}
}

// behaviorRuleProblems reads the text of BEHAVIOR.md and returns its rules
// and one problem for each rule it breaks: the rule headings run from 1 in
// order with no gap, and there are at least minRules of them; each rule has a
// "Checked by:" line and no "Not checked yet:" line; every test that a
// "Checked by:" line has in backticks is declared in the file written beside
// it; each rule has either one "Exceptions: none." line or one or more
// "Exceptions:" lines, and every name that such a line has in backticks is
// declared with var or const in the file written beside it. A line that
// starts "Checked by" or "Exceptions" without the colon and space, a word in
// backticks that is not a test name or a Go name, a line with no name in
// backticks, and parentheses that do not have exactly one file are problems
// too. tests maps a test name to the files that declare it; declared returns
// the var and const names of a file.
func behaviorRuleProblems(doc string, tests map[string][]string, declared func(p string) ([]string, bool), minRules int) ([]behaviorRule, []string) {
	var problems []string
	var rules []behaviorRule
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	next := 1
	var rule *behaviorRule
	var checked bool
	var nones, lists int
	closeRule := func() {
		if rule == nil {
			return
		}
		if !checked {
			add("%s: rule %d has no \"Checked by:\" line; a rule of %s comes with the test that checks it", behaviorDoc, rule.number, behaviorDoc)
		}
		switch {
		case nones == 0 && lists == 0:
			add("%s: rule %d has no \"Exceptions:\" line; write \"Exceptions: none.\" or the allowlists of its tests", behaviorDoc, rule.number)
		case nones > 0 && lists > 0:
			add("%s: rule %d has \"Exceptions: none.\" and an allowlist; write only one of the two", behaviorDoc, rule.number)
		case nones > 1:
			add("%s: rule %d has \"Exceptions: none.\" more than once; write it once", behaviorDoc, rule.number)
		}
		rules = append(rules, *rule)
	}
	for line := range strings.SplitSeq(doc, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if m := surfaceHeadingPattern.FindStringSubmatch(line); m != nil {
			closeRule()
			n, _ := strconv.Atoi(m[1])
			if n != next {
				add("%s: rule %d comes where rule %d belongs; number the rules 1, 2, 3 in order with no gap", behaviorDoc, n, next)
			}
			next = n + 1
			rule = &behaviorRule{number: n}
			checked, nones, lists = false, 0, 0
			continue
		}
		if rule == nil {
			continue
		}
		number := rule.number
		if strings.HasPrefix(line, "Not checked yet") {
			add("%s: rule %d has a \"Not checked yet\" line; a rule of %s comes with the test that checks it", behaviorDoc, number, behaviorDoc)
			continue
		}
		for _, label := range []string{"Checked by", "Exceptions"} {
			if strings.HasPrefix(line, label) && !strings.HasPrefix(line, label+": ") {
				add("%s: rule %d: a line starts with %q but not with %q", behaviorDoc, number, label, label+": ")
			}
		}
		if rest, ok := strings.CutPrefix(line, "Checked by: "); ok {
			var names []string
			for _, m := range surfaceBacktickSpan.FindAllStringSubmatch(rest, -1) {
				if !surfaceTestName.MatchString(m[1]) {
					add("%s: rule %d: the \"Checked by:\" line has %q in backticks, which is not a test name; write only test names in backticks", behaviorDoc, number, m[1])
					continue
				}
				names = append(names, m[1])
			}
			if len(names) == 0 {
				add("%s: rule %d: the \"Checked by:\" line has no test name in backticks; write each test name in backticks", behaviorDoc, number)
				continue
			}
			checked = true
			file, problem := behaviorLineFile(rest, "Checked by:", number)
			if problem != "" {
				problems = append(problems, problem)
			}
			for _, name := range names {
				files, found := tests[name]
				switch {
				case !found:
					add("%s: rule %d has the test %s, which no _test.go file declares", behaviorDoc, number, name)
				case file != "" && !slices.Contains(files, file):
					add("%s: rule %d has %s in %s, but it is declared in %s", behaviorDoc, number, name, file, strings.Join(files, ", "))
				default:
					rule.tests = append(rule.tests, [2]string{name, file})
				}
			}
			continue
		}
		rest, ok := strings.CutPrefix(line, "Exceptions: ")
		if !ok {
			continue
		}
		if strings.TrimSpace(rest) == "none." {
			nones++
			continue
		}
		lists++
		var names []string
		for _, m := range surfaceBacktickSpan.FindAllStringSubmatch(rest, -1) {
			if !behaviorGoName.MatchString(m[1]) {
				add("%s: rule %d: the \"Exceptions:\" line has %q in backticks, which is not a Go name; write only the names of allowlists in backticks", behaviorDoc, number, m[1])
				continue
			}
			names = append(names, m[1])
		}
		if len(names) == 0 {
			add("%s: rule %d: the \"Exceptions:\" line has no allowlist in backticks; write \"Exceptions: none.\" or each allowlist in backticks", behaviorDoc, number)
			continue
		}
		rule.exceptions = append(rule.exceptions, names...)
		file, problem := behaviorLineFile(rest, "Exceptions:", number)
		if problem != "" {
			problems = append(problems, problem)
			continue
		}
		have, readable := declared(file)
		if !readable {
			add("%s: rule %d: the \"Exceptions:\" line has the file %s, which cannot be read as Go", behaviorDoc, number, file)
			continue
		}
		for _, name := range names {
			if !slices.Contains(have, name) {
				add("%s: rule %d has the allowlist %s, which %s does not declare with var or const", behaviorDoc, number, name, file)
			}
		}
	}
	closeRule()
	if next-1 < minRules {
		add("%s has %d rules; it must have at least %d. Restore the deleted rule, or lower behaviorMinRules in test/conformance/behaviorrules_test.go in the change that removes it", behaviorDoc, next-1, minRules)
	}
	return rules, problems
}

// behaviorPackage is the Go source of one directory: its functions by name,
// its methods by name, and the var and const names that its _test.go files
// declare at package level.
type behaviorPackage struct {
	funcs   map[string][]*ast.FuncDecl
	methods map[string][]*ast.FuncDecl
	values  map[string]ast.Node
}

// behaviorReadPackage parses every .go file of dir.
func behaviorReadPackage(dir string) (*behaviorPackage, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	pkg := &behaviorPackage{funcs: map[string][]*ast.FuncDecl{}, methods: map[string][]*ast.FuncDecl{}, values: map[string]ast.Node{}}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, path.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		test := strings.HasSuffix(e.Name(), "_test.go")
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					pkg.funcs[d.Name.Name] = append(pkg.funcs[d.Name.Name], d)
				} else {
					pkg.methods[d.Name.Name] = append(pkg.methods[d.Name.Name], d)
				}
			case *ast.GenDecl:
				if !test || (d.Tok != token.VAR && d.Tok != token.CONST) {
					continue
				}
				for _, spec := range d.Specs {
					for _, name := range spec.(*ast.ValueSpec).Names {
						pkg.values[name.Name] = spec
					}
				}
			}
		}
	}
	return pkg, nil
}

// reach returns the var and const names that the function test reads: the
// package-level ones of the _test.go files, and the constants declared inside
// a function, found through every function of the package that it uses by
// its bare name, and through the initializers of the package-level ones that
// it reads. A name after a dot (a method, a field or another package's name)
// is not followed, except that a wide search follows every method of the
// package that has that name, and counts the variables declared inside a
// function too.
func (pkg *behaviorPackage) reach(test string, wide bool) []string {
	seen := map[ast.Node]bool{}
	found := map[string]bool{}
	var queue []ast.Node
	for _, fd := range pkg.funcs[test] {
		queue = append(queue, fd)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if seen[n] {
			continue
		}
		seen[n] = true
		ast.Inspect(n, func(x ast.Node) bool {
			switch v := x.(type) {
			case *ast.SelectorExpr:
				queue = append(queue, v.X)
				if wide {
					for _, fd := range pkg.methods[v.Sel.Name] {
						queue = append(queue, fd)
					}
				}
				return false
			case *ast.GenDecl:
				if v.Tok == token.CONST || (wide && v.Tok == token.VAR) {
					for _, spec := range v.Specs {
						for _, name := range spec.(*ast.ValueSpec).Names {
							found[name.Name] = true
						}
					}
				}
			case *ast.Ident:
				for _, fd := range pkg.funcs[v.Name] {
					queue = append(queue, fd)
				}
				if spec, ok := pkg.values[v.Name]; ok {
					found[v.Name] = true
					queue = append(queue, spec)
				}
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(found))
}

// behaviorReachProblems returns one problem for each name that a test of a
// rule reads, that behaviorExceptionWord matches, and that is neither on an
// "Exceptions:" line of a rule with that test nor in notAllowlists; one for
// each entry of notAllowlists that no test of a rule reads or that has an
// empty reason; and one for each name on an "Exceptions:" line that no test
// of its rule reads. reach returns the names that a test of a file reads, and
// follows methods and counts variables declared inside a function when wide
// is true. The names on "Exceptions:" lines are searched wide; the names
// that look like allowlists are not searched wide.
func behaviorReachProblems(rules []behaviorRule, reach func(test, file string, wide bool) []string, notAllowlists map[string]string) []string {
	var problems []string
	cited := map[string][]string{}
	for _, r := range rules {
		for _, t := range r.tests {
			cited[t[0]+"\x00"+t[1]] = append(cited[t[0]+"\x00"+t[1]], r.exceptions...)
		}
	}
	read := map[string]bool{}
	for _, r := range rules {
		for _, t := range r.tests {
			for _, name := range reach(t[0], t[1], false) {
				read[name] = true
				if !behaviorExceptionWord.MatchString(name) || slices.Contains(cited[t[0]+"\x00"+t[1]], name) {
					continue
				}
				if _, ok := notAllowlists[name]; ok {
					continue
				}
				problems = append(problems, fmt.Sprintf("%s: rule %d: %s reads %s, which looks like an allowlist; write it on an \"Exceptions:\" line of the rule, or give it a row with its reason in behaviorNotAllowlists", behaviorDoc, r.number, t[0], name))
			}
		}
		for _, name := range r.exceptions {
			if !slices.ContainsFunc(r.tests, func(t [2]string) bool { return slices.Contains(reach(t[0], t[1], true), name) }) {
				problems = append(problems, fmt.Sprintf("%s: rule %d has %s on an \"Exceptions:\" line, which no test of the rule reads; remove it from the line, or add the test that reads it", behaviorDoc, r.number, name))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(notAllowlists)) {
		switch {
		case !read[name]:
			problems = append(problems, fmt.Sprintf("behaviorNotAllowlists has %s, which no test of %s reads; remove the row", name, behaviorDoc))
		case strings.TrimSpace(notAllowlists[name]) == "":
			problems = append(problems, fmt.Sprintf("behaviorNotAllowlists has %s with an empty reason", name))
		}
	}
	return slices.Compact(problems)
}

// TestBehaviorRulesHaveTestsThatExist asserts that every rule of BEHAVIOR.md
// has the tests that check it, each declared in the file written beside it,
// and its exceptions: "none", or allowlists that the file written beside them
// declares with var or const. It also asserts that every name that looks like
// an allowlist and that a test of a rule reads, in its own package, is an
// exception of that rule or a row of behaviorNotAllowlists. It also asserts
// that every name on an Exceptions: line is read by a test of that rule. It
// cannot see an exception that is written inline in a test, an allowlist
// whose name has none of the words of behaviorExceptionWord, or one that a
// test reads from another package.
func TestBehaviorRulesHaveTestsThatExist(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile(behaviorDoc)
	require.NoError(t, err)
	tests, err := surfaceDeclaredTests()
	require.NoError(t, err)
	require.NotEmpty(t, tests, "no _test.go file was read")
	rules, problems := behaviorRuleProblems(string(doc), tests, behaviorValueNames, behaviorMinRules)
	packages := map[string]*behaviorPackage{}
	reach := func(test, file string, wide bool) []string {
		dir := path.Dir(file)
		pkg, ok := packages[dir]
		if !ok {
			pkg, err = behaviorReadPackage(dir)
			require.NoError(t, err)
			packages[dir] = pkg
		}
		return pkg.reach(test, wide)
	}
	problems = append(problems, behaviorReachProblems(rules, reach, behaviorNotAllowlists)...)
	for _, problem := range problems {
		assert.Fail(t, problem)
	}
}

// TestBehaviorRulesCheckFindsPlantedProblems asserts that the test of
// BEHAVIOR.md reports exactly one problem for each of a missing test, a test
// in the wrong file, a rule with no "Checked by:" line, a "Not checked yet:"
// line, a gap in the numbering, too few rules, a rule with no "Exceptions:"
// line, "none" beside an allowlist, an allowlist the file does not declare, a
// file that cannot be read, a line that starts "Checked by" or "Exceptions"
// without its colon, a word in backticks that is not a test name, empty
// parentheses, a line with two parentheses, "none" twice, a "Checked by:"
// line with no test name, a word in backticks on an "Exceptions:" line that
// is not a Go name and an "Exceptions:" line with no allowlist, and none for
// a clean text.
func TestBehaviorRulesCheckFindsPlantedProblems(t *testing.T) {
	t.Parallel()
	tests := map[string][]string{"TestFirst": {"pkg/first_test.go"}}
	declared := func(p string) ([]string, bool) {
		if p != "pkg/first_test.go" {
			return nil, false
		}
		return []string{"firstAllowlist"}, true
	}
	doc := func(rules ...string) string {
		var b strings.Builder
		b.WriteString("# Title\n\nText.\n\n")
		for i, rule := range rules {
			fmt.Fprintf(&b, "## %d. Rule\n\nText.\n\n%s\n\n", i+1, rule)
		}
		return b.String()
	}
	const checkedBy = "Checked by: `TestFirst` (pkg/first_test.go)"
	clean := []string{
		checkedBy + "\n\nExceptions: none.",
		checkedBy + "\n\nExceptions: `firstAllowlist` (pkg/first_test.go)",
		checkedBy + "\n\nChecked by: `TestFirst` (pkg/first_test.go)\n\nExceptions: `firstAllowlist` (pkg/first_test.go)\n\nExceptions: `firstAllowlist` (pkg/first_test.go)",
	}
	_, problems := behaviorRuleProblems(doc(clean...), tests, declared, 3)
	assert.Empty(t, problems)

	check := func(text, want string, minRules int) {
		t.Helper()
		_, problems := behaviorRuleProblems(text, tests, declared, minRules)
		require.Len(t, problems, 1, text)
		assert.Contains(t, problems[0], want)
	}
	check(doc(clean[0], clean[1], "Checked by: `TestMissing` (pkg/first_test.go)\n\nExceptions: none."), "TestMissing", 3)
	check(doc("Checked by: `TestFirst` (pkg/other_test.go)\n\nExceptions: none.", clean[1], clean[2]), "pkg/other_test.go", 3)
	check(doc(clean[0], "Exceptions: none.", clean[2]), "no \"Checked by:\" line", 3)
	check(doc(clean[0], clean[1]+"\n\nNot checked yet: later.", clean[2]), "Not checked yet", 3)
	check(strings.Replace(doc(clean...), "## 3. Rule", "## 4. Rule", 1), "no gap", 3)
	check(doc(clean...), "at least 4", 4)
	check(doc(clean[0], checkedBy, clean[2]), "no \"Exceptions:\" line", 3)
	check(doc(clean[0], clean[1]+"\n\nExceptions: none.", clean[2]), "write only one of the two", 3)
	check(doc(clean[0], checkedBy+"\n\nExceptions: none.\n\nExceptions: none.", clean[2]), "more than once; write it once", 3)
	check(doc(clean[0], checkedBy+"\n\nChecked by: nothing (pkg/first_test.go)\n\nExceptions: none.", clean[2]), "no test name in backticks", 3)
	check(doc(clean[0], checkedBy+"\n\nExceptions: `firstAllowlist` `two words` (pkg/first_test.go)", clean[2]), "not a Go name", 3)
	check(doc(clean[0], checkedBy+"\n\nExceptions: nothing (pkg/first_test.go)", clean[2]), "no allowlist in backticks", 3)
	check(doc(clean[0], checkedBy+"\n\nExceptions: `otherAllowlist` (pkg/first_test.go)", clean[2]), "otherAllowlist", 3)
	check(doc(clean[0], checkedBy+"\n\nExceptions: `TestFirst` (pkg/first_test.go)", clean[2]), "with var or const", 3)
	check(doc(clean[0], checkedBy+"\n\nExceptions: `firstAllowlist` (pkg/missing_test.go)", clean[2]), "cannot be read", 3)
	check(doc(clean[0], "Checked by `TestFirst` (pkg/first_test.go)\n\n"+clean[1], clean[2]), "but not with", 3)
	check(doc(clean[0], checkedBy+"\n\nExceptions `firstAllowlist` (pkg/first_test.go)\n\nExceptions: none.", clean[2]), "but not with", 3)
	check(doc("Checked by: `TestFirst` `notatest` (pkg/first_test.go)\n\nExceptions: none.", clean[1], clean[2]), "not a test name", 3)
	check(doc("Checked by: `TestFirst` ()\n\nExceptions: none.", clean[1], clean[2]), "empty parentheses", 3)
	check(doc(clean[0], checkedBy+"\n\nExceptions: `firstAllowlist` (pkg/first_test.go) (other)", clean[2]), "no other text in parentheses", 3)
}

// TestBehaviorReachCheckFindsPlantedProblems asserts that the check of the
// allowlists that the tests of BEHAVIOR.md read reports exactly one problem
// for each of an allowlist a test reads that its rule does not have, a row of
// behaviorNotAllowlists that no test reads, a row with an empty reason and a
// name on an "Exceptions:" line that no test of the rule reads, and none
// when the rule has the allowlist or the row has a reason. A name with none
// of the words of behaviorExceptionWord is not an allowlist.
func TestBehaviorReachCheckFindsPlantedProblems(t *testing.T) {
	t.Parallel()
	rules := []behaviorRule{{number: 1, tests: [][2]string{{"TestFirst", "pkg/first_test.go"}}, exceptions: []string{"firstAllowlist"}}}
	reach := func(string, string, bool) []string {
		return []string{"firstAllowlist", "secondSkipList", "scrubProfile"}
	}
	assert.Empty(t, behaviorReachProblems(rules, reach, map[string]string{"secondSkipList": "a list of expected hints"}))

	check := func(rules []behaviorRule, notAllowlists map[string]string, want string) {
		t.Helper()
		problems := behaviorReachProblems(rules, reach, notAllowlists)
		require.Len(t, problems, 1, "%v", problems)
		assert.Contains(t, problems[0], want)
	}
	check(rules, nil, "TestFirst reads secondSkipList")
	check(rules, map[string]string{"secondSkipList": "a reason", "thirdAllowlist": "a reason"}, "behaviorNotAllowlists has thirdAllowlist, which no test")
	check(rules, map[string]string{"secondSkipList": " "}, "secondSkipList with an empty reason")
	unread := []behaviorRule{{number: 1, tests: rules[0].tests, exceptions: []string{"firstAllowlist", "unreadAllowlist"}}}
	check(unread, map[string]string{"secondSkipList": "a reason"}, "rule 1 has unreadAllowlist on an \"Exceptions:\" line, which no test of the rule reads")
}

// TestBehaviorReachFollowsMethodsOnlyWhenWide asserts that a wide search of
// a test finds a name that a method of the package reads and a variable that
// a function declares, and that a search that is not wide finds neither.
func TestBehaviorReachFollowsMethodsOnlyWhenWide(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := "package p\n\nvar methodAllowlist = 1\n\nvar plainAllowlist = 2\n\ntype s struct{}\n\nfunc (s) read() int { return methodAllowlist }\n\nfunc TestFirst() {\n\tvar localAllowlist = 3\n\tconst localSkip = 4\n\t_, _ = plainAllowlist, localAllowlist\n\ts{}.read()\n}\n"
	require.NoError(t, os.WriteFile(path.Join(dir, "first_test.go"), []byte(src), 0o600))
	pkg, err := behaviorReadPackage(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"localSkip", "plainAllowlist"}, pkg.reach("TestFirst", false))
	assert.Equal(t, []string{"localAllowlist", "localSkip", "methodAllowlist", "plainAllowlist"}, pkg.reach("TestFirst", true))
}
