package cli

import (
	"github.com/rancher/rancher-cli/internal/clierr"
)

// execErrorHook is set by tests only. It receives each error that ends a run
// of a command, with the place the run ended at, so a test can fail on an
// error of the exec plugin that no check classified.
var execErrorHook func(site string, c *Command, ce *clierr.Error)

// noteExecExit passes ce, the error that ends a run of c at site, to the hook.
func noteExecExit(site string, c *Command, ce *clierr.Error) {
	if execErrorHook != nil {
		execErrorHook(site, c, ce)
	}
}
