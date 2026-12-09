package conformance

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/txtar"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const tokenShimScript = scriptDir + "/token-shim.txtar"

// tokenShimTerminalLines reports every command line of the script, before
// its first file marker, that waits for a terminal (ttyin) or skips the
// script (skip), including a condition such as [!unix] before the command.
// A comment that mentions either word is not a command and is left out.
func tokenShimTerminalLines(data []byte) []string {
	var hits []string
	line := 0
	for text := range strings.Lines(string(txtar.Parse(data).Comment)) {
		line++
		trimmed := strings.TrimSpace(text)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if scriptCallsCommand(trimmed, []string{"ttyin", "skip"}) {
			hits = append(hits, strconv.Itoa(line)+": "+trimmed)
		}
	}
	return hits
}

// TestTokenShimScriptHasNoTerminalStep asserts that the token shim script
// has no ttyin line and no skip line. A skip is silent in a CI job, and the
// script has to run on Windows, which has no pseudo-terminal for ttyin.
func TestTokenShimScriptHasNoTerminalStep(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(tokenShimScript)
	require.NoError(t, err)
	assert.Empty(t, tokenShimTerminalLines(data), "%s must run on every platform: no ttyin and no skip line", tokenShimScript)
}

// TestTokenShimTerminalLinesFindsTheCommands asserts that the scan reads a
// command line with a condition or a CRLF ending, and ignores a comment and
// the lines after the first file marker.
func TestTokenShimTerminalLinesFindsTheCommands(t *testing.T) {
	t.Parallel()
	script := "# a skip or a ttyin in a comment\r\n" +
		"[!unix] skip 'needs a terminal'\r\n" +
		"exec rancher auth login\r\n" +
		"ttyin -stdin creds.txt\r\n" +
		"! ttyin -stdin creds.txt\n" +
		"-- ttyin --\n" +
		"ttyin -stdin fixture\n"
	assert.Equal(t, []string{
		"2: [!unix] skip 'needs a terminal'",
		"4: ttyin -stdin creds.txt",
		"5: ! ttyin -stdin creds.txt",
	}, tokenShimTerminalLines([]byte(script)))
	assert.Empty(t, tokenShimTerminalLines([]byte("exec rancher token\n")))
}
