package cli

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// emptyProfileNames are the words the refusal of an empty profile name
// argument covers: the empty word, spaces, a tab, a mix and a non-ASCII
// space that strings.TrimSpace also trims.
var emptyProfileNames = []string{"", " ", "\t", " \t ", "\u00a0"}

// emptyNameForm is one way to type an empty profile name on a command: the
// words with {name} in place of the profile name, {url} in place of the
// server URL and {cacert} in place of a CA file of the server, and the
// process environment of the run.
type emptyNameForm struct {
	label string
	words []string
	env   map[string]string
}

// emptyNameForms are the forms every command that takes a profile name is run
// with, then the forms of the command's own flags.
var emptyNameForms = map[string][]emptyNameForm{
	"auth login": {
		{label: "bare", words: []string{"auth", "login", "{name}"}},
		{label: "name before --url", words: []string{"auth", "login", "{name}", "--url", "{url}"}},
		{label: "name after --url", words: []string{"auth", "login", "--url", "{url}", "{name}"}},
		{label: "name before --token-stdin", words: []string{"auth", "login", "{name}", "--token-stdin"}},
		{label: "name after --token-stdin", words: []string{"auth", "login", "--token-stdin", "{name}"}},
		{label: "name after --", words: []string{"auth", "login", "--", "{name}"}},
		{label: "name after --url and --", words: []string{"auth", "login", "--url", "{url}", "--", "{name}"}},
		{label: "with --profile", words: []string{"auth", "login", "--profile", "alice", "{name}"}},
		{label: "with the profile variable", words: []string{"auth", "login", "{name}"}, env: map[string]string{config.EnvProfile: "alice"}},
	},
	"auth logout": {
		{label: "bare", words: []string{"auth", "logout", "{name}"}},
		{label: "name before --all", words: []string{"auth", "logout", "{name}", "--all"}},
		{label: "name after --all", words: []string{"auth", "logout", "--all", "{name}"}},
		{label: "name after --", words: []string{"auth", "logout", "--", "{name}"}},
		{label: "with --profile", words: []string{"auth", "logout", "--profile", "alice", "{name}"}},
		{label: "with the profile variable", words: []string{"auth", "logout", "{name}"}, env: map[string]string{config.EnvProfile: "alice"}},
	},
	"auth set-default-profile": {
		{label: "bare", words: []string{"auth", "set-default-profile", "{name}"}},
		{label: "name before --clear", words: []string{"auth", "set-default-profile", "{name}", "--clear"}},
		{label: "name after --clear", words: []string{"auth", "set-default-profile", "--clear", "{name}"}},
		{label: "name after --", words: []string{"auth", "set-default-profile", "--", "{name}"}},
		{label: "with --profile", words: []string{"auth", "set-default-profile", "--profile", "alice", "{name}"}},
		{label: "with the profile variable", words: []string{"auth", "set-default-profile", "{name}"}, env: map[string]string{config.EnvProfile: "alice"}},
	},
	"auth delete-profile": {
		{label: "bare", words: []string{"auth", "delete-profile", "{name}"}},
		{label: "name after --", words: []string{"auth", "delete-profile", "--", "{name}"}},
		{label: "with --profile", words: []string{"auth", "delete-profile", "--profile", "alice", "{name}"}},
		{label: "with the profile variable", words: []string{"auth", "delete-profile", "{name}"}, env: map[string]string{config.EnvProfile: "alice"}},
	},
	"auth set-server-ca": {
		{label: "bare", words: []string{"auth", "set-server-ca", "{name}"}},
		{label: "name before --cacert", words: []string{"auth", "set-server-ca", "{name}", "--cacert", "{cacert}"}},
		{label: "name after --cacert", words: []string{"auth", "set-server-ca", "--cacert", "{cacert}", "{name}"}},
		{label: "name before --clear-cacert", words: []string{"auth", "set-server-ca", "{name}", "--clear-cacert"}},
		{label: "name after --clear-cacert", words: []string{"auth", "set-server-ca", "--clear-cacert", "{name}"}},
		{label: "name after --", words: []string{"auth", "set-server-ca", "--clear-cacert", "--", "{name}"}},
		{label: "with --profile", words: []string{"auth", "set-server-ca", "--profile", "alice", "{name}", "--clear-cacert"}},
		{label: "with the profile variable", words: []string{"auth", "set-server-ca", "{name}", "--clear-cacert"}, env: map[string]string{config.EnvProfile: "alice"}},
	},
	"auth status": {
		{label: "bare", words: []string{"auth", "status", "{name}"}},
		{label: "name after --", words: []string{"auth", "status", "--", "{name}"}},
		{label: "with --profile", words: []string{"auth", "status", "--profile", "alice", "{name}"}},
		{label: "with the profile variable", words: []string{"auth", "status", "{name}"}, env: map[string]string{config.EnvProfile: "alice"}},
	},
}

