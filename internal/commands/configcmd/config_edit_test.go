package configcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

// fakePrompter is a scripted runtime.Prompter for tests that need to control
// CanPrompt/NoInput and the re-edit loop's answers deterministically, without
// a real TTY or a piped io.Reader.
type fakePrompter struct {
	canPrompt bool
	answers   []string
	calls     int
	notices   []string
}

func (f *fakePrompter) Prompt(_ context.Context, _ string) (string, error) {
	if f.calls >= len(f.answers) {
		return "", errors.New("fakePrompter: no more scripted answers")
	}
	a := f.answers[f.calls]
	f.calls++
	return a, nil
}
func (f *fakePrompter) PromptSecret(ctx context.Context, msg string) (string, error) {
	return f.Prompt(ctx, msg)
}
func (f *fakePrompter) ReadLine(ctx context.Context) (string, error) { return f.Prompt(ctx, "") }
func (f *fakePrompter) Notice(msg string)                            { f.notices = append(f.notices, msg) }
func (f *fakePrompter) CanPrompt() bool                              { return f.canPrompt }
func (f *fakePrompter) CanShowSignInPage() bool                      { return f.canPrompt }
func (f *fakePrompter) NoInput() bool                                { return !f.canPrompt }

func TestConfigEditNoTTYIsValidationNamingPath(t *testing.T) {
	dir := t.TempDir()
	_, err := NewConfigEdit(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{}, ui.Discard())
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, ce.Message, config.FilePath(dir))
	assert.Contains(t, ce.Message, "TTY")
}

// TestConfigEditEditorNonZeroExitAbortsRealFileUntouched drives the REAL
// (unfaked) execEditor default via /usr/bin/false, proving the exec.Command
// wiring itself - not just the injectable seam - treats a non-zero exit as
// abort.
func TestConfigEditEditorNonZeroExitAbortsRealFileUntouched(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "/usr/bin/false")
	dir := t.TempDir()
	seedConfigFile(t, dir, validConfigYAML)
	before, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)

	_, err = NewConfigEdit(dir).(runtime.ReadCommand).Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
	require.Error(t, err)

	after, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, before, after, "real config file must be untouched after an editor abort")

	leftover, _ := filepath.Glob(filepath.Join(dir, ".rancher-config-edit-*"))
	assert.Empty(t, leftover, "no meaningful edit exists yet on a plain editor abort - the temp buffer is cleaned up")
}

func TestConfigEditLenientParseAcceptsUnknownFieldAndPreservesItOnWrite(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	withUnknownField := cmdtest.ConfigYAML("readOnly: true\nfutureField: hello\n")

	// Prove Load itself accepts it - the same leniency edit must mirror.
	tmp := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(tmp, []byte(withUnknownField), 0600))
	_, loadErr := config.Load(tmp)
	require.NoError(t, loadErr, "Load must accept an unrecognized field")

	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(withUnknownField)}
	res, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
	require.NoError(t, err)
	assert.Equal(t, "ConfigEdit", res.Kind)
	assert.Equal(t, "config updated ("+config.FilePath(dir)+")\n", res.Text)

	got, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	assert.Contains(t, string(got), "futureField: hello", "the unknown field must survive the write-back verbatim (raw bytes, not a re-marshaled struct that would silently drop it)")
}

func TestConfigEditValidateCatchesDanglingCurrentServer(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	dangling := cmdtest.ConfigYAML("defaultProfile: gone\nprofiles: {}\n")

	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(dangling)}
	p := &fakePrompter{canPrompt: true, answers: []string{"n"}}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, p)
	require.Error(t, err)
	assert.ErrorContains(t, err, `defaultProfile "gone" names no profile`)
}

