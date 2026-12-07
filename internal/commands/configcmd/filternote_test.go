package configcmd

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/stretchr/testify/assert"
)

// TestProjectFieldsKeepsOneKeyForTwoFilteredKeys asserts that two keys that
// differ only by a character the filter removed are one key of the json
// projection, the later value winning and each value exact, with no mark in a
// key, and that the text keeps both lines and the mark of the changed key.
func TestProjectFieldsKeepsOneKeyForTwoFilteredKeys(t *testing.T) {
	t.Parallel()
	fields := []field{{output.FilterValue("ab"), "first"}, {output.FilterValue("a\u200bb"), "s\u200bx"}}
	assert.Equal(t, map[string]any{"ab": "s\u200bx"}, projectFields(fields))
	var text clierr.Builder
	renderFields(fields, "", &text)
	got := text.Filtered().Marked()
	assert.True(t, clierr.HasRemovalMark(got), "the text has the mark of each changed key")
	assert.Equal(t, "ab: first\nab: sx\n", output.PrintableLines(got))
}
