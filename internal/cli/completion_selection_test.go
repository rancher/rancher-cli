package cli

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// selectionServers are the two servers every row of the profile selection
// table runs against: cur, the default profile's, and prof, the one the line
// selects.
type selectionServers struct {
	cur, prof *authListServer
}

// selectionRow is one row of the table: the arguments before --auth-provider,
// the environment, the config it runs over, and the server whose list the
// line must offer ("" for no candidates and no request).
type selectionRow struct {
	name string
	args func(s selectionServers) []string
	env  func(s selectionServers) map[string]string
	cfg  func(s selectionServers) *config.Config
	// tls makes both servers present a certificate.
	tls  bool
	want string
}

func args(w ...string) func(selectionServers) []string {
	return func(selectionServers) []string { return w }
}

// profilesConfig is the default profile cur and the profile prof, each at
// its own server and with the CA given, if any.
func profilesConfig(s selectionServers, curCA, profCA string) *config.Config {
	return &config.Config{DefaultProfile: "cur", Profiles: map[string]config.Server{
		"cur":  {URL: s.cur.srv.URL, CA: curCA},
		"prof": {URL: s.prof.srv.URL, CA: profCA},
	}}
}

func plainProfiles(s selectionServers) *config.Config { return profilesConfig(s, "", "") }

// selectionRows maps each command that has a completion target to the rows
// that say what it does with the profile the line selects. A command with a
// target and no entry here fails the test below: it must declare how it
// treats --profile and RANCHER_CLI_PROFILE.
func selectionRows() map[string][]selectionRow {
	variable := func(name string) func(selectionServers) map[string]string {
		return func(selectionServers) map[string]string { return map[string]string{config.EnvProfile: name} }
	}
	withURL := func(prefix ...string) func(selectionServers) []string {
		return func(s selectionServers) []string { return append(slices.Clone(prefix), "--url", s.prof.srv.URL) }
	}
	withCurURL := func(prefix ...string) func(selectionServers) []string {
		return func(s selectionServers) []string { return append(slices.Clone(prefix), "--url", s.cur.srv.URL) }
	}
	kubectlLogin := func(s selectionServers) *config.Config {
		cfg := plainProfiles(s)
		cmdtest.SetEntry(cfg, "exec-login-x", config.Server{URL: s.prof.srv.URL, Provenance: clierr.ProvenanceExecLogin})
		return cfg
	}
	savedCA := func(onCur, onProf bool) func(selectionServers) *config.Config {
		return func(s selectionServers) *config.Config {
			curCA, profCA := "", ""
			if onCur {
				curCA = s.cur.caPEM()
			}
			if onProf {
				profCA = s.prof.caPEM()
			}
			return profilesConfig(s, curCA, profCA)
		}
	}
	byServer := func(prefix ...string) func(selectionServers) []string {
		return func(s selectionServers) []string { return append(slices.Clone(prefix), "--server", s.cur.srv.URL) }
	}
	return map[string][]selectionRow{
		"auth login": {
			{name: "--profile", args: args("auth", "login", "--profile", "prof"), want: "prof"},
			{name: "the variable", args: args("auth", "login"), env: variable("prof"), want: "prof"},
			{name: "no selection is the default profile", args: args("auth", "login"), want: "cur"},
			{name: "--profile over the variable", args: args("auth", "login", "--profile", "prof"), env: variable("cur"), want: "prof"},
			{name: "a name argument over the variable", args: args("auth", "login", "prof"), env: variable("cur"), want: "prof"},
			{name: "a name argument and the same --profile", args: args("auth", "login", "prof", "--profile", "prof"), want: "prof"},
			{name: "a name argument and another --profile gives no candidates", args: args("auth", "login", "prof", "--profile", "cur")},
			{name: "an unknown --profile gives no candidates", args: args("auth", "login", "--profile", "nope")},
			{name: "an unknown profile in the variable gives no candidates", args: args("auth", "login"), env: variable("nope")},
			{name: "an unknown --profile with --url creates the profile", args: withURL("auth", "login", "--profile", "nope"), want: "prof"},
			{name: "--profile with the URL of another server gives no candidates", args: withCurURL("auth", "login", "--profile", "prof")},
			{name: "--profile with its own URL", args: withURL("auth", "login", "--profile", "prof"), want: "prof"},
			{name: "a reserved name as --profile with --url gives no candidates", args: withURL("auth", "login", "--profile", "exec-login-x")},
			{name: "a kubectl login selected with --profile gives no candidates", args: args("auth", "login", "--profile", "exec-login-x"), cfg: kubectlLogin},
			{name: "a kubectl login selected with the variable gives no candidates", args: args("auth", "login"), env: variable("exec-login-x"), cfg: kubectlLogin},
			{name: "a blank --profile gives no candidates", args: args("auth", "login", "--profile", "")},
			// The root refuses a blank name argument before the target is asked.
			// This row cannot see the target's own check; the guard of that check
			// is TestACompletionTargetRefusesABlankNameArgument in
			// internal/commands/auth.
			{name: "a name argument of spaces with --url gives no candidates", args: withURL("auth", "login", " ")},
			{name: "--profile trusts the CA saved for that profile", args: args("auth", "login", "--profile", "prof"), cfg: savedCA(false, true), tls: true, want: "prof"},
			{name: "the variable trusts the CA saved for that profile", args: args("auth", "login"), env: variable("prof"), cfg: savedCA(false, true), tls: true, want: "prof"},
			{name: "--profile does not trust the CA of the default profile", args: args("auth", "login", "--profile", "prof"), cfg: savedCA(true, false), tls: true},
			{name: "the variable does not trust the CA of the default profile", args: args("auth", "login"), env: variable("prof"), cfg: savedCA(true, false), tls: true},
		},
		"auth get-token": {
			{name: "the variable does not change the server", args: byServer("auth", "get-token"), env: variable("prof"), want: "cur"},
			{name: "the variable does not replace RANCHER_CLI_URL", args: args("auth", "get-token"), want: "cur",
				env: func(s selectionServers) map[string]string {
					return map[string]string{config.EnvProfile: "prof", config.EnvURL: s.cur.srv.URL}
				}},
			{name: "a typed --profile gives no candidates", args: byServer("auth", "get-token", "--profile", "prof")},
		},
		"token": {
			{name: "the variable does not change the server", args: byServer("token", "--user", "alice"), env: variable("prof"), want: "cur"},
			{name: "a typed --profile gives no candidates", args: byServer("token", "--user", "alice", "--profile", "prof")},
		},
	}
}

