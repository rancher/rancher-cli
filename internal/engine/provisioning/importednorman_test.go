package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const normanClusterID = "c-m-edge1"

// localProxyRefusal is the error the local cluster's client gives for an update
// of the management Cluster that Rancher's proxy refuses with an empty body.
func localProxyRefusal() error {
	return clierr.FromResponse("", http.MethodPut, http.StatusForbidden, nil, &clierr.Request{
		Verb: "update", Group: "management.cattle.io", Resource: "clusters", Name: normanClusterID, Cluster: engine.LocalCluster,
	})
}

// normanLocal is the local client of the Norman path tests: the fixture's
// client, whose updates get the answers a test sets, and an access review that
// allows only update on clusters.management.cattle.io c-m-edge1 and counts
// the reviews.
type normanLocal struct {
	*upgradeClient
	// dryRunErr answers every dry-run update and updateErr every update that
	// is not a dry run; nil lets it through.
	dryRunErr, updateErr error
	// denyReview makes the review answer allowed false; reviewErr is the
	// review's transport error; reviewStatus, when not 0, is its refused
	// status, with reviewMapped.
	denyReview   bool
	reviewErr    error
	reviewStatus int
	reviewMapped *clierr.Error
	mu           sync.Mutex
	reviews      []map[string]any
}

func (c *normanLocal) Update(ctx context.Context, gvr schema.GroupVersionResource, ns string, obj *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	if dryRun && c.dryRunErr != nil {
		return nil, c.dryRunErr
	}
	if !dryRun && c.updateErr != nil {
		return nil, c.updateErr
	}
	return c.upgradeClient.Update(ctx, gvr, ns, obj, dryRun)
}

func (c *normanLocal) PostReview(_ context.Context, req engine.ReviewRequest) (engine.ReviewResponse, error) {
	attrs, _, _ := unstructured.NestedMap(req.Object.Object, "spec", "resourceAttributes")
	c.mu.Lock()
	c.reviews = append(c.reviews, attrs)
	c.mu.Unlock()
	if c.reviewErr != nil {
		return engine.ReviewResponse{}, c.reviewErr
	}
	if c.reviewStatus != 0 {
		return engine.ReviewResponse{Status: c.reviewStatus, Mapped: c.reviewMapped}, nil
	}
	want := map[string]any{"group": "management.cattle.io", "resource": "clusters", "verb": "update", "name": normanClusterID}
	allowed := !c.denyReview && req.Kind == engine.ReviewSelfSubjectAccess && assert.ObjectsAreEqual(want, attrs)
	return engine.ReviewResponse{Status: http.StatusCreated, Object: &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"allowed": allowed},
	}}}, nil
}

func (c *normanLocal) reviewCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.reviews)
}

// normanFactory is the fixture's factory with the local cluster served by a
// normanLocal.
type normanFactory struct {
	upgradeFactory
	proxy *normanLocal
}

func (f normanFactory) Cluster(ctx context.Context, id string) (engine.ClusterClient, error) {
	if id == engine.LocalCluster {
		*f.ids = append(*f.ids, id)
		return f.proxy, nil
	}
	return f.upgradeFactory.Cluster(ctx, id)
}

func (f normanFactory) ImpersonatedCluster(ctx context.Context, id string, _ engine.Impersonation) (engine.ClusterClient, error) {
	return f.Cluster(ctx, id)
}

// fakeNormanClusters is the Norman cluster client of the tests: it records the
// id and the decoded JSON body of each update, runs onPut, and returns err.
type fakeNormanClusters struct {
	mu     sync.Mutex
	ids    []string
	bodies []map[string]any
	err    error
	onPut  func()
}

func (f *fakeNormanClusters) NormanClusters() (engine.NormanClusterClient, error) { return f, nil }

func (f *fakeNormanClusters) UpdateCluster(_ context.Context, id string, body engine.NormanClusterBody) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	f.mu.Lock()
	f.ids = append(f.ids, id)
	f.bodies = append(f.bodies, doc)
	onPut := f.onPut
	f.mu.Unlock()
	if onPut != nil {
		onPut()
	}
	return f.err
}

func (f *fakeNormanClusters) puts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ids)
}

type normanFixture struct {
	*upgradeFixture
	proxy  *normanLocal
	norman *fakeNormanClusters
	roots  engine.RootClientFactory
}

// newNormanFixture is the upgrade fixture with a local client whose dry-run
// update Rancher's proxy refuses with an empty body.
func newNormanFixture(t *testing.T) *normanFixture {
	t.Helper()
	f := newUpgradeFixture(t)
	return &normanFixture{
		upgradeFixture: f,
		proxy:          &normanLocal{upgradeClient: f.local, dryRunErr: localProxyRefusal()},
		norman:         &fakeNormanClusters{},
		roots:          fakeRootFactory{rc: classifiedRoot{srv: f.srv}},
	}
}

func (f *normanFixture) clients() normanFactory {
	return normanFactory{upgradeFactory: f.factory, proxy: f.proxy}
}

func (f *normanFixture) planNormanUpgrade(t *testing.T, version string, extra ...string) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	return NewUpgrade(f.clients(), f.roots, f.norman).(runtime.MutatingCommand).Plan(t.Context(), upgradeInput("edge", version, extra...))
}

func (f *normanFixture) planNormanStrategy(t *testing.T, pairs ...string) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	return NewUpgradeStrategy(f.clients(), f.roots, f.norman).(runtime.MutatingCommand).Plan(t.Context(), strategyInput("edge", pairs...))
}

// normanVersion is the release of distro at patch 1.31.<patch>.
func normanVersion(distro, patch string) string {
	if distro == "k3s" {
		return "v1.31." + patch + "+k3s1"
	}
	return "v1.31." + patch + "+rke2r1"
}

// normanStrategy is an imported cluster's upgrade strategy: one node of each
// role at a time, no drain.
func normanStrategy() map[string]any {
	return map[string]any{"serverConcurrency": int64(1), "workerConcurrency": int64(1), "drainServerNodes": false, "drainWorkerNodes": false}
}

