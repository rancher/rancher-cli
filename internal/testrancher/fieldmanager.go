package testrancher

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// fieldManager repeats production's kube.FieldManager as a literal, so a
// change to that name fails the tests instead of moving this check with it.
const fieldManager = "cli.rancher.io"

// maxReportedWrites bounds how many writes FailOnWritesWithoutFieldManager
// lists.
const maxReportedWrites = 20

// unmanagedWrite is one POST, PUT or PATCH to a Kubernetes path that arrived
// at a Facade without the field manager query parameter.
type unmanagedWrite struct {
	facade       *Facade
	method, path string
}

var (
	unmanagedMu     sync.Mutex
	unmanagedWrites []unmanagedWrite
)

// recordWriteWithoutFieldManager records r when it is a write to a Kubernetes
// path that names no field manager of cli.rancher.io. Every write the CLI
// sends to a Kubernetes API carries it, so an entry is a request the CLI
// built without it. A request from kubectl is skipped: kubectl sends its own
// manager or none, and its writes are not the CLI's (the exec plugin kubectl
// starts is the CLI, and its requests are checked). A Facade built with
// Options.WritesWithoutFieldManager records nothing.
func (f *Facade) recordWriteWithoutFieldManager(r *http.Request) {
	if f.opts.WritesWithoutFieldManager != "" {
		return
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return
	}
	if !isKubernetesPath(r.URL.EscapedPath()) {
		return
	}
	if strings.HasPrefix(r.UserAgent(), "kubectl/") {
		return
	}
	if r.URL.Query().Get("fieldManager") == fieldManager {
		return
	}
	unmanagedMu.Lock()
	defer unmanagedMu.Unlock()
	unmanagedWrites = append(unmanagedWrites, unmanagedWrite{facade: f, method: r.Method, path: r.URL.RequestURI()})
}

// isKubernetesPath reports whether an escaped request path is a Kubernetes
// API path: /api/ or /apis/ at the root (a direct endpoint) or under
// /k8s/clusters/<id> (through Rancher's proxy).
func isKubernetesPath(path string) bool {
	if rest, ok := strings.CutPrefix(path, "/k8s/clusters/"); ok {
		_, after, found := strings.Cut(rest, "/")
		if !found {
			return false
		}
		path = "/" + after
	}
	return strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/apis/")
}

// FailOnWritesWithoutFieldManager is the exit code for a TestMain whose
// tests ran with code: code itself, or 1 when any Facade received a write to
// a Kubernetes path without the field manager parameter, which it lists on
// w (up to 20). A test whose point is such a write builds its Facade with
// Options.WritesWithoutFieldManager.
func FailOnWritesWithoutFieldManager(code int, w io.Writer) int {
	unmanagedMu.Lock()
	entries := append([]unmanagedWrite(nil), unmanagedWrites...)
	unmanagedMu.Unlock()
	code = failOnUnmanagedWrites(code, entries, w)
	return failOnUnboundDeletes(code, packageUnboundDeletes.list(), w)
}

// failOnUnmanagedWrites is FailOnWritesWithoutFieldManager over a given list.
func failOnUnmanagedWrites(code int, entries []unmanagedWrite, w io.Writer) int {
	if len(entries) == 0 {
		return code
	}
	_, _ = fmt.Fprintf(w, "a test Facade received %d write(s) to a Kubernetes path without fieldManager=%s; build the request with kube.NewWriteRequest or set the parameter in the test helper:\n", len(entries), fieldManager)
	for i, e := range entries {
		if i == maxReportedWrites {
			break
		}
		_, _ = fmt.Fprintf(w, "  %s %s\n", e.method, e.path)
	}
	return 1
}

// cliUserAgentPrefix is the product token every request of the CLI's HTTP
// clients starts its User-Agent with.
const cliUserAgentPrefix = "cli.rancher.io/"

// unboundDelete is one DELETE of a token that the CLI sent with another
// token's bearer and no uid or resourceVersion precondition.
type unboundDelete struct {
	facade       *Facade
	kind, name   string
	path, bearer string
}

// unboundDeletes is a list of unboundDelete under its own lock.
type unboundDeletes struct {
	mu      sync.Mutex
	entries []unboundDelete
}

func (u *unboundDeletes) add(e unboundDelete) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.entries = append(u.entries, e)
}

func (u *unboundDeletes) list() []unboundDelete {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]unboundDelete(nil), u.entries...)
}

// packageUnboundDeletes is the list every Facade records into unless a test
// gives it another.
var packageUnboundDeletes = &unboundDeletes{}

// recordUnboundTokenDelete records a token DELETE that is not a dry run, is
// sent by the CLI (its User-Agent starts with the product token; a request a
// test builds by hand with a plain client, or a probe replays, carries the
// agent of Go's client and is outside the rule), uses a bearer that is not the
// token's own, and carries neither a uid nor a resourceVersion precondition.
// A Facade built with Options.TokenDeletesWithoutUID records nothing.
func (f *Facade) recordUnboundTokenDelete(r *http.Request, kind, name string, dryRun bool, resourceVersion, uid string) {
	if f.opts.TokenDeletesWithoutUID != "" || dryRun || resourceVersion != "" || uid != "" {
		return
	}
	if !strings.HasPrefix(r.UserAgent(), cliUserAgentPrefix) {
		return
	}
	bearer := bearerFromHeader(r)
	if bearerIsOwnToken(kind, name, bearer) {
		return
	}
	f.unbound.add(unboundDelete{facade: f, kind: kind, name: name, path: r.URL.RequestURI(), bearer: bearer})
}

// bearerIsOwnToken reports whether bearer is the bearer of the token kind and
// name: name:secret, with the ext/ prefix before the name for an ext token.
func bearerIsOwnToken(kind, name, bearer string) bool {
	embedded, secret, ok := strings.Cut(bearer, ":")
	if !ok || secret == "" || strings.Contains(secret, ":") {
		return false
	}
	if kind == "ext" {
		embedded, ok = strings.CutPrefix(embedded, "ext/")
		if !ok {
			return false
		}
	}
	return embedded != "" && embedded == name
}

// failOnUnboundDeletes is the exit code for a TestMain over a given list of
// unbound token deletes: code itself for an empty list, else 1 after listing
// the entries on w (up to 20).
func failOnUnboundDeletes(code int, entries []unboundDelete, w io.Writer) int {
	if len(entries) == 0 {
		return code
	}
	_, _ = fmt.Fprintf(w, "a test Facade received %d token DELETE(s) from the CLI with another token's bearer and no uid or resourceVersion precondition; send the token's uid, or set Options.TokenDeletesWithoutUID with a reason:\n", len(entries))
	for i, e := range entries {
		if i == maxReportedWrites {
			break
		}
		_, _ = fmt.Fprintf(w, "  DELETE %s\n", e.path)
	}
	return 1
}

// WithFieldManager returns rawURL with the fieldManager query parameter
// added when a test sends method to it as a Kubernetes write: a POST, PUT or
// PATCH whose path is a Kubernetes API path (the check the Facade applies).
// A query the URL already has is kept, and any other request is returned as
// it is. Test helpers that write to a Facade by hand build their URL with
// it, as the CLI builds its writes with kube.NewWriteRequest.
func WithFieldManager(method, rawURL string) string {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	if !isKubernetesPath(u.EscapedPath()) {
		return rawURL
	}
	if u.Query().Has("fieldManager") {
		return rawURL
	}
	param := "fieldManager=" + url.QueryEscape(fieldManager)
	if u.RawQuery == "" {
		u.RawQuery = param
	} else {
		u.RawQuery += "&" + param
	}
	return u.String()
}
