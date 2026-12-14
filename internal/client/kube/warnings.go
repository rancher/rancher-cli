package kube

import (
	"context"
	"slices"
	"sync"

	"k8s.io/client-go/rest"
)

// ServerWarningPrefix starts every warning the server sent: it tells a reader
// the text is the server's, which the CLI does not control, and not one of the
// command's own warnings.
const ServerWarningPrefix = "from the server: "

// ServerWarnings keeps the warnings the server sent in the Warning headers of
// its responses during one run, each text once, in the order they first
// came, each starting with ServerWarningPrefix. The run drains them with its
// other notices, after the command's own warnings: they go into the envelope's
// warnings, or the "# warning:" lines of text output. The zero value is
// ready to use.
type ServerWarnings struct {
	mu       sync.Mutex
	seen     map[string]bool
	reported map[string]bool
	texts    []string
}

// add keeps text unless the run has had it before or a command reported it
// in its own words.
func (w *ServerWarnings) add(text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen[text] || w.reported[text] {
		return
	}
	if w.seen == nil {
		w.seen = map[string]bool{}
	}
	w.seen[text] = true
	w.texts = append(w.texts, text)
}

// DrainNotices implements runtime.NoticeSource: the warnings kept since the
// previous drain. A text drained once is not kept again when the server
// repeats it later in the run.
func (w *ServerWarnings) DrainNotices() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.texts
	w.texts = nil
	return out
}

// report drops text from the warnings kept, and any later arrival of it.
func (w *ServerWarnings) report(text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.reported == nil {
		w.reported = map[string]bool{}
	}
	w.reported[text] = true
	w.texts = slices.DeleteFunc(w.texts, func(kept string) bool { return kept == text })
}

type serverWarningsKey struct{}

// ReportedByCommand tells the run that the command already reports the
// server's warning text in its own warning: the run does not show text, as
// the server sent it, whether the server sent it before this call or sends
// it after. Only a warning whose text equals text is dropped; any other
// warning of the server stays. A context of a run that keeps no server
// warnings does nothing.
func ReportedByCommand(ctx context.Context, text string) {
	if w, _ := ctx.Value(serverWarningsKey{}).(*ServerWarnings); w != nil {
		w.report(ServerWarningPrefix + text)
	}
}

// WithServerWarnings returns ctx carrying w: every request sent with ctx, or
// with a context made from it, keeps the server's warnings in w.
func WithServerWarnings(ctx context.Context, w *ServerWarnings) context.Context {
	return context.WithValue(ctx, serverWarningsKey{}, w)
}

// serverWarningHandler keeps each warning in the ServerWarnings of the
// request's context. It never logs: without it client-go writes each warning
// to klog, a raw line on stderr. A request whose context carries no
// ServerWarnings (a shell completion's lookup) drops the warning. Like
// client-go's own handler it reads only warnings with code 299, the code
// Kubernetes sends, and drops an empty text.
type serverWarningHandler struct{}

func (serverWarningHandler) HandleWarningHeaderWithContext(ctx context.Context, code int, _ string, text string) {
	if code != 299 || text == "" {
		return
	}
	if w, _ := ctx.Value(serverWarningsKey{}).(*ServerWarnings); w != nil {
		w.add(ServerWarningPrefix + text)
	}
}

// SetDefaultWarningHandler makes serverWarningHandler client-go's
// process-wide default warning handler, the one a client built from a config
// without a handler of its own uses. The process calls it once at start,
// before it builds any client: client-go's own default logs each warning
// through klog, a raw line on stderr.
func SetDefaultWarningHandler() {
	rest.SetDefaultWarningHandlerWithContext(serverWarningHandler{})
}

// withServerWarnings is rc, or a copy of it with serverWarningHandler, for
// a config that has no warning handler of its own. Every client this package
// builds takes its config from here: a client built from a config without a
// handler would use client-go's default, which logs unless
// SetDefaultWarningHandler replaced it.
func withServerWarnings(rc *rest.Config) *rest.Config {
	if rc.WarningHandler != nil || rc.WarningHandlerWithContext != nil {
		return rc
	}
	c := rest.CopyConfig(rc)
	c.WarningHandlerWithContext = serverWarningHandler{}
	return c
}
