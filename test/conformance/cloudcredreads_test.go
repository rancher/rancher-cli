package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cloudCredentialReaderFile is the reader of the Secrets of cattle-global-data,
// where the cloud credentials are stored.
const cloudCredentialReaderFile = "internal/engine/provisioning/cloudcredread.go"

// cloudCredentialSecretReadsAllowed maps "<file>:<function>" to why that
// function reads the Secrets of cattle-global-data outside the reader.
var cloudCredentialSecretReadsAllowed = map[string]string{
	"internal/engine/provisioning/cloudcred.go:getCredential":                              "the GET by id of a lookup",
	"internal/engine/provisioning/cloudcredwrite.go:CredentialNames":                       "the display name check of create and patch",
	"internal/engine/provisioning/cloudcredwrite.go:readAgain":                             "the read again before a patch or a delete is sent",
	"internal/engine/provisioning/cloudcredwrite.go:createCloudCredentialCmd.waitReadable": "the wait after a create reads the new Secret only to see that it exists",
	"internal/engine/resources/deletewait.go:WaitCloudCredentialDeleted":                   "the wait after a delete reads the Secret only to see that it is gone",
	"internal/engine/provisioning/complete/cloudcredential.go:steveCredentials":            "the one list of the credentials for completion, through the Steve API with excludeValues=data",
}

// cloudCredentialSecretReadCalls are the names of the calls that read objects
// from the Kubernetes API or the Steve API.
var cloudCredentialSecretReadCalls = []string{
	"List", "Get", "ListObject", "WaitObject", "waitDeleted", "GetJSON", "ReadCollection",
	"TypeObjects", "GetTypeObject", "ListTable", "GetTable", "ListFieldSelector", "GetBody",
}

// cloudCredentialNamespaceNames are the names of the constants that hold the
// namespace of the cloud credentials, and of the variables that the scan
// treats as the namespace although they are not constants.
var cloudCredentialNamespaceNames = []string{"cloudCredNamespace", "cloudCredentialNamespace"}

// namespaceConstants holds the constants whose value contains
// cattle-global-data: by the directory of their package, and the exported
// ones of every package, which another package refers to as <package>.<name>.
type namespaceConstants struct {
	byDir    map[string]map[string]bool
	exported map[string]bool
}

// cloudCredentialNamespaceConstants returns the package-level constants of
// files, each at its path in paths, whose value has a string literal that
// contains cattle-global-data.
func cloudCredentialNamespaceConstants(paths []string, files []*ast.File) namespaceConstants {
	out := namespaceConstants{byDir: map[string]map[string]bool{}, exported: map[string]bool{}}
	for i, f := range files {
		dir := path.Dir(paths[i])
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for j, name := range vs.Names {
					if j >= len(vs.Values) || !holdsTheNamespace(vs.Values[j]) {
						continue
					}
					if out.byDir[dir] == nil {
						out.byDir[dir] = map[string]bool{}
					}
					out.byDir[dir][name.Name] = true
					if name.IsExported() {
						out.exported[name.Name] = true
					}
				}
			}
		}
	}
	return out
}

// holdsTheNamespace reports whether x has a string literal that contains
// cattle-global-data.
func holdsTheNamespace(x ast.Node) bool {
	found := false
	ast.Inspect(x, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(lit.Value, "cattle-global-data") {
			found = true
		}
		return !found
	})
	return found
}

// cloudCredentialReadScanned reports whether the scan reads path: every
// non-test Go file under internal/, except the test server under
// internal/testrancher/ and the reader itself.
func cloudCredentialReadScanned(path string) bool {
	return strings.HasPrefix(path, "internal/") && !strings.HasPrefix(path, "internal/testrancher/") && path != cloudCredentialReaderFile
}

// cloudCredentialSecretReads returns "<path>:<function>" for each function of
// file, at path, that refers to the namespace of the cloud credentials and
// reads objects. The namespace is an identifier of
// cloudCredentialNamespaceNames, a constant of the package or an exported
// constant of another package whose value contains cattle-global-data, or a
// string literal that contains it. A read is a call of a function or method
// named in cloudCredentialSecretReadCalls, a steve.Request literal or a call of
// a function of package completion whose name ends in "Path", which builds the
// path of a request. A file that cloudCredentialReadScanned leaves out has
// none. The scan matches names: it does not see a namespace that reaches a
// function through a parameter or a variable, or a path builder with another
// ending.
func cloudCredentialSecretReads(path string, file *ast.File, constants namespaceConstants) []string {
	if !cloudCredentialReadScanned(path) {
		return nil
	}
	local := constants.byDir[pathDir(path)]
	var out []string
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		namespace, reads := false, false
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.Ident:
				namespace = namespace || slices.Contains(cloudCredentialNamespaceNames, v.Name) || local[v.Name]
			case *ast.SelectorExpr:
				namespace = namespace || constants.exported[v.Sel.Name]
			case *ast.BasicLit:
				namespace = namespace || (v.Kind == token.STRING && strings.Contains(v.Value, "cattle-global-data"))
			case *ast.CompositeLit:
				reads = reads || isSelector(v.Type, "steve", "Request")
			case *ast.CallExpr:
				fun := ast.Unparen(v.Fun)
				switch f := fun.(type) {
				case *ast.IndexExpr:
					fun = f.X
				case *ast.IndexListExpr:
					fun = f.X
				}
				switch f := fun.(type) {
				case *ast.Ident:
					reads = reads || slices.Contains(cloudCredentialSecretReadCalls, f.Name)
				case *ast.SelectorExpr:
					reads = reads || slices.Contains(cloudCredentialSecretReadCalls, f.Sel.Name) || isCompletionPathBuilder(f)
				}
			}
			return true
		})
		if namespace && reads {
			out = append(out, path+":"+funcDeclName(fd))
		}
	}
	return out
}

