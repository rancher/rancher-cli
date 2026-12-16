package k3k

import (
	"github.com/rancher/rancher-cli/internal/engine/k3k/complete"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
)

// LiveSource completes the flag values of create k3k-cluster that come from
// the host cluster and the Rancher server.
func (createCmd) LiveSource() completion.Source { return complete.CreateK3kClusterSource() }
