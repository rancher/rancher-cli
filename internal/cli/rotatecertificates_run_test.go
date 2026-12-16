package cli

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine/provisioning/clusterops"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rotateServer serves a provisioned cluster whose spec.rkeConfig names a cloud
// credential, its ready RKEControlPlane, its ready management Cluster and one
// etcd snapshot object, and records every request. A request whose path has a
// secrets segment fails the test. A PUT that is not a dry run makes Rancher
// finish the request unless noFinish is set: the status of the RKEControlPlane
// takes the written generation (and phase Done for the encryption key
// rotation). After such a PUT a GET of the RKEControlPlane returns
// planeAfterWrite when that is set.
type rotateServer struct {
	t               *testing.T
	mu              sync.Mutex
	requests        []string
	puts            []savePut
	cluster         map[string]any
	plane           map[string]any
	snapshots       []any
	noFinish        bool
	keyPhase        string
	planeAfterWrite int
	written         bool
}

func newRotateServer(t *testing.T) (*rotateServer, *httptest.Server) {
	t.Helper()
	s := &rotateServer{t: t,
		cluster: map[string]any{
			"apiVersion": "provisioning.cattle.io/v1", "kind": "Cluster",
			"metadata": map[string]any{"name": "prod", "namespace": "fleet-default", "resourceVersion": "7", "generation": 1},
			"spec": map[string]any{"kubernetesVersion": "v1.31.4+rke2r1", "rkeConfig": map[string]any{
				"etcd": map[string]any{"s3": map[string]any{"bucket": "backups", "cloudCredentialName": "cattle-global-data:cc-1"}},
			}},
			"status": map[string]any{"clusterName": "c-m-prod1"},
		},
		plane: map[string]any{
			"apiVersion": "rke.cattle.io/v1", "kind": "RKEControlPlane",
			"metadata": map[string]any{"name": "prod", "namespace": "fleet-default", "resourceVersion": "3"},
			"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
		},
		snapshots: []any{map[string]any{
			"apiVersion": "rke.cattle.io/v1", "kind": "ETCDSnapshot",
			"metadata":     map[string]any{"name": "snap-1", "namespace": "fleet-default"},
			"spec":         map[string]any{"clusterName": "prod"},
			"snapshotFile": map[string]any{"nodeName": "n1", "status": "successful", "createdAt": "2026-11-18T10:00:00Z"},
		}},
	}
	srv := httptest.NewTLSServer(s)
	t.Cleanup(srv.Close)
	return s, srv
}

func (s *rotateServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.Method+" "+r.URL.Path)
	if slices.Contains(strings.Split(r.URL.Path, "/"), "secrets") {
		s.t.Errorf("the command read a Secret: %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"forbidden"}`, http.StatusForbidden)
		return
	}
	reply := func(obj any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(obj)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == saveCluster:
		reply(s.cluster)
	case r.Method == http.MethodPut && r.URL.Path == saveCluster:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		q := r.URL.Query()
		put := savePut{path: r.URL.Path, dryRun: q.Get("dryRun") != "", fieldManager: q.Get("fieldManager"), body: body}
		s.puts = append(s.puts, put)
		if !put.dryRun {
			s.cluster = body
			s.written = true
			s.finish(body)
		}
		reply(body)
	case r.Method == http.MethodGet && r.URL.Path == savePlane:
		if s.written && s.planeAfterWrite != 0 {
			http.Error(w, `{"message":"refused"}`, s.planeAfterWrite)
			return
		}
		reply(s.plane)
	case r.Method == http.MethodGet && r.URL.Path == "/v1-rke2-release/release":
		reply(map[string]any{"data": []any{
			map[string]any{"version": "v1.31.4+rke2r1", "serverArgs": map[string]any{}},
			map[string]any{"version": "v1.31.5+rke2r1", "serverArgs": map[string]any{}},
		}})
	case r.Method == http.MethodGet && r.URL.Path == saveMgmt:
		reply(map[string]any{
			"id": "c-m-prod1", "type": "management.cattle.io.cluster",
			"apiVersion": "management.cattle.io/v3", "kind": "Cluster",
			"metadata": map[string]any{"name": "c-m-prod1", "resourceVersion": "9"},
			"status":   map[string]any{"driver": "rke2", "conditions": []any{map[string]any{"type": "Connected", "status": "True"}}},
		})
	case r.Method == http.MethodGet && r.URL.Path == saveSnaps:
		reply(map[string]any{"apiVersion": "rke.cattle.io/v1", "kind": "ETCDSnapshotList", "metadata": map[string]any{"resourceVersion": "1"}, "items": s.snapshots})
	case r.Method == http.MethodGet && r.URL.Path == restoreSnapshotsList:
		reply(map[string]any{"data": s.snapshots})
	case r.Method == http.MethodGet && r.URL.Path == saveList:
		reply(map[string]any{"data": []any{
			map[string]any{"metadata": map[string]any{"name": "prod"}, "spec": s.cluster["spec"]},
			map[string]any{"metadata": map[string]any{"name": "edge"}, "spec": map[string]any{}},
		}})
	default:
		http.NotFound(w, r)
	}
}