func TestConfigEditReEditLoopRecoversOnSecondAttempt(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	dangling := cmdtest.ConfigYAML("defaultProfile: gone\nprofiles: {}\n")
	fixed := cmdtest.ConfigYAML("readOnly: true\n")

	calls := 0
	launch := func(bin string, args []string, tempPath string) error {
		calls++
		if calls == 1 {
			return os.WriteFile(tempPath, []byte(dangling), 0600)
		}
		return os.WriteFile(tempPath, []byte(fixed), 0600)
	}

	cmd := &configEditCmd{dir: dir, launchEditor: launch}
	p := &fakePrompter{canPrompt: true, answers: []string{"y"}}
	res, err := cmd.Execute(t.Context(), cmdtest.Input{}, p)
	require.NoError(t, err)
	assert.Equal(t, "ConfigEdit", res.Kind)
	assert.Equal(t, 2, calls, "the editor must be re-invoked on the same temp file after an accepted re-edit")
	assert.Equal(t, 1, p.calls, "prompted exactly once, after the first invalid attempt")

	got, err := os.ReadFile(config.FilePath(dir))
	require.NoError(t, err)
	assert.Equal(t, fixed, string(got))
}

func TestConfigEditReEditDeclinedAbortsPreservingRejectedBuffer(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	dangling := cmdtest.ConfigYAML("defaultProfile: gone\nprofiles: {}\n")

	var capturedTemp string
	launch := func(bin string, args []string, tempPath string) error {
		capturedTemp = tempPath
		return os.WriteFile(tempPath, []byte(dangling), 0600)
	}

	cmd := &configEditCmd{dir: dir, launchEditor: launch}
	p := &fakePrompter{canPrompt: true, answers: []string{"n"}}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, p)
	require.Error(t, err)
	require.NotEmpty(t, capturedTemp)
	require.ErrorContains(t, err, capturedTemp, "the error must name the preserved buffer's path")

	got, err := os.ReadFile(capturedTemp)
	require.NoError(t, err, "the rejected buffer must still exist at the temp path")
	assert.Equal(t, dangling, string(got), "the preserved buffer is the user's rejected edit, not a reset to the original file")

	_, err = os.Stat(config.FilePath(dir))
	assert.True(t, os.IsNotExist(err), "the real config file was never touched (it never existed to begin with)")
}

func TestConfigEditFinalWriteFailurePreservesBufferOnSymlinkedConfig(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "real-config.yaml")
	require.NoError(t, os.WriteFile(target, []byte(validConfigYAML), 0600))

	realPath := config.FilePath(dir)
	require.NoError(t, os.MkdirAll(dir, 0700))
	require.NoError(t, os.Symlink(target, realPath))

	launch := writesContent(validConfigYAML)
	cmd := &configEditCmd{dir: dir, launchEditor: launch}
	p := &fakePrompter{canPrompt: true}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, p)
	require.Error(t, err)
	require.ErrorContains(t, err, "symlink")

	matches, _ := filepath.Glob(filepath.Join(dir, ".rancher-config-edit-*"))
	require.Len(t, matches, 1, "the finished (valid) edit buffer must be preserved at its temp path")
	require.ErrorContains(t, err, matches[0], "the error must name the preserved buffer's path")

	got, err := os.ReadFile(matches[0])
	require.NoError(t, err)
	assert.YAMLEq(t, validConfigYAML, string(got))

	// The symlink itself, and its target, must be untouched - atomicWriteFile
	// refuses BEFORE any rename.
	targetAfter, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.YAMLEq(t, validConfigYAML, string(targetAfter))
	link, err := os.Readlink(realPath)
	require.NoError(t, err)
	assert.Equal(t, target, link)
}

var validConfigYAML = cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://acme.ex\n")

func seedConfigFile(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0700))
	require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(content), 0600))
}

// writesContent returns a launchEditor fake that overwrites tempPath with
// content and reports success, standing in for an editor session that
// replaces the buffer wholesale.
func writesContent(content string) func(bin string, args []string, tempPath string) error {
	return func(bin string, args []string, tempPath string) error {
		return os.WriteFile(tempPath, []byte(content), 0600)
	}
}

