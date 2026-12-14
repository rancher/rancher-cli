package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/client/kube"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const (
	serverWarningText = "the server warns about this ConfigMap"
	deleteWarningText = "the server warns about this delete"
	// formatWarningText has a Unicode format character, which a "# warning:"
	// line writes as an escape.
	formatWarningText = "a format\u2063character"
	// controlWarningHeader is a warning whose text, RFC 2047 encoded, has an
	// escape character and a carriage return: client-go drops a warning text
	// with a control character.
	controlWarningHeader = `299 - "=?utf-8?q?an=1B[2Jescape_and_a=0Dreturn?="`
)

// defaultWarnings keeps every warning client-go's process-wide handler is
// given; without a handler of the CLI's own that handler logs a raw line on
// stderr.
type defaultWarnings struct {
	mu    sync.Mutex
	texts []string
}

func (d *defaultWarnings) HandleWarningHeaderWithContext(_ context.Context, _ int, _ string, text string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.texts = append(d.texts, text)
}

// warningConfigMapServer is a cluster proxy that answers each request with
// the Warning header serverWarningText and the Warning headers in extra, and
// a delete with deleteWarningText too: the ConfigMap "app" is there until a
// delete that is not a dry run, any other name is not.
func warningConfigMapServer(t *testing.T, extra ...string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	deleted := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Add("Warning", "299 - "+strconv.Quote(serverWarningText))
		for _, h := range extra {
			w.Header().Add("Warning", h)
		}
		switch {
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/configmaps/app"):
			w.Header().Add("Warning", "299 - "+strconv.Quote(deleteWarningText))
			deleted = deleted || r.URL.Query().Get("dryRun") == ""
			writeKubeJSON(w, http.StatusOK, secretConfigMap)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/configmaps/app") && !deleted:
			writeKubeJSON(w, http.StatusOK, secretConfigMap)
		default:
			writeKubeJSON(w, http.StatusNotFound, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404,"message":"not found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestServerWarningsGoIntoTheWarningsOfTheRun asserts, through the real CLI,
// that the warnings of the server's responses go into the warnings of the
// envelope of a result, a preview and an error, and into the "# warning:"
// lines of text output, each text once however many responses carry it and
// each starting with kube.ServerWarningPrefix, and that none reaches
// client-go's default handler, which logs a raw line on stderr. A server text
// reaches the envelope as it was sent, and a "# warning:" line with its
// format characters written as escapes; a text with a control character
// reaches neither. Not parallel: it sets environment variables and replaces
// the process-wide default handler.
func TestServerWarningsGoIntoTheWarningsOfTheRun(t *testing.T) {
	logged := &defaultWarnings{}
	rest.SetDefaultWarningHandlerWithContext(logged)
	t.Cleanup(func() { rest.SetDefaultWarningHandlerWithContext(rest.WarningLogger{}) })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	t.Setenv(config.EnvToken, "id:secret")
	// run runs args against a new server: each run finds the ConfigMap.
	run := func(t *testing.T, extra []string, args ...string) (string, string, int) {
		t.Helper()
		srv := warningConfigMapServer(t, extra...)
		t.Setenv(config.EnvConfigDir, t.TempDir())
		t.Setenv(config.EnvURL, srv.URL)
		t.Setenv(config.EnvCACert, string(pemFromServer(t, srv)))
		return runWithStdin(t, args, "")
	}

	envelopeWarnings := func(t *testing.T, text string) []string {
		t.Helper()
		var env struct {
			Warnings []string `json:"warnings"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &env), text)
		return env.Warnings
	}
	server := kube.ServerWarningPrefix + serverWarningText
	deleteText := kube.ServerWarningPrefix + deleteWarningText
	format := kube.ServerWarningPrefix + formatWarningText
	for _, tc := range []struct {
		name  string
		args  []string
		extra []string
		fails bool
		want  []string
	}{
		{name: "a result", args: []string{"get", "configmap", "app", "-n", "default", "--cluster", "local"}, want: []string{server}},
		{name: "a preview", args: []string{"delete", "configmap", "app", "-n", "default", "--cluster", "local", "--dry-run"}, want: []string{server, deleteText}},
		{name: "a delete", args: []string{"delete", "configmap", "app", "-n", "default", "--cluster", "local", "--apply", "--yes"}, want: []string{server, deleteText}},
		{name: "an error", args: []string{"get", "configmap", "gone", "-n", "default", "--cluster", "local"}, fails: true, want: []string{server}},
		{
			name:  "control and format characters",
			args:  []string{"get", "configmap", "app", "-n", "default", "--cluster", "local"},
			extra: []string{`299 - "` + formatWarningText + `"`, controlWarningHeader},
			want:  []string{server, format},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := run(t, tc.extra, append(tc.args, "-o", "json")...)
			envelope := stdout
			if tc.fails {
				require.NotZero(t, code, stdout)
				envelope = stderr
			} else {
				require.Zero(t, code, stderr)
			}
			assert.Equal(t, tc.want, envelopeWarnings(t, envelope))

			_, stderr, _ = run(t, tc.extra, tc.args...)
			// A text format writes a line with a control or format character
			// as a quoted string with escapes.
			var lines []string
			for line := range strings.Lines(stderr) {
				text, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "# warning: ")
				if unquoted, err := strconv.Unquote(text); ok && err == nil {
					text = unquoted
				}
				if ok && strings.HasPrefix(text, kube.ServerWarningPrefix) {
					lines = append(lines, text)
				}
			}
			assert.Equal(t, tc.want, lines, "the server's warnings among the warning lines: %q", stderr)
			for _, c := range []string{"\x1b", "\r", "\u2063"} {
				assert.NotContains(t, stderr, c, "a control or format character on stderr")
			}
		})
	}
	logged.mu.Lock()
	defer logged.mu.Unlock()
	assert.Empty(t, logged.texts, "a server warning reached client-go's default handler")
}

// machineConfigWarningServer is a cluster proxy that answers a create with
// the object sent minus the field whose key is removed, as a server that
// removes an unknown field does, and sends a Warning header for the removed
// field, in the text of the API server (the key as sent between double
// quotes, with no escaping), and one for something else with every response.
func machineConfigWarningServer(t *testing.T, removed string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Warning", "299 - "+strconv.Quote(fmt.Sprintf(`unknown field "%s"`, removed)))
		w.Header().Add("Warning", "299 - "+strconv.Quote(otherWarningText))
		if r.Method != http.MethodPost {
			writeKubeJSON(w, http.StatusNotFound, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404,"message":"not found"}`)
			return
		}
		var obj map[string]any
		if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		delete(obj, removed)
		body, err := json.Marshal(obj)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeKubeJSON(w, http.StatusCreated, string(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const otherWarningText = "the server warns about something else"

// TestServerWarningTheCommandReportsIsShownOnce asserts a preview of create
// machine-config shows the command's own warning about a field the server
// removed, first, and not the server's warning for the same field, whether
// the envelope of -o json or the "# warning:" lines of the default format
// carry it, and that a different warning of the server in the same run still
// comes after it. The field names include one with a double quote and one
// with a backslash: the server's text has the key as sent. Not parallel: it
// sets environment variables and replaces the process-wide default handler.
func TestServerWarningTheCommandReportsIsShownOnce(t *testing.T) {
	rest.SetDefaultWarningHandlerWithContext(&defaultWarnings{})
	t.Cleanup(func() { rest.SetDefaultWarningHandlerWithContext(rest.WarningLogger{}) })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	t.Setenv(config.EnvToken, "id:secret")
	other := kube.ServerWarningPrefix + otherWarningText
	for _, tc := range []struct{ name, field string }{
		{"a plain name", "regoin"},
		{"a name with a double quote", `reg"oin`},
		{"a name with a backslash", `reg\oin`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := machineConfigWarningServer(t, tc.field)
			t.Setenv(config.EnvConfigDir, t.TempDir())
			t.Setenv(config.EnvURL, srv.URL)
			t.Setenv(config.EnvCACert, string(pemFromServer(t, srv)))
			args := []string{"create", "machine-config", "amazonec2config", "web-pool", "--set", "region=us-east-1", "--set", tc.field + "=typo", "--dry-run"}
			own := "the server removed these fields, possibly because it does not recognize them: " + tc.field + "; check the field names"

			stdout, stderr, code := runWithStdin(t, append(args, "-o", "json"), "")
			require.Zero(t, code, stderr)
			var env struct {
				Warnings []string `json:"warnings"`
			}
			require.NoError(t, json.Unmarshal([]byte(stdout), &env), stdout)
			assert.Equal(t, []string{own, other}, env.Warnings)

			_, stderr, code = runWithStdin(t, args, "")
			require.Zero(t, code, stderr)
			var lines []string
			for line := range strings.Lines(stderr) {
				if text, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "# warning: "); ok {
					lines = append(lines, text)
				}
			}
			assert.Equal(t, []string{own, other}, lines, stderr)
		})
	}
}
