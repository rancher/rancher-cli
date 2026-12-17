package cli

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// editionGatedCommands are the commands that a server's edition gates: the
// ones whose descriptor has an edition requirement.
var editionGatedCommands = []string{"create virtual-cluster", "delete virtual-cluster"}

// TestTheCommandsWithTheEditionGateAreTheWrittenList asserts that the
// registered commands whose descriptor has an edition requirement are exactly
// editionGatedCommands: a command joins the list on purpose.
func TestTheCommandsWithTheEditionGateAreTheWrittenList(t *testing.T) {
	t.Parallel()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	var got []string
	for _, c := range wr.reg.Commands() {
		if d := c.Describe(); d.Edition.IsSet() {
			got = append(got, d.Name)
		}
	}
	slices.Sort(got)
	assert.Equal(t, editionGatedCommands, got)
}

// TestTheEditionGatedCommandsAreMarkedPrimeOnEveryEdition asserts, with a
// community server and a Rancher Prime server as the configured profile, that
// each command of editionGatedCommands has the Prime sentence in its help,
// the [Prime] marker on its row of its group's help, prime and learnMore in its
// schema, and a place among the completion candidates of its group, and that
// none of these sends a request to the server.
func TestTheEditionGatedCommandsAreMarkedPrimeOnEveryEdition(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	for _, prime := range []string{"false", "true"} {
		srv, other := editionServer(t, http.StatusOK, `{"Version":"v2.16.0","RancherPrime":"`+prime+`"}`)
		dir := grConfigDir(t, srv)
		for _, name := range editionGatedCommands {
			group, leaf, _ := strings.Cut(name, " ")
			where := "RancherPrime " + prime + ": " + name

			stdout, _, err := grRun(t, grRoot(t), dir, group, leaf, "--help")
			require.NoError(t, err, where)
			assert.Contains(t, string(stdout), runtime.PrimeSentence, where)

			stdout, _, err = grRun(t, grRoot(t), dir, group, "--help")
			require.NoError(t, err, where)
			assert.Contains(t, lineForCommandName(t, string(stdout), leaf), "[Prime] ", where)

			stdout, _, err = grRun(t, grRoot(t), dir, "schema", group, leaf, "-o", "json")
			require.NoError(t, err, where)
			var env struct {
				Data struct {
					Name      string `json:"name"`
					Prime     bool   `json:"prime"`
					LearnMore string `json:"learnMore"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(stdout, &env), where)
			assert.Equal(t, name, env.Data.Name, where)
			assert.True(t, env.Data.Prime, where)
			assert.Equal(t, clierr.LearnMorePrimeURL, env.Data.LearnMore, where)
		}
		assert.Empty(t, other(), "help and schema send no request: RancherPrime %s", prime)

		for _, name := range editionGatedCommands {
			group, leaf, _ := strings.Cut(name, " ")
			completionFixture(t, srv.URL, false)
			got := runCompletion(t, []string{group}, leaf[:2])
			assert.True(t, slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, leaf) }),
				"completion of %s %s offers %s on RancherPrime %s: %v", group, leaf[:2], leaf, prime, got)
		}
	}
}