// argv is the form's command line with name, url and cacert filled in. -o
// json comes first: after -- it would be two more arguments.
func (f emptyNameForm) argv(name, url, cacert string) []string {
	out := []string{"-o", "json"}
	for _, w := range f.words {
		switch w {
		case "{name}":
			w = name
		case "{url}":
			w = url
		case "{cacert}":
			w = cacert
		}
		out = append(out, w)
	}
	return out
}

// emptyNameMessage is the text of the refusal of an empty name argument of
// the command.
func emptyNameMessage(command string) string {
	return command + ": argument <name> is empty; pass a profile name"
}

// requireEmptyNameRefused runs argv and asserts the refusal of an empty profile
// name of command: VALIDATION at exit 2, its text and hint, no request to the
// server and no change in the config directory.
func requireEmptyNameRefused(t *testing.T, f *profileFixture, command string, argv []string) {
	t.Helper()
	before := testfs.Snapshot(t, f.dir)
	_, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
	assert.Equal(t, 2, code, "rancher %q: %s", argv, stderr)
	ce := renderedError(t, "json", stderr)
	assert.Equal(t, clierr.CodeValidation, ce.Code, "rancher %q", argv)
	assert.Equal(t, emptyNameMessage(command), ce.Message, "rancher %q", argv)
	assert.Equal(t, "rancher "+command+" --help", ce.Hint, "rancher %q", argv)
	assert.Empty(t, f.srv.take(), "no request: rancher %q", argv)
	assert.Equal(t, before, testfs.Snapshot(t, f.dir), "the config directory is unchanged: rancher %q", argv)
}

// TestAnEmptyProfileNameArgumentIsRefused asserts, for every command that takes
// a profile name, every form of its command line and every empty word, a
// VALIDATION error at exit 2 with the text and the hint of the command, no
// request to the server, nothing changed in the config directory (no write, no
// lock file, no token deleted) and the same default profile. Each row builds
// its own fixture. The file credential store is the one the tests use; no
// keychain is involved. A command added to the commands that take a profile
// name is run once it has an entry in emptyNameForms.
func TestAnEmptyProfileNameArgumentIsRefused(t *testing.T) {
	restoreRawArgv(t)
	for _, command := range clierr.ProfileNameCommandWords() {
		forms, ok := emptyNameForms[command]
		require.True(t, ok, "add the forms of %s to emptyNameForms", command)
		for _, form := range forms {
			for _, empty := range emptyProfileNames {
				t.Run(fmt.Sprintf("%s/%s/%q", command, form.label, empty), func(t *testing.T) {
					f := newProfileFixture(t)
					for k, v := range form.env {
						t.Setenv(k, v)
					}
					requireEmptyNameRefused(t, f, command, form.argv(empty, f.url, f.caFile))
					cfg, err := config.Load(config.FilePath(f.dir))
					require.NoError(t, err)
					assert.Equal(t, "alice", cfg.DefaultProfile)
					store := config.NewFileStore(f.dir)
					for name, want := range map[string]string{"alice": aliceToken, "bob": bobToken} {
						got, err := store.GetToken(config.ServerRef{Name: name, URL: f.url})
						require.NoError(t, err)
						assert.Equal(t, want, got, "the token of %s is kept", name)
					}
				})
			}
		}
	}
}