// TestConfigEditCleanWriteRemovesTemp proves that a successful write-back
// removes the temp file.
func TestConfigEditCleanWriteRemovesTemp(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, validConfigYAML)

	var capturedTemp string
	launch := func(bin string, launchArgs []string, tempPath string) error {
		capturedTemp = tempPath
		return os.WriteFile(tempPath, []byte(validConfigYAML), 0600)
	}

	cmd := &configEditCmd{dir: dir, launchEditor: launch}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
	require.NoError(t, err)

	_, statErr := os.Stat(capturedTemp)
	assert.True(t, os.IsNotExist(statErr), "temp file must be removed on clean write-back")
}

// TestConfigEditConflictPreservesTemp proves that when the real config
// changes while the editor is open the write-back errors, preserves the
// temp file, and leaves the concurrent content in the real file.
func TestConfigEditConflictPreservesTemp(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, validConfigYAML)

	concurrentContent := cmdtest.ConfigYAML("defaultProfile: concurrent\n") +
		"profiles:\n  concurrent:\n    url: https://concurrent.ex\n"

	var capturedTemp string
	launch := func(bin string, launchArgs []string, tempPath string) error {
		capturedTemp = tempPath
		// Simulate a concurrent write while the editor runs.
		require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(concurrentContent), 0600))
		return os.WriteFile(tempPath, []byte(validConfigYAML), 0600)
	}

	cmd := &configEditCmd{dir: dir, launchEditor: launch}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.Contains(t, ce.Message, "changed while you were editing")
	assert.Contains(t, ce.Message, capturedTemp, "error message must name the preserved temp path")

	_, statErr := os.Stat(capturedTemp)
	require.NoError(t, statErr, "temp file must be preserved when conflict is detected")

	got, readErr := os.ReadFile(config.FilePath(dir))
	require.NoError(t, readErr)
	assert.Equal(t, concurrentContent, string(got), "concurrent write must survive in the real file")
}

// TestConfigEditAbsentFileBaseline covers both absent-file baseline
// directions: still-absent is a clean write; created-meanwhile is a conflict.
func TestConfigEditAbsentFileBaseline(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")

	noServersContent := cmdtest.ConfigYAML("readOnly: true\n")

	t.Run("still absent is clean write", func(t *testing.T) {
		dir := t.TempDir()
		cmd := &configEditCmd{dir: dir, launchEditor: writesContent(noServersContent)}
		_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
		require.NoError(t, err)
		got, readErr := os.ReadFile(config.FilePath(dir))
		require.NoError(t, readErr)
		assert.YAMLEq(t, noServersContent, string(got))
	})

	t.Run("created meanwhile is conflict", func(t *testing.T) {
		dir := t.TempDir()
		concurrentContent := cmdtest.ConfigYAML("defaultProfile: created\n") +
			"profiles:\n  created:\n    url: https://created.ex\n"

		var capturedTemp string
		launch := func(bin string, launchArgs []string, tempPath string) error {
			capturedTemp = tempPath
			// Concurrently create the config file.
			require.NoError(t, os.WriteFile(config.FilePath(dir), []byte(concurrentContent), 0600))
			return os.WriteFile(tempPath, []byte(noServersContent), 0600)
		}

		cmd := &configEditCmd{dir: dir, launchEditor: launch}
		_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
		var ce *clierr.Error
		require.ErrorAs(t, err, &ce)
		assert.Equal(t, clierr.CodeConflict, ce.Code)
		assert.Contains(t, ce.Message, "changed while you were editing")

		_, statErr := os.Stat(capturedTemp)
		require.NoError(t, statErr, "temp file must be preserved on conflict")

		got, readErr := os.ReadFile(config.FilePath(dir))
		require.NoError(t, readErr)
		assert.Equal(t, concurrentContent, string(got), "concurrent content must survive")
	})
}

