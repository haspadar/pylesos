package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type solverFunc func(context.Context, string) (Pass, error)

func (f solverFunc) Solve(ctx context.Context, url string) (Pass, error) { return f(ctx, url) }

type observedWait struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *observedWait) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestCachedPassCancellationIsLocalToEachWaiter(t *testing.T) {
	for _, cancelLeader := range []bool{false, true} {
		t.Run(map[bool]string{true: "leader", false: "follower"}[cancelLeader], func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			pass := Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}
			cache := newCachedPass(solverFunc(func(ctx context.Context, _ string) (Pass, error) {
				calls.Add(1)
				close(started)
				select {
				case <-release:
					return pass, nil
				case <-ctx.Done():
					return Pass{}, ctx.Err()
				}
			}))
			leader, cancelFirst := context.WithCancel(context.Background())
			defer cancelFirst()
			follower, cancelSecond := context.WithCancel(context.Background())
			defer cancelSecond()
			watched := &observedWait{Context: follower, waiting: make(chan struct{})}
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { _, err := cache.Solve(leader, "https://donor.test/"); first <- err }()
			<-started
			go func() { _, err := cache.Solve(watched, "https://donor.test/"); second <- err }()
			<-watched.waiting
			canceled, survivor := second, first
			if cancelLeader {
				cancelFirst()
				canceled, survivor = first, second
			} else {
				cancelSecond()
			}
			if err := <-canceled; !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled waiter: %v", err)
			}
			close(release)
			if err := <-survivor; err != nil {
				t.Fatalf("live waiter: %v", err)
			}
			if got, err := cache.Solve(context.Background(), "https://donor.test/"); err != nil || got != pass || calls.Load() != 1 {
				t.Fatalf("cached=%v error=%v calls=%d", got, err, calls.Load())
			}
		})
	}
}

func TestCachedPassSharedSolveHasOwnDeadline(t *testing.T) {
	stopped := make(chan struct{})
	cache := newCachedPass(solverFunc(func(ctx context.Context, _ string) (Pass, error) {
		defer close(stopped)
		<-ctx.Done()
		return Pass{}, ctx.Err()
	}))
	cache.timeout = time.Millisecond
	_, err := cache.Solve(context.Background(), "https://donor.test/")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error=%v", err)
	}
	<-stopped
}
