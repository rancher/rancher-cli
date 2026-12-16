package complete

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/completion/completiontest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const keysClusters = `{"data":[
	{"metadata":{"name":"with-snapshot"},"spec":{"rkeConfig":{}}},
	{"metadata":{"name":"failed-snapshot"},"spec":{"rkeConfig":{"machinePools":[{"name":"p"}]}}},
	{"metadata":{"name":"no-snapshot"},"spec":{"rkeConfig":{}}},
	{"metadata":{"name":"imported"},"spec":{}}
]}`

// keysSnapshotsPage has an etcd snapshot of each of two clusters, one of them
// failed, and one of a cluster that is not on the page of clusters.
const keysSnapshotsPage = `{"data":[
	{"metadata":{"name":"a"},"spec":{"clusterName":"with-snapshot"},"snapshotFile":{"status":"successful"}},
	{"metadata":{"name":"b"},"spec":{"clusterName":"failed-snapshot"},"snapshotFile":{"status":"failed"}},
	{"metadata":{"name":"c"},"spec":{"clusterName":"elsewhere"},"snapshotFile":{"status":"successful"}}
]}`

// TestRotateEncryptionKeysSourceClaims asserts the source claims only the
// first argument, with two listings, and declines every flag and later
// argument.
func TestRotateEncryptionKeysSourceClaims(t *testing.T) {
	t.Parallel()
	src := RotateEncryptionKeysSource()
	reqs, ok := src.Claim(completion.Request{Index: 0})
	require.True(t, ok)
	assert.Equal(t, completion.ManagementTwoListings(), reqs)
	for name, req := range map[string]completion.Request{
		"second positional": {Index: 1},
		"namespace flag":    {Flag: "namespace"},
		"timeout flag":      {Flag: "timeout"},
		"service flag":      {Flag: "service"},
	} {
		_, ok := src.Claim(req)
		assert.False(t, ok, name)
	}
}

// TestRotateEncryptionKeysSourceOffersTheClustersWithASnapshot asserts only a
// cluster with spec.rkeConfig and an etcd snapshot object of any status is
// offered, from two requests, in the default namespace and in the one typed.
func TestRotateEncryptionKeysSourceOffersTheClustersWithASnapshot(t *testing.T) {
	t.Parallel()
	s := completiontest.New(t, map[string]string{
		clustersPath:         keysClusters,
		restoreSnapshotsPath: keysSnapshotsPage,
	})
	conn := s.Conn(2)
	got := RotateEncryptionKeysSource().Complete(t.Context(), conn, completion.Request{Index: 0})
	assert.Equal(t, []string{"with-snapshot", "failed-snapshot"}, got.Names)
	assert.Equal(t, 2, conn.Used())
	assert.Equal(t, []string{clustersPath, restoreSnapshotsPath}, s.Requested())
}

// respondBy gives the body and status of each path from the given rows: a path
// with no row gets 404.
func respondBy(rows map[string]struct {
	body   string
	status int
}) func(path, accept string) (string, int) {
	return func(path, _ string) (string, int) {
		if row, ok := rows[path]; ok {
			return row.body, row.status
		}
		return "", 404
	}
}

// TestRotateEncryptionKeysSourcePagesThatFailOrAreRefused asserts a refused
// snapshot page (403) offers every cluster with spec.rkeConfig, and every
// other failure of either page offers nothing.
func TestRotateEncryptionKeysSourcePagesThatFailOrAreRefused(t *testing.T) {
	t.Parallel()
	type reply = struct {
		body   string
		status int
	}
	rows := []struct {
		name  string
		serve map[string]reply
		want  []string
	}{
		{"snapshot page refused", map[string]reply{clustersPath: {keysClusters, 200}, restoreSnapshotsPath: {"", 403}}, []string{"with-snapshot", "failed-snapshot", "no-snapshot"}},
		{"snapshot page failed", map[string]reply{clustersPath: {keysClusters, 200}, restoreSnapshotsPath: {"", 500}}, nil},
		{"snapshot page not found", map[string]reply{clustersPath: {keysClusters, 200}}, nil},
		{"cluster page refused", map[string]reply{clustersPath: {"", 403}, restoreSnapshotsPath: {keysSnapshotsPage, 200}}, nil},
		{"cluster page failed", map[string]reply{clustersPath: {"", 500}, restoreSnapshotsPath: {keysSnapshotsPage, 200}}, nil},
		{"no snapshots on the page", map[string]reply{clustersPath: {keysClusters, 200}, restoreSnapshotsPath: {`{"data":[]}`, 200}}, nil},
	}
	for _, tc := range rows {
		s := completiontest.NewByAccept(t, respondBy(tc.serve))
		got := RotateEncryptionKeysSource().Complete(t.Context(), s.Conn(2), completion.Request{Index: 0})
		assert.Equal(t, tc.want, got.Names, tc.name)
	}
}

// TestRotateEncryptionKeysSourceDoesNotFollowAContinuation asserts a page of
// snapshots with a continuation token offers the clusters with a snapshot on
// that page and reads no second page.
func TestRotateEncryptionKeysSourceDoesNotFollowAContinuation(t *testing.T) {
	t.Parallel()
	page := `{"pagination":{"next":"` + restoreSnapshotsPath + `?page=2"},"data":[
		{"metadata":{"name":"a"},"spec":{"clusterName":"with-snapshot"},"snapshotFile":{"status":"successful"}}]}`
	s := completiontest.New(t, map[string]string{clustersPath: keysClusters, restoreSnapshotsPath: page})
	got := RotateEncryptionKeysSource().Complete(t.Context(), s.Conn(2), completion.Request{Index: 0})
	assert.Equal(t, []string{"with-snapshot"}, got.Names)
	assert.Equal(t, []string{clustersPath, restoreSnapshotsPath}, s.Requested())
}

// TestRotateEncryptionKeysSourceReadsNoSnapshotsForNoCluster asserts the
// snapshot page is not requested when no cluster has spec.rkeConfig.
func TestRotateEncryptionKeysSourceReadsNoSnapshotsForNoCluster(t *testing.T) {
	t.Parallel()
	s := completiontest.New(t, map[string]string{clustersPath: `{"data":[{"metadata":{"name":"imported"},"spec":{}}]}`, restoreSnapshotsPath: keysSnapshotsPage})
	got := RotateEncryptionKeysSource().Complete(t.Context(), s.Conn(2), completion.Request{Index: 0})
	assert.Empty(t, got.Names)
	assert.Equal(t, []string{clustersPath}, s.Requested())
}
