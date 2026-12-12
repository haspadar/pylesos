package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const policyJSON = `"retry_policy":{"attempts":3,"backoff_ms":20,"max_backoff_ms":30,"statuses":[500]}`

func TestRetryPolicyValidation(t *testing.T) {
	for _, fields := range []string{
		`"retry_policy":null`, `"RETRY_POLICY":null`, `"retry_policy":{"attempts":3,"backoff_ms":1,"STATUSES":[null]}`, `"retry_policy":{"attempts":3,"attempts":2,"backoff_ms":1}`, `"retry_policy":false`, `"retry_policy":{}`,
		`"retry_policy":{"attempts":null,"backoff_ms":1}`,
		`"retry_policy":{"attempts":3,"backoff_ms":1,"statuses":null}`,
		`"retry_policy":{"attempts":3,"backoff_ms":1,"max_backoff_ms":null}`,
		`"retry_policy":{"attempts":"3","backoff_ms":1}`,
		`"retry_policy":{"attempts":11,"backoff_ms":1}`,
		`"retry_policy":{"attempts":0,"backoff_ms":1}`,
		`"retry_policy":{"attempts":3,"backoff_ms":0}`,
		`"retry_policy":{"attempts":3,"backoff_ms":30001}`,
		`"retry_policy":{"attempts":3,"backoff_ms":5,"max_backoff_ms":4}`,
		`"retry_policy":{"attempts":3,"backoff_ms":1,"statuses":[429]}`,
		`"retry_policy":{"attempts":3,"backoff_ms":1,"statuses":[500,500]}`,
		`"retry_policy":{"attempts":3,"backoff_ms":1,"statuses":[null]}`,
		`"retry_policy":{"attempts":3,"backoff_ms":1,"unknown":1}`,
		policyJSON + `,"retry":false`, policyJSON + `,"retry":true`,
		policyJSON + `,"overall_timeout_ms":null`, policyJSON + `,"overall_timeout_ms":0`,
		policyJSON + `,"overall_timeout_ms":1800001`, policyJSON + `,"overall_timeout_ms":"500"`,
		policyJSON + `,"overall_timeout_ms":500,"timeout_ms":100`,
		policyJSON + `,"attempt_timeout_ms":null`, policyJSON + `,"attempt_timeout_ms":0`,
		policyJSON + `,"attempt_timeout_ms":300001`, policyJSON + `,"attempt_timeout_ms":true`,
		`"attempt_timeout_ms":100`, `"overall_timeout_ms":100`,
	} {
		t.Run(fields, func(t *testing.T) {
			_, err := decodeOperation(strings.NewReader(`{"request":{"url":"http://fixture.invalid"},` + fields + `}`))
			if err == nil {
				t.Fatal("accepted invalid operation")
			}
		})
	}
	for _, request := range []string{`"request":{"method":"POST","url":"http://fixture.invalid"}`, `"request":{"url":"http://fixture.invalid","body":"x"}`, `"request":{"url":"http://fixture.invalid","cloudflare":true}`, `"requests":[{"url":"http://fixture.invalid"},{"url":"http://fixture.invalid"}]`, `"mode":"browser","request":{"url":"http://fixture.invalid"}`} {
		t.Run(request, func(t *testing.T) {
			_, err := decodeOperation(strings.NewReader(`{` + request + `,` + policyJSON + `}`))
			if err == nil {
				t.Fatal("accepted unsafe operation")
			}
		})
	}
}