// finish records the written request in the status of the RKEControlPlane the
// way Rancher does when its controllers finish it.
func (s *rotateServer) finish(body map[string]any) {
	if s.noFinish {
		return
	}
	rke, _ := body["spec"].(map[string]any)["rkeConfig"].(map[string]any)
	status, _ := s.plane["status"].(map[string]any)
	if req, ok := rke["rotateCertificates"].(map[string]any); ok {
		status["certificateRotationGeneration"] = req["generation"]
	}
	if req, ok := rke["rotateEncryptionKeys"].(map[string]any); ok {
		status["rotateEncryptionKeys"] = req
		status["rotateEncryptionKeysPhase"] = cmp.Or(s.keyPhase, "Done")
	}
}

// setSpec sets a field of spec.rkeConfig of the cluster the server holds.
func (s *rotateServer) setSpec(field string, value any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cluster["spec"].(map[string]any)["rkeConfig"].(map[string]any)[field] = value
}

// setStatus sets a field of the status of the RKEControlPlane the server holds.
func (s *rotateServer) setStatus(field string, value any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plane["status"].(map[string]any)[field] = value
}

func (s *rotateServer) putsOf() []savePut {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.puts)
}

func (s *rotateServer) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.requests
	s.requests = nil
	return out
}

// rotateEnv points the CLI at the server. Not for a parallel test: it sets the
// process environment.
func rotateEnv(t *testing.T) (*rotateServer, *httptest.Server) {
	t.Helper()
	restoreRawArgv(t)
	extraArgsEnv(t)
	s, srv := newRotateServer(t)
	t.Setenv(config.EnvURL, srv.URL)
	t.Setenv(config.EnvCACert, string(pemFromServer(t, srv)))
	return s, srv
}

// rotateField is spec.rkeConfig.<field> of a PUT body.
func rotateField(put savePut, field string) any {
	return put.body["spec"].(map[string]any)["rkeConfig"].(map[string]any)[field]
}

var rotateCertificatesArgv = []string{"cluster", "rotate-certificates", "prod"}

// TestRotateCertificatesPreviewReportsNotReversible asserts the preview of the
// real command run is a server dry-run with reversible false and no write, that
// it writes services [] for every service and reads no Secret although the
// cluster names a cloud credential.
func TestRotateCertificatesPreviewReportsNotReversible(t *testing.T) {
	s, _ := rotateEnv(t)
	stdout, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateCertificatesArgv, []string{"--dry-run", "-o", "json"}))
	require.Zero(t, code, stderr)
	data, warnings := saveEnvelope(t, stdout)
	assert.Equal(t, false, data["reversible"])
	assert.Equal(t, true, data["destructive"])
	assert.Equal(t, "serverDryRun", data["previewSource"])
	assert.NotEmpty(t, warnings)
	puts := s.putsOf()
	require.Len(t, puts, 1)
	assert.True(t, puts[0].dryRun)
	assert.Equal(t, map[string]any{"generation": float64(1), "services": []any{}}, rotateField(puts[0], "rotateCertificates"))
	assert.Nil(t, rotateField(puts[0], "rotateEncryptionKeys"))
}

