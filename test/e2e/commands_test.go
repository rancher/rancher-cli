//go:build e2e

// The testscript command functions (every cmd* func taking a
// *testscript.TestScript) are deliberately plain-stdlib: their fatal
// checks run on *testscript.TestScript, which does not satisfy testify's
// TestingT (no Errorf), so conversion would be a type error, not a style
// choice. The *testing.T unit tests below them use testify like the rest
// of the suite.
package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	clirt "github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/secret"
	"github.com/rancher/rancher-cli/internal/token"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/zalando/go-keyring"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

// jsonDocument returns doc from the first line that opens a JSON object or
// array, or doc itself when it already starts with one or has none. A command
// run under a pty writes its prompts to stderr before the JSON envelope, and
// gjson does not skip text before the first value. When both an object and an
// array open a line, the earlier one wins.
func jsonDocument(doc string) string {
	if t := strings.TrimLeft(doc, " \t\r\n"); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		return doc
	}
	start := -1
	for _, open := range []string{"\n{", "\n["} {
		if i := strings.Index(doc, open); i >= 0 && (start < 0 || i < start) {
			start = i
		}
	}
	if start < 0 {
		return doc
	}
	return doc[start+1:]
}

// cmdJSONQuery asserts a gjson path inside a JSON (or, with -yaml, YAML)
// document equals the expected value: jsonquery [-yaml] <file> <path> <want>.
func cmdJSONQuery(ts *testscript.TestScript, neg bool, args []string) {
	asYAML := false
	if len(args) > 0 && args[0] == "-yaml" {
		asYAML = true
		args = args[1:]
	}
	if len(args) != 3 {
		ts.Fatalf("usage: jsonquery [-yaml] <file> <gjson-path> <expected>")
	}
	file, path, want := args[0], args[1], args[2]

	doc := ts.ReadFile(file)
	if asYAML {
		j, err := yaml.YAMLToJSON([]byte(doc))
		if err != nil {
			ts.Fatalf("jsonquery: converting %s from YAML: %v", file, err)
		}
		doc = string(j)
	}

	if !asYAML {
		doc = jsonDocument(doc)
	}

	got := gjson.Get(doc, path).String()
	if match := got == want; match == neg {
		if neg {
			ts.Fatalf("jsonquery %s %q: got %q, want anything but %q", file, path, got, want)
		}
		ts.Fatalf("jsonquery %s %q: got %q, want %q", file, path, got, want)
	}
}

// cmdJSONSame asserts that two JSON documents (YAML with -yaml) have the same
// value at each gjson path, and that every path selects a value in both:
// jsonsame [-yaml] <file> <other-file> <gjson-path>...
func cmdJSONSame(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("jsonsame does not support the ! prefix")
	}
	asYAML := false
	if len(args) > 0 && args[0] == "-yaml" {
		asYAML = true
		args = args[1:]
	}
	if len(args) < 3 {
		ts.Fatalf("usage: jsonsame [-yaml] <file> <other-file> <gjson-path>...")
	}
	docs := make([]string, 2)
	for i, name := range args[:2] {
		docs[i] = ts.ReadFile(name)
		if asYAML {
			j, err := yaml.YAMLToJSON([]byte(docs[i]))
			if err != nil {
				ts.Fatalf("jsonsame: converting %s from YAML: %v", name, err)
			}
			docs[i] = string(j)
		}
	}
	for _, path := range args[2:] {
		first, second := gjson.Get(jsonDocument(docs[0]), path), gjson.Get(jsonDocument(docs[1]), path)
		if !first.Exists() {
			ts.Fatalf("jsonsame %q: selects nothing in %s", path, args[0])
		}
		if !second.Exists() {
			ts.Fatalf("jsonsame %q: selects nothing in %s", path, args[1])
		}
		if first.Raw != second.Raw {
			ts.Fatalf("jsonsame %q: %s has %s, %s has %s", path, args[0], first.Raw, args[1], second.Raw)
		}
	}
}

// singleJSONValue returns an error unless doc decodes as exactly one JSON
// value and then ends: nothing but white space may come before or after it.
func singleJSONValue(doc string) error {
	dec := json.NewDecoder(strings.NewReader(doc))
	var v any
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("not a JSON value: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more than one JSON value, or text after it")
	}
	return nil
}

// cmdJSONValue asserts a file decodes as exactly one JSON value, then end of
// input: jsonvalue <file>.
func cmdJSONValue(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 1 {
		ts.Fatalf("usage: jsonvalue <file>")
	}
	err := singleJSONValue(ts.ReadFile(args[0]))
	if neg && err == nil {
		ts.Fatalf("jsonvalue %s: the file is one JSON value", args[0])
	}
	if !neg && err != nil {
		ts.Fatalf("jsonvalue %s: %v", args[0], err)
	}
}

// cmdWaitWatchOpen waits until the shim has seen a watch open for the object:
// waitwatchopen <name>. A scenario runs it before it changes the object a
// background wait watches, so the wait ends by an event and not by its first
// List. It fails after 30 seconds, a bound on a correct wait and never the
// wait itself.
func cmdWaitWatchOpen(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("usage: waitwatchopen <name>")
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, watches, _, _ := waitRequestCounts(args[0]); watches > 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	ts.Fatalf("waitwatchopen %s: no watch open reached the shim in 30 seconds", args[0])
}

// cmdShimWaits asserts how many Lists by name and watch opens of an object
// the shim has seen, and optionally the status of every List and of every
// watch open: shimwaits <name> <lists> <watches> [<list-status> [<watch-status>]].
func cmdShimWaits(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 3 || len(args) > 5 {
		ts.Fatalf("usage: shimwaits <name> <lists> <watches> [<list-status> [<watch-status>]]")
	}
	wantLists, err1 := strconv.Atoi(args[1])
	wantWatches, err2 := strconv.Atoi(args[2])
	if err1 != nil || err2 != nil {
		ts.Fatalf("shimwaits: <lists> and <watches> are numbers")
	}
	lists, watches, statuses, watchStatuses := waitRequestCounts(args[0])
	if lists != wantLists || watches != wantWatches {
		ts.Fatalf("shimwaits %s: the shim saw %d Lists and %d watch opens, want %d and %d", args[0], lists, watches, wantLists, wantWatches)
	}
	if len(args) >= 4 {
		for _, got := range statuses {
			if strconv.Itoa(got) != args[3] {
				ts.Fatalf("shimwaits %s: List statuses %v, want every one %s", args[0], statuses, args[3])
			}
		}
	}
	if len(args) == 5 {
		for _, got := range watchStatuses {
			if strconv.Itoa(got) != args[4] {
				ts.Fatalf("shimwaits %s: watch statuses %v, want every one %s", args[0], watchStatuses, args[4])
			}
		}
	}
}

