package main

import (
	"context"
	"errors"
	"sync"
	"time"
)

var defaultHostConcurrency = shippedConfiguration().Serve.HostConcurrency

const (
	hostInterval    = 250 * time.Millisecond
	breakerFailures = 3
	breakerCooldown = 30 * time.Second
	maxTrackedHosts = 1024
)

var (
	errHostBusy    = errors.New("upstream host is busy")
	errCircuitOpen = errors.New("upstream circuit is open")
)

type hostState struct {
	active    int
	nextStart time.Time
	breakers  map[string]*hostBreaker
}

type hostBreaker struct {
	active     int
	failures   int
	openUntil  time.Time
	lastFailed time.Time
	generation uint64
	probing    bool
}

type hostPolicy struct {
	mu          sync.Mutex
	hosts       map[string]*hostState
	concurrency int
}

type hostLease struct {
	policy      *hostPolicy
	route       string
	generations map[string]uint64
}

type fetchOutcome uint8

const (
	noOutcome fetchOutcome = iota
	upstreamAnswered
	upstreamFailed
)

func (p *hostPolicy) limit() int {
	if p.concurrency == 0 {
		return defaultHostConcurrency
	}
	return p.concurrency
}

func (p *hostPolicy) acquire(hosts map[string]struct{}, route string, now time.Time) (hostLease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(now, len(hosts))
	if err := p.check(hosts, route, now); err != nil {
		return hostLease{}, err
	}
	generations := make(map[string]uint64, len(hosts))
	for host := range hosts {
		state := p.hosts[host]
		if state == nil {
			state = &hostState{breakers: make(map[string]*hostBreaker)}
			p.hosts[host] = state
		}
		state.active++
		breaker := state.breakers[route]
		if breaker == nil {
			breaker = &hostBreaker{}
			state.breakers[route] = breaker
		}
		breaker.active++
		if !breaker.openUntil.IsZero() {
			breaker.probing = true
		}
		generations[host] = breaker.generation
	}
	return hostLease{policy: p, route: route, generations: generations}, nil
}

func (l hostLease) wait(ctx context.Context) error {
	_, err := l.waitBefore(ctx, time.Time{})
	return err
}

// A retry can retain its upstream response when the next permitted start is
// already outside the overall budget. Initial admission still waits normally.
func (l hostLease) waitBefore(ctx context.Context, deadline time.Time) (bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		now := time.Now()
		start, err := l.schedule(now)
		if err != nil {
			return false, err
		}
		if !deadline.IsZero() && !start.Before(deadline) {
			return false, nil
		}
		if !start.After(now) {
			return true, nil
		}
		if err := waitUntil(ctx, start); err != nil {
			return false, err
		}
	}
}

// A future start is only observed. An operation reserves the interval when admitted.
func (l hostLease) schedule(now time.Time) (time.Time, error) {
	l.policy.mu.Lock()
	defer l.policy.mu.Unlock()
	start := now
	for host, generation := range l.generations {
		state := l.policy.hosts[host]
		if state.breakers[l.route].generation != generation {
			return time.Time{}, errCircuitOpen
		}
		if state.nextStart.After(start) {
			start = state.nextStart
		}
	}
	if start.Equal(now) {
		for host := range l.generations {
			l.policy.hosts[host].nextStart = now.Add(hostInterval)
		}
	}
	return start, nil
}

func (p *hostPolicy) check(hosts map[string]struct{}, route string, now time.Time) error {
	newHosts := 0
	for host := range hosts {
		state := p.hosts[host]
		if state == nil {
			newHosts++
			continue
		}
		if breaker := state.breakers[route]; breaker != nil && (breaker.probing || now.Before(breaker.openUntil)) {
			return errCircuitOpen
		}
		if state.active >= p.limit() {
			return errHostBusy
		}
	}
	if len(p.hosts)+newHosts > maxTrackedHosts {
		return errHostBusy
	}
	return nil
}

func (p *hostPolicy) prune(now time.Time, incoming int) {
	if len(p.hosts)+incoming < maxTrackedHosts {
		return
	}
	for host, state := range p.hosts {
		for route, breaker := range state.breakers {
			if breaker.active == 0 && !now.Before(breaker.lastFailed.Add(breakerCooldown)) &&
				!now.Before(breaker.openUntil.Add(breakerCooldown)) {
				delete(state.breakers, route)
			}
		}
		if state.active == 0 && len(state.breakers) == 0 && !now.Before(state.nextStart) {
			delete(p.hosts, host)
		}
	}
}

func (l hostLease) release(outcome fetchOutcome, recovery map[string]fetchOutcome) {
	now := time.Now()
	l.policy.mu.Lock()
	defer l.policy.mu.Unlock()
	for host, generation := range l.generations {
		state := l.policy.hosts[host]
		state.active--
		breaker := state.breakers[l.route]
		breaker.active--
		if generation == breaker.generation {
			if breaker.probing && recovery != nil {
				breaker.record(recovery[host], now)
			} else {
				breaker.record(outcome, now)
			}
		}
		if breaker.active == 0 && breaker.failures == 0 {
			delete(state.breakers, l.route)
		}
		if state.active == 0 && len(state.breakers) == 0 && !now.Before(state.nextStart) {
			delete(l.policy.hosts, host)
		}
	}
}

func (s *hostBreaker) record(outcome fetchOutcome, now time.Time) {
	wasProbe := s.probing
	s.probing = false
	switch outcome {
	case upstreamAnswered:
		s.failures = 0
		s.openUntil = time.Time{}
	case upstreamFailed:
		if now.Sub(s.lastFailed) >= breakerCooldown && !wasProbe {
			s.failures = 0
		}
		s.failures++
		s.lastFailed = now
		if wasProbe || s.failures >= breakerFailures {
			s.openUntil = now.Add(breakerCooldown)
			s.generation++
		}
	}
}
