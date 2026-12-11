package main

import (
	"context"
	"testing"
	"time"
)

type flakySolver struct {
	failuresLeft int
	pass         Pass
}

func (s *flakySolver) Solve(_ context.Context, _ string) (Pass, error) {
	if s.failuresLeft > 0 {
		s.failuresLeft--
		return Pass{}, &solverError{cause: context.DeadlineExceeded, temporary: true}
	}
	return s.pass, nil
}

func TestRetryingSolverPassesAfterRetry(t *testing.T) {
	inner := &flakySolver{failuresLeft: 2, pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
	solver := newRetryingSolver(inner, 3, time.Millisecond)

	pass, err := solver.Solve(context.Background(), "https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	if pass.Cookie != "cf_clearance=abc" {
		t.Fatalf("unexpected pass: %+v", pass)
	}
	if inner.failuresLeft != 0 {
		t.Fatalf("expected all failures consumed, %d left", inner.failuresLeft)
	}
}

func TestRetryingSolverGivesUpAfterAllAttempts(t *testing.T) {
	inner := &flakySolver{failuresLeft: 4}
	solver := newRetryingSolver(inner, 3, time.Millisecond)

	if _, err := solver.Solve(context.Background(), "https://example.com/"); err == nil {
		t.Fatal("expected error after all attempts")
	}
	if inner.failuresLeft != 1 {
		t.Fatalf("expected 3 attempts, %d failures left", inner.failuresLeft)
	}
}
