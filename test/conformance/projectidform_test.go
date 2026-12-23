package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// projectIDFormOwner is the one file that writes the <cluster id>:<project id>
// form of a project id, reads it from a typed value, and reads a stored
// projectName. Every command, resolver and reader of a project id goes
// through it.
const projectIDFormOwner = "internal/engine/projects/qualified.go"

// colonScannedDirectories are the directories of the code that takes a
// project, reads a binding or builds a result from one.
var colonScannedDirectories = []string{"internal/engine/", "internal/cli/", "internal/runtime/", "internal/commands/"}

// colonUseAllowlist is every function in the scanned directories, outside the
// owner file, that the scan below reports, each with the value its colon
// handles, which is not a project id. A row covers the whole function; a
// project id split or joined inside one of these functions passes: the reason
// describes the colon the row was written for, and the allowance is wider than that.
var colonUseAllowlist = map[string]string{
	"internal/engine/k3k/importjob.go#imageHasRegistry":                           "splits an image reference to find out whether its first part is a registry host; no project id enters",
	"internal/engine/k3k/virtualcreate.go#prefixed":                               "joins the kind of an object and the path of a field in the preview of create virtual-cluster; no project id enters",
	"internal/engine/access/candidateidentity.go#resolveCandidate":                "splits or joins system:serviceaccount:<namespace>:<name>, a service account's user name",
	"internal/engine/access/candidates.go#candidateFromSubject":                   "splits or joins system:serviceaccount:<namespace>:<name>, a service account's user name",
	"internal/engine/access/chain.go#namesSubject":                                "splits or joins system:serviceaccount:<namespace>:<name>, a service account's user name",
	"internal/engine/access/subject.go#ParseSubject":                              "splits or joins system:serviceaccount:<namespace>:<name>, a service account's user name",
	"internal/engine/access/subject.go#ResolveSubject":                            "splits or joins system:serviceaccount:<namespace>:<name>, a service account's user name",
	"internal/engine/catalog/plan.go#serviceAccountIdentity":                      "splits or joins system:serviceaccount:<namespace>:<name>, a service account's user name",
	"internal/engine/catalog/uninstall.go#uninstallIdentity":                      "splits or joins system:serviceaccount:<namespace>:<name>, a service account's user name",
	"internal/engine/provisioning/cloudcred.go#credentialSecretName":              "splits or joins <namespace>:<name>, the name of a cloud credential with its namespace",
	"internal/engine/provisioning/cloudcred.go#prefixedCandidates":                "splits or joins <namespace>:<name>, the name of a cloud credential with its namespace",
	"internal/engine/provisioning/cloudcred.go#refFrom":                           "splits or joins <namespace>:<name>, the name of a cloud credential with its namespace",
	"internal/engine/provisioning/cloudcred.go#selectCredentialByID":              "splits or joins <namespace>:<name>, the name of a cloud credential with its namespace",
	"internal/engine/provisioning/cloudcredfields/fields.go#FromAnnotations":      "splits the key from the value of a cloud credential field written as key:value",
	"internal/engine/provisioning/cloudcredwrite.go#execute":                      "splits or joins <namespace>:<name>, the name of a cloud credential with its namespace",
	"internal/engine/provisioning/cloudcredwrite.go#namesCredential":              "splits or joins <namespace>:<name>, the name of a cloud credential with its namespace",
	"internal/engine/provisioning/cloudcredwrite.go#usesCredential":               "splits or joins <namespace>:<name>, the name of a cloud credential with its namespace",
	"internal/engine/provisioning/complete/cloudcredential.go#storedDriverPrefix": "splits or joins <namespace>:<name>, the name of a cloud credential with its namespace",
	"internal/engine/provisioning/complete/provisioning.go#cloudCredentialNames":  "splits or joins <namespace>:<name>, the name of a cloud credential with its namespace",
	"internal/engine/kinds/complete/deleteproject.go#lineProject":                 "splits <cluster id>:<project id>, the project a user typed, in a completion that cannot import package projects; TestDeleteProjectNamespaceSourceReadsMembersAsTheProjectsPackageDoes asserts that it reads the form as projects.ParseQualifiedID does",
	"internal/engine/kinds/complete/deleteproject.go#projectMember":               "joins <cluster id>:<project id> to compare it with the project annotation of a namespace, in a completion that cannot import package projects; TestDeleteProjectNamespaceSourceReadsMembersAsTheProjectsPackageDoes asserts that it agrees with projects.IsMember",
	"internal/cli/dispatch.go#candidateToken":                                     "splits a completion candidate from its description",
	"internal/cli/dispatch.go#formatCandidate":                                    "joins a completion candidate and its description",
	"internal/cli/engine.go#jwtTokenID":                                           "splits a token into its name and secret",
	"internal/cli/nodeactionclient.go#normanNodeID":                               "joins a cluster id and a node name into the id Norman gives a node",
	"internal/runtime/schema_render.go#renderFilteredTOC":                         "writes the colon after a group name in the table of contents",
	"internal/runtime/schema_render.go#renderTOCText":                             "writes the colon after a group name in the table of contents",
	"internal/runtime/schema_style.go#groupLabelSets":                             "writes the colon after a group name in the table of contents",
	"internal/commands/auth/authcheck.go#probeToken":                              "splits a token into its name and secret",
	"internal/commands/auth/login.go#authenticateAndStore":                        "splits a token into its name and secret",
	"internal/commands/cmdtest/identity.go#IdentityRecordAccount":                 "joins a record id and an entry name of the credential store",
	"internal/commands/auth/logintarget.go#urlLoginTarget":                        "tests a profile name for a colon",
	"internal/engine/access/userread.go#findRancherUser":                          "tests a subject for the system: prefix and for a principal's ://",
	"internal/engine/access/whocan.go#cachedGroup":                                "tests a group name for the system: prefix",
	"internal/engine/observe/bundle.go#Execute":                                   "tests the status of a bundle item for the skipped: and error: prefixes",
	"internal/engine/principals.go#IsSystemPrincipal":                             "tests a principal for the system: prefix",
	"internal/engine/rbac/inspectresolve.go#ResolveInspectUser":                   "tests a subject for a principal's ://",
	"internal/engine/rbac/inspectresolve.go#resolveInspectUserPrincipal":          "splits a principal at its ://",
	"internal/engine/rbac/subject.go#ParseSubject":                                "tests a subject for a principal's :// and the system: prefix",
	"internal/engine/resources/ownership.go#isListNode":                           "tests a managed-fields key for its k:, v: or i: prefix",
}

