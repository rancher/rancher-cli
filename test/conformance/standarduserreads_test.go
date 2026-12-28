package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kindTableFile is the file of the kinds table. It has a string literal for
// every row, so it is never an offender of the scan below.
const kindTableFile = "internal/engine/kinds/kinds.go"

// noKindRow is the reason of a resource that the User global role may read and
// that the kinds table has no row for.
const noKindRow = "no row in the kinds table"

// userRoleReadable are the resources, as group and resource or group and *,
// that Rancher's User global role allows to get and list. A value is empty
// when the kinds table has a Management row for the resource. Otherwise it is
// the reason that the table has none, and the row must stay absent while the
// reason stands.
var userRoleReadable = map[string]string{
	"management.cattle.io/principals":                                 noKindRow,
	"management.cattle.io/roletemplates":                              "",
	"management.cattle.io/preferences":                                noKindRow,
	"management.cattle.io/settings":                                   "",
	"management.cattle.io/features":                                   "",
	"management.cattle.io/nodedrivers":                                "",
	"management.cattle.io/kontainerdrivers":                           noKindRow,
	"management.cattle.io/rancherusernotifications":                   noKindRow,
	"management.cattle.io/podsecurityadmissionconfigurationtemplates": noKindRow,
	"rke.cattle.io/etcdsnapshots":                                     "",
	"operation.cattle.io/*":                                           "",
	"catalog.cattle.io/clusterrepos":                                  "the row has Scope Downstream; it is read on a cluster the caller types, and on the local cluster by the extension commands",
	"turtles-capi.cattle.io/capiproviders":                            noKindRow,
	"ui.cattle.io/tableconfigurations":                                noKindRow,
	"ext.cattle.io/tokens":                                            "",
	"ext.cattle.io/kubeconfigs":                                       "",
}

// userRoleKind is the entry of a kind with a Management row that the User
// global role may get and list.
type userRoleKind struct {
	// readers are the functions of package resources that read the kind with
	// the local client first and, after a 403, through Steve as the caller,
	// each with the files that call it. It is empty when the kind has none.
	readers map[string][]string
	// files are the files of internal/engine, internal/cli and
	// internal/commands, other than the file of the readers and the kinds
	// table, that refer to the kind, each with the reason it refers to it on
	// its own.
	files map[string]string
	// functions are, for each file of files that is also a caller of one of the
	// readers, the top-level functions of that file (a method as Type.Method)
	// that refer to the kind. A file of files that no reader's callers list has
	// none. A direct read is a Get or List call with an argument that has the
	// kind's key as a string literal or a name assigned from one.
	functions map[string]map[string]functionRow
	// names are the package-level names that carry the kind, each as the
	// directory of its package and the name.
	names []string
	// rowOnly is the reason the kind has no scan: it is read only through the
	// generated get or another guard covers it. It is empty for a scanned kind.
	rowOnly string
}

// functionRow is the entry of a function that refers to a kind in a file that
// also calls a reader of the kind: why it refers to the kind, and how many
// direct reads of the kind (a Get or a List with the client, not through a
// reader) it sends.
type functionRow struct {
	reason      string
	directReads int
}

