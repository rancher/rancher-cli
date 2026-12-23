package auth

import (
	"fmt"
	"os"
	"testing"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/testtransport"
	"github.com/rancher/rancher-cli/internal/token"
	"github.com/rancher/rancher-cli/internal/token/signintest"
)

// TestMain fails the package when a test leaves a new file in the
// package directory, or sends a request through http.DefaultTransport:
// closing any httptest server closes that transport's idle connections, so
// a test uses its server's own client. A test that signs in through a
// browser gives its sign-in an opener of its own (the OpenPage of a login
// request, or the opener of a command): the default opener records its call
// and fails the package.
func TestMain(m *testing.M) {
	cmdtest.UnsetResolutionEnv()
	// The tests that count warnings must not see a GODEBUG setting of the
	// machine that runs them.
	_ = os.Setenv("GODEBUG", "")
	cleanup := cmdtest.IsolateConfigDir()
	since := cmdtest.NewFiles()
	restore := testtransport.GuardDefaultTransport()
	finishCacheWriteCheck := config.CheckCacheWritesForTest()
	finishBrowserOpenCheck := signintest.FailOnBrowserOpen(token.SetDefaultPageOpenerForTest)
	code := m.Run()
	code = finishCacheWriteCheck(code, os.Stderr)
	code = testrancher.FailOnWritesWithoutFieldManager(code, os.Stderr)
	code = finishBrowserOpenCheck(code, os.Stderr)
	if err := restore(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	code = cmdtest.FailOnNewFiles(code, since, os.Stderr)
	cleanup()
	os.Exit(code)
}