func TestRetryPolicyDefaultsAndBudgets(t *testing.T) {
	for _, budgets := range []string{``, `,"overall_timeout_ms":361500,"attempt_timeout_ms":120000,"idle_timeout_ms":30000`, `,"overall_timeout_ms":1800000,"attempt_timeout_ms":300000`} {
		o, err := decodeOperation(strings.NewReader(`{"request":{"url":"http://fixture.invalid"},"retry_policy":{"attempts":3,"backoff_ms":500}` + budgets + `}`))
		if err != nil {
			t.Fatal(err)
		}
		if o.RetryPolicy.MaxBackoffMS != 30000 || fmt.Sprint(o.RetryPolicy.Statuses) != "[502 503 504]" {
			t.Fatalf("policy=%+v", o.RetryPolicy)
		}
		if budgets != "" && o.timeout() != time.Duration(o.OverallTimeoutMS)*time.Millisecond {
			t.Fatal("overall budget truncated")
		}
	}
	o, err := decodeOperation(strings.NewReader(`{"request":{"url":"http://fixture.invalid"},"retry_policy":{"attempts":1,"backoff_ms":1,"statuses":[]}}`))
	if err != nil || len(o.RetryPolicy.Statuses) != 0 {
		t.Fatalf("empty statuses: %+v %v", o, err)
	}
}

func TestRetryPolicyLocalScheduleAndTerminalResponse(t *testing.T) {
	for _, recoverAt := range []int{3, 99} {
		t.Run(fmt.Sprint(recoverAt), func(t *testing.T) {
			var mu sync.Mutex
			var calls []time.Time
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				calls = append(calls, time.Now())
				n := len(calls)
				mu.Unlock()
				w.Header().Set("X-Fixture", "retained")
				if n < recoverAt {
					w.WriteHeader(500)
				}
				_, _ = fmt.Fprintf(w, "attempt-%d", n)
			}))
			defer upstream.Close()
			r := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"url":%q},%s}`, upstream.URL, policyJSON))
			result := decodeResult(t, r)
			want := 500
			if recoverAt == 3 {
				want = 200
			}
			mu.Lock()
			defer mu.Unlock()
			if len(calls) != 3 || result.Status != want || result.Body != "attempt-3" || result.Headers.Get("X-Fixture") != "retained" {
				t.Fatalf("calls=%d result=%+v", len(calls), result)
			}
			if calls[1].Sub(calls[0]) < 20*time.Millisecond || calls[2].Sub(calls[1]) < 30*time.Millisecond {
				t.Fatalf("schedule=%v", calls)
			}
			t.Logf("calls=%d gaps=%v,%v terminal=%d", len(calls), calls[1].Sub(calls[0]), calls[2].Sub(calls[1]), result.Status)
		})
	}
}

func TestRetryPolicyLocalExclusions(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		header string
	}{
		{"forbidden", 403, ""}, {"rate limit", 429, ""}, {"unlisted", 503, ""}, {"retry after", 500, "Retry-After"}, {"challenge", 500, "Cf-Mitigated"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if test.header != "" {
					w.Header().Set(test.header, "1")
				}
				w.WriteHeader(test.status)
			}))
			defer upstream.Close()
			r := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"url":%q},%s}`, upstream.URL, policyJSON))
			if result := decodeResult(t, r); result.Status != test.status || calls.Load() != 1 {
				t.Fatalf("result=%+v calls=%d", result, calls.Load())
			}
		})
	}
}

func TestRetryPolicyLocalTimeouts(t *testing.T) {
	for _, test := range []struct {
		name, budgets string
		want          int32
	}{
		{"attempt", `"attempt_timeout_ms":30,"timeout_ms":1000`, 3},
		{"idle", `"idle_timeout_ms":30,"timeout_ms":1000`, 3},
		{"overall", `"attempt_timeout_ms":200,"timeout_ms":70`, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { calls.Add(1); <-r.Context().Done() }))
			defer upstream.Close()
			r := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"url":%q},%s,%s}`, upstream.URL, policyJSON, test.budgets))
			if r.Code != 504 || calls.Load() != test.want {
				t.Fatalf("api=%d calls=%d body=%s", r.Code, calls.Load(), r.Body.String())
			}
			t.Logf("calls=%d api=%d error=%s", calls.Load(), r.Code, r.Body.String())
		})
	}
}

type retryTransport struct {
	calls int
	err   error
}

func (f *retryTransport) Fetch(context.Context, Operation) (Result, error) {
	f.calls++
	return Result{}, f.err
}

func TestRetryPolicyTerminalTransportError(t *testing.T) {
	for _, err := range []error{io.ErrUnexpectedEOF, errors.New("local failure")} {
		f := &retryTransport{err: err}
		o := Operation{RetryPolicy: &RetryPolicy{Attempts: 3, BackoffMS: 1, MaxBackoffMS: 2, Statuses: []int{}}, Mode: "plain", Requests: []Request{{Method: "GET", URL: "http://fixture.invalid"}}}
		_, got := (retryFetcher{next: f}).Fetch(t.Context(), o)
		want := 1
		if errors.Is(err, io.ErrUnexpectedEOF) {
			want = 3
		}
		if !errors.Is(got, err) || f.calls != want {
			t.Fatalf("calls=%d error=%v", f.calls, got)
		}
	}
}

func TestRetryPolicyLocalConnectionFailure(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n < 3 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		}
		_, _ = w.Write([]byte("recovered"))
	}))
	defer upstream.Close()
	r := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"url":%q},%s}`, upstream.URL, policyJSON))
	if result := decodeResult(t, r); result.Status != 200 || calls.Load() != 3 {
		t.Fatalf("result=%+v calls=%d", result, calls.Load())
	}
}

