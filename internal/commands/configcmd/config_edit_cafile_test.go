package configcmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/remedytest"
)

// TestConfigEditSaysWhatTheFileIsOnceWhateverTheNumberOfChangedProfiles
// asserts the refusal of an edit that changes the URL of one profile, and of
// two profiles, names --cacert <file> and says what <file> is once, after the
// command that names it and before the move sequence of the first changed
// profile, never once per changed profile.
func TestConfigEditSaysWhatTheFileIsOnceWhateverTheNumberOfChangedProfiles(t *testing.T) {
	base := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://prod.example.com\n  stage:\n    url: https://stage.example.com\n")
	for _, tc := range []struct {
		name, edited string
		changed      []string
	}{
		{"one changed profile", cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://other.example.com\n  stage:\n    url: https://stage.example.com\n"), []string{"profiles.prod changed"}},
		{"two changed profiles", cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://other.example.com\n  stage:\n    url: https://another.example.com\n"), []string{"profiles.prod changed", "profiles.stage changed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("EDITOR", "fake-editor")
			dir := t.TempDir()
			seedConfigFile(t, dir, base)
			cmd := &configEditCmd{dir: dir, launchEditor: writesContent(tc.edited)}
			_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
			var ce *clierr.Error
			require.ErrorAs(t, err, &ce)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			msg := ce.Message
			for _, changed := range tc.changed {
				assert.Contains(t, msg, changed)
			}
			remedytest.AssertClauseOnce(t, msg, config.CAFileMeaning, config.CAFileArg("--cacert"), false)
			assert.Less(t, strings.Index(msg, config.CAFileMeaning), strings.Index(msg, "; move it to another URL with: "), "and comes before the move sequence of the first changed profile: %s", msg)
		})
	}
}