// standardUserKinds are the kinds of the Management rows whose resource has an
// empty reason in userRoleReadable, by key.
var standardUserKinds = map[string]userRoleKind{
	"setting": {
		rowOnly: "the guard of the settings reads asserts them",
	},
	"nodedriver": {
		readers: map[string][]string{
			"ListNodeDrivers":           {"internal/engine/provisioning/cloudcredwrite.go"},
			"NodeDriversAfterForbidden": {"internal/engine/resources/steveread.go"},
		},
		files: map[string]string{
			"internal/engine/provisioning/complete/cloudcredential.go": "the completion of create cloud-credential and patch cloud-credential lists node drivers through the Steve API only",
			"internal/cli/capability_coverage.go":                      "the table of the kinds that each create or patch command of a cloud credential uses; it reads no node driver",
		},
		names: []string{"internal/engine/provisioning/complete:steveNodeDrivers"},
	},
	"feature": {
		readers: map[string][]string{
			"ListFeatures":           {"internal/engine/observe/bundle.go"},
			"GetFeature":             {"internal/engine/provisioning/importedday2.go", "internal/cli/capability.go"},
			"FeaturesAfterForbidden": {"internal/engine/resources/steveread.go"},
		},
		files: map[string]string{
			"internal/engine/kubeconfig/direct.go":      "a refused read of the feature is a note that the direct entry is left out",
			"internal/engine/catalog/extensioncheck.go": "a refused read of the feature ends the extension command with the Kubernetes error; the next read, of the namespace cattle-ui-plugin-system, is refused to a user with the User global role too",
			"internal/cli/root.go":                      "the key of the feature row in the table of per-kind command overrides; it reads no feature",
		},
	},
	"roletemplate": {
		readers: map[string][]string{
			"GetRoleTemplate":             {"internal/engine/rbac/grant.go"},
			"RoleTemplateAfterForbidden":  {"internal/engine/access/chain.go", "internal/engine/resources/steveread.go"},
			"ListRoleTemplates":           {"internal/engine/rbac/grant.go", "internal/engine/user/globalroles.go"},
			"RoleTemplatesAfterForbidden": {"internal/engine/resources/steveread.go"},
		},
		files: map[string]string{
			"internal/engine/rbac/grant.go":                "grant reads a role template with GetRoleTemplate and lists role templates with ListRoleTemplates; its one lookup of the kind is RoleKind, which gives the global role at global scope",
			"internal/engine/access/chain.go":              "the walker sends the Kubernetes get of the role template itself, to count the request, and reads the Steve API with RoleTemplateAfterForbidden after a 403",
			"internal/engine/rbac/complete/roles.go":       "the completion lists role templates through the Steve API only, at the Steve collection path",
			"internal/engine/user/complete/globalroles.go": "the completion lists role templates through the Steve API only, at the Steve collection path",
		},
		functions: map[string]map[string]functionRow{
			"internal/engine/rbac/grant.go": {
				"checkRole": {reason: "the lookup of RoleKind gives the kind of the scope's role, a global role at global scope; a role template is read with GetRoleTemplate"},
			},
			"internal/engine/access/chain.go": {
				"chainWalker.roleTemplateNode": {reason: "the one direct get is the Kubernetes get that the walker counts; the read after a 403 is RoleTemplateAfterForbidden", directReads: 1},
			},
		},
	},
	"etcdsnapshot": {
		rowOnly: "the row sets SteveReadOnForbidden, so the generated get reads Steve; other engine reads of it are not checked here",
	},
	"etcdsnapshotsave": {
		rowOnly: "read by the generated get and after a create of the same object; other reads are not checked here",
	},
	"etcdsnapshotrestore": {
		rowOnly: "read by the generated get and after a create of the same object; other reads are not checked here",
	},
	"encryptionkeyrotation": {
		rowOnly: "read by the generated get and after a create of the same object; other reads are not checked here",
	},
	"certificaterotation": {
		rowOnly: "read by the generated get and after a create of the same object; other reads are not checked here",
	},
	"token": {
		rowOnly: "the engine reads it only through the generated get and the plan of create; no other engine read of the kind exists",
	},
	"kubeconfig": {
		rowOnly: "the engine reads it only through the generated get and the plan of create; no other engine read of the kind exists",
	},
}

// userRolePair returns the reason of the resource of group and resource in
// userRoleReadable, and whether the resource is listed there, by name or by its
// group.
func userRolePair(group, resource string) (string, bool) {
	if reason, ok := userRoleReadable[group+"/"+resource]; ok {
		return reason, true
	}
	reason, ok := userRoleReadable[group+"/*"]
	return reason, ok
}

// TestEveryManagementKindAStandardUserMayReadHasAnEntry asserts that the keys
// of standardUserKinds are the Management rows of the resources of
// userRoleReadable that have an empty reason, that each such resource has a
// row, and that a resource with a reason has no Management row.
func TestEveryManagementKindAStandardUserMayReadHasAnEntry(t *testing.T) {
	t.Parallel()
	var want []string
	var withReasonAndRow []string
	hasRow := map[string]bool{}
	for _, k := range kinds.All() {
		if k.Scope != kinds.Management {
			continue
		}
		reason, listed := userRolePair(k.GVR.Group, k.GVR.Resource)
		if !listed {
			continue
		}
		if reason == "" {
			want = append(want, k.Key)
			hasRow[k.GVR.Group+"/"+k.GVR.Resource] = true
			hasRow[k.GVR.Group+"/*"] = true
			continue
		}
		withReasonAndRow = append(withReasonAndRow, k.Key)
	}
	assert.Equal(t, slices.Sorted(slices.Values(want)), slices.Sorted(maps.Keys(standardUserKinds)),
		"standardUserKinds has one entry for each Management row of a resource of userRoleReadable that has an empty reason")
	assert.Empty(t, withReasonAndRow, "these Management rows are for resources of userRoleReadable that have a reason that no row exists")
	for pair, reason := range userRoleReadable {
		if reason == "" {
			assert.True(t, hasRow[pair], "userRoleReadable lists %s with an empty reason, and the kinds table has no Management row for it", pair)
		}
	}
	for key, entry := range standardUserKinds {
		if entry.rowOnly != "" {
			assert.Empty(t, entry.files, key)
			assert.Empty(t, entry.names, key)
			assert.Empty(t, entry.readers, key)
			continue
		}
		for reader, callers := range entry.readers {
			assert.NotEmpty(t, callers, "%s has no file that calls its reader %s", key, reader)
		}
	}
}

