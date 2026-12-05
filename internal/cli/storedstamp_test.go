package cli

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestACommandRefusesAStoredTokenUntilALoginWhileTheStampFileIsGone asserts,
// through a command and under the file store and the keychain, that while
// the binding stamp file is gone and config.yaml keeps its bindingStamp every
// run refuses the profile's stored token: CONFLICT, not retryable, the login
// of the profile as its hint, and no request carries the token. The login the
// hint names rewrites both files; the run after it sends the token the login
// stored.
func TestACommandRefusesAStoredTokenUntilALoginWhileTheStampFileIsGone(t *testing.T) {
	const fresh = "alice-id:fresh"
	for _, store := range []string{objectFileStore, objectKeychainStore} {
		t.Run(store, func(t *testing.T) {
			restoreRawArgv(t)
			// alice records no user: a login with --no-verify, which learns
			// none, can renew her.
			f := newObjectFixture(t, store, func(url string) *config.Config {
				return &config.Config{DefaultProfile: "alice", Profiles: map[string]config.Server{
					"alice": {URL: url, Provenance: clierr.ProvenanceUserSupplied},
				}}
			})
			require.NoError(t, os.Remove(config.BindingStampPath(f.dir)))
			f.srv.takeBearers()
			for range 2 {
				_, stderr, code := runCaptured(t, mustBuildRoot(t), []string{"get", "cluster", "-o", "json"})
				require.NotZero(t, code, stderr)
				var env struct {
					Data struct {
						Error struct {
							Code      string `json:"code"`
							Hint      string `json:"hint"`
							Retryable bool   `json:"retryable"`
						} `json:"error"`
					} `json:"data"`
				}
				require.NoError(t, json.Unmarshal([]byte(stderr), &env), stderr)
				assert.Equal(t, clierr.CodeConflict, env.Data.Error.Code, stderr)
				assert.False(t, env.Data.Error.Retryable, "running the command again gives the same refusal")
				assert.Contains(t, env.Data.Error.Hint, "auth login 'alice'", stderr)
				assert.NotContains(t, f.srv.takeBearers(), objectToken("alice"), "no request carries the stored token")
			}

			_, stderr, code := runProfileWithStdin(t, []string{"auth", "login", "alice", "--token-stdin", "--no-verify"}, fresh+"\n")
			require.Zero(t, code, stderr)
			require.FileExists(t, config.BindingStampPath(f.dir), "the login writes the binding stamp file")
			f.srv.takeBearers()
			_, stderr, _ = runCaptured(t, mustBuildRoot(t), []string{"get", "cluster", "-o", "json"})
			bearers := f.srv.takeBearers()
			assert.True(t, slices.Contains(bearers, fresh), "the run after the login sends the token it stored: %s", stderr)
			assert.NotContains(t, bearers, objectToken("alice"))
		})
	}
}