// colonStringsCalls are the functions of package strings that split a string,
// join strings, find a separator or test for one.
var colonStringsCalls = []string{
	"Cut", "CutPrefix", "CutSuffix", "Split", "SplitN", "SplitAfter", "SplitAfterN", "SplitSeq", "SplitAfterSeq",
	"Index", "IndexByte", "IndexRune", "IndexAny", "IndexFunc", "LastIndex", "LastIndexByte", "LastIndexAny", "LastIndexFunc",
	"Join", "Contains", "ContainsRune", "ContainsAny", "ContainsFunc", "HasPrefix", "HasSuffix", "TrimPrefix", "TrimSuffix",
	"Trim", "TrimLeft", "TrimRight", "Count", "Replace", "ReplaceAll", "FieldsFunc", "FieldsFuncSeq",
}

// colonPrintCalls are the functions of package fmt that join their arguments
// without a format.
var colonPrintCalls = []string{"Sprint", "Sprintln", "Fprint", "Fprintln", "Print", "Println", "Append", "Appendln"}

// colonFormatCalls are the functions of package fmt whose first string
// argument is a format.
var colonFormatCalls = []string{"Sprintf", "Errorf", "Fprintf", "Printf", "Appendf"}

// colonFormatRE matches a format that joins two verbs, each with an optional
// argument index, with a colon.
var colonFormatRE = regexp.MustCompile(`%(\[[0-9]+\])?[-+# 0-9.]*[a-zA-Z]:%(\[[0-9]+\])?[-+# 0-9.]*[a-zA-Z]`)

