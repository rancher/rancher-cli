package auth

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// DashedNameRemedy is a text a login or config command prints for an entry
// named "-x", and the one command in it that the text must end its clause
// with. The external tests of this package parse every Command with the
// command tree.
type DashedNameRemedy struct {
	Site    string
	Text    string
	Command string
}

// DashedNameRemedies runs each login path that writes a command naming an
// entry, with the entry named "-x", and returns what it printed.
func DashedNameRemedies(t *testing.T) []DashedNameRemedy {
	t.Helper()
	const name = "-x"
	var rows []DashedNameRemedy
	add := func(site, text, command string) {
		rows = append(rows, DashedNameRemedy{Site: site, Text: text, Command: clierr.MarkRemedy("rancher" + command)})
	}
	// addFlagsFirst is add for a command that writes its flags before "--":
	// it names a profile of its own, so the invocation adds no --profile.
	addFlagsFirst := func(site, text, command string) {
		rows = append(rows, DashedNameRemedy{Site: site, Text: text, Command: clierr.RancherOwnProfile + command})
	}

	saveCA := " auth set-server-ca --cacert <file> -- '-x'"
	addFlagsFirst("the CA from the variable, plain login", loginVariableRemedy(false, name), saveCA)
	addFlagsFirst("save the CA for the entry", loginSaveCARemedy(name), saveCA)
	addFlagsFirst("no saved CA notice", variableNotice(name, ""), saveCA)
	addFlagsFirst("different saved CA notice", variableNotice(name, "/etc/saved.pem"), saveCA)

	collision := nameCollisionError(name, "https://old.example.com", "https://new.example.com", false)
	add("name collision, remove the profile", collision.Message, " auth delete-profile -- '-x'")
	addFlagsFirst("name collision, log in again", collision.Message, " auth login --url 'https://new.example.com' -- '-x'")

	cfg := cmdtest.WithEntries(&config.Config{}, map[string]config.Server{name: {URL: "https://r.example.com"}})
	_, err := resolveLoginTarget(cfg, name, "", "/etc/ca.pem")
	ce := asClierr(t, err)
	addFlagsFirst("--cacert without --url", ce.Hint, " auth set-server-ca --cacert '/etc/ca.pem' -- '-x'")

	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, name, "https://r.ex", "", false)
	res, err := newPlainLoginCmd(dir, store).Execute(t.Context(),
		cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{name}}, cmdtest.StdinPrompter("id:sec\n"))
	require.NoError(t, err)
	add("there is no default profile", lineHolding(t, res.Text, "there is no default profile"), " auth set-default-profile -- '-x'")

	dir, store = cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "prod", "https://prod.ex", "", true)
	seedServer(t, dir, name, "https://x.ex", "", false)
	res, err = newPlainLoginCmd(dir, store).Execute(t.Context(),
		cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{name}}, cmdtest.StdinPrompter("id:sec\n"))
	require.NoError(t, err)
	add("the default profile is another", lineHolding(t, res.Text, "the default profile is"), " auth set-default-profile -- '-x'")

	dir, store = cmdtest.FilePolicyDir(t)
	seedServer(t, dir, name, "https://r.ex", filepath.Join(t.TempDir(), "missing.pem"), false)
	_, err = tlsLoginCmd(dir, store).Execute(t.Context(),
		cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{name}}, cmdtest.StdinPrompter("id:sec\n"))
	ce = asClierr(t, err)
	addFlagsFirst("the stored CA file is missing", ce.Message, saveCA)

	fix := selfSignedFixture(t, "127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	tlsSrv := newTLSFake(t, fix)
	dir, store = cmdtest.FilePolicyDir(t)
	seedServer(t, dir, name, tlsSrv.URL, "", false)
	_, err = tlsLoginCmd(dir, store).Execute(t.Context(),
		cmdtest.Input{Str: map[string]string{"url": tlsSrv.URL}, Pos: []string{name}},
		ui.New(&bytes.Buffer{}, newLineReader("id:sec"), false, true))
	ce = asClierr(t, err)
	addFlagsFirst("a profile with a rotated CA", ce.Message, saveCA)

	f := testrancher.New(testrancher.Options{})
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	dir, store = cmdtest.FilePolicyDir(t)
	seedServer(t, dir, name, srv.URL, "", false)
	cmd := newPlainLoginCmd(dir, store)
	cmd.beforeCommitHook = func() {
		cfg, _ := config.Load(config.FilePath(dir))
		cmdtest.SetEntry(cfg, name, config.Server{URL: srv.URL + "/changed"})
		_ = cfg.Write()
	}
	in := cmdtest.Input{Str: map[string]string{"auth-provider": "localProvider"}, Pos: []string{name}}
	_, err = cmd.Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true))
	ce = asClierr(t, err)
	add("the entry changed during the login", ce.Hint, " auth login -- '-x'")

	again := loginRun{name: name, serverURL: "https://r.ex", created: true}.again()
	addFlagsFirst("the login a failed first login names", clierr.Text("log in again", clierr.Lead(" with: "), again), " auth login --url 'https://r.ex' -- '-x'")
	return rows
}