// TestRotateCertificatesNeedsApplyAndYes asserts --apply without --yes is
// CONFIRMATION_REQUIRED and sends no update.
func TestRotateCertificatesNeedsApplyAndYes(t *testing.T) {
	s, _ := rotateEnv(t)
	_, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateCertificatesArgv, []string{"--apply", "-o", "json"}))
	assert.NotZero(t, code)
	assert.Equal(t, clierr.CodeConfirmationRequired, renderedError(t, "json", stderr).Code)
	for _, put := range s.putsOf() {
		assert.True(t, put.dryRun, "no write without --yes")
	}
}

// TestRotateCertificatesAppliedRun asserts the applied run of the real command
// writes once, sends the field manager on every PUT, writes the services typed
// in their order, waits until the status of the RKEControlPlane reports the
// generation, has no phase in its result and reads no Secret.
func TestRotateCertificatesAppliedRun(t *testing.T) {
	s, _ := rotateEnv(t)
	stdout, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateCertificatesArgv, []string{"--service", "kubelet", "--service", "etcd", "--apply", "--yes", "-o", "json"}))
	require.Zero(t, code, stderr)
	data, _ := saveEnvelope(t, stdout)
	assert.Equal(t, true, data["waited"])
	assert.Equal(t, true, data["written"])
	assert.Equal(t, "spec.rkeConfig.rotateCertificates", data["field"])
	assert.Equal(t, float64(1), data["generation"])
	assert.Equal(t, []any{"kubelet", "etcd"}, data["services"])
	assert.Equal(t, "c-m-prod1", data["clusterId"])
	assert.NotContains(t, data, "phase")

	puts := s.putsOf()
	require.Len(t, puts, 2)
	assert.True(t, puts[0].dryRun)
	assert.False(t, puts[1].dryRun)
	for _, put := range puts {
		assert.Equal(t, "cli.rancher.io", put.fieldManager)
		assert.Equal(t, map[string]any{"generation": float64(1), "services": []any{"kubelet", "etcd"}}, rotateField(put, "rotateCertificates"))
	}
}

// TestRotateCertificatesRefusesBeforeAnyRequest asserts a --service value
// outside the flag's values, supervisor, an empty value, a service typed twice
// and --wait=false with --timeout are VALIDATION refusals with no request.
func TestRotateCertificatesRefusesBeforeAnyRequest(t *testing.T) {
	s, _ := rotateEnv(t)
	rows := map[string][]string{
		"unknown service":    {"--service", "bogus"},
		"supervisor":         {"--service", "supervisor"},
		"empty service":      {"--service", ""},
		"service twice":      {"--service", "etcd", "--service", "etcd"},
		"wait false timeout": {"--wait=false", "--timeout", "5m"},
	}
	for name, extra := range rows {
		s.take()
		_, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateCertificatesArgv, extra, []string{"--dry-run", "-o", "json"}))
		assert.NotZero(t, code, name)
		assert.Equal(t, clierr.CodeValidation, renderedError(t, "json", stderr).Code, name)
		assert.Empty(t, s.take(), name+": no request")
	}
}

// TestRotateCertificatesRefusesAServiceOfTheOtherDistribution asserts a K3s
// service on an RKE2 cluster is a VALIDATION refusal that lists the services
// of the cluster, with no update sent.
func TestRotateCertificatesRefusesAServiceOfTheOtherDistribution(t *testing.T) {
	s, _ := rotateEnv(t)
	_, stderr, code := runBounded(t, newRoot(t), slices.Concat(rotateCertificatesArgv, []string{"--service", "k3s-server", "--dry-run", "-o", "json"}))
	require.NotZero(t, code)
	refusal := renderedError(t, "json", stderr)
	assert.Equal(t, clierr.CodeValidation, refusal.Code)
	assert.Contains(t, refusal.Message, "cluster prod runs RKE2; it has no service k3s-server")
	assert.Empty(t, s.putsOf())
}

