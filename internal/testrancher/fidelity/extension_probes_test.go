package fidelity

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLocalClusterObservationIgnoresTheVersionFields asserts that the local
// cluster observation of the extension probe records the same body when
// Rancher has filled status.version and status.info.kubernetesVersion and when
// it has left them empty, and keeps apiVersion, id, kind and type.
func TestLocalClusterObservationIgnoresTheVersionFields(t *testing.T) {
	t.Parallel()
	var probe Probe
	var observation Observation
	for _, p := range All() {
		if p.Name != "extension/add-and-list" {
			continue
		}
		probe = p
		for _, o := range p.Observations {
			if o.Name == "local-cluster" {
				observation = o
			}
		}
	}
	require.Equal(t, "extension/add-and-list", probe.Name)
	require.Equal(t, "local-cluster", observation.Name)

	normalized := func(body string) map[string]any {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &decoded))
		Normalize(decoded, slices.Concat(DefaultNormalizeRules(), probe.Normalize, observation.Normalize))
		return decoded
	}
	afterRestart := normalized(`{
		"apiVersion": "management.cattle.io/v3",
		"id": "local",
		"kind": "Cluster",
		"type": "management.cattle.io.cluster",
		"metadata": {"name": "local", "generation": 4},
		"spec": {"displayName": "local", "internal": true},
		"status": {
			"info": {"arch": "arm64", "kubernetesVersion": "v1.34.1+k3s1", "machineProvider": "k3s"},
			"version": {"gitVersion": "v1.34.1+k3s1", "major": "1", "minor": "34"}
		}
	}`)
	freshPair := normalized(`{
		"apiVersion": "management.cattle.io/v3",
		"id": "local",
		"kind": "Cluster",
		"type": "management.cattle.io.cluster",
		"metadata": {"name": "local", "generation": 1},
		"spec": {"displayName": "local", "internal": true},
		"status": {"info": {"arch": "arm64", "machineProvider": "k3s"}}
	}`)

	assert.Equal(t, afterRestart, freshPair)
	for _, key := range []string{"apiVersion", "id", "kind", "type"} {
		assert.Contains(t, afterRestart, key)
	}
	assert.NotContains(t, afterRestart, "status")
}
