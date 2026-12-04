package auth

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/remedytest"
)

// A user id that holds a direction override, a zero-width space, a bell, a
// newline and the first rune of the remedy marker followed by the word the
// marker ends with.
const hostileFirstID = "user-a\u202e\u200b\a\n\u2063rancher-1"

// TestTheUserRefusalShowsAnIdWithHiddenRunesAsEscapes asserts the refusal
// of a login as another user onto a profile whose recorded user id holds
// runes the terminal hides (an id written by hand: a login never records
// one) holds no such rune, whether the login's user comes from a sign-in's
// create response or from the verify request of a pasted token, and shows
// the id with escapes: the exact id, never one with the runes removed.
func TestTheUserRefusalShowsAnIdWithHiddenRunesAsEscapes(t *testing.T) {
	t.Parallel()
	want := "this login is for Rancher user user-bob, but profile 'prod' records Rancher user " + strconv.Quote(hostileFirstID)
	newFixture := func(t *testing.T) *userChangeFixture {
		t.Helper()
		x := newUserChangeFixture(t)
		seedRecordedUser(t, x.dir, "prod", config.UserByID(hostileFirstID))
		return x
	}
	check := func(t *testing.T, err error) {
		t.Helper()
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "got %v", err)
		assert.True(t, strings.HasPrefix(ce.Message, want), ce.Message)
		remedytest.AssertIDShownWithEscapes(t, ce.Message, hostileFirstID)
	}

	t.Run("the owner a sign-in names", func(t *testing.T) {
		t.Parallel()
		check(t, newFixture(t).refusedSignIn("bob"))
	})

	t.Run("the owner a verify request names", func(t *testing.T) {
		t.Parallel()
		x := newFixture(t)
		cmd := newPlainLoginCmd(x.dir, x.store)
		cmd.verify = func(context.Context, config.Effective) (provider.TokenOwner, error) {
			return provider.TokenOwner{UserID: "user-bob"}, nil
		}
		in := cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{"prod"}}
		_, err := cmd.Execute(t.Context(), in, cmdtest.StdinPrompter("id:secret"))
		check(t, err)
	})
}
