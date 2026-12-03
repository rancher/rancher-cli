package configcmd

import (
	"os"
	"testing"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedDeclaredServer writes a directory that declares one credential
// store and holds one entry with a token in the file store.
func seedDeclaredServer(t *testing.T, declared string) string {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		CredentialStore: declared,
		DefaultProfile:  "acme",
		Profiles:        map[string]config.Server{"acme": {URL: "https://acme.example"}},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	require.NoError(t, config.NewFileStore(dir).SetToken(config.ServerRef{Name: "acme", URL: "https://acme.example"}, "tok"))
	return dir
}

// TestConfigStatusReportsAStoreConflictWithoutFailing asserts the one
// command that never opens a store shows both answers instead: the
// operator needs to see what the directory says and what the environment
// asked for to fix it.
func TestConfigStatusReportsAStoreConflictWithoutFailing(t *testing.T) {
	dir := seedDeclaredServer(t, "file")
	t.Setenv(config.EnvCredentialStore, "keychain")

	data := execConfigInfo(t, dir)
	assert.Equal(t, "file", data["credentialStore"])
	conflict, ok := data["credentialStoreConflict"].(string)
	require.True(t, ok)
	assert.Contains(t, conflict, "keychain")
}

// TestConfigStatusReportsADamagedBindingStamp asserts the one report of
// a state that costs the directory every warm exec-credential hit and
// changes nothing else. Without it the directory looks healthy: commands
// keep working, the plugin keeps returning credentials, and each one is
// derived afresh.
func TestConfigStatusReportsADamagedBindingStamp(t *testing.T) {
	dir := seedDeclaredServer(t, "file")
	t.Setenv(config.EnvCredentialStore, "")

	healthy := execConfigInfo(t, dir)
	_, reported := healthy["cacheBindingStamp"]
	assert.False(t, reported, "a readable stamp is not worth a line")

	require.NoError(t, os.WriteFile(config.BindingStampPath(dir), []byte("not hex"), 0o600))

	damaged := execConfigInfo(t, dir)
	line, ok := damaged["cacheBindingStamp"].(string)
	require.True(t, ok, "a damaged stamp is reported")
	assert.Contains(t, line, "unreadable")
	assert.Equal(t, "file", damaged["credentialStore"], "and the command still answers")
}

// TestConfigStatusReportsAStampThatDisagreesWithTheConfig asserts the
// other half of the same report. A config write that died between its two
// steps leaves a readable stamp file holding a value config.yaml does not
// carry, and from then on no reader's two halves line up: every cached
// credential is a miss and every invocation pays a reload to find that
// out, indefinitely. Nothing else in the directory misbehaves, so this is
// the only place the state is visible.
func TestConfigStatusReportsAStampThatDisagreesWithTheConfig(t *testing.T) {
	dir := seedDeclaredServer(t, "file")
	t.Setenv(config.EnvCredentialStore, "")

	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	require.NotEmpty(t, cfg.BindingStamp, "the fixture has written one")

	// The stamp file moved; config.yaml did not.
	require.NoError(t, os.WriteFile(config.BindingStampPath(dir),
		[]byte("0123456789abcdef0123456789abcdef\n"), 0o600))

	out := execConfigInfo(t, dir)
	line, ok := out["cacheBindingStamp"].(string)
	require.True(t, ok, "the disagreement is reported")
	assert.Contains(t, line, "disagrees with config.yaml")
	assert.Equal(t, "file", out["credentialStore"], "and the command still answers")
}

// TestSetDefaultProfileLeavesTheBindingStamp asserts that setting the default
// leaves the stamp as it was: the exec plugin never reads the default, no
// cached kubectl credential is judged against it, and the default is no
// input of a cache record.
func TestSetDefaultProfileLeavesTheBindingStamp(t *testing.T) {
	dir := seedDeclaredServer(t, "file")
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	cmdtest.SetEntry(cfg, "other", config.Server{URL: "https://other.example"})
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	before, lerr := config.Load(config.FilePath(dir))
	require.NoError(t, lerr)

	runSetDefaultProfile(t, dir, "other")

	after, aerr := config.Load(config.FilePath(dir))
	require.NoError(t, aerr)
	assert.Equal(t, "other", after.DefaultProfile)
	assert.Equal(t, before.BindingStamp, after.BindingStamp)
	onDisk, _ := config.ReadBindingStamp(dir)
	assert.Equal(t, after.BindingStamp, onDisk, "the file and the config agree")
}
