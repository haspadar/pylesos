package main

import (
	"context"
)

// cloudflaredFetcher накладывает пропуск Cloudflare на HTTP-запросы: зарабатывает
// пропуск для хоста через решатель, подставляет Cookie и User-Agent, а при неудаче
// сбрасывает пропуск, чтобы следующий повтор заработал свежий.
type cloudflaredFetcher struct {
	solver *cachedPass
	next   Fetcher
}

func (f *cloudflaredFetcher) Fetch(ctx context.Context, o Operation) (Result, error) {
	cleared := o
	cleared.Requests = make([]Request, len(o.Requests))
	for i, r := range o.Requests {
		cleared.Requests[i] = r
		if !r.Cloudflare {
			continue
		}
		pass, err := f.solver.Solve(ctx, r.URL)
		if err != nil {
			return Result{}, err
		}
		headers := make(map[string]string, len(r.Headers)+2)
		for name, value := range r.Headers {
			headers[name] = value
		}
		headers["Cookie"] = pass.Cookie
		headers["User-Agent"] = pass.UserAgent
		cleared.Requests[i].Headers = headers
	}
	result, err := f.next.Fetch(ctx, cleared)
	if err != nil {
		for _, r := range o.Requests {
			if r.Cloudflare {
				f.solver.forget(r.URL)
			}
		}
	}
	return result, err
}
