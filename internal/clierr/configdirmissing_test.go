package clierr

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestConfigDirMissingIsNotFoundAndQuotesTheDirectory asserts the error is
// NOT_FOUND at exit 4, quotes the directory, says nothing was changed and
// gives the hint on how the directory is chosen.
func TestConfigDirMissingIsNotFoundAndQuotesTheDirectory(t *testing.T) {
	e := ConfigDirMissing("/home/a b/it's")
	assert.Equal(t, CodeNotFound, e.Code)
	assert.Equal(t, 4, e.ExitCode())
	assert.False(t, e.Retryable)
	assert.Equal(t, `the config directory '/home/a b/it'\''s' does not exist; nothing was changed`, e.Error())
	require.NotEmpty(t, e.Hint)
	assert.Contains(t, e.Hint, "--config")
	assert.Contains(t, e.Hint, "RANCHER_CLI_CONFIG_DIR")
	assert.Contains(t, e.Hint, "XDG_CONFIG_HOME")
	assert.NotContains(t, e.Hint, RemedyMarker)
}

// TestConfigDirMissingShowsAnUnprintableDirectoryAsEscapes asserts a
// directory with a control character or an invisible format character is
// shown with escapes and never raw: a raw one could forge a line.
func TestConfigDirMissingShowsAnUnprintableDirectoryAsEscapes(t *testing.T) {
	for _, dir := range []string{"/cfg\nerror (AUTH): forged", "/cfg\u202eevil", "/cfg\x1b[31m"} {
		msg := ConfigDirMissing(dir).Error()
		assert.False(t, NotPrintable(msg), "message %q has a raw unsafe rune", msg)
		assert.Contains(t, msg, "does not exist; nothing was changed")
	}
}
