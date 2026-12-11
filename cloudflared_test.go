package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

type recordingFetcher struct {
	operation Operation
	result    Result
	err       error
}

func (f *recordingFetcher) Fetch(_ context.Context, o Operation) (Result, error) {
	f.operation = o
	return f.result, f.err
}

func TestCloudflaredLaysPassOnRequest(t *testing.T) {
	solverImpl := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "solver-ua"}}
	inner := &recordingFetcher{result: Result{Status: http.StatusOK, Body: "ok"}}
	chain := &cloudflaredFetcher{solver: newCachedPass(solverImpl), next: inner}

	_, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{
		URL:        "https://example.com/",
		Headers:    map[string]string{"Accept": "text/html"},
		Cloudflare: true,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	got := inner.operation.Requests[0].Headers
	if got["Cookie"] != "cf_clearance=abc" {
		t.Fatalf("Cookie = %q, want %q", got["Cookie"], "cf_clearance=abc")
	}
	if got["User-Agent"] != "solver-ua" {
		t.Fatalf("User-Agent = %q, want %q", got["User-Agent"], "solver-ua")
	}
	if got["Accept"] != "text/html" {
		t.Fatalf("original Accept header lost: %q", got["Accept"])
	}
}

func TestCloudflaredOverridesCaseVariantHeaders(t *testing.T) {
	solverImpl := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "solver-ua"}}
	inner := &recordingFetcher{result: Result{Status: http.StatusOK}}
	chain := &cloudflaredFetcher{solver: newCachedPass(solverImpl), next: inner}

	_, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{
		URL:        "https://example.com/",
		Headers:    map[string]string{"cookie": "caller=1", "user-agent": "caller-ua"},
		Cloudflare: true,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	got := inner.operation.Requests[0].Headers
	if len(got) != 2 {
		t.Fatalf("expected only the pass headers, got %+v", got)
	}
	if got["Cookie"] != "cf_clearance=abc" || got["User-Agent"] != "solver-ua" {
		t.Fatalf("pass did not override case variants: %+v", got)
	}
}

func TestCloudflaredSkipsUnflaggedRequest(t *testing.T) {
	solverImpl := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "solver-ua"}}
	inner := &recordingFetcher{result: Result{Status: http.StatusOK}}
	chain := &cloudflaredFetcher{solver: newCachedPass(solverImpl), next: inner}

	_, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{
		URL:     "https://example.com/",
		Headers: map[string]string{"Accept": "text/html"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	got := inner.operation.Requests[0].Headers
	if got["Cookie"] != "" || got["User-Agent"] != "" {
		t.Fatalf("unflagged request got pass headers: %+v", got)
	}
	if solverImpl.calls != 0 {
		t.Fatalf("solver called %d times for unflagged request, want 0", solverImpl.calls)
	}
}

func TestCloudflaredForgetsPassOnFailure(t *testing.T) {
	solverImpl := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "solver-ua"}}
	inner := &recordingFetcher{err: errors.New("connection reset")}
	chain := &cloudflaredFetcher{solver: newCachedPass(solverImpl), next: inner}

	if _, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{URL: "https://example.com/", Cloudflare: true}}}); err == nil {
		t.Fatal("expected the inner failure to surface")
	}
	inner.err = nil
	inner.result = Result{Status: http.StatusOK}
	if _, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{URL: "https://example.com/", Cloudflare: true}}}); err != nil {
		t.Fatal(err)
	}
	if solverImpl.calls != 2 {
		t.Fatalf("solver called %d times, want 2 (pass re-earned after failure)", solverImpl.calls)
	}
}

func TestCloudflaredForgetsPassOnChallenge(t *testing.T) {
	solverImpl := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "solver-ua"}}
	inner := &recordingFetcher{result: Result{Status: http.StatusForbidden, Headers: http.Header{"Cf-Mitigated": {"challenge"}}}}
	chain := &cloudflaredFetcher{solver: newCachedPass(solverImpl), next: inner}

	if _, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{URL: "https://example.com/", Cloudflare: true}}}); err != nil {
		t.Fatal(err)
	}
	inner.result = Result{Status: http.StatusOK}
	if _, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{URL: "https://example.com/", Cloudflare: true}}}); err != nil {
		t.Fatal(err)
	}
	if solverImpl.calls != 2 {
		t.Fatalf("solver called %d times, want 2 (pass re-earned after challenge)", solverImpl.calls)
	}
}

func TestCloudflaredKeepsPassOnContextDeadline(t *testing.T) {
	solverImpl := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "solver-ua"}}
	inner := &recordingFetcher{err: context.DeadlineExceeded}
	chain := &cloudflaredFetcher{solver: newCachedPass(solverImpl), next: inner}

	if _, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{URL: "https://example.com/", Cloudflare: true}}}); err == nil {
		t.Fatal("expected the deadline error to surface")
	}
	inner.err = nil
	inner.result = Result{Status: http.StatusOK}
	if _, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{URL: "https://example.com/", Cloudflare: true}}}); err != nil {
		t.Fatal(err)
	}
	if solverImpl.calls != 1 {
		t.Fatalf("solver called %d times, want 1 (pass kept after deadline)", solverImpl.calls)
	}
}
