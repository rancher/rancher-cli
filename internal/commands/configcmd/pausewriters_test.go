package configcmd

import (
	"encoding/json"
	"github.com/rancher/rancher-cli/internal/commands/auth"
	"os"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output/style"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// pausedEntryDir is a file-store directory whose entry prod carries every
// field an entry can, with its cache writes paused by a change that has
// not finished, beside a second entry.
func pausedEntryDir(t *testing.T) (string, config.Server) {
	t.Helper()
	t.Setenv(config.EnvCredentialStore, "")
	keyring.MockInit()
	dir := t.TempDir()
	prod := config.Server{
		URL: "https://prod.example.com", CA: cmdtest.CAPem1, CAFingerprint: "f0",
		Provenance: clierr.ProvenanceDerived, TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t", UID: "uid-t"},
		User: config.UserByID("u-1"), CredentialExpiresAt: "2026-10-01T00:00:00Z", LoggedOutAt: "2026-09-01T00:00:00Z",
		SupersededTokens: []config.SupersededToken{{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "old", UID: "uid-old"}, SupersededAt: "2026-09-01T00:00:00Z"}},
		CacheBindingID:   "p1", CacheWritesPaused: config.PauseLocked,
	}
	cfg := &config.Config{CredentialStore: "file", DefaultProfile: "prod", Profiles: map[string]config.Server{
		"prod": prod, "staging": {URL: "https://staging.example.com", CacheBindingID: "s1"},
	}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	return dir, prod
}

// TestAConfigWriteThatChangesNoCredentialKeepsThePause asserts one row per
// config writer that changes no credential: each loads the entry and
// writes it back, so the pause a change left is still there afterwards,
// with every other field the writer does not own.
func TestAConfigWriteThatChangesNoCredentialKeepsThePause(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, dir string)
		// want is prod as the writer leaves it.
		want func(prod config.Server) config.Server
	}{
		{name: "auth set-default-profile", run: func(t *testing.T, dir string) {
			t.Helper()
			_, err := auth.NewSetDefaultProfile(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"staging"}}, ui.Discard())
			require.NoError(t, err)
		}},
		{name: "config set-token-reuse", run: func(t *testing.T, dir string) {
			t.Helper()
			_, err := NewSetTokenReuse(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Pos: []string{"on"}}, ui.Discard())
			require.NoError(t, err)
		}},
		{name: "config set-completion", run: func(t *testing.T, dir string) {
			t.Helper()
			_, err := NewSetCompletion(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{Str: map[string]string{"network": "true"}}, ui.Discard())
			require.NoError(t, err)
		}},
		{name: "the retirement pass's record write", run: func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, config.UpdateServerEntry(t.Context(), config.ReadStrict, dir, "prod", func(s *config.Server) bool {
				s.SupersededTokens = nil
				return true
			}))
		}, want: func(p config.Server) config.Server {
			p.SupersededTokens = nil
			return p
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, prod := pausedEntryDir(t)
			tc.run(t, dir)
			cfg, err := config.Load(config.FilePath(dir))
			require.NoError(t, err)
			want := prod
			if tc.want != nil {
				want = tc.want(prod)
			}
			assert.Equal(t, want, cfg.Entry("prod"))
			assert.Equal(t, config.PauseLocked, cfg.Entry("prod").CacheWritesPaused)
		})
	}
}

// TestConfigEditRefusesAChangeToACachePause asserts the one config writer
// that could clear a pause by hand: an edit that changes an entry in any
// way, its pause included, is refused.
func TestConfigEditRefusesAChangeToACachePause(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://prod.example.com\n    cacheBindingId: p1\n    cacheWritesPaused: locked\n"))

	edited := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://prod.example.com\n    cacheBindingId: p1\n")
	_, err := (&configEditCmd{dir: dir, launchEditor: writesContent(edited)}).Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, "profiles.prod changed")
	cfg, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	assert.Equal(t, config.PauseLocked, cfg.Entry("prod").CacheWritesPaused)
}

// TestConfigStatusListsEveryPausedEntryWithItsReason asserts the report a
// pause nobody cleared has: each paused entry with the reason it stays -
// a pin step left that would move readers, a change record that cannot
// be read, a pause made without the lock, or nothing, when the next cache
// miss or credential change resumes it - in the text and as
// cacheWritesPaused in the JSON, and no such key when nothing is paused.
func TestConfigStatusListsEveryPausedEntryWithItsReason(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name   string
		pause  string
		setup  func(t *testing.T, dir string)
		reason string
		text   string
	}{
		{name: "nothing holds it", pause: config.PauseLocked, reason: config.PauseReasonNone,
			text: "prod: none - the next exec-credential cache miss or credential change resumes it"},
		{name: "made without the lock", pause: config.PauseNoLock, reason: config.PauseReasonNoLock,
			text: "prod: noLock - the change ran with RANCHER_CLI_CONFIG_NO_LOCK; a login or logout of that profile or kubectl login clears it: " + clierr.RancherOwnProfile + " auth login 'prod'"},
		{name: "a pin step left", pause: config.PauseLocked, reason: config.PauseReasonPinStep,
			text: "prod: pinStep - a credential store change still has to write its pin, which switches where credentials are read from; the next auth login, auth logout or auth delete-profile finishes it",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.WriteFile(config.TransitionPath(dir), []byte("version: 2\nid: "+id+"\nsteps:\n- kind: pin\n  target: keychain\n"), 0o600))
			}},
		{name: "a change record that cannot be read", pause: config.PauseLocked, reason: config.PauseReasonChangeRecordUnreadable,
			text: "cannot be read; inspect it, then restore a valid copy or move it aside; credentialStoreChange says why it cannot be read",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.WriteFile(config.TransitionPath(dir), []byte("not: [yaml"), 0o600))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(config.EnvCredentialStore, "")
			dir := t.TempDir()
			cfg := &config.Config{CredentialStore: "auto", Profiles: map[string]config.Server{
				"prod":    {URL: "https://prod.example.com", CacheWritesPaused: tc.pause},
				"staging": {URL: "https://staging.example.com"},
			}}
			if tc.setup != nil {
				cfg.CredentialTransitionID = id
			}
			cfg.SetPath(config.FilePath(dir))
			require.NoError(t, cfg.Write())
			require.NoError(t, config.WritePin(dir, "file"))
			if tc.setup != nil {
				tc.setup(t, dir)
			}

			res := execConfigInfoResult(t, dir)
			assert.Contains(t, res.Text, "cacheWritesPaused:\n  "+"prod: ")
			assert.Contains(t, styleConfigInfoText(res.Text, style.Style{Enabled: true}), "\x1b[1mcacheWritesPaused:\x1b[0m\n",
				"the section label is bold, like the other sections")
			assert.Contains(t, res.Text, tc.text)
			raw, err := json.Marshal(res.Data.(map[string]any)["cacheWritesPaused"])
			require.NoError(t, err)
			var got []map[string]string
			require.NoError(t, json.Unmarshal(raw, &got))
			assert.Equal(t, []map[string]string{{"entry": "prod", "reason": tc.reason}}, got)
		})
	}

	t.Run("nothing paused", func(t *testing.T) {
		dir, _ := cmdtest.FilePolicyDir(t)
		addProfileForTests(t, dir, "qa1", "https://qa1.example.com")
		res := execConfigInfoResult(t, dir)
		_, present := res.Data.(map[string]any)["cacheWritesPaused"]
		assert.False(t, present)
		assert.NotContains(t, res.Text, "cacheWritesPaused")
	})
}
