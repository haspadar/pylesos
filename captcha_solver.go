package main

import "context"

// CaptchaSolver решает капчу Turnstile через внешний платный сервис и возвращает токен.
type CaptchaSolver interface {
	SolveTurnstile(ctx context.Context, pageURL, siteKey string) (string, error)
}
