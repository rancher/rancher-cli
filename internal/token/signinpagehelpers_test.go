package token

import (
	"sync"

	"github.com/rancher/rancher-cli/internal/runtime"
)

// noBrowserOpen is an opener of sign-in pages that opens nothing, for a test
// that signs in through a browser and does not check the open.
func noBrowserOpen(string) error { return nil }

// withOpener returns cmd, a command that NewTokenCommand or
// NewLegacyTokenCommand built, with open as the opener of its sign-in pages.
func withOpener(cmd runtime.Command, open func(pageURL string) error) runtime.ReadCommand {
	switch c := cmd.(type) {
	case *tokenCmd:
		c.openPage = open
	case *legacyTokenCmd:
		c.openPage = open
	default:
		panic("withOpener: not a token command")
	}
	return cmd.(runtime.ReadCommand)
}

// pageOpens is an opener of sign-in pages that records the pages it is
// asked to open, and fails each with err when err is set.
type pageOpens struct {
	mu    sync.Mutex
	err   error
	pages []string
}

func (o *pageOpens) open(pageURL string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pages = append(o.pages, pageURL)
	return o.err
}

func (o *pageOpens) opened() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.pages...)
}