// TestConfigEditCanceledLockWaitPassesThrough asserts that
// a cancellation hitting the write-lock wait surfaces as the caller's
// own context.Canceled - never dressed as "writing config failed" - while
// the edits stay preserved in the temp file.
func TestConfigEditCanceledLockWaitPassesThrough(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, validConfigYAML)

	var capturedTemp string
	launch := func(bin string, launchArgs []string, tempPath string) error {
		capturedTemp = tempPath
		return os.WriteFile(tempPath, []byte(validConfigYAML), 0600)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cmd := &configEditCmd{dir: dir, launchEditor: launch}
	_, err := cmd.Execute(ctx, cmdtest.Input{}, &fakePrompter{canPrompt: true})
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled, "cancellation must pass through the write-back path")
	assert.NotContains(t, err.Error(), "writing config failed")

	_, statErr := os.Stat(capturedTemp)
	require.NoError(t, statErr, "edits must stay preserved on cancellation")
}

// TestConfigEditReadFailureNamedAsReadFailure asserts that a
// failed comparison read during write-back must say the CHECK failed, not
// claim "writing config failed" for a write that was never attempted.
func TestConfigEditReadFailureNamedAsReadFailure(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, validConfigYAML)

	realPath := config.FilePath(dir)
	launch := func(bin string, launchArgs []string, tempPath string) error {
		// Break the comparison read: replace the real file with a directory.
		if err := os.Remove(realPath); err != nil {
			return err
		}
		if err := os.Mkdir(realPath, 0o700); err != nil {
			return err
		}
		return os.WriteFile(tempPath, []byte(validConfigYAML), 0600)
	}

	cmd := &configEditCmd{dir: dir, launchEditor: launch}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
	require.Error(t, err)
	require.ErrorContains(t, err, "check for concurrent changes", "the failing step must be named")
	assert.NotContains(t, err.Error(), "writing config failed")
}

// TestConfigEditLockTimeoutNamesPreservedEdits asserts that
// when lock acquisition itself times out - before the write-back closure
// ever runs - the error still tells the user their edits are preserved
// at the temp path; that branch is the one guaranteed-safe case.
// No t.Parallel(): package-level lock hook and timeout seam.
func TestConfigEditLockTimeoutNamesPreservedEdits(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, validConfigYAML)

	restoreTimeout := config.SetLockWaitTimeoutForTest(300 * time.Millisecond)
	defer restoreTimeout()

	// Park a holder on the lock so the edit's write-back times out.
	release := make(chan struct{})
	parked := make(chan struct{})
	var once sync.Once
	restoreHook := config.SetLockHookForTest(func() {
		once.Do(func() { close(parked) })
		<-release
	})
	defer restoreHook()
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- config.WithLock(t.Context(), dir, func() error { return nil })
	}()
	select {
	case <-parked:
	case <-time.After(10 * time.Second):
		t.Fatal("holder never acquired the lock")
	}
	restoreHook() // the edit's write-back must not park in the hook

	var capturedTemp string
	launch := func(bin string, launchArgs []string, tempPath string) error {
		capturedTemp = tempPath
		return os.WriteFile(tempPath, []byte(validConfigYAML), 0600)
	}
	cmd := &configEditCmd{dir: dir, launchEditor: launch}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
	require.Error(t, err)
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, capturedTemp, "the lock-timeout branch must name the preserved temp path")
	assert.Contains(t, ce.Message, "held by this same process", "the in-process holder gets the stage-accurate message")

	close(release)
	require.NoError(t, <-holderDone)
	_, statErr := os.Stat(capturedTemp)
	require.NoError(t, statErr, "edits preserved")
}

// TestConfigEditRejectsAddingAProfile asserts that config edit no longer
// bypasses the registration path: writing raw YAML would let an added
// entry skip canonicalization, trust and the credential write. Adding a
// profile via edit must be VALIDATION naming the owning command, auth login
// with --url.
func TestConfigEditRejectsAddingAProfile(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()

	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(validConfigYAML)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, ce.Message, "profiles.prod added")
	assert.Contains(t, ce.Message, clierr.NewCommand(config.LoginWords).Arg("prod").FlagText(" --url <url>").String())

	_, statErr := os.Stat(config.FilePath(dir))
	assert.True(t, os.IsNotExist(statErr), "the real config file must never be created by this edit")
}

