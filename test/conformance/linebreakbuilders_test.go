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

// lineBreakBuilders are the production files that may call each function of
// clierr that writes a line break, each file with the reason. A row names a
// file that exists and calls the function.
var lineBreakBuilders = map[string]map[string]string{
	"HeadAndSteps": {
		"internal/token/noterminal.go": "the exec plugin's no-terminal error: a first line that says what failed and a line for each remedy",
	},
	"AddNoteLine": {
		"internal/clierr/remedy.go":  "the cut of a text with lines after the commands that need --profile: the note is a line of its own",
		"internal/runtime/remedy.go": "the cut of a text with lines for a directory that cannot be printed: the note is a line of its own",
	},
}

// TestOnlyThePluginRefusalsBuildALineBreak asserts that no production file
// outside internal/token/noterminal.go calls clierr.HeadAndSteps, that
// clierr.AddNoteLine, which starts a line for a note after a cut, is called
// only from the two files that cut a text with lines, and that no production
// file outside internal/clierr names clierr.LineBreak: the split, flatten and
// note functions take the break from a message and never build one.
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
					if files, ok := lineBreakBuilders[obj.Name()]; ok {
						if _, ok := files[rel]; ok {
							used[obj.Name()+" "+rel] = true
						} else {
							findings = append(findings, rel+": calls clierr."+obj.Name()+", which writes a line break; see lineBreakBuilders")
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
	for name, files := range lineBreakBuilders {
		for file, reason := range files {
			assert.NotEmpty(t, reason, file)
			assert.True(t, used[name+" "+file], "the row for %s matches no call of clierr.%s; remove it", file, name)
		}
	}
}