// normanManagement is the management Cluster c-m-edge1 of an imported cluster
// of distro at v1.31.4, with the display name, two annotations of its own, the
// version management annotation when annotation is not nil, and the upgrade
// strategy when strategy is not nil.
func normanManagement(distro, displayName, resourceVersion string, annotation *string, strategy map[string]any) *unstructured.Unstructured {
	version := normanVersion(distro, "4")
	annotations := map[string]any{"field.cattle.io/creatorId": "u-owner", "example.io/team": "edge"}
	if annotation != nil {
		annotations[versionManagementAnnotation] = *annotation
	}
	config := map[string]any{"kubernetesVersion": version, "upgradeUnrelated": "keep"}
	if strategy != nil {
		config[distro+"upgradeStrategy"] = strategy
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "Cluster",
		"metadata": map[string]any{"name": normanClusterID, "resourceVersion": resourceVersion, "generation": int64(2), "annotations": annotations},
		"spec":     map[string]any{"displayName": displayName, "description": "edge sites", distro + "Config": config},
		"status": map[string]any{
			"driver": distro, "version": map[string]any{"gitVersion": version},
			"conditions": []any{map[string]any{"type": "Upgraded", "status": "True"}},
		},
	}}
}

// importedNorman stores the imported cluster edge: its provisioning Cluster in
// the local cluster and its management Cluster in Steve, and the setting that
// lets the command add the version management annotation when it has none.
func (f *normanFixture) importedNorman(distro string, annotation *string, strategy map[string]any) *unstructured.Unstructured {
	m := normanManagement(distro, "Edge", "9", annotation, strategy)
	f.local.put(provisioningClusterGVR, "fleet-default", "edge", importedProvisioning())
	f.steve.set(m)
	if annotation == nil {
		f.putVersionManagementSetting("true")
	}
	return m
}

// secondRead stores in Steve, for the read before the request, m with another
// display name and one more annotation, and the same resourceVersion, as
// Steve's cache can serve it.
func (f *normanFixture) secondRead(m *unstructured.Unstructured) *unstructured.Unstructured {
	second := m.DeepCopy()
	_ = unstructured.SetNestedField(second.Object, "Edge Sites", "spec", "displayName")
	annotations := second.GetAnnotations()
	annotations["example.io/added"] = "later"
	second.SetAnnotations(annotations)
	f.steve.set(second)
	return second
}

// jsonValue is v as it reads after a JSON round trip.
func jsonValue(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	var out any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// prune removes the value at keys from m and every map that is then empty.
func prune(m map[string]any, keys []string) {
	if len(keys) == 1 {
		delete(m, keys[0])
		return
	}
	child, ok := m[keys[0]].(map[string]any)
	if !ok {
		return
	}
	prune(child, keys[1:])
	if len(child) == 0 {
		delete(m, keys[0])
	}
}

// TestNormanBodyCarriesTheDiffTheNameAndTheAnnotationsOnlyWhenTheCommandSetsOne
// asserts the Norman request body over every case the two commands build, for
// k3s and rke2: its keys are name, the distribution's config and annotations
// only; annotations is there exactly when the diff sets an annotation, and
// then equals the annotations of the read before the request plus the one
// key; name is the display name of that read, which differs from the first
// read; each leaf under the config is one diff entry or, when the diff does
// not set it, the kubernetesVersion of the read before the request, and each
// diff entry under the config has its leaf. A strategy map absent from the
// read is sent as the one map the diff holds.
func TestNormanBodyCarriesTheDiffTheNameAndTheAnnotationsOnlyWhenTheCommandSetsOne(t *testing.T) {
	t.Parallel()
	yes := "true"
	type row struct {
		name       string
		annotation *string
		strategy   map[string]any
		plan       func(f *normanFixture, distro string) (safety.Effect, runtime.ExecuteFunc, error)
	}
	upgrade := func(f *normanFixture, distro string) (safety.Effect, runtime.ExecuteFunc, error) {
		return f.planNormanUpgrade(t, normanVersion(distro, "5"), "wait", "false")
	}
	strategy := func(pairs ...string) func(*normanFixture, string) (safety.Effect, runtime.ExecuteFunc, error) {
		return func(f *normanFixture, _ string) (safety.Effect, runtime.ExecuteFunc, error) {
			return f.planNormanStrategy(t, pairs...)
		}
	}
	rows := []row{
		{"upgrade with the annotation set", &yes, normanStrategy(), upgrade},
		{"upgrade that adds the annotation", nil, normanStrategy(), upgrade},
	}
	for _, pairs := range [][]string{
		{"control-plane-concurrency", "2"}, {"worker-concurrency", "3"},
		{"control-plane-drain", "true"}, {"worker-drain", "true"},
		{"control-plane-concurrency", "2", "worker-drain", "true"},
	} {
		label := "set-upgrade-strategy --" + strings.Join(pairs, " ")
		rows = append(rows,
			row{label + " with the annotation set", &yes, normanStrategy(), strategy(pairs...)},
			row{label + " that adds the annotation", nil, normanStrategy(), strategy(pairs...)})
	}
	rows = append(rows, row{"set-upgrade-strategy of a cluster with no strategy", &yes, nil, strategy("worker-concurrency", "3")})
	for _, distro := range []string{"k3s", "rke2"} {
		for _, tc := range rows {
			t.Run(distro+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				f := newNormanFixture(t)
				m := f.importedNorman(distro, tc.annotation, tc.strategy)
				eff, exec, err := tc.plan(f, distro)
				require.NoError(t, err)
				require.Equal(t, safety.WriteViaNormanAPI, eff.WriteVia)
				require.NotEmpty(t, eff.Diff)
				second := f.secondRead(m)
				_, err = exec(t.Context())
				require.NoError(t, err)
				require.Equal(t, 1, f.norman.puts(), "one request")
				assert.Equal(t, []string{normanClusterID}, f.norman.ids)
				body := f.norman.bodies[0]
				configKey := distro + "Config"
				for key := range body {
					assert.Contains(t, []string{"name", configKey, "annotations"}, key, "a key of the body")
				}
				assert.Equal(t, "Edge Sites", body["name"], "the display name of the read before the request")
				setsAnnotation, setsVersion := false, false
				config, _ := body[configKey].(map[string]any)
				config = jsonValue(t, config).(map[string]any)
				for _, e := range eff.Diff {
					keys := engine.SplitPointer(e.Path)
					if e.Path == versionManagementPointer {
						setsAnnotation = true
						continue
					}
					require.Greater(t, len(keys), 2, e.Path)
					require.Equal(t, []string{"spec", configKey}, keys[:2], "a diff entry outside the config: %s", e.Path)
					var got any = config
					for _, k := range keys[2:] {
						next, ok := got.(map[string]any)
						require.True(t, ok, "%s has no leaf in the body", e.Path)
						got = next[k]
					}
					assert.Equal(t, jsonValue(t, e.To), got, "the leaf of %s", e.Path)
					prune(config, keys[2:])
					setsVersion = setsVersion || e.Path == "/spec/"+configKey+"/kubernetesVersion"
				}
				if !setsVersion {
					version, _, _ := unstructured.NestedString(second.Object, "spec", configKey, "kubernetesVersion")
					assert.Equal(t, version, config["kubernetesVersion"], "the kubernetesVersion of the read before the request")
					delete(config, "kubernetesVersion")
				}
				assert.Empty(t, config, "every leaf under %s is a diff entry or the kubernetesVersion", configKey)
				annotations, has := body["annotations"]
				assert.Equal(t, setsAnnotation, has, "annotations only when the diff sets one")
				if setsAnnotation {
					want := map[string]any{}
					for k, v := range second.GetAnnotations() {
						want[k] = v
					}
					want[versionManagementAnnotation] = "system-default"
					assert.Equal(t, want, annotations, "every annotation of the read before the request, and the one key")
				}
			})
		}
	}
}

