package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestIdleSetting(t *testing.T) {
	for _, setting := range []string{`-1`, `300001`, `1.5`, `"100"`, `true`} {
		t.Run(setting, func(t *testing.T) {
			r := postOperation(t, &FetchHandler{}, `{"idle_timeout_ms":`+setting+`,"request":{"url":"http://example.invalid"}}`)
			if r.Code != http.StatusBadRequest {
				t.Fatalf("HTTP %d: %s", r.Code, r.Body)
			}
		})
	}
	for _, mode := range []string{"plain", "browser"} {
		for _, value := range []int{0, 1, 300000} {
			o, err := decodeOperation(strings.NewReader(fmt.Sprintf(`{"mode":%q,"idle_timeout_ms":%d,"request":{"url":"http://example.invalid"}}`, mode, value)))
			if mode == "browser" && value > 0 {
				if err == nil {
					t.Fatal("browser accepted idle limit")
				}
				continue
			}
			if err != nil || o.IdleTimeoutMS != value {
				t.Fatalf("operation=%+v error=%v", o, err)
			}
		}
	}
}

func TestPlainIdleSilence(t *testing.T) {
	for _, phase := range []string{"headers", "body"} {
		t.Run(phase, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if phase == "body" {
					w.WriteHeader(http.StatusForbidden)
					_ = http.NewResponseController(w).Flush()
				}
				<-r.Context().Done()
			}))
			defer upstream.Close()
			r := postOperation(t, &FetchHandler{Plain: &PlainFetcher{}}, fmt.Sprintf(`{"timeout_ms":6000,"idle_timeout_ms":100,"request":{"url":%q}}`, upstream.URL))
			if r.Code != http.StatusGatewayTimeout || !strings.Contains(r.Body.String(), "upstream idle timeout") {
				t.Fatalf("HTTP %d: %s", r.Code, r.Body)
			}
		})
	}
}

func TestPlainIdleProgressAndOverallCap(t *testing.T) {
	for _, overall := range []int{3000, 180} {
		t.Run(fmt.Sprint(overall), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ticker := time.NewTicker(30 * time.Millisecond)
				defer ticker.Stop()
				for range 12 {
					select {
					case <-r.Context().Done():
						return
					case <-ticker.C:
					}
					_, _ = io.WriteString(w, "x")
					_ = http.NewResponseController(w).Flush()
				}
			}))
			defer upstream.Close()
			r := postOperation(t, &FetchHandler{Plain: &PlainFetcher{}}, fmt.Sprintf(`{"timeout_ms":%d,"idle_timeout_ms":150,"request":{"url":%q}}`, overall, upstream.URL))
			if overall == 180 {
				if r.Code != 504 || strings.Contains(r.Body.String(), "upstream idle timeout") {
					t.Fatalf("HTTP %d: %s", r.Code, r.Body)
				}
				return
			}
			if got := decodeResult(t, r).Body; got != strings.Repeat("x", 12) {
				t.Fatalf("body=%q", got)
			}
		})
	}
}

func TestPlainIdleOmittedOrZero(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := waitUntil(r.Context(), time.Now().Add(80*time.Millisecond)); err == nil {
			_, _ = io.WriteString(w, "done")
		}
	}))
	defer upstream.Close()
	for _, setting := range []string{"", `,"idle_timeout_ms":0`} {
		r := postOperation(t, &FetchHandler{Plain: &PlainFetcher{}}, fmt.Sprintf(`{"request":{"url":%q}%s}`, upstream.URL, setting))
		if got := decodeResult(t, r).Body; got != "done" {
			t.Fatalf("body=%q", got)
		}
	}
}

func TestPlainIdleCancellation(t *testing.T) {
	arrived := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(arrived); <-r.Context().Done() }))
	defer upstream.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (&PlainFetcher{}).Fetch(ctx, Operation{IdleTimeoutMS: 300000, Requests: []Request{{Method: "GET", URL: upstream.URL}}})
		done <- err
	}()
	<-arrived
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt upstream")
	}
}