// cmdJSONGet writes the value a gjson path selects to a file, so a later
// command can consume it: jsonget <file> <gjson-path> <output-file>. A path
// that selects nothing is a failure - a script that carries a value forward
// must never carry an empty one.
func cmdJSONGet(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("jsonget does not support the ! prefix")
	}
	if len(args) != 3 {
		ts.Fatalf("usage: jsonget <file> <gjson-path> <output-file>")
	}
	file, path, out := args[0], args[1], args[2]
	res := gjson.Get(jsonDocument(ts.ReadFile(file)), path)
	if !res.Exists() {
		ts.Fatalf("jsonget %s %q: path selects nothing", file, path)
	}
	if res.String() == "" {
		ts.Fatalf("jsonget %s %q: selected an empty value", file, path)
	}
	if err := os.WriteFile(ts.MkAbs(out), []byte(res.String()), 0o600); err != nil {
		ts.Fatalf("jsonget: writing %s: %v", out, err)
	}
}

// cmdSetenvFrom sets an environment variable for the rest of the script
// from a file's content, trimmed: setenvfrom <NAME> <file>.
func cmdSetenvFrom(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("setenvfrom does not support the ! prefix")
	}
	if len(args) != 2 {
		ts.Fatalf("usage: setenvfrom <NAME> <file>")
	}
	value := strings.TrimSpace(ts.ReadFile(args[1]))
	if value == "" {
		ts.Fatalf("setenvfrom %s: %s is empty", args[0], args[1])
	}
	ts.Setenv(args[0], value)
}

// recordingT records what a testscript run logs and whether it failed,
// standing in for the *testing.T a script would otherwise fail. A command's
// own failure path can only be exercised through a running script -
// *testscript.TestScript has no exported constructor.
type recordingT struct {
	mu     sync.Mutex
	log    strings.Builder
	failed bool
}

func (r *recordingT) Skip(args ...any) {
	r.Log(args...)
	runtime.Goexit()
}

func (r *recordingT) Fatal(args ...any) {
	r.Log(args...)
	r.FailNow()
}

func (r *recordingT) Parallel() {}

func (r *recordingT) Log(args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprintln(&r.log, args...)
}

func (r *recordingT) FailNow() {
	r.mu.Lock()
	r.failed = true
	r.mu.Unlock()
	runtime.Goexit()
}

func (r *recordingT) Verbose() bool { return false }

// Run executes f on its own goroutine so the runtime.Goexit a failure ends
// with unwinds that goroutine instead of the test's.
func (r *recordingT) Run(name string, f func(testscript.T)) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(r)
	}()
	<-done
}

func (r *recordingT) result() (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.log.String(), r.failed
}

// runInlineScript runs script through testscript with only the commands
// under test registered, and reports its log and whether it failed.
func runInlineScript(t *testing.T, script string) (string, bool) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "case.txtar"), []byte(script), 0o600))
	rec := &recordingT{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		testscript.RunT(rec, testscript.Params{
			Dir: dir,
			Cmds: map[string]func(*testscript.TestScript, bool, []string){
				"jsonget":          cmdJSONGet,
				"jsonsame":         cmdJSONSame,
				"setenvfrom":       cmdSetenvFrom,
				"waitobj":          cmdWaitObj,
				"seedkubectllogin": cmdSeedKubectlLogin,
				"seedprofilelogin": cmdSeedProfileLogin,
				"seedlegacytoken":  cmdSeedLegacyToken,
			},
		})
	}()
	<-done
	return rec.result()
}

// TestJSONGetWritesSelectedValue asserts that the selected value reaches the
// output file with no trailing newline, so a later setenvfrom carries it
// verbatim.
func TestJSONGetWritesSelectedValue(t *testing.T) {
	t.Parallel()
	log, failed := runInlineScript(t, `jsonget doc.json 'data.#(spec.description%"*[op:abc]*").metadata.name' out.txt
grep '\Afac-token-2\z' out.txt

-- doc.json --
{"data":[{"metadata":{"name":"fac-token-1"},"spec":{"description":"login [op:zzz]"}},{"metadata":{"name":"fac-token-2"},"spec":{"description":"login [op:abc]"}}]}
`)
	assert.False(t, failed, log)
}

// TestJSONGetFailures asserts the three ways the command refuses to carry a
// value forward.
func TestJSONGetFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{
			name: "wrong arity",
			script: `jsonget doc.json data.name

-- doc.json --
{"data":{"name":"x"}}
`,
			want: "usage: jsonget <file> <gjson-path> <output-file>",
		},
		{
			name: "path selects nothing",
			script: `jsonget doc.json data.missing out.txt

-- doc.json --
{"data":{"name":"x"}}
`,
			want: "path selects nothing",
		},
		{
			name: "empty value",
			script: `jsonget doc.json data.name out.txt

-- doc.json --
{"data":{"name":""}}
`,
			want: "selected an empty value",
		},
		{
			name: "negated",
			script: `! jsonget doc.json data.name out.txt

-- doc.json --
{"data":{"name":"x"}}
`,
			want: "jsonget does not support the ! prefix",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, failed := runInlineScript(t, tc.script)
			assert.True(t, failed, log)
			assert.Contains(t, log, tc.want)
		})
	}
}

// TestSeedKubectlLoginRefusals asserts that the command refuses a call with
// the ! prefix and a call with any argument, before it signs in or reads the
// environment. A ! line fails instead of passing without asserting anything.
func TestSeedKubectlLoginRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{name: "negated", script: "! seedkubectllogin\n", want: "seedkubectllogin does not support the ! prefix"},
		{name: "with arguments", script: "seedkubectllogin e2e-user e2e-pass\n", want: "usage: seedkubectllogin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, failed := runInlineScript(t, tc.script)
			assert.True(t, failed, log)
			assert.Contains(t, log, tc.want)
		})
	}
}

