package httpx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTraceWriteReportsWhetherTheServerMayHaveTheRequest asserts the rule of
// the function TraceWrite returns, by calling the hooks of its trace. A write
// that ended with no error counts as sent, whatever the call's error. Headers
// written, or a write still open, count as sent only when the call's own
// error is a stop or a deadline. A write that ended with an error, and
// headers alone with any other error, count as not sent.
func TestTraceWriteReportsWhetherTheServerMayHaveTheRequest(t *testing.T) {
	t.Parallel()
	failed := httptrace.WroteRequestInfo{Err: errors.New("write: broken pipe")}
	stopped := &url.Error{Op: "Post", URL: "https://h", Err: context.Canceled}
	timedOut := &url.Error{Op: "Post", URL: "https://h", Err: context.DeadlineExceeded}
	reset := &url.Error{Op: "Post", URL: "https://h", Err: io.ErrUnexpectedEOF}
	// field calls WroteHeaderField if the trace sets it. A trace without that
	// hook has recorded nothing.
	field := func(tr *httptrace.ClientTrace) {
		if tr.WroteHeaderField != nil {
			tr.WroteHeaderField(":method", []string{"DELETE"})
		}
	}
	for _, tc := range []struct {
		name  string
		hooks func(*httptrace.ClientTrace)
		err   error
		want  bool
	}{
		{"nothing written", func(*httptrace.ClientTrace) {}, stopped, false},
		{"a whole write, then a reset", func(tr *httptrace.ClientTrace) { tr.WroteHeaders(); tr.WroteRequest(httptrace.WroteRequestInfo{}) }, reset, true},
		{"headers, then a stop", func(tr *httptrace.ClientTrace) { tr.WroteHeaders() }, stopped, true},
		{"headers, then a deadline", func(tr *httptrace.ClientTrace) { tr.WroteHeaders() }, timedOut, true},
		{"headers, then a reset", func(tr *httptrace.ClientTrace) { tr.WroteHeaders() }, reset, false},
		{"a header field, then a stop", field, stopped, true},
		{"a header field, then a reset", field, reset, false},
		{"a failed write, then a stop", func(tr *httptrace.ClientTrace) { tr.WroteHeaders(); tr.WroteRequest(failed) }, stopped, false},
		{"a failed write, then a whole write on a new connection", func(tr *httptrace.ClientTrace) {
			tr.WroteHeaders()
			tr.WroteRequest(failed)
			tr.WroteHeaders()
			tr.WroteRequest(httptrace.WroteRequestInfo{})
		}, reset, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, written := TraceWrite(t.Context())
			trace := httptrace.ContextClientTrace(ctx)
			require.NotNil(t, trace)
			tc.hooks(trace)
			assert.Equal(t, tc.want, written(tc.err))
		})
	}
}

// slowLastWrite passes a write that carries marker to the connection, then
// stops the call and waits before it returns, as a flush that waits on a full
// send buffer does.
type slowLastWrite struct {
	net.Conn
	marker []byte
	stop   context.CancelFunc
}

func (c slowLastWrite) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if bytes.Contains(p, c.marker) {
		c.stop()
		time.Sleep(300 * time.Millisecond)
	}
	return n, err
}

// TestACallStoppedDuringItsLastWriteCountsAsSent asserts, over HTTP/1 and
// over HTTP/2 without TLS on both sides, that a call stopped while the
// connection writes the end of its body reports the request as sent: the
// call returns the stop, and the server still receives the whole request.
// Over HTTP/2 the call returns before the write of the last DATA frame ends.
func TestACallStoppedDuringItsLastWriteCountsAsSent(t *testing.T) {
	t.Parallel()
	for _, http2 := range []bool{false, true} {
		name := "HTTP/1"
		if http2 {
			name = "HTTP/2"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const marker = "the-end-of-the-body"
			var gotWhole atomic.Bool
			var proto atomic.Value
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proto.Store(r.Proto)
				b, _ := io.ReadAll(r.Body)
				gotWhole.Store(strings.Contains(string(b), marker))
				time.Sleep(time.Second)
			}))
			srv.Config.Protocols = new(http.Protocols)
			srv.Config.Protocols.SetHTTP1(true)
			srv.Config.Protocols.SetUnencryptedHTTP2(true)
			srv.Start()
			t.Cleanup(srv.Close)

			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			tr := &http.Transport{Protocols: new(http.Protocols)}
			if http2 {
				tr.Protocols.SetUnencryptedHTTP2(true)
			} else {
				tr.Protocols.SetHTTP1(true)
			}
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return slowLastWrite{Conn: c, marker: []byte(marker), stop: stop}, nil
			}
			t.Cleanup(tr.CloseIdleConnections)
			tctx, written := TraceWrite(ctx)
			req, err := http.NewRequestWithContext(tctx, http.MethodPost, srv.URL+"/v3/x?action=y", strings.NewReader(`{"v":"`+marker+`"}`))
			require.NoError(t, err)
			resp, err := (&http.Client{Transport: tr}).Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			require.ErrorIs(t, err, context.Canceled)
			assert.True(t, written(err), "the request counts as sent")
			assert.Eventually(t, gotWhole.Load, 3*time.Second, 20*time.Millisecond, "the server receives the whole request")
			want := "HTTP/1.1"
			if http2 {
				want = "HTTP/2.0"
			}
			assert.Equal(t, want, proto.Load())
		})
	}
}

