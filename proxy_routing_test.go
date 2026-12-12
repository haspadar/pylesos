package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestProxyPoolConcurrentOperations(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	arrivals := make(chan string, 2)
	release := make(chan struct{})
	released := false
	handler := &FetchHandler{
		proxies: make(map[string]Fetcher),
		pools: map[string]*proxyPool{
			"pool": {members: []string{"east", "west"}},
		},
		slots: make(chan struct{}, 2),
	}
	for _, name := range []string{"east", "west"} {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			arrivals <- name
			select {
			case <-release:
				_, _ = fmt.Fprint(w, name)
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(proxy.Close)
		endpoint, err := url.Parse(proxy.URL)
		if err != nil {
			t.Fatal(err)
		}
		transport := &http.Transport{Proxy: http.ProxyURL(endpoint)}
		t.Cleanup(transport.CloseIdleConnections)
		handler.proxies[name] = &PlainFetcher{Transport: transport}
	}
	newRequest := func() *http.Request {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/fetch", strings.NewReader(
			`{"mode":"plain","proxy":"pool","request":{"url":"http://target.invalid/"}}`,
		))
		req.Header.Set("Content-Type", "application/json")
		return req
	}
	results := make(chan int, 2)
	for range 2 {
		go func() {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, newRequest())
			results <- recorder.Code
		}()
	}
	defer func() {
		if !released {
			close(release)
		}
	}()
	seen := make(map[string]bool)
	for range 2 {
		select {
		case name := <-arrivals:
			seen[name] = true
		case status := <-results:
			t.Fatalf("operation returned %d before both proxies received requests", status)
		case <-ctx.Done():
			t.Fatal("both proxy requests did not arrive concurrently")
		}
	}
	if !seen["east"] || !seen["west"] {
		t.Fatalf("proxy endpoints used: %v", seen)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, newRequest())
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status at concurrency limit: %d", recorder.Code)
	}
	close(release)
	released = true
	for range 2 {
		select {
		case status := <-results:
			if status != http.StatusOK {
				t.Fatalf("proxied operation returned %d", status)
			}
		case <-ctx.Done():
			t.Fatal("proxied operations did not finish")
		}
	}
}

func TestBrowserProxyPoolConcurrentOperations(t *testing.T) {
	browser := newBrowserFetcher(browserExecutable(t), false, 2)
	t.Cleanup(browser.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	arrivals := make(chan string, 2)
	release := make(chan struct{})
	handler := &FetchHandler{
		proxies:        make(map[string]Fetcher),
		browserProxies: make(map[string]Fetcher),
		pools: map[string]*proxyPool{
			"pool": {members: []string{"east", "west"}, browserCompatible: true},
		},
	}
	for _, name := range []string{"east", "west"} {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/page" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			arrivals <- name
			select {
			case <-release:
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprintf(w, "<html><body>%s</body></html>", name)
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(proxy.Close)
		fetcher := browserProxyFetcher{browser: browser, proxy: proxy.URL}
		handler.proxies[name] = fetcher
		handler.browserProxies[name] = fetcher
	}
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			recorder := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/fetch", strings.NewReader(
				`{"mode":"browser","timeout_ms":30000,"proxy":"pool","request":{"url":"http://127.0.0.1:18080/page"}}`,
			))
			req.Header.Set("Content-Type", "application/json")
			handler.ServeHTTP(recorder, req)
			results <- recorder
		}()
	}
	seen := make(map[string]bool)
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	for range 2 {
		select {
		case name := <-arrivals:
			seen[name] = true
		case response := <-results:
			t.Fatalf("operation returned before both browser requests arrived: %d %s", response.Code, response.Body)
		case <-ctx.Done():
			t.Fatal("proxy requests from Chromium did not overlap")
		}
	}
	close(release)
	released = true
	if !seen["east"] || !seen["west"] {
		t.Fatalf("Chromium used endpoints: %v", seen)
	}
	for range 2 {
		select {
		case response := <-results:
			if response.Code != http.StatusOK {
				t.Fatalf("browser proxy operation returned %d: %s", response.Code, response.Body)
			}
		case <-ctx.Done():
			t.Fatal("browser proxy operations did not finish")
		}
	}
}
