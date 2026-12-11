package main

import (
	"context"
	"sync"
)

// cachedPass держит пропуск в памяти по хосту: челлендж решается один раз на хост,
// дальше пропуск переиспользуется. Протухший пропуск сбрасывается forget() —
// следующий Solve того же хоста заработает свежий.
type cachedPass struct {
	inner  PassSolver
	mu     sync.Mutex
	byHost map[string]Pass
}

func newCachedPass(inner PassSolver) *cachedPass {
	return &cachedPass{inner: inner, byHost: make(map[string]Pass)}
}

func (c *cachedPass) Solve(ctx context.Context, rawURL string) (Pass, error) {
	host, err := requestHost(rawURL)
	if err != nil {
		return Pass{}, err
	}
	c.mu.Lock()
	pass, ok := c.byHost[host]
	c.mu.Unlock()
	if ok {
		return pass, nil
	}
	pass, err = c.inner.Solve(ctx, rawURL)
	if err != nil {
		return Pass{}, err
	}
	c.mu.Lock()
	c.byHost[host] = pass
	c.mu.Unlock()
	return pass, nil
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