// TestConfigEditRejectsChangingAProfilesURL asserts the exact credential-boundary
// violation config edit's restriction closes: editing an existing profile's
// URL from server A to server B would skip the credential removal of a
// move, after which A's token is served for B. The refusal names the command
// that sets the CA of the server and the two commands that move the profile.
func TestConfigEditRejectsChangingAProfilesURL(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, validConfigYAML)

	changed := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://different.example.com\n")
	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(changed)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, ce.Message, "profiles.prod changed")
	assert.Contains(t, ce.Message, clierr.NewCommand(config.SetServerCAWords).Arg("prod").FlagText(config.CAFileFlag).String())
	assert.Contains(t, ce.Message, clierr.NewSequence().
		Then("", clierr.NewCommand(config.DeleteProfileWords).Arg("prod")).
		Then("then ", clierr.NewCommand(config.LoginWords).Arg("prod").FlagText(" --url <url>")).String())

	got, readErr := os.ReadFile(config.FilePath(dir))
	require.NoError(t, readErr)
	assert.YAMLEq(t, validConfigYAML, string(got), "the real config file must be untouched")
}

// TestConfigEditRejectsRemovingAProfile asserts the delete-profile half of the
// same invariant: removing a profile via edit would skip the credential
// removal of auth delete-profile, so the refusal names that command.
func TestConfigEditRejectsRemovingAProfile(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, validConfigYAML)

	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(cmdtest.ConfigYAML("profiles: {}\n"))}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, "profiles.prod removed")
	assert.Contains(t, ce.Message, clierr.NewCommand(config.DeleteProfileWords).Arg("prod").String())
	assert.Contains(t, ce.Message, "defaultProfile changed")
	assert.Contains(t, ce.Message, "auth set-default-profile")
}

// TestConfigEditRejectsChangingTheDefaultProfile asserts that config edit refuses
// a change of the default: auth set-default-profile is the only command that
// sets it.
func TestConfigEditRejectsChangingTheDefaultProfile(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	twoServers := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://acme.ex\n  qa:\n    url: https://qa.ex\n")
	seedConfigFile(t, dir, twoServers)

	switched := cmdtest.ConfigYAML("defaultProfile: qa\nprofiles:\n  prod:\n    url: https://acme.ex\n  qa:\n    url: https://qa.ex\n")
	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(switched)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, "defaultProfile changed")
	assert.Contains(t, ce.Message, "auth set-default-profile")

	got, readErr := os.ReadFile(config.FilePath(dir))
	require.NoError(t, readErr)
	assert.YAMLEq(t, twoServers, string(got))
}

// TestConfigEditAllowsNonServerFieldsUnchanged proves the restriction is
// scoped to the fields it names: readOnly stays editable. credentialStore
// is one of those fields (TestConfigEditRejectsAnyCredentialStoreChange).
func TestConfigEditAllowsNonServerFieldsUnchanged(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, validConfigYAML)

	edited := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://acme.ex\nreadOnly: true\n")
	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(edited)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true})
	require.NoError(t, err)

	got, readErr := os.ReadFile(config.FilePath(dir))
	require.NoError(t, readErr)
	assert.YAMLEq(t, edited, string(got))
}

// TestConfigEditRejectsChangingTheBindingStamp asserts the stamp cannot
// be edited by hand. It is how a cache reader tells a config load that
// was overtaken by a login from one that was not; an operator who
// "repairs" a crash-residue mismatch by copying the file's value into
// config.yaml makes every record from before that login validate again,
// which is the stale-credential case the stamp exists to close. It
// advances on its own with the next login or logout.
func TestConfigEditRejectsChangingTheBindingStamp(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	stamped := cmdtest.ConfigYAML("defaultProfile: prod\nbindingStamp: 0123456789abcdef0123456789abcdef\nprofiles:\n  prod:\n    url: https://rancher.example.com\n")
	seedConfigFile(t, dir, stamped)

	changed := cmdtest.ConfigYAML("defaultProfile: prod\nbindingStamp: ffffffffffffffffffffffffffffffff\nprofiles:\n  prod:\n    url: https://rancher.example.com\n")
	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(changed)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, ce.Message, "bindingStamp changed")

	got, readErr := os.ReadFile(config.FilePath(dir))
	require.NoError(t, readErr)
	assert.YAMLEq(t, stamped, string(got), "the real config file must be untouched")
}

