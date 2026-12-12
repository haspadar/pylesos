package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
)

const maxOverallTimeoutMS = 1800000

// RetryPolicy replaces the legacy one-retry rule for an eligible operation.
type RetryPolicy struct {
	Attempts     int   `json:"attempts"`
	BackoffMS    int   `json:"backoff_ms"`
	MaxBackoffMS int   `json:"max_backoff_ms"`
	Statuses     []int `json:"statuses"`
}

func (p *RetryPolicy) UnmarshalJSON(data []byte) error {
	type policyJSON RetryPolicy
	fields, err := retryObjectFields(data)
	if err != nil {
		return err
	}
	for name, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("retry_policy %s must not be null", name)
		}
	}
	p.MaxBackoffMS = 30000
	p.Statuses = []int{502, 503, 504}
	if _, ok := fields["statuses"]; ok {
		p.Statuses = nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*policyJSON)(p))
}

func (o *Operation) UnmarshalJSON(data []byte) error {
	type operationJSON Operation
	fields, err := retryObjectFields(data)
	if err != nil {
		return err
	}
	for _, name := range []string{"retry_policy", "overall_timeout_ms", "attempt_timeout_ms"} {
		if value, ok := fields[name]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("%s must not be null", name)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*operationJSON)(o)); err != nil {
		return err
	}
	_, o.timeoutSet = fields["timeout_ms"]
	for name, value := range map[string]int{"overall_timeout_ms": o.OverallTimeoutMS, "attempt_timeout_ms": o.AttemptTimeoutMS} {
		if _, ok := fields[name]; ok && value == 0 {
			return fmt.Errorf("%s must be positive", name)
		}
	}
	return nil
}

func (o Operation) validateRetryPolicy() error {
	p := o.RetryPolicy
	if p == nil {
		if o.OverallTimeoutMS != 0 || o.AttemptTimeoutMS != 0 {
			return fmt.Errorf("overall_timeout_ms and attempt_timeout_ms require retry_policy")
		}
		return nil
	}
	if o.Retry.set {
		return fmt.Errorf("provide retry or retry_policy, not both")
	}
	if !safeRetryOperation(o) || o.Requests[0].Cloudflare {
		return fmt.Errorf("retry_policy requires one plain GET/HEAD without body or cloudflare")
	}
	if p.Attempts < 1 || p.Attempts > 10 {
		return fmt.Errorf("retry_policy attempts must be 1..10")
	}
	if p.BackoffMS < 1 || p.BackoffMS > 30000 || p.MaxBackoffMS < p.BackoffMS || p.MaxBackoffMS > 30000 {
		return fmt.Errorf("retry_policy backoff_ms must be 1..max_backoff_ms, max_backoff_ms must be 1..30000")
	}
	if p.Statuses == nil {
		return fmt.Errorf("retry_policy statuses must be an array")
	}
	seen := map[int]bool{}
	for _, status := range p.Statuses {
		if status < 500 || status > 599 || seen[status] {
			return fmt.Errorf("retry_policy statuses must contain unique HTTP 500..599 codes")
		}
		seen[status] = true
	}
	if o.OverallTimeoutMS < 0 || o.OverallTimeoutMS > maxOverallTimeoutMS {
		return fmt.Errorf("overall_timeout_ms must be 1..1800000")
	}
	if o.OverallTimeoutMS > 0 && o.timeoutSet {
		return fmt.Errorf("provide timeout_ms or overall_timeout_ms, not both")
	}
	if o.AttemptTimeoutMS < 0 || o.AttemptTimeoutMS > 300000 {
		return fmt.Errorf("attempt_timeout_ms must be 1..300000")
	}
	return nil
}

func safeRetryOperation(o Operation) bool {
	if o.Mode != "plain" || len(o.Requests) != 1 {
		return false
	}
	r := o.Requests[0]
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && len(r.Body) == 0
}

func (p RetryPolicy) delay(retry int) time.Duration {
	delay := time.Duration(p.BackoffMS) * time.Millisecond
	limit := time.Duration(p.MaxBackoffMS) * time.Millisecond
	for range retry {
		delay = min(delay*2, limit)
	}
	return delay
}

func (f retryFetcher) fetchPolicy(ctx context.Context, o Operation) (Result, error) {
	p := o.RetryPolicy
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		result, err := f.fetchAttempt(ctx, o)
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		if attempt+1 >= p.Attempts || !policyFailure(o, result, err) {
			return result, err
		}
		at := time.Now().Add(p.delay(attempt))
		if deadline, ok := ctx.Deadline(); ok && !at.Before(deadline) {
			return result, err
		}
		if err := waitUntil(ctx, at); err != nil {
			return Result{}, err
		}
	}
}

func (f retryFetcher) fetchAttempt(ctx context.Context, o Operation) (Result, error) {
	if o.AttemptTimeoutMS == 0 {
		return f.next.Fetch(ctx, o)
	}
	attempt, cancel := context.WithTimeout(ctx, time.Duration(o.AttemptTimeoutMS)*time.Millisecond)
	defer cancel()
	result, err := f.next.Fetch(attempt, o)
	if attempt.Err() != nil && err == nil {
		return result, attempt.Err()
	}
	return result, err
}

func policyFailure(o Operation, result Result, err error) bool {
	if !sameUpstreamHost(o.Requests[0], result, err) || result.Headers.Get("Retry-After") != "" || result.Headers.Get("Cf-Mitigated") != "" {
		return false
	}
	if err != nil {
		// A known terminal HTTP status must not become replayable through a body error.
		if result.Status >= 400 && !slices.Contains(o.RetryPolicy.Statuses, result.Status) {
			return false
		}
		var dnsError *net.DNSError
		return (errors.As(err, &dnsError) && dnsError.IsTemporary) || errors.Is(err, io.EOF) || temporaryFailure(result, err)
	}
	return slices.Contains(o.RetryPolicy.Statuses, result.Status)
}

// Match encoding/json's case-insensitive field handling and reject ambiguous duplicates.
func retryObjectFields(data []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('{') {
		return nil, fmt.Errorf("expected an object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("expected field name")
		}
		name = strings.ToLower(name)
		if _, ok := fields[name]; ok {
			return nil, fmt.Errorf("duplicate field %s", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return fields, nil
}