func TestPlainIdleStatus(t *testing.T) {
	for _, status := range []int{200, 204, 403, 429, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(status)
			}))
			defer upstream.Close()
			r := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"idle_timeout_ms":500,"request":{"url":%q}}`, upstream.URL))
			if got := decodeResult(t, r).Status; got != status {
				t.Fatalf("status=%d", got)
			}
		})
	}
}

// A valid gzip member with a long optional filename produces network progress
// without any decompressed bytes, exercising observation below the gzip reader.
func TestPlainIdleGzipProgress(t *testing.T) {
	var encoded bytes.Buffer
	writer := gzip.NewWriter(&encoded)
	writer.Name = strings.Repeat("n", 400)
	_, _ = io.WriteString(writer, "payload")
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Error("missing gzip negotiation")
		}
		w.Header().Set("Content-Encoding", "GZip")
		data := encoded.Bytes()
		for len(data) > 0 {
			n := min(50, len(data))
			_, _ = w.Write(data[:n])
			_ = http.NewResponseController(w).Flush()
			data = data[n:]
			if err := waitUntil(r.Context(), time.Now().Add(25*time.Millisecond)); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	result := decodeResult(t, postOperation(t, &FetchHandler{Plain: &PlainFetcher{}}, fmt.Sprintf(`{"idle_timeout_ms":150,"request":{"url":%q}}`, upstream.URL)))
	if result.Body != "payload" || result.Headers.Get("Content-Encoding") != "" {
		t.Fatalf("result=%+v", result)
	}
}

func TestPlainIdleRedirectChainAndProxy(t *testing.T) {
	var arrivals atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrivals.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://other.invalid/done", http.StatusFound)
			return
		}
		if r.URL.Path == "/silent" {
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer proxy.Close()
	endpoint, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(endpoint)}
	defer transport.CloseIdleConnections()
	h := &FetchHandler{proxies: map[string]Fetcher{"east": &PlainFetcher{Transport: transport}}, pools: map[string]*proxyPool{"pool": {members: []string{"east", "absent"}}}}
	r := postOperation(t, h, `{"proxy":"pool","idle_timeout_ms":150,"requests":[{"url":"http://target.invalid/redirect"},{"url":"http://target.invalid/silent"}]}`)
	if r.Code != 504 || !strings.Contains(r.Body.String(), "upstream idle timeout") || arrivals.Load() != 3 {
		t.Fatalf("HTTP %d: %s; arrivals=%d", r.Code, r.Body, arrivals.Load())
	}
}

func TestPlainIdleRetryKeepsProxy(t *testing.T) {
	var attempts atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "recovered")
	}))
	defer proxy.Close()
	endpoint, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(endpoint)}
	defer transport.CloseIdleConnections()
	h := &FetchHandler{proxies: map[string]Fetcher{"east": retryFetcher{next: &PlainFetcher{Transport: transport}}}, pools: map[string]*proxyPool{"pool": {members: []string{"east", "absent"}}}}
	result := decodeResult(t, postOperation(t, h, `{"proxy":"pool","idle_timeout_ms":100,"request":{"url":"http://target.invalid/"}}`))
	if result.Body != "recovered" || attempts.Load() != 2 {
		t.Fatalf("body=%q attempts=%d", result.Body, attempts.Load())
	}
}

func TestIdleTimerProgressAndFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		g := newIdleGuard(time.Second, cancel)
		time.Sleep(800 * time.Millisecond)
		g.progress()
		// Simulate an old callback queued before a reset.
		g.expire()
		time.Sleep(800 * time.Millisecond)
		if ctx.Err() != nil {
			t.Fatal("old callback expired active exchange")
		}
		g.finish()
		time.Sleep(2 * time.Second)
		if context.Cause(ctx) == errUpstreamIdleTimeout {
			t.Fatal("timer expired completed exchange")
		}
	})
}

func TestIdleTimerExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		g := newIdleGuard(time.Second, cancel)
		time.Sleep(time.Second)
		synctest.Wait()
		g.finish()
		if context.Cause(ctx) != errUpstreamIdleTimeout {
			t.Fatalf("cause=%v", context.Cause(ctx))
		}
	})
}

func TestPlainIdleDoesNotExpandRetryEligibility(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			var attempts atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { attempts.Add(1); <-r.Context().Done() }))
			defer upstream.Close()
			r := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"idle_timeout_ms":60,"request":{"method":%q,"url":%q}}`, method, upstream.URL))
			want := int32(2)
			if method == http.MethodPost {
				want = 1
			}
			if r.Code != http.StatusGatewayTimeout || attempts.Load() != want {
				t.Fatalf("HTTP %d: attempts=%d want=%d", r.Code, attempts.Load(), want)
			}
		})
	}
}

func TestPlainIdlePreservesExplicitCompression(t *testing.T) {
	var encoded bytes.Buffer
	writer := gzip.NewWriter(&encoded)
	_, _ = io.WriteString(writer, "hello")
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(encoded.Bytes())
	}))
	defer upstream.Close()
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			transport := &http.Transport{DisableCompression: disabled}
			defer transport.CloseIdleConnections()
			o := Operation{IdleTimeoutMS: 1000, Requests: []Request{{Method: http.MethodGet, URL: upstream.URL, Headers: map[string]string{"Accept-Encoding": "gzip"}}}}
			got, err := (&PlainFetcher{Transport: transport}).Fetch(t.Context(), o)
			if err != nil {
				t.Fatal(err)
			}
			if got.Body != encoded.String() || got.Headers.Get("Content-Encoding") != "gzip" {
				t.Fatalf("result=%+v", got)
			}
		})
	}
}

type idleTestBody struct {
	read   func([]byte) (int, error)
	closed bool
}

func (b *idleTestBody) Read(p []byte) (int, error) { return b.read(p) }
func (b *idleTestBody) Close() error               { b.closed = true; return nil }

func TestPlainIdleClosesBodyOnReadError(t *testing.T) {
	failure := errors.New("broken body")
	body := &idleTestBody{read: func([]byte) (int, error) { return 0, failure }}
	transport := passTestTransport{send: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: body}, nil
	}}
	_, err := (&PlainFetcher{Transport: transport}).Fetch(t.Context(), Operation{IdleTimeoutMS: 1000, Requests: []Request{{Method: http.MethodGet, URL: "http://example.invalid"}}})
	if !errors.Is(err, failure) || !body.closed {
		t.Fatalf("err=%v closed=%v", err, body.closed)
	}
}

func TestPlainIdleLongOverallDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		start := time.Now()
		transport := passTestTransport{send: func(req *http.Request) (*http.Response, error) {
			body := &idleTestBody{read: func(p []byte) (int, error) {
				if err := waitUntil(req.Context(), time.Now().Add(900*time.Millisecond)); err != nil {
					return 0, err
				}
				p[0] = 'x'
				return 1, nil
			}}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body}, nil
		}}
		_, err := (&PlainFetcher{Transport: transport}).Fetch(ctx, Operation{IdleTimeoutMS: 1000, Requests: []Request{{Method: http.MethodGet, URL: "http://example.invalid"}}})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 6*time.Second {
			t.Fatalf("err=%v elapsed=%v", err, time.Since(start))
		}
	})
}
