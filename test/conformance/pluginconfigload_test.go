package conformance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// strictConfigLoaders are the functions of internal/token, internal/config and
// internal/cli that load config.yaml with the strict reading, each as "path
// function", with why no exec plugin command reaches it with the strict
// reading. A load an exec plugin command reaches goes through
// config.LoadForPlugin, or through a config.Reading its caller passes down.
var strictConfigLoaders = map[string]string{
	"internal/config/pluginconfig.go Reading.Load":           "the strict reading itself; the exec plugin's reading goes to LoadForPlugin",
	"internal/config/pluginconfig.go readingOf":              "a config no load made reads strictly; every config LoadForPlugin builds carries the exec plugin's reading",
	"internal/config/config.go LoadAndStore":                 "the strict pairing of the commands and tests that open a store; the CLI adapter and the legacy token command pass the command's reading to LoadAndStoreWith",
	"internal/config/credstore.go keychainIsTheStore":        "reached only through DeleteLoginToken, which auth logout and auth delete-profile call; no exec plugin command deletes a login",
	"internal/config/credstore.go OpenStore":                 "no production caller: test support opens a fake credential helper through it",
	"internal/token/deletetoken.go deleteTokenCmd.Execute":   "auth delete-token, not an exec plugin command",
	"internal/token/listtokens.go listTokensCmd.Execute":     "auth list-tokens, not an exec plugin command",
	"internal/token/revocation.go Deletion.Settle":           "reached only from auth logout, auth delete-profile and auth delete-token; no exec plugin command revokes through it",
	"internal/config/credstore_exec.go ReadHelperCredential": "reached only from auth login --from-helper, not an exec plugin command",
	"internal/config/helperstamp.go OnePassReadError":        "reached only from the reads of a logout's revoke plan and of rancher kubeconfig's login lookup; the exec plugin reads again through its own builder",
	"internal/cli/upload.go recordingStillOn":                "an exec plugin run uploads no events (currentInvocation().ExecPlugin) and never reaches the sender that calls it",
	"internal/cli/adapter.go configReading":                  "returns the strict reading for every command but the exec plugin's",
	"internal/cli/adapter.go lineReading":                    "a command line that ends at no command built from a descriptor runs no exec plugin command",
}

// strictLoadSite reports whether n loads config.yaml strictly: a call of Load
// or LoadAndStore of internal/config, or the value ReadStrict handed on.
// inConfig says n is in internal/config, which names them without the package.
func strictLoadSite(n ast.Node, inConfig bool) (string, bool) {
	switch v := n.(type) {
	case *ast.CallExpr:
		switch fun := v.Fun.(type) {
		case *ast.Ident:
			if inConfig && (fun.Name == "Load" || fun.Name == "LoadAndStore") {
				return fun.Name, true
			}
		case *ast.SelectorExpr:
			if id, ok := fun.X.(*ast.Ident); ok && id.Name == "config" && (fun.Sel.Name == "Load" || fun.Sel.Name == "LoadAndStore") {
				return "config." + fun.Sel.Name, true
			}
		}
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok && id.Name == "config" && v.Sel.Name == "ReadStrict" {
			return "config.ReadStrict", true
		}
	case *ast.Ident:
		if inConfig && v.Name == "ReadStrict" {
			return "ReadStrict", true
		}
	}
	return "", false
}