// TestSeedProfileLoginRefusals asserts that the command refuses these calls
// before it signs in or reads the rest of the environment: a call with the !
// prefix, with no name, with two names, with an unknown option, and with a
// credential store other than file. A ! line fails instead of passing without
// asserting anything.
func TestSeedProfileLoginRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{name: "negated", script: "! seedprofilelogin one\n", want: "seedprofilelogin does not support the ! prefix"},
		{name: "without a name", script: "seedprofilelogin\n", want: "usage: seedprofilelogin [-default] <name>"},
		{name: "default without a name", script: "seedprofilelogin -default\n", want: "usage: seedprofilelogin [-default] <name>"},
		{name: "with two names", script: "seedprofilelogin one two\n", want: "usage: seedprofilelogin [-default] <name>"},
		{name: "with an unknown option", script: "seedprofilelogin -other one\n", want: "usage: seedprofilelogin [-default] <name>"},
		{name: "keychain store", script: "env RANCHER_CLI_CREDENTIAL_STORE=keychain\nseedprofilelogin one\n", want: "RANCHER_CLI_CREDENTIAL_STORE is \"keychain\", want file"},
		{name: "store not set", script: "seedprofilelogin one\n", want: "RANCHER_CLI_CREDENTIAL_STORE is \"\", want file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, failed := runInlineScript(t, tc.script)
			assert.True(t, failed, log)
			assert.Contains(t, log, tc.want)
		})
	}
}

// TestSeedLegacyTokenRefusals asserts that the command refuses these calls
// before it signs in or reads the rest of the environment: a call with the !
// prefix, with any argument, and with a credential store other than file. A !
// line fails instead of passing without asserting anything.
func TestSeedLegacyTokenRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{name: "negated", script: "! seedlegacytoken\n", want: "seedlegacytoken does not support the ! prefix"},
		{name: "with arguments", script: "seedlegacytoken testcluster\n", want: "usage: seedlegacytoken"},
		{name: "keychain store", script: "env RANCHER_CLI_CREDENTIAL_STORE=keychain\nseedlegacytoken\n", want: "RANCHER_CLI_CREDENTIAL_STORE is \"keychain\", want file"},
		{name: "store not set", script: "seedlegacytoken\n", want: "RANCHER_CLI_CREDENTIAL_STORE is \"\", want file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, failed := runInlineScript(t, tc.script)
			assert.True(t, failed, log)
			assert.Contains(t, log, tc.want)
		})
	}
}

// TestSeedsRefuseTheProcessCredentialStore asserts that each seed command
// stops with an error that says to unset the variable when the process that
// runs the tests has RANCHER_CLI_CREDENTIAL_STORE set to a value other than
// file, although the script's own environment says file. It does not run in
// parallel: it sets an environment variable of the process.
func TestSeedsRefuseTheProcessCredentialStore(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "keychain")
	for _, seed := range []string{"seedkubectllogin", "seedprofilelogin one", "seedlegacytoken"} {
		t.Run(seed, func(t *testing.T) {
			log, failed := runInlineScript(t, "env RANCHER_CLI_CREDENTIAL_STORE=file\n"+seed+"\n")
			assert.True(t, failed, log)
			assert.Contains(t, log, "RANCHER_CLI_CREDENTIAL_STORE is \"keychain\" in the environment of the process that runs the tests; it must be unset or file")
		})
	}
}

// TestJSONSame asserts that jsonsame passes when every path has the same value
// in both documents. It asserts that jsonsame fails when a value differs, when
// a path selects nothing in either document, with the ! prefix and without
// enough arguments.
func TestJSONSame(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{
			name:   "the same values",
			script: "jsonsame a.json b.json data.name data.list\n" + sameDocs,
		},
		{
			name:   "the same values in YAML",
			script: "jsonsame -yaml a.yaml b.yaml name list.0\n" + sameYAMLDocs,
		},
		{
			name:   "a different value",
			script: "jsonsame a.json b.json data.name data.other\n" + sameDocs,
			want:   `jsonsame "data.other": a.json has "x", b.json has "y"`,
		},
		{
			name:   "a different type",
			script: "jsonsame a.json b.json data.count\n" + sameDocs,
			want:   `jsonsame "data.count": a.json has 1, b.json has "1"`,
		},
		{
			name:   "a path missing from the first",
			script: "jsonsame a.json b.json data.onlyb\n" + sameDocs,
			want:   `jsonsame "data.onlyb": selects nothing in a.json`,
		},
		{
			name:   "a path missing from the second",
			script: "jsonsame a.json b.json data.onlya\n" + sameDocs,
			want:   `jsonsame "data.onlya": selects nothing in b.json`,
		},
		{
			name:   "a path missing from both",
			script: "jsonsame a.json b.json data.nothing\n" + sameDocs,
			want:   `jsonsame "data.nothing": selects nothing in a.json`,
		},
		{
			name:   "negated",
			script: "! jsonsame a.json b.json data.name\n" + sameDocs,
			want:   "jsonsame does not support the ! prefix",
		},
		{
			name:   "no path",
			script: "jsonsame a.json b.json\n" + sameDocs,
			want:   "usage: jsonsame [-yaml] <file> <other-file> <gjson-path>...",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, failed := runInlineScript(t, tc.script)
			assert.Equal(t, tc.want != "", failed, log)
			if tc.want != "" {
				assert.Contains(t, log, tc.want)
			}
		})
	}
}

const sameDocs = `
-- a.json --
{"data":{"name":"n","list":[1,2],"other":"x","count":1,"onlya":true}}
-- b.json --
{"data":{"name":"n","list":[1,2],"other":"y","count":"1","onlyb":true}}
`

const sameYAMLDocs = `
-- a.yaml --
name: n
list:
  - 1
-- b.yaml --
list: [1]
name: n
`

// TestSetenvFromSetsTrimmedValue asserts the round trip the recovery scenario
// depends on: what jsonget wrote is what later lines expand.
func TestSetenvFromSetsTrimmedValue(t *testing.T) {
	t.Parallel()
	log, failed := runInlineScript(t, `jsonget doc.json data.name value.txt
setenvfrom LEFTOVER value.txt
cp value.txt $LEFTOVER.out
exists fac-token-1.out

-- doc.json --
{"data":{"name":"fac-token-1"}}
`)
	assert.False(t, failed, log)
}

