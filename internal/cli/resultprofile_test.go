package cli

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

const objectEnvToken = "env-id:secret"

// weirdUserID is a recorded user id with a newline, a right-to-left override
// and 300 bytes, which only a hand-edited config.yaml can hold.
var weirdUserID = "u-a\nb\u202ec" + strings.Repeat("x", 300-len("u-a\nb\u202ec"))

// objectServers are the servers of an object row: the profiles' server, a
// server no profile is at, and the server of two profiles with different CAs.
type objectServers struct {
	main, other, ca string
}

func objectRowConfig(s objectServers) *config.Config {
	user := func(id string) config.User { return config.User{Kind: config.UserKindUser, ID: id} }
	stored := clierr.ProvenanceUserSupplied
	return &config.Config{
		DefaultProfile: "alice",
		Profiles: map[string]config.Server{
			"alice":  {URL: s.main, User: config.User{Kind: config.UserKindUser, ID: "u-alice", Name: "Alice Login"}, Provenance: stored},
			"bob":    {URL: s.main, User: user("u-bob"), Provenance: stored},
			"carol":  {URL: s.main, Provenance: stored},
			"gone":   {URL: s.main, User: user("u-gone"), Provenance: stored, LoggedOutAt: "2026-01-01T00:00:00Z"},
			"never":  {URL: s.main, User: user("u-never")},
			"empty":  {URL: s.main, User: user("u-empty"), Provenance: stored},
			"weird":  {URL: s.main, User: user(weirdUserID), Provenance: stored},
			"badurl": {URL: "https://u:" + urlCanary + "@127.0.0.1:1"},
			"ca1":    {URL: s.ca, CA: "/a.pem", Provenance: stored},
			"ca2":    {URL: s.ca, CA: "/b.pem", Provenance: stored},
		},
		PluginLogins: map[string]config.Server{
			"exec-login-a": {URL: s.main, Provenance: clierr.ProvenanceExecLogin},
		},
	}
}

func fullObj(name, url string, user map[string]any, source, chosen string) map[string]any {
	m := map[string]any{"url": url, "user": nil, "credential": map[string]any{"source": source}}
	if user != nil {
		m["user"] = user
	}
	if name != "" {
		m["name"], m["chosenBy"] = name, chosen
	}
	return m
}

func userObj(id string) map[string]any { return map[string]any{"kind": "user", "id": id} }

func nameObj(name, chosen string) map[string]any {
	return map[string]any{"name": name, "chosenBy": chosen}
}

var (
	previewLine = []string{"create", "namespace", "ns1", "--cluster", "local", "--dry-run", "-o", "json"}
	readLine    = []string{"get", "cluster", "-o", "json"}
)

// objectRun is one run of an object row: its exit code, its decoded json
// envelope (stdout on success, stderr otherwise) and its raw output.
type objectRun struct {
	code           int
	env            map[string]any
	stdout, stderr string
}

func runObjectLine(t *testing.T, argv []string) objectRun {
	t.Helper()
	stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
	r := objectRun{code: code, stdout: stdout, stderr: stderr}
	doc := stdout
	if code != 0 {
		doc = stderr
	}
	format := "json"
	for i, a := range argv {
		if a == "-o" && i+1 < len(argv) {
			format = argv[i+1]
		}
	}
	b := []byte(doc)
	if format == "yaml" {
		j, err := yaml.YAMLToJSON(b)
		require.NoError(t, err, "%s", doc)
		b = j
	}
	require.NoError(t, json.Unmarshal(b, &r.env), "stdout: %s\nstderr: %s", stdout, stderr)
	return r
}

