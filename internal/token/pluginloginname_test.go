package token

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// TestThePluginLoginRecordsNoLoginName asserts the plugin login records the
// user id its ext token create answered and no login name, whether the
// answer's spec.userPrincipal.loginName is one auth login would record or
// one longer than 256 bytes, which auth login would drop.
func TestThePluginLoginRecordsNoLoginName(t *testing.T) {
	long := strings.Repeat("n", config.MaxRecordedServerText+1)
	for _, tc := range []struct{ name, login, userID string }{
		{"a login name auth login records", "alice", "user-alice"},
		{"a login name over 256 bytes", long, "user-long"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keyring.MockInit()
			t.Setenv(execInfoEnv, "")
			t.Setenv(config.EnvCredentialStore, "")
			x := &ownerFixture{t: t}
			opts := testrancher.Options{Users: []testrancher.User{{Name: tc.login, Password: "pw", UserID: tc.userID}}, SelfSubjectReviews: true}
			x.f = newFacadeWithClusters(&opts)
			x.srv = httptest.NewServer(x.f)
			t.Cleanup(x.srv.Close)
			x.dir = t.TempDir()
			cfg := &config.Config{Profiles: map[string]config.Server{}, TokenReuse: true, CredentialStore: "file"}
			cfg.SetPath(config.FilePath(x.dir))
			require.NoError(t, cfg.Write())
			x.store = &readRecorder{CredStore: config.NewFileStore(x.dir)}

			_, owner, err := x.callWith(authCall{cluster: "c-test", userID: tc.userID, signIn: []string{tc.login, "pw"}})
			require.NoError(t, err)
			assert.Equal(t, tc.userID, owner)
			entry := x.entryNamed(config.ExecLoginEntryNameFor(x.serverID(), tc.userID, ""))
			assert.Equal(t, config.User{Kind: config.UserKindUser, ID: tc.userID}, entry.User, "the plugin login records the user id and no login name")
		})
	}
}
