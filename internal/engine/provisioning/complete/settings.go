package complete

import (
	"context"

	"github.com/rancher/rancher-cli/internal/runtime/completion"
)

// steveSettings is the type of the Rancher Settings in Steve. Rancher's RBAC
// lets the User global role get and list them, but Rancher's proxy to the local
// cluster refuses them to a caller who cannot get the local cluster.
const steveSettings = "management.cattle.io.settings"

// readSetting reads the Rancher Setting called name through the Steve API, in
// one request for every caller. ok is false when it cannot be read.
func readSetting(ctx context.Context, conn *completion.Connection, name string) (setting map[string]any, ok bool) {
	p, err := completion.SteveObjectPath(steveSettings, name)
	if err != nil {
		return nil, false
	}
	if err := conn.GetJSON(ctx, p, "", &setting); err != nil {
		return nil, false
	}
	return setting, true
}
