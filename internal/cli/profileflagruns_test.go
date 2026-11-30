package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/invocation"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runProfileWithStdin runs argv with stdin as the standard input.
func runProfileWithStdin(t *testing.T, argv []string, stdin string) (stdout, stderr string, code int) {
	t.Helper()
	root := mustBuildRoot(t)
	var out, errOut bytes.Buffer
	root.Writer, root.ErrWriter = &out, &errOut
	root.Reader = strings.NewReader(stdin)
	code = runMain(t, root, argv...)
	return out.String(), errOut.String(), code
}

// loadEntries is the server entries of the directory on disk.
func (f *profileFixture) loadEntries(t *testing.T) map[string]config.Server {
	t.Helper()
	cfg, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	return cfg.Servers
}

// TestAnAuthLoginWithAProfileNameThatMatchesNoServerEntryCreatesIt asserts that auth login
// --url <url> --profile new, and the same with RANCHER_CLI_PROFILE=new, creates
// the server entry new and logs in under it, and leaves the default as it was.
func TestAnAuthLoginWithAProfileNameThatMatchesNoServerEntryCreatesIt(t *testing.T) {
	restoreRawArgv(t)
	for _, viaVariable := range []bool{false, true} {
		f := newProfileFixture(t)
		argv := []string{"auth", "login", "--url", f.url, "--token-stdin", "--no-verify"}
		if viaVariable {
			t.Setenv(config.EnvProfile, "new")
		} else {
			argv = append([]string{"--profile", "new"}, argv...)
		}
		_, stderr, code := runProfileWithStdin(t, argv, "new-id:new-secret\n")
		require.Zero(t, code, stderr)
		entries := f.loadEntries(t)
		require.Contains(t, entries, "new")
		assert.Equal(t, f.currentServer(t), "alice", "the default is as it was")
		tok, err := config.NewFileStore(f.dir).GetToken(config.ServerRef{Name: "new", URL: f.url})
		require.NoError(t, err)
		assert.Equal(t, "new-id:new-secret", tok)
	}
}

