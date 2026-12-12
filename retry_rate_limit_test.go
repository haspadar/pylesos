package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const rateLimitPolicyJSON = `"retry_policy":{"attempts":2,"backoff_ms":20,"max_backoff_ms":20,"statuses":[429]}`

func TestRateLimitLocalRecovery(t *testing.T) {
	for _, format := range []string{"delta", "date", "missing", "backoff"} {
		t.Run(format, func(t *testing.T) {
			var mu sync.Mutex
			var arrivals []time.Time
			var serverPause time.Time
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				arrivals = append(arrivals, time.Now())
				if len(arrivals) == 1 {
					switch format {
					case "delta":
						w.Header().Set("Retry-After", "1")
						serverPause = time.Now().Add(time.Second)
					case "date":
						serverPause = time.Now().UTC().Add(1500 * time.Millisecond).Truncate(time.Second)
						w.Header().Set("Retry-After", serverPause.Format(http.TimeFormat))
					case "missing":
						serverPause = time.Now().Add(time.Second)
					case "backoff":
						w.Header().Set("Retry-After", "0")
						serverPause = time.Now().Add(20 * time.Millisecond)
					}
					w.WriteHeader(429)
					return
				}
				_, _ = w.Write([]byte("recovered"))
			}))
			defer upstream.Close()
			policy := &hostPolicy{hosts: make(map[string]*hostState)}
			h := &FetchHandler{Plain: hostLimitedFetcher{next: retryFetcher{next: &PlainFetcher{}}, policy: policy}}
			response := postOperation(t, h, fmt.Sprintf(`{"request":{"url":%q},%s,"attempt_timeout_ms":100,"overall_timeout_ms":4000}`, upstream.URL, rateLimitPolicyJSON))
			result := decodeResult(t, response)
			mu.Lock()
			defer mu.Unlock()
			if len(arrivals) != 2 || result.Status != 200 || result.Body != "recovered" {
				t.Fatalf("calls=%d result=%+v", len(arrivals), result)
			}
			if arrivals[1].Before(serverPause) {
				t.Fatalf("arrivals=%v required=%v", arrivals, serverPause)
			}
			t.Logf("вызовов=%d пауза=%v статус=%d", len(arrivals), arrivals[1].Sub(arrivals[0]), result.Status)
		})
	}
}

