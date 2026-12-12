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
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	run := diagnosticTestRun(t, proxyRoutes{})
	run.browser = browser
	run.budget = 20 * time.Second
	cases := diagnosticCases(t, `{"cases":[{"name":"present","transport":"browser","operation":{"mode":"browser","timeout_ms":10000,"request":{"url":"`+target.URL+`"},"result":{"type":"text","selector":"#ready"}},"check":{"status":200,"contains":"stable fixture"}},{"name":"absent","transport":"browser","operation":{"mode":"browser","timeout_ms":700,"request":{"url":"`+target.URL+`"},"result":{"type":"text","selector":"h1"}},"check":{"status":200,"contains":"stable fixture"}}]}`, proxyRoutes{})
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
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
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
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	run := diagnosticTestRun(t, proxyRoutes{})
	run.browser = browser
	cases := diagnosticCases(t, `{"cases":[{"name":"challenge","transport":"browser","operation":{"mode":"browser","request":{"url":"`+target.URL+`"},"steps":[{"action":"click","selector":"#next"}]},"check":{"status":200,"contains":"fixture"}}]}`, proxyRoutes{})
	report := run.execute(context.Background(), cases)
	if next.Load() != 0 || report.StopReason != "refusal" || report.Cases[0].SourceStatus != 200 {
		t.Fatalf("clicks=%d %+v", next.Load(), report)
	}
}
