package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var rotateEncryptionKeysArgv = []string{"cluster", "rotate-encryption-keys", "prod"}

// TestRotateEncryptionKeysPreviewReportsNotReversible asserts the preview of
// the real command run is a server dry-run with reversible false and no write,
// warns that the newest etcd snapshot is old, and reads no Secret although the
// cluster names a cloud credential.
func TestRotateEncryptionKeysPreviewReportsNotReversible(t *testing.T) {
	s, _ := rotateEnv(t)
	stdout, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateEncryptionKeysArgv, []string{"--dry-run", "-o", "json"}))
	require.Zero(t, code, stderr)
	data, warnings := saveEnvelope(t, stdout)
	assert.Equal(t, false, data["reversible"])
	assert.Equal(t, true, data["destructive"])
	assert.Equal(t, "serverDryRun", data["previewSource"])
	assert.True(t, slices.ContainsFunc(warnings, func(w string) bool {
		return strings.Contains(w, "the newest etcd snapshot of cluster prod is ") && strings.Contains(w, " days old")
	}), "%v", warnings)
	assert.True(t, slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "(snap-1, taken 2026-11-18T10:00:00Z)") }), "%v", warnings)
	puts := s.putsOf()
	require.Len(t, puts, 1)
	assert.True(t, puts[0].dryRun)
	assert.Equal(t, map[string]any{"generation": float64(1)}, rotateField(puts[0], "rotateEncryptionKeys"))
	assert.Nil(t, rotateField(puts[0], "rotateCertificates"))
}

// TestRotationCommandsAreDestructiveInTheManifest asserts the manifest entry of
// each rotation command has destructive "true": every rotation needs --yes
// because its descriptor says so, not only because the provisioning Cluster is
// a sensitive kind.
func TestRotationCommandsAreDestructiveInTheManifest(t *testing.T) {
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	for _, name := range []string{"cluster rotate-certificates", "cluster rotate-encryption-keys"} {
		found := false
		for _, c := range m.Commands {
			if c.Name == name {
				found = true
				assert.Equal(t, "true", c.Destructive, name)
			}
		}
		assert.True(t, found, "no %s in the manifest", name)
	}
}

// TestRotateEncryptionKeysNeedsApplyAndYes asserts --apply without --yes is
// CONFIRMATION_REQUIRED and sends no update.
func TestRotateEncryptionKeysNeedsApplyAndYes(t *testing.T) {
	s, _ := rotateEnv(t)
	_, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateEncryptionKeysArgv, []string{"--apply", "-o", "json"}))
	assert.NotZero(t, code)
	assert.Equal(t, clierr.CodeConfirmationRequired, renderedError(t, "json", stderr).Code)
	for _, put := range s.putsOf() {
		assert.True(t, put.dryRun, "no write without --yes")
	}
}

// TestRotateEncryptionKeysAppliedRun asserts the applied run of the real
// command writes once, sends the field manager on every PUT, waits until the
// status copy and phase say done, and reads no Secret.
func TestRotateEncryptionKeysAppliedRun(t *testing.T) {
	s, _ := rotateEnv(t)
	stdout, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateEncryptionKeysArgv, []string{"--apply", "--yes", "-o", "json"}))
	require.Zero(t, code, stderr)
	data, _ := saveEnvelope(t, stdout)
	assert.Equal(t, true, data["waited"])
	assert.Equal(t, true, data["written"])
	assert.Equal(t, "spec.rkeConfig.rotateEncryptionKeys", data["field"])
	assert.Equal(t, float64(1), data["generation"])
	assert.Equal(t, "Done", data["phase"])
	assert.Equal(t, "c-m-prod1", data["clusterId"])

	puts := s.putsOf()
	require.Len(t, puts, 2)
	assert.True(t, puts[0].dryRun)
	assert.False(t, puts[1].dryRun)
	for _, put := range puts {
		assert.Equal(t, "cli.rancher.io", put.fieldManager)
		assert.Equal(t, map[string]any{"generation": float64(1)}, rotateField(put, "rotateEncryptionKeys"))
	}
}

// TestRotateEncryptionKeysRefusesAClusterWithNoEtcdSnapshot asserts a cluster
// with no etcd snapshot is refused with the command that takes one as the hint,
// and that no update is sent.
func TestRotateEncryptionKeysRefusesAClusterWithNoEtcdSnapshot(t *testing.T) {
	s, _ := rotateEnv(t)
	s.mu.Lock()
	s.snapshots = nil
	s.mu.Unlock()
	_, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateEncryptionKeysArgv, []string{"--dry-run", "-o", "json"}))
	require.NotZero(t, code)
	refusal := renderedError(t, "json", stderr)
	assert.Equal(t, clierr.CodeGeneric, refusal.Code)
	assert.Contains(t, refusal.Message, "cluster prod has no etcd snapshot")
	require.NotEmpty(t, refusal.Hint)
	command, words := hintCommand(t, refusal.Hint)
	assert.Equal(t, "cluster save-etcd-snapshot", command.Describe().Name)
	assert.Equal(t, []string{"cluster", "save-etcd-snapshot", "prod", "--dry-run"}, words)
	assert.Empty(t, s.putsOf())
}

