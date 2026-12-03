package cli

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/config"
)

// TestThePluginRecordsNothingWhenItIgnoresTheConfigFile asserts that an exec
// plugin command run in a directory whose config.yaml another version wrote
// stores no usage event, whether or not that file turns recording off: the
// empty config the plugin reads in its place carries no telemetry setting,
// and the file's own setting is not read. The same commands in a directory of
// this version with no telemetry key store one event each: the rows can see
// a stored event.
func TestThePluginRecordsNothingWhenItIgnoresTheConfigFile(t *testing.T) {
	bodies := []struct {
		name, body string
		events     int
	}{
		{"an earlier version's file with telemetry off", "telemetry: false\n", 0},
		{"an earlier version's file with no telemetry key", "readOnly: false\n", 0},
		{"a newer version's file with telemetry off", "version: 3\ntelemetry: false\n", 0},
		{"a newer version's file with no telemetry key", "version: 3\n", 0},
		{"a file of this version with no telemetry key", "version: 2\n", 1},
	}
	commands := []struct {
		name string
		argv []string
	}{
		{"auth get-token", []string{"auth", "get-token", "--server", "https://127.0.0.1:9", "--cluster", "c-1", "--name", "kube"}},
		{"token", []string{"token", "--server", "https://127.0.0.1:9", "--user", "alice"}},
	}
	for _, b := range bodies {
		for _, c := range commands {
			t.Run(b.name+", "+c.name, func(t *testing.T) {
				dir := recordingEnv(t)
				require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(b.body), 0o600))
				r := runRecorded(t, newRoot(t), c.argv...)
				assert.Len(t, storedRuns(t, dir), b.events, "stored usage events: %s", r.stderr)
			})
		}
	}
}
