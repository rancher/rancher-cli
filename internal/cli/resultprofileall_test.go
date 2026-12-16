package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// profileFormKeys are the keys of the profile object in each form.
var profileFormKeys = map[output.ProfileForm][]string{
	output.ProfileFull:     {"chosenBy", "credential", "name", "url", "user"},
	output.ProfileShort:    {"credential", "name"},
	output.ProfileNameOnly: {"chosenBy", "name"},
}

// profileObjectUnchecked are the commands whose run in
// TestEveryCommandCarriesTheProfileObjectInItsForm writes no envelope to read
// the object from, each with the reason. The test fails when one of them
// writes an envelope.
var profileObjectUnchecked = map[string]string{
	"completion":        "writes a completion script, never an envelope",
	"create kubeconfig": "writes a kubeconfig, never an envelope, and refuses -o json",
	"kubeconfig":        "writes a kubeconfig, never an envelope, and refuses -o json; its error is asserted in its own row",
}

// profileObjectPluginCommands are the exec plugin's commands: they write an
// ExecCredential for kubectl, and an envelope only for an error, which
// carries no profile object.
var profileObjectPluginCommands = map[string]bool{"auth get-token": true, "token": true}

// profileObjectArgs are the arguments a command that takes a profile name is
// run with: the profile of the directory, where the command requires one (a
// set-default-profile with no name names no profile and carries no object).
var profileObjectArgs = map[string][]string{
	"auth delete-profile":      {"alice"},
	"auth set-default-profile": {"alice"},
	"auth set-server-ca":       {"alice"},
}

// envelopeObject decodes the envelope a run wrote, stdout for a success and
// stderr for an error; ok is false when it wrote none.
func envelopeObject(stdout, stderr string, code int) (map[string]any, bool) {
	doc := stdout
	if code != 0 {
		doc = stderr
	}
	var env map[string]any
	if json.Unmarshal([]byte(doc), &env) != nil || env["apiVersion"] != output.APIVersion {
		return nil, false
	}
	return env, true
}

// assertProfileObject asserts that env carries the profile object under key
// in form, or no object when ok is false, and that the other key of the
// envelope's top level and its data hold none.
func assertProfileObject(t *testing.T, env map[string]any, key string, form output.ProfileForm, ok bool, msg string) {
	t.Helper()
	for _, k := range []string{"profile", "pluginLogin"} {
		if !ok || k != key {
			assert.NotContains(t, env, k, "%s", msg)
		}
		if data, isMap := env["data"].(map[string]any); isMap {
			_, holds := data[k].(map[string]any)
			assert.False(t, holds, "the data holds a profile object: %s", msg)
		}
	}
	if !ok {
		return
	}
	obj, isMap := env[key].(map[string]any)
	if !assert.True(t, isMap, "the envelope carries %s: %s", key, msg) {
		return
	}
	assert.Equal(t, profileFormKeys[form], slices.Sorted(maps.Keys(obj)), "the keys of the object: %s", msg)
}

// TestEveryCommandCarriesTheProfileObjectInItsForm asserts, for every command
// of the manifest run through the root with -o json and its required flags,
// in a directory whose default profile alice has a stored login at a server
// that answers every request with HTTP 500, the profile object its envelope
// carries: a command that acts with a profile carries it in the form of its
// result on a success, and in the full form on an error (the name-only form
// for the commands whose results carry that form); every other command
// carries none. A command that writes no envelope is listed in
// profileObjectUnchecked.
func TestEveryCommandCarriesTheProfileObjectInItsForm(t *testing.T) {
	restoreRawArgv(t)
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	byName := map[string]runtime.SchemaCommand{}
	for _, c := range wr.reg.Schema("v-test", config.MinRancherVersion).Commands {
		byName[c.Name] = c
	}
	newRoot := func() *Command { return wr.root("v-test") }
	counts := map[string]int{}
	unchecked := map[string]bool{}
	for _, c := range profileCommands(t) {
		t.Run(c.name, func(t *testing.T) {
			label, listed := carriesTheObjectInItsForm(t, newRoot, c, byName[c.name])
			if listed {
				unchecked[c.name] = true
			}
			counts[label]++
		})
	}
	for name := range profileObjectUnchecked {
		assert.True(t, unchecked[name], "%s is listed in profileObjectUnchecked and is no command: remove it", name)
	}
	t.Logf("envelopes by form: %v", counts)
}

