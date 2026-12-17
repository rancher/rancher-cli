package k3k

import (
	"github.com/rancher/rancher-cli/internal/engine/k3k/complete"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
)

// LiveSource completes the flag values and the name of create
// virtual-cluster that come from the host cluster and the Rancher server.
func (createVirtualCmd) LiveSource() completion.Source { return complete.CreateVirtualClusterSource() }

// LiveSource completes the name of delete virtual-cluster: the virtual
// clusters in fleet-default.
func (*deleteVirtualCmd) LiveSource() completion.Source { return complete.DeleteVirtualClusterSource() }