// TestConfigEditRejectsChangingTheTransitionID asserts the field that
// makes a recorded credential store change active cannot be edited by
// hand. Clearing it abandons an old copy the change still has to delete;
// setting it names a change that was never prepared, which the next command reads as a manifest it
// cannot account for. It clears itself when the change finishes.
func TestConfigEditRejectsChangingTheTransitionID(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	named := cmdtest.ConfigYAML("defaultProfile: prod\ncredentialTransitionId: 0123456789abcdef0123456789abcdef\nprofiles:\n  prod:\n    url: https://rancher.example.com\n")
	seedConfigFile(t, dir, named)

	changed := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://rancher.example.com\n")
	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(changed)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Contains(t, ce.Message, "credentialTransitionId changed")

	got, readErr := os.ReadFile(config.FilePath(dir))
	require.NoError(t, readErr)
	assert.YAMLEq(t, named, string(got), "the real config file must be untouched")
}

// TestConfigEditRejectsAnyCredentialStoreChange asserts the declaration
// cannot be set, changed or removed by hand. Each moves every reader of the
// directory to a store the edit put nothing in - a stale token there is
// served - and each gets its own remedy. The value is compared after
// parsing, so an edit that leaves it as it was, however it is spelled, is
// no offense.
func TestConfigEditRejectsAnyCredentialStoreChange(t *testing.T) {
	servers := cmdtest.ConfigYAML("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://rancher.example.com\n")
	for _, tc := range []struct {
		name, before, after string
		want                string
	}{
		{name: "set on an undeclared directory", after: "credentialStore: file\n",
			want: "credentialStore set; <new-name> stands for a name of your choice; log out the other profiles and kubectl logins first when there are any; use: " + clierr.RancherOwnProfile + " auth login <new-name> --credential-store 'file'"},
		{name: "changed", before: "credentialStore: keychain\n", after: "credentialStore: exec:vault\n",
			want: "credentialStore changed; <new-name> stands for a name of your choice; log out the other profiles and kubectl logins first when there are any; use: " + clierr.RancherOwnProfile + " auth login <new-name> --credential-store 'exec:vault'"},
		{name: "removed", before: "credentialStore: keychain\n",
			want: "credentialStore removed (no command removes a declaration; a different --config starts a fresh directory)"},
		{name: "left as it was, spelled another way", before: "credentialStore: file\n", after: "credentialStore: \"file\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("EDITOR", "fake-editor")
			dir := t.TempDir()
			seedConfigFile(t, dir, tc.before+servers)

			cmd := &configEditCmd{dir: dir, launchEditor: writesContent(tc.after + servers)}
			_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
			got, readErr := os.ReadFile(config.FilePath(dir))
			require.NoError(t, readErr)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			var ce *clierr.Error
			require.ErrorAs(t, err, &ce)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Message, tc.want)
			assert.YAMLEq(t, tc.before+servers, string(got), "the real config file must be untouched")
		})
	}
}

// TestConfigEditRejectsChangingTokenReuse asserts the token-reuse setting
// cannot be edited by hand, either way. A cached kubectl credential is
// judged against the setting, and config edit writes the file without
// moving the binding stamp, so a cache hit whose load came before the edit
// would serve a record against the old value. The refusal names the
// command that writes the edited value.
func TestConfigEditRejectsChangingTokenReuse(t *testing.T) {
	for _, tc := range []struct {
		name, before, after, remedy string
	}{
		{name: "turned on", before: "false", after: "true", remedy: clierr.Rancher + " config set-token-reuse on"},
		{name: "turned off", before: "true", after: "false", remedy: clierr.Rancher + " config set-token-reuse off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("EDITOR", "fake-editor")
			dir := t.TempDir()
			seeded := cmdtest.ConfigYAML("defaultProfile: prod\ntokenReuse: ") + tc.before + "\nprofiles:\n  prod:\n    url: https://rancher.example.com\n"
			seedConfigFile(t, dir, seeded)

			changed := cmdtest.ConfigYAML("defaultProfile: prod\ntokenReuse: ") + tc.after + "\nprofiles:\n  prod:\n    url: https://rancher.example.com\n"
			cmd := &configEditCmd{dir: dir, launchEditor: writesContent(changed)}
			_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
			var ce *clierr.Error
			require.ErrorAs(t, err, &ce)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Message, "tokenReuse changed; use: "+tc.remedy)

			got, readErr := os.ReadFile(config.FilePath(dir))
			require.NoError(t, readErr)
			assert.YAMLEq(t, seeded, string(got), "the real config file must be untouched")
		})
	}
}

