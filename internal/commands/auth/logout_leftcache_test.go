package auth

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/remedytest"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/ui"
)

// leftCacheDir is a directory whose profile acme and profile beta are at
// acme.ex and beta.ex, with an empty-list server record under each key of
// emptyAt, and one record of beta's own credential.
func leftCacheDir(t *testing.T, emptyAt ...string) (string, config.CredStore) {
	t.Helper()
	dir, store := seedLogout(t, "acme", "acme", "beta")
	for i, key := range emptyAt {
		cluster := "c-" + string(rune('1'+i))
		require.NoError(t, store.SetCachedCred(key, "tok-"+key, time.Time{}, "kubeuser", "acme.ex", cluster, config.CacheBindingForTest(dir, "", "")))
	}
	require.NoError(t, store.SetCachedCred("beta-own", "tok-beta", time.Time{}, "kubeuser", "acme.ex", "c-9", config.CacheBindingForTest(dir, "beta", "")))
	return dir, store
}

func leftCacheOfResult(t *testing.T, res runtime.Result) []string {
	t.Helper()
	data, ok := res.Data.(map[string]any)
	require.True(t, ok)
	keys, ok := data["leftCache"].([]string)
	require.True(t, ok, "the result carries leftCache")
	return keys
}

// TestALogoutOfAProfileListsTheCacheRecordsItLeft asserts the result and text
// of a profile's logout, whether the name came from the argument or from
// --profile: leftCache lists the key of every unexpired record at the
// profile's server that no entry's logout selects, and the text line gives the
// whole command for one record, and the count, auth list-tokens and auth
// delete-token <name> for more, never auth delete-token --all. A record bound
// to another profile is not listed; with none left the list is empty and the
// line is absent; under --all the list is always empty.
func TestALogoutOfAProfileListsTheCacheRecordsItLeft(t *testing.T) {
	byArgument := func(dir string) (runtime.Result, error) {
		return NewLogout(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"acme"}}, ui.Discard())
	}
	bySelection := func(dir string) (runtime.Result, error) {
		sel := config.Selection{Name: "acme", Source: config.SelectedByFlag}
		return NewLogoutFor(dir, sel).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{}, ui.Discard())
	}
	for name, run := range map[string]func(string) (runtime.Result, error){"by argument": byArgument, "by --profile": bySelection} {
		t.Run(name+", two records", func(t *testing.T) {
			dir, _ := leftCacheDir(t, "one", "two")
			res, err := run(dir)
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{"one", "two"}, leftCacheOfResult(t, res))
			text := clierr.ExpandRemedies(res.Text, "")
			assert.Contains(t, text, "left 2 exec-credential cache records")
			assert.Contains(t, text, "rancher auth list-tokens")
			assert.Contains(t, text, "rancher auth delete-token <name>")
			assert.NotContains(t, text, "--all")
			assert.NotContains(t, leftCacheOfResult(t, res), "beta-own", "a record bound to another profile is not listed")
		})
		t.Run(name+", one record", func(t *testing.T) {
			dir, _ := leftCacheDir(t, "one")
			res, err := run(dir)
			require.NoError(t, err)
			assert.Equal(t, []string{"one"}, leftCacheOfResult(t, res))
			text := clierr.ExpandRemedies(res.Text, "")
			assert.Contains(t, text, "left 1 exec-credential cache record ")
			assert.Contains(t, text, "rancher auth delete-token 'one'", "the whole command, valid as written")
			assert.NotContains(t, text, "--all")
		})
		t.Run(name+", none", func(t *testing.T) {
			dir, _ := leftCacheDir(t)
			res, err := run(dir)
			require.NoError(t, err)
			assert.Equal(t, []string{}, leftCacheOfResult(t, res))
			assert.NotContains(t, res.Text, "exec-credential cache record")
		})
	}

	t.Run("an expired record is not listed", func(t *testing.T) {
		dir, store := leftCacheDir(t, "one")
		require.NoError(t, store.SetCachedCred("old", "tok-old", time.Now().Add(-time.Hour), "kubeuser", "acme.ex", "c-8", config.CacheBindingForTest(dir, "", "")))
		res, err := byArgument(dir)
		require.NoError(t, err)
		assert.Equal(t, []string{"one"}, leftCacheOfResult(t, res))
	})
	t.Run("logout --all lists none", func(t *testing.T) {
		dir, _ := leftCacheDir(t, "one", "two")
		res, err := NewLogout(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Flag: map[string]bool{"all": true}}, ui.Discard())
		require.NoError(t, err)
		assert.Equal(t, []string{}, leftCacheOfResult(t, res))
		assert.NotContains(t, res.Text, "exec-credential cache record")
	})
}

// TestAnInterruptedLogoutOfAProfileCarriesLeftCache asserts that the payload
// of a named logout stopped during the revokes lists the cache records the
// logout left, as the result of a finished logout does.
func TestAnInterruptedLogoutOfAProfileCarriesLeftCache(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var armed atomic.Bool
	r := newRevokeDir(t, testrancher.Options{RequestHook: func(req *http.Request) {
		if req.Method == http.MethodDelete && armed.CompareAndSwap(true, false) {
			cancel()
		}
	}})
	left := "left@" + config.CanonicalServerIdentity(r.url) + "/c-2"
	require.NoError(t, config.NewFileStore(r.dir).SetCachedCred(left, "tok", time.Time{}, "left", config.CanonicalServerIdentity(r.url), "c-2",
		config.CacheBindingForTest(config.CanonicalDir(r.dir), "", "")))
	armed.Store(true)
	_, err := NewLogout(r.dir).(runtime.ReadCommand).Execute(ctx, cmdtest.Input{Pos: []string{"prod"}}, ui.Discard())
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeInterrupted, ce.Code)
	details, ok := ce.Details.(LogoutAllPartialFailure)
	require.True(t, ok)
	assert.Equal(t, []string{left}, details.LeftCache)
	assert.Contains(t, strings.Join(remedytest.DetailTexts(details.TextDetails()), "\n"), left, "the text of the details names it")
}
