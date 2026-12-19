package token

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output/style"
	"github.com/rancher/rancher-cli/internal/runtime"
)

const (
	lineServer = "https://rancher.example.test"
	lineOther  = "https://other.example.test"
	lineUser   = "user-pgjxl"
)

// lineState is the plugin's config directory in a row of the tables below.
type lineState struct {
	name string
	// profiles are the profiles the directory has at the call's server.
	profiles []string
	// ignored is "earlier" or "newer" for a config.yaml another version
	// wrote, and "" otherwise.
	ignored string
	// unfinished is set when a credential store change is unfinished.
	unfinished bool
	// unprintable is set when the directory's one profile at the server has a
	// name that cannot be written in a command.
	unprintable bool
	// setup writes the directory.
	setup func(t *testing.T, dir string)
}

// writeLineConfig writes cfg as the directory's config.yaml.
func writeLineConfig(t *testing.T, dir string, cfg *config.Config) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
}

// profilesAt is a config with the named profiles at server.
func profilesAt(server string, names ...string) *config.Config {
	cfg := &config.Config{DefaultProfile: names[0], Profiles: map[string]config.Server{}}
	for _, n := range names {
		cfg.Profiles[n] = config.Server{URL: server, User: config.UserByID(lineUser)}
	}
	return cfg
}

// lineStates are the states of the config directory the plugin reads.
func lineStates() []lineState {
	profiles := func(server string, names ...string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			t.Helper()
			writeLineConfig(t, dir, profilesAt(server, names...))
		}
	}
	many := make([]string, 12)
	for i := range many {
		many[i] = fmt.Sprintf("p%02d", i+1)
	}
	return []lineState{
		{name: "a config that cannot be read", setup: func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(config.FilePath(dir), 0o700))
		}},
		{name: "no profile", setup: func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(dir, 0o700))
		}},
		{name: "one profile", profiles: []string{"prod"}, setup: profiles(lineServer, "prod")},
		{name: "two profiles", profiles: []string{"prod", "stage"}, setup: profiles(lineServer, "prod", "stage")},
		{name: "twelve profiles", profiles: many, setup: profiles(lineServer, many...)},
		{name: "a profile at another server only", setup: profiles(lineOther, "prod")},
		{name: "one profile whose name cannot be written in a command", unprintable: true, setup: profiles(lineServer, "p\nforged line")},
		{name: "only a kubectl login", setup: func(t *testing.T, dir string) {
			t.Helper()
			cfg := &config.Config{PluginLogins: map[string]config.Server{
				"exec-login-rancher.example.test": {URL: lineServer, Provenance: clierr.ProvenanceExecLogin},
			}}
			writeLineConfig(t, dir, cfg)
		}},
		{name: "an earlier version's file", ignored: "earlier", setup: func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(dir, 0o700))
			require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(otherVersionFiles["an earlier version's file"]), 0o600))
		}},
		{name: "a newer version's file", ignored: "newer", setup: func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(dir, 0o700))
			require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(otherVersionFiles["a newer version's file"]), 0o600))
		}},
		{name: "one profile and an unfinished store change", profiles: []string{"prod"}, unfinished: true, setup: func(t *testing.T, dir string) {
			t.Helper()
			cfg := profilesAt(lineServer, "prod")
			cfg.CredentialStore = "file"
			cfg.CredentialTransitionID = unfinishedChangeID
			writeLineConfig(t, dir, cfg)
			require.NoError(t, os.WriteFile(config.TransitionPath(dir), []byte("version: 2\nid: "+unfinishedChangeID+"\nsteps:\n- kind: pin\n  target: file\n"), 0o600))
		}},
	}
}

// lineHead is a refusal the plugin turns into the no-terminal error.
type lineHead struct {
	name string
	// head is the first line the error prints after "error (CODE): ".
	head, code string
	err        error
	// choice is set when the error offers --auth-provider.
	choice bool
	// unsupported is set for the refusal of an auth config this CLI cannot
	// sign in with.
	unsupported bool
}

