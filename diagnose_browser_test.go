package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiagnoseBrowserSelectorIsNotNetworkTimeout(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><main id="ready">stable fixture</main>`)
	}))
	defer target.Close()
	browser := diagnosticWarmBrowser(t)
	run := diagnosticTestRun(t, proxyRoutes{})
	run.browser = browser
	run.budget = 45 * time.Second
	cases := diagnosticCases(t, `{"cases":[{"name":"present","transport":"browser","operation":{"mode":"browser","timeout_ms":30000,"request":{"url":"`+target.URL+`"},"result":{"type":"text","selector":"#ready"}},"check":{"status":200,"contains":"stable fixture"}},{"name":"absent","transport":"browser","operation":{"mode":"browser","timeout_ms":700,"request":{"url":"`+target.URL+`"},"result":{"type":"text","selector":"h1"}},"check":{"status":200,"contains":"stable fixture"}}]}`, proxyRoutes{})
	report := run.execute(context.Background(), cases)
	if len(report.Cases) != 2 {
		t.Fatalf("%+v", report)
	}
	if report.Cases[0].CheckStatus != "pass" {
		t.Fatalf("%+v", report.Cases[0])
	}
	if item := report.Cases[1]; item.SourceStatus != 200 || item.ClientStatus != "timeout" || item.Phase != "extraction" {
		t.Fatalf("%+v", item)
	}
}
func TestDiagnoseBrowserBlocksSideEffects(t *testing.T) {
	var posts atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><button id="send" onclick="fetch('/write',{method:'POST'}).catch(()=>{})">Send</button><main>fixture</main>`)
	}))
	defer target.Close()
	browser := diagnosticWarmBrowser(t)
	run := diagnosticTestRun(t, proxyRoutes{})
	run.browser = browser
	cases := diagnosticCases(t, `{"step_sets":{"send":[{"action":"click","selector":"#send"},{"action":"wait_for","selector":"#never"}]},"cases":[{"name":"blocked","transport":"browser","step_set":"send","operation":{"mode":"browser","timeout_ms":3000,"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"fixture"}}]}`, proxyRoutes{})
	report := run.execute(context.Background(), cases)
	if posts.Load() != 0 || report.Cases[0].ClientStatus != "unsafe_method_blocked" || report.Cases[0].Phase != "steps" {
		t.Fatalf("posts=%d %+v", posts.Load(), report)
	}
}
func TestDiagnoseBrowserStopsChallengeBeforeSteps(t *testing.T) {
	var next atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/clicked" {
			next.Add(1)
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><script>window._cf_chl_opt={}</script><a id="next" href="/clicked">Next</a>`)
	}))
	defer target.Close()
	browser := diagnosticWarmBrowser(t)
	run := diagnosticTestRun(t, proxyRoutes{})
	run.browser = browser
	cases := diagnosticCases(t, `{"cases":[{"name":"challenge","transport":"browser","operation":{"mode":"browser","request":{"url":"`+target.URL+`"},"steps":[{"action":"click","selector":"#next"}]},"check":{"status":200,"contains":"fixture"}}]}`, proxyRoutes{})
	report := run.execute(context.Background(), cases)
	if next.Load() != 0 || report.StopReason != "refusal" || report.Cases[0].SourceStatus != 200 {
		t.Fatalf("clicks=%d %+v", next.Load(), report)
	}
}

func TestDiagnoseBrowserBlocksPopupBeforeItsScript(t *testing.T) {
	var posts atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/popup" {
			_, _ = io.WriteString(w, `<!doctype html><script>fetch('/write',{method:'POST'})</script>`)
			return
		}
		_, _ = io.WriteString(w, `<!doctype html><main>fixture</main><script>window.open('/popup')</script>`)
	}))
	defer target.Close()
	browser := diagnosticWarmBrowser(t)
	run := diagnosticTestRun(t, proxyRoutes{})
	run.browser = browser
	cases := diagnosticCases(t, `{"cases":[{"name":"popup","transport":"browser","operation":{"mode":"browser","timeout_ms":2000,"request":{"url":"`+target.URL+`"},"steps":[{"action":"wait_for","selector":"#never"}]},"check":{"status":200,"contains":"fixture"}}]}`, proxyRoutes{})
	report := run.execute(context.Background(), cases)
	if posts.Load() != 0 || report.Cases[0].ClientStatus != "child_target_blocked" {
		t.Fatalf("posts=%d %+v", posts.Load(), report)
	}
}
func TestDiagnoseBrowserNamedProxy(t *testing.T) {
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "CONNECT" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Host != "source.invalid" {
			t.Errorf("неожиданный адрес %s", r.URL)
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><main id="ready">fixture</main>`)
	}))
	defer proxy.Close()
	routes, err := (proxyConfig{Proxies: map[string]string{"fixture": proxy.URL}}).routes()
	if err != nil {
		t.Fatal(err)
	}
	browser := diagnosticWarmBrowser(t)
	run := diagnosticTestRun(t, routes)
	run.browser = browser
	cases := diagnosticCases(t, `{"cases":[{"name":"proxy","transport":"browser","operation":{"mode":"browser","proxy":"fixture","request":{"url":"http://source.invalid/"},"result":{"type":"text","selector":"#ready"}},"check":{"status":200,"contains":"fixture"}}]}`, routes)
	report := run.execute(context.Background(), cases)
	if hits.Load() < 1 || report.Cases[0].CheckStatus != "pass" || report.Cases[0].Route != "proxy:fixture" {
		t.Fatalf("hits=%d %+v", hits.Load(), report)
	}
}

// Cold Chromium startup is outside negative-test deadlines. Warm through the
// public Fetcher against a separate read-only page, never the active fixture.
func diagnosticWarmBrowser(t *testing.T) *BrowserFetcher {
	t.Helper()
	browser := newDiagnosticBrowserFetcher(browserExecutable(t))
	t.Cleanup(browser.Close)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<!doctype html><main>warm</main>")
	}))
	defer fixture.Close()
	operation := Operation{Mode: "browser", Request: &Request{URL: fixture.URL}}
	if err := operation.validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := browser.Fetch(ctx, operation)
	if err != nil || result.Status != 200 {
		t.Fatalf("запуск Chromium: status=%d error=%v", result.Status, err)
	}
	return browser
}
