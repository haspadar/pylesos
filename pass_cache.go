package main

import (
	"context"
	"sync"
)

// cachedPass держит пропуск в памяти по хосту: челлендж решается один раз на хост,
// дальше пропуск переиспользуется. Протухший пропуск сбрасывается forget() —
// следующий Solve того же хоста заработает свежий. Параллельные вызовы на холодный
// хост дожидаются одного и того же решения, а не решают заново.
type cachedPass struct {
	inner    PassSolver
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
	return &cachedPass{inner: inner, byHost: make(map[string]Pass), inflight: make(map[string]*solveCall)}
}

func (c *cachedPass) Solve(ctx context.Context, rawURL string) (Pass, error) {
	host, err := requestHost(rawURL)
	if err != nil {
		return Pass{}, err
	}
	c.mu.Lock()
	if pass, ok := c.byHost[host]; ok {
		c.mu.Unlock()
		return pass, nil
	}
	if call, ok := c.inflight[host]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.pass, call.err
		case <-ctx.Done():
			return Pass{}, ctx.Err()
		}
	}
	call := &solveCall{done: make(chan struct{})}
	c.inflight[host] = call
	c.mu.Unlock()

	pass, err := c.inner.Solve(ctx, rawURL)
	c.mu.Lock()
	if err == nil {
		c.byHost[host] = pass
	}
	delete(c.inflight, host)
	call.pass, call.err = pass, err
	close(call.done)
	c.mu.Unlock()
	return pass, err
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
