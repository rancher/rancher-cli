package token

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testfs"
)

// caReaderOfRevokes is the key of the row of the revoke in caReaders, in
// test/conformance/careads_test.go.
const caReaderOfRevokes = "internal/token/revocation.go:revokeCA"

// TestARevokeNoteSaysTheSourceOfACAFileItCannotRead asserts, for each command
// that revokes tokens, that the revoke to a server whose CA file cannot be
// read is not sent and its note is the source of the CA and the reason the
// operating system gives and nothing else: the profile or kubectl login that
// saves the CA, or RANCHER_CLI_CACERT for a login that connected with it. The
// token stays live and the path is in no note. The reader is
// caReaderOfRevokes.
func TestARevokeNoteSaysTheSourceOfACAFileItCannotRead(t *testing.T) {
	for _, cmd := range []struct {
		name    string
		command DeleteCommand
		entry   string
	}{
		{"logout", DeleteForLogout, "prod"},
		{"delete-profile", DeleteForDeleteProfile, "prod"},
		{"delete-token", DeleteForDeleteToken, "exec-login-prod"},
	} {
		for _, saved := range []bool{true, false} {
			t.Run(cmd.name+fmt.Sprint(", the CA is saved: ", saved), func(t *testing.T) {
				x, _ := newTLSRevFixture(t)
				missing := filepath.Join(t.TempDir(), "s3cretpath9.pem")
				login := x.login(cmd.entry, "alice")
				want := "RANCHER_CLI_CACERT cannot be read: "
				if saved {
					x.withCA(cmd.entry, missing, false)
					want = "the CA of " + config.EntryLabel(cmd.entry) + " cannot be read: "
				} else {
					x.withCA(cmd.entry, "", true)
					t.Setenv(config.EnvCACert, missing)
				}
				var targets []string
				if cmd.command != DeleteForDeleteToken {
					targets = []string{cmd.entry}
				}
				req := x.req(cmd.command, targets...)
				if cmd.command == DeleteForDeleteToken {
					login = x.token("alice")
					x.cache("k", login, x.serverWide(), true)
					req.Select = func(config.CachedRecord) bool { return true }
				}
				_, rep, err := x.run(req)
				require.NoError(t, err)
				assert.Empty(t, revokedNames(rep))
				n := notRevoked(t, rep, login.Ref.Name)
				assert.Equal(t, "failed", n.Reason)
				assert.Equal(t, want+testfs.ReadReason(t, missing), n.Error, "the reader is %s", caReaderOfRevokes)
				assert.NotContains(t, n.Error, "s3cretpath9")
			})
		}
	}
}
