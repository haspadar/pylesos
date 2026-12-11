package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

// maxSolverResponse — потолок на тело ответа решателя, чтобы сбойный решатель
// не мог заставить сервис читать в память сколь угодно большой ответ.
const maxSolverResponse = 16 << 20

// flareSolverr — клиент внешнего решателя (FlareSolverr или его Go-порт).
// Проходит проверку Cloudflare и возвращает пропуск — куки и User-Agent.
type flareSolverr struct {
	baseURL    string
	maxTimeout time.Duration
}

func newFlareSolverr(baseURL string, maxTimeout time.Duration) *flareSolverr {
	return &flareSolverr{baseURL: strings.TrimRight(baseURL, "/"), maxTimeout: maxTimeout}
}

func (s *flareSolverr) Solve(ctx context.Context, rawURL string) (Pass, error) {
	payload, err := json.Marshal(solverRequest{
		Cmd:        "request.get",
		URL:        rawURL,
		MaxTimeout: int(s.maxTimeout / time.Millisecond),
	})
	if err != nil {
		return Pass{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/v1", bytes.NewReader(payload))
	if err != nil {
		return Pass{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Pass{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Pass{}, fmt.Errorf("solver answered %d for %s", resp.StatusCode, rawURL)
	}
	var answer solverResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSolverResponse)).Decode(&answer); err != nil {
		return Pass{}, err
	}
	if answer.Status != "ok" {
		message := answer.Message
		if message == "" {
			message = "unknown error"
		}
		return Pass{}, fmt.Errorf("solver failed for %s: %s", rawURL, message)
	}
	pass := Pass{Cookie: answer.cookieHeader(), UserAgent: answer.Solution.UserAgent}
	if pass.Cookie == "" && pass.UserAgent == "" {
		return Pass{}, fmt.Errorf("solver returned an empty pass for %s", rawURL)
	}
	if !httpguts.ValidHeaderFieldValue(pass.Cookie) || !httpguts.ValidHeaderFieldValue(pass.UserAgent) {
		return Pass{}, fmt.Errorf("solver returned an invalid pass for %s", rawURL)
	}
	return pass, nil
}

type solverRequest struct {
	Cmd        string `json:"cmd"`
	URL        string `json:"url"`
	MaxTimeout int    `json:"maxTimeout"`
}

type solverResponse struct {
	Status   string `json:"status"`
	Message  string `json:"message"`
	Solution struct {
		Cookies   []solverCookie `json:"cookies"`
		UserAgent string         `json:"userAgent"`
	} `json:"solution"`
}

type solverCookie struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (r solverResponse) cookieHeader() string {
	parts := make([]string, 0, len(r.Solution.Cookies))
	for _, c := range r.Solution.Cookies {
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}
