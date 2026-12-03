package auth

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestALoginOfANewNameAtAKnownServerTakesTheServersCA asserts that auth login
// --url with no --cacert, for a name no profile has, at a server other
// profiles use, connects with their CA and saves it with their fingerprint
// on the new profile: the server keeps one CA.
func TestALoginOfANewNameAtAKnownServerTakesTheServersCA(t *testing.T) {
	t.Parallel()
	fix := selfSignedFixture(t, "127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	srv := newTLSFake(t, fix)
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "prod", srv.URL, fix.pem, false)
	seedServer(t, dir, "staging", srv.URL+"/", fix.pem, false)
	seedServerCAFingerprint(t, dir, "prod", "f1")
	seedServerCAFingerprint(t, dir, "staging", "f1")

	in := cmdtest.Input{Str: map[string]string{"url": srv.URL}, Flag: map[string]bool{"token-stdin": true}, Pos: []string{"beta"}}
	_, err := tlsLoginCmd(dir, store).Execute(t.Context(), in, cmdtest.StdinPrompter("id:sec\n"))
	require.NoError(t, err)

	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	beta := cfg.Entry("beta")
	assert.Equal(t, fix.pem, beta.CA)
	assert.Equal(t, "f1", beta.CAFingerprint)
	require.NoError(t, cfg.CheckServerCA("beta"), "one CA at the server")
}

// TestALoginResultNamesTheDefaultProfileAndWhetherTheLoginSetIt asserts the
// JSON of a LoginResult: defaultProfile is the default profile after the
// login, madeDefault says whether this login set it, and neither
// currentServer nor default is present.
func TestALoginResultNamesTheDefaultProfileAndWhetherTheLoginSetIt(t *testing.T) {
	t.Parallel()
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "existing", "https://existing.ex", "", true)
	for _, tc := range []struct {
		name        string
		flags       map[string]bool
		wantDefault string
		made        bool
	}{
		{"without --default", map[string]bool{"token-stdin": true}, "existing", false},
		{"with --default", map[string]bool{"token-stdin": true, "default": true}, "new", true},
	} {
		res, err := newPlainLoginCmd(dir, store).Execute(t.Context(),
			cmdtest.Input{Str: map[string]string{"url": "https://r.ex"}, Flag: tc.flags, Pos: []string{"new"}}, cmdtest.StdinPrompter("id:sec\n"))
		require.NoError(t, err, tc.name)
		b, err := json.Marshal(res.Data)
		require.NoError(t, err)
		var got map[string]any
		require.NoError(t, json.Unmarshal(b, &got))
		assert.Equal(t, tc.wantDefault, got["defaultProfile"], tc.name)
		assert.Equal(t, tc.made, got["madeDefault"], tc.name)
		assert.NotContains(t, got, "currentServer", tc.name)
		assert.NotContains(t, got, "default", tc.name)
	}
}
