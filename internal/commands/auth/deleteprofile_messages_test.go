package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

const sharedServer = "https://r.example"

// kubectlLogin is a kubectl login at url recording user (none when empty).
func kubectlLogin(url, user string) config.Server {
	return config.Server{URL: url, Provenance: clierr.ProvenanceExecLogin, User: config.UserByID(user)}
}

// entriesDir is a directory whose config.yaml has the profiles and kubectl
// logins given, with token reuse as given. No login is stored: a removal
// there sends nothing to a server.
func entriesDir(t *testing.T, reuse bool, profiles, logins map[string]config.Server) string {
	t.Helper()
	keyring.MockInit()
	t.Setenv(config.EnvCredentialStore, "")
	dir := t.TempDir()
	cfg := &config.Config{CredentialStore: "file", TokenReuse: reuse}
	for n, s := range profiles {
		cmdtest.SetEntry(cfg, n, s)
	}
	for n, s := range logins {
		cmdtest.SetEntry(cfg, n, s)
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	return dir
}

// removeLocally is auth delete-profile of name with a login delete that
// touches no store.
func removeLocally(t *testing.T, dir, name string) (runtime.Result, error) {
	t.Helper()
	cmd := NewDeleteProfile(dir).(*deleteProfileCmd)
	cmd.delete = func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
		return []string{"file"}, nil, nil
	}
	return cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{name}}, ui.Discard())
}

// remainingOf is data.remainingPluginLogins as the JSON envelope carries it.
func remainingOf(t *testing.T, res runtime.Result) []map[string]any {
	t.Helper()
	list, ok := dataOf(t, res)["remainingPluginLogins"].([]any)
	require.True(t, ok, "remainingPluginLogins is a list, never null")
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		out = append(out, e.(map[string]any))
	}
	return out
}

// TestDeleteProfileListsTheKubectlLoginsLeftAtTheServer asserts
// data.remainingPluginLogins and the line about the only kubectl login left.
// The list has every kubectl login left at the server whose URL can be used,
// sorted by name with its user id (null when it records none); a logged-out
// login is in it and the removed entry never is. The line is printed only for
// a removed kubectl login whose own URL can be used, with token reuse on,
// when every kubectl login left at the server has a URL that can be used and
// there is one or none.
func TestDeleteProfileListsTheKubectlLoginsLeftAtTheServer(t *testing.T) {
	const removed = config.ExecLoginPrefix + "r.example"
	const first, second = removed + "-u1", removed + "-u2"
	const unusable = "https://user:secret@r.example"
	onlyOne := "kubectl login '" + first + "' (user 'u1') is now the only one at https://r.example; a kubectl call there that picks no profile and gives no user uses it"
	loggedOut := kubectlLogin(sharedServer, "u1")
	loggedOut.LoggedOutAt = "2026-09-01T00:00:00Z"
	for _, tc := range []struct {
		name     string
		reuse    bool
		profiles map[string]config.Server
		logins   map[string]config.Server
		target   string
		want     []map[string]any
		line     string
	}{
		{"none left", true, nil, map[string]config.Server{removed: kubectlLogin(sharedServer, "u0")}, removed, []map[string]any{},
			"no kubectl login is left at https://r.example"},
		{"one left", true, nil, map[string]config.Server{removed: kubectlLogin(sharedServer, "u0"), first: kubectlLogin(sharedServer, "u1")}, removed,
			[]map[string]any{{"name": first, "userId": "u1"}}, onlyOne},
		{"one left with token reuse off", false, nil, map[string]config.Server{removed: kubectlLogin(sharedServer, "u0"), first: kubectlLogin(sharedServer, "u1")}, removed,
			[]map[string]any{{"name": first, "userId": "u1"}}, ""},
		{"none left with token reuse off", false, nil, map[string]config.Server{removed: kubectlLogin(sharedServer, "u0")}, removed, []map[string]any{}, ""},
		{"two left, sorted", true, nil, map[string]config.Server{removed: kubectlLogin(sharedServer, "u0"), second: kubectlLogin(sharedServer, "u2"), first: kubectlLogin(sharedServer, "u1")}, removed,
			[]map[string]any{{"name": first, "userId": "u1"}, {"name": second, "userId": "u2"}}, ""},
		{"a profile removed, one left", true, map[string]config.Server{"prod": {URL: sharedServer}}, map[string]config.Server{first: kubectlLogin(sharedServer, "u1")}, "prod",
			[]map[string]any{{"name": first, "userId": "u1"}}, ""},
		{"a profile removed, none left", true, map[string]config.Server{"prod": {URL: sharedServer}}, nil, "prod", []map[string]any{}, ""},
		{"one left that cannot be used", true, nil, map[string]config.Server{removed: kubectlLogin(sharedServer, "u0"), first: kubectlLogin(unusable, "u1")}, removed,
			[]map[string]any{}, ""},
		{"one left that is logged out", true, nil, map[string]config.Server{removed: kubectlLogin(sharedServer, "u0"), first: loggedOut}, removed,
			[]map[string]any{{"name": first, "userId": "u1"}}, onlyOne},
		{"one left that records no owner", true, nil, map[string]config.Server{removed: kubectlLogin(sharedServer, "u0"), first: kubectlLogin(sharedServer, "")}, removed,
			[]map[string]any{{"name": first, "userId": nil}},
			"kubectl login '" + first + "' is now the only one at https://r.example; a kubectl call there that picks no profile and gives no user uses it"},
		{"one usable and one that cannot be used", true, nil, map[string]config.Server{removed: kubectlLogin(sharedServer, "u0"), first: kubectlLogin(sharedServer, "u1"), second: kubectlLogin(unusable, "u2")}, removed,
			[]map[string]any{{"name": first, "userId": "u1"}}, ""},
		{"the removed entry's own URL cannot be used", true, nil, map[string]config.Server{removed: kubectlLogin(unusable, "u0"), first: kubectlLogin(sharedServer, "u1")}, removed,
			nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := entriesDir(t, tc.reuse, tc.profiles, tc.logins)
			res, err := removeLocally(t, dir, tc.target)
			require.NoError(t, err)
			if tc.want != nil {
				assert.Equal(t, tc.want, remainingOf(t, res))
			}
			for _, e := range remainingOf(t, res) {
				assert.NotEqual(t, tc.target, e["name"], "the removed entry is not left")
			}
			if tc.line != "" {
				assert.Contains(t, res.Text, "\n  "+tc.line+"\n")
				return
			}
			assert.NotContains(t, res.Text, "is now the only one")
			assert.NotContains(t, res.Text, "no kubectl login is left")
		})
	}
}

