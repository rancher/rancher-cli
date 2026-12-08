package cli

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// profileRemovers is every command that removes a profile, with the command
// line that removes alice, the default of the profile fixture.
var profileRemovers = map[string][]string{
	"auth delete-profile": {"auth", "delete-profile", "alice"},
}

// profileKeepers is every other command that writes the directory, with why
// it removes no profile.
var profileKeepers = map[string]string{
	"auth delete-token":        "deletes exec-credential cache records and the tokens they recorded; every profile stays",
	"auth get-token":           "the kubectl plugin: it writes kubectl logins and cache records, never a profile",
	"auth list-tokens":         "lists the exec-credential cache records",
	"auth list-profiles":       "lists the profiles and kubectl logins from config.yaml; it writes nothing",
	"auth login":               "creates or renews a profile; a failed login removes only the profile it created in the same run, which was never the default before it",
	"auth logout":              "removes logins and their tokens; every profile stays",
	"auth set-default-profile": "sets or clears the default; it removes no profile",
	"auth set-server-ca":       "writes the CA of the profiles at one server",
	"auth status":              "reads the directory",
	"completion":               "prints a shell script",
	"config edit":              "refuses an edit that removes a profile or a kubectl login",
	"config path":              "prints a path",
	"config set-completion":    "writes the completion setting",
	"config set-token-reuse":   "writes the token reuse setting",
	"config status":            "reads the directory",
	"kubeconfig":               "prints a kubeconfig",
	"skill install":            "writes the agent skill files",
	"skill status":             "reads the agent skill files",
	"skill uninstall":          "removes the agent skill files",
	"telemetry off":            "writes the telemetry setting",
	"telemetry on":             "writes the telemetry setting",
	"telemetry reset":          "deletes the recorded events and the telemetry state; config.yaml keeps its profiles",
	"telemetry show":           "reads the recorded events",
	"telemetry status":         "reads the telemetry setting",
	"telemetry upload":         "sends the recorded events",
	"token":                    "the compatibility adapter of the kubectl plugin: it writes cache records, never a profile",
}

// TestEveryCommandThatRemovesAProfileClearsTheDefault asserts that every
// Local command of the manifest, the commands that write the directory, has
// a row in profileRemovers or profileKeepers and not both, and that each
// remover run on the default profile removes it and clears the default,
// and run on another profile leaves the default as it was. Not parallel: it
// sets the process environment.
func TestEveryCommandThatRemovesAProfileClearsTheDefault(t *testing.T) {
	restoreRawArgv(t)
	_, local := localCommands(t)
	var names []string
	for _, c := range local {
		names = append(names, c.Name)
		_, removes := profileRemovers[c.Name]
		_, keeps := profileKeepers[c.Name]
		assert.True(t, removes != keeps, "%s needs one row, in profileRemovers or in profileKeepers", c.Name)
	}
	for name := range profileRemovers {
		assert.Contains(t, names, name, "the row for %s names no Local command", name)
	}
	for name := range profileKeepers {
		assert.Contains(t, names, name, "the row for %s names no Local command", name)
	}

	for name, argv := range profileRemovers {
		t.Run(name+" of the default", func(t *testing.T) {
			f := newProfileFixture(t)
			_, stderr, code := runProfileWithStdin(t, argv, "")
			require.Zero(t, code, stderr)
			assert.NotContains(t, f.loadEntries(t), "alice")
			assert.Empty(t, f.currentServer(t), "a default that names a removed profile is cleared")
		})
		t.Run(name+" of another profile", func(t *testing.T) {
			f := newProfileFixture(t)
			other := slices.Clone(argv)
			other[slices.Index(other, "alice")] = "bob"
			_, stderr, code := runProfileWithStdin(t, other, "")
			require.Zero(t, code, stderr)
			assert.NotContains(t, f.loadEntries(t), "bob")
			assert.Equal(t, "alice", f.currentServer(t), "the default stays")
		})
	}
}
