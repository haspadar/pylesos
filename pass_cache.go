package main

import (
	"context"
	"sync"
	"time"
)

// cachedPass держит пропуск в памяти по хосту: челлендж решается один раз на хост,
// дальше пропуск переиспользуется. Протухший пропуск сбрасывается forget() —
// следующий Solve того же хоста заработает свежий. Параллельные вызовы на холодный
// хост дожидаются одного и того же решения, а не решают заново.
type cachedPass struct {
	inner    PassSolver
	timeout  time.Duration
	mu       sync.Mutex
	byHost   map[string]Pass
	inflight map[string]*solveCall
}

type solveCall struct {
	done chan struct{}
	pass Pass
	err  error
}

func newCachedPass(inner PassSolver) *cachedPass {
	return &cachedPass{inner: inner, timeout: 5 * time.Minute, byHost: make(map[string]Pass), inflight: make(map[string]*solveCall)}
}

func (c *cachedPass) Solve(ctx context.Context, rawURL string) (Pass, error) {
	if err := ctx.Err(); err != nil {
		return Pass{}, err
	}
	host, err := requestHost(rawURL)
	if err != nil {
		return Pass{}, err
	}
	c.mu.Lock()
	if pass, ok := c.byHost[host]; ok {
		c.mu.Unlock()
		return pass, nil
	}
	call, ok := c.inflight[host]
	if !ok {
		call = &solveCall{done: make(chan struct{})}
		c.inflight[host] = call
		// The cache owns the bounded solve; every caller, including the leader,
		// owns only its wait. Preserve tracing values without its cancellation.
		solveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.timeout)
		go func() {
			defer cancel()
			c.solve(solveCtx, rawURL, host, call)
		}()
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return Pass{}, ctx.Err()
	case <-call.done:
		return call.pass, call.err
	}
}

func (c *cachedPass) solve(ctx context.Context, rawURL, host string, call *solveCall) {
	pass, err := c.inner.Solve(ctx, rawURL)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.byHost[host] = pass
	}
	delete(c.inflight, host)
	call.pass, call.err = pass, err
	close(call.done)
}

func (c *cachedPass) forget(rawURL string) {
	host, err := requestHost(rawURL)
	if err != nil {
		return
	}
	c.mu.Lock()
	delete(c.byHost, host)
	c.mu.Unlock()
}