// TestTheProfileFlagAndVariableNeverChangeTheDefault asserts that every command of the
// manifest that writes the config directory, run with --profile or
// RANCHER_CLI_PROFILE naming an entry (or, for a login with --url, a new one),
// leaves currentServer on disk as it was. A command that is in neither table
// fails the test.
func TestTheProfileFlagAndVariableNeverChangeTheDefault(t *testing.T) {
	restoreRawArgv(t)
	type row struct {
		args    func(f *profileFixture) []string
		profile string
		stdin   string
	}
	token := "t-id:t-secret\n"
	writes := map[string]row{
		"auth login":  {args: func(*profileFixture) []string { return []string{"auth", "login", "--token-stdin", "--no-verify"} }, profile: "carol", stdin: token},
		"auth logout": {args: func(*profileFixture) []string { return []string{"auth", "logout"} }, profile: "bob"},
		"config add-server": {args: func(f *profileFixture) []string {
			return []string{"config", "add-server", "erin", "--url", f.url, "--cacert", f.caFile}
		}, profile: "bob"},
		"config update-server": {args: func(f *profileFixture) []string {
			return []string{"config", "update-server", "bob", "--url", f.url, "--cacert", f.caFile}
		}, profile: "bob"},
		"config delete-server":     {args: func(*profileFixture) []string { return []string{"config", "delete-server", "carol"} }, profile: "bob"},
		"auth set-default-profile": {args: func(*profileFixture) []string { return []string{"auth", "set-default-profile", "alice"} }, profile: "alice"},
		"config set-completion":    {args: func(*profileFixture) []string { return []string{"config", "set-completion", "--timeout", "3s"} }, profile: "bob"},
		"config set-token-reuse":   {args: func(*profileFixture) []string { return []string{"config", "set-token-reuse", "off"} }, profile: "bob"},
		"telemetry on":             {args: func(*profileFixture) []string { return []string{"telemetry", "on"} }, profile: "bob"},
		"telemetry off":            {args: func(*profileFixture) []string { return []string{"telemetry", "off"} }, profile: "bob"},
		"telemetry reset":          {args: func(*profileFixture) []string { return []string{"telemetry", "reset"} }, profile: "bob"},
	}
	extra := []struct {
		name string
		row
	}{
		{"auth login", row{args: func(f *profileFixture) []string {
			return []string{"auth", "login", "--url", f.url, "--token-stdin", "--no-verify"}
		}, profile: "dave", stdin: token}},
		{"auth logout", row{args: func(*profileFixture) []string { return []string{"auth", "logout", "--all"} }, profile: ""}},
	}
	writesNothing := map[string]string{
		"auth delete-token":   "removes cached tokens, not config.yaml",
		"auth get-token":      "the exec plugin, which never reads --profile or RANCHER_CLI_PROFILE",
		"auth list-tokens":    "reads only",
		"auth status":         "reads only",
		"completion":          "prints a script",
		"config edit":         "opens an editor; writes the file the editor saved",
		"config list-servers": "reads only",
		"config path":         "reads only",
		"config status":       "reads only",
		"skill install":       "writes the skill files",
		"skill status":        "reads only",
		"skill uninstall":     "removes the skill files",
		"telemetry show":      "reads only",
		"telemetry status":    "reads only",
		"telemetry upload":    "sends stored events",
		"token":               "the exec plugin shim, which never reads --profile or RANCHER_CLI_PROFILE",
	}
	for _, c := range profileCommands(t) {
		if c.class == profileSilent || c.class == profileChecked {
			continue
		}
		_, w := writes[c.name]
		_, n := writesNothing[c.name]
		assert.True(t, w || n, "%s is a local command that is in neither table of what writes config.yaml", c.name)
	}
	cases := append([]struct {
		name string
		row
	}{}, extra...)
	for name, r := range writes {
		cases = append(cases, struct {
			name string
			row
		}{name, r})
	}
	for _, tc := range cases {
		for _, how := range []string{"flag", "variable"} {
			t.Run(tc.name+" "+tc.profile+" by "+how, func(t *testing.T) {
				f := newProfileFixture(t)
				argv := tc.args(f)
				if tc.profile != "" {
					if how == "flag" {
						argv = append([]string{"--profile", tc.profile}, argv...)
					} else {
						t.Setenv(config.EnvProfile, tc.profile)
					}
				} else if how == "flag" {
					t.Skip("--all takes no profile; the variable case covers it")
				} else {
					t.Setenv(config.EnvProfile, "bob")
				}
				_, stderr, code := runProfileWithStdin(t, argv, tc.stdin)
				assert.Zero(t, code, stderr)
				assert.Equal(t, "alice", f.currentServer(t))
			})
		}
	}
}