// TestConfigEditJudgesTheTelemetryKeyByItsEffectiveValue asserts an edit that
// changes whether recording is on is refused with the command that makes the
// change, and an edit that keeps it as it was is accepted. Only the exact
// text false turns recording off; an absent or invalid key leaves it on, and
// YAML's unquoted false and the quoted text load the same.
func TestConfigEditJudgesTheTelemetryKeyByItsEffectiveValue(t *testing.T) {
	servers := cmdtest.ConfigYAML("profiles:\n  prod:\n    url: https://rancher.example.com\n")
	for _, tc := range []struct {
		name, before, after, remedy string
	}{
		{name: "true to false", before: `telemetry: "true"`, after: `telemetry: "false"`, remedy: clierr.Rancher + " telemetry off"},
		{name: "absent to false", before: "", after: "telemetry: false", remedy: clierr.Rancher + " telemetry off"},
		{name: "false to absent", before: `telemetry: "false"`, after: "", remedy: clierr.Rancher + " telemetry on"},
		{name: "false to maybe", before: `telemetry: "false"`, after: "telemetry: maybe", remedy: clierr.Rancher + " telemetry on"},
		{name: "false to true", before: `telemetry: "false"`, after: "telemetry: true", remedy: clierr.Rancher + " telemetry on"},
		{name: "true to absent", before: `telemetry: "true"`},
		{name: "absent to true", before: "", after: "telemetry: true"},
		{name: "absent to invalid", before: "", after: "telemetry: maybe"},
		{name: "false to unquoted false", before: `telemetry: "false"`, after: "telemetry: false"},
		{name: "false to off", before: `telemetry: "false"`, after: "telemetry: off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("EDITOR", "fake-editor")
			dir := t.TempDir()
			seeded := tc.before + "\n" + servers
			seedConfigFile(t, dir, seeded)

			cmd := &configEditCmd{dir: dir, launchEditor: writesContent(tc.after + "\n" + servers)}
			_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
			got, readErr := os.ReadFile(config.FilePath(dir))
			require.NoError(t, readErr)
			if tc.remedy == "" {
				require.NoError(t, err)
				return
			}
			var ce *clierr.Error
			require.ErrorAs(t, err, &ce)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Message, "telemetry changed; use: "+tc.remedy)
			assert.YAMLEq(t, seeded, string(got), "the real config file must be untouched")
		})
	}
}

// TestConfigEditRefusesAnEditedFileOfAnotherVersion asserts that an edit
// whose YAML mapping has no version key, another integer version, or a
// version that is not an integer is refused as VALIDATION, and the real
// file is left as it was: every command after the edit would refuse the
// file.
func TestConfigEditRefusesAnEditedFileOfAnotherVersion(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	for _, edited := range []string{"readOnly: true\n", "version: 3\nreadOnly: true\n", "version: \"2\"\nreadOnly: true\n", "version: 1\n"} {
		t.Run(edited, func(t *testing.T) {
			dir := t.TempDir()
			seedConfigFile(t, dir, cmdtest.ConfigYAML("readOnly: false\n"))
			before, err := os.ReadFile(config.FilePath(dir))
			require.NoError(t, err)

			cmd := &configEditCmd{dir: dir, launchEditor: writesContent(edited)}
			_, err = cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
			var ce *clierr.Error
			require.ErrorAs(t, err, &ce)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Message, "version must be the integer 2")

			after, err := os.ReadFile(config.FilePath(dir))
			require.NoError(t, err)
			assert.Equal(t, before, after, "the real config file must be untouched")
		})
	}
}

