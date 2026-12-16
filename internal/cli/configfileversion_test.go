package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// versionEnvelope is the error envelope of a run with its details decoded as
// CONFIG_VERSION's.
type versionEnvelope struct {
	Code    string
	Message string
	Hint    string
	Details *versionDetails
}

// versionDetails decodes CONFIG_VERSION's details; Found is a raw message so
// a test tells a present null from a missing key.
type versionDetails struct {
	File     *string         `json:"file"`
	Found    json.RawMessage `json:"foundVersion"`
	Expected *int64          `json:"expectedVersion"`
	keys     map[string]bool
}

// decodeVersionEnvelope reads the JSON error envelope a run wrote to stderr.
func decodeVersionEnvelope(t *testing.T, stderr string) versionEnvelope {
	t.Helper()
	var env struct {
		Kind string `json:"kind"`
		Data struct {
			Error struct {
				Code    string          `json:"code"`
				Message string          `json:"message"`
				Hint    string          `json:"hint"`
				Details json.RawMessage `json:"details"`
			} `json:"error"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(stderr), &env), "stderr: %s", stderr)
	require.Equal(t, "Error", env.Kind, "stderr: %s", stderr)
	out := versionEnvelope{Code: env.Data.Error.Code, Message: env.Data.Error.Message, Hint: env.Data.Error.Hint}
	if len(env.Data.Error.Details) > 0 {
		var d versionDetails
		require.NoError(t, json.Unmarshal(env.Data.Error.Details, &d))
		var keys map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(env.Data.Error.Details, &keys))
		d.keys = map[string]bool{}
		for k := range keys {
			d.keys[k] = true
		}
		out.Details = &d
	}
	return out
}

// versionDirectory is a config directory for the version tests: the file
// credential store holding a login for the profile prod, a TLS test server
// that records every request, the server's CA in the environment and no
// variable that names a server, a token or a profile. Every operation on a
// credential or an identity record is recorded.
type versionDirectory struct {
	dir string
	url string
	// caPEM is the server's CA, as RANCHER_CLI_CACERT holds it.
	caPEM string

	mu       sync.Mutex
	requests []string
	ops      []string
	// bearers are the Authorization headers of the requests, kept until the
	// test reads them with sentBearer.
	bearers []string
}

// sentBearer reports whether a request the server saw carried token.
func (v *versionDirectory) sentBearer(token string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.ContainsFunc(v.bearers, func(h string) bool { return strings.Contains(h, token) })
}

// newVersionEnvironment sets the process environment the version tests run
// in and returns the directory it points at, with no config.yaml yet. Not for
// a parallel test.
func newVersionEnvironment(t *testing.T) *versionDirectory {
	t.Helper()
	keyring.MockInit()
	v := &versionDirectory{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		v.requests = append(v.requests, r.Method+" "+r.URL.Path)
		v.bearers = append(v.bearers, r.Header.Get("Authorization"))
		v.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","items":[]}`))
	}))
	t.Cleanup(srv.Close)
	v.url = srv.URL
	home := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "APPDATA", "LOCALAPPDATA"} {
		t.Setenv(name, home)
	}
	t.Setenv(config.EnvCredentialStore, "file")
	v.caPEM = string(pemFromServer(t, srv))
	t.Setenv(config.EnvCACert, v.caPEM)
	for _, name := range []string{config.EnvURL, config.EnvToken, config.EnvProfile} {
		t.Setenv(name, "")
	}
	t.Chdir(t.TempDir())
	v.use(t, t.TempDir())
	t.Cleanup(config.SetIdentityObserverForTest(func(op string) {
		v.mu.Lock()
		v.ops = append(v.ops, op)
		v.mu.Unlock()
	}))
	return v
}

// use points the environment at dir and writes the login of prod to its file
// credential store, in the flat form every build before version 2 of
// config.yaml reads.
func (v *versionDirectory) use(t *testing.T, dir string) {
	t.Helper()
	v.dir = dir
	t.Setenv(config.EnvConfigDir, dir)
	require.NoError(t, os.WriteFile(config.CredentialsFilePath(dir), []byte("prod: prod-id:prod-secret\n"), 0o600))
}