// TestDeleteProfileAcceptsEveryNameItCompletes asserts that each name the
// completion offers, profile or kubectl login, is removed when given.
func TestDeleteProfileAcceptsEveryNameItCompletes(t *testing.T) {
	const login = config.ExecLoginPrefix + "r.example"
	for _, name := range []string{"prod", login} {
		t.Run(name, func(t *testing.T) {
			dir := entriesDir(t, false, map[string]config.Server{"prod": {URL: sharedServer}}, map[string]config.Server{login: kubectlLogin(sharedServer, "u1")})
			cfg, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			offered := deleteProfileCmd{}.CompleteArgs(t.Context(), cmdtest.View{Servers: cfg.EntryNames()}, nil)
			require.Contains(t, offered, name)
			_, err = removeLocally(t, dir, name)
			require.NoError(t, err)
			after, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			assert.False(t, after.HasEntry(name))
		})
	}
}

// failureTexts are the errors of auth delete-profile for an entry: the stop
// after the local delete, the stop before every token is revoked, the
// failure of the local delete, and the refusal when a login landed meanwhile.
func failureTexts(t *testing.T, entry string) map[string]string {
	t.Helper()
	out := map[string]string{}
	text := func(err error) string {
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%v", err)
		return clierr.ExpandRemedies(ce.Message, "")
	}
	{
		r := newDeleteProfileDirFor(t, entry)
		cmd := r.command()
		cmd.delete = func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
			return nil, nil, fmt.Errorf("records lock: %w", context.Canceled)
		}
		_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{entry}}, ui.Discard())
		out["stopped during the delete"] = text(err)
	}
	{
		r := newDeleteProfileDirFor(t, entry)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r.during(cancel)
		_, err := r.command().Execute(ctx, cmdtest.Input{Pos: []string{entry}}, ui.Discard())
		out["stopped during the revokes"] = text(err)
	}
	{
		r := newDeleteProfileDirFor(t, entry)
		cmd := r.command()
		cmd.delete = func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
			return nil, nil, errors.New("boom")
		}
		_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{entry}}, ui.Discard())
		out["failed delete"] = text(err)
	}
	{
		r := newDeleteProfileDirFor(t, entry)
		r.during(func() {
			r.edit(t, func(cfg *config.Config) {
				s := cfg.Entry(entry)
				s.LoggedOutAt, s.TokenRef = "", &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-new"}
				cmdtest.SetEntry(cfg, entry, s)
			})
		})
		_, err := r.run(t)
		out["conflict"] = text(err)
	}
	return out
}

