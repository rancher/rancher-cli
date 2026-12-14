package main

import (
	"context"
	"fmt"
	"os"

	"github.com/rancher/rancher-cli/internal/cli"
	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/kube"
	"github.com/rancher/rancher-cli/internal/invocation"
	"github.com/rancher/rancher-cli/internal/skillinstall"
	"github.com/rancher/rancher-cli/skills"
)

// VERSION is injected at build time via -ldflags "-X main.VERSION=...".
var VERSION = "dev"

func main() {
	skillinstall.SetSource(skills.Rancher())

	if cli.OutdatedCompletionScript(os.Args[1:], os.Stderr) {
		return
	}
	// Every process of the binary starts here, the exec plugin kubectl starts
	// included: replace client-go's default handler, which logs each server
	// warning, before any client exists.
	kube.SetDefaultWarningHandler()
	ictx := invocation.Detect(VERSION, os.Getenv)
	httpx.SetUserAgent(ictx.UserAgent())
	cli.SetInvocation(ictx)
	root, err := cli.BuildRoot(VERSION)
	if err != nil {
		fmt.Fprintln(os.Stderr, "rancher:", err)
		os.Exit(1)
	}
	ctx, stop := cli.InterruptContext(context.Background(), os.Exit)
	code := cli.Run(ctx, root, os.Args)
	// os.Exit skips deferred calls, so stop is called here.
	stop()
	os.Exit(code)
}