// TestAnEmptyProfileNameIsRefusedBeforeTheConfigIsRead asserts that the refusal
// of an empty profile name is the same VALIDATION error when config.yaml cannot
// be parsed: the check runs before the command reads the config.
func TestAnEmptyProfileNameIsRefusedBeforeTheConfigIsRead(t *testing.T) {
	restoreRawArgv(t)
	for _, command := range clierr.ProfileNameCommandWords() {
		forms, ok := emptyNameForms[command]
		require.True(t, ok, "add the forms of %s to emptyNameForms", command)
		for _, empty := range []string{"", "  "} {
			t.Run(fmt.Sprintf("%s/%q", command, empty), func(t *testing.T) {
				f := newProfileFixture(t)
				require.NoError(t, os.WriteFile(config.FilePath(f.dir), []byte("version: 2\nprofiles: [unclosed\n\t: :"), 0o600))
				requireEmptyNameRefused(t, f, command, forms[0].argv(empty, f.url, f.caFile))
			})
		}
	}
}

// TestHelpOfAnEmptyProfileNameIsNotRefused asserts that a help request that
// holds an empty profile name prints the help page and changes nothing.
func TestHelpOfAnEmptyProfileNameIsNotRefused(t *testing.T) {
	restoreRawArgv(t)
	for _, command := range clierr.ProfileNameCommandWords() {
		t.Run(command, func(t *testing.T) {
			f := newProfileFixture(t)
			before := testfs.Snapshot(t, f.dir)
			argv := slices.Concat(strings.Fields(command), []string{"", "--help"})
			stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
			assert.Zero(t, code, stderr)
			assert.NotEmpty(t, stdout)
			assert.Empty(t, stderr)
			assert.Empty(t, f.srv.take())
			assert.Equal(t, before, testfs.Snapshot(t, f.dir))
		})
	}
}

// TestAProfileNameThatIsNotEmptyIsNotRefusedAsEmpty asserts that a name with
// text in it reaches the command: a profile the directory has runs as before,
// and a name with a space at an edge ends in NOT_FOUND, not in the refusal of
// an empty name.
func TestAProfileNameThatIsNotEmptyIsNotRefusedAsEmpty(t *testing.T) {
	restoreRawArgv(t)
	run := func(t *testing.T, argv ...string) (cliError, int) {
		t.Helper()
		f := newProfileFixture(t)
		_, stderr, code := runCaptured(t, mustBuildRoot(t), slices.Concat(argv, []string{"-o", "json"}))
		f.srv.take()
		if stderr == "" {
			return cliError{}, code
		}
		return renderedError(t, "json", stderr), code
	}

	t.Run("a profile of the directory", func(t *testing.T) {
		for _, argv := range [][]string{
			{"auth", "logout", "bob"},
			{"auth", "set-default-profile", "bob"},
			{"auth", "delete-profile", "bob"},
		} {
			ce, code := run(t, argv...)
			assert.Zero(t, code, "rancher %q: %+v", argv, ce)
		}
	})

	t.Run("auth login of a profile of the directory", func(t *testing.T) {
		ce, code := run(t, "auth", "login", "bob", "--no-input")
		assert.Equal(t, 2, code, "%+v", ce)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.Equal(t, "token required; pipe it via --token-stdin, or run in a terminal", ce.Message)
	})

	t.Run("a name with a space at an edge", func(t *testing.T) {
		for _, command := range clierr.ProfileNameCommandWords() {
			for _, name := range []string{" bob", "bob ", " bob "} {
				argv := slices.Concat(strings.Fields(command), []string{name})
				switch command {
				case "auth login":
					argv = append(argv, "--no-input")
				case "auth set-server-ca":
					argv = append(argv, "--clear-cacert")
				}
				ce, code := run(t, argv...)
				assert.Equal(t, 4, code, "rancher %q: %+v", argv, ce)
				assert.Equal(t, clierr.CodeNotFound, ce.Code, "rancher %q", argv)
				assert.NotEqual(t, emptyNameMessage(command), ce.Message, "rancher %q", argv)
			}
		}
	})
}