// TestTheProfileWithATokenOrAnotherServerIsRefused asserts that --profile or
// RANCHER_CLI_PROFILE with RANCHER_CLI_TOKEN set is a VALIDATION error with no
// request, the default with the token runs with the token, a profile with
// RANCHER_CLI_URL for another server is refused and for the same server is
// accepted.
func TestTheProfileWithATokenOrAnotherServerIsRefused(t *testing.T) {
	restoreRawArgv(t)
	f := newProfileFixture(t)
	run := func(argv ...string) (cliError, int) {
		t.Helper()
		_, stderr, code := runCaptured(t, mustBuildRoot(t), slices.Concat([]string{"get", "cluster", "-o", "json"}, argv))
		if code == 0 {
			return cliError{}, 0
		}
		return renderedError(t, "json", stderr), code
	}

	t.Setenv(config.EnvToken, "env-id:env-secret")
	for _, how := range []string{"flag", "variable"} {
		argv := []string{}
		if how == "flag" {
			argv = []string{"--profile", "bob"}
		} else {
			t.Setenv(config.EnvProfile, "bob")
		}
		ce, code := run(argv...)
		assert.Equal(t, 2, code, how)
		assert.Equal(t, clierr.CodeValidation, ce.Code, how)
		assert.Contains(t, ce.Message, "conflicts with RANCHER_CLI_TOKEN, which may be another user's; remove "+map[string]string{"flag": "--profile", "variable": "RANCHER_CLI_PROFILE"}[how]+" or unset RANCHER_CLI_TOKEN, or use RANCHER_CLI_URL with the token", how)
		assert.Empty(t, f.srv.take(), "%s: no request", how)
	}
	t.Setenv(config.EnvProfile, "")

	_, code := run()
	require.Zero(t, code)
	requests := f.srv.take()
	require.NotEmpty(t, requests)
	assert.Equal(t, "env-id:env-secret", requests[0].bearer, "the default with the token runs with the token")

	t.Setenv(config.EnvToken, "")
	t.Setenv(config.EnvURL, "https://elsewhere.example")
	ce, code := run("--profile", "bob")
	assert.Equal(t, 2, code)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, ce.Message, "two sources disagree")
	assert.Empty(t, f.srv.take())

	t.Setenv(config.EnvURL, f.url)
	_, code = run("--profile", "bob")
	require.Zero(t, code)
	requests = f.srv.take()
	require.NotEmpty(t, requests)
	assert.Equal(t, bobToken, requests[0].bearer, "the same server is accepted")
}

// TestAgentAndKubectlVariablesNeverChangeTheProfile asserts that the entry a
// run uses is the same with and without every agent variable the CLI knows and
// KUBERNETES_EXEC_INFO, for --profile, RANCHER_CLI_PROFILE and the default.
func TestAgentAndKubectlVariablesNeverChangeTheProfile(t *testing.T) {
	restoreRawArgv(t)
	f := newProfileFixture(t)
	bearer := func(argv ...string) string {
		t.Helper()
		_, stderr, code := runCaptured(t, mustBuildRoot(t), slices.Concat([]string{"get", "cluster"}, argv))
		require.Zero(t, code, stderr)
		requests := f.srv.take()
		require.NotEmpty(t, requests)
		return requests[0].bearer
	}
	lines := map[string][]string{"the flag": {"--profile", "bob"}, "the variable": nil, "the default": nil}
	want := map[string]string{}
	for name, argv := range lines {
		if name == "the variable" {
			t.Setenv(config.EnvProfile, "bob")
		} else {
			t.Setenv(config.EnvProfile, "")
		}
		want[name] = bearer(argv...)
	}
	assert.Equal(t, map[string]string{"the flag": bobToken, "the variable": bobToken, "the default": aliceToken}, want)
	for _, env := range invocation.EnvNames() {
		t.Setenv(env, "1")
	}
	t.Setenv("KUBERNETES_EXEC_INFO", `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","spec":{"interactive":false}}`)
	for name, argv := range lines {
		if name == "the variable" {
			t.Setenv(config.EnvProfile, "bob")
		} else {
			t.Setenv(config.EnvProfile, "")
		}
		assert.Equal(t, want[name], bearer(argv...), name)
	}
}

// remedyCommandPattern finds a remedy command in a text: from the word rancher
// to the next semicolon, parenthesis or the end.
var remedyCommandPattern = regexp.MustCompile(`rancher [^;()\n"]*`)

// remedyCommands returns the remedy commands the texts have.
func remedyCommands(texts ...string) []string {
	var out []string
	for _, text := range texts {
		for _, c := range remedyCommandPattern.FindAllString(text, -1) {
			out = append(out, strings.TrimRight(c, " ."))
		}
	}
	return out
}