// TestTheProfileObjectSaysWhatTheRunUsed asserts the profile object of a
// run for each way to choose a profile, each credential source and each
// refusal: the name and how it was chosen follow the connection, the user is
// given only for the profile's stored login, a refused selection or
// connection gives the name and how it was chosen only, and a run that
// resolves and names no profile carries none. The object of a resolved
// profile equals what the run's connection and the reports of auth status
// and auth list-profiles say for the same record.
func TestTheProfileObjectSaysWhatTheRunUsed(t *testing.T) {
	type row struct {
		name  string
		cfg   func(*config.Config)
		store string
		bare  bool
		env   map[string]string
		argv  []string
		key   string
		want  func(s objectServers) map[string]any
		code  string
		// noReport is set for a row whose token read found no token: the
		// object then says none, not what the record says.
		noReport bool
	}
	main := func(s objectServers) string { return config.DisplayServerURL(s.main) }
	rows := []row{
		{name: "the default", argv: previewLine, key: "profile", want: func(s objectServers) map[string]any {
			return fullObj("alice", main(s), userObj("u-alice"), "stored", "default")
		}},
		{name: "by flag", argv: append([]string{"--profile", "bob"}, previewLine...), key: "profile", want: func(s objectServers) map[string]any {
			return fullObj("bob", main(s), userObj("u-bob"), "stored", "flag")
		}},
		{name: "by variable", env: map[string]string{config.EnvProfile: "bob"}, argv: previewLine, key: "profile", want: func(s objectServers) map[string]any {
			return fullObj("bob", main(s), userObj("u-bob"), "stored", "variable")
		}},
		{name: "by argument", argv: []string{"auth", "status", "bob", "-o", "json"}, key: "profile", want: func(objectServers) map[string]any {
			return map[string]any{"name": "bob", "credential": map[string]any{"source": "stored"}}
		}},
		{name: "a read", argv: readLine, key: "profile", want: func(objectServers) map[string]any {
			return map[string]any{"name": "alice", "credential": map[string]any{"source": "stored"}}
		}},
		{name: "RANCHER_CLI_TOKEN with the default", env: map[string]string{config.EnvToken: objectEnvToken}, argv: previewLine, key: "profile",
			want: func(s objectServers) map[string]any {
				return fullObj("alice", main(s), nil, "RANCHER_CLI_TOKEN", "default")
			}},
		{name: "RANCHER_CLI_URL for the default's server", env: map[string]string{config.EnvURL: "{main}"}, argv: previewLine, key: "profile",
			want: func(s objectServers) map[string]any {
				return fullObj("alice", main(s), userObj("u-alice"), "stored", "default")
			}},
		{name: "RANCHER_CLI_URL for the default's server with the token", env: map[string]string{config.EnvURL: "{main}", config.EnvToken: objectEnvToken},
			argv: previewLine, key: "profile", want: func(s objectServers) map[string]any {
				return fullObj("alice", main(s), nil, "RANCHER_CLI_TOKEN", "default")
			}},
		{name: "RANCHER_CLI_URL for another server with the token", env: map[string]string{config.EnvURL: "{other}", config.EnvToken: objectEnvToken},
			argv: previewLine, key: "profile", want: func(s objectServers) map[string]any {
				return fullObj("", config.DisplayServerURL(s.other), nil, "RANCHER_CLI_TOKEN", "")
			}},
		{name: "the URL and the token in a directory with no default", cfg: func(c *config.Config) { c.DefaultProfile = "" },
			env: map[string]string{config.EnvURL: "{other}", config.EnvToken: objectEnvToken}, argv: previewLine, key: "profile",
			want: func(s objectServers) map[string]any {
				return fullObj("", config.DisplayServerURL(s.other), nil, "RANCHER_CLI_TOKEN", "")
			}},
		{name: "the URL and the token in a bare install", bare: true,
			env: map[string]string{config.EnvURL: "{other}", config.EnvToken: objectEnvToken}, argv: previewLine, key: "profile",
			want: func(s objectServers) map[string]any {
				return fullObj("", config.DisplayServerURL(s.other), nil, "RANCHER_CLI_TOKEN", "")
			}},
		{name: "a credential helper", store: "exec:pass", argv: previewLine, key: "profile", want: func(s objectServers) map[string]any {
			m := fullObj("alice", main(s), nil, "helper", "default")
			m["credential"] = map[string]any{"source": "helper", "helper": "pass"}
			return m
		}},
		{name: "a logged-out profile", argv: append([]string{"--profile", "gone"}, previewLine...), key: "profile", code: clierr.CodeNotLoggedIn,
			want: func(s objectServers) map[string]any { return fullObj("gone", main(s), nil, "none", "flag") }},
		{name: "a logged-out profile under a credential helper", store: "exec:pass", argv: append([]string{"--profile", "gone"}, previewLine...), key: "profile",
			want: func(s objectServers) map[string]any { return fullObj("gone", main(s), nil, "none", "flag") }},
		{name: "a profile with no stored login", argv: append([]string{"--profile", "never"}, previewLine...), key: "profile", code: clierr.CodeNotLoggedIn,
			want: func(s objectServers) map[string]any { return fullObj("never", main(s), nil, "none", "flag") }},
		{name: "a stored login whose store holds no token, a change", argv: append([]string{"--profile", "empty"}, previewLine...), key: "profile",
			code: clierr.CodeNotLoggedIn, noReport: true, want: func(s objectServers) map[string]any { return fullObj("empty", main(s), nil, "none", "flag") }},
		{name: "a stored login whose store holds no token, a read", argv: append([]string{"--profile", "empty"}, readLine...), key: "profile",
			code: clierr.CodeNotLoggedIn, noReport: true, want: func(s objectServers) map[string]any { return fullObj("empty", main(s), nil, "none", "flag") }},
		{name: "a stored login whose store holds no token, auth status", argv: []string{"auth", "status", "empty", "-o", "json"}, key: "profile",
			code: clierr.CodeNotLoggedIn, noReport: true, want: func(s objectServers) map[string]any { return fullObj("empty", main(s), nil, "none", "argument") }},
		{name: "a profile with no recorded user", argv: append([]string{"--profile", "carol"}, previewLine...), key: "profile",
			want: func(s objectServers) map[string]any { return fullObj("carol", main(s), nil, "stored", "flag") }},
		{name: "an unknown name", argv: append([]string{"--profile", "nobody"}, readLine...), key: "profile", code: clierr.CodeNotFound,
			want: func(objectServers) map[string]any { return nameObj("nobody", "flag") }},
		{name: "a selection beside the token", env: map[string]string{config.EnvProfile: "bob", config.EnvToken: objectEnvToken}, argv: readLine,
			key: "profile", code: clierr.CodeValidation, want: func(objectServers) map[string]any { return nameObj("bob", "variable") }},
		{name: "a selection beside another server's URL", env: map[string]string{config.EnvURL: "{other}"}, argv: append([]string{"--profile", "bob"}, readLine...),
			key: "profile", code: clierr.CodeValidation, want: func(objectServers) map[string]any { return nameObj("bob", "flag") }},
		{name: "a refused URL", argv: append([]string{"--profile", "badurl"}, readLine...), key: "profile", code: clierr.CodeValidation,
			want: func(objectServers) map[string]any { return nameObj("badurl", "flag") }},
		{name: "a store the variable contradicts", store: "file", env: map[string]string{config.EnvCredentialStore: "keychain"}, argv: readLine,
			key: "profile", code: clierr.CodeValidation, want: func(objectServers) map[string]any { return nameObj("alice", "default") }},
		{name: "a store the variable contradicts, with the token", store: "file",
			env: map[string]string{config.EnvCredentialStore: "keychain", config.EnvToken: objectEnvToken}, argv: previewLine, key: "profile",
			want: func(s objectServers) map[string]any {
				return fullObj("alice", main(s), nil, "RANCHER_CLI_TOKEN", "default")
			}},
		{name: "two CAs at one server, by a profile's name", argv: append([]string{"--profile", "ca1"}, readLine...), key: "profile",
			code: clierr.CodeValidation, want: func(objectServers) map[string]any { return nameObj("ca1", "flag") }},
		{name: "two CAs at one server, by RANCHER_CLI_URL alone", env: map[string]string{config.EnvURL: "{ca}", config.EnvToken: objectEnvToken, config.EnvCACert: ""},
			argv: readLine, code: clierr.CodeValidation},
		{name: "two CAs at one server, by RANCHER_CLI_URL with RANCHER_CLI_CACERT", env: map[string]string{config.EnvURL: "{ca}", config.EnvToken: objectEnvToken},
			argv: previewLine, key: "profile", want: func(s objectServers) map[string]any {
				return fullObj("", config.DisplayServerURL(s.ca), nil, "RANCHER_CLI_TOKEN", "")
			}},
		{name: "two CAs at one server, by name with RANCHER_CLI_CACERT", argv: append([]string{"--profile", "ca2"}, readLine...), key: "profile",
			code: clierr.CodeValidation, want: func(objectServers) map[string]any { return nameObj("ca2", "flag") }},
		{name: "--profile beside --all", argv: []string{"--profile", "alice", "auth", "logout", "--all", "-o", "json"}, code: clierr.CodeValidation},
		{name: "--profile beside --clear", argv: []string{"--profile", "alice", "auth", "set-default-profile", "--clear", "-o", "json"}, code: clierr.CodeValidation},
		{name: "auth set-default-profile with no name and no --clear", argv: []string{"auth", "set-default-profile", "-o", "json"}, code: clierr.CodeAmbiguousSelection},
		{name: "auth set-default-profile with no name, no --clear and a selection", env: map[string]string{config.EnvProfile: "bob"},
			argv: []string{"auth", "set-default-profile", "-o", "json"}, code: clierr.CodeAmbiguousSelection},
		{name: "--profile that differs from the name argument", argv: []string{"--profile", "alice", "auth", "status", "bob", "-o", "json"}, code: clierr.CodeValidation},
		{name: "auth logout of a kubectl login", argv: []string{"auth", "logout", "exec-login-a", "-o", "json"}, key: "pluginLogin",
			want: func(objectServers) map[string]any { return nameObj("exec-login-a", "argument") }},
		{name: "auth logout of a profile", argv: []string{"auth", "logout", "bob", "-o", "json"}, key: "profile",
			want: func(objectServers) map[string]any { return nameObj("bob", "argument") }},
		{name: "auth logout of the default under another server's RANCHER_CLI_URL", env: map[string]string{config.EnvURL: "{other}"},
			argv: []string{"auth", "logout", "-o", "json"}, key: "profile",
			want: func(objectServers) map[string]any { return nameObj("alice", "default") }},
		{name: "auth login of the default under another server's RANCHER_CLI_URL", env: map[string]string{config.EnvURL: "{other}"},
			argv: []string{"auth", "login", "-o", "json"}, key: "profile",
			want: func(objectServers) map[string]any { return nameObj("alice", "default") }},
		{name: "auth logout of the default under a refused RANCHER_CLI_URL", env: map[string]string{config.EnvURL: "https://u:" + urlCanary + "@127.0.0.1:1"},
			argv: []string{"auth", "logout", "-o", "json"}, key: "profile",
			want: func(objectServers) map[string]any { return nameObj("alice", "default") }},
		{name: "auth logout of the default under RANCHER_CLI_URL for the server of two CAs",
			env:  map[string]string{config.EnvURL: "{ca}", config.EnvToken: objectEnvToken, config.EnvCACert: ""},
			argv: []string{"auth", "logout", "-o", "json"}, key: "profile",
			want: func(objectServers) map[string]any { return nameObj("alice", "default") }},
		{name: "no default profile", cfg: func(c *config.Config) { c.DefaultProfile = "" }, argv: previewLine, code: clierr.CodeNoDefaultProfile},
		{name: "no profile", cfg: func(c *config.Config) { c.DefaultProfile, c.Profiles, c.PluginLogins = "", nil, nil }, argv: previewLine, code: clierr.CodeNotLoggedIn},
		{name: "a missing config", bare: true, argv: previewLine, code: clierr.CodeNotLoggedIn},
		{name: "a name with a control character and the removal mark", argv: append([]string{"--profile", "a\x07b" + clierr.RemovalMark}, readLine...),
			key: "profile", code: clierr.CodeNotFound, want: func(objectServers) map[string]any { return nameObj("a\x07b", "flag") }},
		{name: "a recorded user id with a newline, an override and 300 bytes", argv: append([]string{"--profile", "weird"}, previewLine...), key: "profile",
			want: func(s objectServers) map[string]any {
				return fullObj("weird", main(s), userObj(weirdUserID), "stored", "flag")
			}},
		{name: "the same in yaml", argv: []string{"--profile", "weird", "create", "namespace", "ns1", "--cluster", "local", "--dry-run", "-o", "yaml"}, key: "profile",
			want: func(s objectServers) map[string]any {
				return fullObj("weird", main(s), userObj(weirdUserID), "stored", "flag")
			}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			var s objectServers
			store := r.store
			if store == "" {
				store = objectFileStore
			}
			f := newObjectFixture(t, store, func(url string) *config.Config {
				s.main = url
				s.other = newObjectServer(t, map[string]string{objectEnvToken: "u-env"}).srv.URL
				s.ca = newObjectServer(t, map[string]string{objectEnvToken: "u-env"}).srv.URL
				c := objectRowConfig(s)
				if r.cfg != nil {
					r.cfg(c)
				}
				return c
			})
			f.srv.mu.Lock()
			f.srv.users[objectEnvToken] = "u-env"
			f.srv.mu.Unlock()
			if r.bare {
				require.NoError(t, os.Remove(config.FilePath(f.dir)))
			}
			for k, v := range r.env {
				v = strings.NewReplacer("{main}", s.main, "{other}", s.other, "{ca}", s.ca).Replace(v)
				t.Setenv(k, v)
			}
			run := runObjectLine(t, r.argv)
			if r.code != "" {
				errObj, _ := run.env["data"].(map[string]any)["error"].(map[string]any)
				require.NotNil(t, errObj, "an error: %s%s", run.stdout, run.stderr)
				assert.Equal(t, r.code, errObj["code"], "%s", run.stderr)
			}
			if r.key == "" {
				assert.NotContains(t, run.env, "profile", "%s%s", run.stdout, run.stderr)
				assert.NotContains(t, run.env, "pluginLogin", "%s%s", run.stdout, run.stderr)
				return
			}
			other := map[string]string{"profile": "pluginLogin", "pluginLogin": "profile"}[r.key]
			assert.NotContains(t, run.env, other)
			assert.Equal(t, r.want(s), run.env[r.key], "stdout: %s\nstderr: %s", run.stdout, run.stderr)
			if !r.noReport {
				assertObjectMatchesReports(t, f.dir, run.env[r.key])
			}
		})
	}
}

