package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestNoDefaultProfileMessageGivesTheProfileFlagAndTheEnvironmentVariable
// asserts that every form of the NO_DEFAULT_PROFILE message, before the
// commands that set the default, says to pass --profile or to set
// RANCHER_CLI_PROFILE, that a run selects a profile from the variable the
// message gives, and that the description of the error code mentions the same
// variable.
func TestNoDefaultProfileMessageGivesTheProfileFlagAndTheEnvironmentVariable(t *testing.T) {
	many := make([]string, 0, clierr.CandidateLimit+2)
	for i := range clierr.CandidateLimit + 2 {
		many = append(many, fmt.Sprintf("p%02d", i))
	}
	rows := []struct {
		name     string
		profiles []string
		dangling string
		want     string
	}{
		{"two profiles", []string{"a", "b"}, "", "no default profile; the profiles are a, b; name one with --profile <name> or set RANCHER_CLI_PROFILE to <name>; or make it the default with: "},
		{"one profile", []string{"a"}, "", "no default profile; the only profile is 'a'; name it with --profile 'a' or set RANCHER_CLI_PROFILE to 'a'; or make it the default with: "},
		{"two profiles and a default that names none", []string{"a", "b"}, "gone", "no default profile: the default is 'gone', and no profile has that name; the profiles are a, b; name one with --profile <name> or set RANCHER_CLI_PROFILE to <name>; or make it the default with: "},
		{"one profile and a default that names none", []string{"a"}, "gone", "no default profile: the default is 'gone', and no profile has that name; the only profile is 'a'; name it with --profile 'a' or set RANCHER_CLI_PROFILE to 'a'; or make it the default with: "},
		{"more profiles than the message lists", many, "", "and 2 more; name one with --profile <name> or set RANCHER_CLI_PROFILE to <name>; or make it the default with: "},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ce := errNoDefaultProfile(row.profiles, row.dangling)
			assert.Equal(t, clierr.CodeNoDefaultProfile, ce.Code)
			assert.Contains(t, ce.Message, row.want)

			_, afterSet, found := strings.Cut(ce.Message, " or set ")
			require.True(t, found, ce.Message)
			variable, _, found := strings.Cut(afterSet, " to ")
			require.True(t, found, ce.Message)

			t.Setenv(variable, "chosen")
			sel, _ := NewSelection("", false)
			assert.Equal(t, Selection{Name: "chosen", Source: SelectedByVariable}, sel, "a run selects a profile from %s", variable)

			var described bool
			for _, info := range clierr.Codes() {
				if info.Code == clierr.CodeNoDefaultProfile {
					described = strings.Contains(info.Desc, variable)
				}
			}
			assert.True(t, described, "the description of %s mentions %s", clierr.CodeNoDefaultProfile, variable)
		})
	}
}
