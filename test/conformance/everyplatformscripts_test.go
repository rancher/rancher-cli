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

// everyPlatformScripts lists the scripts that run on every platform,
// Windows included. A script with a ttyin line or a skip line does not.
var everyPlatformScripts = []string{
	scriptDir + "/token-shim.txtar",
	scriptDir + "/auth-list-profiles.txtar",
	scriptDir + "/delete-token-v3.txtar",
}

// requiredEveryPlatformScripts are the scripts that run on Windows today. Each
// must stay in everyPlatformScripts. Without this second list, a script could
// leave the first one and get a ttyin line or a skip line with no test failing.
var requiredEveryPlatformScripts = []string{
	scriptDir + "/token-shim.txtar",
	scriptDir + "/auth-list-profiles.txtar",
	scriptDir + "/delete-token-v3.txtar",
}

// terminalLines reports every command line of the script, before its first
// file marker, that waits for a terminal (ttyin) or skips the script (skip),
// including a condition such as [!unix] before the command. A comment that
// mentions either word is not a command and is left out.
func terminalLines(data []byte) []string {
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

// TestEveryPlatformScriptsListHasTheRequiredScripts asserts that the list of
// scripts that run on every platform has each required script.
func TestEveryPlatformScriptsListHasTheRequiredScripts(t *testing.T) {
	t.Parallel()
	for _, script := range requiredEveryPlatformScripts {
		assert.Contains(t, everyPlatformScripts, script, "%s runs on every platform and must stay in the list", script)
	}
}

// TestEveryPlatformScriptsHaveNoTerminalStep asserts that each script in the
// list exists and has no ttyin line and no skip line. A skip is silent in a
// CI job, and the script has to run on Windows, which has no pseudo-terminal
// for ttyin.
func TestEveryPlatformScriptsHaveNoTerminalStep(t *testing.T) {
	t.Parallel()
	for _, script := range everyPlatformScripts {
		t.Run(script, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(script)
			require.NoError(t, err)
			assert.Empty(t, terminalLines(data), "%s must run on every platform: no ttyin and no skip line", script)
		})
	}
}

// TestTerminalLinesFindsTheCommands asserts that the scan reads a command
// line with a condition or a CRLF ending, and ignores a comment and the lines
// after the first file marker.
func TestTerminalLinesFindsTheCommands(t *testing.T) {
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
	}, terminalLines([]byte(script)))
	assert.Empty(t, terminalLines([]byte("exec rancher token\n")))
}
