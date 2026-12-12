package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"
)

const retryDelay = 250 * time.Millisecond

type retryFetcher struct{ next Fetcher }

func (f retryFetcher) Fetch(ctx context.Context, o Operation) (Result, error) {
	if o.RetryPolicy != nil && o.Mode != "browser" {
		if o.RetryPolicy.RedirectHosts != nil {
			state := newRedirectRetryState(ctx)
			defer func() { state.release(ctx.Err() != nil) }()
			ctx = context.WithValue(ctx, redirectRetryKey{}, state)
		}
		return f.fetchPolicy(ctx, o)
	}
	result, err := f.next.Fetch(ctx, o)
	if (o.Retry.set && !o.Retry.value) || len(o.Requests) != 1 || o.Mode != "plain" || ctx.Err() != nil {
		return result, err
	}
	request := o.Requests[0]
	if (request.Method != http.MethodGet && request.Method != http.MethodHead) ||
		len(request.Body) != 0 || !sameUpstreamHost(request, result, err) || !temporaryFailure(result, err) ||
		result.Headers.Get("Retry-After") != "" || result.Headers.Get("Cf-Mitigated") != "" {
		return result, err
	}
	retryAt := time.Now().Add(retryDelay)
	if deadline, ok := ctx.Deadline(); ok && !retryAt.Before(deadline) {
		return result, err
	}
	if waitErr := waitUntil(ctx, retryAt); waitErr != nil {
		if err == nil {
			return result, nil
		}
		return Result{}, waitErr
	}
	return f.next.Fetch(ctx, o)
}

func waitUntil(ctx context.Context, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !at.After(time.Now()) {
		return nil
	}
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	return ctx.Err()
}

func temporaryFailure(result Result, err error) bool {
	if err != nil {
		var networkError net.Error
		return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) ||
			errors.Is(err, syscall.ECONNREFUSED) || (errors.As(err, &networkError) && networkError.Timeout())
	}
	if result.Headers.Get("Cf-Mitigated") != "" {
		return false
	}
	switch result.Status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}