// write writes body as the directory's config.yaml.
func (v *versionDirectory) write(t *testing.T, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(config.FilePath(v.dir), []byte(body), 0o600))
}

// take returns the requests the server saw and the credential and identity
// record operations made since the last call, and forgets them.
func (v *versionDirectory) take() (requests, credentialOps []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, op := range v.ops {
		// The binding stamp read and the config load are the run's own
		// reads of the directory, and the version read parses bytes a
		// counted read already took; every other operation reads a
		// credential, an identity record or the store's state.
		if op != "stampread" && op != "configload" && op != "versionread" {
			credentialOps = append(credentialOps, op)
		}
	}
	requests = v.requests
	v.requests, v.ops = nil, nil
	return requests, credentialOps
}

// versionedCommand is one command of the manifest as the version tests run
// it: its words with a value for each argument and each required flag, and
// -o json when the command accepts it.
type versionedCommand struct {
	name  string
	argv  []string
	json  bool
	class profileClass
}

// versionedCommands is every leaf of the command tree, built from the
// manifest: a command added to the tree is in the list with no row to add.
func versionedCommands(t *testing.T) []versionedCommand {
	t.Helper()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	byName := map[string]runtime.SchemaCommand{}
	for _, c := range wr.reg.Schema("v-test", config.MinRancherVersion).Commands {
		byName[c.Name] = c
	}
	var out []versionedCommand
	for _, c := range profileCommands(t) {
		sc, ok := byName[c.name]
		require.True(t, ok, "%s is in the manifest", c.name)
		vc := versionedCommand{name: c.name, class: c.class, argv: slices.Concat(c.words, requiredFlagWords(sc))}
		if (runtime.OutputPolicy{AllowedFormats: sc.OutputPolicy}).Allows("json") {
			vc.json = true
			vc.argv = append(vc.argv, "-o", "json")
		}
		out = append(out, vc)
	}
	require.Greater(t, len(out), 250, "every command of the manifest")
	return out
}

// runVersioned runs the command and returns its decoded error (the text form's
// code and message when the command prints no JSON) and its exit code.
func runVersioned(t *testing.T, c versionedCommand) (versionEnvelope, int, string) {
	t.Helper()
	return runVersionedOn(t, mustBuildRoot(t), c)
}

// runVersionedOn is runVersioned on the root command it is given, which it
// runs once.
func runVersionedOn(t *testing.T, root *Command, c versionedCommand) (versionEnvelope, int, string) {
	t.Helper()
	_, stderr, code := runCaptured(t, root, c.argv)
	if code == 0 {
		return versionEnvelope{}, 0, stderr
	}
	if c.json && strings.HasPrefix(strings.TrimSpace(stderr), "{") {
		return decodeVersionEnvelope(t, stderr), code, stderr
	}
	ce := renderedErrorAny(t, stderr)
	return versionEnvelope{Code: ce.Code, Message: ce.Message, Hint: ce.Hint}, code, stderr
}

// refusedBodies are the config.yaml files every command that loads the
// directory refuses, each with the code, the exit status and the version the
// details carry (nil for none) when the code is CONFIG_VERSION. The server
// URL replaces SERVER.
var refusedBodies = []struct {
	name  string
	body  string
	code  string
	exit  int
	found *int64
}{
	{"an earlier version's file", "currentServer: prod\nservers:\n  prod:\n    url: SERVER\n    tokenUserId: u-prod\n", clierr.CodeConfigVersion, 15, nil},
	{"a mapping with no version key", "defaultProfile: prod\nprofiles:\n  prod:\n    url: SERVER\n", clierr.CodeConfigVersion, 15, nil},
	{"version 1", "version: 1\ndefaultProfile: prod\nprofiles:\n  prod:\n    url: SERVER\n", clierr.CodeConfigVersion, 15, new(int64(1))},
	{"a higher version whose body this build cannot decode", "version: 3\ndefaultProfile: [prod]\nprofiles: 7\n", clierr.CodeConfigVersion, 15, new(int64(3))},
	{"a version that is not an integer", "version: abc\ndefaultProfile: prod\nprofiles:\n  prod:\n    url: SERVER\n", clierr.CodeValidation, 2, nil},
	{"a file that is not YAML", "defaultProfile: prod\nprofiles: [\n", clierr.CodeGeneric, 1, nil},
	{"a list document", "- version: 2\n- prod\n", clierr.CodeGeneric, 1, nil},
	{"a scalar document", "prod\n", clierr.CodeGeneric, 1, nil},
}