func lineHeads() []lineHead {
	unsupported := clierr.New(clierr.CodeCapabilityUnsupported, "--auth-provider corp-gh names an auth config this CLI cannot sign in with: corp-gh (githubProvider); the others sign in").
		WithCause(&unsupportedConfigRefused{config: unsupportedAuthConfig{ID: "corp-gh", Type: "githubProvider"}})
	return []lineHead{
		{name: "one auth config", code: clierr.CodeAuth, err: interactiveLoginRequired("local", false),
			head: "interactive login required for auth config local; this call has no terminal to answer it"},
		{name: "several auth configs, none that signs in without a terminal", code: clierr.CodeAuth,
			err:  clierr.New(clierr.CodeAmbiguousSelection, "x").WithCause(&providerChoiceNeedsTerminal{configs: []string{"local", "openldap"}}),
			head: "interactive login required for one of the auth configs local, openldap; this call has no terminal to answer it"},
		{name: "several auth configs, with candidates", code: clierr.CodeAmbiguousSelection, choice: true,
			err: clierr.New(clierr.CodeAmbiguousSelection, "x").WithCause(&providerChoiceNeedsTerminal{
				configs: []string{"local", "okta"}, noTerminal: []clierr.Candidate{{ID: "okta", Name: "okta"}}}),
			head: "this server has several auth configs and this call has no terminal to choose one"},
		{name: "an auth config this CLI cannot sign in with", code: clierr.CodeCapabilityUnsupported, unsupported: true, err: unsupported,
			head: unsupported.Message},
	}
}

// lineCall is the call of a row and the words of the kubectl line it gets.
type lineCall struct {
	name    string
	call    noTerminalCall
	kubectl string
}

func lineCalls(t *testing.T) []lineCall {
	t.Helper()
	const run, add = "run kubectl once in a terminal and sign in", "add --name or --user-id to the exec block"
	pem := selfSignedCAPEM(t)
	var out []lineCall
	for _, ca := range []struct {
		name, cert string
		from       config.CASource
	}{
		{"no CA", "", config.CASource{}},
		{"a CA file", "/etc/rancher/ca.pem", config.CASource{Kind: config.CASourceFlag}},
		{"an inline CA", pem, config.CASource{Kind: config.CASourceFlag}},
	} {
		for _, c := range []lineCall{
			{"a kept login", noTerminalCall{name: "prod-c-1", clusterID: "c-1", userID: lineUser, keepsLogin: true}, run},
			{"a kept cluster token", noTerminalCall{name: "prod-c-1", clusterID: "c-1", userID: lineUser}, run},
			{"a user and no name", noTerminalCall{clusterID: "c-1", userID: lineUser}, run},
			{"no name and no user", noTerminalCall{clusterID: "c-1"}, add},
			{"the legacy form", noTerminalCall{shim: true, clusterID: "c-1"}, add},
			{"a kubectl login's name", noTerminalCall{name: "exec-login-rancher.example.test", clusterID: "c-1", userID: lineUser, keepsLogin: true}, run},
		} {
			c.name += ", " + ca.name
			c.call.serverURL, c.call.caCert, c.call.caFrom = lineServer, ca.cert, ca.from
			out = append(out, c)
		}
	}
	return out
}

// lineRow is one head, one call and one directory.
type lineRow struct {
	name  string
	head  lineHead
	call  lineCall
	state lineState
}

func lineRows(t *testing.T) []lineRow {
	t.Helper()
	var rows []lineRow
	for _, h := range lineHeads() {
		for _, c := range lineCalls(t) {
			for _, s := range lineStates() {
				rows = append(rows, lineRow{name: h.name + ", " + c.name + ", " + s.name, head: h, call: c, state: s})
			}
		}
	}
	return rows
}

// refuse writes the row's directory and returns the error the plugin gives,
// with the directory and the command that made it.
func (r lineRow) refuse(t *testing.T) (*clierr.Error, string, tokenCmd) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "rancher")
	r.state.setup(t, dir)
	cmd := tokenCmd{dir: dir}
	err := cmd.withNoTerminalRemedies(r.head.err, r.call.call)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	return ce, dir, cmd
}

