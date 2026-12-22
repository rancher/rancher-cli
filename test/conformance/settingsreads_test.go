package conformance

import (
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// settingReaderFile is the file of the reader of the Rancher settings that an
// engine command uses: the local cluster's Kubernetes API first and, after a
// 403, the Steve API as the caller.
const settingReaderFile = "internal/engine/resources/steveread.go"

// settingsReadFiles are the files of internal/engine, other than the file of
// the reader, that have a string literal for the Rancher setting resource,
// each with the reason it may read or name settings on its own.
var settingsReadFiles = map[string]string{
	"internal/engine/kinds/kinds.go":                           "the setting row; get and patch of the setting kind read settings through the Kubernetes API only",
	"internal/engine/catalog/clustervalues.go":                 "readSetting reads server-url and system-default-registry through the Steve API only, for app install, app upgrade, extension install and extension upgrade",
	"internal/engine/observe/targets.go":                       "settingKind, which support-bundle reads through the Kubernetes API only",
	"internal/engine/provisioning/complete/cloudcredential.go": "the completion of create cloud-credential reads kev2-operators through the Kubernetes API only",
	"internal/engine/provisioning/complete/upgrade.go":         "the completion of cluster upgrade reads imported-cluster-version-management through the Kubernetes API only",
}

// settingNameFiles are the package-level names that carry the setting resource
// in a string literal or in a call that has one as an argument, each with the
// files that may use it.
var settingNameFiles = map[string][]string{
	"settingKind":     {"internal/engine/observe/targets.go", "internal/engine/observe/bundle.go"},
	"settingType":     {"internal/engine/catalog/clustervalues.go"},
	"settingResource": {"internal/engine/provisioning/complete/cloudcredential.go"},
}

// settingGetCallers are the files that read a setting with resources.GetSetting.
var settingGetCallers = []string{
	"internal/engine/k3k/virtualapply.go",
	"internal/engine/provisioning/versions.go",
	"internal/engine/provisioning/upgrade.go",
	"internal/engine/provisioning/importedday2.go",
	"internal/engine/provisioning/cloudcredwrite.go",
}

// settingFuncFiles are the package-level functions and methods of the files
// of settingsReadFiles and settingNameFiles, the kind table (kinds.go) aside,
// whose body has a setting literal or uses a name of settingNameFiles, each as
// the directory of its package and its name, with the files that may use it.
var settingFuncFiles = map[string][]string{
	"internal/engine/catalog:readSetting": {
		"internal/engine/catalog/clustervalues.go",
		"internal/engine/catalog/chartplan.go",
		"internal/engine/catalog/extensionplan.go",
	},
	"internal/engine/observe:collectSettings":             {"internal/engine/observe/bundle.go"},
	"internal/engine/provisioning/complete:alibabaActive": {"internal/engine/provisioning/complete/cloudcredential.go"},
	"internal/engine/provisioning/complete:settingFor":    {"internal/engine/provisioning/complete/upgrade.go"},
}

// settingText reports whether s is the name of the setting resource, a path
// that has the segment settings, or the Steve type of the setting.
func settingText(s string) bool {
	if s == "setting" || s == "settings" || strings.Contains(s, "management.cattle.io.setting") {
		return true
	}
	path, _, _ := strings.Cut(s, "?")
	return strings.Contains(path, "/") && slices.Contains(strings.Split(path, "/"), "settings")
}

// settingLiteral reports whether e is a string literal for which settingText
// is true.
func settingLiteral(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	s, err := strconv.Unquote(lit.Value)
	return err == nil && settingText(s)
}

// carriesSetting reports whether e is a setting literal or a call that has one
// as a direct argument.
func carriesSetting(e ast.Expr) bool {
	if settingLiteral(e) {
		return true
	}
	call, ok := e.(*ast.CallExpr)
	return ok && slices.ContainsFunc(call.Args, settingLiteral)
}

// settingFuncKey is the key of settingFuncFiles for the function that fn
// declares in the file at path.
func settingFuncKey(path string, fn *ast.FuncDecl) string {
	return path[:strings.LastIndex(path, "/")] + ":" + fn.Name.Name
}

// TestEngineReadsSettingsOnlyThroughGetSetting asserts that, in every non-test
// Go file under internal/engine, a string literal for the setting resource is
// in the file of the reader or in a file of settingsReadFiles; that each of
// those files has one and has a reason; that the package-level names that
// carry the resource are the keys of settingNameFiles and are used only in
// their files; that the functions of those files that read a setting are the
// keys of settingFuncFiles and are used only in their files; and that
// GetSetting is called from each file of settingGetCallers.
func TestEngineReadsSettingsOnlyThroughGetSetting(t *testing.T) {
	t.Parallel()
	tree := parseSourceTree()
	require.NoError(t, tree.err)

	var offenders []string
	withLiteral := map[string]bool{}
	foundNames := map[string]bool{}
	var nameUses []string
	usedIn := map[string]map[string]bool{}
	foundFuncs := map[string]bool{}
	funcIn := map[string]map[string]bool{}
	var funcUses []string
	funcDirs := map[string]map[string]string{}
	for key := range settingFuncFiles {
		dir, name, _ := strings.Cut(key, ":")
		if funcDirs[dir] == nil {
			funcDirs[dir] = map[string]string{}
		}
		funcDirs[dir][name] = key
	}
	scanned := func(path string) bool {
		if _, listed := settingsReadFiles[path]; listed {
			return true
		}
		for _, files := range settingNameFiles {
			if slices.Contains(files, path) {
				return true
			}
		}
		return false
	}
	for i, file := range tree.files {
		path := tree.paths[i]
		if !strings.HasPrefix(path, "internal/engine/") {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.BasicLit:
				if settingLiteral(v) {
					withLiteral[path] = true
					if _, listed := settingsReadFiles[path]; !listed && path != settingReaderFile {
						offenders = append(offenders, tree.fset.Position(v.Pos()).String()+": "+v.Value)
					}
				}
			case *ast.Ident:
				if key, isFunc := funcDirs[path[:strings.LastIndex(path, "/")]][v.Name]; isFunc {
					if funcIn[key] == nil {
						funcIn[key] = map[string]bool{}
					}
					funcIn[key][path] = true
					if !slices.Contains(settingFuncFiles[key], path) {
						funcUses = append(funcUses, tree.fset.Position(v.Pos()).String()+": "+v.Name)
					}
				}
				if files, isName := settingNameFiles[v.Name]; isName {
					if usedIn[v.Name] == nil {
						usedIn[v.Name] = map[string]bool{}
					}
					usedIn[v.Name][path] = true
					if !slices.Contains(files, path) {
						nameUses = append(nameUses, tree.fset.Position(v.Pos()).String()+": "+v.Name)
					}
				}
			}
			return true
		})
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && scanned(path) && path != "internal/engine/kinds/kinds.go" {
				reads := false
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					switch v := n.(type) {
					case *ast.BasicLit:
						reads = reads || settingLiteral(v)
					case *ast.Ident:
						_, isName := settingNameFiles[v.Name]
						reads = reads || isName
					}
					return !reads
				})
				if reads {
					foundFuncs[settingFuncKey(path, fn)] = true
				}
			}
			gen, ok := decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.VAR && gen.Tok != token.CONST) {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || !slices.ContainsFunc(value.Values, carriesSetting) {
					continue
				}
				for _, name := range value.Names {
					if name.Name != "_" {
						foundNames[name.Name] = true
					}
				}
			}
		}
	}
	assert.Empty(t, offenders, "an engine command reads a setting with resources.GetSetting; a file that has the setting resource in a literal for another reason is a key of settingsReadFiles, with its reason")
	assert.Empty(t, nameUses, "each of the names %v is used only in its files", slices.Sorted(maps.Keys(settingNameFiles)))
	assert.True(t, withLiteral[settingReaderFile], "%s has no literal for the setting resource", settingReaderFile)
	for path, reason := range settingsReadFiles {
		assert.NotEmpty(t, reason, path)
		assert.True(t, withLiteral[path], "settingsReadFiles lists %s, which has no literal for the setting resource", path)
	}
	assert.Equal(t, slices.Sorted(maps.Keys(settingNameFiles)), slices.Sorted(maps.Keys(foundNames)),
		"the package-level names that carry the setting resource are the keys of settingNameFiles")
	assert.Empty(t, funcUses, "each of the functions %v is used only in its files", slices.Sorted(maps.Keys(settingFuncFiles)))
	assert.Equal(t, slices.Sorted(maps.Keys(settingFuncFiles)), slices.Sorted(maps.Keys(foundFuncs)),
		"the functions of the files of settingsReadFiles and settingNameFiles that read a setting are the keys of settingFuncFiles")
	for key, files := range settingFuncFiles {
		for _, path := range files {
			assert.True(t, funcIn[key][path], "settingFuncFiles lists %s for %s, which does not use it", key, path)
		}
	}
	for name, files := range settingNameFiles {
		for _, path := range files {
			assert.True(t, usedIn[name][path], "settingNameFiles lists %s for %s, which does not use it", name, path)
		}
	}
	for _, path := range settingGetCallers {
		assert.True(t, calledFrom(tree, "GetSetting", path), "settingGetCallers lists %s, which does not call GetSetting", path)
	}
}
