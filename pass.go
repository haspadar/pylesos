package main

import "context"

// Pass — пропуск Cloudflare: кука и User-Agent, с которыми пройдена проверка.
// Cookie склеена в одну строку "name=val; name2=val2", как значение заголовка Cookie.
type Pass struct {
	Cookie    string
	UserAgent string
}

// PassSolver добывает пропуск для адреса, за которым стоит Cloudflare.
// Реализации: клиент внешнего решателя и заглушки в тестах.
type PassSolver interface {
	Solve(ctx context.Context, rawURL string) (Pass, error)
}