// renderLines renders ce as the plugin's text format writes it for dir and
// returns its lines.
func renderLines(t *testing.T, ce *clierr.Error, dir string) []string {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, runtime.RenderErrorFor(&b, "", ce, style.Style{}, runtime.IO{RemedyDir: dir}))
	return strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
}

// stepLines are the lines after the first and before the hint, the
// candidates and the details.
func stepLines(lines []string) []string {
	rest := lines[1:]
	for i, l := range rest {
		if strings.HasPrefix(l, "  hint:") || strings.HasPrefix(l, "  candidates") {
			return rest[:i]
		}
	}
	return rest
}

const (
	refusalLine      = "this directory's config file is refused by every command except the kubectl plugin: "
	noTerminalPrefix = "or, without a terminal: "
)

// carriesAnotherError reports whether line is the refusal another error gave
// the config file, which may hold more than one command.
func carriesAnotherError(line string) bool {
	return strings.HasPrefix(line, "  "+refusalLine) || strings.HasPrefix(line, "  "+noTerminalPrefix+refusalLine)
}

// expectedOpeners are the first words of each line after the first, in order,
// for a row. The login is the login the error builds from the loaded config.
func (r lineRow) expectedOpeners(t *testing.T, cmd tokenCmd) (want []string, noteOnHead bool) {
	t.Helper()
	cfg, _, err := cmd.remedyConfig()
	require.NoError(t, err)
	c := r.call.call
	login := NoTerminalLogin(cfg, c.name, c.clusterID, c.serverURL, c.caCert, c.caFrom, c.shim)
	facts := ""
	if f := login.Facts(); f != "" {
		facts = strings.Join(strings.Fields(f)[:3], " ")
	}
	if !r.head.unsupported {
		want = append(want, r.call.kubectl)
		if r.head.choice {
			want = append(want, "or add --auth-provider")
		}
	}
	switch r.state.ignored {
	case "newer", "earlier":
		refusal := noTerminalPrefix + refusalLine
		if r.head.unsupported {
			refusal = refusalLine
		}
		want = append(want, refusal)
		if r.state.ignored == "newer" {
			break
		}
		if facts != "" {
			want = append(want, facts)
		}
		want = append(want, "after those steps: to log in")
		if login.regeneratesKubeconfig || c.shim {
			want = append(want, "then write the kubeconfig again with:")
		}
	default:
		switch {
		case r.head.unsupported && login.hasHint():
		case r.head.unsupported:
			if facts != "" {
				want = append(want, facts)
			}
			want = append(want, "to log in with an API token, pipe it to:")
			if login.regeneratesKubeconfig {
				want = append(want, "then write the kubeconfig again with:")
			}
		default:
			if facts != "" {
				want = append(want, facts)
			}
			want = append(want, "or to log in without a terminal, pipe an API token")
			switch {
			case login.regeneratesKubeconfig:
				want = append(want, "then write the kubeconfig again with:")
			case r.state.unprintable:
				want = append(want, clierr.LeftOutNote[:30])
			case len(r.state.profiles) == 1:
				want = append(want, "or, if the profile")
			case len(r.state.profiles) > 1:
				want = append(want, "<name> stands for one of", "or write the kubeconfig again from a profile")
			}
		}
	}
	if r.state.unfinished && len(want) == 0 {
		// A refusal that is its head alone takes the note on that line.
		return want, true
	}
	if r.state.unfinished {
		want = append(want, "a credential store change is unfinished")
	}
	return want, false
}

var (
	profileFlagRE = regexp.MustCompile(`--profile '([^']*)'`)
	commandRE     = regexp.MustCompile(`rancher --config '[^']*'`)
)

