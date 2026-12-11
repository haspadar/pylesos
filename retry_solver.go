package main

import (
	"context"
	"errors"
	"time"
)

// retryingSolver повторяет Solve при неудаче: проход Cloudflare недетерминирован,
// одна попытка может таймаутиться, а следующая — пройти.
type retryingSolver struct {
	inner    PassSolver
	attempts int
	delay    time.Duration
}

func newRetryingSolver(inner PassSolver, attempts int, delay time.Duration) *retryingSolver {
	if attempts < 1 {
		attempts = 1
	}
	return &retryingSolver{inner: inner, attempts: attempts, delay: delay}
}

func (s *retryingSolver) Solve(ctx context.Context, rawURL string) (Pass, error) {
	var lastErr error
	for attempt := 0; attempt < s.attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return Pass{}, err
		}
		pass, err := s.inner.Solve(ctx, rawURL)
		if err == nil {
			return pass, nil
		}
		if ctx.Err() != nil {
			return Pass{}, ctx.Err()
		}
		var failure *solverError
		if !errors.As(err, &failure) || !failure.temporary {
			return Pass{}, err
		}
		lastErr = err
		if attempt < s.attempts-1 {
			if waitErr := waitUntil(ctx, time.Now().Add(s.delay)); waitErr != nil {
				return Pass{}, waitErr
			}
		}
	}
	return Pass{}, lastErr
}
