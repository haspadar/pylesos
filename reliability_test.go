package main

import (
	"context"
	"errors"
	"net/http"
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
	policy := &hostPolicy{hosts: make(map[string]*hostState)}
	hosts := map[string]struct{}{"catalog.invalid": {}}
	now := time.Now()
	firstLease, err := policy.acquire(hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	defer firstLease.release(noOutcome)
	first, err := firstLease.schedule(now)
	if err != nil {
		t.Fatal(err)
	}
	secondLease, err := policy.acquire(hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := secondLease.schedule(now)
	if err != nil {
		t.Fatal(err)
	}
	secondLease.release(noOutcome)
	secondLease, err = policy.acquire(hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	defer secondLease.release(noOutcome)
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
	if _, err := policy.acquire(hosts, now); !errors.Is(err, errHostBusy) {
		t.Fatalf("third operation error=%v, want %v", err, errHostBusy)
	}
}

func TestHostPolicyOpensAndAcceptsOneRecoveryProbe(t *testing.T) {
	policy := &hostPolicy{hosts: make(map[string]*hostState)}
	hosts := map[string]struct{}{"archive.invalid": {}}
	now := time.Now()
	for range breakerFailures {
		lease, err := policy.acquire(hosts, now)
		if err != nil {
			t.Fatal(err)
		}
		lease.release(upstreamFailed)
	}
	if _, err := policy.acquire(hosts, now); !errors.Is(err, errCircuitOpen) {
		t.Fatalf("open circuit error=%v, want %v", err, errCircuitOpen)
	}
	later := time.Now().Add(breakerCooldown)
	lease, err := policy.acquire(hosts, later)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.acquire(hosts, later); !errors.Is(err, errCircuitOpen) {
		t.Fatalf("second probe error=%v, want %v", err, errCircuitOpen)
	}
	lease.release(upstreamAnswered)
	probe, err := policy.acquire(hosts, later)
	if err != nil {
		t.Fatal(err)
	}
	probe.release(upstreamAnswered)
}
