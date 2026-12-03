package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

func TestDeleteProfileDeleteFailureChangesOnlyTheIdAndThePause(t *testing.T) {
	dir, _ := seedDeleteProfile(t, "acme", []string{"acme", "other"})
	path := config.FilePath(dir)
	before, err := config.Load(path)
	require.NoError(t, err)

	cmd := NewDeleteProfile(dir).(*deleteProfileCmd)
	deleteErr := errors.New("keychain locked")
	cmd.delete = func(_ context.Context, dir string, ref config.ServerRef, policy string) ([]string, []string, error) {
		return nil, nil, deleteErr
	}

	_, err = cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{"acme"}}, ui.Discard())
	require.Error(t, err)
	require.ErrorContains(t, err, "keychain locked")

	cfg, err := config.Load(path)
	require.NoError(t, err)
	got, ok := cfg.LookupEntry("acme")
	assert.True(t, ok, "the profile must still be present after a failed delete (benign failure direction: credentials gone, profile still configured - never the reverse)")
	assert.Equal(t, "acme", cfg.DefaultProfile, "the default profile must be untouched too")
	assert.NotEqual(t, before.Entry("acme").CacheBindingID, got.CacheBindingID, "the first write advanced the id")
	assert.Equal(t, config.PauseLocked, got.CacheWritesPaused, "and paused the profile's cache writes")
	want := before.Entry("acme")
	want.CacheBindingID, want.CacheWritesPaused = got.CacheBindingID, got.CacheWritesPaused
	assert.Equal(t, want, got, "and nothing else about the profile moved")
	assert.Equal(t, before.Entry("other"), cfg.Entry("other"))
}

// TestDeleteProfileCancellationIsReportedAsInterrupted asserts that a
// cancellation surfacing from the delete is reported as INTERRUPTED, not
// rewrapped as a generic delete failure.
func TestDeleteProfileCancellationIsReportedAsInterrupted(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Profiles: map[string]config.Server{"acme": {URL: "https://acme.ex"}}}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())

	cmd := &deleteProfileCmd{dir: dir, delete: func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
		return nil, nil, fmt.Errorf("records lock: %w", context.Canceled)
	}}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{"acme"}}, ui.Discard())
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeInterrupted, ce.Code)
	assert.NotContains(t, err.Error(), "failed to delete credentials")

	cfgAfter, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)
	_, ok := cfgAfter.LookupEntry("acme")
	assert.True(t, ok, "the profile must be untouched after a cancelled delete")
}

// TestDeleteProfileDeleteLockTimeoutSurvives asserts that a classified
// LOCK_TIMEOUT from the delete keeps its code, retryability, and exit status
// through the "the profile is kept" wrap.
func TestDeleteProfileDeleteLockTimeoutSurvives(t *testing.T) {
	dir, _ := seedDeleteProfile(t, "acme", []string{"acme"})

	cmd := NewDeleteProfile(dir).(*deleteProfileCmd)
	cmd.delete = func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
		return nil, nil, clierr.Retryable(clierr.CodeLockTimeout,
			"locking the credential-helper records (another rancher process may be logging in/out): context deadline exceeded")
	}

	_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{"acme"}}, ui.Discard())
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeLockTimeout, ce.Code)
	assert.True(t, ce.Retryable)
	assert.Equal(t, 8, ce.ExitCode())
	assert.Contains(t, ce.Message, "the profile is kept")
}

// TestDeleteProfileCarriesNoticeAheadOfLaterStepFailure asserts that a notice
// recorded by a step that went on (a keychain-unreachable degrade during the
// token delete) rides the error produced when the delete then fails - the
// pipeline discards the command's Result on error, and WithWarnings is the
// notice's only ride. The default format prints the warning ahead of the
// error text; json and yaml carry it in the same error envelope's top-level
// warnings field, never inside data.error.
func TestDeleteProfileCarriesNoticeAheadOfLaterStepFailure(t *testing.T) {
	dir, _ := seedDeleteProfile(t, "acme", []string{"acme"})

	cmd := NewDeleteProfile(dir).(*deleteProfileCmd)
	cacheErr := errors.New("exec-credential cache: read token-cache.yaml: disk full")
	cmd.delete = func(context.Context, string, config.ServerRef, string) ([]string, []string, error) {
		return []string{"file"},
			[]string{"keychain unreachable, deleted the file store only"},
			cacheErr
	}

	_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{"acme"}}, ui.Discard())
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, []string{"keychain unreachable, deleted the file store only"}, ce.Warnings())

	var textBuf, jsonBuf, yamlBuf bytes.Buffer
	require.NoError(t, runtime.RenderError(&textBuf, "", ce))
	require.NoError(t, runtime.RenderError(&jsonBuf, "json", ce))
	require.NoError(t, runtime.RenderError(&yamlBuf, "yaml", ce))

	assert.Equal(t,
		"# warning: keychain unreachable, deleted the file store only\n"+
			"error (GENERIC): failed to delete the credentials of 'acme': "+cacheErr.Error()+"; the profile is kept, its exec-credential cache writes stay paused, and it is logged out when its login token was deleted\n"+
			"  not revoked: login token on https://acme.ex (userSupplied, retry none)\n",
		textBuf.String(), "the warning must print ahead of the error text on the default format")

	var jsonEnv struct {
		Warnings []string `json:"warnings"`
		Data     struct {
			Error map[string]any `json:"error"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(jsonBuf.Bytes(), &jsonEnv))
	assert.Equal(t, []string{"keychain unreachable, deleted the file store only"}, jsonEnv.Warnings)
	assert.NotContains(t, jsonEnv.Data.Error, "warnings", "a warning must never appear under data.error")

	var yamlEnv struct {
		Warnings []string `json:"warnings"`
	}
	require.NoError(t, yaml.Unmarshal(yamlBuf.Bytes(), &yamlEnv))
	assert.Equal(t, []string{"keychain unreachable, deleted the file store only"}, yamlEnv.Warnings)
}
