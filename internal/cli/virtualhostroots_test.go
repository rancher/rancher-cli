package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine"
)

// virtualHostRoots is the root client factory of the tests that plan create
// virtual-cluster and delete virtual-cluster: each command reads the
// management cluster of its host through the Steve API (`create virtual-cluster`
// for the display name, `delete virtual-cluster` as a check before it sends any
// delete), and stops when that read fails. It serves that one path and refuses
// every other.
type virtualHostRoots struct{}

func (virtualHostRoots) Root() (engine.RootClient, error) { return virtualHostRoot{}, nil }

type virtualHostRoot struct{}

func (virtualHostRoot) GetJSON(_ context.Context, path string) ([]byte, error) {
	id, ok := strings.CutPrefix(path, "/v1/management.cattle.io.clusters/")
	if !ok {
		return nil, fmt.Errorf("virtualHostRoot: unexpected path %s", path)
	}
	return json.Marshal(map[string]any{"id": id, "metadata": map[string]any{"name": id}, "spec": map[string]any{"displayName": "prod"}})
}

// virtualHostScrubDeps returns the dependencies of the scrub rows of create
// virtual-cluster and delete virtual-cluster: the fake serves the clients, and
// virtualHostRoots serves the read of the host's management cluster.
func virtualHostScrubDeps(_ *testing.T, f *scrubFake, _ *plantSet) runDeps {
	return runDeps{clients: f, roots: virtualHostRoots{}, serverBase: scrubBase{}, sessionNamer: scrubNamer{""}}
}
