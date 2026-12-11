package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// solverError distinguishes temporary failures from invalid configuration or replies.
type solverError struct {
	cause     error
	temporary bool
}

func (e *solverError) Error() string { return e.cause.Error() }
func (e *solverError) Unwrap() error { return e.cause }

func (s *flareSolverr) Solve(ctx context.Context, rawURL string) (Pass, error) {
	if s.maxTimeout < time.Millisecond {
		return Pass{}, &solverError{cause: fmt.Errorf("solver timeout must be at least 1ms")}
	}
	ctx, cancel := context.WithTimeout(ctx, s.maxTimeout)
	defer cancel()
	payload, err := json.Marshal(solverRequest{
		Cmd:        "request.get",
		URL:        rawURL,
		MaxTimeout: int(s.maxTimeout / time.Millisecond),
	})
	if err != nil {
		return Pass{}, &solverError{cause: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/v1", bytes.NewReader(payload))
	if err != nil {
		return Pass{}, &solverError{cause: err}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Pass{}, &solverError{cause: err, temporary: true}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Pass{}, &solverError{cause: fmt.Errorf("solver answered %d for %s", resp.StatusCode, rawURL), temporary: resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500}
	}
	var answer solverResponse
	reader := &solverResponseReader{Reader: io.LimitReader(resp.Body, maxSolverResponse)}
	if err := json.NewDecoder(reader).Decode(&answer); err != nil {
		return Pass{}, &solverError{cause: err, temporary: reader.err != nil}
	}
	if answer.Status != "ok" {
		message := answer.Message
		if message == "" {
			message = "unknown error"
		}
		return Pass{}, &solverError{cause: fmt.Errorf("solver failed for %s: %s", rawURL, message), temporary: true}
	}
	pass := Pass{Cookie: answer.cookieHeader(), UserAgent: answer.Solution.UserAgent}
	if !answer.hasClearance() || strings.TrimSpace(pass.UserAgent) == "" {
		return Pass{}, &solverError{cause: fmt.Errorf("solver returned an incomplete pass for %s", rawURL)}
	}
	if !httpguts.ValidHeaderFieldValue(pass.Cookie) || !httpguts.ValidHeaderFieldValue(pass.UserAgent) {
		return Pass{}, &solverError{cause: fmt.Errorf("solver returned an invalid pass for %s", rawURL)}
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

func (r solverResponse) hasClearance() bool {
	for _, cookie := range r.Solution.Cookies {
		if cookie.Name == "cf_clearance" && strings.TrimSpace(cookie.Value) != "" {
			return true
		}
	}
	return false
}

// Record actual read failures separately from JSON syntax errors such as a
// truncated document delivered in an otherwise complete HTTP response.
type solverResponseReader struct {
	io.Reader
	err error
}

func (r *solverResponseReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.err = err
	}
	return n, err
}