// TestSetenvFromFailures asserts that a missing argument or an empty file stops
// the script rather than setting an empty variable.
func TestSetenvFromFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{
			name: "wrong arity",
			script: `setenvfrom LEFTOVER

-- value.txt --
fac-token-1
`,
			want: "usage: setenvfrom <NAME> <file>",
		},
		{
			name: "empty file",
			script: `setenvfrom LEFTOVER value.txt

-- value.txt --
   
`,
			want: "value.txt is empty",
		},
		{
			name: "negated",
			script: `! setenvfrom LEFTOVER value.txt

-- value.txt --
fac-token-1
`,
			want: "setenvfrom does not support the ! prefix",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, failed := runInlineScript(t, tc.script)
			assert.True(t, failed, log)
			assert.Contains(t, log, tc.want)
		})
	}
}

// TestWaitObj asserts waitobj's outcomes: it returns once the object has
// the path, fails naming the path and the timeout when the path never
// appears or the object never exists, and refuses the ! prefix and a
// malformed call.
func TestWaitObj(t *testing.T) {
	t.Parallel()
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	cm := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{
			"name": "waitobj-cm", "namespace": "default",
			"annotations": map[string]any{"example.io/request": "true"},
		},
	}}
	_, err := dynCli.Resource(gvr).Namespace("default").Create(t.Context(), cm, metav1.CreateOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = dynCli.Resource(gvr).Namespace("default").Delete(context.Background(), "waitobj-cm", metav1.DeleteOptions{}) //nolint:usetesting // t.Context() is canceled before cleanups run
	})

	for _, tc := range []struct {
		name, script, want string
		fails              bool
	}{
		{name: "the path is present", script: `waitobj core/v1/configmaps default waitobj-cm 'metadata.annotations.example\.io/request'`},
		{name: "the path never appears", fails: true,
			script: `waitobj -timeout 200ms core/v1/configmaps default waitobj-cm 'metadata.annotations.example\.io/other'`,
			want:   `metadata.annotations.example\.io/other is not present after 200ms`},
		{name: "the object never exists", fails: true,
			script: `waitobj -timeout 200ms core/v1/configmaps default waitobj-missing metadata.name`,
			want:   "metadata.name is not present after 200ms"},
		{name: "the ! prefix", fails: true, script: `! waitobj core/v1/configmaps default waitobj-cm metadata.name`,
			want: "waitobj does not support the ! prefix"},
		{name: "a missing argument", fails: true, script: `waitobj core/v1/configmaps default waitobj-cm`,
			want: "usage: waitobj"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, failed := runInlineScript(t, tc.script+"\n")
			assert.Equal(t, tc.fails, failed, log)
			assert.Contains(t, log, tc.want)
		})
	}
}

// TestPollObjPath asserts pollObjPath's handling of GET errors: a transient
// error of any kind is retried until the path appears, the timeout error
// names the last error, and each GET runs under a deadline.
func TestPollObjPath(t *testing.T) {
	t.Parallel()
	withPath := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "x"}}}

	t.Run("a transient error is retried", func(t *testing.T) {
		t.Parallel()
		calls := 0
		err := pollObjPath(func(context.Context) (*unstructured.Unstructured, error) {
			calls++
			if calls < 3 {
				return nil, errors.New("connection reset")
			}
			return withPath, nil
		}, "metadata.name", 10*time.Second)
		require.NoError(t, err)
		assert.Equal(t, 3, calls)
	})

	t.Run("the timeout error names the last error", func(t *testing.T) {
		t.Parallel()
		err := pollObjPath(func(context.Context) (*unstructured.Unstructured, error) {
			return nil, errors.New("connection reset")
		}, "metadata.name", 100*time.Millisecond)
		require.ErrorContains(t, err, "metadata.name is not present after 100ms")
		assert.ErrorContains(t, err, "last error: connection reset")
	})

	t.Run("each GET runs under a deadline", func(t *testing.T) {
		t.Parallel()
		start := time.Now()
		var deadlines []time.Time
		err := pollObjPath(func(ctx context.Context) (*unstructured.Unstructured, error) {
			d, ok := ctx.Deadline()
			require.True(t, ok, "a GET without a deadline can outlive the timeout")
			deadlines = append(deadlines, d)
			return nil, errors.New("slow")
		}, "metadata.name", 100*time.Millisecond)
		require.Error(t, err)
		require.NotEmpty(t, deadlines)
		for _, d := range deadlines {
			assert.Less(t, d.Sub(start), 100*time.Millisecond+10*time.Second, "a GET may run at most a few seconds past the timeout")
		}
	})
}

// cmdPathmatch asserts the named output stream contains a file path:
// pathmatch <stdout|stderr> <path>. The path argument is compared with its
// separators converted to the native form - the stdout/stderr assertions
// are regexps, and a Windows path's backslashes are invalid escapes there,
// so a script asserting on a printed native path needs this command to stay
// portable.
func cmdPathmatch(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 2 || (args[0] != "stdout" && args[0] != "stderr") {
		ts.Fatalf("usage: pathmatch <stdout|stderr> <path>")
	}
	stream, want := args[0], filepath.FromSlash(args[1])
	got := ts.ReadFile(stream)
	if match := strings.Contains(got, want); match == neg {
		if neg {
			ts.Fatalf("pathmatch %s: %q unexpectedly contains %q", stream, got, want)
		}
		ts.Fatalf("pathmatch %s: %q does not contain %q", stream, got, want)
	}
}

// clusterScopedNSSegment is the URL-safe placeholder for a cluster-scoped
// resource's <ns> path segment: a literal "." (seedobj's convention for
// "no namespace") or an empty segment are both dot-segment/redundant-slash
// forms that path normalization strips before the handler ever sees them,
// silently shifting the split part count. An ordinary token round-trips
// untouched.
const clusterScopedNSSegment = "_"

