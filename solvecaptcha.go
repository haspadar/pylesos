package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// solvecaptcha решает Turnstile через сервис solvecaptcha.com.
type solvecaptcha struct {
	baseURL   string
	apiKey    string
	pollEvery time.Duration
}

func newSolvecaptcha(apiKey string) *solvecaptcha {
	return &solvecaptcha{baseURL: "https://api.solvecaptcha.com", apiKey: apiKey, pollEvery: 2 * time.Second}
}

func (s *solvecaptcha) SolveTurnstile(ctx context.Context, pageURL, siteKey string) (string, error) {
	id, err := s.submit(ctx, pageURL, siteKey)
	if err != nil {
		return "", err
	}
	for {
		token, ready, err := s.poll(ctx, id)
		if err != nil {
			return "", err
		}
		if ready {
			return token, nil
		}
		if err := waitUntil(ctx, time.Now().Add(s.pollEvery)); err != nil {
			return "", err
		}
	}
}

func (s *solvecaptcha) submit(ctx context.Context, pageURL, siteKey string) (string, error) {
	form := url.Values{
		"key":     {s.apiKey},
		"method":  {"turnstile"},
		"sitekey": {siteKey},
		"pageurl": {pageURL},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/in.php", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if id, ok := strings.CutPrefix(string(text), "OK|"); ok {
		return id, nil
	}
	return "", fmt.Errorf("solvecaptcha submit: %s", text)
}

func (s *solvecaptcha) poll(ctx context.Context, id string) (string, bool, error) {
	query := url.Values{"key": {s.apiKey}, "action": {"get"}, "id": {id}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.baseURL+"/res.php?"+query.Encode(), nil)
	if err != nil {
		return "", false, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = resp.Body.Close() }()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", false, err
	}
	if token, ok := strings.CutPrefix(string(text), "OK|"); ok {
		return token, true, nil
	}
	if string(text) == "CAPCHA_NOT_READY" {
		return "", false, nil
	}
	return "", false, fmt.Errorf("solvecaptcha result: %s", text)
}