// profileShellWords splits a command the way a POSIX shell does for single quotes.
func profileShellWords(command string) []string {
	var words []string
	var cur strings.Builder
	inWord, quoted := false, false
	for _, r := range command {
		switch {
		case r == '\'':
			quoted, inWord = !quoted, true
		case r == ' ' && !quoted:
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

// assertRemedyAccepted asserts that the command passes the parser of the CLI
// and the profile rules of the commands: no second --profile, and none beside
// a name argument (also one after "--"), --all or --clear of a command that
// takes a server entry or profile name (entryNameCommands finds them in the
// command tree). It returns the words after the program name.
func assertRemedyAccepted(t *testing.T, command string) []string {
	t.Helper()
	words := profileShellWords(command)[1:]
	rawArgv = words
	p := parseLine(mustBuildRoot(t), words)
	assert.NotEqual(t, lineError, p.end.kind, "the parser refuses %q", command)
	profiles := 0
	for _, w := range words {
		if w == "--profile" || strings.HasPrefix(w, "--profile=") {
			profiles++
		}
	}
	assert.LessOrEqual(t, profiles, 1, "a second --profile in %q", command)
	for _, name := range entryNameCommandsOfTheTree() {
		path := strings.Fields(name)
		for at := range words {
			if !slices.Equal(words[at:min(at+len(path), len(words))], path) {
				continue
			}
			rest := words[at+len(path):]
			named := slices.Contains(rest, "--all") || slices.Contains(rest, "--clear") || slices.Contains(rest, "--")
			for j, r := range rest {
				if !strings.HasPrefix(r, "-") && (j == 0 || !strings.HasPrefix(rest[j-1], "--") || rest[j-1] == "--") {
					named = true
				}
			}
			if named {
				assert.Zero(t, profiles, "--profile beside a name argument, --all or --clear in %q", command)
			}
		}
	}
	return words
}

// TestEveryRemedyExpandedAtRunTimeIsAcceptedAndNamesTheProfile asserts, with
// --profile bob and with RANCHER_CLI_PROFILE=bob, against the platform default
// directory and against --config <dir>: every remedy command of a refusal
// passes the parser and the profile rules of the commands, a remedy for a command that
// acts with the run's profile and names none carries --profile 'bob' exactly
// once, a remedy that takes a name argument carries none, and a run that named
// no profile has no --profile in any remedy.
func TestEveryRemedyExpandedAtRunTimeIsAcceptedAndNamesTheProfile(t *testing.T) {
	restoreRawArgv(t)
	for _, inDefault := range []bool{true, false} {
		for _, how := range []string{"flag", "variable", "none"} {
			name := "a --config directory"
			if inDefault {
				name = "the default directory"
			}
			t.Run(name+", profile by "+how, func(t *testing.T) {
				f := newProfileFixtureIn(t, inDefault)
				sel := []string{}
				switch how {
				case "flag":
					sel = []string{"--profile", "bob"}
				case "variable":
					t.Setenv(config.EnvProfile, "bob")
				}
				if !inDefault {
					sel = append(sel, "--config", f.dir)
				}
				run := func(argv ...string) cliError {
					t.Helper()
					_, stderr, code := runCaptured(t, mustBuildRoot(t), slices.Concat(sel, argv, []string{"-o", "json"}))
					require.NotZero(t, code, stderr)
					return renderedError(t, "json", stderr)
				}
				dirPart := ""
				if !inDefault {
					dirPart = " --config '" + f.dir + "'"
				}
				profilePart := ""
				if how != "none" {
					profilePart = " --profile 'bob'"
				}

				ce := run("usage")
				commands := remedyCommands(ce.Message, ce.Hint)
				require.NotEmpty(t, commands)
				for _, c := range commands {
					assertRemedyAccepted(t, c)
				}
				assert.Equal(t, "rancher"+dirPart+profilePart+" access clusters", ce.Hint)

				entry := "bob"
				if how == "none" {
					entry = "alice"
				}
				token := config.NewFileStore(f.dir)
				require.NoError(t, token.DeleteToken(config.ServerRef{Name: entry, URL: f.url}))
				ce = run("get", "cluster")
				assert.Equal(t, clierr.CodeNotLoggedIn, ce.Code)
				for _, c := range remedyCommands(ce.Message, ce.Hint) {
					assertRemedyAccepted(t, c)
				}
				if how != "none" {
					assert.Equal(t, "rancher"+dirPart+" auth login 'bob'", ce.Hint, "a name argument takes no profile")
				} else {
					assert.Equal(t, "rancher"+dirPart+" auth login 'alice'", ce.Hint)
				}
			})
		}
	}
}

// TestTheTLSRemedyOfAProfileIsAccepted asserts that the refusal of a server
// whose certificate the selected entry does not trust gives remedies that pass
// the parser and the profile rules of the commands, with --profile bob and
// with RANCHER_CLI_PROFILE=bob, against the default directory and against
// --config <dir>: the update-server remedy names bob once.
func TestTheTLSRemedyOfAProfileIsAccepted(t *testing.T) {
	restoreRawArgv(t)
	for _, inDefault := range []bool{true, false} {
		for _, how := range []string{"flag", "variable"} {
			t.Run(fmt.Sprintf("default directory %v, profile by %s", inDefault, how), func(t *testing.T) {
				f := newProfileFixtureIn(t, inDefault)
				t.Setenv(config.EnvCACert, "")
				argv := []string{"auth", "login", "--token-stdin", "-o", "json"}
				if how == "flag" {
					argv = append([]string{"--profile", "bob"}, argv...)
				} else {
					t.Setenv(config.EnvProfile, "bob")
				}
				_, stderr, code := runProfileWithStdin(t, argv, "x-id:x-secret\n")
				require.NotZero(t, code, stderr)
				ce := renderedError(t, "json", stderr)
				assert.Equal(t, clierr.CodeTLSTrust, ce.Code, ce.Message)
				commands := remedyCommands(ce.Message, ce.Hint)
				require.NotEmpty(t, commands, ce.Message)
				for _, c := range commands {
					words := assertRemedyAccepted(t, c)
					assert.Contains(t, words, "update-server", f.dir)
					assert.Equal(t, !inDefault, slices.Contains(words, "--config"), "%q", c)
				}
			})
		}
	}
}

// TestTheLoginRefusalAndRecoveryRemediesOfAProfileAreAccepted asserts, with
// --profile bob and with RANCHER_CLI_PROFILE=bob, against the default
// directory and against --config <dir>: the refusal of a login as another
// user than the one bob records, run through the CLI, gives a remedy that
// passes the parser and has no --profile (it takes a name of its own); and
// every command of the recovery sequence of a failed login, written for the
// invocation, passes the parser and names the profile at most once, the
// delete of the token with the recovery entry and never with bob.
func TestTheLoginRefusalAndRecoveryRemediesOfAProfileAreAccepted(t *testing.T) {
	restoreRawArgv(t)
	for _, inDefault := range []bool{true, false} {
		for _, how := range []string{"flag", "variable"} {
			t.Run(fmt.Sprintf("default directory %v, profile by %s", inDefault, how), func(t *testing.T) {
				f := newProfileFixtureIn(t, inDefault)
				argv := []string{"auth", "login", "--token-stdin", "--no-verify", "-o", "json"}
				if how == "flag" {
					argv = append([]string{"--profile", "bob"}, argv...)
				} else {
					t.Setenv(config.EnvProfile, "bob")
				}
				_, stderr, code := runProfileWithStdin(t, argv, "x-id:x-secret\n")
				require.NotZero(t, code, stderr)
				ce := renderedError(t, "json", stderr)
				assert.Equal(t, clierr.CodeAuth, ce.Code, ce.Message)
				commands := remedyCommands(ce.Message, ce.Hint)
				require.NotEmpty(t, commands, ce.Message)
				for _, c := range commands {
					words := assertRemedyAccepted(t, c)
					assert.NotContains(t, words, "--profile", "%q", c)
					assert.Contains(t, words, "login", "%q", c)
				}

				io := runtime.IO{RemedyProfile: "bob"}
				if !inDefault {
					io.RemedyDir = f.dir
				}
				seq := clierr.RecoverySequence(f.url, clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-1"})
				require.True(t, seq.OK())
				for _, line := range seq.Lines() {
					c := io.ExpandText(line)
					words := assertRemedyAccepted(t, c)
					assert.NotContains(t, c, "--profile 'bob'", "the sequence names its own entry")
					if slices.Contains(words, "delete") {
						assert.Contains(t, c, "--profile 'recover-", "the delete runs with the recovery entry")
					}
				}
			})
		}
	}
}

// TestARefusalWithProfileRendersOneJSONDocument asserts that a refusal with
// --profile still renders one JSON document: neither remedy marker reaches the
// output.
func TestARefusalWithProfileRendersOneJSONDocument(t *testing.T) {
	restoreRawArgv(t)
	newProfileFixture(t)
	_, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"--profile", "bob", "usage", "-o", "json"})
	require.NotZero(t, code)
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(stderr), &doc), stderr)
	assert.NotContains(t, stderr, clierr.ProfileMarker)
	assert.NotContains(t, stderr, clierr.RemedyMarker)
}

