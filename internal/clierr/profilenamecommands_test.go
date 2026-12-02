package clierr

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestTheCommandsThatTakeAProfileNameAreListedInOrder asserts the exact set
// of commands that take a profile name and that TakesProfileName agrees with it
// and is false for a command that names a server entry or takes no name.
func TestTheCommandsThatTakeAProfileNameAreListedInOrder(t *testing.T) {
	t.Parallel()
	words := ProfileNameCommandWords()
	assert.Equal(t, []string{"auth login", "auth logout", "auth set-default-profile"}, words)
	for _, w := range words {
		assert.True(t, TakesProfileName(w), w)
	}
	for _, w := range []string{"auth status", "auth delete-token", "config add-server", "auth", "", "auth logout "} {
		assert.False(t, TakesProfileName(w), "%q", w)
	}
}
