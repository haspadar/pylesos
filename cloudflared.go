package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
)

// cloudflaredFetcher decorates individual HTTP exchanges, retaining the plain
// fetcher's shared cookie jar and result extraction for the whole operation.
type cloudflaredFetcher struct {
	solver *cachedPass
	next   *PlainFetcher
}

func (f *cloudflaredFetcher) Fetch(ctx context.Context, o Operation) (Result, error) {
	plain := *f.next
	plain.doRequest = f.doRequest
	return plain.Fetch(ctx, o)
}

func (f *cloudflaredFetcher) doRequest(client *http.Client, req *http.Request, protected bool) (*http.Response, error) {
	if !protected {
		return client.Do(req)
	}
	pass, err := f.solver.Solve(req.Context(), req.URL.String())
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cookie", pass.Cookie)
	req.Header.Set("User-Agent", pass.UserAgent)
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	cleared := *client
	cleared.Transport = &passTransport{next: transport, origin: req.URL, failed: func() { f.solver.forget(req.URL.String()) }}
	return cleared.Do(req)
}

type passTransport struct {
	next   http.RoundTripper
	origin *url.URL
	failed func()
}

func (t *passTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(req)
	if !sameOrigin(t.origin, req.URL) {
		return response, err
	}
	if networkFailed(err) || (response != nil && (response.StatusCode == http.StatusForbidden || response.Header.Get("Cf-Mitigated") != "")) {
		t.failed()
	}
	if err == nil {
		response.Body = &passBody{ReadCloser: response.Body, failed: t.failed}
	}
	return response, err
}

// Only errors from network I/O reach this boundary. JSON decoding and body
// limits run afterwards and cannot invalidate a successfully accepted pass.
func networkFailed(err error) bool {
	return err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
}

type passBody struct {
	io.ReadCloser
	failed func()
}

func (b *passBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if networkFailed(err) {
		b.failed()
	}
	return n, err
}