// noRemovalWords are the words the remedy of a config.yaml this build cannot
// read never says: the directory still works with the build that wrote it.
var noRemovalWords = []string{"remove", "delete", "logout", "log out"}

// TestEveryCommandRefusesAConfigFileOfAnotherVersionBeforeAnyCredentialRead
// asserts, for every command of the manifest that loads the directory: a
// config.yaml with no version (as an earlier version wrote it, and a mapping
// with no version key) or version 1 is refused with CONFIG_VERSION at exit 15
// with the file, the version found (null for none) and the version this build
// writes in its details; a higher version whose body this build cannot decode
// is refused the same way, with a message that names both versions and the
// newer build and says nothing of removing the directory or logging out; a
// version that is not an integer is VALIDATION at
// exit 2 in the form of a parse error whose message and hint say nothing of
// removing the file or logging out; a file that is not YAML, or a document
// that is a list or a scalar, keeps the parse error every earlier version
// gave, never CONFIG_VERSION. Each refusal comes before any credential or
// identity record is read and before any request, and leaves config.yaml as
// it was. The commands that read no directory run as they do in a directory
// of this version.
func TestEveryCommandRefusesAConfigFileOfAnotherVersionBeforeAnyCredentialRead(t *testing.T) {
	restoreRawArgv(t)
	v := newVersionEnvironment(t)
	commands := versionedCommands(t)
	roots := wiredRoots(t)
	for _, row := range refusedBodies {
		t.Run(row.name, func(t *testing.T) {
			body := strings.ReplaceAll(row.body, "SERVER", v.url)
			v.write(t, body)
			path := config.FilePath(v.dir)
			v.take()
			checked := 0
			for _, c := range commands {
				got, code, stderr := runVersionedOn(t, roots(), c)
				requests, ops := v.take()
				switch c.class {
				case profileSilent:
					assert.NotEqual(t, clierr.CodeConfigVersion, got.Code, "rancher %v reads no directory: %s", c.argv, stderr)
					continue
				case profileRefused:
					// The exec plugin commands read config.yaml their own
					// way, asserted with the plugin.
					continue
				}
				checked++
				assert.Empty(t, requests, "rancher %v sent a request: %s", c.argv, stderr)
				assert.Empty(t, ops, "rancher %v read a credential: %s", c.argv, stderr)
				if !assert.Equal(t, row.code, got.Code, "rancher %v: %s", c.argv, stderr) {
					continue
				}
				assert.Equal(t, row.exit, code, "rancher %v", c.argv)
				switch row.code {
				case clierr.CodeConfigVersion:
					if c.json && assert.NotNil(t, got.Details, "rancher %v: %s", c.argv, stderr) {
						assertVersionDetails(t, got.Details, path, row.found)
					}
				case clierr.CodeValidation, clierr.CodeGeneric:
					assert.True(t, strings.HasPrefix(got.Message, "parsing "+path+": "), "rancher %v: %s", c.argv, got.Message)
				}
				newer := row.found != nil && *row.found > config.ConfigVersion
				if newer {
					// The newer build that wrote the file still works with the
					// directory: the message names both versions and that build.
					assert.Contains(t, got.Message, "is version 3: a newer release of the CLI wrote it", "rancher %v", c.argv)
					assert.Contains(t, got.Message, "reads only version 2; run the newer release that wrote it", "rancher %v", c.argv)
				}
				if row.code == clierr.CodeValidation || newer {
					for _, word := range noRemovalWords {
						assert.NotContains(t, strings.ToLower(got.Message+" "+got.Hint), word, "rancher %v", c.argv)
					}
				}
			}
			assert.Greater(t, checked, 250, "the commands that load the directory")
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, body, string(after), "no command rewrites a file it refuses")
		})
	}

	t.Run("help and version", func(t *testing.T) {
		v.write(t, strings.ReplaceAll(refusedBodies[0].body, "SERVER", v.url))
		for _, argv := range [][]string{{"--version"}, {"auth", "status", "--help"}, {"get", "clusters", "--help"}, {"schema"}} {
			_, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
			assert.Zero(t, code, "rancher %v reads no directory: %s", argv, stderr)
		}
	})
}

