package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrowserInitialNavigationPolicy(t *testing.T) {
	for _, waitUntil := range []string{"load", "domcontentloaded"} {
		t.Run(waitUntil, func(t *testing.T) { testBrowserInitialNavigationPolicy(t, waitUntil) })
	}
}

func testBrowserInitialNavigationPolicy(t *testing.T, waitUntil string) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	warm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "Ready") }))
	defer warm.Close()
	decodeResult(t, postOperation(t, &FetchHandler{Browser: browser}, fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","timeout_ms":30000,"request":{"url":%q}}`, warm.URL)))
	for _, test := range []struct {
		name                        string
		status                      int
		header, value               string
		policy, result              string
		wantNavigations, wantClicks int32
		wantStatus                  int
	}{
		{name: "recover then click", status: 503, policy: `"retry_policy":{"attempts":3,"backoff_ms":1}`, result: `"steps":[{"action":"click","selector":"#go","wait_for_response":{"method":"POST","url":"%s/action","save_as":"action"}}],"result":{"type":"response_body","from":"action"}`, wantNavigations: 2, wantClicks: 1, wantStatus: 503},
		{name: "no default replay", status: 503, wantNavigations: 1, wantStatus: 503},
		{name: "forbidden", status: 403, policy: policyJSON, wantNavigations: 1, wantStatus: 403},
		{name: "challenge", status: 503, header: "Cf-Mitigated", value: "challenge", policy: `"retry_policy":{"attempts":3,"backoff_ms":1}`, wantNavigations: 1, wantStatus: 503},
		{name: "empty challenge header", status: 503, header: "Cf-Mitigated", policy: `"retry_policy":{"attempts":3,"backoff_ms":1}`, wantNavigations: 1, wantStatus: 503},
		{name: "retry after excluded for 503", status: 503, header: "Retry-After", value: "1", policy: `"retry_policy":{"attempts":3,"backoff_ms":1}`, wantNavigations: 1, wantStatus: 503},
		{name: "unlisted", status: 503, policy: policyJSON, wantNavigations: 1, wantStatus: 503},
		{name: "exhausted", status: 503, policy: `"retry_policy":{"attempts":1,"backoff_ms":1}`, wantNavigations: 1, wantStatus: 503},
		{name: "wait beyond budget", status: 503, policy: `"retry_policy":{"attempts":3,"backoff_ms":30000}`, wantNavigations: 1, wantStatus: 503},
		{name: "rate limit", status: 429, header: "Retry-After", value: "1", policy: `"retry_policy":{"attempts":3,"backoff_ms":1,"statuses":[429]}`, wantNavigations: 2, wantStatus: 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			var navigations, clicks atomic.Int32
			var mu sync.Mutex
			var starts []time.Time
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/start":
					n := navigations.Add(1)
					mu.Lock()
					starts = append(starts, time.Now())
					mu.Unlock()
					w.Header().Set("Content-Type", "text/html")
					if n == 1 {
						http.SetCookie(w, &http.Cookie{Name: "attempt", Value: "seen", Path: "/"})
						if test.header != "" {
							w.Header()[test.header] = []string{test.value}
						}
						w.WriteHeader(test.status)
						_, _ = io.WriteString(w, "<p>Temporary failure</p>")
						return
					}
					if _, err := r.Cookie("attempt"); err != nil {
						t.Error("retry lost browser cookies")
					}
					_, _ = io.WriteString(w, `<button id="go">Go</button><script>document.querySelector('#go').onclick=()=>fetch('/action',{method:'POST'})</script>`)
				case "/action":
					clicks.Add(1)
					w.WriteHeader(503)
					_, _ = io.WriteString(w, "action response")
				default:
					w.WriteHeader(404)
				}
			}))
			defer upstream.Close()
			policy := &hostPolicy{hosts: make(map[string]*hostState)}
			handler := &FetchHandler{Browser: hostLimitedFetcher{next: retryFetcher{next: browser}, policy: policy}}
			fields := test.policy
			if fields != "" {
				fields = "," + fields
			}
			if test.result != "" {
				fields += "," + fmt.Sprintf(test.result, upstream.URL)
			}
			started := time.Now()
			response := postOperation(t, handler, fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","timeout_ms":30000,"request":{"url":%q}%s}`, upstream.URL+"/start", fields))
			result := decodeResult(t, response)
			if navigations.Load() != test.wantNavigations || clicks.Load() != test.wantClicks || result.Status != test.wantStatus {
				t.Fatalf("navigations=%d clicks=%d result=%+v", navigations.Load(), clicks.Load(), result)
			}
			if test.wantNavigations > 1 {
				mu.Lock()
				gap := starts[1].Sub(started)
				if test.status == 429 {
					gap = starts[1].Sub(starts[0])
				}
				mu.Unlock()
				minimum := hostInterval
				if test.status == 429 {
					minimum = time.Second
				}
				if gap < minimum {
					t.Fatalf("navigation gap=%s minimum=%s", gap, minimum)
				}
			}
		})
	}
}