// colonConstNames returns the names of the constants of files, which are one
// package, whose value is a colon.
func colonConstNames(files []*ast.File) map[string]bool {
	names := map[string]bool{}
	for _, f := range files {
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Names) != len(vs.Values) {
					continue
				}
				for i, v := range vs.Values {
					if isColonLiteral(v, nil) {
						names[vs.Names[i].Name] = true
					}
				}
			}
		}
	}
	return names
}

// isColonLiteral reports whether e is the string ":" or the rune ':', or a
// name in consts.
func isColonLiteral(e ast.Expr, consts map[string]bool) bool {
	switch x := e.(type) {
	case *ast.BasicLit:
		return x.Value == `":"` || x.Value == `':'`
	case *ast.Ident:
		return consts[x.Name]
	}
	return false
}

// isColonEdge reports whether e is a string literal of more than one
// character that starts or ends with a colon, such as "c-m-abc:".
func isColonEdge(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	v, err := strconv.Unquote(lit.Value)
	return err == nil && len(v) > 1 && (strings.HasPrefix(v, ":") || strings.HasSuffix(v, ":"))
}

// holdsColonRune reports whether the function literal e compares or uses the
// rune ':'.
func holdsColonRune(e ast.Expr) bool {
	fn, ok := e.(*ast.FuncLit)
	if !ok {
		return false
	}
	found := false
	ast.Inspect(fn, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Value == `':'` {
			found = true
		}
		return !found
	})
	return found
}

// importNames returns the names under which the file f imports the package
// with the import path pkgPath: its own name, or the name of its import.
func importNames(f *ast.File, pkgPath string) map[string]bool {
	names := map[string]bool{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != pkgPath {
			continue
		}
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name != "_" && name != "." {
			names[name] = true
		}
	}
	return names
}

// colonUsesIn returns, for one parsed file, the name of every function that
// splits or joins a string with a colon. A function splits a string with a
// colon when it calls a function of package strings that splits, finds or
// tests for a separator, under any import name, with a colon literal, a
// constant whose value is a colon, a literal that starts or ends with a colon,
// or a function literal that uses the rune ':'. It joins strings with a colon
// when it calls strings.Join, or fmt.Sprint, Fprint, Sprintln or another fmt
// function that prints without a format, with a colon literal; uses a + with a
// colon literal; formats two verbs around a colon; or passes a colon literal
// or a constant of one to a fmt format call. consts are the names of the
// constants of the file's package whose value is a colon. A use outside a
// function is named "<package>".
//
// The scan sees a colon written as a literal or as a constant of the same
// package. It does not see a separator that is in a variable, a parameter or a
// constant of another package; a literal that only starts or ends with a
// colon when it is joined with + or used as a one-verb format ("local:" + p,
// Sprintf("local:%s", p)); a byte or rune compared with a colon in a loop; or
// a split by a package other than strings and fmt (regexp, bytes).
func colonUsesIn(f *ast.File, consts map[string]bool) []string {
	stringsNames := importNames(f, "strings")
	fmtNames := importNames(f, "fmt")
	var uses []string
	for _, decl := range f.Decls {
		name := "<package>"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			name = fn.Name.Name
		}
		found := false
		ast.Inspect(decl, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				sel, ok := x.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				switch {
				case stringsNames[pkg.Name] && slices.Contains(colonStringsCalls, sel.Sel.Name):
					for _, a := range x.Args {
						if isColonLiteral(a, consts) || isColonEdge(a) || holdsColonRune(a) {
							found = true
						}
					}
				case fmtNames[pkg.Name] && slices.Contains(colonPrintCalls, sel.Sel.Name):
					for _, a := range x.Args {
						if isColonLiteral(a, consts) {
							found = true
						}
					}
				case fmtNames[pkg.Name] && slices.Contains(colonFormatCalls, sel.Sel.Name):
					for _, a := range x.Args {
						if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING && colonFormatRE.MatchString(lit.Value) {
							found = true
						}
						if isColonLiteral(a, consts) {
							found = true
						}
					}
				}
			case *ast.BinaryExpr:
				if x.Op == token.ADD && (isColonLiteral(x.X, consts) || isColonLiteral(x.Y, consts)) {
					found = true
				}
			}
			return true
		})
		if found {
			uses = append(uses, name)
		}
	}
	slices.Sort(uses)
	return slices.Compact(uses)
}

