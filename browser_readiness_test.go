package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
)

func TestBrowserReadinessValidation(t *testing.T) {
	for _, test := range []struct {
		field, mode string
		valid       bool
	}{
		{``, `browser`, true}, {`,"wait_until":"load"`, `browser`, true}, {`,"wait_until":"domcontentloaded"`, `browser`, true},
		{`,"wait_until":"networkidle"`, `browser`, false}, {`,"wait_until":"DOMContentLoaded"`, `browser`, false},
		{`,"wait_until":""`, `browser`, false}, {`,"wait_until":null`, `browser`, false}, {`,"wait_until":1`, `browser`, false},
		{`,"wait_until":"load"`, `plain`, false}, {`,"wait_until":"domcontentloaded"`, ``, false},
	} {
		t.Run(test.mode+test.field, func(t *testing.T) {
			_, err := decodeOperation(strings.NewReader(fmt.Sprintf(`{"mode":%q,"request":{"url":"http://127.0.0.1/"}%s}`, test.mode, test.field)))
			if (err == nil) != test.valid {
				t.Fatalf("valid=%v err=%v", test.valid, err)
			}
		})
	}
}

func TestBrowserReadinessHangingResource(t *testing.T) {
	browser := diagnosticWarmBrowser(t)
	for _, test := range []struct {
		name, option string
		status       int
	}{
		{"default load", "", 504}, {"explicit load", `,"wait_until":"load"`, 504}, {"DOMContentLoaded", `,"wait_until":"domcontentloaded"`, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/hang":
					<-r.Context().Done()
				case "/":
					calls.Add(1)
					w.Header().Set("Content-Type", "text/html")
					w.Header().Set("X-Fixture", "initial")
					_, _ = io.WriteString(w, `<img src="/hang"><a id="phone"></a><script>addEventListener('DOMContentLoaded',()=>{document.querySelector('#phone').href='tel:123';document.querySelector('#phone').textContent='Ready at DOMContentLoaded'})</script>`)
				default:
					w.WriteHeader(404)
				}
			}))
			defer target.Close()
			response := postOperation(t, &FetchHandler{Browser: browser}, fmt.Sprintf(`{"mode":"browser","request":{"url":%q},"attempt_timeout_ms":800,"overall_timeout_ms":5000,"retry_policy":{"attempts":3,"backoff_ms":1,"errors":["transport","timeout"]}%s}`, target.URL, test.option))
			if response.Code != test.status || calls.Load() != 1 {
				t.Fatalf("api=%d requests=%d body=%s", response.Code, calls.Load(), response.Body)
			}
			if test.status == 200 {
				result := decodeResult(t, response)
				if result.Status != 200 || result.Headers.Get("X-Fixture") != "initial" || !strings.Contains(result.Body, `href="tel:123"`) || !strings.Contains(result.Body, `>Ready at DOMContentLoaded</a>`) {
					t.Fatalf("result=%+v", result)
				}
			}
		})
	}
}

