package token

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestALogoutRefusesAHelperTokenWhileTheStampFileDisagreesWithConfig asserts
// that the two reads of a logout that read a credential helper's token once
// give the refusal whose remedy is a login - CONFLICT, not retryable, the
// login of prod as its hint - while the binding stamp file and config.yaml
// disagree with nothing moving. The read before the first write refuses with
// nothing written and nothing deleted, and the read after a failed login
// delete refuses in place of that delete's failure.
func TestALogoutRefusesAHelperTokenWhileTheStampFileDisagreesWithConfig(t *testing.T) {
	damaged := func(x *helperStampFixture) {
		require.NoError(t, os.WriteFile(config.BindingStampPath(x.dir), []byte("not a stamp\n"), 0o600))
	}
	for _, tc := range []struct {
		name string
		// before damages the directory before the logout; deleteFails makes
		// the login delete damage it and fail.
		before      bool
		deleteFails bool
	}{
		{name: "the read before the first write", before: true},
		{name: "the read after a failed login delete", deleteFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newHelperStampFixture(t)
			cfg, err := config.Load(config.FilePath(x.dir))
			require.NoError(t, err)
			prod := cfg.Profiles["prod"]
			prod.TokenRef = &clierr.TokenRef{Kind: TokenKindExt, Name: "token-prod", UID: "uid-token-prod"}
			setEntry(cfg, "prod", prod)
			require.NoError(t, cfg.Write())
			if tc.before {
				damaged(x)
			}
			written, err := os.ReadFile(config.FilePath(x.dir))
			require.NoError(t, err)

			req := LocalDelete{Dir: x.dir, Command: DeleteForLogout, Targets: []string{"prod"}, Cache: x.store,
				DeleteLogin: func(context.Context, config.ServerRef) ([]string, []string, error) {
					damaged(x)
					return nil, nil, errors.New("the credential helper failed")
				}}
			var d *Deletion
			var derr error
			require.NoError(t, config.WithLock(t.Context(), x.dir, func() error {
				loaded, lerr := config.Load(config.FilePath(x.dir))
				if lerr != nil {
					return lerr
				}
				d, derr = DeleteAndRecord(t.Context(), loaded, req)
				return nil
			}))

			ce, ok := errors.AsType[*clierr.Error](derr)
			require.True(t, ok, "%v", derr)
			assert.Equal(t, clierr.CodeConflict, ce.Code)
			assert.False(t, ce.Retryable, "running the command again gives the same refusal")
			require.ErrorIs(t, derr, config.ErrBindingStampMismatch)
			assert.Contains(t, ce.Hint, "auth login 'prod'")
			if tc.before {
				assert.Nil(t, d, "nothing is deleted")
				after, rerr := os.ReadFile(config.FilePath(x.dir))
				require.NoError(t, rerr)
				assert.Equal(t, string(written), string(after), "nothing is written")
				return
			}
			_, isDelete := errors.AsType[*LoginDeleteError](derr)
			assert.True(t, isDelete, "the refusal is the login delete's error: %v", derr)
		})
	}
}
