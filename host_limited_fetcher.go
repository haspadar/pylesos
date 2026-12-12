package main

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

type retryLeaseKey struct{}

type hostLimitedFetcher struct {
	next   Fetcher
	policy *hostPolicy
	route  string
}

func (f hostLimitedFetcher) Fetch(ctx context.Context, o Operation) (Result, error) {
	hosts, err := operationHosts(o)
	if err != nil {
		return Result{}, err
	}
	lease, err := f.policy.acquire(hosts, f.route, time.Now())
	if err != nil {
		return Result{}, err
	}
	outcome := noOutcome
	var recovery map[string]fetchOutcome
	defer func() { lease.release(outcome, recovery) }()
	if err := lease.wait(ctx); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	result, err := f.next.Fetch(context.WithValue(ctx, retryLeaseKey{}, lease), o)
	outcome = failureOutcome(ctx, o, result, err)
	if o.RetryPolicy != nil && o.RetryPolicy.RedirectHosts != nil && ctx.Err() == nil {
		for host := range hosts {
			outcome = result.recovery[host]
		}
	}
	if ctx.Err() == nil {
		recovery = result.recovery
		if len(o.Steps) != 0 && result.Status != 0 {
			recovery = make(map[string]fetchOutcome, 1)
			recordRecovery(ctx, recovery, o.Requests[0], result, err)
		}
	}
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
	return requestOutcome(o.Requests[0], result, err)
}

func requestOutcome(request Request, result Result, err error) fetchOutcome {
	if !sameUpstreamHost(request, result, err) {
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

func recordRecovery(ctx context.Context, recovery map[string]fetchOutcome, request Request, result Result, err error) {
	if recovery == nil || ctx.Err() != nil {
		return
	}
	outcome := requestOutcome(request, result, err)
	if outcome == noOutcome {
		return
	}
	host, err := requestHost(request.URL)
	if err == nil {
		recovery[host] = outcome
	}
}
