package main

import (
	"context"
	"sync"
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

func TestCachedPassDeduplicatesConcurrentSolves(t *testing.T) {
	solver := &blockingSolver{started: make(chan struct{}), release: make(chan struct{}), pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
	cache := newCachedPass(solver)
	ctx := context.Background()

	results := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() {
			_, err := cache.Solve(ctx, "https://example.com/")
			results <- err
		}()
	}
	<-solver.started
	close(solver.release)
	for i := 0; i < 3; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if solver.calls() != 1 {
		t.Fatalf("solver called %d times, want 1 (deduplicated)", solver.calls())
	}
}

type blockingSolver struct {
	mu      sync.Mutex
	n       int
	started chan struct{}
	release chan struct{}
	pass    Pass
}

func (s *blockingSolver) Solve(_ context.Context, _ string) (Pass, error) {
	s.mu.Lock()
	s.n++
	first := s.n == 1
	s.mu.Unlock()
	if first {
		close(s.started)
		<-s.release
	}
	return s.pass, nil
}

func (s *blockingSolver) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}
