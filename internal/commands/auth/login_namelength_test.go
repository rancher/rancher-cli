package auth

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// TestALoginRefusesAProfileNameTooLongForTheCredentialStore asserts that
// auth login of a new profile whose name is one character longer than the
// credential store's account can hold is VALIDATION before any sign-in, with
// a text that names the name's length and the limit, and creates no profile
// and no token; a name of exactly the limit signs in and is stored.
func TestALoginRefusesAProfileNameTooLongForTheCredentialStore(t *testing.T) {
	x := newRecordVersionFixture(t)
	long := strings.Repeat("a", config.MaxProfileNameLength+1)
	logins, before := x.f.LoginCount(), x.liveTokens()

	_, err := x.login(long, x.srv.URL, nil)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, fmt.Sprintf("the profile name has %d characters, and the credential store accepts at most %d; use a shorter name",
		config.MaxProfileNameLength+1, config.MaxProfileNameLength), ce.Message)
	assert.Equal(t, logins, x.f.LoginCount(), "the refusal comes before the sign-in")
	assert.Equal(t, before, x.liveTokens())
	cfg, err := config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	assert.False(t, cfg.HasProfile(long))

	exact := strings.Repeat("b", config.MaxProfileNameLength)
	_, err = x.login(exact, x.srv.URL, nil)
	require.NoError(t, err, "a name of exactly the limit is stored")
	cfg, err = config.Load(config.FilePath(x.dir))
	require.NoError(t, err)
	assert.True(t, cfg.HasProfile(exact))
}