// TestProjectIDFormIsReadAndWrittenInOnePlace asserts no production function
// in the commands, resolvers and readers splits or joins a string with a
// colon literal, as colonUsesIn defines it, except the owner file of the
// <cluster id>:<project id> form and the allowlisted functions, each of which
// handles another value. A new hand-written split of a project id fails here;
// the way to fix it is projects.ParseQualifiedID, projects.QualifiedID or,
// for a stored projectName, projects.ReadStoredProjectName.
func TestProjectIDFormIsReadAndWrittenInOnePlace(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	consts := map[string]map[string]bool{}
	byDir := map[string][]*ast.File{}
	for i, f := range tree.files {
		dir := path.Dir(tree.paths[i])
		byDir[dir] = append(byDir[dir], f)
	}
	for dir, files := range byDir {
		consts[dir] = colonConstNames(files)
	}
	seen := map[string]bool{}
	for i, f := range tree.files {
		file := tree.paths[i]
		if file == projectIDFormOwner || !slices.ContainsFunc(colonScannedDirectories, func(d string) bool { return strings.HasPrefix(file, d) }) {
			continue
		}
		for _, name := range colonUsesIn(f, consts[path.Dir(file)]) {
			key := file + "#" + name
			seen[key] = true
			_, allowed := colonUseAllowlist[key]
			assert.True(t, allowed, "%s splits or joins a string with a colon; a project id is read and written only through projects.ParseQualifiedID, projects.QualifiedID and projects.ReadStoredProjectName (%s)", key, projectIDFormOwner)
		}
	}
	for key, reason := range colonUseAllowlist {
		assert.NotEmpty(t, reason, "%s", key)
		assert.True(t, seen[key], "the allowlist row %s matches no function; remove it", key)
	}
}

// storedReaderCalls are the functions of package projects that read a stored
// projectName.
var storedReaderCalls = []string{"ReadStoredProjectName", "StoredInCluster"}

// storedReaderAllowlist is every function that reads the projectName of a
// binding, each with what it reads. The scan below reports every use of the
// name of either reader outside the owner file, under any import name of the
// package and without one inside package projects; it does not see a stored
// projectName that other code splits itself.
var storedReaderAllowlist = map[string]string{
	"internal/engine/access/bindings.go#parseProjectName":   "reads the projectName of a binding into its cluster and project",
	"internal/engine/access/chain.go#narrowByProject":       "reads the projectName of a binding for its project",
	"internal/engine/access/chain.go#aggregationCandidates": "reads the projectName of a binding for its cluster",
	"internal/engine/access/chain.go#heldBindings":          "reads the projectName of a binding for its cluster",
	"internal/engine/inspect/user.go#collectRoles":          "reads the projectName of a binding into its cluster and project",
}

// storedReaderUsesIn returns the name of every function of f that names
// ReadStoredProjectName or StoredInCluster, with or without a package name in
// front, whatever the import name of its package; no other package has a
// function of either name.
func storedReaderUsesIn(f *ast.File) []string {
	var uses []string
	for _, decl := range f.Decls {
		name := "<package>"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			name = fn.Name.Name
		}
		found := false
		ast.Inspect(decl, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && slices.Contains(storedReaderCalls, id.Name) {
				found = true
			}
			return true
		})
		if found {
			uses = append(uses, name)
		}
	}
	return uses
}

// TestStoredProjectNameIsReadOnlyByTheCodeThatReadsBindings asserts the
// readers of a stored projectName are called only from the functions in
// storedReaderAllowlist, and that every row of it matches a function.
func TestStoredProjectNameIsReadOnlyByTheCodeThatReadsBindings(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	seen := map[string]bool{}
	for i, f := range tree.files {
		file := tree.paths[i]
		if file == projectIDFormOwner {
			continue
		}
		for _, name := range storedReaderUsesIn(f) {
			key := file + "#" + name
			seen[key] = true
			_, allowed := storedReaderAllowlist[key]
			assert.True(t, allowed, "%s reads a stored projectName; only the code that reads bindings does (add a row with what it reads)", key)
		}
	}
	for key, reason := range storedReaderAllowlist {
		assert.NotEmpty(t, reason, "%s", key)
		assert.True(t, seen[key], "the allowlist row %s matches no function; remove it", key)
	}
}

