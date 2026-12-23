package token

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestTheRefusalForNoInputSaysSoAndSaysWhichFlagToRemove asserts that a
// refusal whose reason is --no-input says "this call has --no-input" in its
// head, and that its first remedy removes --no-input from the args of the exec
// block and then runs kubectl once in a terminal; and that a refusal for want
// of a terminal keeps its head and its first remedy.
func TestTheRefusalForNoInputSaysSoAndSaysWhichFlagToRemove(t *testing.T) {
	const (
		noTerminalHead = "interactive login required for auth config local; this call has no terminal"
		noInputHead    = "interactive login required for auth config local; this call has --no-input"
		withoutFlag    = "remove --no-input from the args of the exec block, then run kubectl once in a terminal and sign in"
	)
	cmd := tokenCmd{dir: t.TempDir()}
	for _, tc := range []struct {
		name string
		err  error
		call noTerminalCall
		want string
	}{
		{"no terminal, a login kept", interactiveLoginRequired("local", false), noTerminalCall{keepsLogin: true},
			noTerminalHead + "; run kubectl once in a terminal and sign in; "},
		{"no terminal, a --name", interactiveLoginRequired("local", false), noTerminalCall{name: "prod-c-1"},
			noTerminalHead + "; run kubectl once in a terminal and sign in; the token it keeps lasts until it expires; "},
		{"no terminal, nothing kept", interactiveLoginRequired("local", false), noTerminalCall{},
			noTerminalHead + "; add --name or --user-id to the exec block in the kubeconfig, since a sign-in in a terminal would not be kept; "},
		{"--no-input, a login kept", interactiveLoginRequired("local", true), noTerminalCall{keepsLogin: true},
			noInputHead + "; " + withoutFlag + "; "},
		{"--no-input, a --name", interactiveLoginRequired("local", true), noTerminalCall{name: "prod-c-1"},
			noInputHead + "; " + withoutFlag + "; the token it keeps lasts until it expires; "},
		{"--no-input, nothing kept", interactiveLoginRequired("local", true), noTerminalCall{},
			noInputHead + "; remove --no-input from the args of the exec block in the kubeconfig and add --name or --user-id to it, since a sign-in in a terminal would not be kept; "},
		{"a menu no config can answer, no terminal", clierr.New(clierr.CodeAmbiguousSelection, "x").WithCause(&providerChoiceNeedsTerminal{configs: []string{"local", "openldap"}}), noTerminalCall{keepsLogin: true},
			"interactive login required for one of the auth configs local, openldap; this call has no terminal; run kubectl once in a terminal and sign in; "},
		{"a menu no config can answer, --no-input", clierr.New(clierr.CodeAmbiguousSelection, "x").WithCause(&providerChoiceNeedsTerminal{configs: []string{"local", "openldap"}, noInput: true}), noTerminalCall{keepsLogin: true},
			"interactive login required for one of the auth configs local, openldap; this call has --no-input; " + withoutFlag + "; "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := tc.call
			call.serverURL = "https://r.example.com"
			ce, ok := clierrOf(cmd.withNoTerminalRemedies(tc.err, call))
			require.True(t, ok)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			assert.Contains(t, oneLine(clierr.ExpandRemedies(ce.Message, "")), tc.want)
		})
	}
}