// TestNormanBodyCarriesTheKubernetesVersion asserts that set-upgrade-strategy
// sends the kubernetesVersion of the read before the request, not that of the
// read of Plan with the same resourceVersion, that a body with no change under
// the distribution's config has no config, and that a cluster with no
// kubernetesVersion is refused with nothing sent.
func TestNormanBodyCarriesTheKubernetesVersion(t *testing.T) {
	t.Parallel()
	yes := "true"
	for _, distro := range []string{"k3s", "rke2"} {
		configKey := distro + "Config"
		t.Run(distro+" the version of the read before the request", func(t *testing.T) {
			t.Parallel()
			f := newNormanFixture(t)
			m := f.importedNorman(distro, &yes, normanStrategy())
			_, exec, err := f.planNormanStrategy(t, "worker-concurrency", "3")
			require.NoError(t, err)
			f.steve.set(setField(t, m, normanVersion(distro, "6"), "spec", configKey, "kubernetesVersion"))
			_, err = exec(t.Context())
			require.NoError(t, err)
			require.Equal(t, 1, f.norman.puts())
			config, _ := f.norman.bodies[0][configKey].(map[string]any)
			assert.Equal(t, normanVersion(distro, "6"), config["kubernetesVersion"])
		})
		t.Run(distro+" a cluster with no kubernetesVersion", func(t *testing.T) {
			t.Parallel()
			f := newNormanFixture(t)
			m := f.importedNorman(distro, &yes, normanStrategy())
			_, exec, err := f.planNormanStrategy(t, "worker-concurrency", "3")
			require.NoError(t, err)
			unversioned := m.DeepCopy()
			unstructured.RemoveNestedField(unversioned.Object, "spec", configKey, "kubernetesVersion")
			f.steve.set(unversioned)
			_, err = exec(t.Context())
			ce := asCode(t, err)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.False(t, ce.Retryable)
			assert.Equal(t, "internal error: cluster c-m-edge1 has no spec."+configKey+".kubernetesVersion, which the update through Rancher's Norman API needs", ce.Message)
			assert.Zero(t, f.norman.puts(), "nothing sent")
		})
	}
	t.Run("a body with no change under the config", func(t *testing.T) {
		t.Parallel()
		read := normanManagement("k3s", "Edge", "9", nil, normanStrategy())
		body, err := normanClusterBody([]safety.DiffEntry{{Path: versionManagementPointer, To: "system-default"}}, "k3s", read)
		require.NoError(t, err)
		assert.Empty(t, body.Changes)
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		var doc map[string]any
		require.NoError(t, json.Unmarshal(raw, &doc))
		assert.NotContains(t, doc, "k3sConfig")
	})
}

// TestNormanBodyRefusals asserts the body builder refuses, before any request,
// a diff entry outside the config and the version management annotation, a
// diff entry that removes a field, the config as a whole and a cluster with no
// display name.
func TestNormanBodyRefusals(t *testing.T) {
	t.Parallel()
	read := normanManagement("k3s", "Edge", "9", nil, normanStrategy())
	unnamed := normanManagement("k3s", "", "9", nil, normanStrategy())
	change := safety.DiffEntry{Path: "/spec/k3sConfig/kubernetesVersion", From: "v1.31.4+k3s1", To: "v1.31.5+k3s1"}
	outside := func(path string) string {
		return "internal error: the update of cluster c-m-edge1 changes " + path + ", which the update through Rancher's Norman API does not send"
	}
	for _, tc := range []struct {
		name string
		diff []safety.DiffEntry
		read *unstructured.Unstructured
		want string
	}{
		{"another path", []safety.DiffEntry{change, {Path: "/spec/displayName", From: "Edge", To: "Other"}}, read, outside("/spec/displayName")},
		{"another annotation", []safety.DiffEntry{{Path: "/metadata/annotations/example.io~1team", From: "edge", To: "core"}}, read, outside("/metadata/annotations/example.io~1team")},
		{"a removal", []safety.DiffEntry{{Path: "/spec/k3sConfig/k3supgradeStrategy/drainServerNodes", From: false, To: nil}}, read, outside("/spec/k3sConfig/k3supgradeStrategy/drainServerNodes")},
		{"the config as a whole", []safety.DiffEntry{{Path: "/spec/k3sConfig", From: nil, To: map[string]any{"kubernetesVersion": "v1.31.5+k3s1"}}}, read, outside("/spec/k3sConfig")},
		{"the config of the other distribution", []safety.DiffEntry{{Path: "/spec/rke2Config/kubernetesVersion", From: "a", To: "b"}}, read, outside("/spec/rke2Config/kubernetesVersion")},
		{"no display name", []safety.DiffEntry{change}, unnamed, "internal error: cluster c-m-edge1 has no spec.displayName, which the update through Rancher's Norman API needs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := normanClusterBody(tc.diff, "k3s", tc.read)
			ce := asCode(t, err)
			assert.Equal(t, clierr.CodeGeneric, ce.Code)
			assert.False(t, ce.Retryable)
			assert.Equal(t, tc.want, ce.Message)
		})
	}
}