// carriesTheObjectInItsForm is one command of
// TestEveryCommandCarriesTheProfileObjectInItsForm, in a directory of its
// own, run on roots newRoot builds. It returns the form and outcome it saw,
// and whether the command is listed in profileObjectUnchecked.
func carriesTheObjectInItsForm(t *testing.T, newRoot func() *Command, c profileCommand, sc runtime.SchemaCommand) (string, bool) {
	t.Helper()
	f := newObjectFixture(t, objectFileStore, costProfileConfig)
	f.srv.mu.Lock()
	f.srv.failAll = true
	f.srv.mu.Unlock()
	jsonWords := []string{"-o", "json"}
	if !(runtime.OutputPolicy{AllowedFormats: sc.OutputPolicy}).Allows("json") {
		jsonWords = nil
	}
	var extra []string
	var argv []string
	var stdout, stderr string
	var code int
	for range len(noDefaultRetries) + 1 {
		argv = slices.Concat(c.words, profileObjectArgs[c.name], requiredFlagWords(sc), extra, jsonWords)
		stdout, stderr, code = runCaptured(t, newRoot(), argv)
		env, _ := envelopeObject(stdout, stderr, code)
		msg := errorMessageOf(env)
		retry := slices.IndexFunc(noDefaultRetries, func(r struct {
			prefix string
			words  []string
		}) bool {
			return strings.HasPrefix(msg, r.prefix) && !slices.Contains(extra, r.words[0])
		})
		if retry < 0 {
			break
		}
		extra = append(extra, noDefaultRetries[retry].words...)
	}
	env, wrote := envelopeObject(stdout, stderr, code)
	line := "rancher " + strings.Join(argv, " ") + ": " + stdout + stderr
	if reason, listed := profileObjectUnchecked[c.name]; listed {
		assert.False(t, wrote, "%s is listed (%s) and wrote an envelope: %s", c.name, reason, line)
		return "unchecked", true
	}
	if profileObjectPluginCommands[c.name] && !wrote {
		return "exec credential", false
	}
	if !assert.True(t, wrote, "%s wrote no envelope: %s", c.name, line) {
		return "no envelope", false
	}
	if (runtime.OutputPolicy{AllowedFormats: sc.OutputPolicy}).Allows("template") {
		words := slices.Concat(c.words, profileObjectArgs[c.name], requiredFlagWords(sc), extra, []string{"-o", "template={{.}}"})
		tout, terr, _ := runCaptured(t, newRoot(), words)
		assertNoProfileObjectInTemplate(t, tout, terr, fmt.Sprintf("rancher %v", words))
	}
	form, ok := profileResultForm(c.desc)
	if ok && code != 0 && form != output.ProfileNameOnly {
		form = output.ProfileFull
	}
	assertProfileObject(t, env, "profile", form, ok, line)
	label := "none"
	if ok {
		label = map[output.ProfileForm]string{output.ProfileFull: "full", output.ProfileShort: "short", output.ProfileNameOnly: "name-only"}[form]
	}
	if code == 0 {
		return label + " result", false
	}
	return label + " error", false
}

// assertNoProfileObjectInTemplate asserts that the output of the template
// {{.}}, which prints the whole view as Go prints a decoded JSON value, holds
// no profile object in any form: no key chosenBy (the full and name-only
// forms) and no credential object of a source (the full and short forms).
// An error under a template format is text, which holds neither either.
func assertNoProfileObjectInTemplate(t *testing.T, stdout, stderr, line string) {
	t.Helper()
	for _, mark := range []string{"chosenBy", "credential:map[source:"} {
		assert.NotContains(t, stdout+stderr, mark, "a whole-view template carries no profile object: %s: %s%s", line, stdout, stderr)
	}
}

// errorMessageOf is the message of the error envelope env, empty for any
// other.
func errorMessageOf(env map[string]any) string {
	data, _ := env["data"].(map[string]any)
	e, _ := data["error"].(map[string]any)
	m, _ := e["message"].(string)
	return m
}