// TestAProfileNameWithALeadingDashIsWrittenInRemedies asserts that a run with
// --profile naming an entry whose name starts with a dash gives its remedies
// --profile '-x' after a space, and that the parser of the CLI reads that
// command with the same profile.
func TestAProfileNameWithALeadingDashIsWrittenInRemedies(t *testing.T) {
	restoreRawArgv(t)
	f := newProfileFixture(t)
	cfg, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	cfg.Servers["-x"] = config.Server{URL: f.url, TokenUserID: "user-x"}
	require.NoError(t, cfg.Write())
	require.NoError(t, config.NewFileStore(f.dir).SetToken(config.ServerRef{Name: "-x", URL: f.url}, bobToken))
	_, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"--profile", "-x", "usage", "-o", "json"})
	require.NotZero(t, code, stderr)
	ce := renderedError(t, "json", stderr)
	assert.Equal(t, "rancher --config '"+f.dir+"' --profile '-x' access clusters", ce.Hint)
	words := assertRemedyAccepted(t, ce.Hint)
	i := slices.Index(words, "--profile")
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, "-x", words[i+1])
}

// TestAProfileNamedLikeAFlagGetsNoRemedyThatNeedsProfile asserts, for profile
// names that are also a flag of the CLI (-o, --read-only, --cluster) and for
// -x, that no remedy a run prints writes --profile with the name, as the CLI
// refuses a flag as the value of --profile; that the text says why; that the
// remedies of auth login, auth set-default-profile and config update-server
// that take a name stay, in a login refusal, in NO_DEFAULT_PROFILE with the
// profile alone and with a second one, and in the warning of a login that does
// not save a CA; and that every remedy command of those texts and of a usage
// refusal (usage with no --cluster) runs through the whole CLI with no refusal
// of a flag given another flag as its value. -x stays written as --profile '-x'.
func TestAProfileNamedLikeAFlagGetsNoRemedyThatNeedsProfile(t *testing.T) {
	restoreRawArgv(t)
	for _, name := range []string{"-o", "--read-only", "--cluster", "-x"} {
		flagLike := name != "-x"
		t.Run(name, func(t *testing.T) {
			f := newProfileFixture(t)
			cfg, err := config.Load(config.FilePath(f.dir))
			require.NoError(t, err)
			cfg.Servers[name] = config.Server{URL: f.url}
			require.NoError(t, config.NewFileStore(f.dir).SetToken(config.ServerRef{Name: name, URL: f.url}, bobToken))
			require.NoError(t, cfg.Write())

			runCLI := func(stdin string, argv ...string) cliError {
				t.Helper()
				_, stderr, code := runProfileWithStdin(t, slices.Concat(argv, []string{"-o", "json"}), stdin)
				require.NotZero(t, code, stderr)
				return renderedError(t, "json", stderr)
			}
			checkRemedies := func(ce cliError) {
				t.Helper()
				text := ce.Message + " " + ce.Hint
				plain := clierr.RemedyOpenersToWord(text)
				if flagLike {
					assert.NotContains(t, plain, "--profile '"+name+"'", "no remedy writes --profile with a name that is also a flag")
				}
				for _, c := range remedyCommands(ce.Message, ce.Hint) {
					words := profileShellWords(c)[1:]
					_, stderr, _ := runProfileWithStdin(t, slices.Concat([]string{"--no-input"}, words), "")
					assert.NotContains(t, stderr, "as its value", "the CLI refuses the remedy %q: %s", c, stderr)
					assert.NotContains(t, stderr, "unknown flag", "remedy %q", c)
				}
			}

			_, caStderr, caCode := runProfileWithStdin(t, []string{"--profile=" + name, "auth", "login", "--token-stdin", "--no-verify"}, "id:secret\n")
			require.Zero(t, caCode, caStderr)
			caWarning := clierr.RemedyOpenersToWord(caStderr)
			assert.Contains(t, caWarning, "config update-server", "the CA warning keeps its remedy, which takes a name")
			assert.NotContains(t, caWarning, "--profile 'bob'")
			assert.NotContains(t, caWarning, clierr.FlagProfileNote)
			assert.NotContains(t, caWarning, "--profile '"+name+"' config update-server", "a remedy that takes a name gets no --profile")
			cfg, err = config.Load(config.FilePath(f.dir))
			require.NoError(t, err)
			cfg.Servers[name] = config.Server{URL: f.url, TokenUserID: "user-x"}
			require.NoError(t, cfg.Write())

			selected := runCLI("", "--profile="+name, "usage")
			checkRemedies(selected)
			if flagLike {
				assert.Contains(t, selected.Message, "the profile name is also a flag of the CLI, and --profile does not take a flag as its value; the commands that need --profile are left out")
				assert.Empty(t, selected.Hint, "the hint needs --profile and is left out")
			} else {
				assert.Equal(t, "rancher --config '"+f.dir+"' --profile '"+name+"' access clusters", selected.Hint)
			}

			login := runCLI("id:secret\n", "--profile="+name, "auth", "login", "--token-stdin", "--no-verify")
			assert.Equal(t, clierr.CodeAuth, login.Code, login.Message)
			checkRemedies(login)
			assert.Contains(t, clierr.RemedyOpenersToWord(login.Message), "auth login <new-name> --url", "the remedy that takes a name stays")

			for _, others := range [][]string{nil, {"bob"}} {
				cfg, err := config.Load(config.FilePath(f.dir))
				require.NoError(t, err)
				cfg.CurrentServer = ""
				cfg.Servers = map[string]config.Server{name: cfg.Servers[name]}
				for _, o := range others {
					cfg.Servers[o] = config.Server{URL: f.url}
				}
				require.NoError(t, cfg.Write())
				noDefault := runCLI("", "get", "cluster")
				assert.Equal(t, clierr.CodeNoDefaultProfile, noDefault.Code, noDefault.Message)
				checkRemedies(noDefault)
				text := clierr.RemedyOpenersToWord(noDefault.Message)
				if len(others) == 0 {
					assert.Contains(t, text, "auth set-default-profile -- '"+name+"'", "the remedies that take a name stay")
					assert.Contains(t, text, "auth login --default -- '"+name+"'")
					if flagLike {
						assert.Contains(t, text, "--profile cannot name it, because its name is also a flag of the CLI")
					}
				} else {
					assert.Contains(t, text, "auth set-default-profile <name>")
					assert.Contains(t, text, "auth login <name> --default")
				}
			}
		})
	}
}