// userRoleKindText reports whether s is the key or the resource name of k, a
// path that has the resource as a segment, or a string that has the Steve type
// of the kind.
func userRoleKindText(k kinds.Kind, s string) bool {
	if s == k.Key || s == k.GVR.Resource || strings.Contains(s, "management.cattle.io."+k.Key) {
		return true
	}
	path, _, _ := strings.Cut(s, "?")
	return strings.Contains(path, "/") && slices.Contains(strings.Split(path, "/"), k.GVR.Resource)
}

// userRoleKindLiteral reports whether e is a string literal for which
// userRoleKindText is true.
func userRoleKindLiteral(k kinds.Kind, e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	s, err := strconv.Unquote(lit.Value)
	return err == nil && userRoleKindText(k, s)
}

// userRoleCallKey returns the key that call passes as a string literal to one
// of the spellings that look a kind up: kinds.Lookup, kinds.ByKey, mustKind,
// kindRow, kindGVR and kind.
func userRoleCallKey(call *ast.CallExpr) (string, bool) {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		pkg, ok := fn.X.(*ast.Ident)
		if !ok || pkg.Name != "kinds" || (fn.Sel.Name != "Lookup" && fn.Sel.Name != "ByKey") {
			return "", false
		}
	case *ast.Ident:
		if !slices.Contains([]string{"mustKind", "kindRow", "kindGVR", "kind"}, fn.Name) {
			return "", false
		}
	default:
		return "", false
	}
	if len(call.Args) == 0 {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	key, err := strconv.Unquote(lit.Value)
	return key, err == nil
}

// userRoleCallsKind reports whether call looks up the kind with the key.
func userRoleCallsKind(call *ast.CallExpr, key string) bool {
	got, ok := userRoleCallKey(call)
	return ok && got == key
}

// userRoleCarries reports whether e is a literal for the kind k, or a call
// that has one as a direct argument or looks the kind up.
func userRoleCarries(k kinds.Kind, e ast.Expr) bool {
	if userRoleKindLiteral(k, e) {
		return true
	}
	call, ok := e.(*ast.CallExpr)
	return ok && (userRoleCallsKind(call, k.Key) || slices.ContainsFunc(call.Args, func(a ast.Expr) bool { return userRoleKindLiteral(k, a) }))
}

// userRoleReturnedKeys returns the string literals that fn returns, which are
// the keys of a kind when fn hands one on to a lookup.
func userRoleReturnedKeys(fn *ast.FuncDecl) []string {
	if fn.Body == nil {
		return nil
	}
	var keys []string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		for _, result := range ret.Results {
			lit, ok := result.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			if s, err := strconv.Unquote(lit.Value); err == nil {
				keys = append(keys, s)
			}
		}
		return true
	})
	return keys
}

// userRoleCalledName returns the name of the function or method that call
// calls, or an empty string for a call of another form.
func userRoleCalledName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	}
	return ""
}

// userRoleScanned reports whether the file at path is one the scan reads: a
// file under internal/engine, internal/cli or internal/commands. The prefixes
// are these three directories and not internal/ as a whole, because
// internal/testrancher has strings for the resources that are not reads.
func userRoleScanned(path string) bool {
	return slices.ContainsFunc([]string{"internal/engine/", "internal/cli/", "internal/commands/"}, func(prefix string) bool {
		return strings.HasPrefix(path, prefix)
	})
}