// isCompletionPathBuilder reports whether x is a selector of a function of
// package completion whose name ends in "Path".
func isCompletionPathBuilder(x *ast.SelectorExpr) bool {
	id, ok := x.X.(*ast.Ident)
	return ok && id.Name == "completion" && strings.HasSuffix(x.Sel.Name, "Path")
}

// pathDir is the directory of a slash-separated path.
func pathDir(p string) string { return path.Dir(p) }

// TestCloudCredentialSecretsAreReadOnlyByTheReader asserts that in every
// non-test Go file under internal/, outside internal/testrancher/, only the
// reader in cloudcredread.go and the functions of
// cloudCredentialSecretReadsAllowed list or get the Secrets of
// cattle-global-data, through the Kubernetes API or the Steve API, by a command
// or by a completion request. A key of the allowlist that the scan does not
// find fails as stale.
func TestCloudCredentialSecretsAreReadOnlyByTheReader(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)
	constants := cloudCredentialNamespaceConstants(tree.paths, tree.files)
	found := map[string]bool{}
	var offenders []string
	scanned := 0
	for i, path := range tree.paths {
		if !cloudCredentialReadScanned(path) {
			continue
		}
		scanned++
		for _, r := range cloudCredentialSecretReads(path, tree.files[i], constants) {
			found[r] = true
			if _, ok := cloudCredentialSecretReadsAllowed[r]; !ok {
				remedy := "listCredentials"
				if strings.HasPrefix(path, "internal/engine/provisioning/complete/") {
					remedy = "steveCredentials"
				}
				offenders = append(offenders, r+": reads the Secrets of cattle-global-data outside "+cloudCredentialReaderFile+"; read them through "+remedy+", or add a row with its reason to cloudCredentialSecretReadsAllowed")
			}
		}
	}
	assert.Positive(t, scanned)
	assert.Empty(t, offenders)
	for key := range cloudCredentialSecretReadsAllowed {
		assert.True(t, found[key], "%s is in cloudCredentialSecretReadsAllowed and the scan does not find it; remove the row", key)
	}
}

