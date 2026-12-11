package main

import (
	"context"
	"testing"
)

type countingSolver struct {
	calls int
	pass  Pass
	err   error
}

func (s *countingSolver) Solve(_ context.Context, _ string) (Pass, error) {
	s.calls++
	return s.pass, s.err
}

func TestCachedPassReusesPassPerHost(t *testing.T) {
	solver := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
	cache := newCachedPass(solver)
	ctx := context.Background()

	first, err := cache.Solve(ctx, "https://example.com/one")
	if err != nil {
		t.Fatal(err)
	}
	second, err := cache.Solve(ctx, "https://example.com/two")
	if err != nil {
		t.Fatal(err)
	}
	if solver.calls != 1 {
		t.Fatalf("solver called %d times for one host, want 1", solver.calls)
	}
	if first != second {
		t.Fatalf("cached pass differs between calls: %+v != %+v", first, second)
	}
}

func TestCachedPassSolvesEachHostSeparately(t *testing.T) {
	solver := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
	cache := newCachedPass(solver)
	ctx := context.Background()

	if _, err := cache.Solve(ctx, "https://example.com/"); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Solve(ctx, "https://other.org/"); err != nil {
		t.Fatal(err)
	}
	if solver.calls != 2 {
		t.Fatalf("solver called %d times for two hosts, want 2", solver.calls)
	}
}

func TestCachedPassForgetEarnsFreshPass(t *testing.T) {
	solver := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
	cache := newCachedPass(solver)
	ctx := context.Background()

	if _, err := cache.Solve(ctx, "https://example.com/"); err != nil {
		t.Fatal(err)
	}
	cache.forget("https://example.com/")
	if _, err := cache.Solve(ctx, "https://example.com/"); err != nil {
		t.Fatal(err)
	}
	if solver.calls != 2 {
		t.Fatalf("solver called %d times after forget, want 2", solver.calls)
	}
}
