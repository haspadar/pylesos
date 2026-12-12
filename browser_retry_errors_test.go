package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrowserExplicitNavigationErrors(t *testing.T) {
	for _, waitUntil := range []string{"load", "domcontentloaded"} {
		t.Run(waitUntil, func(t *testing.T) { testBrowserExplicitNavigationErrors(t, waitUntil) })
	}
}

func testBrowserExplicitNavigationErrors(t *testing.T, waitUntil string) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	warm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "warm") }))
	defer warm.Close()
	handler := &FetchHandler{Browser: browser}
	decodeResult(t, postOperation(t, handler, fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","timeout_ms":30000,"request":{"url":%q}}`, warm.URL)))
	for _, failure := range []string{"timeout", "omitted", "empty", "wrong class", "committed", "redirect", "forbidden", "challenge"} {
		t.Run(failure, func(t *testing.T) {
			var navigations, actions, active, overlaps atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/start":
					n := navigations.Add(1)
					if active.Add(1) > 1 {
						overlaps.Add(1)
					}
					defer active.Add(-1)
					if n == 1 {
						switch failure {
						case "transport":
							conn, _, err := http.NewResponseController(w).Hijack()
							if err != nil {
								t.Error(err)
								return
							}
							_ = conn.Close()
							return
						case "committed":
							w.Header().Set("Content-Type", "text/html")
							_, _ = io.WriteString(w, `<h1>committed</h1>`)
							_ = http.NewResponseController(w).Flush()
							<-r.Context().Done()
							return
						case "redirect":
							http.Redirect(w, r, "/silent", http.StatusFound)
							return
						case "forbidden":
							w.WriteHeader(403)
							return
						case "challenge":
							w.Header().Set("Cf-Mitigated", "challenge")
							w.WriteHeader(503)
							return
						default:
							<-r.Context().Done()
							return
						}
					}
					w.Header().Set("Content-Type", "text/html")
					_, _ = io.WriteString(w, `<h1>Recovered</h1><button id="go">Go</button><script>document.querySelector('#go').onclick=()=>fetch('/action',{method:'POST'})</script>`)
				case "/action":
					actions.Add(1)
					w.WriteHeader(503)
					_, _ = io.WriteString(w, "action once")
				case "/silent":
					<-r.Context().Done()
				default:
					w.WriteHeader(404)
				}
			}))
			defer upstream.Close()
			option := `,"errors":["transport","timeout"]`
			switch failure {
			case "omitted":
				option = ""
			case "empty":
				option = `,"errors":[]`
			case "wrong class":
				option = `,"errors":["transport"]`
			}
			response := postOperation(t, handler, fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","request":{"url":%q},"retry_policy":{"attempts":2,"backoff_ms":50,"statuses":[]%s},"attempt_timeout_ms":500,"overall_timeout_ms":5000,"steps":[{"action":"click","selector":"#go","wait_for_response":{"method":"POST","url":%q,"save_as":"action"}}],"result":{"type":"response_body","from":"action"}}`, upstream.URL+"/start", option, upstream.URL+"/action"))
			want := int32(1)
			if failure == "timeout" || failure == "transport" {
				want = 2
			}
			if navigations.Load() != want || overlaps.Load() != 0 {
				t.Fatalf("navigations=%d want=%d overlap=%d API=%d %s", navigations.Load(), want, overlaps.Load(), response.Code, response.Body)
			}
			if want == 2 {
				result := decodeResult(t, response)
				if actions.Load() != 1 || result.Status != 503 || result.Body != "action once" {
					t.Fatalf("actions=%d result=%+v", actions.Load(), result)
				}
			} else if actions.Load() != 0 {
				t.Fatal("ran actions after failure")
			}
		})
	}
}

func TestBrowserExplicitErrorsDoNotReplayStepsOrExtraction(t *testing.T) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	for _, extra := range []string{`"steps":[{"action":"click","selector":"#missing"}]`, `"result":{"type":"text","selector":"#missing"}`} {
		t.Run(extra, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/start" {
					calls.Add(1)
				}
				_, _ = io.WriteString(w, "<h1>Ready</h1>")
			}))
			defer upstream.Close()
			response := postOperation(t, &FetchHandler{Browser: browser}, fmt.Sprintf(`{"mode":"browser","request":{"url":%q},"retry_policy":{"attempts":3,"backoff_ms":1,"errors":["transport","timeout"]},"overall_timeout_ms":2000,%s}`, upstream.URL+"/start", extra))
			if response.Code != 504 || calls.Load() != 1 || strings.Contains(response.Body.String(), "Ready") {
				t.Fatalf("calls=%d API=%d %s", calls.Load(), response.Code, response.Body)
			}
		})
	}
}