// normanCommand is one of the two commands, planned on the fixture's imported
// rke2 cluster with the annotation set.
type normanCommand struct {
	name string
	plan func(t *testing.T, f *normanFixture) (safety.Effect, runtime.ExecuteFunc, error)
}

var normanCommands = []normanCommand{
	{"cluster upgrade", func(t *testing.T, f *normanFixture) (safety.Effect, runtime.ExecuteFunc, error) {
		t.Helper()
		return f.planNormanUpgrade(t, normanVersion("rke2", "5"), "wait", "false")
	}},
	{"cluster set-upgrade-strategy", func(t *testing.T, f *normanFixture) (safety.Effect, runtime.ExecuteFunc, error) {
		t.Helper()
		return f.planNormanStrategy(t, "worker-concurrency", "3")
	}},
}

// TestNormanPathIsChosenOnlyByTheLocalProxyRefusalAndTheReview asserts, for
// both commands, that the Norman path is taken only when the local cluster's
// proxy refused the dry-run update with no reason and the access review
// allows update on the management Cluster: a dry-run that passes, a 403 with a
// Kubernetes Status, an admission 403 and any other error keep today's
// path or error with no review; a review that does not allow adds two
// sentences to today's RBAC error; a review that fails is that error. A
// provisioned cluster takes no review, and a 403 on the real update after a
// passing dry-run stays RBAC. No row sends a Norman request from Plan.
func TestNormanPathIsChosenOnlyByTheLocalProxyRefusalAndTheReview(t *testing.T) {
	t.Parallel()
	yes := "true"
	clusters := schema.GroupResource{Group: "management.cattle.io", Resource: "clusters"}
	req := &clierr.Request{Verb: "update", Group: "management.cattle.io", Resource: "clusters", Name: normanClusterID, Cluster: engine.LocalCluster}
	rbacStatus := clierr.FromStatus(apierrors.NewForbidden(clusters, normanClusterID, errors.New("user cannot update")), req)
	admission := clierr.FromStatus(apierrors.NewForbidden(clusters, normanClusterID, errors.New("exceeded quota: q, requested: pods=1, used: pods=1, limited: pods=1")), req)
	refusal := localProxyRefusal()
	reviewTransport := clierr.New(clierr.CodeGeneric, "the access review could not be sent: connection reset")
	reviewMapped := clierr.New(clierr.CodeRBAC, "the access review was refused")
	for _, cmd := range normanCommands {
		for _, tc := range []struct {
			name      string
			dryRunErr error
			setup     func(f *normanFixture)
			// wantErr is the error Plan returns; nil for a Plan that passes.
			wantErr     error
			wantMessage string
			wantNorman  bool
			wantReviews int
		}{
			{name: "a dry-run that passes", wantReviews: 0},
			{name: "a 403 with a Kubernetes Status", dryRunErr: rbacStatus, wantErr: rbacStatus},
			{name: "an admission 403", dryRunErr: admission, wantErr: admission},
			{name: "a 404", dryRunErr: clierr.FromResponse("", http.MethodPut, http.StatusNotFound, nil, req)},
			{name: "a 409", dryRunErr: clierr.FromResponse("", http.MethodPut, http.StatusConflict, nil, req)},
			{name: "a 422", dryRunErr: clierr.FromResponse("", http.MethodPut, http.StatusUnprocessableEntity, nil, req)},
			{name: "a 500", dryRunErr: clierr.FromResponse("", http.MethodPut, http.StatusInternalServerError, nil, req)},
			{name: "a transport error", dryRunErr: clierr.New(clierr.CodeGeneric, "connection refused")},
			{name: "the local proxy refusal and a review that allows", dryRunErr: refusal, wantNorman: true, wantReviews: 1},
			{name: "the local proxy refusal and a review that does not allow", dryRunErr: refusal,
				setup:       func(f *normanFixture) { f.proxy.denyReview = true },
				wantMessage: clierr.From(refusal).Message + ". The local cluster's access review does not allow update on clusters.management.cattle.io c-m-edge1 either. The Cluster Owner role grants it.",
				wantReviews: 1},
			{name: "the local proxy refusal and a review that fails", dryRunErr: refusal,
				setup: func(f *normanFixture) { f.proxy.reviewErr = reviewTransport }, wantErr: reviewTransport, wantReviews: 1},
			{name: "the local proxy refusal and a review the server refuses", dryRunErr: refusal,
				setup: func(f *normanFixture) {
					f.proxy.reviewStatus, f.proxy.reviewMapped = http.StatusForbidden, reviewMapped
				}, wantErr: reviewMapped, wantReviews: 1},
		} {
			t.Run(cmd.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				f := newNormanFixture(t)
				f.importedNorman("rke2", &yes, normanStrategy())
				f.proxy.dryRunErr = tc.dryRunErr
				if tc.setup != nil {
					tc.setup(f)
				}
				eff, _, err := cmd.plan(t, f)
				assert.Equal(t, tc.wantReviews, f.proxy.reviewCount(), "access reviews")
				assert.Zero(t, f.norman.puts(), "Plan sends nothing to Norman")
				switch {
				case tc.wantNorman:
					require.NoError(t, err)
					assert.Equal(t, safety.PreviewServerReads, eff.PreviewSource)
					assert.Equal(t, safety.WriteViaNormanAPI, eff.WriteVia)
				case tc.wantMessage != "":
					ce := asCode(t, err)
					assert.Equal(t, clierr.CodeRBAC, ce.Code)
					assert.Equal(t, tc.wantMessage, ce.Message)
					assert.True(t, clierr.LocalProxyRefused(ce), "the error keeps what LocalProxyRefused reads")
					status, ok := clierr.HTTPStatus(ce)
					assert.True(t, ok)
					assert.Equal(t, http.StatusForbidden, status, "the error keeps its cause")
				case tc.dryRunErr == nil:
					require.NoError(t, err)
					assert.Equal(t, safety.PreviewServerDryRun, eff.PreviewSource)
					assert.Equal(t, safety.WriteViaKubernetesAPI, eff.WriteVia)
				case tc.wantErr != nil:
					assert.Same(t, tc.wantErr, err)
				default:
					assert.Same(t, tc.dryRunErr, err)
				}
			})
		}
		t.Run(cmd.name+" a 403 on the update after a passing dry-run", func(t *testing.T) {
			t.Parallel()
			f := newNormanFixture(t)
			f.importedNorman("rke2", &yes, normanStrategy())
			f.proxy.dryRunErr, f.proxy.updateErr = nil, refusal
			eff, exec, err := cmd.plan(t, f)
			require.NoError(t, err)
			assert.Equal(t, safety.WriteViaKubernetesAPI, eff.WriteVia)
			_, err = exec(t.Context())
			assert.Equal(t, clierr.CodeRBAC, asCode(t, err).Code)
			assert.Zero(t, f.proxy.reviewCount())
			assert.Zero(t, f.norman.puts())
		})
	}
	t.Run("a provisioned cluster whose dry-run gets the local proxy refusal", func(t *testing.T) {
		t.Parallel()
		f := newNormanFixture(t)
		f.provisioned("v1.31.4+rke2r1")
		_, _, err := NewUpgrade(f.clients(), f.roots, f.norman).(runtime.MutatingCommand).Plan(t.Context(), upgradeInput("prod", "v1.31.5+rke2r1"))
		assert.Same(t, f.proxy.dryRunErr, err)
		assert.Zero(t, f.proxy.reviewCount())
		assert.Zero(t, f.norman.puts())
	})
	t.Run("a provisioned cluster's strategy whose dry-run gets the local proxy refusal", func(t *testing.T) {
		t.Parallel()
		f := newNormanFixture(t)
		f.putProvisioned(provisionedWith(nil))
		f.local.put(rkeControlPlaneGVR, "fleet-default", "prod", &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{}}})
		_, _, err := NewUpgradeStrategy(f.clients(), f.roots, f.norman).(runtime.MutatingCommand).Plan(t.Context(), strategyInput("prod", "worker-concurrency", "3"))
		assert.Same(t, f.proxy.dryRunErr, err)
		assert.Zero(t, f.proxy.reviewCount())
		assert.Zero(t, f.norman.puts())
	})
}