func TestBrowserPolicyNeverReplaysAfterNavigation(t *testing.T) {
	for _, waitUntil := range []string{"load", "domcontentloaded"} {
		t.Run(waitUntil, func(t *testing.T) { testBrowserPolicyNeverReplaysAfterNavigation(t, waitUntil) })
	}
}

func testBrowserPolicyNeverReplaysAfterNavigation(t *testing.T, waitUntil string) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	warm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "Ready") }))
	defer warm.Close()
	decodeResult(t, postOperation(t, &FetchHandler{Browser: browser}, fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","timeout_ms":30000,"request":{"url":%q}}`, warm.URL)))
	for _, fields := range []string{
		`"steps":[{"action":"click","selector":"#missing"}]`,
		`"result":{"type":"text","selector":"#missing"}`,
	} {
		t.Run(fields, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/start" {
					calls.Add(1)
				}
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, "<p>Ready</p>")
			}))
			defer upstream.Close()
			response := postOperation(t, &FetchHandler{Browser: retryFetcher{next: browser}}, fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","overall_timeout_ms":2000,"request":{"url":%q},"retry_policy":{"attempts":3,"backoff_ms":1},%s}`, upstream.URL+"/start", fields))
			if response.Code != 504 || calls.Load() != 1 {
				t.Fatalf("api=%d navigations=%d body=%s", response.Code, calls.Load(), response.Body)
			}
		})
	}
}

func TestBrowserPolicyNavigationTimeoutIsTerminal(t *testing.T) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	// Warm up outside the short navigation budget.
	warm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "Ready") }))
	defer warm.Close()
	handler := &FetchHandler{Browser: browser}
	decodeResult(t, postOperation(t, handler, fmt.Sprintf(`{"mode":"browser","timeout_ms":30000,"request":{"url":%q}}`, warm.URL)))
	for _, budget := range []string{`"attempt_timeout_ms":250,"overall_timeout_ms":5000`, `"overall_timeout_ms":1000`} {
		t.Run(budget, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				<-r.Context().Done()
			}))
			defer upstream.Close()
			response := postOperation(t, handler, fmt.Sprintf(`{"mode":"browser","request":{"url":%q},"retry_policy":{"attempts":3,"backoff_ms":1},%s}`, upstream.URL, budget))
			if response.Code != 504 || calls.Load() != 1 {
				t.Fatalf("api=%d navigations=%d body=%s", response.Code, calls.Load(), response.Body)
			}
		})
	}
}

func TestBrowserPolicyValidation(t *testing.T) {
	for _, request := range []string{
		`"request":{"url":"http://fixture.invalid"}`,
		`"request":{"url":"http://fixture.invalid"},"steps":[{"action":"click","selector":"#go"}]`,
	} {
		_, err := decodeOperation(strings.NewReader(`{"mode":"browser",` + request + `,"overall_timeout_ms":361500,"attempt_timeout_ms":120000,` + policyJSON + `}`))
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, request := range []string{
		`"request":{"url":"http://fixture.invalid","method":"POST"}`,
		`"request":{"url":"http://fixture.invalid","method":"HEAD"}`,
		`"request":{"url":"http://fixture.invalid","body":"x"}`,
		`"request":{"url":"http://fixture.invalid","cloudflare":true}`,
		`"requests":[{"url":"http://fixture.invalid"}]`,
	} {
		_, err := decodeOperation(strings.NewReader(`{"mode":"browser",` + request + `,` + policyJSON + `}`))
		if err == nil {
			t.Fatalf("accepted unsafe browser policy: %s", request)
		}
	}
}

func TestBrowserPolicyCancellationBeforeNavigation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := navigateInitially(ctx, Operation{})
	if err == nil {
		t.Fatal("navigation ignored cancellation")
	}
}

