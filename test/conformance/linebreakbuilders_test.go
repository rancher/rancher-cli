package conformance

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lineBreakBuilderFiles are the production files that may call
// clierr.HeadAndSteps, each with the reason. A row names a file that exists.
var lineBreakBuilderFiles = map[string]string{
	"internal/token/noterminal.go": "the exec plugin's no-terminal error: a first line that says what failed and a line for each remedy",
}

// TestOnlyThePluginRefusalsBuildALineBreak asserts that no production file
// outside internal/token/noterminal.go calls clierr.HeadAndSteps, and that no
// production file outside internal/clierr names clierr.LineBreak: the cut,
// split, flatten and note functions take the break from a message and never
// build one.
func TestOnlyThePluginRefusalsBuildALineBreak(t *testing.T) {
	t.Parallel()
	pkgs, err := fieldManagerPackages()
	require.NoError(t, err)
	used := map[string]bool{}
	var findings []string
	for _, pkg := range pkgs {
		for _, f := range pkg.Syntax {
			filename := filepath.ToSlash(pkg.Fset.Position(f.Pos()).Filename)
			rel := filename[strings.LastIndex(filename, "/internal/")+1:]
			if i := strings.Index(filename, "/test/"); i >= 0 && !strings.Contains(filename, "/internal/") {
				rel = filename[i+1:]
			}
			ast.Inspect(f, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				obj, ok := pkg.TypesInfo.Uses[id]
				if !ok || obj.Pkg() == nil || obj.Pkg().Path() != modulePrefix+"internal/clierr" {
					return true
				}
				switch obj.(type) {
				case *types.Func:
					if obj.Name() == "HeadAndSteps" {
						if _, ok := lineBreakBuilderFiles[rel]; ok {
							used[rel] = true
						} else {
							findings = append(findings, rel+": calls clierr.HeadAndSteps; only the plugin's no-terminal error builds lines")
						}
					}
				case *types.Var:
					if obj.Name() == "LineBreak" && pkg.PkgPath != modulePrefix+"internal/clierr" {
						findings = append(findings, rel+": names clierr.LineBreak; use HeadAndSteps, SplitSteps, FlattenBreak, AddNote or AddNoteLine")
					}
				}
				return true
			})
		}
	}
	assert.Empty(t, findings)
	for file, reason := range lineBreakBuilderFiles {
		assert.NotEmpty(t, reason, file)
		assert.True(t, used[file], "the row for %s matches no call of clierr.HeadAndSteps; remove it", file)
	}
}