// TestStandardUserKindScanReadsTheThreeDirectories asserts that the scan reads
// a file of internal/engine, of internal/cli and of internal/commands, and no
// other file.
func TestStandardUserKindScanReadsTheThreeDirectories(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"internal/engine/resources/steveread.go", "internal/cli/capability.go", "internal/commands/auth/login.go"} {
		assert.True(t, userRoleScanned(path), path)
	}
	for _, path := range []string{"internal/testrancher/fidelity/probes.go", "internal/clierr/error.go", "internal/clix/x.go", "cmd/rancher/main.go", "test/conformance/x.go"} {
		assert.False(t, userRoleScanned(path), path)
	}
}

// TestEngineReadsOfAStandardUserKindsGoThroughTheirReaders asserts, for each
// kind of standardUserKinds that has no rowOnly reason, that every non-test Go
// file under internal/engine, internal/cli or internal/commands that looks the
// kind up, has a string literal for it, calls a function that returns its key
// or uses a package-level name that carries it is the kinds table or a file of
// the entry's files, or the file of the readers when the entry has any; that
// each of the entry's files has a reason and a use; that the package-level
// names that carry a kind are the names of the entries and are used only in
// the files of their entry; that each reader is called from each file of its
// callers and from no other file; and that in a file of the entry's files that
// is also one of the callers, only the functions of the entry's functions refer
// to the kind, each with the number of direct reads of the kind that it
// sends.
func TestEngineReadsOfAStandardUserKindsGoThroughTheirReaders(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)

	scanned := map[string]kinds.Kind{}
	for key, entry := range standardUserKinds {
		if entry.rowOnly != "" {
			continue
		}
		k, ok := kinds.ByKey(key)
		require.True(t, ok, "the kinds table has no row for %s", key)
		scanned[key] = k
	}

	var offenders []string
	uses := map[string]map[string]bool{}
	use := func(key, path string) {
		if uses[key] == nil {
			uses[key] = map[string]bool{}
		}
		uses[key][path] = true
	}
	functionUses := map[string]map[string]map[string]bool{}
	directReads := map[string]map[string]map[string]int{}
	note := func(m map[string]map[string]map[string]bool, key, path, fn string) {
		if m[key] == nil {
			m[key] = map[string]map[string]bool{}
		}
		if m[key][path] == nil {
			m[key][path] = map[string]bool{}
		}
		m[key][path][fn] = true
	}
	allowed := func(key, path string) bool {
		entry := standardUserKinds[key]
		if _, listed := entry.files[path]; listed || path == kindTableFile {
			return true
		}
		return path == settingReaderFile && len(entry.readers) > 0
	}
	// allowedIn also asks, for a file that is in the files of the entry and
	// calls one of its readers, that the function is one of the entry's
	// functions for the file.
	allowedIn := func(key, path, fn string) bool {
		if !allowed(key, path) {
			return false
		}
		if !userRoleSharedFile(standardUserKinds[key], path) {
			return true
		}
		_, listed := standardUserKinds[key].functions[path][fn]
		return listed
	}
	// The functions that return a key are all declared under internal/engine,
	// so only its files are searched for them; a call of one is found in every
	// scanned file below.
	keyFuncs := map[string]string{}
	for i, file := range tree.files {
		if !strings.HasPrefix(tree.paths[i], "internal/engine/") {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			for _, key := range userRoleReturnedKeys(fn) {
				if _, scannedKey := scanned[key]; scannedKey {
					keyFuncs[fn.Name.Name] = key
				}
			}
		}
	}
	nameKeys := map[string]string{}
	for key, entry := range standardUserKinds {
		for _, name := range entry.names {
			nameKeys[name] = key
		}
	}
	foundNames := map[string]bool{}
	for i, file := range tree.files {
		path := tree.paths[i]
		if !userRoleScanned(path) {
			continue
		}
		dir := path[:strings.LastIndex(path, "/")]
		for _, decl := range file.Decls {
			fn := userRoleFuncName(decl)
			taint := map[string]map[string]bool{}
			for key, k := range scanned {
				taint[key] = userRoleTaint(decl, k)
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				for key, k := range scanned {
					found := false
					switch v := n.(type) {
					case *ast.BasicLit:
						found = userRoleKindLiteral(k, v)
					case *ast.CallExpr:
						found = userRoleCallsKind(v, key) || keyFuncs[userRoleCalledName(v)] == key
						if call := v; userRoleDirectRead(call, k, taint[key]) {
							if directReads[key] == nil {
								directReads[key] = map[string]map[string]int{}
							}
							if directReads[key][path] == nil {
								directReads[key][path] = map[string]int{}
							}
							directReads[key][path][fn]++
						}
					}
					if found {
						use(key, path)
						note(functionUses, key, path, fn)
						if !allowedIn(key, path, fn) {
							offenders = append(offenders, key+": "+tree.fset.Position(n.Pos()).String()+" in "+fn)
						}
					}
				}
				if id, ok := n.(*ast.Ident); ok {
					if key, isName := nameKeys[dir+":"+id.Name]; isName {
						use(key, path)
						note(functionUses, key, path, fn)
						if !allowedIn(key, path, fn) {
							offenders = append(offenders, key+": "+tree.fset.Position(id.Pos()).String()+" "+id.Name)
						}
					}
				}
				return true
			})
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.VAR && gen.Tok != token.CONST) {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				carries := slices.ContainsFunc(value.Values, func(e ast.Expr) bool {
					for _, k := range scanned {
						if userRoleCarries(k, e) {
							return true
						}
					}
					return false
				})
				if !carries {
					continue
				}
				for _, name := range value.Names {
					if name.Name != "_" {
						foundNames[dir+":"+name.Name] = true
					}
				}
			}
		}
	}
	assert.Empty(t, offenders, "an engine read of a kind that the User global role may get and list goes through its reader; a file that refers to the kind for another reason is in the files of its entry, with its reason")
	assert.Equal(t, slices.Sorted(maps.Keys(nameKeys)), slices.Sorted(maps.Keys(foundNames)),
		"the package-level names that carry one of these kinds are the names of the entries")
	for key, entry := range standardUserKinds {
		if entry.rowOnly != "" {
			continue
		}
		assert.True(t, uses[key][kindTableFile], "%s has no use of %s", kindTableFile, key)
		for path, reason := range entry.files {
			assert.NotEmpty(t, reason, "%s of %s", path, key)
			assert.True(t, uses[key][path], "the files of %s list %s, which does not refer to the kind", key, path)
			if userRoleSharedFile(entry, path) {
				assert.NotEmpty(t, entry.functions[path], "%s is in the files of %s and calls a reader: its functions that refer to the kind are listed", path, key)
			}
		}
		for path, rows := range entry.functions {
			assert.True(t, userRoleSharedFile(entry, path), "the functions of %s list %s, which is not a file of the entry that calls a reader", key, path)
			for fn, row := range rows {
				assert.NotEmpty(t, row.reason, "%s of %s", fn, path)
				assert.True(t, functionUses[key][path][fn], "the functions of %s list %s of %s, which does not refer to the kind", key, fn, path)
				assert.Equal(t, row.directReads, directReads[key][path][fn], "%s of %s sends this many direct reads of %s", fn, path, key)
			}
		}
		for reader, callers := range entry.readers {
			for _, path := range callers {
				assert.True(t, calledFrom(tree, reader, path), "the callers of %s list %s, which does not call it", reader, path)
			}
			for i := range tree.files {
				path := tree.paths[i]
				if calledFrom(tree, reader, path) && !slices.Contains(callers, path) {
					t.Errorf("%s calls %s, which only the files %v call", path, reader, callers)
				}
			}
		}
	}
}

