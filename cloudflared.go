package main

import (
	"context"
	"errors"
	"net/http"
)

// cloudflaredFetcher накладывает пропуск Cloudflare на HTTP-запросы: зарабатывает
// пропуск для хоста через решатель, подставляет Cookie и User-Agent, а когда запрос
// не прошёл из-за пропуска (челлендж или сетевой сбой), сбрасывает его, чтобы
// следующий повтор заработал свежий.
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
			key := http.CanonicalHeaderKey(name)
			if key == "Cookie" || key == "User-Agent" {
				continue
			}
			headers[key] = value
		}
		headers["Cookie"] = pass.Cookie
		headers["User-Agent"] = pass.UserAgent
		cleared.Requests[i].Headers = headers
	}
	result, err := f.next.Fetch(ctx, cleared)
	if passFailed(result, err) {
		for _, r := range o.Requests {
			if r.Cloudflare {
				f.solver.forget(r.URL)
			}
		}
	}
	return result, err
}

// passFailed говорит, что запрос не прошёл из-за пропуска: ответ-челлендж Cloudflare
// или сетевой сбой самого запроса. Отмена и дедлайн операции пропуск не порочат —
// он мог быть валиден; политика хоста срабатывает выше по цепочке.
func passFailed(result Result, err error) bool {
	if err != nil {
		return !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
	}
	return result.Headers.Get("Cf-Mitigated") != "" || result.Status == http.StatusForbidden
}