// ExpectedCommand is a command a text must hold, and the arguments the
// command tree reads from it once its placeholders hold a value.
type ExpectedCommand struct {
	Command string
	Args    []string
}

// FixedCommandRemedy is a text of a login, logout or status path that names
// commands with no entry name of the caller's: each Command must be in Text
// and end its clause.
type FixedCommandRemedy struct {
	Site     string
	Text     string
	Commands []ExpectedCommand
}

// FixedCommandRemedies runs the paths that name a command with a placeholder
// or with no argument, and returns what they printed.
func FixedCommandRemedies(t *testing.T) []FixedCommandRemedy {
	t.Helper()
	var rows []FixedCommandRemedy
	add := func(site, text string, commands ...ExpectedCommand) {
		marked := make([]ExpectedCommand, 0, len(commands))
		for _, c := range commands {
			marked = append(marked, ExpectedCommand{Command: clierr.MarkRemedy("rancher" + c.Command), Args: c.Args})
		}
		rows = append(rows, FixedCommandRemedy{Site: site, Text: text, Commands: marked})
	}
	name := []string{"x"}

	dir, _ := cmdtest.FilePolicyDir(t)
	_, err := resolveLoginTarget(&config.Config{Profiles: map[string]config.Server{}}, "", "", "/etc/ca.pem")
	add("--cacert with no name and no --url", asClierr(t, err).Message,
		ExpectedCommand{" auth set-server-ca <name> --cacert <file>", name})
	_, err = resolveLoginTarget(&config.Config{Profiles: map[string]config.Server{}}, "", "", "")
	add("nothing stored", asClierr(t, err).Message, ExpectedCommand{" auth login --url <url>", nil})
	_, err = urlLoginTarget(&config.Config{Profiles: map[string]config.Server{}}, "", "https://[::1]:1", "")
	add("a name cannot be derived", asClierr(t, err).Message, ExpectedCommand{" auth login <new-name> --url <url>", name})

	logoutBoth := []ExpectedCommand{{" auth logout <name>", name}, {" auth logout --all", nil}}
	_, err = (&logoutCmd{dir: dir}).Execute(t.Context(), cmdtest.Input{Flag: map[string]bool{"all": true}, Pos: []string{"prod"}}, ui.Discard())
	add("a name and --all", asClierr(t, err).Message, logoutBoth...)
	_, err = (&logoutCmd{dir: dir}).Execute(t.Context(), cmdtest.Input{}, ui.Discard())
	add("no default profile", asClierr(t, err).Message, logoutBoth...)

	add("the rotated token advisory", rotatedTokenAdvisory(false), ExpectedCommand{" auth login", nil})
	return rows
}

// asClierr returns the structured error err holds.
func asClierr(t *testing.T, err error) *clierr.Error {
	t.Helper()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	return ce
}

// lineHolding returns the line of text that holds want.
func lineHolding(t *testing.T, text, want string) string {
	t.Helper()
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, want) {
			return line
		}
	}
	require.Failf(t, "no such line", "%q is not in %q", want, text)
	return ""
}

