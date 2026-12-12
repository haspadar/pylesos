package main

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type upstreamIdleTimeout struct{}

func (upstreamIdleTimeout) Error() string   { return "upstream idle timeout" }
func (upstreamIdleTimeout) Timeout() bool   { return true }
func (upstreamIdleTimeout) Temporary() bool { return true }

var errUpstreamIdleTimeout = upstreamIdleTimeout{}

// idleTransport owns one timer per exchange, outside admission and solving.
// Headers are observed only when RoundTrip returns; body bytes before gzip.
type idleTransport struct {
	next    http.RoundTripper
	timeout time.Duration
}

func (t *idleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	next := t.next
	if next == nil {
		next = http.DefaultTransport
	}
	ctx, cancel := context.WithCancelCause(req.Context())
	guard := newIdleGuard(t.timeout, cancel)
	out := req.Clone(ctx)
	// Prevent net/http from hiding compressed progress inside its gzip reader.
	// Match its automatic gzip negotiation only for a known HTTP transport.
	transport, known := next.(*http.Transport)
	autoGzip := known && !transport.DisableCompression && out.Header.Get("Accept-Encoding") == "" &&
		out.Header.Get("Range") == "" && out.Method != http.MethodHead
	if autoGzip {
		out.Header.Set("Accept-Encoding", "gzip")
	}
	response, err := next.RoundTrip(out)
	if err != nil {
		guard.finish()
		return nil, idleError(req.Context(), ctx, err)
	}
	guard.progress()
	body := &idleBody{ReadCloser: response.Body, guard: guard, parent: req.Context(), ctx: ctx}
	response.Body = body
	if autoGzip && strings.EqualFold(response.Header.Get("Content-Encoding"), "gzip") {
		response.Body = &idleGzipBody{body: body}
		response.Header.Del("Content-Encoding")
		response.Header.Del("Content-Length")
		response.ContentLength = -1
		response.Uncompressed = true
	}
	return response, nil
}

type idleGuard struct {
	mu       sync.Mutex
	timer    *time.Timer
	deadline time.Time
	timeout  time.Duration
	stopped  bool
	cancel   context.CancelCauseFunc
}

func newIdleGuard(timeout time.Duration, cancel context.CancelCauseFunc) *idleGuard {
	g := &idleGuard{timeout: timeout, deadline: time.Now().Add(timeout), cancel: cancel}
	g.mu.Lock()
	g.timer = time.AfterFunc(timeout, g.expire)
	g.mu.Unlock()
	return g
}

func (g *idleGuard) expire() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return
	}
	// A callback already queued before progress must not expire the new interval.
	if remaining := time.Until(g.deadline); remaining > 0 {
		g.timer.Reset(remaining)
		return
	}
	g.stopped = true
	g.cancel(errUpstreamIdleTimeout)
}

func (g *idleGuard) progress() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.stopped {
		g.deadline = time.Now().Add(g.timeout)
		g.timer.Reset(g.timeout)
	}
}

func (g *idleGuard) finish() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.stopped {
		g.stopped = true
		g.timer.Stop()
		g.cancel(nil)
	}
}

func idleError(parent, exchange context.Context, err error) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	if context.Cause(exchange) == errUpstreamIdleTimeout {
		return errUpstreamIdleTimeout
	}
	return err
}

type idleBody struct {
	io.ReadCloser
	guard  *idleGuard
	parent context.Context
	ctx    context.Context
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.guard.finish()
	} else if n > 0 {
		b.guard.progress()
	}
	return n, idleError(b.parent, b.ctx, err)
}

func (b *idleBody) Close() error {
	b.guard.finish()
	return b.ReadCloser.Close()
}

// Like net/http's automatic gzip reader, initialize lazily on the first Read.
type idleGzipBody struct {
	body   *idleBody
	reader *gzip.Reader
	err    error
}

func (b *idleGzipBody) Read(p []byte) (int, error) {
	if b.reader == nil && b.err == nil {
		b.reader, b.err = gzip.NewReader(b.body)
	}
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.reader.Read(p)
	return n, idleError(b.body.parent, b.body.ctx, err)
}

func (b *idleGzipBody) Close() error { return b.body.Close() }