// TestNormanEffect asserts the Effect of the Norman path: built from the
// Steve read with its resourceVersion, previewSource serverReads, writeVia
// normanAPI, no conflict detection, the target and the display values of the
// Kubernetes path, and the warnings of the Norman path before the command's
// own, the annotation warning only when the request carries annotations.
func TestNormanEffect(t *testing.T) {
	t.Parallel()
	yes := "true"
	warning1 := "you have no access to Rancher's local cluster; the command writes cluster edge through Rancher's Norman API, the API that the Rancher UI uses"
	warning4 := "The request carries every annotation of cluster edge as read. Rancher's Norman API then removes each annotation that is not in it, except keys that contain cattle.io/. An annotation added after the read, or missing from the read because Steve's cache was behind, is removed."
	for _, cmd := range normanCommands {
		for _, annotation := range []*string{&yes, nil} {
			name := cmd.name + " with the annotation set"
			if annotation == nil {
				name = cmd.name + " that adds the annotation"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := newNormanFixture(t)
				f.importedNorman("rke2", annotation, normanStrategy())
				eff, _, err := cmd.plan(t, f)
				require.NoError(t, err)
				assert.Equal(t, safety.PreviewServerReads, eff.PreviewSource)
				assert.Equal(t, safety.WriteViaNormanAPI, eff.WriteVia)
				assert.Equal(t, "9", eff.ResourceVersion)
				assert.False(t, eff.ConflictDetection)
				assert.Equal(t, "clusters/c-m-edge1", eff.Target)
				assert.Equal(t, "cluster", eff.DisplayKind)
				assert.Equal(t, normanClusterID, eff.DisplayName)
				assert.Equal(t, engine.LocalCluster, eff.Cluster)
				want := []string{warning1, normanClusterNoDryRun, normanClusterReadAgain}
				if annotation == nil {
					want = append(want, warning4)
				}
				require.GreaterOrEqual(t, len(eff.Warnings), len(want), "the warnings of the Norman path come first")
				assert.Equal(t, want, eff.Warnings[:len(want)])
				assert.NotContains(t, eff.Warnings[len(want):], warning4)
				assert.Zero(t, f.norman.puts())
				assert.Empty(t, f.local.updates, "no Kubernetes update was let through")
			})
		}
	}
}

// TestNormanChecksTheClusterBeforeTheWrite asserts the read before the
// request stops the run with nothing sent: a changed resourceVersion is a
// retryable CONFLICT, a cluster that is gone is NOT_FOUND, and any other
// error of the read is returned as it is.
func TestNormanChecksTheClusterBeforeTheWrite(t *testing.T) {
	t.Parallel()
	yes := "true"
	for _, cmd := range normanCommands {
		for _, tc := range []struct {
			name   string
			change func(f *normanFixture, m *unstructured.Unstructured)
			check  func(t *testing.T, err error)
		}{
			{"a changed resourceVersion", func(f *normanFixture, m *unstructured.Unstructured) {
				changed := m.DeepCopy()
				changed.SetResourceVersion("10")
				f.steve.set(changed)
			}, func(t *testing.T, err error) {
				t.Helper()
				ce := asCode(t, err)
				assert.Equal(t, clierr.CodeConflict, ce.Code)
				assert.True(t, ce.Retryable)
				assert.Equal(t, "cluster edge changed since the preview; run the command again", ce.Message)
				assert.Equal(t, 5, ce.ExitCode())
			}},
			{"a cluster that is gone", func(f *normanFixture, _ *unstructured.Unstructured) {
				f.steve.failCluster(normanClusterID, http.StatusNotFound)
			}, func(t *testing.T, err error) {
				t.Helper()
				ce := asCode(t, err)
				assert.Equal(t, clierr.CodeNotFound, ce.Code)
				assert.Equal(t, "cluster edge was deleted since the preview", ce.Message)
				assert.Equal(t, 4, ce.ExitCode())
			}},
			{"another error", func(f *normanFixture, _ *unstructured.Unstructured) {
				f.steve.failCluster(normanClusterID, http.StatusServiceUnavailable)
			}, func(t *testing.T, err error) {
				t.Helper()
				status, ok := clierr.HTTPStatus(err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, http.StatusServiceUnavailable, status)
			}},
		} {
			t.Run(cmd.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				f := newNormanFixture(t)
				m := f.importedNorman("rke2", &yes, normanStrategy())
				_, exec, err := cmd.plan(t, f)
				require.NoError(t, err)
				tc.change(f, m)
				_, err = exec(t.Context())
				tc.check(t, err)
				assert.Zero(t, f.norman.puts(), "nothing sent")
			})
		}
	}
}