// TestRotateCertificatesWaitStates asserts how the real command ends when
// Rancher finishes the request, never finishes it, or the read of the
// RKEControlPlane is refused or fails after the write: with --wait=false the
// result says the request was accepted; the refusal of the read is a warning
// with exit 0 and no wait; a missing RKEControlPlane and the timeout are
// committed, not retryable errors whose hint is the same command with --dry-run
// (for a deleted cluster, get provisioning-clusters).
func TestRotateCertificatesWaitStates(t *testing.T) {
	apply := slices.Concat(rotateCertificatesArgv, []string{"--apply", "--yes", "-o", "json"})
	t.Run("no wait", func(t *testing.T) {
		s, _ := rotateEnv(t)
		stdout, stderr, code := runBounded(t, newRoot(t), slices.Concat(apply, []string{"--wait=false"}))
		require.Zero(t, code, stderr)
		data, _ := saveEnvelope(t, stdout)
		assert.Equal(t, false, data["waited"])
		assert.Equal(t, true, data["written"])
		assert.Len(t, s.putsOf(), 2)
	})
	t.Run("read refused after the write", func(t *testing.T) {
		s, _ := rotateEnv(t)
		s.planeAfterWrite = http.StatusForbidden
		stdout, stderr, code := runBounded(t, newRoot(t), apply)
		require.Zero(t, code, stderr)
		data, warnings := saveEnvelope(t, stdout)
		assert.Equal(t, false, data["waited"])
		assert.True(t, slices.ContainsFunc(warnings, func(w string) bool {
			return strings.Contains(w, "your access to the RKEControlPlane of cluster prod ended after the certificate rotation request")
		}), "%v", warnings)
	})
	for name, row := range map[string]struct {
		setup   func(*rotateServer)
		extra   []string
		deleted bool
	}{
		"object gone after the write": {setup: func(s *rotateServer) { s.planeAfterWrite = http.StatusNotFound }, deleted: true},
		"timeout":                     {setup: func(s *rotateServer) { s.noFinish = true }, extra: []string{"--timeout", "50ms"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := rotateEnv(t)
			row.setup(s)
			_, stderr, code := runBounded(t, newRoot(t), slices.Concat(apply, row.extra))
			require.NotZero(t, code)
			refusal := renderedError(t, "json", stderr)
			assert.Equal(t, clierr.CodeGeneric, refusal.Code)
			require.NotEmpty(t, refusal.Hint)
			if row.deleted {
				assert.Contains(t, refusal.Hint, "get provisioning-clusters")
			} else {
				_, words := hintCommand(t, refusal.Hint)
				assert.Equal(t, []string{"cluster", "rotate-certificates", "prod", "--dry-run"}, words)
			}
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

// rotateRunningRows is one row for every kind of operation Rancher runs on a
// cluster: the state of the server while it runs, and the hint of the refusal
// each other command gives.
var rotateRunningRows = map[clusterops.OperationKind]struct {
	setup func(*rotateServer)
	hint  []string
}{
	clusterops.OperationSnapshot: {
		setup: func(s *rotateServer) { s.setSpec("etcdSnapshotCreate", map[string]any{"generation": 1}) },
		hint:  []string{"cluster", "save-etcd-snapshot", "prod", "--dry-run"},
	},
	clusterops.OperationRestore: {
		setup: func(s *rotateServer) {
			s.setSpec("etcdSnapshotRestore", map[string]any{"name": "snap-1", "generation": 1, "restoreRKEConfig": "all"})
		},
		hint: []string{"cluster", "restore-etcd-snapshot", "prod", "--snapshot", "snap-1", "--restore-mode", "all", "--dry-run"},
	},
	clusterops.OperationCertificateRotation: {
		setup: func(s *rotateServer) {
			s.setSpec("rotateCertificates", map[string]any{"generation": 1, "services": []any{"kubelet", "etcd"}})
		},
		hint: []string{"cluster", "rotate-certificates", "prod", "--service", "kubelet", "--service", "etcd", "--dry-run"},
	},
	clusterops.OperationEncryptionKeyRotation: {
		setup: func(s *rotateServer) { s.setSpec("rotateEncryptionKeys", map[string]any{"generation": 1}) },
		hint:  []string{"cluster", "rotate-encryption-keys", "prod", "--dry-run"},
	},
	clusterops.OperationUpgrade: {
		setup: func(s *rotateServer) {
			s.setStatus("appliedSpec", map[string]any{"kubernetesVersion": "v1.31.3+rke2r1"})
		},
		hint: []string{"cluster", "upgrade", "prod", "--k8s-version", "v1.31.4+rke2r1", "--dry-run"},
	},
}

// TestEveryRunningOperationIsRefusedWithACommandThatWaits asserts, for every
// kind of operation Rancher runs on a cluster, that cluster save-etcd-snapshot
// (cluster restore-etcd-snapshot for a running etcd snapshot) and cluster
// rotate-encryption-keys (cluster rotate-certificates for a running encryption
// key rotation) refuse it with a retryable GENERIC error, except the restore,
// whose refusal is not retryable, and with a hint that is a command of the
// schema manifest with only flags that command declares, ending --dry-run, and
// that running the hint previews the waiting run.
func TestEveryRunningOperationIsRefusedWithACommandThatWaits(t *testing.T) {
	for _, kind := range []clusterops.OperationKind{clusterops.OperationSnapshot, clusterops.OperationRestore, clusterops.OperationCertificateRotation, clusterops.OperationEncryptionKeyRotation, clusterops.OperationUpgrade} {
		row, ok := rotateRunningRows[kind]
		require.True(t, ok, "no row for %s", kind)
		refused := [][]string{{"cluster", "save-etcd-snapshot", "prod"}, {"cluster", "rotate-encryption-keys", "prod"}}
		if kind == clusterops.OperationSnapshot {
			refused[0] = []string{"cluster", "restore-etcd-snapshot", "prod", "--snapshot", "snap-1"}
		}
		if kind == clusterops.OperationEncryptionKeyRotation {
			refused[1] = []string{"cluster", "rotate-certificates", "prod"}
		}
		for _, argv := range refused {
			t.Run(string(kind)+" refuses "+argv[1], func(t *testing.T) {
				s, _ := rotateEnv(t)
				row.setup(s)
				_, stderr, code := runBounded(t, newRoot(t), slices.Concat(argv, []string{"--dry-run", "-o", "json"}))
				require.NotZero(t, code)
				refusal := renderedError(t, "json", stderr)
				assert.Equal(t, clierr.CodeGeneric, refusal.Code)
				var retry struct {
					Data struct {
						Error struct {
							Retryable bool `json:"retryable"`
						} `json:"error"`
					} `json:"data"`
				}
				require.NoError(t, json.Unmarshal([]byte(stderr), &retry), "stderr: %s", stderr)
				assert.Equal(t, kind != clusterops.OperationRestore, retry.Data.Error.Retryable)
				require.NotEmpty(t, refusal.Hint)
				command, words := hintCommand(t, refusal.Hint)
				assert.Equal(t, strings.Join(row.hint[:2], " "), command.Describe().Name)
				declared := declaredFlags(command)
				for _, word := range words {
					if flag, ok := strings.CutPrefix(word, "--"); ok && flag != "dry-run" {
						assert.Contains(t, declared, flag, "the hint has a flag the command does not declare: %s", refusal.Hint)
					}
				}
				assert.Equal(t, "--dry-run", words[len(words)-1])
				assert.Equal(t, row.hint, words)

				stdout, stderr, code := runBounded(t, newRoot(t), slices.Concat(words, []string{"-o", "json"}))
				require.Zero(t, code, stderr)
				data, warnings := saveEnvelope(t, stdout)
				assert.Equal(t, false, data["reversible"])
				waiting := string(kind) + " of cluster prod is in progress"
				if kind == clusterops.OperationUpgrade {
					waiting = "its upgrade is not finished"
				}
				assert.True(t, slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, waiting) }), "%v", warnings)
			})
		}
	}
}

// TestRotateCertificatesCompletionReadsNoSecret asserts the TAB callback of
// the <cluster> and --service sites offers only what the command accepts, with
// the requests it needs and no read of a Secret: the <cluster> from one Steve
// request, --service from the provisioning Cluster, without the services
// typed.
func TestRotateCertificatesCompletionReadsNoSecret(t *testing.T) {
	s, srv := rotateEnv(t)
	completionFixture(t, srv.URL, true)
	t.Setenv(config.EnvCACert, string(pemFromServer(t, srv)))
	s.take()
	got := runCompletion(t, []string{"cluster", "rotate-certificates"}, "")
	assert.Equal(t, []string{"prod"}, got)
	assert.Equal(t, []string{"GET " + saveList}, s.take())

	got = runCompletion(t, []string{"cluster", "rotate-certificates", "prod", "--service", "etcd", "--service"}, "")
	assert.NotContains(t, got, "etcd")
	assert.NotContains(t, got, "supervisor")
	assert.NotContains(t, got, "k3s-server")
	assert.Contains(t, got, "kubelet")
	assert.Equal(t, []string{"GET " + saveCluster}, s.take())
}