// TestRotateEncryptionKeysRefusesBeforeAnyRequest asserts --wait=false with
// --timeout is a VALIDATION refusal with no request.
func TestRotateEncryptionKeysRefusesBeforeAnyRequest(t *testing.T) {
	s, _ := rotateEnv(t)
	_, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateEncryptionKeysArgv, []string{"--wait=false", "--timeout", "5m", "--dry-run", "-o", "json"}))
	assert.NotZero(t, code)
	assert.Equal(t, clierr.CodeValidation, renderedError(t, "json", stderr).Code)
	assert.Empty(t, s.take())
}

// TestRotateEncryptionKeysWaitStates asserts how the real command ends when
// Rancher reports phase Failed for the request, reports it never, or the read
// of the RKEControlPlane is refused after the write: the refusal of the read is
// a warning with exit 0 and no wait; the other two are committed, not
// retryable errors whose hint is the same command with --dry-run.
func TestRotateEncryptionKeysWaitStates(t *testing.T) {
	apply := slices.Concat(rotateEncryptionKeysArgv, []string{"--apply", "--yes", "-o", "json"})
	t.Run("read refused after the write", func(t *testing.T) {
		s, _ := rotateEnv(t)
		s.planeAfterWrite = 403
		stdout, stderr, code := runBounded(t, newRoot(t), apply)
		require.Zero(t, code, stderr)
		data, warnings := saveEnvelope(t, stdout)
		assert.Equal(t, false, data["waited"])
		assert.True(t, slices.ContainsFunc(warnings, func(w string) bool {
			return strings.Contains(w, "your access to the RKEControlPlane of cluster prod ended after the encryption key rotation request")
		}), "%v", warnings)
	})
	for name, row := range map[string]struct {
		setup func(*rotateServer)
		extra []string
	}{
		"phase Failed": {setup: func(s *rotateServer) { s.keyPhase = "Failed" }},
		"timeout":      {setup: func(s *rotateServer) { s.noFinish = true }, extra: []string{"--timeout", "50ms"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := rotateEnv(t)
			row.setup(s)
			_, stderr, code := runBounded(t, newRoot(t), slices.Concat(apply, row.extra))
			require.NotZero(t, code)
			refusal := renderedError(t, "json", stderr)
			assert.Equal(t, clierr.CodeGeneric, refusal.Code)
			require.NotEmpty(t, refusal.Hint)
			_, words := hintCommand(t, refusal.Hint)
			assert.Equal(t, []string{"cluster", "rotate-encryption-keys", "prod", "--dry-run"}, words)
			var env struct {
				Data struct {
					Error struct {
						Retryable bool           `json:"retryable"`
						Details   map[string]any `json:"details"`
					} `json:"error"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal([]byte(stderr), &env), "stderr: %s", stderr)
			assert.False(t, env.Data.Error.Retryable)
			assert.Equal(t, true, env.Data.Error.Details["committed"])
		})
	}
}

// TestRotateEncryptionKeysCompletionReadsNoSecret asserts the TAB callback of
// the <cluster> site offers the cluster that has an etcd snapshot from one
// Steve page of provisioning Clusters and one of etcd snapshots, offers none
// when the cluster has no etcd snapshot, and reads no Secret.
func TestRotateEncryptionKeysCompletionReadsNoSecret(t *testing.T) {
	s, srv := rotateEnv(t)
	completionFixture(t, srv.URL, true)
	t.Setenv(config.EnvCACert, string(pemFromServer(t, srv)))
	s.take()
	got := runCompletion(t, []string{"cluster", "rotate-encryption-keys"}, "")
	assert.Equal(t, []string{"prod"}, got)
	assert.Equal(t, []string{"GET " + saveList, "GET " + restoreSnapshotsList}, s.take())

	s.mu.Lock()
	s.snapshots = nil
	s.mu.Unlock()
	got = runCompletion(t, []string{"cluster", "rotate-encryption-keys"}, "")
	assert.Empty(t, got)
	assert.Equal(t, []string{"GET " + saveList, "GET " + restoreSnapshotsList}, s.take())
}