// putAnswer is the error the Norman cluster client gives for a response with
// status and body.
func putAnswer(status int, body string) error {
	switch status {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout:
		return &engine.ActionOutcomeUnknown{Err: clierr.ResponseError(http.MethodPut, status, []byte(body)), Body: []byte(body)}
	}
	request := &clierr.Request{Server: "https://rancher.example.io", Login: clierr.NewCommand("auth login").Arg("acme").Flag("--token-stdin")}
	return &engine.ActionRefused{Err: clierr.FromResponse("PUT on the Rancher server", http.MethodPut, status, []byte(body), request), Body: []byte(body), Request: request}
}

// TestNormanRequestErrors asserts how each answer to the request ends the
// command, for both commands, with the request sent once: a lost response and
// a 500, 502 or 504 are an unknown outcome with the get command of the
// cluster; a 409 is a retryable CONFLICT, with Rancher's message when it sent
// one, and a 404 NOT_FOUND, each saying nothing was written; every other
// refusal is the error of the status table.
func TestNormanRequestErrors(t *testing.T) {
	t.Parallel()
	yes := "true"
	admission := `{"message":"admission webhook "rancher.cattle.io.clusters.management.cattle.io" denied the request: spec.displayName is invalid"}`
	unknown := func(t *testing.T, err error) {
		t.Helper()
		ce := asCode(t, err)
		assert.Equal(t, clierr.CodeGeneric, ce.Code)
		assert.True(t, ce.OutcomeUnknown)
		assert.False(t, ce.Retryable)
		assert.Contains(t, ce.Message, "the update of cluster edge through Rancher's Norman API was sent, but whether the server applied the change is unknown")
		assert.Equal(t, clierr.NewCommand("get cluster").Arg(normanClusterID).Field(), ce.Hint)
	}
	refused := func(t *testing.T, err error, answer error) {
		t.Helper()
		r, ok := errors.AsType[*engine.ActionRefused](answer)
		require.True(t, ok)
		assert.Same(t, r.Err, err, "the error of the status table")
	}
	for _, cmd := range normanCommands {
		for _, tc := range []struct {
			name   string
			answer error
			check  func(t *testing.T, err error, answer error)
		}{
			{"a 2xx", nil, func(t *testing.T, err error, _ error) { t.Helper(); require.NoError(t, err) }},
			{"a response lost after the request was written", &engine.ActionOutcomeUnknown{Err: io.ErrUnexpectedEOF}, func(t *testing.T, err error, _ error) { t.Helper(); unknown(t, err) }},
			{"a 500", putAnswer(http.StatusInternalServerError, ""), func(t *testing.T, err error, _ error) { t.Helper(); unknown(t, err) }},
			{"a 502", putAnswer(http.StatusBadGateway, ""), func(t *testing.T, err error, _ error) { t.Helper(); unknown(t, err) }},
			{"a 504", putAnswer(http.StatusGatewayTimeout, ""), func(t *testing.T, err error, _ error) { t.Helper(); unknown(t, err) }},
			{"a 503", putAnswer(http.StatusServiceUnavailable, ""), func(t *testing.T, err error, answer error) {
				t.Helper()
				refused(t, err, answer)
				ce := asCode(t, err)
				assert.Equal(t, clierr.CodeGeneric, ce.Code)
				assert.True(t, ce.Retryable)
				assert.False(t, ce.OutcomeUnknown)
			}},
			{"a 409", putAnswer(http.StatusConflict, `{"type":"error","status":409,"code":"Conflict","message":"k3s version upgrade is not ready, try again later"}`), func(t *testing.T, err error, _ error) {
				t.Helper()
				ce := asCode(t, err)
				assert.Equal(t, clierr.CodeConflict, ce.Code)
				assert.True(t, ce.Retryable)
				assert.Equal(t, "Rancher reported a conflict (HTTP 409) on cluster edge. Nothing was written. Run the command again. Rancher's message: k3s version upgrade is not ready, try again later", ce.Message)
			}},
			{"a 409 with no message", putAnswer(http.StatusConflict, ""), func(t *testing.T, err error, _ error) {
				t.Helper()
				ce := asCode(t, err)
				assert.Equal(t, clierr.CodeConflict, ce.Code)
				assert.True(t, ce.Retryable)
				assert.Equal(t, "Rancher reported a conflict (HTTP 409) on cluster edge. Nothing was written. Run the command again.", ce.Message)
			}},
			{"a 404", putAnswer(http.StatusNotFound, ""), func(t *testing.T, err error, _ error) {
				t.Helper()
				ce := asCode(t, err)
				assert.Equal(t, clierr.CodeNotFound, ce.Code)
				assert.Equal(t, "Rancher's Norman API responded with 404 for cluster edge, which the Steve API served just before; nothing was written", ce.Message)
			}},
			{"a 401", putAnswer(http.StatusUnauthorized, ""), func(t *testing.T, err error, answer error) {
				t.Helper()
				refused(t, err, answer)
				assert.Equal(t, clierr.CodeAuth, asCode(t, err).Code)
			}},
			{"a 403 with an admission text", putAnswer(http.StatusForbidden, admission), func(t *testing.T, err error, answer error) {
				t.Helper()
				refused(t, err, answer)
			}},
			{"a 422", putAnswer(http.StatusUnprocessableEntity, `{"message":"invalid"}`), func(t *testing.T, err error, answer error) {
				t.Helper()
				refused(t, err, answer)
				assert.Equal(t, clierr.CodeValidation, asCode(t, err).Code)
			}},
		} {
			t.Run(cmd.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				f := newNormanFixture(t)
				f.importedNorman("rke2", &yes, normanStrategy())
				f.norman.err = tc.answer
				_, exec, err := cmd.plan(t, f)
				require.NoError(t, err)
				_, err = exec(t.Context())
				tc.check(t, err, tc.answer)
				assert.Equal(t, 1, f.norman.puts(), "one request, never sent again")
			})
		}
	}
}