// TestTheCommandsThatTakeTheirProfileFromAnArgumentRefuseAConfigFileOfAnotherVersion
// asserts that auth set-server-ca, auth delete-profile and auth status, given
// the profile prod as their argument, refuse every config.yaml the test of every command
// refuses, with the same code and exit status, before any credential read and
// any request, and leave the file as it was. The test of every command runs
// them with no argument.
func TestTheCommandsThatTakeTheirProfileFromAnArgumentRefuseAConfigFileOfAnotherVersion(t *testing.T) {
	restoreRawArgv(t)
	v := newVersionEnvironment(t)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, []byte(v.caPEM), 0o600))
	for _, row := range refusedBodies {
		t.Run(row.name, func(t *testing.T) {
			body := strings.ReplaceAll(row.body, "SERVER", v.url)
			v.write(t, body)
			v.take()
			for _, argv := range [][]string{
				{"auth", "set-server-ca", "prod", "--cacert", caFile, "-o", "json"},
				{"auth", "delete-profile", "prod", "-o", "json"},
				{"auth", "status", "prod", "-o", "json"},
			} {
				got, code, stderr := runVersioned(t, versionedCommand{name: strings.Join(argv[:2], " "), argv: argv, json: true})
				requests, ops := v.take()
				assert.Empty(t, requests, "rancher %v sent a request: %s", argv, stderr)
				assert.Empty(t, ops, "rancher %v read a credential: %s", argv, stderr)
				assert.Equal(t, row.code, got.Code, "rancher %v: %s", argv, stderr)
				assert.Equal(t, row.exit, code, "rancher %v", argv)
			}
			after, err := os.ReadFile(config.FilePath(v.dir))
			require.NoError(t, err)
			assert.Equal(t, body, string(after), "no command rewrites a file it refuses")
		})
	}
}

// assertVersionDetails asserts CONFIG_VERSION's details: the path of the file,
// the version found (a present null for none) and the version this build
// writes.
func assertVersionDetails(t *testing.T, d *versionDetails, path string, found *int64) {
	t.Helper()
	if assert.NotNil(t, d.File, "details carry file") {
		assert.Equal(t, path, *d.File)
	}
	assert.True(t, d.keys["foundVersion"], "foundVersion is present, null when the file has none")
	if found == nil {
		assert.Equal(t, "null", string(d.Found))
	} else {
		var got int64
		require.NoError(t, json.Unmarshal(d.Found, &got))
		assert.Equal(t, *found, got)
	}
	if assert.NotNil(t, d.Expected, "details carry expectedVersion") {
		assert.Equal(t, int64(config.ConfigVersion), *d.Expected)
	}
}

// nullBodies are config.yaml files whose YAML document decodes to null.
var nullBodies = []struct{ name, body string }{
	{"no bytes", ""},
	{"whitespace only", "  \n\n    \n"},
	{"a comment only", "# written by hand\n"},
	{"null", "null\n"},
}

