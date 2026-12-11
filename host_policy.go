package main

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	defaultHostConcurrency = 20
	hostInterval           = 250 * time.Millisecond
	breakerFailures        = 3
	breakerCooldown        = 30 * time.Second
	maxTrackedHosts        = 1024
)

var (
	errHostBusy    = errors.New("upstream host is busy")
	errCircuitOpen = errors.New("upstream circuit is open")
)

type hostState struct {
	active     int
	failures   int
	openUntil  time.Time
	lastFailed time.Time
	nextStart  time.Time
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

func (p *hostPolicy) acquire(hosts map[string]struct{}, now time.Time) (hostLease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(now, len(hosts))
	if err := p.check(hosts, now); err != nil {
		return hostLease{}, err
	}
	generations := make(map[string]uint64, len(hosts))
	for host := range hosts {
		state := p.hosts[host]
		if state == nil {
			state = &hostState{}
			p.hosts[host] = state
		}
		state.active++
		if !state.openUntil.IsZero() {
			state.probing = true
		}
		generations[host] = state.generation
	}
	return hostLease{policy: p, generations: generations}, nil
}

func (l hostLease) wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := time.Now()
		start, err := l.schedule(now)
		if err != nil || !start.After(now) {
			return err
		}
		if err := waitUntil(ctx, start); err != nil {
			return err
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
		if state.generation != generation {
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

func (p *hostPolicy) check(hosts map[string]struct{}, now time.Time) error {
	newHosts := 0
	for host := range hosts {
		state := p.hosts[host]
		if state == nil {
			newHosts++
			continue
		}
		if state.probing || now.Before(state.openUntil) {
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
		if state.active == 0 && !now.Before(state.lastFailed.Add(breakerCooldown)) &&
			!now.Before(state.openUntil.Add(breakerCooldown)) && !now.Before(state.nextStart) {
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
		if generation == state.generation {
			if state.probing && recovery != nil {
				state.record(recovery[host], now)
			} else {
				state.record(outcome, now)
			}
		}
		if state.active == 0 && state.failures == 0 && !now.Before(state.nextStart) {
			delete(l.policy.hosts, host)
		}
	}
}

func (s *hostState) record(outcome fetchOutcome, now time.Time) {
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