// TestNoMessageOfDeleteProfileCallsAKubectlLoginAProfile asserts the text of
// every error and result of auth delete-profile, one row for each line of the
// command's messages and each kind of entry: a profile keeps its wording,
// a kubectl login gets the same sentence with its own kind and has no
// "profile 'x'", "the profile" or "profile x" outside a command, and an
// unknown name gets one text that has both kinds, with the candidates of
// both, cut at clierr.CandidateLimit.
func TestNoMessageOfDeleteProfileCallsAKubectlLoginAProfile(t *testing.T) {
	const login = pluginLoginEntry
	cmdName := func(entry string) string { return "rancher auth delete-profile '" + entry + "'" }
	want := func(kind, entry string) map[string]string {
		return map[string]string{
			"stopped during the delete":  "stopped while deleting the credentials of '" + entry + "'; the " + kind + " is left in place; run it again to finish: " + cmdName(entry),
			"stopped during the revokes": "stopped before every token was revoked; the credentials are deleted and the " + kind + " is left in place; run it again to remove it: " + cmdName(entry),
			"failed delete":              "failed to delete the credentials of '" + entry + "': boom; the " + kind + " is kept, its exec-credential cache writes stay paused, and it is logged out when its login token was deleted",
			"conflict":                   "the " + kind + " '" + entry + "' changed since this command started (a login); run it again: " + cmdName(entry),
		}
	}
	for kind, entry := range map[string]string{"profile": "prod", "kubectl login": login} {
		t.Run(kind, func(t *testing.T) {
			got := failureTexts(t, entry)
			assert.Equal(t, want(kind, entry), got)
			if kind != "kubectl login" {
				return
			}
			for name, text := range got {
				stripped := text
				for _, command := range []string{cmdName(entry)} {
					stripped = strings.ReplaceAll(stripped, command, "")
				}
				assert.NotContains(t, stripped, "profile '"+entry+"'", name)
				assert.NotContains(t, stripped, "the profile", name)
				assert.NotContains(t, stripped, "profile "+entry, name)
			}
		})
	}

	t.Run("the headline", func(t *testing.T) {
		for kind, entry := range map[string]string{"profile": "prod", "kubectl login": login} {
			r := newDeleteProfileDirFor(t, entry)
			res, err := r.run(t)
			require.NoError(t, err)
			assert.Regexp(t, "^"+kind+" "+entry+" deleted\n", res.Text)
		}
	})

	t.Run("the unusable URL of the removed entry", func(t *testing.T) {
		for kind, entry := range map[string]string{"profile": "prod", "kubectl login": login} {
			r := newDeleteProfileDirFor(t, entry)
			r.edit(t, func(cfg *config.Config) {
				s := cfg.Entry(entry)
				s.URL = "https://user:secret@r.example"
				cmdtest.SetEntry(cfg, entry, s)
			})
			res, err := r.run(t)
			require.NoError(t, err)
			notRevoked := dataOf(t, res)["notRevoked"].([]any)
			require.NotEmpty(t, notRevoked)
			message := notRevoked[0].(map[string]any)["error"].(string)
			assert.Contains(t, clierr.ExpandRemedies(message, ""), "; this command removes the "+kind+"; the token was not sent")
		}
	})

	t.Run("an unknown name", func(t *testing.T) {
		profiles := map[string]config.Server{}
		logins := map[string]config.Server{}
		for i := range clierr.CandidateLimit + 3 {
			profiles[fmt.Sprintf("p%02d", i)] = config.Server{URL: sharedServer}
		}
		for i := range 3 {
			logins[fmt.Sprintf("%sr.example-u%d", config.ExecLoginPrefix, i)] = kubectlLogin(sharedServer, fmt.Sprintf("u%d", i))
		}
		dir := entriesDir(t, false, profiles, logins)
		_, err := removeLocally(t, dir, "nope")
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok)
		assert.Equal(t, clierr.CodeNotFound, ce.Code)
		assert.Equal(t, "no profile or kubectl login named 'nope'", ce.Message)
		require.Len(t, ce.Candidates, clierr.CandidateLimit)
		ids := make([]string, 0, len(ce.Candidates))
		for _, c := range ce.Candidates {
			ids = append(ids, c.ID)
		}
		assert.Contains(t, ids, config.ExecLoginPrefix+"r.example-u0", "a kubectl login is offered")
		assert.Contains(t, ids, "p00", "a profile is offered")
	})
}