// assertObjectMatchesReports asserts that a full object with a name says
// what config.ReportUser and config.ReportCredential say for the profile's
// record under the declared store policy, or the token variable's source:
// one place decides the object and the reports of auth status and auth
// list-profiles.
func assertObjectMatchesReports(t *testing.T, dir string, v any) {
	t.Helper()
	obj, _ := v.(map[string]any)
	name, _ := obj["name"].(string)
	if _, full := obj["url"]; !full || name == "" {
		return
	}
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	s, ok := cfg.Profiles[name]
	require.True(t, ok, name)
	policy, _ := config.EffectivePolicy(cfg.CredentialStore)
	report := config.ReportCredential(s, policy)
	if os.Getenv(config.EnvToken) != "" {
		report = config.TokenCredentialReport()
	}
	assert.Equal(t, string(report.Source), obj["credential"].(map[string]any)["source"])
	if u := config.ReportUser(s); u != nil && report.Source == config.CredentialStored {
		assert.Equal(t, userObj(u.ID), obj["user"])
	} else {
		assert.Nil(t, obj["user"])
	}
}

// TestNoTextOutputHoldsTheRecordedUserIDUnescaped asserts that a run whose
// profile records a user id with a newline and a right-to-left override
// writes it in no text output as it is.
func TestNoTextOutputHoldsTheRecordedUserIDUnescaped(t *testing.T) {
	newObjectFixture(t, objectFileStore, func(url string) *config.Config {
		return objectRowConfig(objectServers{main: url, other: url, ca: url})
	})
	for _, argv := range [][]string{
		{"--profile", "weird", "create", "namespace", "ns1", "--cluster", "local", "--dry-run"},
		{"--profile", "weird", "get", "cluster"},
		{"auth", "status", "weird"},
	} {
		stdout, stderr, _ := runCaptured(t, mustBuildRoot(t), argv)
		assert.NotContains(t, stdout+stderr, weirdUserID, "%v", argv)
		assert.NotContains(t, stdout+stderr, "\u202e", "%v", argv)
	}
}