// TestEveryCommandRunsAsOnABareInstallWithAConfigFileOfNoYAMLContent asserts,
// for every command of the manifest, that a config.yaml whose document
// decodes to null gives the run the exit status and the error code it has in
// a directory with no config.yaml, and that a command that writes config.yaml
// there writes version 2.
func TestEveryCommandRunsAsOnABareInstallWithAConfigFileOfNoYAMLContent(t *testing.T) {
	restoreRawArgv(t)
	v := newVersionEnvironment(t)
	commands := versionedCommands(t)
	roots := wiredRoots(t)
	type outcome struct {
		exit int
		code string
	}
	run := func(t *testing.T, c versionedCommand, body *string) outcome {
		t.Helper()
		v.use(t, t.TempDir())
		if body != nil {
			v.write(t, *body)
		}
		got, code, _ := runVersionedOn(t, roots(), c)
		requests, _ := v.take()
		assert.Empty(t, requests, "rancher %v names no server", c.argv)
		after, err := os.ReadFile(config.FilePath(v.dir))
		switch {
		case os.IsNotExist(err):
		case assert.NoError(t, err) && (body == nil || string(after) != *body):
			dv, derr := config.ReadDocumentVersion(after)
			require.NoError(t, derr)
			assert.True(t, dv.Present && !dv.NotInteger && dv.Version == config.ConfigVersion,
				"rancher %v wrote config.yaml without version 2: %q", c.argv, after)
		}
		return outcome{code, got.Code}
	}
	bare := map[string]outcome{}
	for _, c := range commands {
		bare[c.name] = run(t, c, nil)
	}
	for _, row := range nullBodies {
		t.Run(row.name, func(t *testing.T) {
			for _, c := range commands {
				assert.Equal(t, bare[c.name], run(t, c, &row.body), "rancher %v", c.argv)
			}
		})
	}
}

// TestAConfigFileOfAnotherVersionIsRefusedWithTheRemedyOfItsDirection
// asserts, through commands that read config.yaml, the refusal of each
// version this build does not read: for a file with no version or an earlier
// version, CONFIG_VERSION at exit 15 whose details name the file and both
// versions and whose message gives the steps that start the directory again
// (log out with the earlier version, remove the directory, log in again);
// for a newer version, also one whose body this build cannot decode, the
// same code whose message names both versions and the newer build and says
// nothing of removing the directory or logging out; for a version whose
// value is not an integer (null, a string, a float, a boolean, a list, a
// mapping), VALIDATION at exit 2 in the form of a parse error that names the
// integer 2 and says nothing of removing the file or logging out.
func TestAConfigFileOfAnotherVersionIsRefusedWithTheRemedyOfItsDirection(t *testing.T) {
	restoreRawArgv(t)
	v := newVersionEnvironment(t)
	byName := map[string]versionedCommand{}
	for _, c := range versionedCommands(t) {
		byName[c.name] = c
	}
	commands := []versionedCommand{byName["auth status"], byName["get cluster"], byName["config status"], byName["auth logout"]}
	for _, c := range commands {
		require.True(t, c.json, "%s prints JSON", c.name)
	}
	path := config.FilePath(v.dir)
	profiles := "defaultProfile: prod\nprofiles:\n  prod:\n    url: " + v.url + "\n"
	rows := []struct {
		name  string
		body  string
		code  string
		found *int64
		newer bool
	}{
		{"no version", profiles, clierr.CodeConfigVersion, nil, false},
		{"version 0", "version: 0\n" + profiles, clierr.CodeConfigVersion, new(int64(0)), false},
		{"version 1", "version: 1\n" + profiles, clierr.CodeConfigVersion, new(int64(1)), false},
		{"version 3", "version: 3\n" + profiles, clierr.CodeConfigVersion, new(int64(3)), true},
		{"version 3 with a body this build cannot decode", "version: 3\nprofiles: [a, b]\ndefaultProfile: {x: 1}\n", clierr.CodeConfigVersion, new(int64(3)), true},
		{"version: (null)", "version:\n" + profiles, clierr.CodeValidation, nil, false},
		{"version: \"2\"", "version: \"2\"\n" + profiles, clierr.CodeValidation, nil, false},
		{"version: 2.0", "version: 2.0\n" + profiles, clierr.CodeValidation, nil, false},
		{"version: true", "version: true\n" + profiles, clierr.CodeValidation, nil, false},
		{"version: [2]", "version: [2]\n" + profiles, clierr.CodeValidation, nil, false},
		{"version: {v: 2}", "version: {v: 2}\n" + profiles, clierr.CodeValidation, nil, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			v.write(t, row.body)
			v.take()
			for _, c := range commands {
				got, code, stderr := runVersioned(t, c)
				requests, ops := v.take()
				assert.Empty(t, requests, "rancher %v", c.argv)
				assert.Empty(t, ops, "rancher %v", c.argv)
				require.Equal(t, row.code, got.Code, "rancher %v: %s", c.argv, stderr)
				text := strings.ToLower(clierr.RemedyOpenersToWord(got.Message) + " " + got.Hint)
				if row.code == clierr.CodeValidation {
					assert.Equal(t, 2, code)
					assert.Nil(t, got.Details)
					assert.True(t, strings.HasPrefix(got.Message, "parsing "+path+": "), got.Message)
					assert.Contains(t, got.Message, "version must be the integer 2")
					for _, word := range noRemovalWords {
						assert.NotContains(t, text, word, "rancher %v", c.argv)
					}
					continue
				}
				assert.Equal(t, 15, code)
				require.NotNil(t, got.Details, "rancher %v: %s", c.argv, stderr)
				assertVersionDetails(t, got.Details, path, row.found)
				assert.Contains(t, got.Message, path)
				if row.newer {
					assert.Contains(t, got.Message, "is version 3")
					assert.Contains(t, got.Message, "reads only version 2")
					assert.Contains(t, got.Message, "run the newer release that wrote it")
					for _, word := range noRemovalWords {
						assert.NotContains(t, text, word, "rancher %v: a newer version's file is never removed", c.argv)
					}
					continue
				}
				assert.Contains(t, got.Message, "an earlier release of the CLI wrote it")
				assert.Contains(t, text, "auth logout --all")
				assert.Contains(t, got.Message, "remove the directory")
				assert.Contains(t, got.Message, filepath.Base(v.dir))
				assert.NotContains(t, got.Message, "newer")
			}
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, row.body, string(after))
		})
	}
}