// TestThePluginRefusalPrintsItsHeadFirstAndOneRemedyToALine asserts, for each
// head, call and config directory, that the first line says what failed and
// nothing else, that each remedy is a line of its own that starts with the
// words that remedy starts with, and that a line holds at most one command,
// with the lines that carry the message of another error excepted.
func TestThePluginRefusalPrintsItsHeadFirstAndOneRemedyToALine(t *testing.T) {
	t.Parallel()
	for _, r := range lineRows(t) {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			ce, dir, cmd := r.refuse(t)
			lines := renderLines(t, ce, dir)
			want, noteOnHead := r.expectedOpeners(t, cmd)
			if noteOnHead {
				assert.True(t, strings.HasPrefix(lines[0], "error ("+r.head.code+"): "+r.head.head+"; a credential store change is unfinished"), lines[0])
			} else {
				assert.Equal(t, "error ("+r.head.code+"): "+r.head.head, lines[0])
			}
			steps := stepLines(lines)
			require.Len(t, steps, len(want), "lines after the first: %q", steps)
			for i, line := range steps {
				assert.True(t, strings.HasPrefix(line, "  "+want[i]), "line %d starts with %q: %q", i+2, want[i], line)
				if carriesAnotherError(line) {
					continue
				}
				assert.LessOrEqual(t, len(commandRE.FindAllString(line, -1)), 1, "a line holds one command: %q", line)
				prose := line
				if loc := commandRE.FindStringIndex(line); loc != nil {
					prose = line[:loc[0]]
				}
				assert.LessOrEqual(t, len(prose), 200, "the words of a remedy line are short: %q", line)
			}
		})
	}
}

// TestTheKubeconfigRemedyNeedsAProfileInTheDirectory asserts, for each head,
// call and config directory, that a command that names --profile names a
// profile of the directory, that the kubeconfig is not written again from a
// profile when the directory has none at the server (the line that follows a
// login that creates the profile excepted), and that several profiles are
// listed on the line before the command that stands for one of them.
func TestTheKubeconfigRemedyNeedsAProfileInTheDirectory(t *testing.T) {
	t.Parallel()
	for _, r := range lineRows(t) {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			ce, dir, _ := r.refuse(t)
			steps := stepLines(renderLines(t, ce, dir))
			var kubeconfig []int
			for i, line := range steps {
				if carriesAnotherError(line) {
					continue
				}
				for _, m := range profileFlagRE.FindAllStringSubmatch(line, -1) {
					assert.Contains(t, r.state.profiles, m[1], "a profile that is not in the directory: %q", line)
				}
				if strings.Contains(line, " kubeconfig --cluster ") && !strings.HasPrefix(line, "  then write the kubeconfig again with:") {
					kubeconfig = append(kubeconfig, i)
				}
			}
			switch {
			case len(r.state.profiles) == 0 || r.state.ignored != "" || r.head.unsupported:
				assert.Empty(t, kubeconfig, "no profile at the server to write the kubeconfig from: %q", steps)
			case len(r.state.profiles) == 1 && !strings.Contains(strings.Join(steps, "\n"), "then write the kubeconfig again with:"):
				require.Len(t, kubeconfig, 1, "%q", steps)
				assert.Contains(t, steps[kubeconfig[0]], "or, if the profile '"+r.state.profiles[0]+"' has a login, write the kubeconfig again from it with: rancher --config ")
			case len(r.state.profiles) > 1 && !strings.Contains(strings.Join(steps, "\n"), "then write the kubeconfig again with:"):
				require.Len(t, kubeconfig, 1, "%q", steps)
				require.Positive(t, kubeconfig[0])
				names := make([]string, 0, clierr.CandidateLimit)
				for _, n := range r.state.profiles[:min(len(r.state.profiles), clierr.CandidateLimit)] {
					names = append(names, "'"+n+"'")
				}
				fact := "  <name> stands for one of " + strings.Join(names, ", ")
				if more := len(r.state.profiles) - clierr.CandidateLimit; more > 0 {
					fact += fmt.Sprintf(" and %d more", more)
				}
				assert.Equal(t, fact, steps[kubeconfig[0]-1])
				assert.Contains(t, steps[kubeconfig[0]], "from a profile that has a login with: rancher --config ")
			}
			if len(r.state.profiles) < 2 {
				for _, line := range steps {
					assert.NotContains(t, line, "stands for one of", "the line is for several profiles")
				}
			}
		})
	}
}