// slowEndStreamHeaders passes a write that has an HTTP/2 HEADERS frame with
// END_STREAM to the connection, then stops the call and waits before it
// returns, as a flush that waits on a full send buffer does.
type slowEndStreamHeaders struct {
	net.Conn
	stop context.CancelFunc
}

func (c slowEndStreamHeaders) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if bytes.HasPrefix(p, []byte("PRI ")) {
		return n, err
	}
	for off := 0; off+9 <= len(p); {
		length := int(p[off])<<16 | int(p[off+1])<<8 | int(p[off+2])
		const headersFrame, endStream = 0x1, 0x1
		if p[off+3] == headersFrame && p[off+4]&endStream != 0 {
			c.stop()
			time.Sleep(300 * time.Millisecond)
			break
		}
		off += 9 + length
	}
	return n, err
}

// TestAnHTTP2CallWithNoBodyStoppedWhileItsHeadersAreWrittenCountsAsSent
// asserts, over HTTP/2 without TLS on both sides, that a DELETE with no body
// stopped while the connection writes its HEADERS frame, which ends the
// stream, reports the request as sent: the call returns the stop before
// net/http calls WroteHeaders, and the server still receives the whole
// request.
func TestAnHTTP2CallWithNoBodyStoppedWhileItsHeadersAreWrittenCountsAsSent(t *testing.T) {
	t.Parallel()
	var got atomic.Bool
	var proto atomic.Value
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(r.Proto)
		got.Store(r.Method == http.MethodDelete)
		time.Sleep(time.Second)
	}))
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	tr := &http.Transport{Protocols: new(http.Protocols)}
	tr.Protocols.SetUnencryptedHTTP2(true)
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return slowEndStreamHeaders{Conn: c, stop: stop}, nil
	}
	t.Cleanup(tr.CloseIdleConnections)
	tctx, written := TraceWrite(ctx)
	req, err := http.NewRequestWithContext(tctx, http.MethodDelete, srv.URL+"/v3/cloudcredentials/x", nil)
	require.NoError(t, err)
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, written(err), "the request counts as sent")
	assert.Eventually(t, got.Load, 3*time.Second, 10*time.Millisecond, "the server receives the whole request")
	assert.Equal(t, "HTTP/2.0", proto.Load())
}

// stopMidBody is a request body that gives its first part, then stops the
// call and fails, as a body whose read is cut by a stopped command does.
type stopMidBody struct {
	first []byte
	stop  context.CancelFunc
	read  bool
}

func (b *stopMidBody) Read(p []byte) (int, error) {
	if !b.read {
		b.read = true
		return copy(p, b.first), nil
	}
	b.stop()
	return 0, context.Canceled
}

// TestACallStoppedWhileItsBodyFailsCountsAsNotSent asserts, over HTTP/1, that
// a call whose body write fails when the command is stopped reports the
// request as not sent: the headers were written, but the write of the
// request ended with an error, and the server cannot have the whole body.
func TestACallStoppedWhileItsBodyFailsCountsAsNotSent(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
	}))
	t.Cleanup(srv.Close)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	tctx, written := TraceWrite(ctx)
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, srv.URL, &stopMidBody{first: []byte(`{"v":`), stop: stop})
	require.NoError(t, err)
	resp, err := srv.Client().Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, written(err), "the request does not count as sent")
}