func TestRetryPolicyCancelDuringBackoff(t *testing.T) {
	first := make(chan struct{})
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(500); close(first) }))
	defer upstream.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o, err := decodeOperation(strings.NewReader(fmt.Sprintf(`{"request":{"url":%q},"retry_policy":{"attempts":3,"backoff_ms":30000,"statuses":[500]}}`, upstream.URL)))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := (retryFetcher{next: &PlainFetcher{}}).Fetch(ctx, o); done <- err }()
	<-first
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
			t.Fatalf("calls=%d err=%v", calls.Load(), err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not interrupt")
	}
}

func TestRetryPolicyOneAttemptAndDeadlineBoundary(t *testing.T) {
	for _, test := range []struct {
		attempts int
		deadline time.Duration
	}{{1, time.Second}, {3, 10 * time.Millisecond}} {
		f := &sequenceFetcher{results: []Result{{Status: 500, Body: "terminal"}}}
		o := Operation{RetryPolicy: &RetryPolicy{Attempts: test.attempts, BackoffMS: 20, MaxBackoffMS: 30, Statuses: []int{500}}, Mode: "plain", Requests: []Request{{Method: "GET"}}}
		ctx, cancel := context.WithTimeout(t.Context(), test.deadline)
		result, err := (retryFetcher{next: f}).Fetch(ctx, o)
		cancel()
		if err != nil || result.Body != "terminal" || f.calls != 1 {
			t.Fatalf("calls=%d result=%+v err=%v", f.calls, result, err)
		}
	}
}

func TestRetryPolicyProxyAffinityAndLease(t *testing.T) {
	var first, other atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if first.Add(1) < 3 {
			w.WriteHeader(500)
		} else {
			_, _ = w.Write([]byte("fixed-exit"))
		}
	}))
	defer proxy.Close()
	endpoint, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(endpoint)}
	defer transport.CloseIdleConnections()
	policy := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
	h := &FetchHandler{proxies: map[string]Fetcher{
		"first": hostLimitedFetcher{next: retryFetcher{next: &PlainFetcher{Transport: transport}}, policy: policy, route: "first"},
		"other": &countingRetryFetcher{calls: &other},
	}, pools: map[string]*proxyPool{"pool": {members: []string{"first", "other"}}}}
	r := postOperation(t, h, `{"proxy":"pool","request":{"url":"http://fixture.invalid"},`+policyJSON+`}`)
	result := decodeResult(t, r)
	if first.Load() != 3 || other.Load() != 0 || result.Body != "fixed-exit" {
		t.Fatalf("first=%d other=%d result=%+v", first.Load(), other.Load(), result)
	}
	// The pool advances once per operation, rather than once per attempt.
	second := postOperation(t, h, `{"proxy":"pool","retry":false,"request":{"url":"http://fixture.invalid"}}`)
	if second.Code != 200 || other.Load() != 1 {
		t.Fatalf("second=%s other=%d", second.Body.String(), other.Load())
	}
}