// TestAuthLoginCarriesTheObjectOnlyForATypedName asserts that auth login
// --url with no name typed and no --profile, whose profile takes the host
// name, carries no profile object on an error, and that with a typed name it
// carries the name-only object.
func TestAuthLoginCarriesTheObjectOnlyForATypedName(t *testing.T) {
	restoreRawArgv(t)
	f := newObjectFixture(t, objectFileStore, costProfileConfig)
	f.srv.mu.Lock()
	f.srv.failAll = true
	f.srv.mu.Unlock()
	for _, row := range []struct {
		name string
		argv []string
		ok   bool
	}{
		{"no name", []string{"auth", "login", "--url", f.srv.srv.URL, "-o", "json"}, false},
		{"a typed name", []string{"auth", "login", "carol", "--url", f.srv.srv.URL, "-o", "json"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr, code := runCaptured(t, mustBuildRoot(t), row.argv)
			env, wrote := envelopeObject(stdout, stderr, code)
			require.True(t, wrote, "%s%s", stdout, stderr)
			assertProfileObject(t, env, "profile", output.ProfileNameOnly, row.ok, stdout+stderr)
			if obj, isMap := env["profile"].(map[string]any); row.ok && isMap {
				assert.Equal(t, "carol", obj["name"])
				assert.Equal(t, "argument", obj["chosenBy"])
			}
			t.Logf("exit %d, code %s", code, errorCodeOf(env))
		})
	}
}

// errorCodeOf is the code of the error envelope env, empty for any other.
func errorCodeOf(env map[string]any) string {
	data, _ := env["data"].(map[string]any)
	e, _ := data["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

// TestTheExecCredentialIgnoresTheProfileVariable asserts that the exec
// plugin's output (stdout, stderr and exit code) is the same with and
// without RANCHER_CLI_PROFILE set, naming the profile of the exec block or
// another: the plugin carries no profile object and takes its login from the
// exec block alone. Its error envelope carries no object either.
func TestTheExecCredentialIgnoresTheProfileVariable(t *testing.T) {
	restoreRawArgv(t)
	f := newObjectFixture(t, objectFileStore, func(url string) *config.Config {
		c := costProfileConfig(url)
		c.Profiles["bob"] = config.Server{URL: url, User: config.UserByID("u-bob"), Provenance: clierr.ProvenanceUserSupplied}
		return c
	})
	for _, argv := range [][]string{
		{"auth", "get-token", "--server", f.srv.srv.URL, "--name", "alice", "--user-id", "u-alice"},
		{"token", "--server", f.srv.srv.URL, "--user", "u-alice"},
	} {
		var outputs []string
		for _, profile := range []string{"", "alice", "bob"} {
			t.Setenv(config.EnvProfile, profile)
			stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
			for _, doc := range []string{stdout, stderr} {
				var m map[string]any
				if json.Unmarshal([]byte(doc), &m) == nil {
					assert.NotContains(t, m, "profile", "%v: %s", argv, doc)
					assert.NotContains(t, m, "pluginLogin", "%v: %s", argv, doc)
				}
			}
			outputs = append(outputs, fmt.Sprintf("exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr))
		}
		assert.Equal(t, outputs[0], outputs[1], "%v: the same output with RANCHER_CLI_PROFILE naming the profile", argv)
		assert.Equal(t, outputs[0], outputs[2], "%v: the same output with RANCHER_CLI_PROFILE naming another profile", argv)
	}
}

// TestARealReadOfEachShapeCarriesTheShortObject asserts, for a read of each
// result shape (tabular and text) that succeeds against a server, that its
// envelope carries the short object: the profile's name and the credential
// source, and that a template printing the whole view holds none.
func TestARealReadOfEachShapeCarriesTheShortObject(t *testing.T) {
	restoreRawArgv(t)
	for shape, argv := range map[string][]string{
		"tabular": {"get", "cluster", "-o", "json"},
		"text":    {"inspect", "user", "u-alice", "-o", "json"},
	} {
		t.Run(shape, func(t *testing.T) {
			newObjectFixture(t, objectFileStore, costProfileConfig)
			stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
			require.Equal(t, 0, code, "%s%s", stdout, stderr)
			env, wrote := envelopeObject(stdout, stderr, code)
			require.True(t, wrote, "%s", stdout)
			assertProfileObject(t, env, "profile", output.ProfileShort, true, stdout)
			assert.Equal(t, map[string]any{"name": "alice", "credential": map[string]any{"source": "stored"}}, env["profile"])
			words := append(slices.Clone(argv[:len(argv)-2]), "-o", "template={{.}}")
			tout, terr, tcode := runCaptured(t, mustBuildRoot(t), words)
			require.Equal(t, 0, tcode, "%s%s", tout, terr)
			assertNoProfileObjectInTemplate(t, tout, terr, fmt.Sprintf("rancher %v", words))
		})
	}
}