// TestDashedNameCommandsEndTheirClauseAfterTheFlags asserts each command a
// login path writes for an entry whose name starts with a dash puts the
// flags first and "--" before the name, and is followed only by the end of
// the text or a semicolon.
func TestDashedNameCommandsEndTheirClauseAfterTheFlags(t *testing.T) {
	t.Parallel()
	for _, row := range DashedNameRemedies(t) {
		t.Run(row.Site, func(t *testing.T) {
			_, after, found := strings.Cut(row.Text, row.Command)
			require.True(t, found, "%q is not in %q", row.Command, row.Text)
			assert.True(t, after == "" || strings.HasPrefix(after, ";"), "the command does not end its clause: %q", after)
		})
	}
}

// TestALoginHintIsWrittenOnlyForAnEntryAuthLoginAccepts asserts that auth
// login refuses the exec plugin's own login entry names before the commit
// stage, with no hint, and that the builder of the login hint gives none for
// such a name and the login command for an ordinary one. The hint of an entry
// that changed during a login is asserted for a dashed name in the table of
// DashedNameRemedies and for "prod" in TestLoginConflictAfterDerivedTokenRevokesAndReports.
func TestALoginHintIsWrittenOnlyForAnEntryAuthLoginAccepts(t *testing.T) {
	t.Parallel()
	const name = "exec-login-r.example.com"
	f := testrancher.New(testrancher.Options{})
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, name, srv.URL, "", false)
	in := cmdtest.Input{Str: map[string]string{"auth-provider": "localProvider"}, Pos: []string{name}}
	_, err := newPlainLoginCmd(dir, store).Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("e2e-user", "e2e-pass"), false, true))
	ce := asClierr(t, err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Empty(t, ce.Hint)
	_, ok := config.LoginHintFor(name)
	assert.False(t, ok)
	prod, ok := config.LoginHintFor("prod")
	assert.True(t, ok)
	assert.Equal(t, clierr.RancherOwnProfile+" auth login 'prod'", prod.String())
}

// TestTheFactBeforeACommandSurvivesTheCutOfAnUnprintableDirectory asserts that
// when the config directory cannot be printed and the commands are left out,
// each text that states a fact before its command keeps the fact, and a text
// that is only a command keeps nothing of it.
func TestTheFactBeforeACommandSurvivesTheCutOfAnUnprintableDirectory(t *testing.T) {
	t.Parallel()
	kept := map[string]string{
		"the CA from the variable, plain login": "the CA came from RANCHER_CLI_CACERT",
		"no saved CA notice":                    "has no saved CA",
		"different saved CA notice":             "keeps the CA saved for the profiles at its server",
		"name collision, remove the profile":    "is at https://old.example.com",
		"name collision, log in again":          "is at https://old.example.com",
		"there is no default profile":           "there is no default profile",
		"the default profile is another":        "the default profile is",
		"the stored CA file is missing":         "reading the CA saved for profile",
		"a profile with a rotated CA":           "the server presented a certificate",
		"--cacert with no name and no --url":    "--cacert without --url",
		"nothing stored":                        "no profile or kubectl login is stored",
		"a name cannot be derived":              "a profile name cannot be derived from an IPv6 address",
		"a name and --all":                      "specify a name or --all, not both",
		"no default profile":                    "no default profile; name a profile or use --all",
		"the rotated token advisory":            "the server has no such token (revoked or rotated)",
	}
	commandOnly := []string{"save the CA for the entry", "--cacert without --url", "switch hint",
		"the entry changed during the login", "the login a failed first login names"}
	cut := func(text string) string { return runtime.IO{RemedyDir: "/d\x01"}.ExpandText(text) }
	seen := map[string]bool{}
	check := func(site, text string) {
		seen[site] = true
		got := cut(text)
		assert.NotContains(t, got, "rancher", site)
		if fact, ok := kept[site]; ok {
			assert.Contains(t, got, fact, site)
			assert.NotEqual(t, runtime.UnprintableConfigDirNote, got, "%s: the note alone", site)
			return
		}
		assert.True(t, slices.Contains(commandOnly, site), "%s has no expected fact", site)
	}
	for _, row := range DashedNameRemedies(t) {
		check(row.Site, row.Text)
	}
	for _, row := range FixedCommandRemedies(t) {
		check(row.Site, row.Text)
	}
	for site := range kept {
		assert.True(t, seen[site], "%s is in no table", site)
	}
}