func TestRateLimitLocalTerminalResponses(t *testing.T) {
	for _, test := range []struct {
		name    string
		headers http.Header
		fields  string
		status  int
		calls   int32
	}{
		{"unknown", http.Header{"Retry-After": {"tomorrow"}}, rateLimitPolicyJSON, 429, 1},
		{"empty", http.Header{"Retry-After": {""}}, rateLimitPolicyJSON, 429, 1},
		{"duplicate", http.Header{"Retry-After": {"0", "1"}}, rateLimitPolicyJSON, 429, 1},
		{"too far delta", http.Header{"Retry-After": {"31"}}, rateLimitPolicyJSON, 429, 1},
		{"too far date", http.Header{"Retry-After": {time.Now().UTC().Add(time.Hour).Format(http.TimeFormat)}}, rateLimitPolicyJSON, 429, 1},
		{"overall", http.Header{"Retry-After": {"1"}}, rateLimitPolicyJSON + `,"overall_timeout_ms":100`, 429, 1},
		{"missing overall", nil, rateLimitPolicyJSON + `,"overall_timeout_ms":100`, 429, 1},
		{"challenge", http.Header{"Retry-After": {"0"}, "Cf-Mitigated": {"challenge"}}, rateLimitPolicyJSON, 429, 1},
		{"empty challenge", http.Header{"Cf-Mitigated": {""}}, rateLimitPolicyJSON, 429, 1},
		{"forbidden", http.Header{"Retry-After": {"0"}}, rateLimitPolicyJSON, 403, 1},
		{"exhausted", http.Header{"Retry-After": {"0"}}, rateLimitPolicyJSON, 429, 2},
		{"one attempt", http.Header{"Retry-After": {"0"}}, strings.Replace(rateLimitPolicyJSON, `"attempts":2`, `"attempts":1`, 1), 429, 1},
		{"omission", http.Header{"Retry-After": {"0"}}, `"mode":"plain"`, 429, 1},
		{"false", http.Header{"Retry-After": {"0"}}, `"retry":false`, 429, 1},
		{"true", nil, `"retry":true`, 429, 1},
		{"defaults", nil, `"retry_policy":{"attempts":2,"backoff_ms":20}`, 429, 1},
		{"other status", http.Header{"Retry-After": {"0"}}, strings.Replace(rateLimitPolicyJSON, "[429]", "[429,503]", 1), 503, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				for key, values := range test.headers {
					for _, value := range values {
						w.Header().Add(key, value)
					}
				}
				w.Header().Set("X-Fixture", "retained")
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte("terminal"))
			}))
			defer upstream.Close()
			result := decodeResult(t, postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"url":%q},%s}`, upstream.URL, test.fields)))
			if calls.Load() != test.calls || result.Status != test.status || result.Body != "terminal" || result.Headers.Get("X-Fixture") != "retained" {
				t.Fatalf("calls=%d result=%+v", calls.Load(), result)
			}
			for key, values := range test.headers {
				if fmt.Sprint(result.Headers.Values(key)) != fmt.Sprint(values) {
					t.Fatalf("header %s=%v want=%v", key, result.Headers.Values(key), values)
				}
			}
		})
	}
}

func TestRateLimitPause(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"0", 0, true}, {"30", 30 * time.Second, true}, {"31", 0, false},
		{"99999999999999999999999999999", 0, false}, {"-1", 0, false}, {"+1", 0, false}, {"0.1", 0, false}, {"1, 2", 0, false},
		{now.Add(-time.Hour).Format(http.TimeFormat), 0, true},
		{now.Add(30 * time.Second).Format(http.TimeFormat), 30 * time.Second, true},
		{now.Add(31 * time.Second).Format(http.TimeFormat), 31 * time.Second, false},
	} {
		t.Run(test.value, func(t *testing.T) {
			got, ok := rateLimitPause(test.value, now)
			if got != test.want || ok != test.ok {
				t.Fatalf("pause=%v allowed=%v", got, ok)
			}
		})
	}
}

func TestRateLimitCancelDuringPause(t *testing.T) {
	first := make(chan struct{})
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(429)
		close(first)
	}))
	defer upstream.Close()
	o, err := decodeOperation(strings.NewReader(fmt.Sprintf(`{"request":{"url":%q},%s}`, upstream.URL, rateLimitPolicyJSON)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := (retryFetcher{next: &PlainFetcher{}}).Fetch(ctx, o); done <- err }()
	<-first
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
			t.Fatalf("calls=%d error=%v", calls.Load(), err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt wait")
	}
}

func TestRateLimitBodyErrorAndRedirectAreTerminal(t *testing.T) {
	o := Operation{RetryPolicy: &RetryPolicy{Attempts: 2, BackoffMS: 1, MaxBackoffMS: 1, Statuses: []int{429}}, Requests: []Request{{URL: "http://fixture.invalid"}}}
	for _, test := range []struct {
		name   string
		result Result
		err    error
	}{
		{"body error", Result{Status: 429}, io.ErrUnexpectedEOF},
		{"redirected host", Result{Status: 429, upstreamURL: "http://other.invalid"}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if policyFailure(o, test.result, test.err) {
				t.Fatal("terminal refusal became replayable")
			}
		})
	}
}

func TestRateLimitProxyAffinityAndPacing(t *testing.T) {
	var mu sync.Mutex
	var arrivals []time.Time
	var other atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		arrivals = append(arrivals, time.Now())
		if len(arrivals) < 3 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
			return
		}
		_, _ = w.Write([]byte("fixed-exit"))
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
	fields := strings.Replace(rateLimitPolicyJSON, `"attempts":2`, `"attempts":3`, 1)
	result := decodeResult(t, postOperation(t, h, `{"proxy":"pool","request":{"url":"http://fixture.invalid"},`+fields+`}`))
	mu.Lock()
	if len(arrivals) != 3 {
		mu.Unlock()
		t.Fatalf("calls=%d", len(arrivals))
	}
	gaps := []time.Duration{arrivals[1].Sub(arrivals[0]), arrivals[2].Sub(arrivals[1])}
	mu.Unlock()
	if result.Body != "fixed-exit" || other.Load() != 0 {
		t.Fatalf("result=%+v other=%d gaps=%v", result, other.Load(), gaps)
	}
	next := postOperation(t, h, `{"proxy":"pool","retry":false,"request":{"url":"http://fixture.invalid"}}`)
	if next.Code != 200 || other.Load() != 1 {
		t.Fatalf("api=%d other=%d", next.Code, other.Load())
	}
}

// No network latency: arrival times are measured at the fetch boundary inside a
// virtual clock, so the shared pacer can be checked without timing tolerances.
type rateLimitScheduleFixture struct{ arrivals []time.Time }

func (f *rateLimitScheduleFixture) Fetch(context.Context, Operation) (Result, error) {
	f.arrivals = append(f.arrivals, time.Now())
	if len(f.arrivals) < 3 {
		return Result{Status: 429, Headers: http.Header{"Retry-After": {"0"}}}, nil
	}
	return Result{Status: 200}, nil
}

func TestRateLimitHostPacingAndLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fixture := &rateLimitScheduleFixture{}
		policy := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
		fetcher := hostLimitedFetcher{next: retryFetcher{next: fixture}, policy: policy}
		o := Operation{Mode: "plain", Requests: []Request{{Method: "GET", URL: "http://fixture.invalid"}}, RetryPolicy: &RetryPolicy{Attempts: 3, BackoffMS: 1, MaxBackoffMS: 1, Statuses: []int{429}}}
		done := make(chan Result, 1)
		go func() {
			result, err := fetcher.Fetch(t.Context(), o)
			if err != nil {
				t.Error(err)
			}
			done <- result
		}()
		synctest.Wait()
		// The first operation is waiting, but it still owns the only host slot.
		if _, err := fetcher.Fetch(t.Context(), o); !errors.Is(err, errHostBusy) {
			t.Fatalf("host lease released during pause: %v", err)
		}
		result := <-done
		if result.Status != 200 || len(fixture.arrivals) != 3 {
			t.Fatalf("result=%+v arrivals=%v", result, fixture.arrivals)
		}
		for i := 1; i < len(fixture.arrivals); i++ {
			if gap := fixture.arrivals[i].Sub(fixture.arrivals[i-1]); gap < hostInterval {
				t.Fatalf("pacing gap=%v", gap)
			}
		}
	})
}

func TestRateLimitPacingBeyondOverallReturnsResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fixture := &rateLimitScheduleFixture{}
		policy := &hostPolicy{hosts: make(map[string]*hostState)}
		h := &FetchHandler{Plain: hostLimitedFetcher{next: retryFetcher{next: fixture}, policy: policy}}
		result := decodeResult(t, postOperation(t, h, `{"request":{"url":"http://fixture.invalid"},`+rateLimitPolicyJSON+`,"overall_timeout_ms":100}`))
		if result.Status != 429 || result.Headers.Get("Retry-After") != "0" || len(fixture.arrivals) != 1 {
			t.Fatalf("result=%+v calls=%d", result, len(fixture.arrivals))
		}
	})
}
