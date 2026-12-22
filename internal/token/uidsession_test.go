package token

import (
	"errors"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnExtLoginDeletesWithTheTokensOwnBearerOrItsUID asserts the two deletes
// of a login acquisition. The ext session token is deleted with its own
// bearer, which is still valid, and with no uid: the request carries the
// session token's name in its bearer and is not sent with the derived token's.
// A derived token that cannot be used is deleted with the session token's
// bearer and the uid of the create response.
func TestAnExtLoginDeletesWithTheTokensOwnBearerOrItsUID(t *testing.T) {
	t.Parallel()
	t.Run("the session token", func(t *testing.T) {
		t.Parallel()
		f, _, cred, err := acquireAgainst(t, testrancher.Options{ExtSessionLogin: true})
		require.NoError(t, err)
		require.NotNil(t, cred.SessionTokenCleanup.Ref)
		session := cred.SessionTokenCleanup.Ref.Name
		assert.NotEqual(t, cred.Ref.Name, session)
		deletes := f.DeleteRequests()
		require.Len(t, deletes, 1)
		assert.Equal(t, session, deletes[0].Name)
		assert.True(t, strings.HasPrefix(deletes[0].Bearer, "ext/"+session+":"), "the session token is deleted with its own bearer")
		assert.NotEqual(t, cred.Token, deletes[0].Bearer, "not with the derived token's bearer")
		assert.Empty(t, deletes[0].UID, "an own-bearer delete sends no body")
	})
	t.Run("the derived token", func(t *testing.T) {
		t.Parallel()
		f, _, _, err := acquireAgainst(t, testrancher.Options{ExtSessionLogin: true, DerivedBearerOverride: "garbage"})
		ae, ok := errors.AsType[*AcquireError](err)
		require.True(t, ok, "got %v", err)
		require.NotNil(t, ae.DerivedTokenRef)
		require.NotEmpty(t, ae.DerivedTokenRef.UID)
		require.NotNil(t, ae.SessionTokenRef)
		deletes := f.DeleteRequests()
		require.Len(t, deletes, 2, "the derived token, then the session token")
		assert.Equal(t, ae.DerivedTokenRef.Name, deletes[0].Name)
		assert.True(t, strings.HasPrefix(deletes[0].Bearer, "ext/"+ae.SessionTokenRef.Name+":"), "the derived token is deleted with the session token's bearer")
		assert.Equal(t, ae.DerivedTokenRef.UID, deletes[0].UID, "with the uid of its create response")
		assert.Equal(t, ae.SessionTokenRef.Name, deletes[1].Name)
		assert.Empty(t, deletes[1].UID, "the session token goes with its own bearer and no body")
	})
}