// cmdFlipStatus drives the shim's status lever: flipstatus <cluster>
// <group>/<version>/<resource> <ns> <name> <json-status-merge>. Use "." for
// <ns> on a cluster-scoped resource (matches seedobj's convention).
func cmdFlipStatus(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 5 {
		ts.Fatalf("usage: flipstatus <cluster> <group>/<version>/<resource> <ns> <name> <json-status-merge>")
	}
	cluster, gvr, ns, name, body := args[0], args[1], args[2], args[3], args[4]
	if ns == "." {
		ns = clusterScopedNSSegment
	}

	reqURL := fmt.Sprintf("%s/_test/status/%s/%s/%s/%s", shimURL, cluster, gvr, ns, name)
	req, err := http.NewRequest(http.MethodPut, reqURL, strings.NewReader(body))
	if err != nil {
		ts.Fatalf("flipstatus: %v", err)
	}
	resp, err := shimClient.Do(req)
	if err != nil {
		ts.Fatalf("flipstatus: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		ts.Fatalf("flipstatus: shim returned %s", resp.Status)
	}
}

// cmdRawGet writes an object's raw API JSON to a file so a scenario can
// assert a precondition on the served object (e.g. managedFields IS
// present) before checking what the CLI renders:
// rawget <group>/<version>/<resource> <ns> <name> <file>. "core" is the
// empty-group sentinel, as in flipstatus.
func cmdRawGet(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 4 {
		ts.Fatalf("usage: rawget <group>/<version>/<resource> <ns> <name> <file>")
	}
	parts := strings.SplitN(args[0], "/", 3)
	if len(parts) != 3 {
		ts.Fatalf("rawget: malformed gvr %q, want group/version/resource", args[0])
	}
	group, version, resource := parts[0], parts[1], parts[2]
	if group == "core" {
		group = ""
	}
	gvr := schema.GroupVersionResource{Group: group, Version: version, Resource: resource}
	obj, err := dynCli.Resource(gvr).Namespace(args[1]).Get(context.Background(), args[2], metav1.GetOptions{}) // testscript command callback: no *testing.T in scope
	if err != nil {
		ts.Fatalf("rawget %s %s/%s: %v", args[0], args[1], args[2], err)
	}
	b, err := json.Marshal(obj.Object)
	if err != nil {
		ts.Fatalf("rawget: marshal: %v", err)
	}
	if err := os.WriteFile(ts.MkAbs(args[3]), b, 0o644); err != nil {
		ts.Fatalf("rawget: write %s: %v", args[3], err)
	}
}

// cmdWaitObj waits until an object exists and a gjson path in its JSON is
// present: waitobj [-timeout <duration>] <group>/<version>/<resource> <ns>
// <name> <path>. "core" is the empty-group sentinel and "." the
// cluster-scoped <ns>, as in seedobj. A scenario uses it instead of a fixed
// sleep when a background command must reach a state before the scenario
// acts. It keeps polling through any GET error and fails when the path is
// still absent after the timeout (default one minute, a bound on a correct
// wait, never the wait itself), naming the last error.
func cmdWaitObj(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("waitobj does not support the ! prefix")
	}
	timeout := time.Minute
	if len(args) >= 2 && args[0] == "-timeout" {
		d, err := time.ParseDuration(args[1])
		if err != nil {
			ts.Fatalf("waitobj: -timeout: %v", err)
		}
		timeout, args = d, args[2:]
	}
	if len(args) != 4 {
		ts.Fatalf("usage: waitobj [-timeout <duration>] <group>/<version>/<resource> <ns> <name> <path>")
	}
	parts := strings.SplitN(args[0], "/", 3)
	if len(parts) != 3 {
		ts.Fatalf("waitobj: malformed gvr %q, want group/version/resource", args[0])
	}
	group, version, resource := parts[0], parts[1], parts[2]
	if group == "core" {
		group = ""
	}
	gvr := schema.GroupVersionResource{Group: group, Version: version, Resource: resource}
	ns, name, path := args[1], args[2], args[3]
	if ns == "." {
		ns = ""
	}
	get := func(ctx context.Context) (*unstructured.Unstructured, error) {
		return dynCli.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	}
	if err := pollObjPath(get, path, timeout); err != nil {
		ts.Fatalf("waitobj %s %s/%s: %v", args[0], args[1], name, err)
	}
}

// getSlack is how long a single GET of pollObjPath may run past the
// timeout. A GET bound exactly to the deadline fails with the client's own
// rate-limiter error near the deadline instead of the timeout message; the
// slack leaves that to the loop and still bounds a stalled request.
const getSlack = 5 * time.Second

// pollObjPath calls get every 25 ms until the object it returns has path,
// or the timeout passes. Every error from get, including a transient one,
// is retried; the last one is named in the timeout error.
func pollObjPath(get func(context.Context) (*unstructured.Unstructured, error), path string, timeout time.Duration) error {
	end := time.Now().Add(timeout)
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Until(end)+getSlack) // testscript command callback: no *testing.T in scope
		obj, err := get(ctx)
		cancel()
		if err == nil {
			b, merr := json.Marshal(obj.Object)
			if merr != nil {
				return fmt.Errorf("marshal: %w", merr)
			}
			if gjson.GetBytes(b, path).Exists() {
				return nil
			}
			lastErr = nil
		} else {
			lastErr = err
		}
		select {
		case <-deadline.C:
			msg := fmt.Sprintf("%s is not present after %s", path, timeout)
			if lastErr != nil {
				msg += fmt.Sprintf(" (last error: %v)", lastErr)
			}
			return errors.New(msg)
		case <-tick.C:
		}
	}
}

// cmdSeedExecCache pre-warms the exec-credential cache `rancher auth
// get-token` reads: seedexeccache [-token <token>] <name> <cluster>
// [<user-id>], the slot of a call with --user-id when one is given, holding
// the harness token unless -token names another. Scenarios that want
// warm-cache state without exercising login use this instead of the
// facade's cold create/login paths. Seeding through the real
// config.CacheKey/SetCachedCred keeps the key composition and file format
// guaranteed-consistent with what get-token reads; a hand-written fixture
// can't work here since the cache key embeds the facade's host:port, which
// is dynamic per test run AND per-script now - the host comes from
// this script's own TEST_RANCHER_URL, not the global shim.
func cmdSeedExecCache(ts *testscript.TestScript, neg bool, args []string) {
	tok := testToken
	if len(args) >= 2 && args[0] == "-token" {
		tok, args = args[1], args[2:]
	}
	if len(args) != 2 && len(args) != 3 {
		ts.Fatalf("usage: seedexeccache [-token <token>] <name> <cluster> [<user-id>]")
	}
	name, cluster := args[0], args[1]
	userID := ""
	if len(args) == 3 {
		userID = args[2]
	}

	rawURL := ts.Getenv("TEST_RANCHER_URL")
	if _, err := url.Parse(rawURL); err != nil {
		ts.Fatalf("seedexeccache: parsing TEST_RANCHER_URL: %v", err)
	}
	srvID := config.CanonicalServerIdentity(rawURL)
	dir := ts.Getenv("RANCHER_CLI_CONFIG_DIR")
	store := config.NewFileStore(dir)
	key := config.CacheKeyFor(name, srvID, cluster, userID, "")
	// The record carries the binding a real invocation would write for
	// this --name: the directory, and, when the name identifies an entry,
	// that entry and its cache binding id, as a call answered by the
	// entry's own login writes it; else what the lookup of a call that
	// identifies none reads, and the user id the key carries. Without it
	// the record names no owner and every reader treats it as another
	// directory's.
	binding := config.CacheBindingForTest(dir, "", "")
	if cfg, err := config.Load(config.FilePath(dir)); err == nil {
		binding = config.CacheBindingForSeedOf(dir, cfg, name, srvID, cluster, userID, "")
	}
	if err := store.SetCachedCred(key, tok, time.Now().Add(24*time.Hour), name, srvID, cluster, binding); err != nil {
		ts.Fatalf("seedexeccache: %v", err)
	}
}