// blockMidBody is a request body that gives its first part, closes started,
// and then closes blocked and blocks until release is closed before it gives
// the rest. blocked is closed when the request body is asked for its second
// part, so the write of the request has not ended.
type blockMidBody struct {
	parts   [2][]byte
	i       int
	started chan struct{}
	blocked chan struct{}
	release chan struct{}
}

func (b *blockMidBody) Read(p []byte) (int, error) {
	switch b.i {
	case 0:
		b.i++
		n := copy(p, b.parts[0])
		close(b.started)
		return n, nil
	case 1:
		close(b.blocked)
		<-b.release
		b.i++
		return copy(p, b.parts[1]), nil
	}
	return 0, io.EOF
}

// newBlockMidBody returns a body of two parts and the function that releases
// its second part; the test's cleanup releases it too.
func newBlockMidBody(t *testing.T) (*blockMidBody, func()) {
	t.Helper()
	b := &blockMidBody{
		parts:   [2][]byte{[]byte(`{"a":"first-part",`), []byte(`"b":"second-part"}`)},
		started: make(chan struct{}),
		blocked: make(chan struct{}),
		release: make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(b.release) })
	t.Cleanup(release)
	return b, release
}

func (b *blockMidBody) size() int { return len(b.parts[0]) + len(b.parts[1]) }

// TestAnHTTP1CallStoppedWhileItsBodyBlocksCountsAsNotSent asserts that an
// HTTP/1 call stopped while the read of its body blocks, after its first
// part was written, reports the request as not sent: the call returns only
// after the write of the request ended with an error, and the server never
// gets the whole body.
func TestAnHTTP1CallStoppedWhileItsBodyBlocksCountsAsNotSent(t *testing.T) {
	t.Parallel()
	got := make(chan int, 1)
	var proto atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(r.Proto)
		b, _ := io.ReadAll(r.Body)
		got <- len(b)
	}))
	t.Cleanup(srv.Close)
	body, release := newBlockMidBody(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() {
		<-body.started
		stop()
		time.Sleep(300 * time.Millisecond)
		release()
	}()
	tctx, written := TraceWrite(ctx)
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, srv.URL, body)
	require.NoError(t, err)
	req.ContentLength = int64(body.size())
	resp, err := srv.Client().Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, written(err), "the request does not count as sent")
	select {
	case n := <-got:
		assert.Less(t, n, body.size(), "the server does not get the whole body")
	case <-time.After(3 * time.Second):
		t.Fatal("the server's handler did not end")
	}
	assert.Equal(t, "HTTP/1.1", proto.Load())
}

// TestAStopAfterAnHTTP1ResponseThatCameBeforeTheBodyCountsAsSent asserts that
// when an HTTP/1 server responds before it read the request body, and the
// call is stopped while the response body is read and the request body
// still blocks, the request counts as sent although the server does not get
// the whole body: the headers were written and the write of the request had
// not ended. The function reports sent and the error tells the user to read
// the object first. The stop comes after the request body blocks on its
// second part; before that the stop can close the connection ahead of the
// first body write, which ends the write of the request with an error.
func TestAStopAfterAnHTTP1ResponseThatCameBeforeTheBodyCountsAsSent(t *testing.T) {
	t.Parallel()
	got := make(chan int, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.EnableFullDuplex(); err != nil {
			got <- -1
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		_ = rc.Flush()
		b, _ := io.ReadAll(r.Body)
		got <- len(b)
	}))
	t.Cleanup(srv.Close)
	body, release := newBlockMidBody(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	tctx, written := TraceWrite(ctx)
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, srv.URL, body)
	require.NoError(t, err)
	req.ContentLength = int64(body.size())
	resp, err := srv.Client().Do(req)
	require.NoError(t, err, "the response arrives while the request body blocks")
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, "HTTP/1.1", resp.Proto)
	first := make([]byte, len("partial"))
	_, err = io.ReadFull(resp.Body, first)
	require.NoError(t, err)
	select {
	case <-body.blocked:
	case <-time.After(10 * time.Second):
		t.Fatal("the request body did not block on its second part")
	}
	stop()
	_, err = io.ReadAll(resp.Body)
	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, written(err), "the request counts as sent")
	release()
	select {
	case n := <-got:
		assert.Less(t, n, body.size(), "the server does not get the whole body")
		assert.GreaterOrEqual(t, n, 0, "the server reads the request body after it responded")
	case <-time.After(3 * time.Second):
		t.Fatal("the server's handler did not end")
	}
}