// userRoleSharedFile reports whether path is one of the files of the entry and
// one of the callers of a reader of the entry.
func userRoleSharedFile(entry userRoleKind, path string) bool {
	if _, listed := entry.files[path]; !listed {
		return false
	}
	for _, callers := range entry.readers {
		if slices.Contains(callers, path) {
			return true
		}
	}
	return false
}

// userRoleFuncName returns the name of the top-level function that decl
// declares, a method as Type.Method, or an empty string for another
// declaration.
func userRoleFuncName(decl ast.Decl) string {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok {
		return ""
	}
	if fn.Recv != nil && len(fn.Recv.List) == 1 {
		recv := fn.Recv.List[0].Type
		if star, ok := recv.(*ast.StarExpr); ok {
			recv = star.X
		}
		if id, ok := recv.(*ast.Ident); ok {
			return id.Name + "." + fn.Name.Name
		}
	}
	return fn.Name.Name
}

// userRoleMentions reports whether n has a string literal or a lookup call for
// the kind k, or a name of taint.
func userRoleMentions(k kinds.Kind, taint map[string]bool, n ast.Node) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.BasicLit:
			found = found || userRoleKindLiteral(k, v)
		case *ast.CallExpr:
			found = found || userRoleCallsKind(v, k.Key)
		case *ast.Ident:
			found = found || taint[v.Name]
		}
		return !found
	})
	return found
}

