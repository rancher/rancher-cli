package fidelity

import (
	"fmt"
	"os"
	"testing"

	"github.com/rancher/rancher-cli/internal/testtransport"
)

// TestMain fails any request this package's tests send through
// http.DefaultTransport, and fails the package when one did: a test sends
// its requests through its httptest server's own client, because closing
// any httptest server closes the idle connections of the default transport.
// It also fails the package when a shared stub file changed, and removes the
// directory of the shared stub files.
func TestMain(m *testing.M) {
	restore := testtransport.GuardDefaultTransport()
	code := m.Run()
	if err := restore(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	if err := finishSharedStubs(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}
