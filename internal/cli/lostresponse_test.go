package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine/rbac"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// lostResponseError is the error of an envelope with the fields a lost
// response sets.
type lostResponseError struct {
	Code           string          `json:"code"`
	Message        string          `json:"message"`
	Hint           string          `json:"hint"`
	Retryable      bool            `json:"retryable"`
	OutcomeUnknown bool            `json:"outcomeUnknown"`
	Details        json.RawMessage `json:"details"`
}

// TestRevokeWhoseResponseIsLostSaysTheBindingMayBeDeleted asserts revoke end
// to end against a server that deletes the second binding and closes the
// connection before its response: the envelope sets outcomeUnknown, is not
// retryable, and its details list the binding in failed with
// outcomeUnknown, not in deleted.
func TestRevokeWhoseResponseIsLostSaysTheBindingMayBeDeleted(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	opts := &serverOpts{
		prtbItems: []map[string]any{
			grBindingItem("p-x", "prtb-1", "rv1", "roleTemplateName", "project-member", "userName", "u-abc"),
			grBindingItem("p-x", "prtb-2", "rv2", "roleTemplateName", "project-viewer", "userName", "u-abc"),
			grBindingItem("p-x", "prtb-3", "rv3", "roleTemplateName", "project-owner", "userName", "u-abc"),
		},
		loseSecondRealDelete: true,
	}
	srv := httptest.NewTLSServer(grHandler(opts))
	defer srv.Close()
	dir := grConfigDir(t, srv)

	stdout, stderr, runErr := grRun(t, grRoot(t), dir,
		"revoke", "u-abc", "--project", "p-x", "--cluster", "c-x", "--apply", "--yes", "-o", "json")
	require.Error(t, runErr)
	assert.Empty(t, stdout)
	var env struct {
		Data struct {
			Error lostResponseError `json:"error"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(stderr, &env), "stderr: %s", stderr)
	got := env.Data.Error
	list := withDirectory(dir, "rancher get projectroletemplatebinding --namespace 'p-x' -o json")
	assert.Equal(t, "GENERIC", got.Code)
	assert.True(t, got.OutcomeUnknown)
	assert.False(t, got.Retryable)
	assert.Equal(t, list, got.Hint)
	assert.Equal(t, `revoke stopped: 1 deleted, 1 not attempted, and whether the server deleted "prtb-2" is unknown; read the bindings before you run the same revoke command again: `+list, got.Message)
	var details rbac.RevokePartialFailure
	require.NoError(t, json.Unmarshal(got.Details, &details))
	assert.Equal(t, []string{"prtb-1"}, details.Deleted)
	assert.Equal(t, "prtb-2", details.Failed.Name)
	assert.True(t, details.Failed.OutcomeUnknown)
	assert.Contains(t, details.Failed.Message, "whether the server applied the change is unknown")
	assert.Equal(t, []string{"prtb-3"}, details.Unattempted)
	assert.Equal(t, int32(2), opts.realDeletes.Load(), "the third binding is not attempted")
}

// lostWriteServer responds to the reads and dry runs of the commands that
// show a value once (discovery of ext.cattle.io, the Rancher version and the
// oidc-provider feature, the OIDC client my-app, provisioned with one key,
// and its backing Secret), and closes the connection of every create or
// update that is not a dry run before it responds, after it counts it and
// records the value of the request-id label of its body.
type lostWriteServer struct {
	writes    atomic.Int32
	requestID atomic.Pointer[string]
}

const lostWriteOIDCClients = "/k8s/clusters/local/apis/management.cattle.io/v3/oidcclients"

func (s *lostWriteServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	write := r.Method == http.MethodPost || r.Method == http.MethodPut
	switch {
	case write && r.URL.Query().Get("dryRun") == "":
		s.writes.Add(1)
		var body struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := body.Metadata.Labels["cli.rancher.io/request-id"]
		s.requestID.Store(&id)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	case write:
		obj := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&obj)
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/ext.cattle.io/") {
			obj["metadata"] = map[string]any{"name": "dry-run-name"}
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(obj)
	case r.URL.Path == "/rancherversion":
		_, _ = w.Write([]byte(`{"Version":"v2.16.0","RancherPrime":"true"}`))
	case r.URL.Path == "/k8s/clusters/local/apis/management.cattle.io/v3/features/oidc-provider":
		_, _ = w.Write([]byte(oidcFeatureObj(true, true)))
	case r.URL.Path == lostWriteOIDCClients+"/my-app":
		_, _ = w.Write([]byte(`{"apiVersion":"management.cattle.io/v3","kind":"OIDCClient","metadata":{"name":"my-app","resourceVersion":"7"},` +
			`"spec":{},"status":{"clientID":"client-abc","clientSecrets":{"client-secret-1":{}}}}`))
	case r.URL.Path == "/k8s/clusters/local/api/v1/namespaces/cattle-oidc-client-secrets/secrets/client-abc":
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Secret","metadata":{"name":"client-abc","namespace":"cattle-oidc-client-secrets"},` +
			`"data":{"client-secret-1":"b2xkLXZhbHVl"}}`))
	case strings.HasSuffix(r.URL.Path, "/apis"):
		gv := map[string]any{"groupVersion": "ext.cattle.io/v1", "version": "v1"}
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": []any{
			map[string]any{"name": "ext.cattle.io", "versions": []any{gv}, "preferredVersion": gv}}})
	default:
		http.Error(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`, http.StatusNotFound)
	}
}

// lostWriteRequestID stands for the value of the request-id label a create
// of a token or a kubeconfig sends, which the run makes.
const lostWriteRequestID = "<request-id>"

// onceOnlyLostResponse is, for every command that shows a value once, how to
// run it against lostWriteServer and what its error adds to the message when
// the response of its write was lost: what the write may have left whose
// value was never shown, and how to act on it. hint, when set, is the hint
// in place of the command the message names after "check with: ".
// lostWriteRequestID in want and hint stands for the value of the request-id
// label the create sent.
var onceOnlyLostResponse = map[string]struct {
	argv       []string
	want, hint string
}{
	"create token": {argv: []string{"create", "token", "--apply", "--yes", "-o", "json"},
		hint: "rancher get token --selector 'cli.rancher.io/request-id=<request-id>' -o yaml",
		want: "if the request created a token, its bearer token was never shown and cannot be read later; list it with: rancher get token --selector 'cli.rancher.io/request-id=<request-id>' -o yaml; " +
			"<name> is the name that list shows, and to delete the token add --apply --yes after reading the preview of: rancher delete token <name> --dry-run"},
	"create kubeconfig": {argv: []string{"create", "kubeconfig", "--description", "laptop", "--apply", "--yes"},
		hint: "rancher get kubeconfig --selector 'cli.rancher.io/request-id=<request-id>' -o yaml",
		want: "if the request created a kubeconfig, its content was never shown and cannot be read later; list it with: rancher get kubeconfig --selector 'cli.rancher.io/request-id=<request-id>' -o yaml; " +
			"<name> is the name that list shows, and to delete the kubeconfig add --apply --yes after reading the preview of: rancher delete kubeconfig <name> --dry-run"},
	"create oidc-client": {argv: []string{"create", "oidc-client", "my-app", "--apply", "--yes", "-o", "json"},
		want: "if the request created the client, its client secret was never shown: rotate it by adding --apply --yes after reading the preview of: rancher oidc-client rotate-secret 'my-app' --dry-run; " +
			"or delete the client before you create it again by adding --apply --yes after reading the preview of: rancher delete oidcclient 'my-app' --dry-run"},
	"oidc-client add-secret": {argv: []string{"oidc-client", "add-secret", "my-app", "--apply", "--yes", "-o", "json"},
		want: "if Rancher added a new client secret, its value was never shown - rotate it by name (<client> is the oidc-client and <secret> the new client secret's name) and add --apply --yes after reading the preview: rancher oidc-client rotate-secret <client> <secret> --dry-run"},
	"oidc-client rotate-secret": {argv: []string{"oidc-client", "rotate-secret", "my-app", "client-secret-1", "--apply", "--yes", "-o", "json"},
		want: "if Rancher regenerated the client secret, its new value was never shown and its old value may have stopped working: rotate it again by adding --apply --yes after reading the preview of: rancher oidc-client rotate-secret 'my-app' 'client-secret-1' --dry-run"},
}

// runLostWrite runs argv against s, logged in with a stored login, and
// returns the error the command printed: from the JSON envelope with -o
// json, else from the text block.
func runLostWrite(t *testing.T, s *lostWriteServer, argv []string) (lostResponseError, string) {
	t.Helper()
	keyring.MockInit()
	hs := httptest.NewTLSServer(s)
	t.Cleanup(hs.Close)
	cfgDir, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("KUBECONFIG", filepath.Join(home, "kubeconfig"))
	t.Setenv(config.EnvConfigDir, "")
	t.Setenv(config.EnvCredentialStore, "file")
	require.NoError(t, os.Unsetenv(config.EnvURL))
	require.NoError(t, os.Unsetenv(config.EnvConfigDir))
	require.NoError(t, os.Unsetenv(config.EnvToken))
	cfg := &config.Config{CredentialStore: "file", DefaultProfile: "prod",
		Profiles: map[string]config.Server{"prod": {URL: hs.URL, CA: string(pemFromServer(t, hs))}}}
	cfg.SetPath(config.FilePath(cfgDir))
	require.NoError(t, cfg.Write())
	require.NoError(t, config.NewFileStore(cfgDir).SetToken(config.ServerRef{Name: "prod", URL: hs.URL}, "ext/token-abc:secret"))

	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	var out, errOut bytes.Buffer
	root.Writer, root.ErrWriter = &out, &errOut
	root.Reader = strings.NewReader("")
	full := append([]string{"--config", cfgDir}, argv...)
	CaptureArgv(full)
	t.Cleanup(func() { CaptureArgv(nil) })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	require.Error(t, root.Run(ctx, append([]string{"rancher"}, full...)))
	assert.Empty(t, out.String(), "nothing is printed to stdout")

	var got lostResponseError
	var env struct {
		Data struct {
			Error lostResponseError `json:"error"`
		} `json:"data"`
	}
	if json.Unmarshal(errOut.Bytes(), &env) == nil {
		return env.Data.Error, cfgDir
	}
	for line := range strings.Lines(errOut.String()) {
		line = strings.TrimRight(line, "\n")
		if m := errorHeader.FindStringSubmatch(line); m != nil {
			got.Code, got.Message = m[1], m[2]
		} else if hint, ok := strings.CutPrefix(line, "  hint: "); ok {
			got.Hint = hint
		}
	}
	return got, cfgDir
}

// TestEveryOnceOnlyCommandSaysWhatALostResponseLeaves asserts, over every
// registered command that shows a value once, that it has a row in
// onceOnlyLostResponse, and runs each row against a server that closes the
// connection of the write after it counts it: the error is GENERIC, sets
// outcomeUnknown, says the result is unknown, names its hint and ends with
// what the write may have left whose value was never shown. The list a token
// or kubeconfig text names, which is also its hint, selects the request-id
// label with the value the create sent.
func TestEveryOnceOnlyCommandSaysWhatALostResponseLeaves(t *testing.T) {
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	var onceOnly []string
	for _, c := range wr.reg.Commands() {
		if d := c.Describe(); d.Delivery == runtime.DeliveryOnceOnly {
			onceOnly = append(onceOnly, d.Name)
		}
	}
	for _, name := range onceOnly {
		_, ok := onceOnlyLostResponse[name]
		assert.True(t, ok, "command %q shows a value once and has no row in onceOnlyLostResponse", name)
	}
	for name := range onceOnlyLostResponse {
		assert.Contains(t, onceOnly, name, "row %q names no registered command that shows a value once", name)
	}
	for name, row := range onceOnlyLostResponse {
		t.Run(name, func(t *testing.T) {
			s := &lostWriteServer{}
			got, dir := runLostWrite(t, s, row.argv)
			assert.Equal(t, int32(1), s.writes.Load(), "the write is sent once")
			assert.Equal(t, "GENERIC", got.Code)
			assert.False(t, got.Retryable)
			if row.argv[len(row.argv)-1] == "json" {
				assert.True(t, got.OutcomeUnknown)
			}
			assert.Contains(t, got.Message, "was sent, but whether the server applied the change is unknown")
			assert.NotEmpty(t, got.Hint)
			want, hint := row.want, row.hint
			if strings.Contains(want, lostWriteRequestID) {
				id := s.requestID.Load()
				require.NotNil(t, id, "the create was received")
				require.NotEmpty(t, *id, "the create sends the request-id label")
				want = strings.ReplaceAll(want, lostWriteRequestID, *id)
				hint = strings.ReplaceAll(hint, lostWriteRequestID, *id)
			}
			if hint != "" {
				assert.Equal(t, withDirectory(dir, hint), got.Hint)
			} else {
				assert.Contains(t, got.Message, "check with: "+got.Hint)
			}
			assert.True(t, strings.HasSuffix(got.Message, "; "+withDirectory(dir, want)), "message: %s", got.Message)
		})
	}
}
