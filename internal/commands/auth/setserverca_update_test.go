package auth

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// acceptingServerCA is a TLS preflight that accepts every CA.
func acceptingServerCA(context.Context, string, string) (string, error) { return "", nil }

// newSetServerCA is auth set-server-ca over dir with a preflight that
// accepts every CA.
func newSetServerCA(dir string) *setServerCACmd {
	return &setServerCACmd{dir: dir, tlsPreflight: acceptingServerCA}
}

func TestSetServerCAKeepsTheStoredCredentialsAndCacheRecords(t *testing.T) {
	dir, store := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", "", false)
	require.NoError(t, store.SetToken(config.ServerRef{Name: "qa1", URL: "https://qa1.example.com"}, "tok"))
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	require.NoError(t, store.SetCachedCred(config.CacheKey("kubeuser", "qa1.example.com", "c-1"), "cached", time.Time{}, "kubeuser", "qa1.example.com", "c-1",
		config.CacheBindingFor(config.CanonicalDir(dir), cfg, "qa1")))

	res, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"qa1"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, "ServerCASet", res.Kind)
	data := res.Data.(map[string]any)
	assert.Equal(t, "qa1", data["profile"])
	assert.Equal(t, "https://qa1.example.com", data["url"])
	assert.Equal(t, "inline", data["ca"])
	assert.Equal(t, []string{"qa1"}, data["changed"])
	assert.Equal(t, "the CA of https://qa1.example.com is set\n  profiles whose CA changed: qa1\n", res.Text)

	tok, gerr := store.GetToken(config.ServerRef{Name: "qa1", URL: "https://qa1.example.com"})
	require.NoError(t, gerr)
	assert.Equal(t, "tok", tok)
	creds, lerr := store.ListCachedCreds()
	require.NoError(t, lerr)
	assert.Len(t, creds, 1, "the cache record stays")
	after, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, cmdtest.CAPem1, after.Entry("qa1").CA)
}

func TestSetServerCAClearCacertReturnsSystemRoots(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", "", false)
	c := newSetServerCA(dir)
	_, err := c.Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"qa1"}}, nil)
	require.NoError(t, err)

	res, err := c.Execute(t.Context(), cmdtest.Input{Flag: map[string]bool{"clear-cacert": true}, Pos: []string{"qa1"}}, nil)
	require.NoError(t, err)
	data := res.Data.(map[string]any)
	assert.Equal(t, []string{"qa1"}, data["changed"])
	assert.Equal(t, "none", data["ca"])
	assert.Equal(t, "the CA of https://qa1.example.com is cleared; the system roots are used\n  profiles whose CA changed: qa1\n", res.Text)

	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	assert.Empty(t, cfg.Entry("qa1").CA)
}

// TestSetServerCASameCAChangesNothing asserts that setting the CA a profile
// already has reports an empty changed list and leaves config.yaml as it was.
func TestSetServerCASameCAChangesNothing(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", cmdtest.CAPem1, false)
	before, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)

	res, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"qa1"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{}, res.Data.(map[string]any)["changed"])
	assert.Equal(t, "the CA of https://qa1.example.com is unchanged\n", res.Text)
	after, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "nothing was written")
}

func TestSetServerCANoFlagsIsValidation(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", "", false)
	_, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Pos: []string{"qa1"}}, nil)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
}

func TestSetServerCAMutuallyExclusiveCacertFlags(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", "", false)
	_, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Flag: map[string]bool{"clear-cacert": true}, Pos: []string{"qa1"}}, nil)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	require.ErrorContains(t, err, "mutually exclusive")
	after, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Empty(t, after.Entry("qa1").CA, "nothing was written")
}

func TestSetServerCAUnknownNameIsNotFound(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	_, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"ghost"}}, nil)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
}

func TestSetServerCACompletesProfileNames(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	seedServer(t, dir, "qa1", "https://qa1.example.com", "", false)
	view := cmdtest.View{Dir: dir, Servers: []string{"qa1", "exec-login-r.ex"}}
	assert.Equal(t, []string{"qa1"}, newSetServerCA(dir).CompleteArgs(t.Context(), view, nil))
}

// TestSetServerCAUnknownNameListsProfiles asserts an unknown name is
// NOT_FOUND and the error lists every configured profile in name order.
func TestSetServerCAUnknownNameListsProfiles(t *testing.T) {
	dir, _ := cmdtest.FilePolicyDir(t)
	want := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel"}
	for _, n := range want {
		seedServer(t, dir, n, "https://"+n+".example.com", "", false)
	}
	_, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"cacert": cmdtest.CAPem1}, Pos: []string{"ghost"}}, nil)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.Equal(t, clierr.CodeNotFound, ce.Code)
	ids := make([]string, 0, len(ce.Candidates))
	for _, c := range ce.Candidates {
		ids = append(ids, c.ID)
	}
	assert.Equal(t, want, ids)
}

// TestSetServerCAPrintsNoFilterNote asserts auth set-server-ca, whose text can
// have the lines of a certificate failure with their hidden characters
// removed, prints no line about removed characters.
func TestSetServerCAPrintsNoFilterNote(t *testing.T) {
	t.Parallel()
	assert.True(t, setServerCACmd{}.Describe().NoFilterNote)
}