// userRoleTaint returns the names in decl that are assigned from an expression
// that has a literal or a lookup for the kind k, or another such name. A key
// that a function returns for several kinds is not a literal for this.
func userRoleTaint(decl ast.Decl, k kinds.Kind) map[string]bool {
	taint := map[string]bool{}
	for changed := true; changed; {
		changed = false
		ast.Inspect(decl, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, rhs := range assign.Rhs {
				if !userRoleMentions(k, taint, rhs) {
					continue
				}
				for _, lhs := range assign.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" && !taint[id.Name] {
						taint[id.Name] = true
						changed = true
					}
				}
			}
			return true
		})
	}
	return taint
}

// userRoleDirectRead reports whether call is a Get or a List (or the get and
// list of a helper) with an argument that has the kind k by a literal or by a
// name of taint.
func userRoleDirectRead(call *ast.CallExpr, k kinds.Kind, taint map[string]bool) bool {
	if !slices.Contains([]string{"Get", "List", "get", "list"}, userRoleCalledName(call)) {
		return false
	}
	return slices.ContainsFunc(call.Args, func(arg ast.Expr) bool { return userRoleMentions(k, taint, arg) })
}

// TestStandardUserKindKeyFunctionsAreFound asserts that a function that
// returns the key of a kind as a string literal is found by its name, for a
// call of the function and of a method of that name, and that a function that
// returns no literal is not.
func TestStandardUserKindKeyFunctionsAreFound(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "k.go", `package k
func RoleKind(s string) (string, string) { if s == "" { return "globalrole", "" }; return "roletemplate", s }
func (x T) Key() string { return "feature" }
func Other(s string) string { return s }
func Declared()
`, 0)
	require.NoError(t, err)
	got := map[string][]string{}
	for _, decl := range file.Decls {
		fn := decl.(*ast.FuncDecl)
		got[fn.Name.Name] = userRoleReturnedKeys(fn)
	}
	assert.Equal(t, []string{"globalrole", "", "roletemplate"}, got["RoleKind"])
	assert.Equal(t, []string{"feature"}, got["Key"])
	assert.Empty(t, got["Other"])
	assert.Empty(t, got["Declared"])
	for src, want := range map[string]string{"RoleKind(s)": "RoleKind", "complete.RoleKind(s)": "RoleKind", "x.Key()": "Key", "f()()": ""} {
		expr, err := parser.ParseExpr(src)
		require.NoError(t, err, src)
		call, ok := expr.(*ast.CallExpr)
		require.True(t, ok, src)
		assert.Equal(t, want, userRoleCalledName(call), src)
	}
}

// TestStandardUserKindCallSpellingsAreFound asserts that the matcher of the
// scan finds a call of each of the six spellings that look a kind up with its
// key as a string literal, and does not find a call with another key or with
// an argument that is not a literal.
func TestStandardUserKindCallSpellingsAreFound(t *testing.T) {
	t.Parallel()
	for _, src := range []string{
		`kinds.Lookup("nodedriver")`,
		`kinds.ByKey("nodedriver")`,
		`mustKind("nodedriver")`,
		`kindRow("nodedriver")`,
		`kindGVR("nodedriver")`,
		`kind("nodedriver")`,
	} {
		expr, err := parser.ParseExpr(src)
		require.NoError(t, err, src)
		call, ok := expr.(*ast.CallExpr)
		require.True(t, ok, src)
		assert.True(t, userRoleCallsKind(call, "nodedriver"), src)
		assert.False(t, userRoleCallsKind(call, "feature"), "another key: %s", src)
	}
	for _, src := range []string{
		`kinds.Lookup(key)`,
		`mustKind(name)`,
		`kindRow(strings.ToLower(key))`,
		`kindGVR(keys[0])`,
		`other.Lookup("nodedriver")`,
		`lookup("nodedriver")`,
	} {
		expr, err := parser.ParseExpr(src)
		require.NoError(t, err, src)
		call, ok := expr.(*ast.CallExpr)
		require.True(t, ok, src)
		assert.False(t, userRoleCallsKind(call, "nodedriver"), src)
	}
}