// scriptedPrompter answers the two prompts of a local sign-in, the login
// name and then the password, one answer per prompt. The CLI's own prompter
// reads each prompt through a new bufio.Scanner, and the first one takes both
// lines out of a pipe or buffer: the second prompt would get no input.
type scriptedPrompter struct{ answers []string }

func (p *scriptedPrompter) next() (string, error) {
	if len(p.answers) == 0 {
		return "", io.EOF
	}
	a := p.answers[0]
	p.answers = p.answers[1:]
	return a, nil
}

func (p *scriptedPrompter) Prompt(_ context.Context, _ string) (string, error) { return p.next() }

func (p *scriptedPrompter) PromptSecret(_ context.Context, _ string) (string, error) {
	return p.next()
}

func (p *scriptedPrompter) ReadLine(_ context.Context) (string, error) { return "", io.EOF }

func (p *scriptedPrompter) Notice(string) {}

func (p *scriptedPrompter) CanPrompt() bool         { return true }
func (p *scriptedPrompter) CanShowSignInPage() bool { return true }

func (p *scriptedPrompter) NoInput() bool { return false }

// mockKeyring replaces the operating system's keychain with go-keyring's
// in-memory one. The call assigns a package variable, and scripts run in
// parallel in this process; sync.OnceFunc makes it run once.
var mockKeyring = sync.OnceFunc(keyring.MockInit)

// seedCredentialStore stops the script unless RANCHER_CLI_CREDENTIAL_STORE is
// file in the script's environment, and is unset or file in the environment of
// the process that runs the tests. The code a seed runs also reads the variable
// from that process, and another value there fails the seed with an error
// about the config directory, although the script's own environment says file.
// It returns the value in the script's environment.
func seedCredentialStore(ts *testscript.TestScript, command string) string {
	policy := ts.Getenv("RANCHER_CLI_CREDENTIAL_STORE")
	if policy != "file" {
		ts.Fatalf("%s: RANCHER_CLI_CREDENTIAL_STORE is %q, want file", command, policy)
	}
	if own := os.Getenv("RANCHER_CLI_CREDENTIAL_STORE"); own != "" && own != "file" {
		ts.Fatalf("%s: RANCHER_CLI_CREDENTIAL_STORE is %q in the environment of the process that runs the tests; it must be unset or file. Unset it and run the tests again", command, own)
	}
	return policy
}

// cmdSeedKubectlLogin creates the kubectl login of this script's server
// without a terminal: seedkubectllogin. It signs in with the local auth
// provider as the facade's e2e-user, password e2e-pass, and records the
// login with the code that a sign-in of the exec plugin runs. The entry,
// its owner, the token reference and the stored credential are what a
// sign-in on a terminal leaves. It creates no cache slot and no cluster
// token. The credential store is the one that RANCHER_CLI_CREDENTIAL_STORE
// selects in the script's environment. It must be file: the command never
// opens the operating system's keychain.
func cmdSeedKubectlLogin(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("seedkubectllogin does not support the ! prefix")
	}
	if len(args) != 0 {
		ts.Fatalf("usage: seedkubectllogin")
	}
	mockKeyring()
	policy := seedCredentialStore(ts, "seedkubectllogin")

	rawURL := ts.Getenv("TEST_RANCHER_URL")
	caPEM := ts.Getenv("TEST_RANCHER_CACERT")
	dir := ts.Getenv("RANCHER_CLI_CONFIG_DIR")
	serverID := config.CanonicalServerIdentity(rawURL)
	cfg, err := config.Load(config.FilePath(dir))
	if err != nil {
		ts.Fatalf("seedkubectllogin: %v", err)
	}
	client, err := httpx.New(httpx.Options{CACert: caPEM, Timeout: httpx.DefaultTimeout})
	if err != nil {
		ts.Fatalf("seedkubectllogin: %v", err)
	}

	ctx := context.Background() // testscript command callback: no *testing.T in scope
	req := token.LoginRequest{Server: rawURL, AuthProvider: "localProvider", CAFlag: "--cacert", ResponseType: "json"}
	cred, err := token.AcquireLoginCredential(ctx, client, req, 0, &scriptedPrompter{answers: []string{"e2e-user", "e2e-pass"}})
	if err != nil {
		ts.Fatalf("seedkubectllogin: signing in: %v", err)
	}
	persist, err := config.PersistLoginInput{
		Name: config.ExecLoginEntryNameFor(serverID, "", ""), CollisionSuffix: true, CanonicalURL: serverID, CA: caPEM,
		Provenance: clierr.ProvenanceExecLogin, TokenRef: cred.Ref, TokenUserID: cred.UserID, TokenAuthConfig: cred.AuthConfig,
		Bearer: cred.Token, ExpiresAt: cred.ExpiresAt,
		OwnsEntry: true, Reading: config.ReadForPlugin,
		Policy: policy, ObservedDeclaration: cfg.CredentialStore,
		Declaration: config.DeclarationFor(cfg.CredentialStore, "", policy),
		OpenStore:   config.OpenResolvedStore,
	}.WithRecordableServerText()
	if err != nil {
		ts.Fatalf("seedkubectllogin: %v", err)
	}
	if _, err := config.PersistLoginCredential(ctx, dir, persist); err != nil {
		ts.Fatalf("seedkubectllogin: recording the login: %v", err)
	}
}