// TestConfigEditInAFreshDirectorySavesASettingTypedIntoTheSkeleton asserts
// that config edit with no config.yaml starts from a buffer that carries the
// version this build reads: a setting typed into it is written, and the
// written file loads.
func TestConfigEditInAFreshDirectorySavesASettingTypedIntoTheSkeleton(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	appends := func(_ string, _ []string, tempPath string) error {
		b, err := os.ReadFile(tempPath)
		if err != nil {
			return err
		}
		return os.WriteFile(tempPath, append(b, "readOnly: true\n"...), 0o600)
	}
	cmd := &configEditCmd{dir: dir, launchEditor: appends}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	require.NoError(t, err)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err, "the written file loads")
	assert.True(t, cfg.ReadOnly, "the typed setting is written")
}

// TestConfigEditSkeletonStartsWithTheVersionThisBuildReads asserts the first
// line of the buffer config edit opens in a directory with no config file is
// the version this build reads and writes.
func TestConfigEditSkeletonStartsWithTheVersionThisBuildReads(t *testing.T) {
	t.Parallel()
	first, _, _ := strings.Cut(configEditSkeleton, "\n")
	assert.Equal(t, fmt.Sprintf("version: %d", config.ConfigVersion), first)
}

// TestConfigEditRejectsAddingOrMovingAPluginLogin asserts that config edit
// refuses a plugin login added under pluginLogins (the added-entry refusal)
// and a plugin login moved to profiles: a kubectl login's name under profiles
// is a config no command reads.
func TestConfigEditRejectsAddingOrMovingAPluginLogin(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	dir := t.TempDir()
	seedConfigFile(t, dir, cmdtest.ConfigYAML("profiles:\n  prod:\n    url: https://acme.ex\n"))

	added := cmdtest.ConfigYAML("profiles:\n  prod:\n    url: https://acme.ex\npluginLogins:\n  exec-login-acme.ex:\n    url: https://acme.ex\n")
	cmd := &configEditCmd{dir: dir, launchEditor: writesContent(added)}
	_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	var ce *clierr.Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, "pluginLogins.exec-login-acme.ex added")

	seedConfigFile(t, dir, cmdtest.ConfigYAML("pluginLogins:\n  exec-login-acme.ex:\n    url: https://acme.ex\n"))
	moved := cmdtest.ConfigYAML("profiles:\n  exec-login-acme.ex:\n    url: https://acme.ex\n")
	cmd = &configEditCmd{dir: dir, launchEditor: writesContent(moved)}
	_, err = cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Message, `profiles: "exec-login-acme.ex" is a kubectl login's name`)
}

// TestConfigEditNamesTheFileItEditsWhenItsVersionIsRefused asserts that a
// config.yaml of another version under the edit is refused with the path of
// that file, never the edit's scratch copy and never no path at all.
func TestConfigEditNamesTheFileItEditsWhenItsVersionIsRefused(t *testing.T) {
	t.Setenv("EDITOR", "fake-editor")
	for _, tc := range []struct {
		name, real string
	}{
		{"a newer version's file", "version: 3\n"},
		{"a version that is not an integer", "version: \"2\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			seedConfigFile(t, dir, tc.real)
			cmd := &configEditCmd{dir: dir, launchEditor: writesContent(cmdtest.ConfigYAML("readOnly: true\n"))}
			_, err := cmd.Execute(t.Context(), cmdtest.Input{}, &fakePrompter{canPrompt: true, answers: []string{"n"}})
			require.Error(t, err)
			require.ErrorContains(t, err, config.FilePath(dir))
			var ce *clierr.Error
			require.ErrorAs(t, err, &ce)
			assert.Equal(t, clierr.CodeValidation, ce.Code, "the edit aborts with its own refusal, which carries the cause")
			assert.Contains(t, ce.Message, config.FilePath(dir))
		})
	}
}