// profileNameArgumentNotes are the commands with an argument that can look like
// a profile name but is not one, each with what it names. A row that matches no
// command is an error.
var profileNameArgumentNotes = map[string]string{
	"auth delete-token": "names an exec-credential cache record",
}

// canNameAProfile reports whether the command has an argument that can name a
// profile: an argument whose description says "profile" or "server entry", on
// any command, or an argument named name or profile on a command of the auth,
// config or profile group or at the top level. Any other command with an
// argument named name takes the name of a resource. The commands that read
// the profile as a flag are not in question.
func canNameAProfile(c profileCommand) bool {
	group, rest, _ := strings.Cut(c.name, " ")
	named := rest == "" || slices.Contains([]string{"auth", "config", "profile"}, group)
	for _, a := range c.desc.Args {
		desc := strings.ToLower(a.Desc)
		if strings.Contains(desc, "profile") || strings.Contains(desc, "server entry") {
			return true
		}
		if named && (a.Name == "name" || a.Name == "profile") {
			return true
		}
	}
	return false
}

// TestEveryCommandWithAProfileArgumentIsCheckedOrExplained asserts that every
// command of the schema, top level included, with an argument that can name
// a profile (canNameAProfile) either takes a profile name, and then refuses
// an empty one, or has a row in profileNameArgumentNotes that says what its
// argument names; that every row matches such a command and is not also a
// profile name command; and that each command that takes a profile name has
// its name as its first argument.
func TestEveryCommandWithAProfileArgumentIsCheckedOrExplained(t *testing.T) {
	restoreRawArgv(t)
	withArgument := map[string]bool{}
	for _, c := range profileCommands(t) {
		if canNameAProfile(c) {
			withArgument[c.name] = true
		}
		if clierr.TakesProfileName(c.name) {
			require.NotEmpty(t, c.desc.Args, "%s takes a profile name as its first argument", c.name)
			assert.Contains(t, []string{"name", "profile"}, c.desc.Args[0].Name, c.name)
		}
	}
	for name := range withArgument {
		_, noted := profileNameArgumentNotes[name]
		assert.True(t, clierr.TakesProfileName(name) != noted,
			"%s has an argument that can name a profile: add it to the commands that take a profile name, or say in profileNameArgumentNotes what it names", name)
	}
	for name, why := range profileNameArgumentNotes {
		assert.NotEmpty(t, why, name)
		assert.True(t, withArgument[name], "%s has no argument that can name a profile: remove its row", name)
	}
	for _, name := range clierr.ProfileNameCommandWords() {
		assert.True(t, withArgument[name], "%s is a command with an argument that can name a profile", name)
	}
}

// TestCompletionAfterAnEmptyProfileNameOffersNothing asserts that a
// completion request with an empty profile name before the cursor ends with
// the refusal of the empty name on stderr and exit 2, offers no candidate,
// sends no request and changes nothing in the config directory.
func TestCompletionAfterAnEmptyProfileNameOffersNothing(t *testing.T) {
	restoreRawArgv(t)
	for _, command := range clierr.ProfileNameCommandWords() {
		t.Run(command, func(t *testing.T) {
			f := newProfileFixture(t)
			before := testfs.Snapshot(t, f.dir)
			argv := slices.Concat([]string{protoSentinel}, strings.Fields(command), []string{"", curPrefix + "--", "--generate-shell-completion"})
			CaptureArgv(argv)
			stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
			assert.Equal(t, 2, code, stderr)
			assert.Empty(t, stdout)
			ce := renderedError(t, "", stderr)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, emptyNameMessage(command), ce.Message)
			assert.Empty(t, f.srv.take())
			assert.Equal(t, before, testfs.Snapshot(t, f.dir))
		})
	}
}
