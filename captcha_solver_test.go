package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCapsolverSolvesTurnstile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/createTask":
			var req capsolverCreateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode createTask: %v", err)
			}
			if req.ClientKey != "key-1" || req.Task.Type != capsolverTurnstileType ||
				req.Task.WebsiteURL != "https://example.com/" || req.Task.WebsiteKey != "sitekey-1" {
				t.Errorf("unexpected createTask: %+v", req)
			}
			_, _ = io.WriteString(w, `{"errorId":0,"taskId":"task-1"}`)
		case "/getTaskResult":
			_, _ = io.WriteString(w, `{"errorId":0,"status":"ready","solution":{"token":"token-1"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	solver := newCapsolver("key-1")
	solver.baseURL = server.URL
	token, err := solver.SolveTurnstile(context.Background(), "https://example.com/", "sitekey-1")
	if err != nil {
		t.Fatal(err)
	}
	if token != "token-1" {
		t.Fatalf("token = %q, want %q", token, "token-1")
	}
}

func TestCapsolverPollsUntilReady(t *testing.T) {
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/createTask":
			_, _ = io.WriteString(w, `{"errorId":0,"taskId":"task-1"}`)
		case "/getTaskResult":
			polls++
			if polls == 1 {
				_, _ = io.WriteString(w, `{"errorId":0,"status":"processing"}`)
				return
			}
			_, _ = io.WriteString(w, `{"errorId":0,"status":"ready","solution":{"token":"token-1"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	solver := newCapsolver("key-1")
	solver.baseURL = server.URL
	solver.pollEvery = time.Millisecond
	token, err := solver.SolveTurnstile(context.Background(), "https://example.com/", "sitekey-1")
	if err != nil {
		t.Fatal(err)
	}
	if token != "token-1" || polls != 2 {
		t.Fatalf("token = %q, polls = %d, want token-1 and 2 polls", token, polls)
	}
}

func TestSolvecaptchaSolvesTurnstile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/in.php":
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse form: %v", err)
			}
			if r.Form.Get("method") != "turnstile" || r.Form.Get("key") != "key-2" ||
				r.Form.Get("sitekey") != "sitekey-2" || r.Form.Get("pageurl") != "https://example.com/" {
				t.Errorf("unexpected submit: %v", r.Form)
			}
			_, _ = io.WriteString(w, "OK|req-1")
		case "/res.php":
			_, _ = io.WriteString(w, "OK|token-2")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	solver := newSolvecaptcha("key-2")
	solver.baseURL = server.URL
	token, err := solver.SolveTurnstile(context.Background(), "https://example.com/", "sitekey-2")
	if err != nil {
		t.Fatal(err)
	}
	if token != "token-2" {
		t.Fatalf("token = %q, want %q", token, "token-2")
	}
}

func TestCapsolverReportsCreateTaskError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"errorId":1,"errorDescription":"invalid key"}`)
	}))
	defer server.Close()

	solver := newCapsolver("key-1")
	solver.baseURL = server.URL
	if _, err := solver.SolveTurnstile(context.Background(), "https://example.com/", "sitekey-1"); err == nil {
		t.Fatal("expected createTask error")
	}
}

func TestSolvecaptchaReportsSubmitError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ERROR_KEY_DOES_NOT_EXIST")
	}))
	defer server.Close()

	solver := newSolvecaptcha("bad-key")
	solver.baseURL = server.URL
	if _, err := solver.SolveTurnstile(context.Background(), "https://example.com/", "sitekey-1"); err == nil {
		t.Fatal("expected submit error")
	}
}

func TestCapsolverStopsPollingWhenContextExpires(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/createTask":
			_, _ = io.WriteString(w, `{"errorId":0,"taskId":"task-1"}`)
		case "/getTaskResult":
			_, _ = io.WriteString(w, `{"errorId":0,"status":"processing"}`)
		}
	}))
	defer server.Close()

	solver := newCapsolver("key-1")
	solver.baseURL = server.URL
	solver.pollEvery = time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := solver.SolveTurnstile(ctx, "https://example.com/", "sitekey-1"); err == nil {
		t.Fatal("expected timeout error")
	}
}