// cmdSeedProfileLogin creates a profile for this script's server without a
// terminal: seedprofilelogin [-default] <name>. It signs in with the local
// auth provider as the facade's e2e-user, password e2e-pass. It then records
// the login with the code that `auth login <name> --url ... --cacert ...` runs
// for a profile that does not exist yet. The credential store is the one that
// RANCHER_CLI_CREDENTIAL_STORE selects in the script's environment, and it must
// be file: the command never opens the operating system's keychain.
func cmdSeedProfileLogin(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("seedprofilelogin does not support the ! prefix")
	}
	makeDefault := len(args) > 0 && args[0] == "-default"
	if makeDefault {
		args = args[1:]
	}
	if len(args) != 1 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		ts.Fatalf("usage: seedprofilelogin [-default] <name>")
	}
	name := args[0]
	mockKeyring()
	policy := seedCredentialStore(ts, "seedprofilelogin")

	rawURL := ts.Getenv("TEST_RANCHER_URL")
	caPEM := ts.Getenv("TEST_RANCHER_CACERT")
	dir := ts.Getenv("RANCHER_CLI_CONFIG_DIR")
	cfg, err := config.Load(config.FilePath(dir))
	if err != nil {
		ts.Fatalf("seedprofilelogin: %v", err)
	}
	client, err := httpx.New(httpx.Options{CACert: caPEM, Timeout: httpx.DefaultTimeout})
	if err != nil {
		ts.Fatalf("seedprofilelogin: %v", err)
	}

	ctx := context.Background() // testscript command callback: no *testing.T in scope
	req := token.LoginRequest{Server: rawURL, AuthProvider: "localProvider", CAFlag: "--cacert", ResponseType: "json"}
	cred, err := token.AcquireLoginCredential(ctx, client, req, 0, &scriptedPrompter{answers: []string{"e2e-user", "e2e-pass"}})
	if err != nil {
		ts.Fatalf("seedprofilelogin: signing in: %v", err)
	}
	persist, err := config.PersistLoginInput{
		Name: name, CanonicalURL: config.CanonicalServerIdentity(rawURL), MakeDefault: makeDefault, OwnsEntry: true,
		Provenance: cred.Provenance, TokenRef: cred.Ref, TokenUserID: cred.UserID, TokenAuthConfig: cred.AuthConfig,
		TokenLoginName: cred.LoginName,
		Bearer:         cred.Token, ExpiresAt: cred.ExpiresAt,
		Policy: policy, ObservedDeclaration: cfg.CredentialStore,
		Declaration:  config.DeclarationFor(cfg.CredentialStore, "", policy),
		OpenStore:    config.OpenResolvedStore,
		PendingTrust: &config.PendingTrust{CA: caPEM},
	}.WithRecordableServerText()
	if err != nil {
		ts.Fatalf("seedprofilelogin: %v", err)
	}
	if _, err := config.PersistLoginCredential(ctx, dir, persist); err != nil {
		ts.Fatalf("seedprofilelogin: recording the login: %v", err)
	}
}

// legacyTokenInput is the input of the legacy token command: the flags it
// reads, by name. Every other flag reads as unset.
type legacyTokenInput map[string]string

func (in legacyTokenInput) String(name string) string { return in[name] }

func (in legacyTokenInput) Bool(string) bool { return false }

func (in legacyTokenInput) Strings(string) []string { return nil }

func (in legacyTokenInput) Secrets(string) []secret.Value { return nil }

func (in legacyTokenInput) IsSet(name string) bool { _, ok := in[name]; return ok }

func (in legacyTokenInput) Args() []string { return nil }

// cmdSeedLegacyToken caches the v3 token of the legacy `rancher token`
// command without a terminal: seedlegacytoken. It runs that command in this
// process against this script's server, with --user testcluster (the cache
// slot key; the slot is legacy:testcluster) and the local auth provider. It
// answers the sign-in prompts as the facade's e2e-user with password e2e-pass.
// The command itself writes the cache record. The credential store is file:
// the command never opens the operating system's keychain.
func cmdSeedLegacyToken(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("seedlegacytoken does not support the ! prefix")
	}
	if len(args) != 0 {
		ts.Fatalf("usage: seedlegacytoken")
	}
	mockKeyring()
	seedCredentialStore(ts, "seedlegacytoken")

	dir := ts.Getenv("RANCHER_CLI_CONFIG_DIR")
	in := legacyTokenInput{
		"server":        ts.Getenv("TEST_RANCHER_URL"),
		"user":          "testcluster",
		"cacerts":       ts.Getenv("TEST_RANCHER_CACERT"),
		"auth-provider": "localProvider",
	}
	cmd, ok := token.NewLegacyTokenCommand(dir, config.NewFileStore(dir), nil).(clirt.ReadCommand)
	if !ok {
		ts.Fatalf("seedlegacytoken: the legacy token command needs a plan to run, and this command runs it without one")
	}
	ctx := context.Background() // testscript command callback: no *testing.T in scope
	if _, err := cmd.Execute(ctx, in, &scriptedPrompter{answers: []string{"e2e-user", "e2e-pass"}}); err != nil {
		ts.Fatalf("seedlegacytoken: %v", err)
	}
}