// TestTheKubeconfigRemedyReadsAConfigWithWindowsLineEndings asserts the
// kubeconfig remedy names the profile of a config.yaml written with CRLF line
// endings.
func TestTheKubeconfigRemedyReadsAConfigWithWindowsLineEndings(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "rancher")
	writeLineConfig(t, dir, profilesAt(lineServer, "prod"))
	raw, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	crlf := strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n", "\r\n")
	require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(crlf), 0o600))
	call := noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: lineServer, userID: lineUser, keepsLogin: true}
	err = tokenCmd{dir: dir}.withNoTerminalRemedies(interactiveLoginRequired("local", false), call)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	text := strings.Join(renderLines(t, ce, dir), "\n")
	assert.Contains(t, text, "or, if the profile 'prod' has a login, write the kubeconfig again from it with: rancher --config ")
	assert.Contains(t, text, "--profile 'prod' kubeconfig --cluster 'c-1'")
}

// unusedStore is a credential store that no code of the test may call: any call
// panics on its nil interface.
type unusedStore struct{ config.CredStore }

// TestTheKubeconfigRemedyConditionReadsOnlyConfigYAML asserts the error is the
// same whether or not a credential store is behind the command: the profiles
// come from config.yaml, which needs no keychain unlock, and a call of the
// store fails the test.
func TestTheKubeconfigRemedyConditionReadsOnlyConfigYAML(t *testing.T) {
	t.Parallel()
	for _, h := range lineHeads()[:3] {
		for _, s := range lineStates() {
			t.Run(h.name+", "+s.name, func(t *testing.T) {
				t.Parallel()
				dir := filepath.Join(t.TempDir(), "rancher")
				s.setup(t, dir)
				call := noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: lineServer, userID: lineUser}
				plain, ok := errors.AsType[*clierr.Error](tokenCmd{dir: dir}.withNoTerminalRemedies(h.err, call))
				require.True(t, ok)
				guarded, ok := errors.AsType[*clierr.Error](tokenCmd{dir: dir, store: unusedStore{}}.withNoTerminalRemedies(h.err, call))
				require.True(t, ok)
				assert.Equal(t, plain.Message, guarded.Message)
				assert.Equal(t, plain.Hint, guarded.Hint)
			})
		}
	}
}

// TestTheKubeconfigRemedyConditionNeedsNoCredentialStore asserts the error
// is the same for a directory whose credential store works, with a token for
// each profile, and for one whose credential store fails: the keyring returns
// an error and the credentials file cannot be read. A read of a credential
// anywhere in the condition would change the text. The test sets the
// environment and is not parallel.
func TestTheKubeconfigRemedyConditionNeedsNoCredentialStore(t *testing.T) {
	keyring.MockInitWithError(errors.New("keychain locked"))
	t.Cleanup(keyring.MockInit)
	t.Setenv(config.EnvCredentialStore, "file")
	for _, h := range lineHeads()[:3] {
		for _, s := range lineStates() {
			t.Run(h.name+", "+s.name, func(t *testing.T) {
				working := filepath.Join(t.TempDir(), "rancher")
				s.setup(t, working)
				if s.ignored == "" {
					for _, name := range s.profiles {
						require.NoError(t, config.NewFileStore(working).SetToken(config.ServerRef{Name: name, URL: lineServer}, "id:secret"))
					}
				}
				broken := filepath.Join(t.TempDir(), "rancher")
				s.setup(t, broken)
				require.NoError(t, os.MkdirAll(config.CredentialsFilePath(broken), 0o700))
				call := noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: lineServer, userID: lineUser}
				good, ok := errors.AsType[*clierr.Error](tokenCmd{dir: working, store: config.NewFileStore(working)}.withNoTerminalRemedies(h.err, call))
				require.True(t, ok)
				bad, ok := errors.AsType[*clierr.Error](tokenCmd{dir: broken, store: config.NewFileStore(broken)}.withNoTerminalRemedies(h.err, call))
				require.True(t, ok)
				assert.Equal(t, strings.ReplaceAll(good.Message, working, "<dir>"), strings.ReplaceAll(bad.Message, broken, "<dir>"))
				assert.Equal(t, good.Hint, bad.Hint)
			})
		}
	}
}

