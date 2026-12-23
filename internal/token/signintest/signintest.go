// Package signintest is the guard that no test opens a real browser. Only
// test code imports it: the TestMain of each package whose tests reach a
// browser sign-in.
package signintest

import (
	"io"
	"net/url"
	goruntime "runtime"
	"strings"
	"sync"
)

var opens struct {
	mu    sync.Mutex
	pages []string
}

// callingTest is the name of the innermost test function on the stack of the
// goroutine that opened a page; when the stack has none, the first frames of
// it.
func callingTest() string {
	pcs := make([]uintptr, 64)
	frames := goruntime.CallersFrames(pcs[:goruntime.Callers(2, pcs)])
	var stack []string
	for {
		frame, more := frames.Next()
		name := frame.Function[strings.LastIndex(frame.Function, "/")+1:]
		if _, fn, ok := strings.Cut(name, "."); ok && strings.HasPrefix(fn, "Test") {
			return name
		}
		stack = append(stack, name)
		if !more {
			return "(no test on the stack: " + strings.Join(stack[:min(len(stack), 8)], " < ") + ")"
		}
	}
}

// FailOnBrowserOpen replaces the default opener of sign-in pages, through
// set (token.SetDefaultPageOpenerForTest), with one that records the call and
// opens nothing. A TestMain calls it before m.Run and passes the code m.Run
// returned to the function it returns, which lists the recorded pages on w
// and returns 1 when there is one: a test that signs in through a browser
// gives its sign-in an opener of its own. The query of a page, which has a
// long key, is left out of the list.
func FailOnBrowserOpen(set func(open func(pageURL string) error) (restore func())) func(code int, w io.Writer) int {
	set(func(pageURL string) error {
		opens.mu.Lock()
		defer opens.mu.Unlock()
		if u, err := url.Parse(pageURL); err == nil {
			u.RawQuery = ""
			pageURL = u.String()
		}
		opens.pages = append(opens.pages, pageURL+" "+callingTest())
		return nil
	})
	return func(code int, w io.Writer) int {
		opens.mu.Lock()
		defer opens.mu.Unlock()
		if len(opens.pages) == 0 {
			return code
		}
		text := "a test opened the default browser:\n  " + strings.Join(opens.pages, "\n  ") + "\n"
		if _, err := io.WriteString(w, text); err != nil {
			return 1
		}
		return 1
	}
}