// TestCloudCredentialReadScanFixtures asserts the rule of
// cloudCredentialSecretReads on small sources. The scan finds:
//   - a List with the namespace constant and a WaitObject with the literal
//   - a steve.Request literal with the namespace
//   - each Steve and table read with the namespace
//   - a completion request and a completion read of a body
//   - a path builder of package completion that has the namespace and no read
//     in the function, one with a name that no builder has today included
//   - a Steve collection path with the namespace in a query filter
//   - a read with a constant of another name that holds the namespace, in the
//     package or exported by another
//
// It does not find:
//   - the reader file and the test server
//   - a function that refers to the namespace and reads nothing
//   - a read or a completion path builder without the namespace
//   - a read with a constant that holds another value
func TestCloudCredentialReadScanFixtures(t *testing.T) {
	t.Parallel()
	const other = "internal/engine/provisioning/other.go"
	for _, tc := range []struct {
		name, path, src string
		want            []string
	}{
		{"a List of the Secrets", other, "package p\n\nfunc f() { client.List(ctx, secretsGVR, cloudCredNamespace, \"\") }\n", []string{other + ":f"}},
		{"a WaitObject with the literal", other, "package p\n\nfunc (c *cmd) wait() { engine.WaitObject(ctx, client, engine.WaitParams{Namespace: \"cattle-global-data\"}) }\n", []string{other + ":cmd.wait"}},
		{"a steve.Request with the namespace", other, "package p\n\nfunc f() { _ = steve.Request{Type: \"secrets\", Namespace: cloudCredNamespace} }\n", []string{other + ":f"}},
		{"a generic Steve read", other, "package p\n\nfunc f() { steve.ReadCollection[row](ctx, get, r, decode); _ = cloudCredNamespace }\n", []string{other + ":f"}},
		{"a completion request", "internal/engine/provisioning/complete/x.go", "package p\n\nfunc f() { completion.ManagementNamespacedPath(\"\", \"v1\", cloudCredentialNamespace, \"secrets\") }\n", []string{"internal/engine/provisioning/complete/x.go:f"}},
		{"a GetBody read", "internal/engine/provisioning/complete/x.go", "package p\n\nfunc f() { conn.GetBody(ctx, p); _ = cloudCredentialNamespace }\n", []string{"internal/engine/provisioning/complete/x.go:f"}},
		{"a Steve completion path", "internal/engine/provisioning/complete/x.go", "package p\n\nfunc f() { completion.SteveNamespacedCollectionPath(\"secrets\", cloudCredentialNamespace) }\n", []string{"internal/engine/provisioning/complete/x.go:f"}},
		{"a ManagementNamedResourcePath without a read", "internal/engine/provisioning/complete/x.go", "package p\n\nfunc f(id string) { completion.ManagementNamedResourcePath(\"\", \"v1\", cloudCredentialNamespace, \"secrets\", id) }\n", []string{"internal/engine/provisioning/complete/x.go:f"}},
		{"a NamespacedPath without a read", "internal/engine/provisioning/complete/x.go", "package p\n\nfunc f() { completion.NamespacedPath(\"local\", \"\", \"v1\", cloudCredentialNamespace, \"secrets\") }\n", []string{"internal/engine/provisioning/complete/x.go:f"}},
		{"a NamedResourcePath without a read", "internal/engine/provisioning/complete/x.go", "package p\n\nfunc f(id string) { completion.NamedResourcePath(\"local\", \"\", \"v1\", cloudCredentialNamespace, \"secrets\", id) }\n", []string{"internal/engine/provisioning/complete/x.go:f"}},
		{"a SteveCollectionPath with the namespace in a filter", "internal/engine/provisioning/complete/x.go", "package p\n\nfunc f() { p, _ := completion.SteveCollectionPath(\"secrets\"); p.WithQuery(\"filter\", \"metadata.namespace=\"+cloudCredentialNamespace) }\n", []string{"internal/engine/provisioning/complete/x.go:f"}},
		{"a path builder with a new name", "internal/engine/provisioning/complete/x.go", "package p\n\nfunc f() { completion.LaterPath(\"secrets\", cloudCredentialNamespace) }\n", []string{"internal/engine/provisioning/complete/x.go:f"}},
		{"a completion path builder without the namespace", "internal/engine/provisioning/complete/x.go", "package p\n\nfunc f() { completion.ManagementPath(\"management.cattle.io\", \"v3\", \"users\") }\n", nil},
		{"the reader file", cloudCredentialReaderFile, "package p\n\nfunc f() { client.List(ctx, secretsGVR, cloudCredNamespace, \"\") }\n", nil},
		{"the test server", "internal/testrancher/x.go", "package p\n\nfunc f() { client.List(ctx, secretsGVR, \"cattle-global-data\", \"\") }\n", nil},
		{"a function that refers to the namespace and reads nothing", other, "package p\n\nfunc f() string { return cloudCredNamespace + \":\" + name }\n", nil},
		{"a read without the namespace", other, "package p\n\nfunc f() { client.List(ctx, secretsGVR, ns, \"\") }\n", nil},
		{"a TypeObjects read", other, "package p\n\nfunc f() { steve.TypeObjects(ctx, get, \"secrets\", cloudCredNamespace) }\n", []string{other + ":f"}},
		{"a GetTypeObject read", other, "package p\n\nfunc f() { steve.GetTypeObject(ctx, get, \"secrets\", cloudCredNamespace, name) }\n", []string{other + ":f"}},
		{"a ListTable read", other, "package p\n\nfunc f() { client.ListTable(ctx, secretsGVR, \"cattle-global-data\", \"\") }\n", []string{other + ":f"}},
		{"a GetTable read", other, "package p\n\nfunc f() { client.GetTable(ctx, secretsGVR, cloudCredNamespace, name) }\n", []string{other + ":f"}},
		{"a ListFieldSelector read", other, "package p\n\nfunc f() { client.ListFieldSelector(ctx, secretsGVR, cloudCredNamespace, \"\", \"\") }\n", []string{other + ":f"}},
		{"a constant of another name with the namespace", other, "package p\n\nconst credentials = \"cattle-global-data\"\n\nfunc f() { client.List(ctx, secretsGVR, credentials, \"\") }\n", []string{other + ":f"}},
		{"an exported constant of another package", other, "package p\n\nfunc f() { client.List(ctx, secretsGVR, q.CredentialNamespace, \"\") }\n", []string{other + ":f"}},
		{"a constant with another value", other, "package p\n\nconst ns = \"fleet-default\"\n\nfunc f() { client.List(ctx, secretsGVR, ns, \"\") }\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file, err := parser.ParseFile(token.NewFileSet(), tc.path, tc.src, parser.SkipObjectResolution)
			require.NoError(t, err)
			constants := cloudCredentialNamespaceConstants([]string{tc.path}, []*ast.File{file})
			constants.exported["CredentialNamespace"] = true
			assert.Equal(t, tc.want, cloudCredentialSecretReads(tc.path, file, constants))
		})
	}
}