// TestNormanSendsNothingForAnEmptyDiff asserts that a run on the Norman path
// that changes nothing reads the cluster again and sends no request: cluster
// upgrade run again with the stored version reports the request as today, and
// set-upgrade-strategy with the values the cluster has returns the cluster of
// the read before the request with no warning, after a preview that says the
// command changes nothing.
func TestNormanSendsNothingForAnEmptyDiff(t *testing.T) {
	t.Parallel()
	yes := "true"
	t.Run("cluster upgrade run again", func(t *testing.T) {
		t.Parallel()
		f := newNormanFixture(t)
		m := normanManagement("rke2", "Edge", "9", &yes, normanStrategy())
		_ = unstructured.SetNestedField(m.Object, normanVersion("rke2", "5"), "spec", "rke2Config", "kubernetesVersion")
		_ = unstructured.SetNestedField(m.Object, "Unknown", "status", "conditions", "0", "status")
		conditions := []any{map[string]any{"type": "Upgraded", "status": "Unknown"}}
		_ = unstructured.SetNestedSlice(m.Object, conditions, "status", "conditions")
		f.local.put(provisioningClusterGVR, "fleet-default", "edge", importedProvisioning())
		f.steve.set(m)
		eff, exec, err := f.planNormanUpgrade(t, normanVersion("rke2", "5"), "wait", "false")
		require.NoError(t, err)
		assert.Equal(t, safety.WriteViaNormanAPI, eff.WriteVia)
		assert.Empty(t, eff.Diff)
		res, err := exec(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "cluster/edge upgrade requested\n", res.Text)
		assert.Zero(t, f.norman.puts())
	})
	t.Run("set-upgrade-strategy with the values the cluster has", func(t *testing.T) {
		t.Parallel()
		f := newNormanFixture(t)
		m := f.importedNorman("rke2", &yes, normanStrategy())
		eff, exec, err := f.planNormanStrategy(t, "worker-concurrency", "1")
		require.NoError(t, err)
		assert.Equal(t, safety.WriteViaNormanAPI, eff.WriteVia)
		assert.Empty(t, eff.Diff)
		assert.Contains(t, eff.Warnings, "cluster edge already has the values you typed; the command changes nothing")
		second := f.secondRead(m)
		res, err := exec(t.Context())
		require.NoError(t, err)
		assert.Zero(t, f.norman.puts())
		assert.Empty(t, res.Warnings)
		assert.Equal(t, "Cluster", res.Kind)
		data := dataOf(t, res)
		displayName, _, _ := unstructured.NestedString(data, "spec", "displayName")
		assert.Equal(t, "Edge Sites", displayName, "the cluster of the read before the request")
		assert.Equal(t, second.GetResourceVersion(), (&unstructured.Unstructured{Object: data}).GetResourceVersion())
	})
}

// TestNormanStrategyResult asserts the result of set-upgrade-strategy on the
// Norman path: the cluster as Steve serves it after the request, with a
// warning when it does not have the new value at the path of the diff entry,
// whatever its resourceVersion, and, when that read fails, exit 0 with a
// warning and no object.
func TestNormanStrategyResult(t *testing.T) {
	t.Parallel()
	yes := "true"
	stale := "the cluster as Steve served it after the request may not show the change yet"
	for _, tc := range []struct {
		name     string
		after    func(f *normanFixture, m *unstructured.Unstructured)
		warnings []string
		version  string
	}{
		{"Steve serves the change", func(f *normanFixture, m *unstructured.Unstructured) {
			changed := setField(t, m, int64(3), "spec", "rke2Config", "rke2upgradeStrategy", "workerConcurrency")
			changed.SetResourceVersion("10")
			f.steve.set(changed)
		}, nil, "10"},
		{"Steve serves the cluster as read before", func(*normanFixture, *unstructured.Unstructured) {}, []string{stale}, "9"},
		{"Steve serves the change with the resourceVersion read before", func(f *normanFixture, m *unstructured.Unstructured) {
			f.steve.set(setField(t, m, int64(3), "spec", "rke2Config", "rke2upgradeStrategy", "workerConcurrency"))
		}, nil, "9"},
		{"Steve serves another change and not this one", func(f *normanFixture, m *unstructured.Unstructured) {
			other := setField(t, m, "other", "metadata", "annotations", "example.io/other")
			other.SetResourceVersion("10")
			f.steve.set(other)
		}, []string{stale}, "10"},
		{"the read fails", func(f *normanFixture, _ *unstructured.Unstructured) {
			f.steve.failCluster(normanClusterID, http.StatusServiceUnavailable)
		}, []string{"the change was accepted; reading cluster edge after it failed (GENERIC)"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newNormanFixture(t)
			m := f.importedNorman("rke2", &yes, normanStrategy())
			f.norman.onPut = func() { tc.after(f, m) }
			_, exec, err := f.planNormanStrategy(t, "worker-concurrency", "3")
			require.NoError(t, err)
			res, err := exec(t.Context())
			require.NoError(t, err)
			assert.Equal(t, 1, f.norman.puts())
			assert.Equal(t, "cluster/edge upgrade strategy set\n", res.Text)
			assert.Equal(t, tc.warnings, res.Warnings)
			if tc.version == "" {
				assert.Nil(t, res.Data, "no object after a failed read")
				return
			}
			data := dataOf(t, res)
			assert.Equal(t, tc.version, (&unstructured.Unstructured{Object: data}).GetResourceVersion())
		})
	}
}

// TestNormanStrategyResultHidesWhatTheRowRedactionHides asserts that the
// result of set-upgrade-strategy on the Norman path is scrubbed with the
// redaction of its kind row, after a request and when nothing was sent. The
// management Cluster row hides no field; the test gives the path the
// management node row, which hides spec.customConfig.sshKey.
func TestNormanStrategyResultHidesWhatTheRowRedactionHides(t *testing.T) {
	t.Parallel()
	yes := "true"
	row, ok := kinds.ByKey("managementnode")
	require.True(t, ok)
	require.True(t, row.Redaction().Covers([]string{"spec", "customConfig", "sshKey"}))
	concurrency := engine.PointerFor([]string{"spec", "rke2Config", "rke2upgradeStrategy", "workerConcurrency"})
	for _, tc := range []struct {
		name string
		diff []safety.DiffEntry
		puts int
	}{
		{"after a request", []safety.DiffEntry{{Path: concurrency, From: int64(1), To: int64(3)}}, 1},
		{"when nothing was sent", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newNormanFixture(t)
			m := f.importedNorman("rke2", &yes, normanStrategy())
			planted := setField(t, m, "hidden-key", "spec", "customConfig", "sshKey")
			f.steve.set(planted)
			n := &normanCluster{
				client: f.norman, roots: f.roots, row: row,
				id: normanClusterID, name: "edge", distro: "rke2",
				resourceVersion: planted.GetResourceVersion(), diff: tc.diff,
			}
			res, err := n.strategyExec()(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tc.puts, f.norman.puts())
			data := dataOf(t, res)
			_, found, _ := unstructured.NestedFieldNoCopy(data, "spec", "customConfig", "sshKey")
			assert.False(t, found, "the result has no field that the row's redaction hides")
			name, _, _ := unstructured.NestedString(data, "spec", "displayName")
			assert.NotEmpty(t, name, "the result is the cluster")
		})
	}
}