// TestEveryConfigLoadAPluginCommandReachesGoesThroughThePluginBuilder asserts,
// by a scan of the non-test files of internal/token, internal/config and
// internal/cli, that every strict load of config.yaml - a call of Load or
// LoadAndStore, or the strict reading named as a value - is in a function of
// strictConfigLoaders, which says why no exec plugin command reaches it. Every
// other load in those packages goes through config.LoadForPlugin or a
// config.Reading the caller passes down: an exec plugin command ignores a
// config file of another version wherever it loads the file. A row that
// matches no load fails.
func TestEveryConfigLoadAPluginCommandReachesGoesThroughThePluginBuilder(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	used := map[string]bool{}
	var unlisted []string
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "/testdata/") {
			continue
		}
		dir := path[:strings.LastIndex(path, "/")]
		if dir != "internal/token" && dir != "internal/config" && dir != "internal/cli" {
			continue
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, perr, path)
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := path + " " + selectionFuncName(fd)
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				what, ok := strictLoadSite(n, dir == "internal/config")
				if !ok {
					return true
				}
				if _, listed := strictConfigLoaders[key]; listed {
					used[key] = true
					return false
				}
				unlisted = append(unlisted, fset.Position(n.Pos()).String()+": "+what+" in "+selectionFuncName(fd))
				return false
			})
		}
	}
	assert.Empty(t, unlisted, "a strict config load outside strictConfigLoaders: an exec plugin command loads config.yaml through config.LoadForPlugin or the reading its caller passes")
	for key := range strictConfigLoaders {
		assert.True(t, used[key], "strictConfigLoaders row %q matched no load; remove it", key)
	}
}

// pluginReadingUses are the functions outside internal/token that name the
// exec plugin's reading of config.yaml - a call of config.LoadForPlugin or the
// value config.ReadForPlugin - each as "path function", with why no command
// but an exec plugin command loads config.yaml through it with that reading.
// That reading turns a config file of another version into the empty config;
// a command that reached it would act on a bare install instead of refusing
// the file.
var pluginReadingUses = map[string]string{
	"internal/config/pluginconfig.go Reading.Load":       "loads with the reading its caller passes, and only that one",
	"internal/config/pluginconfig.go LoadForPlugin":      "the builder itself: every config it builds carries the exec plugin's reading",
	"internal/config/resolve.go reloadStamp":             "compares the reading of a config already loaded; it loads nothing",
	"internal/config/cachepause.go TryResumeCacheWrites": "called only from the exec plugin's token command",
	"internal/cli/adapter.go configReading":              "returns the exec plugin's reading only for the descriptors of shape ShapeExecJSON, the exec plugin commands",
}

// pluginReadingSite reports whether n names the exec plugin's reading:
// LoadForPlugin or ReadForPlugin of internal/config. inConfig says n is in
// internal/config, which names them without the package.
func pluginReadingSite(n ast.Node, inConfig bool) (string, bool) {
	isName := func(s string) bool { return s == "LoadForPlugin" || s == "ReadForPlugin" }
	switch v := n.(type) {
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok && id.Name == "config" && isName(v.Sel.Name) {
			return "config." + v.Sel.Name, true
		}
	case *ast.Ident:
		if inConfig && isName(v.Name) {
			return v.Name, true
		}
	}
	return "", false
}

// TestEveryPluginReadingOutsideTheTokenPackageIsListed asserts, by a scan of
// the non-test Go files outside internal/token, that every function naming the
// exec plugin's reading of config.yaml (a call of config.LoadForPlugin or the
// value config.ReadForPlugin) is in pluginReadingUses, which says why only an
// exec plugin command loads through it with that reading. The reading comes
// from the command's descriptor; a function that both kinds of command call
// never chooses it. A row that matches no use fails.
func TestEveryPluginReadingOutsideTheTokenPackageIsListed(t *testing.T) {
	t.Parallel()
	files, err := repositoryFiles()
	require.NoError(t, err)
	fset := token.NewFileSet()
	used := map[string]bool{}
	var unlisted []string
	for _, path := range files {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "/testdata/") {
			continue
		}
		dir := path[:max(strings.LastIndex(path, "/"), 0)]
		if dir == "internal/token" {
			continue
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(t, perr, path)
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			key := path + " " + selectionFuncName(fd)
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				what, ok := pluginReadingSite(n, dir == "internal/config")
				if !ok {
					return true
				}
				if _, listed := pluginReadingUses[key]; listed {
					used[key] = true
					return false
				}
				unlisted = append(unlisted, fset.Position(n.Pos()).String()+": "+what+" in "+selectionFuncName(fd))
				return false
			})
		}
	}
	assert.Empty(t, unlisted, "the exec plugin's reading named outside pluginReadingUses: a command that is not an exec plugin command must never load config.yaml that way")
	for key := range pluginReadingUses {
		assert.True(t, used[key], "pluginReadingUses row %q matched no use; remove it", key)
	}
}
