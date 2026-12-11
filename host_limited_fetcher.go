package main

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

type hostLimitedFetcher struct {
	next   Fetcher
	policy *hostPolicy
}

func (f hostLimitedFetcher) Fetch(ctx context.Context, o Operation) (Result, error) {
	hosts, err := operationHosts(o)
	if err != nil {
		return Result{}, err
	}
	lease, err := f.policy.acquire(hosts, time.Now())
	if err != nil {
		return Result{}, err
	}
	outcome := noOutcome
	defer func() { lease.release(outcome) }()
	if err := lease.wait(ctx); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	result, err := f.next.Fetch(ctx, o)
	outcome = failureOutcome(ctx, o, result, err)
	return result, err
}

func operationHosts(o Operation) (map[string]struct{}, error) {
	hosts := make(map[string]struct{}, len(o.Requests))
	for _, request := range o.Requests {
		host, err := requestHost(request.URL)
		if err != nil {
			return nil, err
		}
		hosts[host] = struct{}{}
	}
	return hosts, nil
}

func requestHost(raw string) (string, error) {
	target, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSuffix(target.Hostname(), ".")), nil
}

func sameUpstreamHost(request Request, result Result, err error) bool {
	actualURL := result.upstreamURL
	var requestError *url.Error
	if errors.As(err, &requestError) {
		actualURL = requestError.URL
	}
	if actualURL == "" {
		return true
	}
	expected, expectedErr := requestHost(request.URL)
	actual, actualErr := requestHost(actualURL)
	return expectedErr == nil && actualErr == nil && expected == actual
}

func failureOutcome(ctx context.Context, o Operation, result Result, err error) fetchOutcome {
	if len(o.Requests) != 1 || len(o.Steps) != 0 || ctx.Err() != nil {
		return noOutcome
	}
	if !sameUpstreamHost(o.Requests[0], result, err) {
		return noOutcome
	}
	if temporaryFailure(result, err) || (err != nil && temporaryFailure(result, nil)) {
		return upstreamFailed
	}
	if err != nil && result.Status == 0 {
		return noOutcome
	}
	return upstreamAnswered
}