// TestPlanNormanKeepsTheRowOfItsInput asserts that planNorman gives the
// planned update the kind row of its input, whose redaction the result of
// set-upgrade-strategy is scrubbed with: given the management node row, which
// hides spec.customConfig.sshKey, the planned update has that row and its
// result has no such field.
func TestPlanNormanKeepsTheRowOfItsInput(t *testing.T) {
	t.Parallel()
	yes := "true"
	row, ok := kinds.ByKey("managementnode")
	require.True(t, ok)
	f := newNormanFixture(t)
	m := f.importedNorman("rke2", &yes, normanStrategy())
	planted := setField(t, m, "hidden-key", "spec", "customConfig", "sshKey")
	f.steve.set(planted)
	concurrency := engine.PointerFor([]string{"spec", "rke2Config", "rke2upgradeStrategy", "workerConcurrency"})
	_, n, err := planNorman(t.Context(), normanClusterInput{
		local: f.proxy, clients: f.norman, roots: f.roots, dryRunErr: localProxyRefusal(),
		read: planted, name: "edge", distro: "rke2", row: row,
		diff: []safety.DiffEntry{{Path: concurrency, From: int64(1), To: int64(3)}},
	})
	require.NoError(t, err)
	require.NotNil(t, n)
	assert.Equal(t, row.Name, n.row.Name)
	assert.Equal(t, row.GVR, n.row.GVR)
	res, err := n.strategyExec()(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, f.norman.puts())
	_, found, _ := unstructured.NestedFieldNoCopy(dataOf(t, res), "spec", "customConfig", "sshKey")
	assert.False(t, found, "the result has no field that the row's redaction hides")
}

// sequenceRoot serves the Steve reads of management Cluster c-m-edge1 from
// objects, one per read, the last one repeating, and passes every other read
// to inner.
type sequenceRoot struct {
	inner   engine.RootClient
	mu      sync.Mutex
	objects []*unstructured.Unstructured
}

func (r *sequenceRoot) GetJSON(ctx context.Context, path string) ([]byte, error) {
	if path != "/v1/management.cattle.io.clusters/"+normanClusterID {
		return r.inner.GetJSON(ctx, path)
	}
	r.mu.Lock()
	obj := r.objects[0].DeepCopy()
	if len(r.objects) > 1 {
		r.objects = r.objects[1:]
	}
	r.mu.Unlock()
	obj.Object["id"] = normanClusterID
	obj.Object["type"] = "management.cattle.io.cluster"
	return json.Marshal(obj.Object)
}

// TestNormanUpgradeWaitsThroughSteve asserts that cluster upgrade --wait on
// the Norman path reads the cluster through Steve while the local cluster
// refuses every read of it: the wait ends when Steve shows the Upgraded
// condition True and the target; a timeout ends it with today's committed
// error.
func TestNormanUpgradeWaitsThroughSteve(t *testing.T) {
	t.Parallel()
	yes := "true"
	target := normanVersion("rke2", "5")
	m := normanManagement("rke2", "Edge", "9", &yes, normanStrategy())
	running := setField(t, m, target, "spec", "rke2Config", "kubernetesVersion")
	running.SetResourceVersion("10")
	_ = unstructured.SetNestedSlice(running.Object, []any{map[string]any{"type": "Upgraded", "status": "Unknown", "message": "worker node [w1] being upgraded"}}, "status", "conditions")
	done := setField(t, running, target, "status", "version", "gitVersion")
	done.SetResourceVersion("11")
	_ = unstructured.SetNestedSlice(done.Object, []any{map[string]any{"type": "Upgraded", "status": "True"}}, "status", "conditions")
	setup := func(t *testing.T, states ...*unstructured.Unstructured) *normanFixture {
		t.Helper()
		f := newNormanFixture(t)
		f.local.put(provisioningClusterGVR, "fleet-default", "edge", importedProvisioning())
		f.local.errs["GET "+objKey(managementClusterRow.GVR, "", normanClusterID)] = localProxyRefusal()
		f.roots = fakeRootFactory{rc: &sequenceRoot{inner: classifiedRoot{srv: f.srv}, objects: append([]*unstructured.Unstructured{m, m}, states...)}}
		return f
	}
	t.Run("the wait ends on the Steve read", func(t *testing.T) {
		t.Parallel()
		f := setup(t, running, done)
		_, exec, err := f.planNormanUpgrade(t, target)
		require.NoError(t, err)
		res, err := exec(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "cluster/edge upgraded to "+target+"\n", res.Text)
		assert.Equal(t, true, dataOf(t, res)["waited"])
		assert.Equal(t, 1, f.norman.puts())
		assert.Zero(t, f.local.requestsOf("GET clusters//"+normanClusterID), "the wait never reads through the local cluster")
	})
	t.Run("a timeout", func(t *testing.T) {
		t.Parallel()
		f := setup(t, running)
		_, exec, err := f.planNormanUpgrade(t, target, "timeout", "100ms")
		require.NoError(t, err)
		start := time.Now()
		_, err = exec(t.Context())
		checkWaitEnd(t, err, importedEnd, "timed out after 100ms waiting for cluster edge to run "+target+"; the upgrade was requested and goes on; last state: worker node [w1] being upgraded; to wait again, run this command again with the same version: it changes nothing and waits")
		assert.Less(t, time.Since(start), 10*time.Second)
	})
	t.Run("a cancel", func(t *testing.T) {
		t.Parallel()
		f := setup(t, running)
		_, exec, err := f.planNormanUpgrade(t, target)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(50*time.Millisecond, cancel)
		_, err = exec(ctx)
		checkWaitEnd(t, err, importedEnd, "stopped waiting for cluster edge to run "+target+"; the upgrade was requested and goes on")
	})
}