type countingRetryFetcher struct{ calls *atomic.Int32 }

func (f *countingRetryFetcher) Fetch(context.Context, Operation) (Result, error) {
	f.calls.Add(1)
	return Result{Status: 200}, nil
}

func TestRetryPolicyBackoffCeiling(t *testing.T) {
	p := RetryPolicy{BackoffMS: 500, MaxBackoffMS: 1500}
	for i, want := range []time.Duration{500 * time.Millisecond, time.Second, 1500 * time.Millisecond, 1500 * time.Millisecond} {
		if got := p.delay(i); got != want {
			t.Fatalf("retry=%d delay=%v want=%v", i, got, want)
		}
	}
}

func TestRetryPolicyBodyErrorDoesNotReplayRefusal(t *testing.T) {
	o := Operation{RetryPolicy: &RetryPolicy{Statuses: []int{500}}, Requests: []Request{{URL: "http://fixture.invalid"}}}
	for _, status := range []int{403, 429, 503} {
		if policyFailure(o, Result{Status: status}, io.ErrUnexpectedEOF) {
			t.Fatalf("replayed status %d", status)
		}
	}
}

func TestRetryPolicyTemporaryDNS(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		t.Run(fmt.Sprint(temporary), func(t *testing.T) {
			f := &retryTransport{err: &net.DNSError{Name: "fixture.invalid", IsTemporary: temporary}}
			o := Operation{RetryPolicy: &RetryPolicy{Attempts: 3, BackoffMS: 1, MaxBackoffMS: 2, Statuses: []int{}}, Mode: "plain", Requests: []Request{{Method: "GET", URL: "http://fixture.invalid"}}}
			_, err := (retryFetcher{next: f}).Fetch(t.Context(), o)
			want := 1
			if temporary {
				want = 3
			}
			if err == nil || f.calls != want {
				t.Fatalf("temporary=%v calls=%d want=%d err=%v", temporary, f.calls, want, err)
			}
		})
	}
}

func TestRetryPolicyExtendsOperationWriteDeadline(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(500)
		}
	}))
	defer upstream.Close()
	api := httptest.NewUnstartedServer(&FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}})
	api.Config.WriteTimeout = 100 * time.Millisecond
	api.Start()
	defer api.Close()
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Post(api.URL+"/fetch", "application/json", strings.NewReader(fmt.Sprintf(`{"request":{"url":%q},%s,"overall_timeout_ms":1000}`, upstream.URL, `"retry_policy":{"attempts":3,"backoff_ms":100,"max_backoff_ms":100,"statuses":[500]}`)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var result Result
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.Status != 200 || calls.Load() != 3 {
		t.Fatalf("result=%+v calls=%d", result, calls.Load())
	}
}

func TestRetryPolicyOverallIncludesAdmission(t *testing.T) {
	var calls atomic.Int32
	policy := &hostPolicy{hosts: map[string]*hostState{"fixture.invalid": {nextStart: time.Now().Add(time.Second), breakers: make(map[string]*hostBreaker)}}}
	h := &FetchHandler{Plain: hostLimitedFetcher{next: retryFetcher{next: &countingRetryFetcher{calls: &calls}}, policy: policy}}
	r := postOperation(t, h, `{"request":{"url":"http://fixture.invalid"},`+policyJSON+`,"overall_timeout_ms":20}`)
	if r.Code != 504 || calls.Load() != 0 {
		t.Fatalf("api=%d calls=%d body=%s", r.Code, calls.Load(), r.Body.String())
	}
}

func TestRetryPolicyBodyIdleNoPartialResult(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte("partial"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
			return
		}
		<-r.Context().Done()
	}))
	defer upstream.Close()
	r := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"url":%q},%s,"idle_timeout_ms":20}`, upstream.URL, policyJSON))
	if r.Code != 504 || calls.Load() != 3 || strings.Contains(r.Body.String(), "partial") {
		t.Fatalf("api=%d calls=%d body=%s", r.Code, calls.Load(), r.Body.String())
	}
}