// cmdSeedObj creates an object directly via the envtest dynamic client:
// seedobj <group>/<version>/<resource> <ns> <file>. "core" is the
// empty-group sentinel (matches flipstatus/rawget convention). Use "." for
// <ns> when the resource is cluster-scoped (namespace is omitted from the
// API call). Reads a YAML or JSON manifest from the embedded txtar file.
func cmdSeedObj(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 3 {
		ts.Fatalf("usage: seedobj <group>/<version>/<resource> <ns> <file>")
	}
	parts := strings.SplitN(args[0], "/", 3)
	if len(parts) != 3 {
		ts.Fatalf("seedobj: malformed gvr %q, want group/version/resource", args[0])
	}
	group, version, resource := parts[0], parts[1], parts[2]
	if group == "core" {
		group = ""
	}
	gvr := schema.GroupVersionResource{Group: group, Version: version, Resource: resource}
	ns := args[1]
	if ns == "." {
		ns = ""
	}
	raw := ts.ReadFile(args[2])
	j, err := yaml.YAMLToJSON([]byte(raw))
	if err != nil {
		ts.Fatalf("seedobj: yaml-to-json: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(j, &m); err != nil {
		ts.Fatalf("seedobj: unmarshal: %v", err)
	}
	obj := &unstructured.Unstructured{Object: m}
	if ns == "" {
		if _, err := dynCli.Resource(gvr).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil { // testscript command callback: no *testing.T in scope
			ts.Fatalf("seedobj: %v", err)
		}
	} else {
		if _, err := dynCli.Resource(gvr).Namespace(ns).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil { // testscript command callback: no *testing.T in scope
			ts.Fatalf("seedobj: %v", err)
		}
	}
}

// TestSingleJSONValue asserts the check of the jsonvalue command: one value
// with white space around it passes; text before or after it, a second value
// and an empty document fail.
func TestSingleJSONValue(t *testing.T) {
	t.Parallel()
	require.NoError(t, singleJSONValue(`{"data":{"error":{"retryable":false}}}`))
	require.NoError(t, singleJSONValue("\n  {\"a\":1}\n\n"))
	require.NoError(t, singleJSONValue(`"text"`))
	require.Error(t, singleJSONValue(`{"a":1} {"b":2}`), "two values")
	require.Error(t, singleJSONValue("warning: x\n{\"a\":1}"), "text before")
	require.Error(t, singleJSONValue("{\"a\":1}\nwarning: x"), "text after")
	require.Error(t, singleJSONValue(""), "empty")
}

// TestJSONDocument asserts that the text before the first line that opens a
// JSON value is dropped, and that a document with no such text, or with no
// JSON at all, comes back unchanged.
func TestJSONDocument(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		doc  string
		want string
	}{
		{"prompt prefix", "Enter username: Enter password: \n{\"a\":1}\n", "{\"a\":1}\n"},
		{"clean object", "{\"a\":1}\n", "{\"a\":1}\n"},
		{"clean array", "[1,2]\n", "[1,2]\n"},
		{"leading white space", "\n  {\"a\":1}", "\n  {\"a\":1}"},
		{"array before object", "prompt: \n[1]\n{\"a\":1}", "[1]\n{\"a\":1}"},
		{"object before array", "prompt: \n{\"a\":1}\n[1]", "{\"a\":1}\n[1]"},
		{"no json", "Enter username: ", "Enter username: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, jsonDocument(tc.doc))
		})
	}
	assert.Equal(t, "AUTH", gjson.Get(jsonDocument("Enter username: \n{\"data\":{\"code\":\"AUTH\"}}"), "data.code").String())
}

// TestWaitRequestViolation asserts the rules of the shim's request hook for a
// wait: a watch carries timeoutSeconds from 1 to 60, a resourceVersion, the
// name field selector and allowWatchBookmarks; a List by name carries no
// resourceVersion; any other request is not a wait request.
func TestWaitRequestViolation(t *testing.T) {
	t.Parallel()
	const ok = "/apis/g/v1/things?watch=true&fieldSelector=metadata.name%3Dx&resourceVersion=7&allowWatchBookmarks=true&timeoutSeconds="
	for target, wantViolation := range map[string]bool{
		ok + "55": false,
		ok + "1":  false,
		ok + "60": false,
		ok + "0":  true,
		ok + "61": true,
		ok:        true,
		"/apis/g/v1/things?watch=true&fieldSelector=metadata.name%3Dx&allowWatchBookmarks=true&timeoutSeconds=5":                  true,
		"/apis/g/v1/things?watch=true&resourceVersion=7&allowWatchBookmarks=true&timeoutSeconds=5":                                true,
		"/apis/g/v1/things?watch=true&fieldSelector=metadata.name%3D&resourceVersion=7&allowWatchBookmarks=true&timeoutSeconds=5": true,
		"/apis/g/v1/things?watch=true&fieldSelector=metadata.name%3Dx&resourceVersion=7&timeoutSeconds=5":                         true,
		"/apis/g/v1/things?fieldSelector=metadata.name%3Dx":                                                                       false,
		"/apis/g/v1/things?fieldSelector=metadata.name%3Dx&resourceVersion=7":                                                     true,
		"/apis/g/v1/things?labelSelector=a%3Db&resourceVersion=7":                                                                 false,
		"/apis/g/v1/things/x": false,
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		require.NoError(t, err)
		assert.Equal(t, wantViolation, waitRequestViolation(req) != "", target)
	}
}

// TestWaitRequestOfAndCounts asserts the shim's record of wait requests: a
// request with the name field selector is a List, or a watch with watch=true;
// others are not recorded; counts and List statuses are per object.
func TestWaitRequestOfAndCounts(t *testing.T) {
	for target, want := range map[string]string{
		"/apis/g/v1/things?fieldSelector=metadata.name%3Dx":            "list x",
		"/apis/g/v1/things?watch=true&fieldSelector=metadata.name%3Dy": "watch y",
		"/apis/g/v1/things?fieldSelector=metadata.name%3D":             "",
		"/apis/g/v1/things?labelSelector=a%3Db":                        "",
		"/apis/g/v1/things/x":                                          "",
		"/apis/g/v1/things?fieldSelector=metadata.namespace%3Dx":       "",
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		require.NoError(t, err)
		kind, name, ok := waitRequestOf(req)
		got := ""
		if ok {
			got = kind + " " + name
		}
		assert.Equal(t, want, got, target)
	}

	resetWaitRequests()
	const name = "counts-unit-test-object"
	rec := recordWaitRequest("list", name)
	rw := &statusRecorder{ResponseWriter: httptest.NewRecorder(), rec: rec}
	rw.WriteHeader(http.StatusForbidden)
	rw.WriteHeader(http.StatusOK)
	watchRec := recordWaitRequest("watch", name)
	watchWriter := &statusRecorder{ResponseWriter: httptest.NewRecorder(), rec: watchRec}
	watchWriter.Flush()
	lists, watches, statuses, watchStatuses := waitRequestCounts(name)
	assert.Equal(t, 1, lists)
	assert.Equal(t, 1, watches)
	assert.Equal(t, []int{http.StatusForbidden}, statuses, "the first status written is the one kept")
	assert.Equal(t, []int{http.StatusOK}, watchStatuses, "a flush before any write is a 200")
	lists, watches, _, _ = waitRequestCounts("another-object")
	assert.Zero(t, lists+watches)
}
