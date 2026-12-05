package configcmd

import (
	"fmt"
	"os"
	"testing"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/testtransport"
)

// TestMain fails the package when a test leaves a new file in the
// package directory, sends a request through http.DefaultTransport (closing
// any httptest server closes that transport's idle connections, so a test
// uses its server's own client), or makes a cache file write that removes a
// live cache record with a token reference and gives no reason.
func TestMain(m *testing.M) {
	cmdtest.UnsetResolutionEnv()
	cleanup := cmdtest.IsolateConfigDir()
	since := cmdtest.NewFiles()
	restore := testtransport.GuardDefaultTransport()
	finishCacheWriteCheck := config.CheckCacheWritesForTest()
	code := m.Run()
	code = finishCacheWriteCheck(code, os.Stderr)
	code = testrancher.FailOnWritesWithoutFieldManager(code, os.Stderr)
	if err := restore(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	code = cmdtest.FailOnNewFiles(code, since, os.Stderr)
	cleanup()
	os.Exit(code)
}
