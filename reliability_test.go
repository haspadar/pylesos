package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

type sequenceFetcher struct {
	results []Result
	calls   int
}

func (f *sequenceFetcher) Fetch(_ context.Context, _ Operation) (Result, error) {
	result := f.results[f.calls]
	f.calls++
	return result, nil
}

func TestRetryFetcher(t *testing.T) {
	for _, test := range []struct {
		name   string
		mode   string
		method string
		first  Result
		want   int
	}{
		{"plain GET", "plain", "GET", Result{Status: 502}, 200},
		{"plain POST", "plain", "POST", Result{Status: 502}, 502},
		{"browser GET", "browser", "GET", Result{Status: 502}, 502},
		{"rate limit", "plain", "GET", Result{Status: 429}, 429},
		{"redirected GET", "plain", "GET", Result{Status: 502, upstreamURL: "https://other.invalid"}, 502},
		{"retry after", "plain", "GET", Result{Status: 503, Headers: http.Header{"Retry-After": {"2"}}}, 503},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &sequenceFetcher{results: []Result{test.first, {Status: 200}}}
			fetcher := retryFetcher{next: fake}
			result, err := fetcher.Fetch(t.Context(), Operation{Mode: test.mode, Requests: []Request{{Method: test.method, URL: "https://catalog.invalid"}}})
			if err != nil || result.Status != test.want {
				t.Fatalf("status=%d error=%v, want %d", result.Status, err, test.want)
			}
		})
	}
}

func TestRetryFetcherKeepsResponseWhenRetryWouldMissDeadline(t *testing.T) {
	fake := &sequenceFetcher{results: []Result{{Status: 503}}}
	fetcher := retryFetcher{next: fake}
	ctx, cancel := context.WithTimeout(t.Context(), retryDelay/2)
	defer cancel()
	result, err := fetcher.Fetch(ctx, Operation{Mode: "plain", Requests: []Request{{Method: "GET"}}})
	if err != nil || result.Status != 503 {
		t.Fatalf("status=%d error=%v, want upstream 503", result.Status, err)
	}
}

func TestHostPolicyCapsConcurrencyAndSpacesStarts(t *testing.T) {
	policy := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 2}
	hosts := map[string]struct{}{"catalog.invalid": {}}
	now := time.Now()
	firstLease, err := policy.acquire(hosts, "", now)
	if err != nil {
		t.Fatal(err)
	}
	defer firstLease.release(noOutcome, nil)
	first, err := firstLease.schedule(now)
	if err != nil {
		t.Fatal(err)
	}
	secondLease, err := policy.acquire(hosts, "", now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := secondLease.schedule(now)
	if err != nil {
		t.Fatal(err)
	}
	secondLease.release(noOutcome, nil)
	secondLease, err = policy.acquire(hosts, "", now)
	if err != nil {
		t.Fatal(err)
	}
	defer secondLease.release(noOutcome, nil)
	afterCancel, err := secondLease.schedule(now)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Equal(afterCancel) {
		t.Fatalf("cancelled reservation moved start from %s to %s", second, afterCancel)
	}
	if second.Sub(first) != hostInterval {
		t.Fatalf("interval=%s, want %s", second.Sub(first), hostInterval)
	}
	if _, err := policy.acquire(hosts, "", now); !errors.Is(err, errHostBusy) {
		t.Fatalf("third operation error=%v, want %v", err, errHostBusy)
	}
}

func TestHostPolicyOpensAndAcceptsOneRecoveryProbe(t *testing.T) {
	policy := &hostPolicy{hosts: make(map[string]*hostState)}
	hosts := map[string]struct{}{"archive.invalid": {}}
	now := time.Now()
	for range breakerFailures {
		lease, err := policy.acquire(hosts, "", now)
		if err != nil {
			t.Fatal(err)
		}
		lease.release(upstreamFailed, nil)
	}
	if _, err := policy.acquire(hosts, "", now); !errors.Is(err, errCircuitOpen) {
		t.Fatalf("open circuit error=%v, want %v", err, errCircuitOpen)
	}
	later := time.Now().Add(breakerCooldown)
	lease, err := policy.acquire(hosts, "", later)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.acquire(hosts, "", later); !errors.Is(err, errCircuitOpen) {
		t.Fatalf("second probe error=%v, want %v", err, errCircuitOpen)
	}
	lease.release(upstreamAnswered, nil)
	probe, err := policy.acquire(hosts, "", later)
	if err != nil {
		t.Fatal(err)
	}
	probe.release(upstreamAnswered, nil)
}

func TestChainUpdatesEachRecoveringHost(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/unavailable" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	other, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	other.Host = "localhost:" + other.Port()
	start := time.Now().Add(-time.Second)
	host := "127.0.0.1"
	policy := &hostPolicy{hosts: map[string]*hostState{
		host:        {breakers: map[string]*hostBreaker{"": {failures: breakerFailures, openUntil: start}}},
		"localhost": {breakers: map[string]*hostBreaker{"": {failures: breakerFailures, openUntil: start}}},
	}}
	fetcher := hostLimitedFetcher{next: &PlainFetcher{}, policy: policy}
	chain := Operation{Requests: []Request{{URL: upstream.URL}, {URL: other.String() + "/unavailable"}}}
	if result, err := fetcher.Fetch(t.Context(), chain); err != nil || result.Status != http.StatusServiceUnavailable {
		t.Fatalf("chain status=%d error=%v, want upstream 503", result.Status, err)
	}
	if state := policy.hosts[host]; state != nil && state.breakers[""] != nil && !state.breakers[""].openUntil.IsZero() {
		t.Errorf("%s is still recovering after a successful response", host)
	}
	if state := policy.hosts["localhost"]; state == nil || state.breakers[""] == nil || !state.breakers[""].openUntil.After(time.Now()) {
		t.Error("localhost circuit did not reopen after an upstream 503")
	}
}

func TestHostCircuitIsIsolatedByRoute(t *testing.T) {
	policy := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
	hosts := map[string]struct{}{"catalog.invalid": {}}
	now := time.Now()
	for range breakerFailures {
		lease, err := policy.acquire(hosts, "dead", now)
		if err != nil {
			t.Fatal(err)
		}
		lease.release(upstreamFailed, nil)
	}
	if _, err := policy.acquire(hosts, "dead", now); !errors.Is(err, errCircuitOpen) {
		t.Fatalf("failed route: %v", err)
	}
	lease, err := policy.acquire(hosts, "good", now)
	if err != nil {
		t.Fatalf("healthy route: %v", err)
	}
	defer lease.release(noOutcome, nil)
	if _, err := policy.acquire(hosts, "", now); !errors.Is(err, errHostBusy) {
		t.Fatalf("direct route did not share the host concurrency limit: %v", err)
	}
}