// TestThePluginWritesItsRefusalOnce asserts one write of the plugin's error
// holds the error and its hint once: a second copy on a terminal is a second
// run of the plugin, never a second write of one run.
func TestThePluginWritesItsRefusalOnce(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "rancher")
	writeLineConfig(t, dir, profilesAt(lineServer, "prod"))
	call := noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: lineServer, userID: lineUser, keepsLogin: true}
	err := tokenCmd{dir: dir}.withNoTerminalRemedies(interactiveLoginRequired("local", false), call)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	var b bytes.Buffer
	runtime.WriteErrorFor(&b, "", ce, style.Style{}, runtime.IO{RemedyDir: dir})
	assert.Equal(t, 1, strings.Count(b.String(), "error (AUTH):"), b.String())
	assert.Equal(t, 1, strings.Count(b.String(), "  hint: "), b.String())
}

// TestThePluginRefusalInJSONAndYAMLIsOneMessageLine asserts, for each head,
// call and config directory, that the json and yaml envelopes carry the
// message on one line with the clauses joined by "; ", and the fields the
// error had before it had lines.
func TestThePluginRefusalInJSONAndYAMLIsOneMessageLine(t *testing.T) {
	t.Parallel()
	for _, r := range lineRows(t) {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			ce, dir, _ := r.refuse(t)
			for _, format := range []string{"json", "yaml"} {
				var b bytes.Buffer
				require.NoError(t, runtime.RenderErrorFor(&b, format, ce, style.Style{}, runtime.IO{RemedyDir: dir}))
				var env struct {
					Data struct {
						Error map[string]any `json:"error"`
					} `json:"data"`
				}
				if format == "json" {
					require.NoError(t, json.Unmarshal(b.Bytes(), &env))
				} else {
					require.NoError(t, yaml.Unmarshal(b.Bytes(), &env))
				}
				got := env.Data.Error
				keys := []string{"code", "message", "retryable"}
				if ce.Hint != "" {
					keys = append(keys, "hint")
				}
				if len(ce.Candidates) > 0 {
					keys = append(keys, "candidates")
				}
				names := make([]string, 0, len(got))
				for k := range got {
					names = append(names, k)
				}
				assert.ElementsMatch(t, keys, names, format)
				message, _ := got["message"].(string)
				assert.NotContains(t, message, "\n", format)
				assert.NotContains(t, message, clierr.RemedyMarker, format)
				assert.Equal(t, runtime.IO{RemedyDir: dir}.ExpandText(clierr.FlattenBreak(ce.Message)), message, format)
			}
		})
	}
}

// TestThePluginRefusalInJSONIsOneMessageLineWhenCommandsAreLeftOut asserts the
// message of the no-terminal refusal is one line in the envelope when the
// config directory cannot be printed and when the profile of the run is also a
// flag.
func TestThePluginRefusalInJSONIsOneMessageLineWhenCommandsAreLeftOut(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "rancher")
	writeLineConfig(t, dir, profilesAt(lineServer, "prod"))
	call := noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: lineServer, userID: lineUser, keepsLogin: true}
	err := tokenCmd{dir: dir}.withNoTerminalRemedies(interactiveLoginRequired("local", false), call)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	for name, streams := range map[string]runtime.IO{
		"a directory that cannot be printed": {RemedyDir: dir + "\x01"},
		"a profile that is a flag":           {RemedyDir: dir, RemedyProfile: "--debug"},
	} {
		var b bytes.Buffer
		require.NoError(t, runtime.RenderErrorFor(&b, "json", ce, style.Style{}, streams))
		var env struct {
			Data struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(b.Bytes(), &env), name)
		assert.NotContains(t, env.Data.Error.Message, "\n", name)
		assert.NotContains(t, env.Data.Error.Message, clierr.RemedyMarker, name)
		assert.Contains(t, env.Data.Error.Message, "run kubectl once in a terminal and sign in as '"+lineUser+"'; ", name)
	}
}