// TestTheSchemaSaysHowToCompareTheVersionsOfConfigVersion asserts that the
// manifest's text of CONFIG_VERSION names the three details fields and says
// how an agent compares the two integers: no version or a lower one is an
// earlier version's file, a higher one a newer version's.
func TestTheSchemaSaysHowToCompareTheVersionsOfConfigVersion(t *testing.T) {
	t.Parallel()
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	i := slices.IndexFunc(m.ErrorCodes, func(c clierr.CodeInfo) bool { return c.Code == clierr.CodeConfigVersion })
	require.GreaterOrEqual(t, i, 0, "the manifest lists CONFIG_VERSION")
	code := m.ErrorCodes[i]
	assert.Equal(t, 15, code.Exit)
	for _, want := range []string{"(file)", "(foundVersion, null when it has none)", "(expectedVersion)",
		"both integers", "a file with no version number or a lower one was written by an earlier release", "a higher one was written by a newer release"} {
		assert.Contains(t, code.Desc, want)
	}
}

// TestTheSkillsErrorsTopicExplainsConfigVersion asserts that the skill's
// errors topic has a CONFIG_VERSION bullet: exit 15, what to do for an
// earlier and for a newer version's file, and never to remove a directory a
// newer version wrote.
func TestTheSkillsErrorsTopicExplainsConfigVersion(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(docPath(t, filepath.Join("skills", "rancher", "references", "errors.md")))
	require.NoError(t, err)
	var bullet string
	for b := range bytes.SplitSeq(raw, []byte("\n- ")) {
		if bytes.HasPrefix(b, []byte("`CONFIG_VERSION`")) {
			bullet = strings.Join(strings.Fields(string(b)), " ")
		}
	}
	require.NotEmpty(t, bullet, "errors.md has a bullet that starts with `CONFIG_VERSION`")
	for _, want := range []string{"exit `15`", "earlier release", "newer release", "never remove"} {
		assert.Contains(t, bullet, want)
	}
}