// A server closing a fresh GET can trigger Chromium's own transparent retry.
// Fetch.failRequest instead gives exactly one terminal CDP failure per Navigate.
func TestBrowserExplicitTransportFailures(t *testing.T) {
	for _, waitUntil := range []string{"load", "domcontentloaded"} {
		t.Run(waitUntil, func(t *testing.T) { testBrowserExplicitTransportFailures(t, waitUntil) })
	}
}

func testBrowserExplicitTransportFailures(t *testing.T, waitUntil string) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	parent, err := browser.browserContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, kind string
		reason     network.ErrorReason
		want       int32
	}{
		{"selected", "transport", network.ErrorReasonConnectionReset, 2},
		{"unselected", "timeout", network.ErrorReasonConnectionReset, 1},
		{"aborted", "transport", network.ErrorReasonAborted, 1},
		{"permanent", "transport", network.ErrorReasonNameNotResolved, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var attempts, upstreamCalls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/start" {
					upstreamCalls.Add(1)
				}
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, "<h1>Recovered</h1>")
			}))
			defer upstream.Close()
			tab, closeTab := chromedp.NewContext(parent)
			defer closeTab()
			ctx, cancel := context.WithTimeout(tab, 10*time.Second)
			defer cancel()
			if err := chromedp.Do(ctx); err != nil {
				t.Fatal(err)
			}
			failures := make(chan error, 10)
			if err := chromedp.Listen(ctx, func(event any) {
				paused, ok := event.(*fetch.EventRequestPaused)
				if !ok {
					return
				}
				first := attempts.Add(1) == 1
				go func() {
					var err error
					if first {
						_, err = chromedp.Call(ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: paused.RequestID, ErrorReason: test.reason})
					} else {
						_, err = chromedp.Call(ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: paused.RequestID})
					}
					failures <- err
				}()
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := chromedp.Call(ctx, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{URLPattern: upstream.URL + "/*", ResourceType: network.ResourceTypeDocument}}}); err != nil {
				t.Fatal(err)
			}
			operation, err := decodeOperation(strings.NewReader(fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","request":{"url":%q},"retry_policy":{"attempts":2,"backoff_ms":1,"statuses":[],"errors":[%q]},"result":{"type":"text","selector":"h1"}}`, upstream.URL+"/start", test.kind)))
			if err != nil {
				t.Fatal(err)
			}
			result, err := browse(ctx, operation)
			if attempts.Load() != test.want {
				t.Fatalf("attempts=%d want=%d result=%+v err=%v", attempts.Load(), test.want, result, err)
			}
			if test.want == 2 && (err != nil || result.Body != "Recovered" || upstreamCalls.Load() != 1) {
				t.Fatalf("result=%+v err=%v upstream=%d", result, err, upstreamCalls.Load())
			}
			if test.want == 1 && err == nil {
				t.Fatal("terminal error lost")
			}
			for range test.want {
				if commandErr := <-failures; commandErr != nil {
					t.Fatal(commandErr)
				}
			}
		})
	}
}

func TestBrowserExplicitNavigationCancellation(t *testing.T) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	started, stopped := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			close(started)
			<-r.Context().Done()
			close(stopped)
			return
		}
		_, _ = io.WriteString(w, "warm")
	}))
	defer upstream.Close()
	decodeResult(t, postOperation(t, &FetchHandler{Browser: browser}, fmt.Sprintf(`{"mode":"browser","timeout_ms":30000,"request":{"url":%q}}`, upstream.URL+"/warm")))
	operation, err := decodeOperation(strings.NewReader(fmt.Sprintf(`{"mode":"browser","request":{"url":%q},"retry_policy":{"attempts":3,"backoff_ms":1,"errors":["transport","timeout"]}}`, upstream.URL+"/start")))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := browser.Fetch(ctx, operation); done <- err }()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not finish operation")
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("navigation request outlived cancellation")
	}
}