// TestTheProfileObjectNeverPrintsAURLCanary asserts that a server URL with a
// password, in RANCHER_CLI_URL or in a profile, appears in no json or yaml
// output of the run that refuses it.
func TestTheProfileObjectNeverPrintsAURLCanary(t *testing.T) {
	// The rows are named by number: a test's directory is named after it,
	// and the canary would be in every remedy that names the directory.
	for i, form := range []string{canaryURL, canaryURLMisread, canaryURLRawAt, canaryURLBadPort, canaryURLNoHost} {
		for _, format := range []string{"json", "yaml"} {
			t.Run(format+"/"+strconv.Itoa(i), func(t *testing.T) {
				var host string
				newObjectFixture(t, objectFileStore, func(url string) *config.Config {
					host = strings.TrimPrefix(url, "https://")
					c := objectRowConfig(objectServers{main: url, other: url, ca: url})
					c.Profiles["canary"] = config.Server{URL: strings.ReplaceAll(form, "{host}", host)}
					return c
				})
				for _, line := range [][]string{
					{"--profile", "canary", "get", "cluster", "-o", format},
				} {
					stdout, stderr, _ := runCaptured(t, mustBuildRoot(t), line)
					out := stdout + stderr
					assert.NotContains(t, out, urlCanary)
					assert.NotContains(t, out, strings.ToLower(urlCanary))
				}
				t.Setenv(config.EnvToken, objectEnvToken)
				t.Setenv(config.EnvURL, strings.ReplaceAll(form, "{host}", host))
				stdout, stderr, _ := runCaptured(t, mustBuildRoot(t), []string{"get", "cluster", "-o", format})
				out := stdout + stderr
				assert.NotContains(t, out, urlCanary)
				assert.NotContains(t, out, strings.ToLower(urlCanary))
			})
		}
	}
}