func TestBrowserReadinessResponsesAndRetry(t *testing.T) {
	browser := diagnosticWarmBrowser(t)
	for _, test := range []struct {
		name                string
		status              int
		challenge, redirect bool
		calls               int32
	}{
		{name: "recover", status: 503, calls: 2}, {name: "unauthorized", status: 401, calls: 1}, {name: "forbidden", status: 403, calls: 1},
		{name: "challenge", status: 503, challenge: true, calls: 1}, {name: "redirect", status: 200, redirect: true, calls: 1},
		{name: "no content", status: 204, calls: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls, actions atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/hang":
					<-r.Context().Done()
				case "/action":
					actions.Add(1)
					_, _ = io.WriteString(w, "Clicked")
				case "/start":
					n := calls.Add(1)
					if test.redirect {
						http.Redirect(w, r, "/final", http.StatusFound)
						return
					}
					w.Header().Set("Content-Type", "text/html")
					w.Header().Set("X-Fixture", "initial")
					if n == 1 {
						if test.challenge {
							w.Header().Set("Cf-Mitigated", "challenge")
						}
						w.WriteHeader(test.status)
					}
					_, _ = io.WriteString(w, `<img src="/hang"><button id="go" onclick="fetch('/action')">Go</button>`)
				case "/final":
					w.Header().Set("Content-Type", "text/html")
					w.Header().Set("X-Fixture", "redirected")
					_, _ = io.WriteString(w, `<img src="/hang"><button id="go" onclick="fetch('/action')">Go</button>`)
				default:
					w.WriteHeader(404)
				}
			}))
			defer target.Close()
			response := postOperation(t, &FetchHandler{Browser: browser}, fmt.Sprintf(`{"mode":"browser","wait_until":"domcontentloaded","request":{"url":%q},"attempt_timeout_ms":2000,"overall_timeout_ms":10000,"retry_policy":{"attempts":3,"backoff_ms":1,"errors":["transport","timeout"]},"steps":[{"action":"click","selector":"#go","wait_for_response":{"method":"GET","url":%q,"save_as":"action"}}]}`, target.URL+"/start", target.URL+"/action"))
			result := decodeResult(t, response)
			wantStatus, wantActions, header := test.status, int32(0), "initial"
			if test.status == 200 || (test.status == 503 && !test.challenge) {
				wantStatus, wantActions = 200, 1
			}
			if test.redirect {
				header = "redirected"
			}
			if result.Status != wantStatus || calls.Load() != test.calls || actions.Load() != wantActions || result.Headers.Get("X-Fixture") != header {
				t.Fatalf("calls=%d actions=%d result=%+v", calls.Load(), actions.Load(), result)
			}
		})
	}
}

func TestBrowserReadinessDiagnosticExport(t *testing.T) {
	browser := diagnosticWarmBrowser(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hang" {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<p>Ready</p><img src="/hang">`)
	}))
	defer target.Close()
	cases := diagnosticCases(t, fmt.Sprintf(`{"cases":[{"name":"dom","transport":"browser","operation":{"mode":"browser","wait_until":"domcontentloaded","timeout_ms":2000,"request":{"url":%q}},"check":{"status":200,"contains":"Ready"}}]}`, target.URL), proxyRoutes{})
	run := diagnosticTestRun(t, proxyRoutes{})
	run.browser = browser
	report := run.execute(t.Context(), cases)
	if report.Cases[0].CheckStatus != "pass" {
		t.Fatalf("report=%+v", report)
	}
	path := filepath.Join(t.TempDir(), "operation.json")
	if err := exportDiagnostic(cases, report, "dom", path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	exported, err := decodeOperation(strings.NewReader(string(data)))
	if err != nil || exported.WaitUntil != "domcontentloaded" {
		t.Fatalf("operation=%s err=%v", data, err)
	}
}

func TestBrowserReadinessCancellation(t *testing.T) {
	browser := diagnosticWarmBrowser(t)
	arrived := make(chan struct{}, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			arrived <- struct{}{}
			<-r.Context().Done()
		}
	}))
	defer target.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	o, err := decodeOperation(strings.NewReader(fmt.Sprintf(`{"mode":"browser","wait_until":"domcontentloaded","request":{"url":%q}}`, target.URL)))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := browser.Fetch(ctx, o); done <- err }()
	select {
	case <-arrived:
		cancel()
	case <-ctx.Done():
		t.Fatal("navigation did not arrive")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not finish")
	}
}

func TestReadinessWatcherIgnoresOtherDocuments(t *testing.T) {
	w := &readinessWatcher{frame: "main", previous: "old", done: make(chan struct{})}
	if err := w.selectLoader("new"); err != nil {
		t.Fatal(err)
	}
	w.observe(&network.EventResponseReceived{FrameID: "main", LoaderID: "new", Type: network.ResourceTypeDocument, Response: &network.Response{Status: 201}})
	for _, e := range []*page.EventLifecycleEvent{
		{FrameID: "child", LoaderID: "new", Name: "DOMContentLoaded"}, {FrameID: "main", LoaderID: "old", Name: "DOMContentLoaded"}, {FrameID: "main", LoaderID: "new", Name: "load"},
	} {
		w.observe(e)
	}
	select {
	case <-w.done:
		t.Fatal("unrelated event completed readiness")
	default:
	}
	w.observe(&page.EventLifecycleEvent{FrameID: cdp.FrameID("main"), LoaderID: "new", Name: "DOMContentLoaded"})
	select {
	case <-w.done:
	case <-time.After(time.Second):
		t.Fatal("matching document did not complete")
	}
}