func TestBrowserPolicyDoesNotReplayForeignRedirect(t *testing.T) {
	for _, waitUntil := range []string{"load", "domcontentloaded"} {
		t.Run(waitUntil, func(t *testing.T) { testBrowserPolicyDoesNotReplayForeignRedirect(t, waitUntil) })
	}
}

func testBrowserPolicyDoesNotReplayForeignRedirect(t *testing.T, waitUntil string) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	var starts, finals atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			finals.Add(1)
		}
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(503)
		_, _ = io.WriteString(w, "<p>Unavailable</p>")
	}))
	defer target.Close()
	foreign := strings.Replace(target.URL, "127.0.0.1", "localhost", 1) + "/final"
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			starts.Add(1)
		}
		http.Redirect(w, r, foreign, http.StatusFound)
	}))
	defer source.Close()
	response := postOperation(t, &FetchHandler{Browser: browser}, fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","timeout_ms":30000,"request":{"url":%q},"retry_policy":{"attempts":3,"backoff_ms":1}}`, source.URL+"/start"))
	result := decodeResult(t, response)
	if result.Status != 503 || starts.Load() != 1 || finals.Load() != 1 {
		t.Fatalf("starts=%d finals=%d result=%+v", starts.Load(), finals.Load(), result)
	}
}

func TestBrowserPolicyRepeatsDocumentWithFragment(t *testing.T) {
	for _, waitUntil := range []string{"load", "domcontentloaded"} {
		t.Run(waitUntil, func(t *testing.T) { testBrowserPolicyRepeatsDocumentWithFragment(t, waitUntil) })
	}
}

func testBrowserPolicyRepeatsDocumentWithFragment(t *testing.T, waitUntil string) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/start" {
			w.WriteHeader(404)
			return
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/html")
		if n == 1 {
			w.WriteHeader(503)
			_, _ = io.WriteString(w, "<p>Unavailable</p>")
			return
		}
		_, _ = io.WriteString(w, `<p id="fragment"></p><script>document.querySelector('#fragment').textContent=location.hash</script>`)
	}))
	defer upstream.Close()
	response := postOperation(t, &FetchHandler{Browser: browser}, fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","timeout_ms":30000,"request":{"url":%q},"retry_policy":{"attempts":3,"backoff_ms":1},"result":{"type":"text","selector":"#fragment"}}`, upstream.URL+"/start#anchor"))
	result := decodeResult(t, response)
	if result.Status != 200 || result.Body != "#anchor" || calls.Load() != 2 {
		t.Fatalf("calls=%d result=%+v", calls.Load(), result)
	}
}

func TestBrowserPolicyDoesNotReloadChangedDocument(t *testing.T) {
	for _, waitUntil := range []string{"load", "domcontentloaded"} {
		t.Run(waitUntil, func(t *testing.T) { testBrowserPolicyDoesNotReloadChangedDocument(t, waitUntil) })
	}
}

func testBrowserPolicyDoesNotReloadChangedDocument(t *testing.T, waitUntil string) {
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	var starts, others atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			starts.Add(1)
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(503)
			_, _ = io.WriteString(w, `<p>Unavailable</p><script>history.replaceState(null,'','#changed');addEventListener('hashchange',()=>history.replaceState(null,'','/other'))</script>`)
		case "/other":
			others.Add(1)
			_, _ = io.WriteString(w, "Other")
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	response := postOperation(t, &FetchHandler{Browser: browser}, fmt.Sprintf(`{"mode":"browser","wait_until":"`+waitUntil+`","timeout_ms":30000,"request":{"url":%q},"retry_policy":{"attempts":3,"backoff_ms":50}}`, upstream.URL+"/start#anchor"))
	if response.Code != 502 || starts.Load() != 1 || others.Load() != 0 {
		t.Fatalf("api=%d starts=%d others=%d body=%s", response.Code, starts.Load(), others.Load(), response.Body)
	}
}