// TestProjectIDFormScanSeesEveryShape asserts the scan reports each spelling
// of a split or join with a colon literal in the source below, and none of the
// other functions in it. Without it the tests above could pass because the
// scan sees nothing.
func TestProjectIDFormScanSeesEveryShape(t *testing.T) {
	t.Parallel()
	const src = `package p

import (
	"fmt"
	f "fmt"
	"strings"
	str "strings"
)

const sep = ":"

func cut(s string) { _, _, _ = strings.Cut(s, ":") }
func splitN(s string) { _ = strings.SplitN(s, ":", 2) }
func index(s string) { _ = strings.Index(s, ":") }
func indexByte(s string) { _ = strings.IndexByte(s, ':') }
func join(c, p string) string { return c + ":" + p }
func format(c, p string) string { return fmt.Sprintf("%s:%s", c, p) }
func errorf(c, p string) error { return fmt.Errorf("%q:%q", c, p) }
func indexed(c, p string) string { return fmt.Sprintf("%[1]s:%[2]s", c, p) }
func argLiteral(c, p string) string { return fmt.Sprintf("%s%s%s", c, ":", p) }
func argConst(c, p string) string { return fmt.Sprintf("%s%s%s", c, sep, p) }
func stringsJoin(c, p string) string { return strings.Join([]string{c, p}, ":") }
func sprint(c, p string) string { return fmt.Sprint(c, ":", p) }
func viaConst(s string) { _, _, _ = strings.Cut(s, sep) }
func contains(s string) bool { return strings.Contains(s, ":") }
func prefix(s string) bool { return strings.HasPrefix(s, "c-m-abc:") }
func suffix(s string) bool { return strings.HasSuffix(s, ":p-1") }
func aliasedCut(s string) { _, _, _ = str.Cut(s, ":") }
func aliasedFormat(c, p string) string { return f.Sprintf("%s:%s", c, p) }
func fields(s string) []string { return strings.FieldsFunc(s, func(r rune) bool { return r == ':' }) }
func slash(s string) { _, _, _ = strings.Cut(s, "/") }
func aliasedSlash(s string) { _, _, _ = str.Cut(s, "/") }
func otherPackage(s string) { _, _, _ = other.Cut(s, ":") }
func message(c string) string { return fmt.Sprintf("cluster %s: not found", c) }
func concat(a, b string) string { return a + "-" + b }
func comma(a []string) string { return strings.Join(a, ",") }
func word(s string) bool { return strings.HasPrefix(s, "c-m-abc") }
func single(s string) bool { return strings.HasPrefix(s, ":") && strings.HasSuffix(s, "x") }

var table = strings.Split("a:b", ":")
`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"<package>", "aliasedCut", "aliasedFormat", "argConst", "argLiteral", "contains", "cut", "errorf", "fields", "format", "index", "indexByte", "indexed", "join",
		"prefix", "single", "splitN", "sprint", "stringsJoin", "suffix", "viaConst",
	}, colonUsesIn(f, colonConstNames([]*ast.File{f})))
}

// TestStoredReaderScanSeesACall asserts the scan of the callers of the readers
// of a stored projectName reports a call, also through an import name and
// without a package name, and ignores another function of the package.
func TestStoredReaderScanSeesACall(t *testing.T) {
	t.Parallel()
	const src = `package p

import "github.com/rancher/rancher-cli/internal/engine/projects"

func reads(s string) { _, _, _ = projects.ReadStoredProjectName(s) }
func inCluster(s string) bool { return projects.StoredInCluster(s, "c") }
func unqualified(s string) bool { return StoredInCluster(s, "c") }
func aliased(s string) bool { return pr.StoredInCluster(s, "c") }
func typed(s string) { _, _, _ = projects.ParseQualifiedID(s) }
`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"reads", "inCluster", "unqualified", "aliased"}, storedReaderUsesIn(f))
}
