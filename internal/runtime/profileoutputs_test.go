package runtime

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
)

// profileRow is one tabular row with a name, for the name format.
type profileRow struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

func (r profileRow) Columns() []string { return []string{"NAME", "KIND"} }
func (r profileRow) Rows() [][]string  { return [][]string{{r.Name, r.Kind}} }

// TestNoTableWideNameOrTemplateOutputCarriesTheProfileObject asserts, for each
// form of the object, each result shape (text, tabular, bytes, the exec
// credential), a preview and an error, and each of the table, wide, name and
// template formats, that a run with the object writes the same stdout and
// stderr bytes as the same run without it, but for the text preview's lines
// that name the profile and the server URL. The template prints the whole
// view of the result or the preview.
func TestNoTableWideNameOrTemplateOutputCarriesTheProfileObject(t *testing.T) {
	t.Parallel()
	read := func(shape OutputShape, res Result) func() Command {
		return func() Command {
			return fakeRead{d: Descriptor{Name: "get widget", CommandType: ReadOnly, Shape: shape}, res: res}
		}
	}
	commands := map[string]func() Command{
		"a text result":    read(ShapeText, Result{Kind: "Widget", Data: map[string]any{"name": "w1"}, Text: "widget w1\n"}),
		"a tabular result": read(ShapeTabular, Result{Kind: "Widget", Data: profileRow{Name: "w1", Kind: "Widget"}}),
		"a bytes result":   read(ShapeBytes, Result{RawBytes: []byte("raw bytes\n")}),
		"an exec credential": read(ShapeExecJSON, Result{Raw: true, Data: map[string]any{
			"apiVersion": "client.authentication.k8s.io/v1", "kind": "ExecCredential", "status": map[string]any{"token": "t"}}}),
		"an error": func() Command {
			return fakeRead{d: Descriptor{Name: "get widget", CommandType: ReadOnly, Shape: ShapeTabular}, err: errors.New("boom")}
		},
		"a preview": func() Command {
			return fakeMutating{d: mutatingDesc(), eff: safety.Effect{PreviewSource: safety.PreviewServerDryRun, Action: safety.ActionUpdate,
				Target: "x", DisplayKind: "widget", DisplayName: "w1"}, exec: func(context.Context) (Result, error) { return Result{Kind: "Widget"}, nil }}
		},
	}
	forms := map[string]output.ProfileForm{"full": output.ProfileFull, "short": output.ProfileShort, "name-only": output.ProfileNameOnly}
	formats := []string{"table", "wide", "name", "template={{.}}"}
	run := func(t *testing.T, cmd Command, format string, profile *RunProfile, dryRun bool) (string, string) {
		t.Helper()
		var out, errBuf bytes.Buffer
		_, _ = Run(t.Context(), cmd, mapInput{}, IO{Out: &out, Err: &errBuf, Format: format, Profile: profile, DryRun: dryRun},
			safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable})
		return out.String(), errBuf.String()
	}
	for name, cmd := range commands {
		for formName, form := range forms {
			for _, format := range formats {
				t.Run(name+"/"+formName+"/"+format, func(t *testing.T) {
					t.Parallel()
					preview := name == "a preview"
					wantOut, wantErr := run(t, cmd(), format, nil, preview)
					gotOut, gotErr := run(t, cmd(), format, runProfileOf(form, fullObject(), false), preview)
					if preview && (format == "table" || format == "wide") {
						var kept []string
						named := 0
						for line := range strings.SplitSeq(gotOut, "\n") {
							if line == "  profile: alice-prod" || line == "  url: https://rancher.example.com" {
								named++
								continue
							}
							kept = append(kept, line)
						}
						if form == output.ProfileNameOnly {
							assert.Zero(t, named, "a name-only object names nothing in the text preview")
						} else {
							assert.Equal(t, 2, named, "the text preview names the profile and the server URL: %s", gotOut)
						}
						gotOut = strings.Join(kept, "\n")
					}
					assert.Equal(t, wantOut, gotOut, "stdout")
					assert.Equal(t, wantErr, gotErr, "stderr")
					for _, s := range []string{gotOut, gotErr} {
						assert.NotContains(t, s, fullObject().URL, "the object's URL")
						assert.NotContains(t, s, "alice-prod", "the object's name")
					}
				})
			}
		}
	}
}