// TestAServerValueInThePluginRefusalCannotStartALine asserts an auth config
// name the server sends, and the name of a profile in config.yaml, with a
// newline, a line separator, a forged line or another process's line break in
// it, adds no line to the error and starts none; the line of a profile whose
// name cannot be written in a command is the note that a command is left out.
func TestAServerValueInThePluginRefusalCannotStartALine(t *testing.T) {
	t.Parallel()
	foreignBreak := "\u2063" + strings.Repeat("\u2060", 32) + "\n"
	call := noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: lineServer, userID: lineUser, keepsLogin: true}
	render := func(t *testing.T, name string) []string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "rancher")
		writeLineConfig(t, dir, profilesAt(lineServer, "prod"))
		err := tokenCmd{dir: dir}.withNoTerminalRemedies(interactiveLoginRequired(name, false), call)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		return renderLines(t, ce, dir)
	}
	benign := render(t, "local")
	for _, planted := range []string{
		"x\nforged line", "x\u2028forged line", "x\u2029forged line", "x\r\nforged line", "x; forged line", "x (forged line",
		"x" + foreignBreak + "forged line", foreignBreak + "forged line",
	} {
		lines := render(t, planted)
		assert.Len(t, lines, len(benign), "the planted value adds no line: %q", lines)
		for _, l := range lines {
			assert.False(t, strings.HasPrefix(strings.TrimLeft(l, " "), "forged line"), "a line starts with the planted text: %q", l)
		}
		if strings.Contains(planted, "\u2063") {
			assert.Contains(t, lines[0], "\\u2063", "the foreign line break is written as an escape")
		}
	}

	renderProfiles := func(t *testing.T, names ...string) []string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "rancher")
		writeLineConfig(t, dir, profilesAt(lineServer, names...))
		err := tokenCmd{dir: dir}.withNoTerminalRemedies(interactiveLoginRequired("local", false), call)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		return renderLines(t, ce, dir)
	}
	one, two := renderProfiles(t, "prod"), renderProfiles(t, "prod", "stage")
	for _, planted := range []string{
		"x\nforged line", "x\u2028forged line", "x\u2029forged line", "x; forged line", "x (forged line", "--debug",
		"x" + foreignBreak + "forged line", foreignBreak + "forged line", "forged line",
	} {
		for name, got := range map[string][]string{"one profile": renderProfiles(t, planted), "two profiles": renderProfiles(t, "prod", planted)} {
			want := one
			if name == "two profiles" {
				want = two
			}
			assert.Len(t, got, len(want), "%s: a profile named %q adds no line and drops none: %q", name, planted, got)
			for _, l := range got {
				assert.False(t, strings.HasPrefix(strings.TrimLeft(l, " "), "forged line"), "%s: a line starts with the planted text: %q", name, l)
			}
		}
	}
}

// TestNoOtherPluginErrorHoldsALineBreak asserts that the plugin errors that
// keep one line hold no line break in their message: only the no-terminal
// refusal has lines.
func TestNoOtherPluginErrorHoldsALineBreak(t *testing.T) {
	for _, row := range pluginRefusalRows(t) {
		if strings.HasPrefix(row.name, "no terminal") {
			continue
		}
		ce, ok := errors.AsType[*clierr.Error](classifyPluginError(row.err))
		require.True(t, ok, "%v", row.err)
		assert.Equal(t, ce.Message, clierr.FlattenBreak(ce.Message), row.name)
	}
}
