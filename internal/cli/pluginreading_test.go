package cli

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pluginStrictLoads records every strict load of the config.yaml at path.
type pluginStrictLoads struct {
	mu    sync.Mutex
	paths []string
}

func watchPluginStrictLoads(t *testing.T, path string) *pluginStrictLoads {
	t.Helper()
	w := &pluginStrictLoads{}
	t.Cleanup(config.SetStrictLoadHookForTest(func(p string) {
		if p != path {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.paths = append(w.paths, p)
	}))
	return w
}

func (w *pluginStrictLoads) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.paths
	w.paths = nil
	return out
}

// execCredentialToken is the token of the ExecCredential a plugin run printed.
func execCredentialToken(t *testing.T, stdout string) string {
	t.Helper()
	var cred struct {
		Status struct {
			Token string `json:"token"`
		} `json:"status"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &cred), "stdout: %s", stdout)
	return cred.Status.Token
}

// TestThePluginCommandsReadAConfigFileOfAnotherVersionAsABareInstall asserts,
// through the command line, that auth get-token and the legacy token command,
// in a directory whose config.yaml another version wrote (no version, or a
// higher version whose body this build cannot decode) and whose binding stamp
// holds a value, serve the record a call on a bare install wrote, judged with
// the stamp read before the load: no request, config.yaml unchanged, no strict
// config load. A config.yaml whose version is not an integer is refused by
// both with VALIDATION at exit 2, with no remedy that removes, deletes or logs
// out.
func TestThePluginCommandsReadAConfigFileOfAnotherVersionAsABareInstall(t *testing.T) {
	restoreRawArgv(t)
	v := newVersionEnvironment(t)
	path := config.FilePath(v.dir)
	identity := config.CanonicalServerIdentity(v.url)
	canon := config.CanonicalDir(v.dir)
	bare := &config.Config{}
	store := config.NewFileStore(v.dir)
	require.NoError(t, store.SetCachedCred(config.CacheKeyFor("kube", identity, "c-1", "", ""), "bare-get-token", time.Now().Add(time.Hour),
		"kube", v.url, "c-1", config.CacheBindingForServer(canon, bare, v.url, false)))
	require.NoError(t, store.SetCachedCred(config.CacheKey(config.LegacyCachePrefix+"alice", identity, ""), "bare-shim", time.Now().Add(time.Hour),
		config.LegacyCachePrefix+"alice", v.url, "", config.CacheBindingForServer(canon, bare, v.url, true)))
	require.NoError(t, os.WriteFile(config.BindingStampPath(v.dir), []byte("0123456789abcdef0123456789abcdef\n"), 0o600))
	loads := watchPluginStrictLoads(t, path)
	calls := []struct {
		argv  []string
		token string
	}{
		{[]string{"auth", "get-token", "--server", v.url, "--cluster", "c-1", "--name", "kube"}, "bare-get-token"},
		{[]string{"token", "--server", v.url, "--user", "alice"}, "bare-shim"},
	}
	for name, body := range map[string]string{
		"an earlier version's file": "currentServer: prod\ntokenReuse: true\nservers:\n  prod:\n    url: SERVER\n    tokenUserId: u-prod\n",
		"a newer version's file":    "version: 3\ntokenReuse: [on]\nprofiles: 7\n",
	} {
		t.Run(name, func(t *testing.T) {
			body := strings.ReplaceAll(body, "SERVER", v.url)
			v.write(t, body)
			v.take()
			for _, c := range calls {
				stdout, stderr, code := runCaptured(t, mustBuildRoot(t), c.argv)
				require.Zero(t, code, "rancher %v: %s", c.argv, stderr)
				assert.Equal(t, c.token, execCredentialToken(t, stdout), "rancher %v serves the bare install's record", c.argv)
				requests, _ := v.take()
				assert.Empty(t, requests, "rancher %v sent a request", c.argv)
				assert.Empty(t, loads.take(), "rancher %v loaded config.yaml strictly", c.argv)
			}
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, body, string(after), "the ignored file is unchanged")
		})
	}
	t.Run("a version that is not an integer", func(t *testing.T) {
		v.write(t, "version: abc\nprofiles:\n  prod:\n    url: "+v.url+"\n")
		v.take()
		for _, c := range calls {
			_, stderr, code := runCaptured(t, mustBuildRoot(t), c.argv)
			assert.Equal(t, 2, code, "rancher %v: %s", c.argv, stderr)
			got := renderedErrorAny(t, stderr)
			assert.Equal(t, clierr.CodeValidation, got.Code, "rancher %v: %s", c.argv, stderr)
			assert.True(t, strings.HasPrefix(got.Message, "parsing "+path+": "), got.Message)
			for _, word := range noRemovalWords {
				assert.NotContains(t, strings.ToLower(got.Message+" "+got.Hint), word, "rancher %v", c.argv)
			}
			requests, _ := v.take()
			assert.Empty(t, requests, "rancher %v sent a request", c.argv)
			assert.Empty(t, loads.take(), "rancher %v loaded config.yaml strictly", c.argv)
		}
	})
}
