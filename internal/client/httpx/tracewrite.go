package httpx

import (
	"context"
	"errors"
	"net/http/httptrace"
	"sync/atomic"
)

// TraceWrite returns ctx with a trace that records how far net/http got in
// writing the request of a call, and a function that reports, from the call's
// error, whether the server may have received the whole request. A client that
// sends a write once calls TraceWrite before the request and calls the
// function after the call: an error after the request was sent can come after
// the server applied the change.
//
// The function reports true when net/http finished writing the request with no
// error. Over HTTP/1 that is when net/http writes the request into its buffer,
// before it flushes the buffer to the connection: a flush that fails still
// counts as sent. Over HTTP/2 it is after the flush of the last frame: an
// error of that flush counts as not sent, because the frame did not leave
// whole. net/http sends a request again only when the server cannot have
// processed it: over HTTP/1 when nothing of it reached the connection, over
// HTTP/2 after the server sent GOAWAY or REFUSED_STREAM, even when the whole
// request was written. The request still counts as sent when the second
// attempt fails before it writes. A failed flush and a failed second attempt
// both count as sent, and the user reads the object first.
//
// The function also reports true when err is the call's own context.Canceled or
// context.DeadlineExceeded (a stopped command, or http.Client.Timeout, whose
// deadline net/http puts on a context it makes inside the call), the headers
// had started to be written, and the write of the request had not ended. Over
// HTTP/2 the call returns on the context without waiting for the write of the
// last frame, and that frame can still reach the server. net/http calls
// WroteHeaderField when it starts to encode the headers (HTTP/2) or write them
// into its buffer (HTTP/1), and over HTTP/2 it calls WroteHeaders only after
// the flush of the HEADERS frame. A request with no body ends its stream with
// that frame; a call stopped while the frame is flushed counts as sent. An
// HTTP/2 call with no body that is stopped after net/http checked for a stop
// and before it calls the first WroteHeaderField counts as not sent, although
// net/http still sends that frame: there is only CPU work and no I/O between
// the two. An HTTP/2 call stopped while it waits to send its body counts as
// sent too. Over HTTP/1 an error of the round trip comes only after the write
// of the request ended; a body that blocks and then a stop counts as not sent.
// When the server responds before it read the whole request and the call is
// stopped while the response body is read, the write has not ended and the call
// counts as sent, although the server may not have the whole body.
//
// The function reports false when the write of the request ended with an
// error and no later write ended without one: the request was not sent whole,
// and the server cannot apply it. Over HTTP/2 no hook is called when the
// headers are over the server's limit, and WroteRequest is called with an
// error when a response that arrives first stops the body: both count as not
// sent. WroteHeaderField and WroteHeaders alone do not make the function
// report true: HTTP/2 calls them before and after a header write that fails,
// and the error of that call is the write error, not a stop or a deadline.
// The function reads err and never the caller's context, because
// http.Client's timeout is not set on that context.
func TraceWrite(ctx context.Context) (context.Context, func(err error) bool) {
	var wrote, writing atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteHeaderField: func(string, []string) { writing.Store(true) },
		WroteHeaders:     func() { writing.Store(true) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				wrote.Store(true)
			}
			writing.Store(false)
		},
	})
	return ctx, func(err error) bool {
		if wrote.Load() {
			return true
		}
		return writing.Load() && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
	}
}