// TestEveryCompletionTargetHasRowsForTheProfileSelection asserts every
// command that implements a completion target has rows for what it does
// with --profile and RANCHER_CLI_PROFILE, and that each row's line offers the
// candidates of the server the command would connect to and no request goes
// to another one. The rows go through the real root, with no credential
// anywhere.
// NOT parallel: the environment and the stored config are process-wide.
func TestEveryCompletionTargetHasRowsForTheProfileSelection(t *testing.T) {
	rows := selectionRows()
	targets := map[string]bool{}
	for _, e := range buildEntries() {
		probe := e.make(runDeps{})
		if _, ok := probe.(completionTargeter); ok {
			targets[probe.Describe().Name] = true
		}
	}
	require.NotEmpty(t, targets)
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		require.Contains(t, rows, name, "the command %s has a completion target and no rows for the profile selection", name)
	}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		require.True(t, targets[name], "rows for %s, which has no completion target", name)
	}

	for _, name := range slices.Sorted(maps.Keys(rows)) {
		for _, row := range rows[name] {
			t.Run(name+" "+row.name, func(t *testing.T) {
				s := selectionServers{cur: newAuthListServer(t, row.tls), prof: newAuthListServer(t, row.tls)}
				cfgOf := row.cfg
				if cfgOf == nil {
					cfgOf = plainProfiles
				}
				var env map[string]string
				if row.env != nil {
					env = row.env(s)
				}
				got, _ := completeAuthProvider(t, cfgOf(s), env, row.args(s)...)
				byName := map[string]*authListServer{"cur": s.cur, "prof": s.prof}
				for server, srv := range byName {
					if server == row.want {
						assert.Equal(t, []string{"/v1-public/authproviders"}, srv.served(), "the server %s is asked once", server)
						continue
					}
					assert.Empty(t, srv.served(), "the server %s is not asked", server)
				}
				if row.want == "" {
					assert.Empty(t, got)
					return
				}
				assert.Equal(t, authConfigNames, got)
			})
		}
	}
}
